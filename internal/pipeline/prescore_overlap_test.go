package pipeline

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/bharathvbcr/Vani/internal/ledger"
	"github.com/bharathvbcr/Vani/internal/posting"
	"github.com/bharathvbcr/Vani/internal/resume"
	"github.com/bharathvbcr/decide"
)

// barrierTriager waits until target concurrent workers have entered Triage
// before releasing them all, proving workers dispatch Triage in parallel.
type barrierTriager struct {
	target   int
	mu       sync.Mutex
	entered  int
	allIn    chan struct{}
	once     sync.Once
	answerFn func(posting.Posting) (decide.Answer, error)
}

func newBarrierTriager(target int, answerFn func(posting.Posting) (decide.Answer, error)) *barrierTriager {
	return &barrierTriager{
		target:   target,
		allIn:    make(chan struct{}),
		answerFn: answerFn,
	}
}

func (b *barrierTriager) Triage(ctx context.Context, p posting.Posting) (decide.Answer, error) {
	b.mu.Lock()
	b.entered++
	if b.entered >= b.target {
		b.once.Do(func() { close(b.allIn) })
	}
	b.mu.Unlock()

	select {
	case <-b.allIn:
	case <-ctx.Done():
		return decide.Answer{}, ctx.Err()
	}
	return b.answerFn(p)
}

// blockingScorer serializes Gap/Score behind a single mutex (mirroring
// resume.Client.mu) and blocks until gate is closed or ctx is cancelled.
type blockingScorer struct {
	mu      sync.Mutex
	gate    <-chan struct{}
	entered chan struct{}
	once    sync.Once
	cov     float64
}

func (s *blockingScorer) Gap(ctx context.Context, _, _ string) (resume.Gap, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.once.Do(func() {
		if s.entered != nil {
			close(s.entered)
		}
	})
	select {
	case <-s.gate:
		return resume.Gap{CoveragePct: s.cov}, nil
	case <-ctx.Done():
		return resume.Gap{}, ctx.Err()
	}
}

func (s *blockingScorer) Score(ctx context.Context, _, _ string) (resume.Score, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	select {
	case <-s.gate:
		return resume.Score{BlockIDs: []string{"b1", "b2"}}, nil
	case <-ctx.Done():
		return resume.Score{}, ctx.Err()
	}
}

// TestPreScoreOverlapDispatchesTriageConcurrently verifies that 4 workers in
// pipeline.Advance dispatch Triager.Triage concurrently even while a serialized
// Scorer is blocked on the first posting.
func TestPreScoreOverlapDispatchesTriageConcurrently(t *testing.T) {
	l := openLedger(t)
	var ps []posting.Posting
	for i := range 4 {
		p := ghPost(t, fmt.Sprintf("w%d", i+1), fmt.Sprintf("%s role %d", longDesc, i+1))
		p.Title = "ML Engineer"
		p.Location = "Remote"
		ps = append(ps, p)
	}
	reconcileFunnel(t, l, ps...)

	gate := make(chan struct{})
	sc := &blockingScorer{gate: gate, entered: make(chan struct{}), cov: 75}
	tr := newBarrierTriager(4, func(posting.Posting) (decide.Answer, error) {
		return okAns("remote", 0.99), nil
	})
	r := newRunner(l, tr, Funnel{ScoreFirst: true})
	r.Scorer = sc
	r.SkipExplain = true

	// Release the scorer once all 4 workers have concurrently entered Triage.
	go func() {
		select {
		case <-tr.allIn:
			close(gate)
		case <-time.After(3 * time.Second):
		}
	}()

	runCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	rep, err := Advance(runCtx, AdvancePlan{Limit: 4, Workers: 4}, AdvanceDeps{
		Records: l.All(),
		Advance: r.Advance,
	})
	if err != nil {
		t.Fatalf("Advance failed (workers blocked on Scorer before Triage?): %v", err)
	}
	if rep.Attempted != 4 || rep.Failed != 0 {
		t.Fatalf("report %+v", rep)
	}
	for _, p := range ps {
		got := rec(t, l, p.Key)
		if got.Status != posting.Explained || got.Annotations[ledger.AnnCoverage] != "75" {
			t.Fatalf("%s: status %s ann %v", p.Key, got.Status, got.Annotations)
		}
	}
}

// cancelAwareScorer sleeps for delay unless ctx cancels, tracking started,
// completed, cancelled, and currently active calls.
type cancelAwareScorer struct {
	delay     time.Duration
	sem       chan struct{} // optional size-1 semaphore to serialize like Client.mu
	started   atomic.Int32
	completed atomic.Int32
	cancelled atomic.Int32
	active    atomic.Int32
}

func (s *cancelAwareScorer) acquire(ctx context.Context) error {
	if s.sem == nil {
		return ctx.Err()
	}
	select {
	case s.sem <- struct{}{}:
		return nil
	case <-ctx.Done():
		s.cancelled.Add(1)
		return ctx.Err()
	}
}

func (s *cancelAwareScorer) release() {
	if s.sem != nil {
		<-s.sem
	}
}

func (s *cancelAwareScorer) wait(ctx context.Context) error {
	timer := time.NewTimer(s.delay)
	defer timer.Stop()
	select {
	case <-timer.C:
		return nil
	case <-ctx.Done():
		s.cancelled.Add(1)
		return ctx.Err()
	}
}

func (s *cancelAwareScorer) Gap(ctx context.Context, _, _ string) (resume.Gap, error) {
	s.active.Add(1)
	defer s.active.Add(-1)
	s.started.Add(1)
	if err := s.acquire(ctx); err != nil {
		return resume.Gap{}, err
	}
	defer s.release()
	if err := s.wait(ctx); err != nil {
		return resume.Gap{}, err
	}
	return resume.Gap{
		CoveragePct: 80,
		MustHaves:   []resume.Coverage{{Requirement: "Go", Status: "missing"}},
	}, nil
}

func (s *cancelAwareScorer) Score(ctx context.Context, _, _ string) (resume.Score, error) {
	s.active.Add(1)
	defer s.active.Add(-1)
	if err := s.acquire(ctx); err != nil {
		return resume.Score{}, err
	}
	defer s.release()
	if err := s.wait(ctx); err != nil {
		return resume.Score{}, err
	}
	s.completed.Add(1)
	return resume.Score{BlockIDs: []string{"blk-1", "blk-2"}}, nil
}

// TestPreScoreOverlapCancelsOnDrop verifies that a posting dropped by triage
// cancels in-flight preScore promptly, completes zero scoring rounds, leaves no
// active goroutine, and does not count CausePrescoreFailed.
func TestPreScoreOverlapCancelsOnDrop(t *testing.T) {
	l := openLedger(t)
	a := dupPost(t, "1", "Remote", longDesc)
	b := dupPost(t, "2", "Remote", longDesc)
	reconcileFunnel(t, l, a, b)

	sc := &cancelAwareScorer{delay: 2 * time.Second}
	fo := &FailOpen{}
	tr := &seqTriager{answers: []decide.Answer{okAns("onsite", 0.99)}}
	r := newRunner(l, tr, Funnel{
		ScoreFirst: true,
		FailOpen:   fo,
		Cache:      NewReadCache(),
		ModelID:    "m1",
	})
	r.Scorer = sc

	start := time.Now()
	if err := r.Advance(ctx, a.Key); err != nil {
		t.Fatal(err)
	}
	elapsed := time.Since(start)
	if elapsed >= 500*time.Millisecond {
		t.Fatalf("dropped posting waited %v on slow scorer (want prompt cancel)", elapsed)
	}
	if sc.completed.Load() != 0 {
		t.Fatalf("completed %d scoring rounds for dropped posting, want 0", sc.completed.Load())
	}
	if sc.active.Load() != 0 {
		t.Fatalf("%d scorer goroutine(s) still active after Advance returned", sc.active.Load())
	}
	if fo.Counts().PrescoreFailed != 0 {
		t.Fatalf("cancelled preScore counted as fail-open: %+v", fo.Counts())
	}
	gotA := rec(t, l, a.Key)
	if gotA.Status != posting.Dropped || gotA.Annotations[ledger.AnnRank] != "" {
		t.Fatalf("a: status %s ann %v", gotA.Status, gotA.Annotations)
	}

	// Second identical posting hits the ReadCache as Dropped and must make zero Scorer calls.
	startedBefore := sc.started.Load()
	if err := r.Advance(ctx, b.Key); err != nil {
		t.Fatal(err)
	}
	if sc.started.Load() != startedBefore {
		t.Fatalf("cache-hit dropped posting started %d scorer calls, want 0", sc.started.Load()-startedBefore)
	}
	if gotB := rec(t, l, b.Key); gotB.Status != posting.Dropped {
		t.Fatalf("b: status %s, want dropped", gotB.Status)
	}
}

// TestPreScoreOverlapJoinsOnTriageErrorAndCancel verifies no background
// preScore goroutine leaks when Triager.Triage fails, returns ErrTriageUnavailable,
// or when the caller's context is cancelled.
func TestPreScoreOverlapJoinsOnTriageErrorAndCancel(t *testing.T) {
	cases := []struct {
		name      string
		setup     func(context.Context) (context.Context, Triager)
		wantErrIs error
	}{
		{
			name: "triage error",
			setup: func(parent context.Context) (context.Context, Triager) {
				return parent, &seqTriager{err: errors.New("backend boom")}
			},
		},
		{
			name: "triage unavailable",
			setup: func(parent context.Context) (context.Context, Triager) {
				unavail := decide.Answer{
					Backend: "d1-ultra",
					Slots:   map[string]decide.SlotReading{"remote": {Reading: decide.Unavailable}},
				}
				return parent, &seqTriager{answers: []decide.Answer{unavail}}
			},
			wantErrIs: ErrTriageUnavailable,
		},
		{
			name: "parent context cancelled",
			setup: func(parent context.Context) (context.Context, Triager) {
				cctx, cancel := context.WithCancel(parent)
				tr := newBarrierTriager(1, func(posting.Posting) (decide.Answer, error) {
					cancel()
					return decide.Answer{}, cctx.Err()
				})
				return cctx, tr
			},
			wantErrIs: context.Canceled,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			l := openLedger(t)
			p := dupPost(t, "1", "Remote", longDesc)
			reconcileFunnel(t, l, p)

			sc := &cancelAwareScorer{delay: 2 * time.Second}
			fo := &FailOpen{}
			runCtx, tr := tc.setup(context.Background())
			r := newRunner(l, tr, Funnel{ScoreFirst: true, FailOpen: fo})
			r.Scorer = sc

			start := time.Now()
			err := r.Advance(runCtx, p.Key)
			if err == nil {
				t.Fatal("expected error, got nil")
			}
			if tc.wantErrIs != nil && !errors.Is(err, tc.wantErrIs) {
				t.Fatalf("err = %v, want %v", err, tc.wantErrIs)
			}
			if elapsed := time.Since(start); elapsed >= 500*time.Millisecond {
				t.Fatalf("Advance took %v on %s; preScore was not cancelled promptly", elapsed, tc.name)
			}
			if sc.active.Load() != 0 {
				t.Fatalf("%d preScore goroutine(s) still running after Advance returned", sc.active.Load())
			}
			if fo.Counts().PrescoreFailed != 0 {
				t.Fatalf("cancelled preScore counted as fail-open: %+v", fo.Counts())
			}
		})
	}
}

type detailScorer struct {
	gap   resume.Gap
	score resume.Score
	err   error
	calls atomic.Int32
}

func (s *detailScorer) Gap(context.Context, string, string) (resume.Gap, error) {
	s.calls.Add(1)
	return s.gap, s.err
}

func (s *detailScorer) Score(context.Context, string, string) (resume.Score, error) {
	return s.score, s.err
}

type staticEmployer struct{ info EmployerInfo }

func (e staticEmployer) Employer(string) EmployerInfo { return e.info }

// TestPreScoreOverlapKeptAnnotationsAndFailOpen verifies that kept postings
// record identical rank, coverage, blocks, and missing ledger annotations under
// ScoreFirst overlap vs ScoreAfterTriage, and that CausePrescoreFailed behaves
// consistently when the Scorer fails.
func TestPreScoreOverlapKeptAnnotationsAndFailOpen(t *testing.T) {
	gap := resume.Gap{
		CoveragePct: 62.5,
		MustHaves: []resume.Coverage{
			{Requirement: "Go", Status: "missing"},
			{Requirement: "Kubernetes", Status: "weak"},
		},
	}
	score := resume.Score{BlockIDs: []string{"b1", "b2", "b3"}}

	runOne := func(scoreFirst bool) ledger.Record {
		t.Helper()
		l := openLedger(t)
		p := dupPost(t, "1", "Remote", longDesc)
		p.Company = "Acme"
		reconcileFunnel(t, l, p)
		sc := &detailScorer{gap: gap, score: score}
		r := newRunner(l, &seqTriager{answers: []decide.Answer{okAns("remote", 0.99)}}, Funnel{ScoreFirst: scoreFirst})
		r.Scorer = sc
		r.Employer = staticEmployer{info: EmployerInfo{Badge: "preferred", Attributes: []string{"fav"}}}
		r.PreferEmployers = []string{"fav"}
		r.SkipExplain = true
		if err := r.Advance(ctx, p.Key); err != nil {
			t.Fatal(err)
		}
		if sc.calls.Load() != 1 {
			t.Fatalf("scoreFirst=%v: scorer called %d times, want 1", scoreFirst, sc.calls.Load())
		}
		return rec(t, l, p.Key)
	}

	gotOverlap := runOne(true)
	gotAfter := runOne(false)
	for _, key := range []string{ledger.AnnRank, ledger.AnnCoverage, ledger.AnnBlocks, ledger.AnnMissing} {
		if gotOverlap.Annotations[key] != gotAfter.Annotations[key] {
			t.Fatalf("annotation %s mismatch: overlap=%q after=%q", key, gotOverlap.Annotations[key], gotAfter.Annotations[key])
		}
		if gotOverlap.Annotations[key] == "" {
			t.Fatalf("annotation %s unexpectedly empty", key)
		}
	}
	if !strings.Contains(gotOverlap.Annotations[ledger.AnnMissing], "Go") || !strings.Contains(gotOverlap.Annotations[ledger.AnnMissing], "Kubernetes (weak)") {
		t.Fatalf("missing = %q", gotOverlap.Annotations[ledger.AnnMissing])
	}

	// Real Scorer failure records CausePrescoreFailed and falls back to scoreStage.
	l := openLedger(t)
	p := dupPost(t, "2", "Remote", longDesc)
	reconcileFunnel(t, l, p)
	fo := &FailOpen{}
	sc := &detailScorer{err: errors.New("devprism crashed")}
	r := newRunner(l, &seqTriager{answers: []decide.Answer{okAns("remote", 0.99)}}, Funnel{ScoreFirst: true, FailOpen: fo})
	r.Scorer = sc
	r.SkipExplain = true
	if err := r.Advance(ctx, p.Key); err == nil {
		t.Fatal("expected scoreStage error when Scorer fails")
	}
	if fo.Counts().PrescoreFailed != 1 {
		t.Fatalf("PrescoreFailed = %d, want 1", fo.Counts().PrescoreFailed)
	}
	if sc.calls.Load() != 2 {
		t.Fatalf("scorer calls = %d, want 2 (preScore + scoreStage fallback)", sc.calls.Load())
	}
}

type delayTriager struct {
	delay time.Duration
}

func (d delayTriager) Triage(ctx context.Context, p posting.Posting) (decide.Answer, error) {
	timer := time.NewTimer(d.delay)
	defer timer.Stop()
	select {
	case <-timer.C:
	case <-ctx.Done():
		return decide.Answer{}, ctx.Err()
	}
	// Drop 75% of postings, keep 25%.
	if strings.HasSuffix(string(p.Key), "-keep") {
		return okAns("remote", 0.99), nil
	}
	return okAns("onsite", 0.99), nil
}

// BenchmarkAdvancePreScoreOverlap measures wall time for a mixed batch of 16
// postings (4 kept, 12 dropped) across 4 workers with a serialized Scorer and
// concurrent Triager.
func BenchmarkAdvancePreScoreOverlap(b *testing.B) {
	const (
		total   = 16
		workers = 4
	)
	basePosts := make([]posting.Posting, total)
	for i := range total {
		suffix := "drop"
		if i%4 == 0 {
			suffix = "keep"
		}
		id := fmt.Sprintf("%d-%s", i, suffix)
		k, err := posting.GreenhouseKey("acme", id)
		if err != nil {
			b.Fatal(err)
		}
		p := posting.Posting{
			Key:         k,
			ATS:         posting.Greenhouse,
			Title:       "ML Engineer",
			Company:     "Acme",
			Location:    "Remote",
			Description: fmt.Sprintf("%s posting %d", longDesc, i),
			URL:         roleLink("boards.greenhouse.io", id, "ML Engineer", "Remote"),
		}
		basePosts[i] = p
	}

	b.ResetTimer()
	for range b.N {
		b.StopTimer()
		l, err := ledger.Open(b.TempDir() + "/ledger.jsonl")
		if err != nil {
			b.Fatal(err)
		}
		if _, err := Reconcile(ctx, l, board, basePosts, t0); err != nil {
			b.Fatal(err)
		}
		sc := &cancelAwareScorer{
			delay: 2 * time.Millisecond,
			sem:   make(chan struct{}, 1),
		}
		r := &Runner{
			Ledger:      l,
			Triager:     delayTriager{delay: 2 * time.Millisecond},
			Scorer:      sc,
			Policy:      policy,
			Now:         func() time.Time { return t0.Add(time.Minute) },
			SkipExplain: true,
			Funnel:      Funnel{ScoreFirst: true},
		}
		b.StartTimer()

		rep, err := Advance(ctx, AdvancePlan{Limit: total, Workers: workers}, AdvanceDeps{
			Records: l.All(),
			Advance: r.Advance,
		})
		if err != nil {
			b.Fatal(err)
		}
		if rep.Attempted != total || rep.Failed != 0 {
			b.Fatalf("report %+v", rep)
		}
	}
}

type panicScorer struct{}

func (panicScorer) Gap(context.Context, string, string) (resume.Gap, error) { panic("scorer exploded") }
func (panicScorer) Score(context.Context, string, string) (resume.Score, error) {
	panic("scorer exploded")
}

// A scorer panic in the background pre-score goroutine reaches the goroutine
// that runs Runner.Advance, as the synchronous pre-score did, so the advance
// phase's recovery sees it instead of the runtime killing the daemon.
func TestPreScoreOverlapPropagatesScorerPanic(t *testing.T) {
	for _, tc := range []struct {
		name string
		ans  decide.Answer
	}{
		{"kept", okAns("remote", 0.99)},
		{"dropped", okAns("onsite", 0.99)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			l := openLedger(t)
			p := ghPost(t, "boom-"+tc.name, longDesc)
			reconcileFunnel(t, l, p)
			r := newRunner(l, &seqTriager{answers: []decide.Answer{tc.ans}}, Funnel{ScoreFirst: true})
			r.Scorer = panicScorer{}
			r.SkipExplain = true
			got := func() (v any) {
				defer func() { v = recover() }()
				_ = r.Advance(context.Background(), p.Key)
				return nil
			}()
			if got == nil {
				if tc.name == "kept" {
					t.Fatal("scorer panic did not reach the Advance caller")
				}
				return // a drop may cancel before the scorer runs
			}
			if !strings.Contains(fmt.Sprint(got), "scorer exploded") {
				t.Fatalf("recovered %v, want the scorer's panic", got)
			}
		})
	}
}
