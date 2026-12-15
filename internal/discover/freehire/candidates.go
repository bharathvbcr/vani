package freehire

import (
	"cmp"
	"slices"
	"strings"

	"github.com/bharathvbcr/Vani/internal/discover"
	"github.com/bharathvbcr/Vani/internal/sources"
)

// Discovery source-to-ATS mappings, external_id fallback flags, custom-domain
// URL matchers, and search-attachment flags all live in the unified adapter
// registry (internal/sources/registry.go), and URL-to-board extraction lives
// in internal/discover.

// Why a result's board could not be named. Each is a stable phrase the CLI
// prints and tests match.
const (
	ReasonNoAdapter  = discover.ReasonNoAdapter
	ReasonBadURL     = discover.ReasonBadURL
	ReasonNoBoard    = discover.ReasonNoBoard
	ReasonOtherATS   = discover.ReasonOtherATS
	ReasonBadBoardID = discover.ReasonBadBoardID
	reasonRefused    = discover.ReasonRefused
)

// Candidate is a board some results were found on, ready for `watchlist add`.
type Candidate struct {
	// Board is the board as `watchlist add` would take it: ATS, Token, Host,
	// BoardName, Region and, for DiscoverSearch adapters, the Search.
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

// Boards turns validated results into distinct candidate boards. search is the
// text the results were found with, attached to the boards that need one
// (AdapterSpec.DiscoverSearch). A board's company is the name most of its
// results carry (the first seen on a tie), or its token when none carries one.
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

func readBoard(j Job, searches []string) (sources.Board, string) {
	return discover.ExtractBoard(j.URL, discover.ExtractOptions{
		Source:        j.Source,
		UseSourceSpec: true,
		ExternalID:    j.ExternalID,
		Searches:      searches,
	})
}
