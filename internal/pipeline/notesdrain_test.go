package pipeline

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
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

type switchableExplainer struct {
	err atomic.Pointer[error]
}

func (s *switchableExplainer) setErr(err error) {
	if err == nil {
		s.err.Store(nil)
		return
	}
	s.err.Store(&err)
}

func (s *switchableExplainer) Explain(_ context.Context, _ ledger.Record) (string, error) {
	if p := s.err.Load(); p != nil {
		return "", *p
	}
	return "good match", nil
}

type cancelExplainer struct {
	cancel context.CancelFunc
}

func (c cancelExplainer) Explain(ctx context.Context, _ ledger.Record) (string, error) {
	c.cancel()
	return "", ctx.Err()
}

func TestDrainFailStreakAndNoneAdvancedWarnOnly(t *testing.T) {
	t.Run("fail_streak", func(t *testing.T) {
		l := openLedger(t)
		keys := seedDeferredBudget(t, l, MaxConsecutiveFailed+5)
		g := &NotesGate{MinRelevance: 10, Relevance: fromRank, Spend: fakeSpend{}, SpendKey: "notes"}
		ex := &switchableExplainer{}
		ex.setErr(errors.New("explainer down"))
		r := &Runner{
			Ledger:    l,
			Explainer: ex,
			Now:       func() time.Time { return t0 },
			Funnel:    Funnel{Notes: g},
		}
		var mainRan, backfillRan bool
		var gotRep AdvanceReport
		var warnings []string
		err := Run(ctx, RunStages{
			Start:    func(context.Context) (func(), error) { return nil, nil },
			Boards:   func(context.Context) (BoardCounts, error) { return BoardCounts{Configured: 1, Read: 1}, nil },
			NearDups: func(context.Context) error { return nil },
			Plan: func() AdvancePlan {
				return AdvancePlan{
					Limit:   10,
					Workers: 1,
					Select:  Advanceable,
					Warn: func(format string, args ...any) {
						warnings = append(warnings, fmt.Sprintf(format, args...))
					},
				}
			},
			DrainNotes: func(ctx context.Context) (AdvanceReport, error) {
				return Advance(ctx, AdvancePlan{
					Limit:     100,
					Workers:   1,
					Select:    NotesDeferredByBudget,
					QuietCap:  true,
					StopEarly: g.Exhausted,
				}, AdvanceDeps{Records: l.All(), Advance: r.Advance, Runner: r})
			},
			Deps: func() AdvanceDeps {
				mainRan = true
				// Failed deferred postings must still be Scored with DeferBudget before main Advance retries.
				for _, k := range keys {
					got := rec(t, l, k)
					if got.Status != posting.Scored || got.Annotations[AnnNotesDeferred] != DeferBudget {
						t.Errorf("before main advance %s = (%s, %q), want (scored, %q)", k, got.Status, got.Annotations[AnnNotesDeferred], DeferBudget)
					}
				}
				ex.setErr(nil)
				return AdvanceDeps{Records: l.All(), Advance: r.Advance, Runner: r}
			},
			Advanced: func(rep AdvanceReport) { gotRep = rep },
			Backfill: func(context.Context) { backfillRan = true },
		})
		if err != nil {
			t.Fatalf("err = %v, want nil when explainer recovers for main advance", err)
		}
		if !mainRan || !backfillRan {
			t.Fatalf("mainRan=%v backfillRan=%v, want both true after warn-only drain failure", mainRan, backfillRan)
		}
		if gotRep.Failed != MaxConsecutiveFailed || gotRep.Attempted != MaxConsecutiveFailed+10 {
			t.Fatalf("merged report = %+v, want Failed=%d Attempted=%d", gotRep, MaxConsecutiveFailed, MaxConsecutiveFailed+10)
		}
		var sawWarn bool
		for _, w := range warnings {
			if strings.Contains(w, "notes drain failed") {
				sawWarn = true
				break
			}
		}
		if !sawWarn {
			t.Fatalf("expected warning about notes drain failure, got %v", warnings)
		}
	})

	t.Run("none_advanced", func(t *testing.T) {
		l := openLedger(t)
		seedDeferredBudget(t, l, 3)
		g := &NotesGate{MinRelevance: 10, Relevance: fromRank, Spend: fakeSpend{}, SpendKey: "notes"}
		ex := &switchableExplainer{}
		ex.setErr(errors.New("explainer down"))
		r := &Runner{
			Ledger:    l,
			Explainer: ex,
			Now:       func() time.Time { return t0 },
			Funnel:    Funnel{Notes: g},
		}
		// Direct Advance still fails fast with ErrAdvanceFailing / StopNoneAdvanced.
		rep, err := Advance(ctx, AdvancePlan{
			Limit:     100,
			Workers:   1,
			Select:    NotesDeferredByBudget,
			QuietCap:  true,
			StopEarly: g.Exhausted,
		}, AdvanceDeps{Records: l.All(), Advance: r.Advance, Runner: r})
		if !errors.Is(err, ErrAdvanceFailing) || rep.Stopped != StopNoneAdvanced || rep.Failed != 3 {
			t.Fatalf("err=%v rep=%+v", err, rep)
		}

		// Inside Run, StopNoneAdvanced in DrainNotes is warn-only when explainer recovers for main Advance.
		var mainRan, backfillRan bool
		var gotRep AdvanceReport
		err = Run(ctx, RunStages{
			Start:    func(context.Context) (func(), error) { return nil, nil },
			Boards:   func(context.Context) (BoardCounts, error) { return BoardCounts{Configured: 1, Read: 1}, nil },
			NearDups: func(context.Context) error { return nil },
			Plan:     func() AdvancePlan { return AdvancePlan{Limit: 10, Workers: 1, Select: Advanceable} },
			DrainNotes: func(ctx context.Context) (AdvanceReport, error) {
				return Advance(ctx, AdvancePlan{
					Limit:     100,
					Workers:   1,
					Select:    NotesDeferredByBudget,
					QuietCap:  true,
					StopEarly: g.Exhausted,
				}, AdvanceDeps{Records: l.All(), Advance: r.Advance, Runner: r})
			},
			Deps: func() AdvanceDeps {
				mainRan = true
				ex.setErr(nil)
				return AdvanceDeps{Records: l.All(), Advance: r.Advance, Runner: r}
			},
			Advanced: func(rep AdvanceReport) { gotRep = rep },
			Backfill: func(context.Context) { backfillRan = true },
		})
		if err != nil {
			t.Fatalf("err = %v, want nil", err)
		}
		if !mainRan || !backfillRan {
			t.Fatalf("mainRan=%v backfillRan=%v, want both true", mainRan, backfillRan)
		}
		if gotRep.Failed != 3 || gotRep.Attempted != 6 {
			t.Fatalf("merged report = %+v, want Failed=3 Attempted=6", gotRep)
		}
	})

	t.Run("cancelled", func(t *testing.T) {
		l := openLedger(t)
		seedDeferredBudget(t, l, 3)
		runCtx, cancel := context.WithCancel(context.Background())
		defer cancel()
		g := &NotesGate{MinRelevance: 10, Relevance: fromRank, Spend: fakeSpend{}, SpendKey: "notes"}
		r := &Runner{
			Ledger:    l,
			Explainer: cancelExplainer{cancel: cancel},
			Now:       func() time.Time { return t0 },
			Funnel:    Funnel{Notes: g},
		}
		var mainRan, backfillRan bool
		var gotRep AdvanceReport
		err := Run(runCtx, RunStages{
			Start:    func(context.Context) (func(), error) { return nil, nil },
			Boards:   func(context.Context) (BoardCounts, error) { return BoardCounts{Configured: 1, Read: 1}, nil },
			NearDups: func(context.Context) error { return nil },
			Plan:     func() AdvancePlan { return AdvancePlan{Limit: 10, Workers: 1} },
			DrainNotes: func(ctx context.Context) (AdvanceReport, error) {
				return Advance(ctx, AdvancePlan{
					Limit:     100,
					Workers:   1,
					Select:    NotesDeferredByBudget,
					QuietCap:  true,
					StopEarly: g.Exhausted,
				}, AdvanceDeps{Records: l.All(), Advance: r.Advance, Runner: r})
			},
			Deps: func() AdvanceDeps {
				mainRan = true
				return AdvanceDeps{Records: l.All(), Advance: r.Advance, Runner: r}
			},
			Advanced: func(rep AdvanceReport) { gotRep = rep },
			Backfill: func(context.Context) { backfillRan = true },
		})
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("err = %v, want context.Canceled", err)
		}
		if mainRan || backfillRan {
			t.Fatalf("mainRan=%v backfillRan=%v, want both false on cancellation", mainRan, backfillRan)
		}
		if gotRep.Stopped != StopCancelled {
			t.Fatalf("report = %+v, want Stopped=%q", gotRep, StopCancelled)
		}
	})
}

func TestMergeAdvanceReports(t *testing.T) {
	main := AdvanceReport{
		Eligible:  100,
		Limit:     40,
		Workers:   4,
		Attempted: 40,
		Unread:    1,
		Failed:    2,
		Deferred:  60,
		Stopped:   StopCap,
		Notes:     NotesCounts{Below: 3, BudgetSpent: 1},
	}
	// Empty drain is a no-op.
	if got := MergeAdvanceReports(AdvanceReport{}, main); got != main {
		t.Fatalf("empty drain modified main: %+v", got)
	}
	drain := AdvanceReport{
		Eligible:  25,
		Limit:     1000,
		Workers:   4,
		Attempted: 15,
		Failed:    1,
		Deferred:  10,
		Stopped:   StopEarly,
		Notes:     NotesCounts{Below: 2, UnknownRelevance: 1, BudgetSpent: 4},
	}
	got := MergeAdvanceReports(drain, main)
	if got.Attempted != 55 || got.Failed != 3 || got.Unread != 1 || got.Eligible != 115 ||
		got.Deferred != 60 || got.Limit != 40 || got.Stopped != StopCap {
		t.Fatalf("merged counts wrong: %+v", got)
	}
	if got.Notes != (NotesCounts{Below: 5, UnknownRelevance: 1, BudgetSpent: 5}) {
		t.Fatalf("merged notes wrong: %+v", got.Notes)
	}
}

func TestRunStageOrderWithDrainNotes(t *testing.T) {
	r := &recorder{counts: BoardCounts{Configured: 1, Read: 1}, plan: AdvancePlan{Limit: 5, Workers: 1}}
	st := r.stages()
	st.DrainNotes = func(context.Context) (AdvanceReport, error) {
		r.log = append(r.log, "drain_notes")
		return AdvanceReport{Eligible: 3, Limit: 1000, Attempted: 3, Notes: NotesCounts{Below: 1}}, nil
	}
	if err := Run(context.Background(), st); err != nil {
		t.Fatal(err)
	}
	want := []string{"start", "drain", "boards", "neardups", "logos", "plan", "warm", "drain_notes", "deps", "advance gh:a:1", "advance gh:a:2", "advanced", "stop"}
	if !slices.Equal(r.log, want) {
		t.Fatalf("order\n got %v\nwant %v", r.log, want)
	}
	if len(r.reports) != 1 || r.reports[0].Attempted != 5 || r.reports[0].Eligible != 5 || r.reports[0].Notes.Below != 1 {
		t.Fatalf("merged report = %+v", r.reports)
	}

	// --list-only (plan.Skip) skips DrainNotes too.
	r2 := &recorder{plan: AdvancePlan{Limit: 5, Workers: 1, Skip: true}}
	st2 := r2.stages()
	drainCalled := false
	st2.DrainNotes = func(context.Context) (AdvanceReport, error) {
		drainCalled = true
		return AdvanceReport{}, nil
	}
	if err := Run(context.Background(), st2); err != nil {
		t.Fatal(err)
	}
	if drainCalled {
		t.Fatal("DrainNotes ran when plan.Skip was true")
	}
}
