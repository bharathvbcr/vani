package discover

import (
	"errors"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"unicode"

	"github.com/bharathvbcr/Vani/internal/config"
	"github.com/bharathvbcr/Vani/internal/posting"
	"github.com/bharathvbcr/Vani/internal/sources"
	"github.com/bharathvbcr/Vani/internal/sources/srcutil"
)

// Stable unreadable reasons shared across discovery providers.
const (
	ReasonNoAdapter  = "no Vani adapter reads this source"
	ReasonBadURL     = "the posting URL is not a usable https URL"
	ReasonNoBoard    = "the posting URL names no board"
	ReasonOtherATS   = "the posting URL is on a different ATS than its source"
	ReasonBadBoardID = "the external id names no usable board"
	ReasonRefused    = "board refused: "

	maxExtractURL = 2048
)

// tokenRE is the shape of a board token taken from an external id: a plain
// slug, never a path or a query.
var tokenRE = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,99}$`)

// ExtractOptions configures how ExtractBoard maps a posting URL (and optional
// source/external ID metadata) to a validated Vani Board.
type ExtractOptions struct {
	// Source is an optional freehire-style discovery source name (e.g.
	// "greenhouse", "radancy"). When UseSourceSpec is true, ExtractBoard
	// validates via sources.LookupDiscoverSource and supports DiscoverFromURL
	// and DiscoverIDBoard fallbacks.
	Source string
	// UseSourceSpec enables freehire-style source-to-ATS matching on Source.
	UseSourceSpec bool
	// ExternalID is an optional posting ID used when Source's AdapterSpec has
	// DiscoverIDBoard: true and the URL names no board.
	ExternalID string
	// ExcludeATS, when non-empty, rejects boards matching this ATS (e.g.
	// Himalayas excludes posting.Himalayas; Remote OK excludes posting.RemoteOK).
	ExcludeATS posting.ATS
	// Searches are the discovery search terms to attach when the matched
	// adapter has AdapterSpec.DiscoverSearch == true.
	Searches []string
	// URLField is the optional field name passed to srcutil.CheckURL.
	URLField string
}

// ExtractBoard extracts and validates a Vani Board from rawURL and opts.
// It checks AdapterSpec.DiscoverSearch to attach opts.Searches (as b.Search or
// b.Searches up to sources.MaxSearches), validates with config.ValidBoard, and
// rejects non-printable tokens, board names, or hosts.
// On failure, reason is a stable, human-readable phrase suitable for Unreadable.
func ExtractBoard(rawURL string, opts ExtractOptions) (sources.Board, string) {
	b, reason := boardFromURLAndOpts(rawURL, opts)
	if reason != "" {
		return sources.Board{}, reason
	}
	if spec, ok := sources.LookupSpec(b.ATS); ok && spec.DiscoverSearch {
		SetBoardSearches(&b, opts.Searches)
	}
	if err := config.ValidBoard(b); err != nil {
		return sources.Board{}, ReasonRefused + err.Error()
	}
	if !Printable(b.Token) || !Printable(b.BoardName) || !Printable(b.Host) {
		return sources.Board{}, ReasonBadBoardID
	}
	return b, ""
}

func boardFromURLAndOpts(rawURL string, opts ExtractOptions) (sources.Board, string) {
	var spec sources.AdapterSpec
	if opts.UseSourceSpec {
		var ok bool
		spec, ok = sources.LookupDiscoverSource(opts.Source)
		if !ok {
			return sources.Board{}, ReasonNoAdapter
		}
	}
	rawURL = strings.TrimSpace(rawURL)
	if rawURL == "" || len(rawURL) > maxExtractURL {
		return sources.Board{}, ReasonBadURL
	}
	field := opts.URLField
	if field == "" {
		field = "url"
	}
	u, err := url.Parse(rawURL)
	if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil || srcutil.CheckURL(field, rawURL) != nil {
		return sources.Board{}, ReasonBadURL
	}
	fromURL, known, err := sources.BoardFromURL(u)
	if opts.UseSourceSpec {
		switch {
		case errors.Is(err, sources.ErrInvalidBoardURL):
			return sources.Board{}, ReasonBadURL
		case known && err == nil:
			if fromURL.ATS != spec.ATS {
				return sources.Board{}, ReasonOtherATS
			}
			return fromURL, ""
		case spec.DiscoverFromURL != nil:
			if db, ok := spec.DiscoverFromURL(u); ok {
				return db, ""
			}
			if !spec.DiscoverIDBoard {
				return sources.Board{}, ReasonNoBoard
			}
		case !spec.DiscoverIDBoard:
			return sources.Board{}, ReasonNoBoard
		}
		token, _, _ := strings.Cut(opts.ExternalID, ":")
		if !tokenRE.MatchString(token) {
			return sources.Board{}, ReasonBadBoardID
		}
		return sources.Board{ATS: spec.ATS, Token: token}, ""
	}
	if errors.Is(err, sources.ErrInvalidBoardURL) {
		return sources.Board{}, ReasonBadURL
	}
	if !known || err != nil || (opts.ExcludeATS != "" && fromURL.ATS == opts.ExcludeATS) {
		return sources.Board{}, ReasonNoBoard
	}
	return fromURL, ""
}

// SetBoardSearches puts the distinct non-empty searches on b, in order: one as
// b.Search, several as b.Searches, at most sources.MaxSearches.
func SetBoardSearches(b *sources.Board, searches []string) {
	var terms []string
	for _, s := range searches {
		s = strings.TrimSpace(s)
		if s != "" && !slices.ContainsFunc(terms, func(x string) bool { return strings.EqualFold(x, s) }) &&
			len(terms) < sources.MaxSearches {
			terms = append(terms, s)
		}
	}
	b.Search, b.Searches = "", nil
	switch len(terms) {
	case 0:
	case 1:
		b.Search = terms[0]
	default:
		b.Searches = terms
	}
}

// Printable reports whether s holds only characters a terminal shows as
// themselves: a token read from a URL path is percent-decoded, so it can carry
// an escape sequence that ValidBoard lets by.
func Printable(s string) bool {
	return !strings.ContainsFunc(s, func(r rune) bool { return !unicode.IsPrint(r) })
}
