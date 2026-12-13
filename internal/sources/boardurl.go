package sources

import (
	"fmt"
	"net/url"
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"
)

const (
	maxBoardURLHostLen   = 253
	maxBoardURLPathLen   = 2048
	maxBoardURLQueryLen  = 4096
	maxBoardURLSearchLen = 200
)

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

func validateBoardURLInput(u *url.URL) error {
	if !strings.EqualFold(u.Scheme, "https") || u.Opaque != "" {
		return fmt.Errorf("URL must use https")
	}
	if u.User != nil {
		return fmt.Errorf("URL must not contain userinfo")
	}
	if u.Port() != "" {
		return fmt.Errorf("URL must not specify a port")
	}
	host := u.Hostname()
	if host == "" || len(host) > maxBoardURLHostLen || !utf8.ValidString(host) || strings.ContainsFunc(host, unicode.IsControl) {
		return fmt.Errorf("URL has an invalid host")
	}
	if len(u.Path) > maxBoardURLPathLen || len(u.RawPath) > maxBoardURLPathLen {
		return fmt.Errorf("URL path exceeds %d bytes", maxBoardURLPathLen)
	}
	if !utf8.ValidString(u.Path) || !utf8.ValidString(u.RawPath) {
		return fmt.Errorf("URL path contains invalid UTF-8")
	}
	if len(u.RawQuery) > maxBoardURLQueryLen {
		return fmt.Errorf("URL query exceeds %d bytes", maxBoardURLQueryLen)
	}
	if !utf8.ValidString(u.RawQuery) || strings.ContainsFunc(u.RawQuery, unicode.IsControl) {
		return fmt.Errorf("URL query contains invalid UTF-8 or control characters")
	}
	return nil
}

func validateBoardSearch(search string) error {
	if search == "" {
		return nil
	}
	if len(search) > maxBoardURLSearchLen {
		return fmt.Errorf("search query exceeds %d bytes", maxBoardURLSearchLen)
	}
	if !utf8.ValidString(search) || strings.ContainsFunc(search, unicode.IsControl) {
		return fmt.Errorf("search query contains invalid UTF-8 or control characters")
	}
	return nil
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
// reason. Malformed URLs (non-https, userinfo, explicit port, oversized path or
// query, or control characters) are refused with known=false and a non-nil err.
// Otherwise b is the board, without a Company.
func BoardFromURL(u *url.URL) (b Board, known bool, err error) {
	if u == nil {
		return Board{}, false, nil
	}
	if err := validateBoardURLInput(u); err != nil {
		return Board{}, false, err
	}
	for _, spec := range adapterSpecs {
		if spec.MatchURL == nil {
			continue
		}
		b, known, err = spec.MatchURL(u)
		if known {
			if err == nil {
				if serr := validateBoardSearch(b.Search); serr != nil {
					return Board{ATS: b.ATS}, true, serr
				}
			}
			return b, true, err
		}
	}
	return Board{}, false, nil
}
