package pipeline

import (
	"context"
	"fmt"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/bharathvbcr/Vani/internal/ledger"
	"github.com/bharathvbcr/Vani/internal/posting"
	"github.com/bharathvbcr/Vani/internal/resume"
	"github.com/bharathvbcr/decide"
)

// barrierScorerWorker blocks Gap until at least target workers are running Gap
// concurrently. If callers serialize on one mutex, the barrier times out and
// the test fails.
type barrierScorerWorker struct {
	target  int32
	inGap   *atomic.Int32
	peakGap *atomic.Int32
	reached chan struct{}
}

func (w *barrierScorerWorker) Gap(ctx context.Context, jd, personaID string) (resume.Gap, error) {
	cur := w.inGap.Add(1)
	for {
		old := w.peakGap.Load()
		if cur <= old || w.peakGap.CompareAndSwap(old, cur) {
			break
		}
	}
	if cur >= w.target {
		select {
		case <-w.reached:
		default:
			close(w.reached)
		}
	}
	select {
	case <-w.reached:
	case <-ctx.Done():
		w.inGap.Add(-1)
		return resume.Gap{}, ctx.Err()
	}
	w.inGap.Add(-1)
	return resume.Gap{
		CoveragePct: 82,
		MustHaves:   []resume.Coverage{{Requirement: "go", Status: "covered"}},
	}, nil
}

func (w *barrierScorerWorker) Score(ctx context.Context, jd, personaID string) (resume.Score, error) {
	return resume.Score{BlockIDs: []string{"b1", "b2"}}, nil
}

func (w *barrierScorerWorker) Close() error { return nil }

// TestAdvancePreScoreRunsConcurrentlyAcrossPool verifies that pipeline.Advance
// with Workers=4 and ScoreFirst=true executes preScore and Triager.Triage in
// parallel across a resume.Pool without stalling behind one shared mutex.
func TestAdvancePreScoreRunsConcurrentlyAcrossPool(t *testing.T) {
	const workers = 4
	led, err := ledger.Open(filepath.Join(t.TempDir(), "ledger"))
	if err != nil {
		t.Fatal(err)
	}
	defer led.Close()

	at := time.Date(2026, 12, 9, 9, 0, 0, 0, time.UTC)
	for i := range workers {
		k, err := posting.GreenhouseKey("acme", fmt.Sprintf("job-%d", i))
		if err != nil {
			t.Fatal(err)
		}
		p := posting.Posting{
			Key:         k,
			ATS:         posting.Greenhouse,
			Company:     "Acme",
			Title:       fmt.Sprintf("Engineer %d", i),
			Description: "Build distributed Go systems with strong testing and reliability.",
			PostedAt:    at.Add(time.Duration(i) * time.Minute),
		}
		if err := led.Append(context.Background(), ledger.Event{
			V: 1, At: at, Key: k, Status: posting.Live, Posting: &p,
		}); err != nil {
			t.Fatal(err)
		}
	}

	var inGap, peakGap atomic.Int32
	reached := make(chan struct{})
	pool := resume.NewPool(resume.PoolConfig{
		MaxWorkers: workers,
		Start: func(ctx context.Context, cfg resume.Config) (resume.PoolWorker, error) {
			return &barrierScorerWorker{
				target:  workers,
				inGap:   &inGap,
				peakGap: &peakGap,
				reached: reached,
			}, nil
		},
	})
	defer pool.Close()

	runner := &Runner{
		Ledger:     led,
		Triager:    &seqTriager{answers: []decide.Answer{{}}},
		Scorer:     pool,
		Explainer:  &countExplainer{},
		ScoreFirst: true,
		Now:        func() time.Time { return at.Add(time.Hour) },
	}

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	plan := AdvancePlan{
		Limit:   workers,
		Workers: workers,
		Select:  func(r ledger.Record) bool { return r.Status == posting.Live },
	}
	rep, err := Advance(ctx, plan, AdvanceDeps{
		Records: led.All(),
		Advance: runner.Advance,
	})
	if err != nil {
		t.Fatalf("Advance: %v", err)
	}
	if rep.Attempted != workers {
		t.Fatalf("attempted = %d, want %d", rep.Attempted, workers)
	}
	if peak := peakGap.Load(); peak < workers {
		t.Fatalf("peak concurrent preScore Gap calls = %d, want >= %d", peak, workers)
	}
}
