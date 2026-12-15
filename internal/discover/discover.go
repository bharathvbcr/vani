// Package discover orchestrates multi-provider board discovery.
//
// Each Provider queries an approved external job search API through an
// explicit egress.Doer allowlist and returns validated candidate boards plus
// counts of results that could not be mapped to a Vani adapter. Run fans out
// across providers with bounded concurrency, deduplicates candidates by their
// canonical (ATS, lower-case Token) key, preserves partial results when one
// provider fails, and reports per-provider totals, caps, and unreadable counts.
package discover

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"

	"github.com/bharathvbcr/Vani/internal/posting"
	"github.com/bharathvbcr/Vani/internal/sources"
)

// Bounds on multi-provider fan-out.
const (
	MaxProviders       = 8
	DefaultConcurrency = 4
	MaxConcurrency     = 4
)

// Query is a board-discovery search sent to one or more providers.
type Query struct {
	Search    string
	Country   string
	WorkMode  string
	Seniority string
	Pages     int
}

// Candidate is a board discovered by one or more providers, ready to be
// proposed as a `vani watchlist add` command.
type Candidate struct {
	Board     sources.Board
	Postings  int
	Providers []string
}

// Unreadable groups results from a provider that could not be turned into a
// supported Vani board.
type Unreadable struct {
	Provider string
	Source   string
	Reason   string
	Count    int
}

// ProviderMeta summarizes one provider's execution: totals, caps, attribution,
// unreadable count, and any error if the provider failed.
type ProviderMeta struct {
	Name        string `json:"name"`
	Host        string `json:"host"`
	Attribution string `json:"attribution,omitempty"`
	Total       int    `json:"total"`
	Fetched     int    `json:"fetched"`
	Pages       int    `json:"pages"`
	Skipped     int    `json:"skipped"`
	Repeated    int    `json:"repeated"`
	Boards      int    `json:"boards"`
	Unreadable  int    `json:"unreadable"`
	Capped      bool   `json:"capped"`
	Stopped     string `json:"stopped,omitempty"`
	Error       string `json:"error,omitempty"`
}

// Posting is one normalized job posting returned by a discovery provider for
// profile-mode title filtering, multi-search corroboration, and mirror folding.
type Posting struct {
	// Provider is the discovery provider that returned this posting ("freehire", "himalayas", "remoteok").
	Provider string
	// Source is the provider's source label for the posting (e.g. freehire's ATS name "greenhouse",
	// or the provider name "himalayas" / "remoteok").
	Source string
	// ExternalID is the provider's unique posting identifier, used for deduplication
	// and (for freehire's DiscoverIDBoard adapters) fallback board token extraction.
	ExternalID string
	// URL is the posting's or application's https URL.
	URL string
	// Company is the cleaned company name, "" when none.
	Company string
	// Title is the cleaned posting title, "" when none.
	Title string
	// Location is the cleaned location text, "" when none.
	Location string
	// ExcludeATS, when non-empty, prevents ExtractBoard from resolving URL to this ATS.
	ExcludeATS posting.ATS
	// UseSourceSpec enables freehire-style source-to-ATS matching on Source.
	UseSourceSpec bool
}

// ProviderResult is what one Provider.Search call returns.
type ProviderResult struct {
	Meta       ProviderMeta
	Boards     []Candidate
	Unreadable []Unreadable
	Postings   []Posting
}

// Provider is a pluggable board-discovery source.
type Provider interface {
	// Name is the stable lower-case provider identifier ("freehire", "himalayas", "remoteok").
	Name() string
	// Host is the single egress host the provider contacts.
	Host() string
	// Attribution is the human-readable source credit required by the provider's terms.
	Attribution() string
	// Search queries the provider and returns validated candidate boards and unreadable counts.
	Search(ctx context.Context, q Query) (ProviderResult, error)
}

// Options configures Run.
type Options struct {
	// MaxConcurrency caps simultaneous provider requests (1..MaxConcurrency).
	// Zero defaults to DefaultConcurrency.
	MaxConcurrency int
}

// AggregateResult is the merged, deduplicated output of Run across all providers.
type AggregateResult struct {
	Boards     []Candidate
	Unreadable []Unreadable
	Providers  []ProviderMeta
	Total      int
	Fetched    int
	Pages      int
	Skipped    int
	Repeated   int
	Capped     bool
	Stopped    string
}

// Run executes q across providers with bounded concurrency, deduplicates
// candidate boards by canonical (ATS, lower-case Token), and preserves partial
// results when at least one provider succeeds. If every provider fails or ctx
// is canceled, Run returns an error.
func Run(ctx context.Context, providers []Provider, q Query, opts Options) (AggregateResult, error) {
	if err := ctx.Err(); err != nil {
		return AggregateResult{}, err
	}
	if len(providers) == 0 {
		return AggregateResult{}, errors.New("discover: at least one provider is required")
	}
	if len(providers) > MaxProviders {
		return AggregateResult{}, fmt.Errorf("discover: %d providers exceeds limit %d", len(providers), MaxProviders)
	}
	conc := opts.MaxConcurrency
	if conc <= 0 {
		conc = DefaultConcurrency
	}
	if conc > MaxConcurrency {
		conc = MaxConcurrency
	}
	if conc > len(providers) {
		conc = len(providers)
	}

	type outcome struct {
		res ProviderResult
		err error
	}
	outcomes := make([]outcome, len(providers))
	sem := make(chan struct{}, conc)
	var wg sync.WaitGroup
	for i, p := range providers {
		if p == nil {
			outcomes[i].err = errors.New("discover: nil provider")
			continue
		}
		wg.Add(1)
		go func(idx int, prov Provider) {
			defer wg.Done()
			select {
			case sem <- struct{}{}:
				defer func() { <-sem }()
			case <-ctx.Done():
				outcomes[idx].err = ctx.Err()
				return
			}
			res, err := prov.Search(ctx, q)
			outcomes[idx] = outcome{res: res, err: err}
		}(i, p)
	}
	wg.Wait()

	if err := ctx.Err(); err != nil {
		return AggregateResult{}, err
	}

	var agg AggregateResult
	agg.Providers = make([]ProviderMeta, len(providers))

	type boardAgg struct {
		board     sources.Board
		postings  int
		providers []string
	}
	byKey := map[string]*boardAgg{}
	var boardKeys []string

	type unreadableKey struct {
		provider string
		source   string
		reason   string
	}
	unreadableCounts := map[unreadableKey]int{}

	var (
		succeeded int
		firstErr  error
		stopped   []string
	)

	for i, p := range providers {
		out := outcomes[i]
		name, host, attr := "", "", ""
		if p != nil {
			name, host, attr = p.Name(), p.Host(), p.Attribution()
		}
		if out.err != nil {
			if firstErr == nil {
				firstErr = out.err
			}
			agg.Providers[i] = ProviderMeta{
				Name:        name,
				Host:        host,
				Attribution: attr,
				Error:       out.err.Error(),
			}
			continue
		}
		succeeded++
		meta := out.res.Meta
		if meta.Name == "" {
			meta.Name = name
		}
		if meta.Host == "" {
			meta.Host = host
		}
		if meta.Attribution == "" {
			meta.Attribution = attr
		}
		meta.Boards = len(out.res.Boards)
		unreadableSum := 0
		for _, u := range out.res.Unreadable {
			unreadableSum += u.Count
			prov := u.Provider
			if prov == "" {
				prov = meta.Name
			}
			unreadableCounts[unreadableKey{provider: prov, source: u.Source, reason: u.Reason}] += u.Count
		}
		meta.Unreadable = unreadableSum
		agg.Providers[i] = meta

		agg.Total += meta.Total
		agg.Fetched += meta.Fetched
		agg.Pages += meta.Pages
		agg.Skipped += meta.Skipped
		agg.Repeated += meta.Repeated
		if meta.Capped {
			agg.Capped = true
		}
		if meta.Stopped != "" {
			if len(providers) == 1 {
				stopped = append(stopped, meta.Stopped)
			} else {
				stopped = append(stopped, meta.Name+": "+meta.Stopped)
			}
		}

		for _, c := range out.res.Boards {
			key := canonicalBoardKey(c.Board)
			a := byKey[key]
			if a == nil {
				a = &boardAgg{board: c.Board}
				byKey[key] = a
				boardKeys = append(boardKeys, key)
			} else {
				mergeBoardMeta(&a.board, c.Board)
			}
			a.postings += c.Postings
			provs := c.Providers
			if len(provs) == 0 && meta.Name != "" {
				provs = []string{meta.Name}
			}
			for _, pn := range provs {
				if pn != "" && !slices.Contains(a.providers, pn) {
					a.providers = append(a.providers, pn)
				}
			}
		}
	}

	if succeeded == 0 {
		return agg, firstErr
	}

	agg.Stopped = strings.Join(stopped, "; ")
	agg.Boards = make([]Candidate, 0, len(boardKeys))
	for _, k := range boardKeys {
		a := byKey[k]
		agg.Boards = append(agg.Boards, Candidate{
			Board:     a.board,
			Postings:  a.postings,
			Providers: a.providers,
		})
	}
	slices.SortFunc(agg.Boards, func(x, y Candidate) int {
		return cmp.Or(
			cmp.Compare(y.Postings, x.Postings),
			cmp.Compare(x.Board.ATS, y.Board.ATS),
			strings.Compare(strings.ToLower(x.Board.Token), strings.ToLower(y.Board.Token)),
			strings.Compare(x.Board.Token, y.Board.Token),
		)
	})

	agg.Unreadable = make([]Unreadable, 0, len(unreadableCounts))
	for k, n := range unreadableCounts {
		agg.Unreadable = append(agg.Unreadable, Unreadable{
			Provider: k.provider,
			Source:   k.source,
			Reason:   k.reason,
			Count:    n,
		})
	}
	slices.SortFunc(agg.Unreadable, func(x, y Unreadable) int {
		return cmp.Or(
			cmp.Compare(y.Count, x.Count),
			strings.Compare(x.Source, y.Source),
			strings.Compare(x.Reason, y.Reason),
			strings.Compare(x.Provider, y.Provider),
		)
	})

	return agg, nil
}

func canonicalBoardKey(b sources.Board) string {
	return string(b.ATS) + ":" + strings.ToLower(b.Token)
}

func mergeBoardMeta(dst *sources.Board, src sources.Board) {
	if (dst.Company == "" || strings.EqualFold(dst.Company, dst.Token)) && src.Company != "" && !strings.EqualFold(src.Company, src.Token) {
		dst.Company = src.Company
	}
	if dst.Host == "" && src.Host != "" {
		dst.Host = src.Host
	}
	if dst.BoardName == "" && src.BoardName != "" {
		dst.BoardName = src.BoardName
	}
	if dst.Region == "" && src.Region != "" {
		dst.Region = src.Region
	}
	if dst.Search == "" && src.Search != "" {
		dst.Search = src.Search
	}
	if len(dst.Searches) == 0 && len(src.Searches) > 0 {
		dst.Searches = slices.Clone(src.Searches)
	}
}
