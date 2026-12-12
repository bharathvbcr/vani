package joburl

import (
	"net/url"
	"regexp"
	"strings"

	"github.com/bharathvbcr/Vani/internal/sources"
)

var workdayLocale = regexp.MustCompile(`^[a-z]{2}-[A-Z]{2}$`)

// WorkdayPosting folds a normalised Workday posting URL to one key per posting
// across its routes: [xx-XX/]site/(job|details)/…/slug[/apply/…] on a
// *.myworkdayjobs.com host becomes scheme://host/site/job/slug; on the shared
// wd{N}.myworkdaysite.com host (sources.WorkdaySiteHost) the site is
// recruiting/{tenant}/{site}. The locale, the location segment(s) and the
// application tail are dropped; the whole last segment before an "apply"
// segment is the posting's slug. ok is false for any
// other URL and for Workday paths that name no posting (/site, /site/login,
// /site/job/apply), which keep their literal form.
//
// It is a second comparison for `vani jobs find`, not part of Normalize:
// Normalize's output is the URL the reply reports and stays literal.
// postingKey in extension/src/applied.ts is the same fold for the per-job
// resume key.
func WorkdayPosting(norm string) (string, bool) {
	rest, _, _ := strings.Cut(norm, "?")
	scheme, afterScheme, ok := strings.Cut(rest, "://")
	if !ok {
		return "", false
	}
	host, p, _ := strings.Cut(afterScheme, "/")
	name, err := url.Parse(scheme + "://" + host)
	if err != nil {
		return "", false
	}
	shared := sources.WorkdaySiteHost(name.Hostname())
	if !shared && !strings.HasSuffix(name.Hostname(), ".myworkdayjobs.com") {
		return "", false
	}
	var segs []string
	for _, s := range strings.Split(p, "/") {
		if s != "" {
			segs = append(segs, s)
		}
	}
	if len(segs) > 0 && workdayLocale.MatchString(segs[0]) {
		segs = segs[1:]
	}
	// The shared host's pages carry the tenant too: recruiting/{tenant}/{site}.
	site := 1
	if shared {
		if len(segs) < 3 || segs[0] != "recruiting" {
			return "", false
		}
		site = 3
	}
	if len(segs) < site+2 || (segs[site] != "job" && segs[site] != "details") {
		return "", false
	}
	posting := segs[site+1:]
	for i, s := range posting {
		if strings.EqualFold(s, "apply") {
			posting = posting[:i]
			break
		}
	}
	if len(posting) == 0 {
		return "", false
	}
	return scheme + "://" + host + "/" + strings.Join(segs[:site], "/") + "/job/" + posting[len(posting)-1], true
}

// WorkdayIdentity folds a normalised Workday posting URL for exact-identity
// matching. Unlike WorkdayPosting, it folds only when the final path slug
// carries a valid job ID (so two distinct requisitions with ID-less title slugs
// in different locations never collapse) and preserves any job-naming query
// parameters kept by Normalize.
func WorkdayIdentity(norm string) (string, bool) {
	folded, ok := WorkdayPosting(norm)
	if !ok {
		return "", false
	}
	i := strings.LastIndexByte(folded, '/')
	if i < 0 || !workdaySlugHasID(folded[i+1:]) {
		return "", false
	}
	if _, query, hasQuery := strings.Cut(norm, "?"); hasQuery && query != "" {
		return folded + "?" + query, true
	}
	return folded, true
}

// workdaySlugHasID reports whether a Workday final path slug carries a job ID
// (at least 3 digits anywhere in the slug, or a structured uppercase-prefix
// requisition suffix with at least 2 digits after '_').
func workdaySlugHasID(slug string) bool {
	digits := 0
	for i := range len(slug) {
		if c := slug[i]; c >= '0' && c <= '9' {
			digits++
		}
	}
	if digits >= 3 {
		return true
	}
	// Accept a structured uppercase-prefix requisition suffix after '_' with at
	// least two digits (e.g. "Engineer_JR12", "Engineer_JR-12", "Engineer_AB12CD").
	i := strings.LastIndexByte(slug, '_')
	if i < 0 || i+1 >= len(slug) {
		return false
	}
	suf := slug[i+1:]
	var sDigits, sUpper, sHyphens int
	for j := range len(suf) {
		c := suf[j]
		switch {
		case c >= '0' && c <= '9':
			sDigits++
		case c >= 'A' && c <= 'Z':
			sUpper++
		case c == '-':
			sHyphens++
		default:
			return false
		}
	}
	return sDigits >= 2 && sUpper >= 1 && sHyphens <= 1
}
