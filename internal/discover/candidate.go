package discover

import (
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

// MaxURL bounds an untrusted posting or application URL inspected by board
// discovery.
const MaxURL = 2048

// Stable reasons why a discovery result could not be converted into a board.
const (
	ReasonNoAdapter  = "no Vani adapter reads this source"
	ReasonBadURL     = "the posting URL is not a usable https URL"
	ReasonNoBoard    = "the posting URL names no board"
	ReasonOtherATS   = "the posting URL is on a different ATS than its source"
	ReasonBadBoardID = "the external id names no usable board"
	ReasonRefused    = "board refused: "
)

// externalIDTokenRE is the shape of a board token taken from a discovery
// external_id prefix ("{token}:{id}"): a plain slug, never a path or query.
var externalIDTokenRE = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,99}$`)

// BoardURLOptions configures BoardFromURL for URL-only discovery providers
// (such as Himalayas and Remote OK).
type BoardURLOptions struct {
	// FieldName names the source URL field for srcutil.CheckURL diagnostics.
	FieldName string
	// ExcludeATS, when non-empty, rejects boards matching the provider's own
	// ATS (e.g. a Himalayas applicationLink pointing back to himalayas.app).
	ExcludeATS posting.ATS
	// ReasonBadURL, ReasonNoBoard, and ReasonBadToken override the default
	// reason strings when non-empty.
	ReasonBadURL   string
	ReasonNoBoard  string
	ReasonBadToken string
}

// BoardFromURL parses rawLink into a validated sources.Board, applies
// spec.DiscoverSearch from internal/sources/registry.go, validates with
// config.ValidBoard, and enforces printable board fields.
func BoardFromURL(rawLink string, searches []string, opts BoardURLOptions) (sources.Board, string) {
	badURL := opts.ReasonBadURL
	if badURL == "" {
		badURL = ReasonBadURL
	}
	noBoard := opts.ReasonNoBoard
	if noBoard == "" {
		noBoard = ReasonNoBoard
	}
	badToken := opts.ReasonBadToken
	if badToken == "" {
		badToken = ReasonBadBoardID
	}
	field := opts.FieldName
	if field == "" {
		field = "url"
	}

	rawLink = strings.TrimSpace(rawLink)
	if rawLink == "" || len(rawLink) > MaxURL {
		return sources.Board{}, badURL
	}
	u, err := url.Parse(rawLink)
	if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil || srcutil.CheckURL(field, rawLink) != nil {
		return sources.Board{}, badURL
	}
	b, known, err := sources.BoardFromURL(u)
	if !known || err != nil || (opts.ExcludeATS != "" && b.ATS == opts.ExcludeATS) {
		return sources.Board{}, noBoard
	}
	return FinalizeBoard(b, searches, badToken)
}

// BoardFromSource maps a source-tagged discovery result (such as freehire.me)
// through the unified adapter registry: LookupDiscoverSource, BoardFromURL,
// spec.DiscoverFromURL, optional spec.DiscoverIDBoard fallback, and
// FinalizeBoard.
func BoardFromSource(source, externalID, rawURL string, searches []string) (sources.Board, string) {
	b, reason := boardOfSource(source, externalID, rawURL)
	if reason != "" {
		return b, reason
	}
	return FinalizeBoard(b, searches, ReasonBadBoardID)
}

func boardOfSource(source, externalID, rawURL string) (b sources.Board, reason string) {
	spec, ok := sources.LookupDiscoverSource(source)
	if !ok {
		return b, ReasonNoAdapter
	}
	u, err := url.Parse(rawURL)
	if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil {
		return b, ReasonBadURL
	}
	fromURL, known, err := sources.BoardFromURL(u)
	switch {
	case known && err == nil:
		if fromURL.ATS != spec.ATS {
			return b, ReasonOtherATS
		}
		return fromURL, ""
	case spec.DiscoverFromURL != nil:
		if db, ok := spec.DiscoverFromURL(u); ok {
			return db, ""
		}
		if !spec.DiscoverIDBoard {
			return b, ReasonNoBoard
		}
	case !spec.DiscoverIDBoard:
		return b, ReasonNoBoard
	}
	token, _, _ := strings.Cut(externalID, ":")
	if !externalIDTokenRE.MatchString(token) {
		return b, ReasonBadBoardID
	}
	return sources.Board{ATS: spec.ATS, Token: token}, ""
}

// FinalizeBoard attaches searches when spec.DiscoverSearch is true in the
// adapter registry, validates b with config.ValidBoard, and verifies that
// Token, BoardName, and Host contain only printable runes.
func FinalizeBoard(b sources.Board, searches []string, badTokenReason string) (sources.Board, string) {
	if badTokenReason == "" {
		badTokenReason = ReasonBadBoardID
	}
	if spec, ok := sources.LookupSpec(b.ATS); ok && spec.DiscoverSearch {
		SetBoardSearches(&b, searches)
	}
	if err := config.ValidBoard(b); err != nil {
		return b, ReasonRefused + err.Error()
	}
	if !Printable(b.Token) || !Printable(b.BoardName) || !Printable(b.Host) {
		return b, badTokenReason
	}
	return b, ""
}

// SetBoardSearches sets distinct non-empty search terms on b in order: one as
// Search, multiple as Searches, capped at sources.MaxSearches.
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

// Printable reports whether s contains only printable Unicode runes. Tokens
// read from URL paths are percent-decoded and could otherwise carry control or
// bidi-override characters past config.ValidBoard.
func Printable(s string) bool {
	return !strings.ContainsFunc(s, func(r rune) bool { return !unicode.IsPrint(r) })
}
