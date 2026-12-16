package sources

import (
	"fmt"
	"net/url"
	"regexp"
	"strings"

	"github.com/bharathvbcr/Vani/internal/posting"
)

// AdapterSpec is the single declarative metadata record for one concrete
// posting.ATS. BoardFromURL, config.BoardHost, jobs ingest's deriveBoard, and
// freehire.Boards all derive their behavior from this registry rather than
// maintaining parallel ATS switch tables.
type AdapterSpec struct {
	// ATS is the canonical, immutable ATS code.
	ATS posting.ATS
	// Name is the human-readable ATS name used in diagnostics.
	Name string
	// Host derives the API/portal host Vani fetches for b, or ("", false) when
	// b does not carry enough information (for example an empty b.Host or
	// invalid per-tenant token).
	Host func(b Board) (string, bool)
	// TenantSuffix is the shared domain suffix for per-tenant subdomain ATSs
	// (e.g. ".recruitee.com", ".applytojob.com", ".icims.com"). Empty for
	// non-subdomain ATSs.
	TenantSuffix string
	// MatchURL parses a public posting or listing URL into a Board (without
	// Company). Nil for adapters whose host cannot be recognized from a URL
	// alone (TalentBrew, Feed, Page).
	MatchURL func(u *url.URL) (b Board, known bool, err error)
	// SavedSearch reports whether `vani jobs ingest --save-search` should map
	// a URL matched by MatchURL to this native adapter instead of falling back
	// to the Lightpanda `pg` adapter.
	SavedSearch bool
	// DiscoverSources lists the lower-case freehire.me source names that map
	// to this ATS.
	DiscoverSources []string
	// DiscoverIDBoard reports whether freehire's external_id prefix
	// ("{token}:{id}") may name the board when the posting URL is a company
	// vanity page or shortlink that names no board.
	DiscoverIDBoard bool
	// DiscoverFromURL derives a Board from a posting URL when a discovery
	// source (e.g. freehire "radancy") already asserts this ATS for a
	// custom-domain portal that MatchURL cannot recognize on its own.
	DiscoverFromURL func(u *url.URL) (Board, bool)
	// DiscoverSearch reports whether freehire discovery should attach the
	// search query to candidate boards of this ATS.
	DiscoverSearch bool
}

// icimsHostReserved are first labels on icims.com that belong to iCIMS itself
// rather than an employer's careers portal.
var icimsHostReserved = map[string]bool{
	"www": true, "api": true, "app": true, "login": true, "help": true,
	"community": true, "developer": true, "partner": true, "status": true, "support": true,
}

// eightfoldHostReserved are first labels on eightfold.ai that belong to
// Eightfold itself rather than an employer's careers portal.
var eightfoldHostReserved = map[string]bool{
	"www": true, "api": true, "app": true, "docs": true, "support": true,
}

// jibeClientRE matches a valid Jibe client code (jibe.clientRE / config.jibeClient).
var jibeClientRE = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,62}$`)

// talentBrewDiscoverPath matches a Radancy TalentBrew job URL path:
// /job/{city}/{title}/{company_id}/{job_id}.
var talentBrewDiscoverPath = regexp.MustCompile(`^/job/([A-Za-z0-9%._~-]{1,1000})/([A-Za-z0-9%._~-]{1,1000})/([0-9]{1,10})/([0-9]{1,20})/?$`)

func fixedHost(h string) func(Board) (string, bool) {
	return func(Board) (string, bool) { return h, true }
}

func boardHostField(b Board) (string, bool) {
	if h := strings.ToLower(strings.TrimSpace(b.Host)); h != "" {
		return h, true
	}
	return "", false
}

func boardURLHost(b Board) (string, bool) {
	if u, err := url.Parse(b.URL); err == nil && u.Hostname() != "" {
		return strings.ToLower(u.Hostname()), true
	}
	return "", false
}

// tenantHost builds a per-tenant host from the token and the board's region
// (TenantHostSuffixFor: "" is the default suffix, a registered region such as
// Personio's "de" its own; any other region names no host).
func tenantHost(ats posting.ATS) func(Board) (string, bool) {
	return func(b Board) (string, bool) {
		if TenantLabelProblem(b.Token) != "" {
			return "", false
		}
		suffix, ok := TenantHostSuffixFor(ats, b.Region)
		if !ok {
			return "", false
		}
		return b.Token + suffix, true
	}
}

// matchTenantHost reads a tenant board from {token}{suffix}, or from one of
// ats's regional suffixes (regionalTenantHostSuffixes), which sets Region.
func matchTenantHost(ats posting.ATS, suffix string, reserved map[string]bool) func(*url.URL) (Board, bool, error) {
	return func(u *url.URL) (Board, bool, error) {
		host := strings.ToLower(u.Hostname())
		region := ""
		label, ok := strings.CutSuffix(host, suffix)
		if !ok {
			for _, e := range regionalTenantHostSuffixes {
				if e.ats != ats {
					continue
				}
				if label, ok = strings.CutSuffix(host, e.suffix); ok {
					region = e.region
					break
				}
			}
		}
		if !ok {
			return Board{}, false, nil
		}
		if reserved[label] {
			return Board{}, false, nil
		}
		if TenantLabelProblem(label) != "" {
			return Board{ATS: ats}, true, fmt.Errorf("the host %q names no %s board", host, ats)
		}
		return Board{ATS: ats, Token: label, Region: region}, true, nil
	}
}

func tenantSpec(ats posting.ATS, name, suffix, discoverSource string, reserved map[string]bool) AdapterSpec {
	var sources []string
	if discoverSource != "" {
		sources = []string{discoverSource}
	}
	return AdapterSpec{
		ATS:             ats,
		Name:            name,
		Host:            tenantHost(ats),
		TenantSuffix:    suffix,
		MatchURL:        matchTenantHost(ats, suffix, reserved),
		SavedSearch:     true,
		DiscoverSources: sources,
	}
}

func discoverHostSlug(host string) string {
	var b strings.Builder
	prevDash := false
	for _, r := range strings.ToLower(strings.TrimSpace(host)) {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') {
			b.WriteRune(r)
			prevDash = false
		} else if !prevDash && b.Len() > 0 {
			b.WriteByte('-')
			prevDash = true
		}
	}
	s := strings.Trim(b.String(), "-")
	if len(s) > 63 {
		s = strings.TrimRight(s[:63], "-")
	}
	return s
}

func matchGreenhouseURL(u *url.URL) (Board, bool, error) {
	host := strings.ToLower(u.Hostname())
	switch host {
	case "boards.greenhouse.io", "job-boards.greenhouse.io",
		"job-boards.eu.greenhouse.io", "boards.eu.greenhouse.io":
	default:
		return Board{}, false, nil
	}
	segs := pathSegments(u.Path)
	if len(segs) == 0 {
		return Board{ATS: posting.Greenhouse}, true, fmt.Errorf("the page URL names no Greenhouse board")
	}
	if strings.EqualFold(segs[0], "embed") {
		if len(segs) >= 2 && (strings.EqualFold(segs[1], "job_board") || strings.EqualFold(segs[1], "job_app")) {
			if tok := strings.TrimSpace(u.Query().Get("for")); tok != "" {
				return Board{ATS: posting.Greenhouse, Token: tok}, true, nil
			}
		}
		return Board{ATS: posting.Greenhouse}, true, fmt.Errorf("the page URL names no Greenhouse board")
	}
	return Board{ATS: posting.Greenhouse, Token: segs[0]}, true, nil
}

func matchLeverURL(u *url.URL) (Board, bool, error) {
	host := strings.ToLower(u.Hostname())
	if host != "jobs.lever.co" && host != "jobs.eu.lever.co" {
		return Board{}, false, nil
	}
	segs := pathSegments(u.Path)
	if len(segs) == 0 {
		return Board{ATS: posting.Lever}, true, fmt.Errorf("the page URL names no Lever board")
	}
	b := Board{ATS: posting.Lever, Token: segs[0]}
	if host == "jobs.eu.lever.co" {
		b.Region = "eu"
	}
	return b, true, nil
}

func matchAshbyURL(u *url.URL) (Board, bool, error) {
	if strings.ToLower(u.Hostname()) != "jobs.ashbyhq.com" {
		return Board{}, false, nil
	}
	segs := pathSegments(u.Path)
	if len(segs) == 0 {
		return Board{ATS: posting.Ashby}, true, fmt.Errorf("the page URL names no Ashby board")
	}
	first := segs[0]
	b := Board{ATS: posting.Ashby, Token: first}
	if strings.Contains(first, " ") && BoardNameProblem(first) == "" {
		b.Token, b.BoardName = strings.ToLower(strings.ReplaceAll(first, " ", "-")), first
	}
	return b, true, nil
}

func matchWorkdayURL(u *url.URL) (Board, bool, error) {
	host := strings.ToLower(u.Hostname())
	segs := pathSegments(u.Path)
	if tenant, ok := WorkdayTenantHost(host); ok {
		if len(segs) > 0 && localeSegment.MatchString(segs[0]) {
			segs = segs[1:]
		}
		if len(segs) == 0 {
			return Board{ATS: posting.Workday}, true, fmt.Errorf("the page URL names no Workday site")
		}
		return Board{ATS: posting.Workday, Token: tenant + "/" + segs[0], Host: host,
			Search: strings.TrimSpace(u.Query().Get("q"))}, true, nil
	}
	if WorkdaySiteHost(host) {
		if len(segs) > 0 && localeSegment.MatchString(segs[0]) {
			segs = segs[1:]
		}
		if len(segs) < 3 || segs[0] != "recruiting" {
			return Board{ATS: posting.Workday}, true, fmt.Errorf("the page URL names no Workday site")
		}
		return Board{ATS: posting.Workday, Token: segs[1] + "/" + segs[2], Host: host,
			Search: strings.TrimSpace(u.Query().Get("q"))}, true, nil
	}
	return Board{}, false, nil
}

func matchOracleHCMURL(u *url.URL) (Board, bool, error) {
	host := strings.ToLower(u.Hostname())
	segs := pathSegments(u.Path)
	isCandidatePath := len(segs) >= 5 &&
		strings.EqualFold(segs[0], "hcmUI") &&
		strings.EqualFold(segs[1], "CandidateExperience") &&
		localeSegment.MatchString(segs[2]) &&
		strings.EqualFold(segs[3], "sites")

	if tenant, ok := OracleHCMHostTenant(host); ok {
		if !isCandidatePath {
			return Board{ATS: posting.OracleHCM}, true, fmt.Errorf("the page URL names no Oracle HCM site")
		}
		return Board{ATS: posting.OracleHCM, Token: tenant + "/" + segs[4], Host: host,
			Search: strings.TrimSpace(u.Query().Get("keyword"))}, true, nil
	}
	// Vanity hosts in front of Oracle Recruiting Cloud (e.g.
	// enterpriseplatform.dell.com/hcmUI/CandidateExperience/en/sites/CX/jobs).
	// Reject hosts that mimic {tenant}.fa[.{region}].oraclecloud.com.
	if isCandidatePath && len(host) <= 253 && vanityHost.MatchString(host) && !strings.Contains(host, "oraclecloud.") {
		labels := strings.Split(host, ".")
		if len(labels) < 3 || labels[1] != "fa" {
			tenant := labels[len(labels)-2]
			if OracleHCMHostProblem(host, tenant) == "" {
				return Board{ATS: posting.OracleHCM, Token: tenant + "/" + segs[4], Host: host,
					Search: strings.TrimSpace(u.Query().Get("keyword"))}, true, nil
			}
		}
	}
	return Board{}, false, nil
}

func eightfoldQueryDomain(u *url.URL) string {
	q := u.Query()
	for _, key := range []string{"domain", "microsite"} {
		dom := strings.ToLower(strings.TrimSpace(q.Get(key)))
		if dom != "" && len(dom) <= 253 && vanityHost.MatchString(dom) {
			return dom
		}
	}
	return ""
}

func eightfoldQuerySearch(u *url.URL) string {
	q := u.Query()
	if s := strings.TrimSpace(q.Get("query")); s != "" {
		return s
	}
	return strings.TrimSpace(q.Get("q"))
}

// matchEightfoldURL matches vendor-hosted *.eightfold.ai URLs only; custom
// vanity domains are left to active probing or DiscoverFromURL.
func matchEightfoldURL(u *url.URL) (Board, bool, error) {
	host := strings.ToLower(u.Hostname())
	prefix, ok := strings.CutSuffix(host, ".eightfold.ai")
	if !ok {
		return Board{}, false, nil
	}
	if eightfoldHostReserved[prefix] {
		return Board{}, false, nil
	}
	if TenantLabelProblem(prefix) != "" {
		return Board{ATS: posting.Eightfold}, true, fmt.Errorf("the host %q names no Eightfold board", host)
	}
	dom := eightfoldQueryDomain(u)
	if dom == "" {
		return Board{ATS: posting.Eightfold}, true, fmt.Errorf("the page URL names no Eightfold domain")
	}
	return Board{
		ATS:    posting.Eightfold,
		Token:  dom,
		Host:   host,
		Search: eightfoldQuerySearch(u),
	}, true, nil
}

func discoverEightfoldFromURL(u *url.URL) (Board, bool) {
	host := strings.ToLower(u.Hostname())
	if host == "" || len(host) > 253 || !vanityHost.MatchString(host) {
		return Board{}, false
	}
	dom := eightfoldQueryDomain(u)
	if dom == "" {
		return Board{}, false
	}
	return Board{
		ATS:   posting.Eightfold,
		Token: dom,
		Host:  host,
	}, true
}

// matchJibeURL matches vendor-hosted *.jibeapply.com URLs only; custom vanity
// domains are left to active probing or DiscoverFromURL.
func matchJibeURL(u *url.URL) (Board, bool, error) {
	host := strings.ToLower(u.Hostname())
	client, ok := strings.CutSuffix(host, ".jibeapply.com")
	if !ok {
		return Board{}, false, nil
	}
	if tenantHostReserved[client] {
		return Board{}, false, nil
	}
	if TenantLabelProblem(client) != "" {
		return Board{ATS: posting.Jibe}, true, fmt.Errorf("the host %q names no Jibe board", host)
	}
	q := u.Query()
	search := strings.TrimSpace(q.Get("keywords"))
	if search == "" {
		search = strings.TrimSpace(q.Get("q"))
	}
	return Board{
		ATS:    posting.Jibe,
		Token:  client,
		Host:   host,
		Search: search,
	}, true, nil
}

func discoverJibeFromURL(u *url.URL) (Board, bool) {
	host := strings.ToLower(u.Hostname())
	if host == "" || len(host) > 253 || !vanityHost.MatchString(host) {
		return Board{}, false
	}
	client := strings.ToLower(strings.TrimSpace(u.Query().Get("client_code")))
	if !jibeClientRE.MatchString(client) {
		reg := RegistrableDomain(host)
		if reg == "" {
			return Board{}, false
		}
		client, _, _ = strings.Cut(reg, ".")
	}
	if !jibeClientRE.MatchString(client) {
		return Board{}, false
	}
	return Board{
		ATS:   posting.Jibe,
		Token: client,
		Host:  host,
	}, true
}

func avatureListingPage(u *url.URL, host string) (AvatureListPage, bool) {
	cleanTarget := "https://" + host + u.EscapedPath()
	lp, err := ParseAvatureListURL(cleanTarget, host)
	if err != nil {
		return AvatureListPage{}, false
	}
	pageName := strings.TrimPrefix(lp.Path, "/"+lp.Portal+"/")
	if !strings.EqualFold(pageName, "SearchJobs") && !strings.EqualFold(pageName, "OpenRoles") {
		return AvatureListPage{}, false
	}
	return lp, true
}

// matchAvatureURL matches vendor-hosted *.avature.net/{portal}/(SearchJobs|OpenRoles)
// URLs only; custom vanity domains are left to active probing or DiscoverFromURL.
func matchAvatureURL(u *url.URL) (Board, bool, error) {
	host := strings.ToLower(u.Hostname())
	label, ok := strings.CutSuffix(host, ".avature.net")
	if !ok {
		return Board{}, false, nil
	}
	if tenantHostReserved[label] {
		return Board{}, false, nil
	}
	if TenantLabelProblem(label) != "" {
		return Board{ATS: posting.Avature}, true, fmt.Errorf("the host %q names no Avature board", host)
	}
	lp, ok := avatureListingPage(u, host)
	if !ok {
		return Board{ATS: posting.Avature}, true, fmt.Errorf("the page URL names no Avature listing page")
	}
	return Board{
		ATS:   posting.Avature,
		Token: label,
		Host:  host,
		URL:   "https://" + host + lp.Path,
	}, true, nil
}

func discoverAvatureFromURL(u *url.URL) (Board, bool) {
	host := strings.ToLower(u.Hostname())
	if host == "" || len(host) > 253 || !vanityHost.MatchString(host) {
		return Board{}, false
	}
	lp, ok := avatureListingPage(u, host)
	if !ok {
		return Board{}, false
	}
	tok := discoverHostSlug(host)
	if label, isVendor := strings.CutSuffix(host, ".avature.net"); isVendor && TenantLabelProblem(label) == "" {
		tok = label
	}
	if tok == "" {
		return Board{}, false
	}
	return Board{
		ATS:   posting.Avature,
		Token: tok,
		Host:  host,
		URL:   "https://" + host + lp.Path,
	}, true
}

var adapterSpecs = []AdapterSpec{
	{
		ATS:             posting.Greenhouse,
		Name:            "Greenhouse",
		Host:            fixedHost("boards-api.greenhouse.io"),
		MatchURL:        matchGreenhouseURL,
		SavedSearch:     true,
		DiscoverSources: []string{"greenhouse"},
		DiscoverIDBoard: true,
	},
	{
		ATS:  posting.Lever,
		Name: "Lever",
		Host: func(b Board) (string, bool) {
			if b.Region == "eu" {
				return "api.eu.lever.co", true
			}
			return "api.lever.co", true
		},
		MatchURL:        matchLeverURL,
		SavedSearch:     true,
		DiscoverSources: []string{"lever"},
	},
	{
		ATS:             posting.Ashby,
		Name:            "Ashby",
		Host:            fixedHost("api.ashbyhq.com"),
		MatchURL:        matchAshbyURL,
		SavedSearch:     true,
		DiscoverSources: []string{"ashby"},
	},
	{
		ATS:             posting.Workday,
		Name:            "Workday",
		Host:            boardHostField,
		MatchURL:        matchWorkdayURL,
		SavedSearch:     true,
		DiscoverSources: []string{"workday"},
		DiscoverSearch:  true,
	},
	{
		ATS:  posting.Amazon,
		Name: "Amazon",
		Host: fixedHost("www.amazon.jobs"),
		MatchURL: func(u *url.URL) (Board, bool, error) {
			host := strings.ToLower(u.Hostname())
			if host != "www.amazon.jobs" && host != "amazon.jobs" {
				return Board{}, false, nil
			}
			return Board{ATS: posting.Amazon, Token: "amazon", Search: strings.TrimSpace(u.Query().Get("base_query"))}, true, nil
		},
		SavedSearch:    true,
		DiscoverSearch: true,
	},
	{
		ATS:  posting.Google,
		Name: "Google",
		Host: fixedHost("www.google.com"),
		MatchURL: func(u *url.URL) (Board, bool, error) {
			host := strings.ToLower(u.Hostname())
			if host == "careers.google.com" {
				return Board{ATS: posting.Google, Token: "google", Search: strings.TrimSpace(u.Query().Get("q"))}, true, nil
			}
			if (host == "www.google.com" || host == "google.com") && strings.HasPrefix(strings.ToLower(u.Path), "/about/careers") {
				return Board{ATS: posting.Google, Token: "google", Search: strings.TrimSpace(u.Query().Get("q"))}, true, nil
			}
			return Board{}, false, nil
		},
		SavedSearch:    true,
		DiscoverSearch: true,
	},
	{
		ATS:  posting.Apple,
		Name: "Apple",
		Host: fixedHost("jobs.apple.com"),
		MatchURL: func(u *url.URL) (Board, bool, error) {
			if strings.ToLower(u.Hostname()) != "jobs.apple.com" {
				return Board{}, false, nil
			}
			return Board{ATS: posting.Apple, Token: "apple", Search: strings.TrimSpace(u.Query().Get("search"))}, true, nil
		},
		SavedSearch:    true,
		DiscoverSearch: true,
	},
	{
		ATS:             posting.Eightfold,
		Name:            "Eightfold",
		Host:            boardHostField,
		MatchURL:        matchEightfoldURL,
		SavedSearch:     true,
		DiscoverSources: []string{"eightfold"},
		DiscoverFromURL: discoverEightfoldFromURL,
		DiscoverSearch:  true,
	},
	{
		ATS:             posting.Jibe,
		Name:            "Jibe",
		Host:            boardHostField,
		MatchURL:        matchJibeURL,
		SavedSearch:     true,
		DiscoverSources: []string{"jibe"},
		DiscoverFromURL: discoverJibeFromURL,
		DiscoverSearch:  true,
	},
	{
		ATS:  posting.Gem,
		Name: "Gem",
		Host: fixedHost("api.gem.com"),
		MatchURL: func(u *url.URL) (Board, bool, error) {
			if strings.ToLower(u.Hostname()) != "jobs.gem.com" {
				return Board{}, false, nil
			}
			segs := pathSegments(u.Path)
			if len(segs) == 0 {
				return Board{ATS: posting.Gem}, true, fmt.Errorf("the page URL names no Gem board")
			}
			return Board{ATS: posting.Gem, Token: segs[0]}, true, nil
		},
		SavedSearch:     true,
		DiscoverSources: []string{"gem"},
	},
	{
		ATS:  posting.SmartRecruiters,
		Name: "SmartRecruiters",
		Host: fixedHost("api.smartrecruiters.com"),
		MatchURL: func(u *url.URL) (Board, bool, error) {
			host := strings.ToLower(u.Hostname())
			if host != "jobs.smartrecruiters.com" && host != "careers.smartrecruiters.com" {
				return Board{}, false, nil
			}
			segs := pathSegments(u.Path)
			if len(segs) == 0 || smartRecruitersAppPaths[strings.ToLower(segs[0])] {
				return Board{ATS: posting.SmartRecruiters}, true, fmt.Errorf("the page URL names no SmartRecruiters company")
			}
			return Board{ATS: posting.SmartRecruiters, Token: segs[0]}, true, nil
		},
		SavedSearch:     true,
		DiscoverSources: []string{"smartrecruiters"},
	},
	{
		ATS:  posting.IBM,
		Name: "IBM",
		Host: fixedHost("www-api.ibm.com"),
		MatchURL: func(u *url.URL) (Board, bool, error) {
			if strings.ToLower(u.Hostname()) != "careers.ibm.com" {
				return Board{}, false, nil
			}
			return Board{ATS: posting.IBM, Token: "ibm"}, true, nil
		},
		SavedSearch:    true,
		DiscoverSearch: true,
	},
	{
		ATS:             posting.Avature,
		Name:            "Avature",
		Host:            boardHostField,
		MatchURL:        matchAvatureURL,
		SavedSearch:     true,
		DiscoverSources: []string{"avature"},
		DiscoverFromURL: discoverAvatureFromURL,
	},
	{
		ATS:  posting.DEShaw,
		Name: "D. E. Shaw",
		Host: fixedHost("www.deshaw.com"),
		MatchURL: func(u *url.URL) (Board, bool, error) {
			host := strings.ToLower(u.Hostname())
			if host != "www.deshaw.com" && host != "deshaw.com" {
				return Board{}, false, nil
			}
			segs := pathSegments(u.Path)
			if len(segs) == 0 || !strings.EqualFold(segs[0], "careers") {
				return Board{}, false, nil
			}
			return Board{ATS: posting.DEShaw, Token: "deshaw"}, true, nil
		},
		SavedSearch: true,
	},
	{
		ATS:  posting.Atlassian,
		Name: "Atlassian",
		Host: fixedHost("www.atlassian.com"),
		MatchURL: func(u *url.URL) (Board, bool, error) {
			host := strings.ToLower(u.Hostname())
			if host != "www.atlassian.com" && host != "atlassian.com" {
				return Board{}, false, nil
			}
			p := strings.ToLower(u.Path)
			if !strings.HasPrefix(p, "/company/careers") && !strings.HasPrefix(p, "/careers") {
				return Board{}, false, nil
			}
			return Board{ATS: posting.Atlassian, Token: "atlassian"}, true, nil
		},
		SavedSearch: true,
	},
	{
		ATS:  posting.Meta,
		Name: "Meta",
		Host: fixedHost("www.metacareers.com"),
		MatchURL: func(u *url.URL) (Board, bool, error) {
			host := strings.ToLower(u.Hostname())
			if host != "www.metacareers.com" && host != "metacareers.com" {
				return Board{}, false, nil
			}
			return Board{ATS: posting.Meta, Token: "meta"}, true, nil
		},
		SavedSearch: true,
	},
	{
		ATS:  posting.Jobvite,
		Name: "Jobvite",
		Host: fixedHost("jobs.jobvite.com"),
		MatchURL: func(u *url.URL) (Board, bool, error) {
			if strings.ToLower(u.Hostname()) != "jobs.jobvite.com" {
				return Board{}, false, nil
			}
			segs := pathSegments(u.Path)
			if len(segs) > 0 && strings.EqualFold(segs[0], "careers") {
				segs = segs[1:]
			}
			if len(segs) == 0 {
				return Board{ATS: posting.Jobvite}, true, fmt.Errorf("the page URL names no Jobvite company")
			}
			return Board{ATS: posting.Jobvite, Token: strings.ToLower(segs[0])}, true, nil
		},
		SavedSearch:     true,
		DiscoverSources: []string{"jobvite"},
	},
	{
		ATS:             posting.OracleHCM,
		Name:            "Oracle HCM",
		Host:            boardHostField,
		MatchURL:        matchOracleHCMURL,
		SavedSearch:     true,
		DiscoverSources: []string{"oracle"},
		DiscoverSearch:  true,
	},
	{
		ATS:  posting.Rippling,
		Name: "Rippling",
		Host: fixedHost("api.rippling.com"),
		MatchURL: func(u *url.URL) (Board, bool, error) {
			if strings.ToLower(u.Hostname()) != "ats.rippling.com" {
				return Board{}, false, nil
			}
			segs := pathSegments(u.Path)
			if len(segs) > 0 && ripplingLocale.MatchString(segs[0]) {
				segs = segs[1:]
			}
			if len(segs) == 0 || segs[0] == "jobs" {
				return Board{ATS: posting.Rippling}, true, fmt.Errorf("the page URL names no Rippling board")
			}
			return Board{ATS: posting.Rippling, Token: segs[0]}, true, nil
		},
		SavedSearch:     true,
		DiscoverSources: []string{"rippling"},
	},
	{
		ATS:  posting.Workable,
		Name: "Workable",
		Host: fixedHost("apply.workable.com"),
		MatchURL: func(u *url.URL) (Board, bool, error) {
			if strings.ToLower(u.Hostname()) != "apply.workable.com" {
				return Board{}, false, nil
			}
			segs := pathSegments(u.Path)
			if len(segs) == 0 || segs[0] == "j" {
				return Board{ATS: posting.Workable}, true, fmt.Errorf("the page URL names no Workable account")
			}
			return Board{ATS: posting.Workable, Token: segs[0]}, true, nil
		},
		SavedSearch:     true,
		DiscoverSources: []string{"workable"},
		DiscoverIDBoard: true,
	},
	tenantSpec(posting.Recruitee, "Recruitee", ".recruitee.com", "recruitee", tenantHostReserved),
	tenantSpec(posting.Pinpoint, "Pinpoint", ".pinpointhq.com", "pinpoint", tenantHostReserved),
	tenantSpec(posting.BambooHR, "BambooHR", ".bamboohr.com", "bamboohr", tenantHostReserved),
	tenantSpec(posting.Personio, "Personio", ".jobs.personio.com", "personio", tenantHostReserved),
	tenantSpec(posting.Breezy, "Breezy HR", ".breezy.hr", "breezy", tenantHostReserved),
	tenantSpec(posting.Teamtailor, "Teamtailor", ".teamtailor.com", "teamtailor", tenantHostReserved),
	tenantSpec(posting.HireHive, "HireHive", ".hirehive.com", "hirehive", tenantHostReserved),
	tenantSpec(posting.HiBob, "HiBob", ".careers.hibob.com", "hibob", tenantHostReserved),
	{
		ATS:  posting.Manatal,
		Name: "Manatal",
		Host: fixedHost("api.manatal.com"),
		MatchURL: func(u *url.URL) (Board, bool, error) {
			host := strings.ToLower(u.Hostname())
			if host != "www.careers-page.com" && host != "careers-page.com" {
				return Board{}, false, nil
			}
			segs := pathSegments(u.Path)
			if len(segs) == 0 || strings.EqualFold(segs[0], "api") || strings.EqualFold(segs[0], "static") {
				return Board{ATS: posting.Manatal}, true, fmt.Errorf("the page URL names no Manatal board")
			}
			return Board{ATS: posting.Manatal, Token: segs[0]}, true, nil
		},
		SavedSearch:     true,
		DiscoverSources: []string{"manatal"},
	},
	tenantSpec(posting.JazzHR, "JazzHR", ".applytojob.com", "jazzhr", tenantHostReserved),
	tenantSpec(posting.ICIMS, "iCIMS", ".icims.com", "icims", icimsHostReserved),
	{
		ATS:  posting.TikTok,
		Name: "TikTok",
		Host: fixedHost("api.lifeattiktok.com"),
		MatchURL: func(u *url.URL) (Board, bool, error) {
			host := strings.ToLower(u.Hostname())
			if host != "lifeattiktok.com" && host != "www.lifeattiktok.com" {
				return Board{}, false, nil
			}
			segs := pathSegments(u.Path)
			if len(segs) == 0 || segs[0] != "search" {
				return Board{ATS: posting.TikTok}, true, fmt.Errorf("the page URL names no TikTok job page")
			}
			return Board{ATS: posting.TikTok, Token: "tiktok"}, true, nil
		},
		SavedSearch: true,
	},
	{
		ATS:             posting.TalentBrew,
		Name:            "TalentBrew",
		Host:            boardHostField,
		SavedSearch:     true,
		DiscoverSources: []string{"radancy"},
		DiscoverFromURL: func(u *url.URL) (Board, bool) {
			host := strings.ToLower(u.Hostname())
			if host == "" || len(host) > 253 || !vanityHost.MatchString(host) {
				return Board{}, false
			}
			m := talentBrewDiscoverPath.FindStringSubmatch(u.EscapedPath())
			if m == nil || strings.Trim(m[1], ".") == "" || strings.Trim(m[2], ".") == "" {
				return Board{}, false
			}
			tok := discoverHostSlug(host)
			if tok == "" {
				return Board{}, false
			}
			return Board{ATS: posting.TalentBrew, Token: tok, Host: host}, true
		},
	},
	{
		ATS:  posting.Himalayas,
		Name: "Himalayas",
		Host: fixedHost("himalayas.app"),
		MatchURL: func(u *url.URL) (Board, bool, error) {
			host := strings.ToLower(u.Hostname())
			if host != "himalayas.app" && host != "www.himalayas.app" {
				return Board{}, false, nil
			}
			return Board{ATS: posting.Himalayas, Token: "himalayas"}, true, nil
		},
		SavedSearch:     false,
		DiscoverSources: []string{"himalayas"},
		DiscoverSearch:  true,
	},
	{
		ATS:  posting.RemoteOK,
		Name: "Remote OK",
		Host: fixedHost("remoteok.com"),
		MatchURL: func(u *url.URL) (Board, bool, error) {
			host := strings.ToLower(u.Hostname())
			if host != "remoteok.com" && host != "www.remoteok.com" {
				return Board{}, false, nil
			}
			return Board{ATS: posting.RemoteOK, Token: "remoteok"}, true, nil
		},
		SavedSearch:     false,
		DiscoverSources: []string{"remoteok"},
	},
	{
		ATS:  posting.ZipRecruiter,
		Name: "ZipRecruiter",
		Host: fixedHost("api.ziprecruiter.com"),
		MatchURL: func(u *url.URL) (Board, bool, error) {
			host := strings.ToLower(u.Hostname())
			if host != "ziprecruiter.com" && host != "www.ziprecruiter.com" {
				return Board{}, false, nil
			}
			return Board{ATS: posting.ZipRecruiter, Token: "ziprecruiter"}, true, nil
		},
		SavedSearch:    false,
		DiscoverSearch: true,
	},
	{
		ATS:  posting.Dice,
		Name: "Dice",
		Host: fixedHost("mcp.dice.com"),
		MatchURL: func(u *url.URL) (Board, bool, error) {
			host := strings.ToLower(u.Hostname())
			if host != "dice.com" && host != "www.dice.com" {
				return Board{}, false, nil
			}
			return Board{ATS: posting.Dice, Token: "dice"}, true, nil
		},
		SavedSearch:    false,
		DiscoverSearch: true,
	},
	{
		ATS:  posting.Adzuna,
		Name: "Adzuna",
		Host: fixedHost("api.adzuna.com"),
		MatchURL: func(u *url.URL) (Board, bool, error) {
			host := strings.TrimPrefix(strings.ToLower(u.Hostname()), "www.")
			cc, ok := adzunaHostCountry[host]
			if !ok {
				return Board{}, false, nil
			}
			return Board{ATS: posting.Adzuna, Token: cc}, true, nil
		},
		SavedSearch:    false,
		DiscoverSearch: true,
	},
	{
		ATS:         posting.Feed,
		Name:        "Feed",
		Host:        boardURLHost,
		SavedSearch: false,
	},
	{
		ATS:         posting.Page,
		Name:        "Page",
		Host:        boardURLHost,
		SavedSearch: false,
	},
}

var (
	specByATS      map[posting.ATS]AdapterSpec
	specByDiscover map[string]AdapterSpec
)

func init() {
	specByATS = make(map[posting.ATS]AdapterSpec, len(adapterSpecs))
	specByDiscover = make(map[string]AdapterSpec, len(adapterSpecs))
	for _, s := range adapterSpecs {
		specByATS[s.ATS] = s
		if s.TenantSuffix != "" {
			TenantHostSuffix[s.ATS] = s.TenantSuffix
		}
		for _, src := range s.DiscoverSources {
			specByDiscover[src] = s
		}
	}
}

// Registry returns a copy of the registered adapter descriptors in canonical
// order.
func Registry() []AdapterSpec {
	out := make([]AdapterSpec, len(adapterSpecs))
	copy(out, adapterSpecs)
	return out
}

// LookupSpec returns the AdapterSpec registered for ats.
func LookupSpec(ats posting.ATS) (AdapterSpec, bool) {
	s, ok := specByATS[ats]
	return s, ok
}

// LookupDiscoverSource returns the AdapterSpec registered for a freehire.me
// discovery source name.
func LookupDiscoverSource(source string) (AdapterSpec, bool) {
	s, ok := specByDiscover[source]
	return s, ok
}

// BoardHost returns the API or portal host Vani fetches for b using the
// unified adapter registry.
func BoardHost(b Board) (string, bool) {
	s, ok := specByATS[b.ATS]
	if !ok || s.Host == nil {
		return "", false
	}
	return s.Host(b)
}

// SupportsSavedSearch reports whether `vani jobs ingest --save-search` maps a
// URL matched for ats directly to its native adapter.
func SupportsSavedSearch(ats posting.ATS) bool {
	s, ok := specByATS[ats]
	return ok && s.SavedSearch
}
