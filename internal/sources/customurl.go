package sources

import (
	"net/url"
	"regexp"
	"strings"
	"unicode"

	"github.com/bharathvbcr/Vani/internal/posting"
)

var (
	// avatureListPathRE matches an Avature listing page path: /{portal}/{page}.
	avatureListPathRE = regexp.MustCompile(`^/([A-Za-z0-9_-]{1,64})/([A-Za-z0-9_-]{1,64})/?$`)
	// avaturePortalSegRE matches a single safe Avature portal path segment.
	avaturePortalSegRE = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)
	// jibeClientRE matches a valid Jibe client code (matches config.jibeClient).
	jibeClientRE = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,62}$`)
	// oracleSiteSegRE matches a valid Oracle HCM site identifier.
	oracleSiteSegRE = regexp.MustCompile(`^[A-Za-z0-9_-]+$`)

	reservedAvatureSubdomains = map[string]bool{
		"www": true, "api": true, "app": true,
	}
	reservedEightfoldSubdomains = map[string]bool{
		"www": true, "api": true, "app": true, "docs": true, "support": true,
	}
)

// isValidCustomHost reports whether u is a clean HTTPS URL with no userinfo or
// port and a bare lower-case vanity hostname of at most 253 bytes.
func isValidCustomHost(u *url.URL) (string, bool) {
	if u == nil || u.Scheme != "https" || u.Opaque != "" || u.User != nil || u.Port() != "" {
		return "", false
	}
	host := strings.ToLower(strings.TrimSpace(u.Hostname()))
	if host == "" || len(host) > 253 || !vanityHost.MatchString(host) {
		return "", false
	}
	return host, true
}

// registrableDomain returns the registrable company domain of a validated
// lower-case hostname (e.g. "apply.careers.microsoft.com" -> "microsoft.com",
// "careers.dell.co.uk" -> "dell.co.uk"), or "" when host is a bare public
// suffix or malformed.
func registrableDomain(host string) string {
	labels := strings.Split(host, ".")
	if len(labels) < 2 {
		return ""
	}
	lastTwo := labels[len(labels)-2] + "." + labels[len(labels)-1]
	if twoPartPublicSuffixes[lastTwo] {
		if len(labels) < 3 {
			return ""
		}
		return labels[len(labels)-3] + "." + lastTwo
	}
	return lastTwo
}

// registrableLabel returns the company label of a validated lower-case
// hostname (e.g. "careers.amd.com" -> "amd", "careers.dell.co.uk" -> "dell").
func registrableLabel(host string) string {
	labels := strings.Split(host, ".")
	if len(labels) < 2 {
		return ""
	}
	lastTwo := labels[len(labels)-2] + "." + labels[len(labels)-1]
	if twoPartPublicSuffixes[lastTwo] {
		if len(labels) < 3 {
			return ""
		}
		return labels[len(labels)-3]
	}
	return labels[len(labels)-2]
}

// MatchAvatureURL parses an Avature careers portal URL into an Avature Board.
//
// When domain is non-empty (site discovery), u must be on domain or on a
// non-reserved *.avature.net host and point to a listing page
// (/{portal}/SearchJobs or /{portal}/OpenRoles).
//
// When domain is empty (board discovery where the source already asserted
// Avature), any validated HTTPS vanity host is accepted and posting detail URLs
// (/{portal}/JobDetail/...) also derive the /{portal}/SearchJobs listing URL.
func MatchAvatureURL(u *url.URL, domain string) (Board, bool) {
	host, ok := isValidCustomHost(u)
	if !ok {
		return Board{}, false
	}
	isSameHost := domain != "" && strings.EqualFold(host, domain)
	isAvatureHost := strings.HasSuffix(host, ".avature.net")
	if domain != "" && !isSameHost && !isAvatureHost {
		return Board{}, false
	}
	if isAvatureHost {
		label := strings.TrimSuffix(host, ".avature.net")
		if label == "" || reservedAvatureSubdomains[label] || strings.Contains(label, ".") {
			return Board{}, false
		}
	}

	var listPath string
	if m := avatureListPathRE.FindStringSubmatch(u.EscapedPath()); m != nil {
		if strings.EqualFold(m[2], "SearchJobs") || strings.EqualFold(m[2], "OpenRoles") {
			listPath = "/" + m[1] + "/" + m[2]
		}
	}
	if listPath == "" && domain == "" {
		segs := pathSegments(u.EscapedPath())
		if len(segs) >= 3 && avaturePortalSegRE.MatchString(segs[0]) && strings.EqualFold(segs[1], "JobDetail") {
			listPath = "/" + segs[0] + "/SearchJobs"
		}
	}
	if listPath == "" {
		return Board{}, false
	}

	var tok string
	switch {
	case isAvatureHost:
		tok = discoverHostSlug(strings.TrimSuffix(host, ".avature.net"))
	case isSameHost:
		tok = discoverHostSlug(domain)
	default:
		tok = discoverHostSlug(host)
	}
	if tok == "" {
		return Board{}, false
	}
	return Board{
		ATS:   posting.Avature,
		Token: tok,
		Host:  host,
		URL:   "https://" + host + listPath,
	}, true
}

// MatchEightfoldURL parses an Eightfold careers URL found during site discovery
// on fallbackDomain. It accepts non-reserved *.eightfold.ai hosts and
// careers.* hosts with a /careers path and valid ?domain=<d> parameter.
// When no valid query/q search parameter is present, defaultSearch is used.
func MatchEightfoldURL(u *url.URL, fallbackDomain, defaultSearch string) (Board, bool) {
	host, ok := isValidCustomHost(u)
	if !ok {
		return Board{}, false
	}
	segs := pathSegments(u.EscapedPath())
	q := u.Query()
	queryDomain := strings.ToLower(strings.TrimSpace(q.Get("domain")))
	validQueryDomain := queryDomain != "" && len(queryDomain) <= 253 && vanityHost.MatchString(queryDomain)

	var token string
	switch {
	case strings.HasSuffix(host, ".eightfold.ai"):
		prefix := strings.TrimSuffix(host, ".eightfold.ai")
		if prefix == "" || reservedEightfoldSubdomains[prefix] || strings.Contains(prefix, ".") {
			return Board{}, false
		}
		if validQueryDomain {
			token = queryDomain
		} else {
			fb := strings.ToLower(strings.TrimSpace(fallbackDomain))
			if fb == "" || len(fb) > 253 || !vanityHost.MatchString(fb) {
				return Board{}, false
			}
			token = fb
		}
	case strings.HasPrefix(host, "careers.") && len(segs) > 0 && strings.EqualFold(segs[0], "careers"):
		if !validQueryDomain {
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
		Search: eightfoldSearchParam(q, defaultSearch),
	}, true
}

// DiscoverEightfoldURL parses a posting or careers URL whose discovery source
// already asserted Eightfold. It accepts non-reserved *.eightfold.ai hosts
// (requiring a valid ?domain=<d>) and custom-domain Eightfold portals (using
// ?domain=<d> or deriving the registrable company domain on /careers or /jobs
// paths).
func DiscoverEightfoldURL(u *url.URL) (Board, bool) {
	host, ok := isValidCustomHost(u)
	if !ok {
		return Board{}, false
	}
	if b, ok := MatchEightfoldURL(u, "", ""); ok {
		return b, true
	}
	// Reject *.eightfold.ai hosts that failed MatchEightfoldURL (reserved
	// subdomain or missing ?domain=): we must not derive "eightfold.ai" as the
	// employer's company domain.
	if host == "eightfold.ai" || strings.HasSuffix(host, ".eightfold.ai") {
		return Board{}, false
	}
	q := u.Query()
	queryDomain := strings.ToLower(strings.TrimSpace(q.Get("domain")))
	var token string
	if queryDomain != "" && len(queryDomain) <= 253 && vanityHost.MatchString(queryDomain) {
		token = queryDomain
	} else {
		segs := pathSegments(u.EscapedPath())
		if len(segs) == 0 || (!strings.EqualFold(segs[0], "careers") && !strings.EqualFold(segs[0], "jobs")) {
			return Board{}, false
		}
		token = registrableDomain(host)
	}
	if token == "" || len(token) > 253 || !vanityHost.MatchString(token) {
		return Board{}, false
	}
	return Board{
		ATS:    posting.Eightfold,
		Token:  token,
		Host:   host,
		Search: eightfoldSearchParam(q, ""),
	}, true
}

func eightfoldSearchParam(q url.Values, fallback string) string {
	search := strings.TrimSpace(q.Get("query"))
	if search == "" {
		search = strings.TrimSpace(q.Get("q"))
	}
	if search == "" || len(search) > MaxSearchLen || strings.ContainsFunc(search, unicode.IsControl) {
		return fallback
	}
	return search
}

// discoverJibeURL parses a posting URL whose discovery source already asserted
// Jibe. It accepts non-reserved *.jibeapply.com hosts and custom-domain Jibe
// careers portals whose path carries a job segment (/jobs, /careers-home, /job).
func discoverJibeURL(u *url.URL) (Board, bool) {
	host, ok := isValidCustomHost(u)
	if !ok {
		return Board{}, false
	}
	if strings.HasSuffix(host, ".jibeapply.com") {
		label := strings.TrimSuffix(host, ".jibeapply.com")
		if label == "" || tenantHostReserved[label] || strings.Contains(label, ".") || !jibeClientRE.MatchString(label) {
			return Board{}, false
		}
		return Board{ATS: posting.Jibe, Token: label, Host: host}, true
	}
	if host == "jibeapply.com" {
		return Board{}, false
	}
	segs := pathSegments(u.EscapedPath())
	hasJobSeg := false
	for _, s := range segs {
		if strings.EqualFold(s, "jobs") || strings.EqualFold(s, "job") || strings.EqualFold(s, "careers-home") {
			hasJobSeg = true
			break
		}
	}
	if !hasJobSeg {
		return Board{}, false
	}
	tok := registrableLabel(host)
	if !jibeClientRE.MatchString(tok) {
		return Board{}, false
	}
	return Board{ATS: posting.Jibe, Token: tok, Host: host}, true
}
