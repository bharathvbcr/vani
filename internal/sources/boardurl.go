package sources

import (
	"fmt"
	"net/url"
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"
)

// MaxBoardURLPathLen bounds the path length BoardFromURL will inspect.
const MaxBoardURLPathLen = 2048

// smartRecruitersAppPaths are first path segments on SmartRecruiters' hosts that
// are not a company identifier (both seen in 2026-10-27 API and page links).
var smartRecruitersAppPaths = map[string]bool{"oneclick-ui": true, "external-referrals": true}

// tenantHostReserved are first labels of the per-tenant ATS domains that are
// the vendor's own site, app or API, not a company's board.
var tenantHostReserved = map[string]bool{"www": true, "api": true, "app": true}

// localeSegment is a leading language segment of a page path: "en", "en-US",
// "fr_CA". Workday and Oracle HCM put one before the site.
var localeSegment = regexp.MustCompile(`^[a-z]{2}([-_][A-Za-z]{2,4})?$`)

// ripplingLocale is the "xx-XX" locale Rippling's public site puts before the
// board (ats.rippling.com/en-GB/{board}/jobs/{id}).
var ripplingLocale = regexp.MustCompile(`^[a-z]{2}-[A-Za-z]{2}$`)

func pathSegments(p string) []string {
	var out []string
	for _, s := range strings.Split(p, "/") {
		if s != "" {
			out = append(out, s)
		}
	}
	return out
}

// BoardFromURL is the one rule for which board a posting or listing page of a
// supported ATS belongs to, read from its host and path alone (nothing is
// fetched). It delegates to the unified adapter registry (registry.go) and
// serves `jobs ingest` (a saved search page) and `watchlist discover` (a
// posting URL from a discovery source).
//
// known is false when u's host is no ATS host with a board of its own (a
// company's careers page, an aggregator, an ATS Vani has no adapter for): not
// an error, the caller decides what such a page is. known with a non-nil err is
// an ATS host whose URL names no board (greenhouse.io with an empty path, a
// SmartRecruiters app page, a Workable "/j/{id}" shortlink); the error is the
// reason. Otherwise b is the board, without a Company.
//
// u must be an https URL with a host and no userinfo, explicit port, or
// oversized path; extracted search parameters are checked for valid UTF-8,
// control characters, and MaxSearchLen.
func BoardFromURL(u *url.URL) (b Board, known bool, err error) {
	if u == nil {
		return Board{}, false, nil
	}
	if u.User != nil {
		return Board{}, false, fmt.Errorf("the page URL must not carry userinfo")
	}
	if u.Port() != "" {
		return Board{}, false, fmt.Errorf("the page URL must not carry an explicit port")
	}
	if len(u.Path) > MaxBoardURLPathLen || len(u.EscapedPath()) > MaxBoardURLPathLen {
		return Board{}, false, fmt.Errorf("the page URL path exceeds %d bytes", MaxBoardURLPathLen)
	}
	for _, spec := range adapterSpecs {
		if spec.MatchURL == nil {
			continue
		}
		b, known, err = spec.MatchURL(u)
		if known {
			if err == nil && b.Search != "" {
				if len(b.Search) > MaxSearchLen || !utf8.ValidString(b.Search) || strings.ContainsFunc(b.Search, unicode.IsControl) {
					return Board{ATS: b.ATS}, true, fmt.Errorf("the page URL search parameter must be at most %d bytes with no control characters", MaxSearchLen)
				}
			}
			return b, true, err
		}
	}
	return Board{}, false, nil
}
