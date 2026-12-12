package pipeline

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/bharathvbcr/Vani/internal/ledger"
	"github.com/bharathvbcr/Vani/internal/posting"
	"github.com/bharathvbcr/decide"
)

func TestNotesDeferredByBudget(t *testing.T) {
	cases := []struct {
		name string
		rec  ledger.Record
		want bool
	}{
		{
			name: "scored defer budget",
			rec:  ledger.Record{Status: posting.Scored, Annotations: map[string]string{AnnNotesDeferred: DeferBudget}},
			want: true,
		},
		{
			name: "scored defer unknown relevance",
			rec:  ledger.Record{Status: posting.Scored, Annotations: map[string]string{AnnNotesDeferred: DeferUnknownRelevance}},
			want: false,
		},
		{
			name: "scored not deferred",
			rec:  ledger.Record{Status: posting.Scored, Annotations: map[string]string{}},
			want: false,
		},
		{
			name: "explained with stale defer budget",
			rec:  ledger.Record{Status: posting.Explained, Annotations: map[string]string{AnnNotesDeferred: DeferBudget}},
			want: false,
		},
		{
			name: "live with defer budget",
			rec:  ledger.Record{Status: posting.Live, Annotations: map[string]string{AnnNotesDeferred: DeferBudget}},
			want: false,
		},
	}
	for _, tc := range cases {
		if got := NotesDeferredByBudget(tc.rec); got != tc.want {
			t.Errorf("%s: got %v, want %v", tc.name, got, tc.want)
		}
	}
}

func TestNotesGateExhaustedReader(t *testing.T) {
	var nilGate *NotesGate
	if nilGate.Exhausted() {
		t.Fatal("nil NotesGate reported exhausted")
	}

	g := &NotesGate{MinRelevance: 10, Relevance: fromRank, Spend: fakeSpend{err: decide.ErrBudget}, SpendKey: "notes"}
	if g.Exhausted() {
		t.Fatal("fresh NotesGate reported exhausted before check")
	}
	r, _, _, k := scoredRunner(t, 80, g)
	if err := r.Advance(ctx, k); err != nil {
		t.Fatal(err)
	}
	if !g.Exhausted() {
		t.Fatal("NotesGate did not report exhausted after decide.ErrBudget")
	}
}

type countdownSpend struct {
	mu        sync.Mutex
	remaining int
}

func (s *countdownSpend) Allow(_ context.Context, _ string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.remaining <= 0 {
		return decide.ErrBudget
	}
	return nil
}

func (s *countdownSpend) Charge(_ context.Context, _ string, _ float64) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.remaining > 0 {
		s.remaining--
	}
	return nil
}

type chargingExplainer struct {
	spend *countdownSpend
	calls atomic.Int32
}

func (e *chargingExplainer) Explain(ctx context.Context, _ ledger.Record) (string, error) {
	e.calls.Add(1)
	if e.spend != nil {
		_ = e.spend.Charge(ctx, "notes", 0.01)
	}
	return "good match", nil
}

func seedDeferredBudget(t *testing.T, l *ledger.File, n int) []posting.Key {
	t.Helper()
	keys := make([]posting.Key, 0, n)
	for i := 0; i < n; i++ {
		p := dupPost(t, fmt.Sprintf("%d", i+1), "Remote", longDesc+fmt.Sprintf(" #%d", i+1))
		reconcileFunnel(t, l, p)
		err := l.Append(ctx, ledger.Event{
			V:      ledger.SchemaVersion,
			At:     t0,
			Key:    p.Key,
			Status: posting.Scored,
			Annotations: map[string]string{
				ledger.AnnRank:     "80.0",
				ledger.AnnCoverage: "80.0",
				AnnNotesDeferred:   DeferBudget,
			},
			Reason: "notes deferred: " + DeferBudget,
		})
		if err != nil {
			t.Fatal(err)
		}
		keys = append(keys, p.Key)
	}
	return keys
}

func TestAdvanceStopEarlyHaltsOnNotesGateExhausted(t *testing.T) {
	for _, workers := range []int{1, 3} {
		t.Run(fmt.Sprintf("workers=%d", workers), func(t *testing.T) {
			l := openLedger(t)
			keys := seedDeferredBudget(t, l, 20)
			sp := &countdownSpend{remaining: 2}
			g := &NotesGate{MinRelevance: 10, Relevance: fromRank, Spend: sp, SpendKey: "notes"}
			ex := &chargingExplainer{spend: sp}
			r := &Runner{
				Ledger:    l,
				Explainer: ex,
				Now:       func() time.Time { return t0 },
				Funnel:    Funnel{Notes: g},
			}
			rep, err := Advance(ctx, AdvancePlan{
				Limit:     100,
				Workers:   workers,
				Select:    NotesDeferredByBudget,
				QuietCap:  true,
				StopEarly: g.Exhausted,
			}, AdvanceDeps{Records: l.All(), Advance: r.Advance, Runner: r})
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if !g.Exhausted() {
				t.Fatal("expected NotesGate to be exhausted")
			}
			if rep.Stopped != StopEarly {
				t.Fatalf("Stopped = %q, want %q", rep.Stopped, StopEarly)
			}
			// Must stop well before iterating through all 20 records:
			// at most 2 explained + 1 hitting ErrBudget + (workers-1) in-flight.
			maxAttempted := 2 + workers
			if rep.Attempted > maxAttempted {
				t.Fatalf("Attempted = %d, want <= %d (iterated past exhaustion)", rep.Attempted, maxAttempted)
			}
			if rep.Deferred != 20-rep.Attempted {
				t.Fatalf("Deferred = %d, want %d", rep.Deferred, 20-rep.Attempted)
			}
			// Remaining postings stay Scored with DeferBudget.
			var explained, stillDeferred int
			for _, k := range keys {
				got := rec(t, l, k)
				switch got.Status {
				case posting.Explained:
					explained++
				case posting.Scored:
					if got.Annotations[AnnNotesDeferred] == DeferBudget {
						stillDeferred++
					}
				}
			}
			if explained < 2 || explained+stillDeferred != len(keys) {
				t.Fatalf("explained=%d stillDeferred=%d total=%d", explained, stillDeferred, len(keys))
			}
		})
	}
}

type countingExplainer struct {
	calls atomic.Int32
	err   error
}

func (e *countingExplainer) Explain(context.Context, ledger.Record) (string, error) {
	e.calls.Add(1)
	if e.err != nil {
		return "", e.err
	}
	return "good match", nil
}

func TestRunnerAdvanceToScoredSkipsExplainer(t *testing.T) {
	l := openLedger(t)
	p := dupPost(t, "1", "Remote", longDesc+" #1")
	reconcileFunnel(t, l, p)
	ex := &countingExplainer{err: errors.New("openrouter down")}
	r := &Runner{
		Ledger:      l,
		Triager:     &fakeTriager{ans: kept},
		Explainer:   ex,
		SkipScoring: true,
		Now:         func() time.Time { return t0 },
	}
	if err := r.AdvanceToScored(ctx, p.Key); err != nil {
		t.Fatalf("AdvanceToScored: %v", err)
	}
	if ex.calls.Load() != 0 {
		t.Fatalf("Explainer called %d times, want 0", ex.calls.Load())
	}
	if got := rec(t, l, p.Key); got.Status != posting.Scored {
		t.Fatalf("status = %s, want %s", got.Status, posting.Scored)
	}
	// Calling AdvanceToScored again on an already-Scored record is a no-op.
	if err := r.AdvanceToScored(ctx, p.Key); err != nil {
		t.Fatalf("second AdvanceToScored: %v", err)
	}
	if ex.calls.Load() != 0 {
		t.Fatalf("Explainer called %d times on already-scored, want 0", ex.calls.Load())
	}
}

func TestAdvanceStopAtScoredSkipsAlreadyScoredRecords(t *testing.T) {
	l := openLedger(t)
	seedDeferredBudget(t, l, 3)
	p := dupPost(t, "live-1", "Remote", longDesc+" live")
	reconcileFunnel(t, l, p)
	ex := &countingExplainer{err: errors.New("openrouter down")}
	r := &Runner{
		Ledger:      l,
		Triager:     &fakeTriager{ans: kept},
		Explainer:   ex,
		SkipScoring: true,
		Now:         func() time.Time { return t0 },
	}
	rep, err := Advance(ctx, AdvancePlan{
		Limit:        1,
		Workers:      1,
		StopAtScored: true,
	}, AdvanceDeps{Records: l.All(), Advance: r.AdvanceToScored, Runner: r})
	if err != nil {
		t.Fatalf("Advance: %v", err)
	}
	if rep.Eligible != 1 || rep.Attempted != 1 || rep.Failed != 0 {
		t.Fatalf("rep = %+v, want Eligible=1 Attempted=1 Failed=0", rep)
	}
	if ex.calls.Load() != 0 {
		t.Fatalf("Explainer called %d times, want 0", ex.calls.Load())
	}
	if got := rec(t, l, p.Key); got.Status != posting.Scored {
		t.Fatalf("live posting status = %s, want %s", got.Status, posting.Scored)
	}
}

func TestRunExplainNotesBestEffortAndCancellation(t *testing.T) {
	t.Run("best_effort_allows_backfill", func(t *testing.T) {
		l := openLedger(t)
		seedDeferredBudget(t, l, 2)
		p := dupPost(t, "live-1", "Remote", longDesc+" live")
		reconcileFunnel(t, l, p)
		g := &NotesGate{MinRelevance: 10, Relevance: fromRank, Spend: fakeSpend{}, SpendKey: "notes"}
		ex := &countingExplainer{err: errors.New("explainer down")}
		r := &Runner{
			Ledger:      l,
			Triager:     &fakeTriager{ans: kept},
			Explainer:   ex,
			SkipScoring: true,
			Now:         func() time.Time { return t0 },
			Funnel:      Funnel{Notes: g},
		}
		var backfillRan bool
		var gotRep AdvanceReport
		err := Run(ctx, RunStages{
			Start:    func(context.Context) (func(), error) { return nil, nil },
			Boards:   func(context.Context) (BoardCounts, error) { return BoardCounts{Configured: 1, Read: 1}, nil },
			NearDups: func(context.Context) error { return nil },
			Plan:     func() AdvancePlan { return AdvancePlan{Limit: 10, Workers: 1, StopAtScored: true} },
			Deps: func() AdvanceDeps {
				return AdvanceDeps{Records: l.All(), Advance: r.AdvanceToScored, Runner: r}
			},
			ExplainNotes: func(ctx context.Context) (AdvanceReport, error) {
				rep, err := Advance(ctx, AdvancePlan{
					Limit:     100,
					Workers:   1,
					Select:    func(rec ledger.Record) bool { return rec.Status == posting.Scored },
					QuietCap:  true,
					StopEarly: g.Exhausted,
				}, AdvanceDeps{Records: l.All(), Advance: r.Advance, Runner: r})
				if err != nil && ctx.Err() == nil {
					return rep, nil // best-effort degradation
				}
				return rep, err
			},
			Advanced: func(rep AdvanceReport) { gotRep = rep },
			Backfill: func(context.Context) { backfillRan = true },
		})
		if err != nil {
			t.Fatalf("Run err = %v, want nil on best-effort explain degradation", err)
		}
		if !backfillRan {
			t.Fatal("expected Backfill to run after best-effort ExplainNotes")
		}
		if gotRep.Failed != 2 || gotRep.Attempted != 4 {
			t.Fatalf("merged report = %+v, want Failed=2 Attempted=4", gotRep)
		}
		if got := rec(t, l, p.Key); got.Status != posting.Scored {
			t.Fatalf("live posting status = %s, want %s", got.Status, posting.Scored)
		}
	})

	t.Run("cancellation_aborts_run", func(t *testing.T) {
		cctx, cancel := context.WithCancel(context.Background())
		var backfillRan bool
		var gotRep AdvanceReport
		r := &recorder{counts: BoardCounts{Configured: 1, Read: 1}, plan: AdvancePlan{Limit: 5, Workers: 1}}
		st := r.stages()
		st.ExplainNotes = func(ctx context.Context) (AdvanceReport, error) {
			cancel()
			return AdvanceReport{Attempted: 1, Stopped: StopCancelled}, ctx.Err()
		}
		st.Advanced = func(rep AdvanceReport) { gotRep = rep }
		st.Backfill = func(context.Context) { backfillRan = true }
		err := Run(cctx, st)
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("err = %v, want context.Canceled", err)
		}
		if backfillRan {
			t.Fatal("Backfill must not run when ExplainNotes is cancelled")
		}
		if gotRep.Attempted != 3 {
			t.Fatalf("merged report = %+v, want Attempted=3", gotRep)
		}
	})
}

func TestMergeAdvanceReports(t *testing.T) {
	main := AdvanceReport{
		Eligible:   100,
		Paused:     2,
		PausedLive: 2,
		Limit:      40,
		Workers:    4,
		Attempted:  40,
		Unread:     1,
		Failed:     2,
		Deferred:   60,
		Stopped:    StopCap,
		Notes:      NotesCounts{Below: 3, BudgetSpent: 1},
	}
	// Empty drain is a no-op.
	if got := MergeAdvanceReports(AdvanceReport{}, main); got != main {
		t.Fatalf("empty drain modified main: %+v", got)
	}
	drain := AdvanceReport{
		Eligible:     25,
		Paused:       3,
		PausedScored: 3,
		Limit:        1000,
		Workers:      4,
		Attempted:    15,
		Failed:       1,
		Deferred:     10,
		Stopped:      StopEarly,
		Notes:        NotesCounts{Below: 2, UnknownRelevance: 1, BudgetSpent: 4},
	}
	got := MergeAdvanceReports(drain, main)
	if got.Attempted != 55 || got.Failed != 3 || got.Unread != 1 || got.Eligible != 115 ||
		got.Paused != 5 || got.PausedLive != 2 || got.PausedScored != 3 ||
		got.Deferred != 60 || got.Limit != 40 || got.Stopped != StopCap {
		t.Fatalf("merged counts wrong: %+v", got)
	}
	if got.Notes != (NotesCounts{Below: 5, UnknownRelevance: 1, BudgetSpent: 5}) {
		t.Fatalf("merged notes wrong: %+v", got.Notes)
	}
}

func TestRunStageOrderWithExplainNotes(t *testing.T) {
	r := &recorder{counts: BoardCounts{Configured: 1, Read: 1}, plan: AdvancePlan{Limit: 5, Workers: 1}}
	st := r.stages()
	st.ExplainNotes = func(context.Context) (AdvanceReport, error) {
		r.log = append(r.log, "explain_notes")
		return AdvanceReport{Eligible: 3, Limit: 1000, Attempted: 3, Notes: NotesCounts{Below: 1}}, nil
	}
	st.Backfill = func(context.Context) {
		r.log = append(r.log, "backfill")
	}
	if err := Run(context.Background(), st); err != nil {
		t.Fatal(err)
	}
	want := []string{"start", "drain", "boards", "neardups", "logos", "plan", "warm", "deps", "advance gh:a:1", "advance gh:a:2", "explain_notes", "advanced", "backfill", "stop"}
	if !slices.Equal(r.log, want) {
		t.Fatalf("order\n got %v\nwant %v", r.log, want)
	}
	if len(r.reports) != 1 || r.reports[0].Attempted != 5 || r.reports[0].Eligible != 5 || r.reports[0].Notes.Below != 1 {
		t.Fatalf("merged report = %+v", r.reports)
	}

	// --list-only (plan.Skip) skips ExplainNotes too.
	r2 := &recorder{plan: AdvancePlan{Limit: 5, Workers: 1, Skip: true}}
	st2 := r2.stages()
	explainCalled := false
	st2.ExplainNotes = func(context.Context) (AdvanceReport, error) {
		explainCalled = true
		return AdvanceReport{}, nil
	}
	if err := Run(context.Background(), st2); err != nil {
		t.Fatal(err)
	}
	if explainCalled {
		t.Fatal("ExplainNotes ran when plan.Skip was true")
	}
}
