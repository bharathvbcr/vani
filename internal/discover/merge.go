package discover

import (
	"cmp"
	"context"
	"slices"
	"strings"

	"github.com/bharathvbcr/Vani/internal/posting"
	"github.com/bharathvbcr/Vani/internal/sources"
	"github.com/bharathvbcr/Vani/internal/textsim"
)

// MaxSampleTitles bounds the titles a merged board carries as examples.
const MaxSampleTitles = 3

// MinMirrorShared is the fewest postings a board must share with another for
// Merge to fold it as a mirror of that board.
const MinMirrorShared = 2

// Posting is a normalized job record returned by any discovery provider for
// profile-driven merging, title filtering, evidence scoring, and mirror folding.
type Posting struct {
	Provider   string
	Source     string
	ExternalID string
	URL        string
	Title      string
	Company    string
	Location   string
}

// PostingResult is what one PostingProvider.SearchPostings call returns.
type PostingResult struct {
	Meta     ProviderMeta
	Postings []Posting
}

// PostingProvider is a discovery provider that can return normalized posting
// records for profile-driven discovery (`watchlist discover --profile`).
type PostingProvider interface {
	Provider
	SearchPostings(ctx context.Context, q Query) (PostingResult, error)
}

// ProfileHit is one profile search's kept postings across one or more providers.
type ProfileHit struct {
	Search   string
	Postings []Posting
}

// MergedBoard is a board found by one or more profile searches.
type MergedBoard struct {
	// Board is the board as `watchlist add` would take it. On ATSs with
	// DiscoverSearch it carries every search that found it or one of its
	// Mirrors, at most sources.MaxSearches, in Hit order.
	Board sources.Board
	// Postings is the distinct results on the board across every search and
	// provider; a mirror's postings are not added.
	Postings int
	// Searches is the searches that found a result on the board or on one of
	// its Mirrors, in Hit order.
	Searches []string
	// Providers is the distinct providers that found a result on the board or
	// on one of its Mirrors, in first-seen order.
	Providers []string
	// Titles is up to MaxSampleTitles distinct result titles, first seen first.
	Titles []string
	// Evidence is the highest score Merge's evidence function gave any result
	// on the board or its Mirrors under the search that found it.
	Evidence int
	// Mirrors is the boards folded into this one because every posting they
	// list is listed by this board too (at least MinMirrorShared of them).
	Mirrors []MirrorBoard
}

// MirrorBoard is a board Merge folded into another because every posting on it
// is on the other too.
type MirrorBoard struct {
	Board    sources.Board
	Postings int
	Shared   int
	Searches []string
}

// Merged is what several profile searches found together across providers.
// Every distinct posting lands in exactly one board, one mirror, or one
// Unreadable group, so board + mirror postings + unreadable counts == Distinct.
type Merged struct {
	Boards     []MergedBoard
	Unreadable []Unreadable
	Distinct   int
	Repeated   int
	Mirrored   int
}

type mergeAgg struct {
	key         string // ATS ":" lower-case token
	first       Posting
	firstSearch string
	postings    int
	searches    []string
	providers   []string
	names       map[string]int
	order       []string
	titles      []string
	evidence    int
	prints      map[string]bool
}

func postingPrint(p Posting) string {
	title := printText(p.Title)
	if title == "" {
		return ""
	}
	return title + "\x00" + printText(p.Location)
}

func printText(s string) string { return strings.Join(strings.Fields(textsim.Fold(s)), " ") }

// ResolvePostingBoard resolves a normalized Posting into a validated
// sources.Board (with searches attached when spec.DiscoverSearch is true) or a
// stable unreadable reason.
func ResolvePostingBoard(p Posting, searches []string) (sources.Board, string) {
	if p.Provider == "" || p.Provider == "freehire" || (p.Source != "" && p.Source != p.Provider) {
		return BoardFromSource(p.Source, p.ExternalID, p.URL, searches)
	}
	var opts BoardURLOptions
	switch p.Provider {
	case "himalayas":
		opts = BoardURLOptions{
			FieldName:      "applicationLink",
			ExcludeATS:     posting.Himalayas,
			ReasonBadURL:   "the application link is not a usable https URL",
			ReasonNoBoard:  "the application link names no supported ATS board",
			ReasonBadToken: "the board token holds non-printable characters",
		}
	case "remoteok":
		opts = BoardURLOptions{
			FieldName:      "apply_url",
			ExcludeATS:     posting.RemoteOK,
			ReasonBadURL:   "the apply URL is not a usable https URL",
			ReasonNoBoard:  "the apply URL names no supported employer ATS board",
			ReasonBadToken: "the board token holds non-printable characters",
		}
	default:
		opts = BoardURLOptions{FieldName: "url"}
	}
	return BoardFromURL(p.URL, searches, opts)
}

// Merge turns several profile searches' normalized postings into distinct
// candidate boards, deduplicating repeated postings, scoring evidence, folding
// mirror boards, and ranking boards by search corroboration, evidence, and
// posting count.
func Merge(hits []ProfileHit, evidence func(search string, p Posting) int) Merged {
	boards := map[string]*mergeAgg{}
	var keys []string
	type unreadableKey struct {
		provider string
		source   string
		reason   string
	}
	unreadable := map[unreadableKey]int{}
	seen := map[string]bool{}
	searchAt := map[string]int{}
	var m Merged

	for i, h := range hits {
		if _, ok := searchAt[h.Search]; !ok {
			searchAt[h.Search] = i
		}
		var initSearches []string
		if strings.TrimSpace(h.Search) != "" {
			initSearches = []string{h.Search}
		}
		for _, p := range h.Postings {
			id := p.Provider + "\x00" + p.Source + "\x00" + p.ExternalID + "\x00" + p.URL
			b, reason := ResolvePostingBoard(p, initSearches)
			if reason != "" && strings.HasPrefix(reason, ReasonRefused) && len(initSearches) > 0 {
				if b2, reason2 := ResolvePostingBoard(p, nil); reason2 == "" {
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
				a = &mergeAgg{
					key:         key,
					first:       p,
					firstSearch: h.Search,
					names:       map[string]int{},
					prints:      map[string]bool{},
				}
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
			Board:    a.board(a.searches),
			Postings: a.postings,
			Shared:   len(a.prints),
			Searches: slices.Clone(a.searches),
		})
		for _, s := range a.searches {
			if !slices.Contains(keep.searches, s) {
				keep.searches = append(keep.searches, s)
			}
		}
		for _, pr := range a.providers {
			if !slices.Contains(keep.providers, pr) {
				keep.providers = append(keep.providers, pr)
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
		if len(a.prints) < MinMirrorShared {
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
	b, reason := ResolvePostingBoard(a.first, searches)
	if reason != "" {
		var fallback []string
		if strings.TrimSpace(a.firstSearch) != "" {
			fallback = []string{a.firstSearch}
		}
		b, reason = ResolvePostingBoard(a.first, fallback)
		if reason != "" {
			b, _ = ResolvePostingBoard(a.first, nil)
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
