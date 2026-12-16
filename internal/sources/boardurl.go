package sources

import (
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"
)

const (
	// MaxBoardURLLen bounds the total serialized length of a URL accepted by
	// BoardFromURL.
	MaxBoardURLLen = 2048
	// MaxBoardPathLen bounds the path length of a URL accepted by BoardFromURL.
	MaxBoardPathLen = 1024
)

// ErrInvalidBoardURL is returned (wrapped) by BoardFromURL when the URL itself
// fails structural validation (non-HTTPS scheme, userinfo, explicit port,
// oversized URL/path, or invalid Board.Search query parameter).
var ErrInvalidBoardURL = errors.New("sources: invalid board URL")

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
// BoardFromURL rejects non-HTTPS schemes, opaque URLs, missing hosts, userinfo,
// explicit ports, oversized URLs or paths, and control characters or oversized
// values in Board.Search, returning an error wrapping ErrInvalidBoardURL.
func BoardFromURL(u *url.URL) (b Board, known bool, err error) {
	if u == nil {
		return Board{}, false, nil
	}
	if err := validateBoardURL(u); err != nil {
		return Board{}, false, err
	}
	for _, spec := range adapterSpecs {
		if spec.MatchURL == nil {
			continue
		}
		b, known, err = spec.MatchURL(u)
		if known {
			if err == nil && b.Search != "" {
				if serr := validateBoardParam("search", b.Search); serr != nil {
					return Board{}, true, serr
				}
			}
			return b, true, err
		}
	}
	return Board{}, false, nil
}

func validateBoardURL(u *url.URL) error {
	if !strings.EqualFold(u.Scheme, "https") || u.Opaque != "" {
		return fmt.Errorf("%w: only https URLs are allowed", ErrInvalidBoardURL)
	}
	if u.Hostname() == "" {
		return fmt.Errorf("%w: missing host", ErrInvalidBoardURL)
	}
	if u.User != nil {
		return fmt.Errorf("%w: userinfo is not allowed", ErrInvalidBoardURL)
	}
	if u.Port() != "" {
		return fmt.Errorf("%w: explicit port is not allowed", ErrInvalidBoardURL)
	}
	if len(u.String()) > MaxBoardURLLen {
		return fmt.Errorf("%w: exceeds %d bytes", ErrInvalidBoardURL, MaxBoardURLLen)
	}
	if len(u.Path) > MaxBoardPathLen || len(u.EscapedPath()) > MaxBoardPathLen {
		return fmt.Errorf("%w: path exceeds %d bytes", ErrInvalidBoardURL, MaxBoardPathLen)
	}
	return nil
}

// validateBoardParam bounds a query value a URL matcher keeps on a Board (the
// search, or a filter such as Jibe's location).
func validateBoardParam(name, s string) error {
	if len(s) > MaxSearchLen || !utf8.ValidString(s) || strings.ContainsFunc(s, unicode.IsControl) {
		return fmt.Errorf("%w: %s parameter must be at most %d bytes with no control characters", ErrInvalidBoardURL, name, MaxSearchLen)
	}
	return nil
}
