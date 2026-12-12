package sources

import (
	"fmt"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"unicode"

	"github.com/bharathvbcr/Vani/internal/posting"
)

// smartRecruitersAppPaths are first path segments on SmartRecruiters' hosts that
// are not a company identifier (both seen in 2026-10-27 API and page links).
var smartRecruitersAppPaths = map[string]bool{"oneclick-ui": true, "external-referrals": true}

// tenantHostReserved are first labels of the per-tenant ATS domains that are
// the vendor's own site, app or API, not a company's board.
var tenantHostReserved = map[string]bool{"www": true, "api": true, "app": true}

// reservedEightfoldSubdomains are first labels on eightfold.ai that belong to
// the vendor rather than a customer careers board.
var reservedEightfoldSubdomains = map[string]bool{
	"www": true, "api": true, "app": true, "docs": true, "support": true,
}

// localeSegment is a leading language segment of a page path: "en", "en-US",
// "fr_CA". Workday and Oracle HCM put one before the site.
var localeSegment = regexp.MustCompile(`^[a-z]{2}([-_][A-Za-z]{2,4})?$`)

// ripplingLocale is the "xx-XX" locale Rippling's public site puts before the
// board (ats.rippling.com/en-GB/{board}/jobs/{id}).
var ripplingLocale = regexp.MustCompile(`^[a-z]{2}-[A-Za-z]{2}$`)

// oracleHCMSiteRE matches a safe Oracle HCM site name in a candidate-experience
// path (/hcmUI/CandidateExperience/{lang}/sites/{site}).
var oracleHCMSiteRE = regexp.MustCompile(`^[A-Za-z0-9_-]{1,100}$`)

// talentBrewJobPath matches TalentBrew job detail URLs on a site's own host:
// /job/{city}/{title}/{company_id}/{job_id}.
var talentBrewJobPath = regexp.MustCompile(`^/job/([A-Za-z0-9%._~-]{1,1000})/([A-Za-z0-9%._~-]{1,1000})/([0-9]{1,10})/([0-9]{1,20})/?$`)

// avatureListPath matches Avature listing URLs: /{portal}/SearchJobs or
// /{portal}/OpenRoles (case-insensitive page name, optional trailing slash).
var avatureListPath = regexp.MustCompile(`^/([A-Za-z0-9_-]{1,64})/([A-Za-z0-9_-]{1,64})/?$`)

const (
	maxBoardURLHostLen  = 253
	maxBoardURLPathLen  = 2048
	maxBoardURLQueryLen = 4096
	maxHostSlugLen      = 63
	maxEmbedTokenLen    = 100
	scrapeTokenSuffix   = "-scrape"
)

func pathSegments(p string) []string {
	var out []string
	for _, s := range strings.Split(p, "/") {
		if s != "" {
			out = append(out, s)
		}
	}
	return out
}

// HostSlug turns a host or label into a valid lower-case board token (at most
// 63 bytes of [a-z0-9-], never ending in "-scrape"), matching the token rules
// for TalentBrew and Avature boards.
func HostSlug(host string) string {
	var sb strings.Builder
	dash := true
	for _, r := range strings.ToLower(host) {
		switch {
		case (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9'):
			sb.WriteRune(r)
			dash = false
		case !dash:
			sb.WriteByte('-')
			dash = true
		}
	}
	s := strings.Trim(sb.String(), "-")
	if len(s) > maxHostSlugLen {
		s = strings.Trim(s[:maxHostSlugLen], "-")
	}
	if strings.HasSuffix(s, scrapeTokenSuffix) {
		s = strings.TrimSuffix(s, scrapeTokenSuffix) + "-site"
		s = strings.Trim(s, "-")
		if len(s) > maxHostSlugLen {
			s = strings.Trim(s[:maxHostSlugLen], "-")
		}
	}
	if s == "" {
		return "site"
	}
	return s
}

func cleanSearchParam(q url.Values, keys ...string) string {
	for _, k := range keys {
		v := strings.TrimSpace(q.Get(k))
		if v == "" {
			continue
		}
		if len(v) > MaxSearchLen || strings.ContainsFunc(v, unicode.IsControl) {
			return ""
		}
		return v
	}
	return ""
}

func validBareHost(host string) bool {
	return host != "" && len(host) <= maxBoardURLHostLen && vanityHost.MatchString(host)
}

func parseGreenhouseEmbed(u *url.URL, segs []string) (string, bool) {
	if len(segs) < 2 || (!strings.EqualFold(segs[1], "job_board") && !strings.EqualFold(segs[1], "job_app")) {
		return "", false
	}
	tok := strings.TrimSpace(u.Query().Get("for"))
	if tok == "" || len(tok) > maxEmbedTokenLen {
		return "", false
	}
	if strings.ContainsAny(tok, " \t\r\n/:?#") || strings.Contains(tok, "..") || strings.ContainsFunc(tok, unicode.IsControl) {
		return "", false
	}
	return tok, true
}

func parseOracleHCMSite(segs []string) (string, bool) {
	if len(segs) < 5 || !strings.EqualFold(segs[0], "hcmUI") || !strings.EqualFold(segs[1], "CandidateExperience") ||
		!localeSegment.MatchString(segs[2]) || !strings.EqualFold(segs[3], "sites") {
		return "", false
	}
	site := segs[4]
	if !oracleHCMSiteRE.MatchString(site) {
		return "", false
	}
	return site, true
}

// BoardFromURL is the one rule for which board a posting or listing page of a
// supported ATS belongs to, read from its host, path and query alone (nothing
// is fetched). It serves `jobs ingest` (a saved search page), `watchlist
// discover` (freehire.me and `--site`), and `watchlist add --url`.
//
// known is false when u's host and path match no supported ATS board (a
// company's own careers page, an aggregator, an ATS Vani has no adapter for):
// not an error, the caller decides what such a page is. known with a non-nil
// err is a recognized ATS host whose URL names no board (greenhouse.io with an
// empty path, a SmartRecruiters app page, a Workable "/j/{id}" shortlink); the
// error is the reason. Otherwise b is the board, without a Company.
//
// u must be an https URL with a bare host, no userinfo and no port; inputs
// violating those bounds return known=false, err=nil.
func BoardFromURL(u *url.URL) (b Board, known bool, err error) {
	if u == nil || !strings.EqualFold(u.Scheme, "https") || u.Opaque != "" || u.User != nil || u.Port() != "" {
		return Board{}, false, nil
	}
	host := strings.ToLower(u.Hostname())
	if host == "" || len(host) > maxBoardURLHostLen || len(u.Path) > maxBoardURLPathLen || len(u.RawQuery) > maxBoardURLQueryLen {
		return Board{}, false, nil
	}
	if strings.ContainsFunc(host, unicode.IsControl) {
		return Board{}, false, nil
	}
	segs := pathSegments(u.Path)
	first := ""
	if len(segs) > 0 {
		first = segs[0]
	}
	none := func(what string) (Board, bool, error) {
		return Board{}, true, fmt.Errorf("the page URL names no %s", what)
	}
	switch {
	case host == "boards.greenhouse.io" || host == "job-boards.greenhouse.io" ||
		host == "job-boards.eu.greenhouse.io" || host == "boards.eu.greenhouse.io":
		if first == "" {
			return none("Greenhouse board")
		}
		if strings.EqualFold(first, "embed") {
			tok, ok := parseGreenhouseEmbed(u, segs)
			if !ok {
				return none("Greenhouse board")
			}
			return Board{ATS: posting.Greenhouse, Token: tok}, true, nil
		}
		return Board{ATS: posting.Greenhouse, Token: first}, true, nil
	case host == "jobs.lever.co" || host == "jobs.eu.lever.co":
		if first == "" {
			return none("Lever board")
		}
		b := Board{ATS: posting.Lever, Token: first}
		if host == "jobs.eu.lever.co" {
			b.Region = "eu"
		}
		return b, true, nil
	case host == "jobs.gem.com":
		if first == "" {
			return none("Gem board")
		}
		return Board{ATS: posting.Gem, Token: first}, true, nil
	case host == "www.careers-page.com" || host == "careers-page.com":
		if first == "" || strings.EqualFold(first, "api") || strings.EqualFold(first, "static") {
			return none("Manatal board")
		}
		return Board{ATS: posting.Manatal, Token: first}, true, nil
	case host == "jobs.smartrecruiters.com" || host == "careers.smartrecruiters.com":
		// Both serve a company's page at /{companyIdentifier} (checked
		// 2026-10-27: jobs. redirects to careers.). The first segment of these two
		// is not a company: /oneclick-ui/... and /external-referrals/... are the
		// site's own apps.
		if first == "" || smartRecruitersAppPaths[strings.ToLower(first)] {
			return none("SmartRecruiters company")
		}
		return Board{ATS: posting.SmartRecruiters, Token: first}, true, nil
	case host == "jobs.ashbyhq.com":
		if first == "" {
			return none("Ashby board")
		}
		b := Board{ATS: posting.Ashby, Token: first}
		if strings.Contains(first, " ") {
			// A name with a space ("Hippocratic AI") cannot be a token, which
			// every posting key is built from: the token is its slug and the
			// name stays what the API is asked for. A name the rule refuses
			// (BoardNameProblem) keeps its token and is refused as before.
			if BoardNameProblem(first) == "" {
				b.Token, b.BoardName = strings.ToLower(strings.ReplaceAll(first, " ", "-")), first
			}
		}
		return b, true, nil
	case host == "apply.workable.com":
		// /{account}/... ; the shortlink /j/{shortcode} names the job only.
		if first == "" || first == "j" {
			return none("Workable account")
		}
		return Board{ATS: posting.Workable, Token: first}, true, nil
	case host == "ats.rippling.com":
		// /{board}/jobs/{id}, with an optional locale before the board; the bare
		// /jobs/{id} carries no board.
		if len(segs) > 0 && ripplingLocale.MatchString(segs[0]) {
			segs = segs[1:]
		}
		if len(segs) == 0 || segs[0] == "jobs" {
			return none("Rippling board")
		}
		return Board{ATS: posting.Rippling, Token: segs[0]}, true, nil
	case host == "jobs.jobvite.com":
		// /{company}/jobs, /{company}/job/{id}, or /careers/{company}/jobs.
		tok := first
		if strings.EqualFold(first, "careers") {
			if len(segs) < 2 {
				return none("Jobvite board")
			}
			tok = segs[1]
		}
		if tok == "" {
			return none("Jobvite board")
		}
		return Board{ATS: posting.Jobvite, Token: tok}, true, nil
	case host == "lifeattiktok.com" || host == "www.lifeattiktok.com":
		// The site's job pages are /search/{id}; its other pages (blog,
		// locations) are not postings.
		if first != "search" {
			return none("TikTok job page")
		}
		return Board{ATS: posting.TikTok, Token: "tiktok"}, true, nil
	case host == "www.amazon.jobs" || host == "amazon.jobs":
		return Board{ATS: posting.Amazon, Token: "amazon",
			Search: cleanSearchParam(u.Query(), "base_query", "q", "query")}, true, nil
	case host == "careers.google.com":
		return Board{ATS: posting.Google, Token: "google",
			Search: cleanSearchParam(u.Query(), "q")}, true, nil
	case host == "www.google.com" || host == "google.com":
		if len(segs) >= 2 && strings.EqualFold(segs[0], "about") && strings.EqualFold(segs[1], "careers") {
			return Board{ATS: posting.Google, Token: "google",
				Search: cleanSearchParam(u.Query(), "q")}, true, nil
		}
		return Board{}, false, nil
	case host == "jobs.apple.com":
		return Board{ATS: posting.Apple, Token: "apple",
			Search: cleanSearchParam(u.Query(), "search", "q")}, true, nil
	case host == "careers.ibm.com":
		return Board{ATS: posting.IBM, Token: "ibm",
			Search: cleanSearchParam(u.Query(), "q", "query", "keywords")}, true, nil
	case host == "www.metacareers.com" || host == "metacareers.com":
		return Board{ATS: posting.Meta, Token: "meta"}, true, nil
	case host == "www.atlassian.com" || host == "atlassian.com":
		if strings.EqualFold(first, "careers") ||
			(len(segs) >= 2 && (strings.EqualFold(segs[0], "company") || strings.EqualFold(segs[0], "endpoint")) && strings.EqualFold(segs[1], "careers")) {
			return Board{ATS: posting.Atlassian, Token: "atlassian"}, true, nil
		}
		return Board{}, false, nil
	case host == "www.deshaw.com" || host == "deshaw.com":
		if strings.EqualFold(first, "careers") {
			return Board{ATS: posting.DEShaw, Token: "deshaw"}, true, nil
		}
		return Board{}, false, nil
	case host == "himalayas.app" || host == "www.himalayas.app":
		// Job listings and posting pages live under /jobs or /companies/{slug}/jobs.
		isJobPage := strings.EqualFold(first, "jobs") ||
			(len(segs) >= 3 && strings.EqualFold(segs[0], "companies") && strings.EqualFold(segs[2], "jobs"))
		if !isJobPage {
			return none("Himalayas job page")
		}
		return Board{ATS: posting.Himalayas, Token: "himalayas",
			Search: cleanSearchParam(u.Query(), "q", "query")}, true, nil
	case host == "remoteok.com" || host == "www.remoteok.com":
		return Board{ATS: posting.RemoteOK, Token: "remoteok"}, true, nil
	}
	if tenant, ok := WorkdayTenantHost(host); ok {
		if len(segs) > 0 && localeSegment.MatchString(segs[0]) {
			segs = segs[1:]
		}
		if len(segs) == 0 {
			return none("Workday site")
		}
		return Board{ATS: posting.Workday, Token: tenant + "/" + segs[0], Host: host,
			Search: cleanSearchParam(u.Query(), "q")}, true, nil
	}
	if WorkdaySiteHost(host) {
		// The shared host's pages are /recruiting/{tenant}/{site}[/...]: the
		// host names no tenant, so the path does.
		if len(segs) > 0 && localeSegment.MatchString(segs[0]) {
			segs = segs[1:]
		}
		if len(segs) < 3 || segs[0] != "recruiting" {
			return none("Workday site")
		}
		return Board{ATS: posting.Workday, Token: segs[1] + "/" + segs[2], Host: host,
			Search: cleanSearchParam(u.Query(), "q")}, true, nil
	}
	for ats, suffix := range TenantHostSuffix {
		// {token}.recruitee.com and the like: the host's first label is the
		// board, whatever the path.
		label, ok := strings.CutSuffix(host, suffix)
		if !ok {
			continue
		}
		if tenantHostReserved[label] {
			// The vendor's own site or API (api.recruitee.com, www.bamboohr.com).
			return Board{}, false, nil
		}
		if TenantLabelProblem(label) != "" {
			return Board{}, true, fmt.Errorf("the host %q names no %s board", host, ats)
		}
		return Board{ATS: ats, Token: label}, true, nil
	}
	if tenant, ok := OracleHCMHostTenant(host); ok {
		// The candidate-experience pages are /hcmUI/CandidateExperience/{lang}/sites/{site}
		// [/jobs | /job/{id}], and the search box's text is the "keyword" query
		// (checked in the live UI, 2026-10-27).
		site, ok := parseOracleHCMSite(segs)
		if !ok {
			return none("Oracle HCM site")
		}
		return Board{ATS: posting.OracleHCM, Token: tenant + "/" + site, Host: host,
			Search: cleanSearchParam(u.Query(), "keyword")}, true, nil
	}
	if validBareHost(host) {
		// Oracle HCM vanity domain: a company's own host serving
		// /hcmUI/CandidateExperience/{lang}/sites/{site}, validated by OracleHCMHostProblem.
		// Reject hosts mimicking Oracle's own layout (e.g. jpmc.fa.example.com or
		// jpmc.fa.oraclecloud.com.evil.test).
		if site, ok := parseOracleHCMSite(segs); ok {
			labels := strings.Split(host, ".")
			if len(labels) >= 2 &&
				!slices.Contains(labels, "oraclecloud") &&
				!slices.Contains(labels[:len(labels)-2], "fa") {
				tenant := labels[len(labels)-2]
				if OracleHCMHostProblem(host, tenant) == "" {
					return Board{ATS: posting.OracleHCM, Token: tenant + "/" + site, Host: host,
						Search: cleanSearchParam(u.Query(), "keyword")}, true, nil
				}
			}
		}

		// TalentBrew job detail URLs: /job/{city}/{title}/{company_id}/{job_id}.
		if m := talentBrewJobPath.FindStringSubmatch(u.EscapedPath()); m != nil {
			if strings.Trim(m[1], ".") != "" && strings.Trim(m[2], ".") != "" {
				return Board{
					ATS:   posting.TalentBrew,
					Token: HostSlug(host),
					Host:  host,
				}, true, nil
			}
		}

		// Avature listing URLs: /{portal}/SearchJobs or /{portal}/OpenRoles on
		// *.avature.net or a customer's own portal host.
		if b, known, err := matchAvatureURL(u, host); known {
			return b, true, err
		}

		// Eightfold careers URLs: *.eightfold.ai or careers.*/careers?domain=<d>.
		if b, ok := matchEightfoldURL(u, host, segs); ok {
			return b, true, nil
		}
	}
	return Board{}, false, nil
}

func matchAvatureURL(u *url.URL, host string) (Board, bool, error) {
	isAvatureHost := strings.HasSuffix(host, ".avature.net")
	var avatureLabel string
	if isAvatureHost {
		avatureLabel = strings.TrimSuffix(host, ".avature.net")
		if tenantHostReserved[avatureLabel] {
			return Board{}, false, nil
		}
		if TenantLabelProblem(avatureLabel) != "" {
			return Board{}, true, fmt.Errorf("the host %q names no %s board", host, posting.Avature)
		}
	}
	m := avatureListPath.FindStringSubmatch(u.EscapedPath())
	if m == nil {
		return Board{}, false, nil
	}
	portal, page := m[1], m[2]
	if !strings.EqualFold(page, "SearchJobs") && !strings.EqualFold(page, "OpenRoles") {
		return Board{}, false, nil
	}
	tok := HostSlug(host)
	if isAvatureHost {
		tok = HostSlug(avatureLabel)
	}
	return Board{
		ATS:   posting.Avature,
		Token: tok,
		Host:  host,
		URL:   "https://" + host + "/" + portal + "/" + page,
	}, true, nil
}

func matchEightfoldURL(u *url.URL, host string, segs []string) (Board, bool) {
	q := u.Query()
	queryDomain := strings.ToLower(strings.TrimSpace(q.Get("domain")))
	var token string
	switch {
	case strings.HasSuffix(host, ".eightfold.ai"):
		prefix := strings.TrimSuffix(host, ".eightfold.ai")
		if prefix == "" || reservedEightfoldSubdomains[prefix] || strings.Contains(prefix, ".") {
			return Board{}, false
		}
		if validBareHost(queryDomain) {
			token = queryDomain
		} else {
			token = host
		}
	case (strings.HasPrefix(host, "careers.") || strings.Contains(host, ".careers.")) &&
		len(segs) > 0 && strings.EqualFold(segs[0], "careers"):
		if !validBareHost(queryDomain) {
			return Board{}, false
		}
		token = queryDomain
	default:
		return Board{}, false
	}
	return Board{
		ATS:    posting.Eightfold,
		Token:  token,
		Host:   host,
		Search: cleanSearchParam(q, "query", "q"),
	}, true
}
