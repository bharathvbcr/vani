package discover

import (
	"cmp"
	"slices"
	"strings"

	"github.com/bharathvbcr/Vani/internal/sources"
	"github.com/bharathvbcr/Vani/internal/textsim"
)

// MaxSampleTitles bounds the titles a merged board carries as examples.
const MaxSampleTitles = 3

// MinMirrorShared is the fewest postings a board must share with another for
// Merge to call it a mirror of that board.
const MinMirrorShared = 2

// SearchHit is one search's kept postings across one or more providers.
type SearchHit struct {
	Search   string
	Postings []Posting
}

// MergedBoard is a board found by one or more searches across one or more
// discovery providers.
type MergedBoard struct {
	// Board is the board as `watchlist add` would take it. On adapters with
	// DiscoverSearch: true it carries every search that found it or one of its
	// Mirrors, at most sources.MaxSearches, in SearchHit order.
	Board sources.Board
	// Postings is the distinct results on the board across every search: a
	// result two searches both found counts once. A mirror's are not added.
	Postings int
	// Searches is the searches that found a result on the board or on one of
	// its Mirrors, in SearchHit order.
	Searches []string
	// Providers is the discovery providers that found a result on the board or
	// on one of its Mirrors, in encounter order.
	Providers []string
	// Titles is up to MaxSampleTitles distinct result titles, first seen first.
	Titles []string
	// Evidence is the most Merge's evidence function gave any result on the
	// board or its Mirrors, under the search that found it; zero without one.
	Evidence int
	// Mirrors is the boards folded into this one: each lists only postings
	// this board lists too (the same title and location, case and spacing
	// aside), at least MinMirrorShared of them.
	Mirrors []MirrorBoard
}

// MirrorBoard is a board Merge folded into another because every posting on
// it is on the other too.
type MirrorBoard struct {
	Board     sources.Board
	Postings  int
	Shared    int
	Searches  []string
	Providers []string
}

// Merged is what several searches found together across providers. Every
// distinct posting lands in exactly one board, one mirror, or one Unreadable
// group, so the board and mirror postings and the unreadable counts add up to
// Distinct.
type Merged struct {
	Boards     []MergedBoard
	Unreadable []Unreadable
	Distinct   int
	Repeated   int
	Mirrored   int
}

type mergeAgg struct {
	key       string // ATS ":" lower-case token
	posting   Posting
	postings  int
	searches  []string
	providers []string
	names     map[string]int
	order     []string
	titles    []string
	evidence  int
	prints    map[string]bool // postingPrint of each titled distinct result
	untitled  int             // distinct results with no title, so no print
}

func postingPrint(p Posting) string {
	title := printText(p.Title)
	if title == "" {
		return ""
	}
	return title + "\x00" + printText(p.Location)
}

func printText(s string) string { return strings.Join(strings.Fields(textsim.Fold(s)), " ") }

func extractForPosting(p Posting, searches []string) (sources.Board, string) {
	return ExtractBoard(p.URL, ExtractOptions{
		Source:        p.Source,
		UseSourceSpec: p.UseSourceSpec,
		ExternalID:    p.ExternalID,
		ExcludeATS:    p.ExcludeATS,
		Searches:      searches,
	})
}

// Merge turns several searches' normalized postings into distinct candidate
// boards, deduplicating repeated postings, crediting every search and provider,
// scoring title evidence, and folding mirror boards.
func Merge(hits []SearchHit, evidence func(search string, p Posting) int) Merged {
	type unreadableKey struct {
		provider string
		source   string
		reason   string
	}
	boards := map[string]*mergeAgg{}
	var keys []string
	unreadable := map[unreadableKey]int{}
	seen := map[string]bool{}
	searchAt := map[string]int{}
	var m Merged

	for i, h := range hits {
		if _, ok := searchAt[h.Search]; !ok {
			searchAt[h.Search] = i
		}
		for _, p := range h.Postings {
			id := p.Provider + "\x00" + p.Source + "\x00" + p.ExternalID + "\x00" + p.URL
			b, reason := extractForPosting(p, []string{h.Search})
			if strings.HasPrefix(reason, ReasonRefused) && strings.TrimSpace(h.Search) != "" {
				// If an overly long or invalid search term caused ValidBoard
				// to refuse an optional-search board (e.g. Workday), let the
				// board stand without searches.
				if b2, r2 := extractForPosting(p, nil); r2 == "" {
					b, reason = b2, ""
				}
			}
			if reason != "" {
				if !seen[id] {
					seen[id] = true
					m.Distinct++
					src := p.Source
					if src == "" {
						src = p.Provider
					}
					unreadable[unreadableKey{provider: p.Provider, source: src, reason: reason}]++
				} else {
					m.Repeated++
				}
				continue
			}
			key := canonicalBoardKey(b)
			a := boards[key]
			if a == nil {
				a = &mergeAgg{key: key, posting: p, names: map[string]int{}, prints: map[string]bool{}}
				boards[key] = a
				keys = append(keys, key)
			}
			if !slices.Contains(a.searches, h.Search) {
				a.searches = append(a.searches, h.Search)
			}
			if p.Provider != "" && !slices.Contains(a.providers, p.Provider) {
				a.providers = append(a.providers, p.Provider)
			}
			if evidence != nil {
				a.evidence = max(a.evidence, evidence(h.Search, p))
			}
			if seen[id] {
				m.Repeated++
				continue
			}
			seen[id] = true
			m.Distinct++
			a.postings++
			if pr := postingPrint(p); pr != "" {
				a.prints[pr] = true
			} else {
				a.untitled++
			}
			if p.Company != "" {
				if a.names[p.Company] == 0 {
					a.order = append(a.order, p.Company)
				}
				a.names[p.Company]++
			}
			if p.Title != "" && len(a.titles) < MaxSampleTitles && !slices.Contains(a.titles, p.Title) {
				a.titles = append(a.titles, p.Title)
			}
		}
	}

	folded := foldMirrors(boards, keys)
	mirrors := map[string][]MirrorBoard{}
	for _, k := range keys {
		into, ok := folded[k]
		if !ok {
			continue
		}
		a, keep := boards[k], boards[into]
		mirrors[into] = append(mirrors[into], MirrorBoard{
			Board:     a.board(a.searches),
			Postings:  a.postings,
			Shared:    len(a.prints),
			Searches:  slices.Clone(a.searches),
			Providers: slices.Clone(a.providers),
		})
		for _, s := range a.searches {
			if !slices.Contains(keep.searches, s) {
				keep.searches = append(keep.searches, s)
			}
		}
		for _, prov := range a.providers {
			if !slices.Contains(keep.providers, prov) {
				keep.providers = append(keep.providers, prov)
			}
		}
		keep.evidence = max(keep.evidence, a.evidence)
		m.Mirrored++
	}
	for _, k := range keys {
		if _, ok := folded[k]; ok {
			continue
		}
		a := boards[k]
		slices.SortStableFunc(a.searches, func(x, y string) int { return cmp.Compare(searchAt[x], searchAt[y]) })
		ms := mirrors[k]
		slices.SortFunc(ms, func(x, y MirrorBoard) int {
			return cmp.Or(cmp.Compare(len(y.Searches), len(x.Searches)), cmp.Compare(y.Postings, x.Postings), boardOrder(x.Board, y.Board))
		})
		m.Boards = append(m.Boards, MergedBoard{
			Board:     a.board(a.searches),
			Postings:  a.postings,
			Searches:  a.searches,
			Providers: a.providers,
			Titles:    a.titles,
			Evidence:  a.evidence,
			Mirrors:   ms,
		})
	}
	slices.SortFunc(m.Boards, func(x, y MergedBoard) int {
		return cmp.Or(
			cmp.Compare(len(y.Searches), len(x.Searches)),
			cmp.Compare(y.Evidence, x.Evidence),
			cmp.Compare(y.Postings, x.Postings),
			boardOrder(x.Board, y.Board),
		)
	})
	for k, n := range unreadable {
		m.Unreadable = append(m.Unreadable, Unreadable{
			Provider: k.provider,
			Source:   k.source,
			Reason:   k.reason,
			Count:    n,
		})
	}
	slices.SortFunc(m.Unreadable, func(x, y Unreadable) int {
		return cmp.Or(
			cmp.Compare(y.Count, x.Count),
			strings.Compare(x.Source, y.Source),
			strings.Compare(x.Reason, y.Reason),
			strings.Compare(x.Provider, y.Provider),
		)
	})
	return m
}

func foldMirrors(boards map[string]*mergeAgg, keys []string) map[string]string {
	order := slices.Clone(keys)
	slices.SortFunc(order, func(x, y string) int {
		a, b := boards[x], boards[y]
		return cmp.Or(
			cmp.Compare(len(b.prints), len(a.prints)),
			cmp.Compare(len(b.searches), len(a.searches)),
			cmp.Compare(b.evidence, a.evidence),
			cmp.Compare(b.postings, a.postings),
			strings.Compare(x, y),
		)
	})
	folded := map[string]string{}
	for i, k := range order {
		a := boards[k]
		// An untitled result matches nothing, so a board holding one cannot
		// be shown to list only what the keeper lists.
		if len(a.prints) < MinMirrorShared || a.untitled > 0 {
			continue
		}
		for _, kk := range order[:i] {
			if _, ok := folded[kk]; ok {
				continue
			}
			if keep := boards[kk]; containsAll(keep.prints, a.prints) {
				folded[k] = kk
				break
			}
		}
	}
	return folded
}

func containsAll(set, sub map[string]bool) bool {
	if len(sub) > len(set) {
		return false
	}
	for p := range sub {
		if !set[p] {
			return false
		}
	}
	return true
}

func (a *mergeAgg) board(searches []string) sources.Board {
	b, reason := extractForPosting(a.posting, searches)
	if reason != "" {
		// Filter out searches that fail validation (e.g. over MaxSearchLen),
		// falling back to no searches for optional-search boards.
		var valid []string
		for _, s := range searches {
			if _, r := extractForPosting(a.posting, []string{s}); r == "" {
				valid = append(valid, s)
			}
		}
		if len(valid) > 0 {
			b, reason = extractForPosting(a.posting, valid)
		}
		if reason != "" {
			b, _ = extractForPosting(a.posting, nil)
		}
	}
	b.Company = b.Token
	best := 0
	for _, n := range a.order {
		if a.names[n] > best {
			best, b.Company = a.names[n], n
		}
	}
	return b
}

func boardOrder(x, y sources.Board) int {
	return cmp.Or(
		cmp.Compare(x.ATS, y.ATS),
		strings.Compare(strings.ToLower(x.Token), strings.ToLower(y.Token)),
		strings.Compare(x.Token, y.Token),
	)
}
