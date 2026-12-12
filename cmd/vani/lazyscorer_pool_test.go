package main

import (
	"context"
	"fmt"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/bharathvbcr/Vani/internal/config"
	"github.com/bharathvbcr/Vani/internal/ledger"
	"github.com/bharathvbcr/Vani/internal/posting"
	"github.com/bharathvbcr/Vani/internal/resume"
)

// parallelBarrierClient blocks Gap until target concurrent calls are active,
// failing with ctx.Err() if callers serialize on one shared mutex.
type parallelBarrierClient struct {
	target  int32
	inGap   *atomic.Int32
	peakGap *atomic.Int32
	reached chan struct{}
	closed  atomic.Int32
}

func (c *parallelBarrierClient) Gap(ctx context.Context, jd, persona string) (resume.Gap, error) {
	cur := c.inGap.Add(1)
	for {
		old := c.peakGap.Load()
		if cur <= old || c.peakGap.CompareAndSwap(old, cur) {
			break
		}
	}
	if cur >= c.target {
		select {
		case <-c.reached:
		default:
			close(c.reached)
		}
	}
	select {
	case <-c.reached:
	case <-ctx.Done():
		c.inGap.Add(-1)
		return resume.Gap{}, ctx.Err()
	}
	c.inGap.Add(-1)
	return resume.Gap{
		CoveragePct: 78,
		MustHaves:   []resume.Coverage{{Requirement: "go", Status: "covered"}},
	}, nil
}

func (c *parallelBarrierClient) Score(ctx context.Context, jd, persona string) (resume.Score, error) {
	return resume.Score{BlockIDs: []string{"b1"}}, nil
}

func (c *parallelBarrierClient) Close() error {
	c.closed.Add(1)
	return nil
}

func TestWiredLazyScorerPoolSizing(t *testing.T) {
	cases := []struct {
		name string
		adv  int
		maxW int
		want int
	}{
		{"default_advance_concurrency", 0, 0, config.DefaultAdvanceConcurrency},
		{"explicit_advance_concurrency", 6, 0, 6},
		{"devprism_max_workers_override", 6, 2, 2},
		{"single_worker", 1, 0, 1},
		{"capped_at_max", 0, config.MaxAdvanceConcurrency + 4, config.MaxAdvanceConcurrency},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			w := &wired{
				cfg: config.Config{
					AdvanceConcurrency: tc.adv,
					DevPrism: config.DevPrism{
						Binary:     "/usr/local/bin/devprism",
						ToolsHash:  "abc",
						MaxWorkers: tc.maxW,
					},
				},
			}
			s := w.lazyScorer()
			if s.maxWorkers != tc.want {
				t.Fatalf("lazyScorer.maxWorkers = %d, want %d", s.maxWorkers, tc.want)
			}
		})
	}
}

func TestLazyScorerPoolRescoreConcurrent(t *testing.T) {
	const workers = 4
	seeds := make([]rescoreSeed, 0, workers)
	for i := range workers {
		seeds = append(seeds, rescoreSeed{
			id:   fmt.Sprintf("%d", i+1),
			st:   posting.Explained,
			desc: "Go backend engineer with distributed systems experience.",
		})
	}
	l := rescoreLedger(t, seeds)

	var inGap, peakGap atomic.Int32
	reached := make(chan struct{})
	var cmu sync.Mutex
	var clients []*parallelBarrierClient
	var starts atomic.Int32

	s := &lazyScorer{
		maxWorkers: workers,
		start: func(ctx context.Context, cfg resume.Config) (scorerClient, error) {
			starts.Add(1)
			c := &parallelBarrierClient{
				target:  workers,
				inGap:   &inGap,
				peakGap: &peakGap,
				reached: reached,
			}
			cmu.Lock()
			clients = append(clients, c)
			cmu.Unlock()
			return c, nil
		},
	}
	runner := rescoreRunner(l, s)

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	rep, err := rescoreWith(ctx, l, workers, workers, runner.Rescore, func(string, ...any) {})
	if err != nil {
		t.Fatalf("rescoreWith: %v", err)
	}
	if rep.Rescored != workers {
		t.Fatalf("rescored = %d, want %d", rep.Rescored, workers)
	}
	if peakGap.Load() < workers {
		t.Fatalf("peak concurrent Gap calls = %d, want >= %d", peakGap.Load(), workers)
	}
	if err := s.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if err := s.Close(); err != nil {
		t.Fatalf("second Close: %v", err)
	}
	for i, c := range clients {
		if c.closed.Load() != 1 {
			t.Fatalf("client %d closed %d times, want 1", i, c.closed.Load())
		}
	}
}

func TestLazyScorerPoolRescoreCoverageConcurrent(t *testing.T) {
	const workers = 4
	l, err := ledger.Open(filepath.Join(t.TempDir(), "ledger"))
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()

	at := time.Date(2026, 12, 9, 9, 0, 0, 0, time.UTC)
	for i := range workers {
		k, err := posting.GreenhouseKey("acme", fmt.Sprintf("cov-%d", i+1))
		if err != nil {
			t.Fatal(err)
		}
		p := posting.Posting{
			Key:         k,
			ATS:         posting.Greenhouse,
			Company:     "Acme",
			Title:       fmt.Sprintf("Engineer %d", i+1),
			Description: "Go backend engineer with distributed systems experience.",
			PostedAt:    at.Add(time.Duration(i) * time.Minute),
		}
		if err := l.Append(context.Background(), ledger.Event{
			V: 1, At: at, Key: k, Status: posting.Explained, Posting: &p,
			Annotations: map[string]string{
				ledger.AnnExplanation:     "fit",
				ledger.AnnCoverageUnknown: ledger.CoverageNoMustHaves,
			},
		}); err != nil {
			t.Fatal(err)
		}
	}

	var inGap, peakGap atomic.Int32
	reached := make(chan struct{})
	s := &lazyScorer{
		maxWorkers: workers,
		start: func(ctx context.Context, cfg resume.Config) (scorerClient, error) {
			return &parallelBarrierClient{
				target:  workers,
				inGap:   &inGap,
				peakGap: &peakGap,
				reached: reached,
			}, nil
		},
	}
	defer s.Close()
	runner := rescoreRunner(l, s)

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	rep, err := rescoreCoverageWith(ctx, l, workers, workers, runner.RescoreUnknown, func(string, ...any) {})
	if err != nil {
		t.Fatalf("rescoreCoverageWith: %v", err)
	}
	if rep.Measured != workers {
		t.Fatalf("measured = %d, want %d", rep.Measured, workers)
	}
	if peakGap.Load() < workers {
		t.Fatalf("peak concurrent Gap calls = %d, want >= %d", peakGap.Load(), workers)
	}
}
