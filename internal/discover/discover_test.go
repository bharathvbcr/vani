package discover

import (
	"context"
	"errors"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/bharathvbcr/Vani/internal/posting"
	"github.com/bharathvbcr/Vani/internal/sources"
)

type stubProvider struct {
	name string
	host string
	attr string
	fn   func(ctx context.Context, q Query) (ProviderResult, error)
}

func (s stubProvider) Name() string        { return s.name }
func (s stubProvider) Host() string        { return s.host }
func (s stubProvider) Attribution() string { return s.attr }
func (s stubProvider) Search(ctx context.Context, q Query) (ProviderResult, error) {
	return s.fn(ctx, q)
}

func TestRunDeduplicatesByCanonicalKeyAndSumsPostings(t *testing.T) {
	p1 := stubProvider{
		name: "freehire",
		host: "freehire.me",
		attr: "freehire.me",
		fn: func(ctx context.Context, q Query) (ProviderResult, error) {
			return ProviderResult{
				Meta: ProviderMeta{Total: 10, Fetched: 5, Pages: 1, Capped: true},
				Boards: []Candidate{
					{Board: sources.Board{ATS: posting.Greenhouse, Token: "Acme", Company: "Acme"}, Postings: 2, Providers: []string{"freehire"}},
					{Board: sources.Board{ATS: posting.Lever, Token: "beta", Company: "Beta"}, Postings: 1, Providers: []string{"freehire"}},
				},
				Unreadable: []Unreadable{
					{Source: "jazzhr", Reason: "no adapter", Count: 2},
				},
			}, nil
		},
	}
	p2 := stubProvider{
		name: "himalayas",
		host: "himalayas.app",
		attr: "Himalayas",
		fn: func(ctx context.Context, q Query) (ProviderResult, error) {
			return ProviderResult{
				Meta: ProviderMeta{Total: 4, Fetched: 4, Pages: 1, Capped: false},
				Boards: []Candidate{
					// Same canonical key (greenhouse:acme), different case.
					{Board: sources.Board{ATS: posting.Greenhouse, Token: "acme", Company: "Acme Inc"}, Postings: 3, Providers: []string{"himalayas"}},
					{Board: sources.Board{ATS: posting.Ashby, Token: "gamma", Company: "Gamma"}, Postings: 4, Providers: []string{"himalayas"}},
				},
				Unreadable: []Unreadable{
					{Source: "himalayas", Reason: "no supported ATS", Count: 1},
				},
			}, nil
		},
	}

	agg, err := Run(context.Background(), []Provider{p1, p2}, Query{Search: "ml engineer"}, Options{})
	if err != nil {
		t.Fatalf("Run failed: %v", err)
	}
	if len(agg.Providers) != 2 {
		t.Fatalf("providers = %d, want 2", len(agg.Providers))
	}
	if agg.Providers[0].Name != "freehire" || agg.Providers[0].Boards != 2 || agg.Providers[0].Unreadable != 2 || !agg.Providers[0].Capped {
		t.Errorf("provider[0] meta = %+v", agg.Providers[0])
	}
	if agg.Providers[1].Name != "himalayas" || agg.Providers[1].Boards != 2 || agg.Providers[1].Unreadable != 1 || agg.Providers[1].Capped {
		t.Errorf("provider[1] meta = %+v", agg.Providers[1])
	}
	if !agg.Capped || agg.Total != 14 || agg.Fetched != 9 || agg.Pages != 2 {
		t.Errorf("aggregate totals = %+v", agg)
	}
	if len(agg.Boards) != 3 {
		t.Fatalf("boards = %d, want 3 deduplicated boards: %+v", len(agg.Boards), agg.Boards)
	}
	// Ranked by postings descending: greenhouse/Acme (5), ashby/gamma (4), lever/beta (1).
	if agg.Boards[0].Board.ATS != posting.Greenhouse || agg.Boards[0].Postings != 5 || !slices.Equal(agg.Boards[0].Providers, []string{"freehire", "himalayas"}) {
		t.Errorf("boards[0] = %+v, want greenhouse/Acme postings=5 providers=[freehire himalayas]", agg.Boards[0])
	}
	if agg.Boards[1].Board.ATS != posting.Ashby || agg.Boards[1].Postings != 4 {
		t.Errorf("boards[1] = %+v, want ashby/gamma postings=4", agg.Boards[1])
	}
	if agg.Boards[2].Board.ATS != posting.Lever || agg.Boards[2].Postings != 1 {
		t.Errorf("boards[2] = %+v, want lever/beta postings=1", agg.Boards[2])
	}
}

func TestRunPreservesPartialResultsWhenOneProviderFails(t *testing.T) {
	failErr := errors.New("HTTP 429 rate limited")
	p1 := stubProvider{
		name: "freehire",
		host: "freehire.me",
		fn: func(ctx context.Context, q Query) (ProviderResult, error) {
			return ProviderResult{}, failErr
		},
	}
	p2 := stubProvider{
		name: "remoteok",
		host: "remoteok.com",
		fn: func(ctx context.Context, q Query) (ProviderResult, error) {
			return ProviderResult{
				Meta: ProviderMeta{Total: 1, Fetched: 10, Pages: 1},
				Boards: []Candidate{
					{Board: sources.Board{ATS: posting.Ashby, Token: "linear", Company: "Linear"}, Postings: 1},
				},
			}, nil
		},
	}

	agg, err := Run(context.Background(), []Provider{p1, p2}, Query{Search: "go"}, Options{})
	if err != nil {
		t.Fatalf("partial failure should succeed when another provider returns boards: %v", err)
	}
	if agg.Providers[0].Error == "" || agg.Providers[1].Error != "" {
		t.Errorf("provider errors = %+v", agg.Providers)
	}
	if len(agg.Boards) != 1 || agg.Boards[0].Board.Token != "linear" {
		t.Errorf("boards = %+v, want linear", agg.Boards)
	}
}

func TestRunFailsWhenAllProvidersFail(t *testing.T) {
	errBoom := errors.New("boom")
	p1 := stubProvider{
		name: "freehire",
		host: "freehire.me",
		fn:   func(ctx context.Context, q Query) (ProviderResult, error) { return ProviderResult{}, errBoom },
	}
	agg, err := Run(context.Background(), []Provider{p1}, Query{Search: "go"}, Options{})
	if !errors.Is(err, errBoom) {
		t.Fatalf("err = %v, want %v", err, errBoom)
	}
	if len(agg.Providers) != 1 || agg.Providers[0].Error == "" {
		t.Errorf("provider meta = %+v", agg.Providers)
	}
}

func TestRunBoundsConcurrencyAndRespectsCancellation(t *testing.T) {
	var inFlight, maxSeen atomic.Int32
	mk := func(name string) Provider {
		return stubProvider{
			name: name,
			host: name + ".example",
			fn: func(ctx context.Context, q Query) (ProviderResult, error) {
				cur := inFlight.Add(1)
				for {
					prev := maxSeen.Load()
					if cur <= prev || maxSeen.CompareAndSwap(prev, cur) {
						break
					}
				}
				time.Sleep(15 * time.Millisecond)
				inFlight.Add(-1)
				return ProviderResult{Meta: ProviderMeta{Pages: 1}}, nil
			},
		}
	}
	providers := []Provider{mk("p1"), mk("p2"), mk("p3"), mk("p4"), mk("p5")}
	if _, err := Run(context.Background(), providers, Query{Search: "go"}, Options{MaxConcurrency: 2}); err != nil {
		t.Fatalf("Run: %v", err)
	}
	if got := maxSeen.Load(); got > 2 {
		t.Errorf("max concurrent providers = %d, want <= 2", got)
	}

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := Run(ctx, providers[:1], Query{Search: "go"}, Options{}); !errors.Is(err, context.Canceled) {
		t.Errorf("canceled ctx err = %v, want context.Canceled", err)
	}
}
