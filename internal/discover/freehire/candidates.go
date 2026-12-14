package freehire

import (
	"cmp"
	"errors"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"unicode"

	"github.com/bharathvbcr/Vani/internal/config"
	"github.com/bharathvbcr/Vani/internal/sources"
)

// Discovery source-to-ATS mappings, external_id fallback flags, custom-domain
// URL matchers, and search-attachment flags all live in the unified adapter
// registry (internal/sources/registry.go).

// Why a result's board could not be named. Each is a stable phrase the CLI
// prints and tests match.
const (
	ReasonNoAdapter  = "no Vani adapter reads this source"
	ReasonBadURL     = "the posting URL is not a usable https URL"
	ReasonNoBoard    = "the posting URL names no board"
	ReasonOtherATS   = "the posting URL is on a different ATS than its source"
	ReasonBadBoardID = "the external id names no usable board"
	reasonRefused    = "board refused: "
)

// Candidate is a board some results were found on, ready for `watchlist add`.
type Candidate struct {
	// Board is the board as `watchlist add` would take it: ATS, Token, Host,
	// BoardName, Region and, for Workday and Oracle HCM, the Search.
	Board sources.Board
	// Postings is how many results were on this board.
	Postings int
}

// Unreadable is a group of results Vani cannot turn into a board: the source
// name (freehire's) and why, with how many results.
type Unreadable struct {
	Source string
	Reason string
	Count  int
}

// Candidates is the boards a search found and what could not be named, in
// stable order: Candidates by Postings descending then ATS and token,
// Unreadable by Count descending then source and reason. Every result lands in
// exactly one of the two, so the counts add up to len(jobs).
type Candidates struct {
	Boards     []Candidate
	Unreadable []Unreadable
}

// tokenRE is the shape of a board token taken from an external id: a plain
// slug, never a path or a query.
var tokenRE = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,99}$`)

// Boards turns validated results into distinct candidate boards. search is the
// text the results were found with, attached to the boards that need one
// (searchesBoard). A board's company is the name most of its results carry
// (the first seen on a tie), or its token when none carries one.
func Boards(jobs []Job, search string) Candidates {
	type agg struct {
		board    sources.Board
		postings int
		names    map[string]int
		order    []string
	}
	boards := map[string]*agg{}
	var keys []string
	unreadable := map[[2]string]int{}
	for _, j := range jobs {
		b, reason := readBoard(j, []string{search})
		if reason != "" {
			unreadable[[2]string{j.Source, reason}]++
			continue
		}
		key := string(b.ATS) + ":" + strings.ToLower(b.Token)
		a := boards[key]
		if a == nil {
			a = &agg{board: b, names: map[string]int{}}
			boards[key] = a
			keys = append(keys, key)
		}
		a.postings++
		if j.Company != "" {
			if a.names[j.Company] == 0 {
				a.order = append(a.order, j.Company)
			}
			a.names[j.Company]++
		}
	}
	var out Candidates
	for _, k := range keys {
		a := boards[k]
		a.board.Company = a.board.Token
		best := 0
		for _, n := range a.order {
			if a.names[n] > best {
				best, a.board.Company = a.names[n], n
			}
		}
		out.Boards = append(out.Boards, Candidate{Board: a.board, Postings: a.postings})
	}
	slices.SortFunc(out.Boards, func(x, y Candidate) int {
		return cmp.Or(
			cmp.Compare(y.Postings, x.Postings),
			cmp.Compare(x.Board.ATS, y.Board.ATS),
			strings.Compare(strings.ToLower(x.Board.Token), strings.ToLower(y.Board.Token)),
			strings.Compare(x.Board.Token, y.Board.Token),
		)
	})
	for k, n := range unreadable {
		out.Unreadable = append(out.Unreadable, Unreadable{Source: k[0], Reason: k[1], Count: n})
	}
	slices.SortFunc(out.Unreadable, func(x, y Unreadable) int {
		return cmp.Or(cmp.Compare(y.Count, x.Count), strings.Compare(x.Source, y.Source), strings.Compare(x.Reason, y.Reason))
	})
	return out
}

// readBoard is the board a result is on, ready for `watchlist add`, or why it
// cannot be (reason): boardOf, the searches attached where the board takes
// them (searchesBoard; one becomes Search, several Searches, at most
// sources.MaxSearches), then config.ValidBoard and a printable check.
func readBoard(j Job, searches []string) (sources.Board, string) {
	b, reason := boardOf(j)
	if reason != "" {
		return b, reason
	}
	if spec, ok := sources.LookupSpec(b.ATS); ok && spec.DiscoverSearch {
		setSearches(&b, searches)
	}
	if err := config.ValidBoard(b); err != nil {
		return b, reasonRefused + err.Error()
	}
	if !printable(b.Token) || !printable(b.BoardName) || !printable(b.Host) {
		return b, ReasonBadBoardID
	}
	return b, ""
}

// setSearches puts the distinct non-empty searches on b, in order: one as
// Search, several as Searches, at most sources.MaxSearches.
func setSearches(b *sources.Board, searches []string) {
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

// boardOf names the board a result is on, or says why it cannot (reason).
func boardOf(j Job) (b sources.Board, reason string) {
	spec, ok := sources.LookupDiscoverSource(j.Source)
	if !ok {
		return b, ReasonNoAdapter
	}
	u, err := url.Parse(j.URL)
	if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil {
		return b, ReasonBadURL
	}
	fromURL, known, err := sources.BoardFromURL(u)
	switch {
	case errors.Is(err, sources.ErrInvalidBoardURL):
		return b, ReasonBadURL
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
	token, _, _ := strings.Cut(j.ExternalID, ":")
	if !tokenRE.MatchString(token) {
		return b, ReasonBadBoardID
	}
	return sources.Board{ATS: spec.ATS, Token: token}, ""
}

// printable is whether s holds only characters a terminal shows as themselves:
// a token read from a URL path is percent-decoded, so it can carry an escape
// sequence that ValidBoard, which only guards what a request needs, lets by.
func printable(s string) bool {
	return !strings.ContainsFunc(s, func(r rune) bool { return !unicode.IsPrint(r) })
}
