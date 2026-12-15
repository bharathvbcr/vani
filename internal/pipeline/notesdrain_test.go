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

func TestNotesDeferredRetryable(t *testing.T) {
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
			name: "scored defer paused",
			rec:  ledger.Record{Status: posting.Scored, Annotations: map[string]string{AnnNotesDeferred: DeferPaused}},
			want: true,
		},
		{
			name: "scored defer relevance unavailable",
			rec:  ledger.Record{Status: posting.Scored, Annotations: map[string]string{AnnNotesDeferred: DeferRelevanceUnavailable}},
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
			name: "explained with stale defer paused",
			rec:  ledger.Record{Status: posting.Explained, Annotations: map[string]string{AnnNotesDeferred: DeferPaused}},
			want: false,
		},
		{
			name: "live with defer relevance unavailable",
			rec:  ledger.Record{Status: posting.Live, Annotations: map[string]string{AnnNotesDeferred: DeferRelevanceUnavailable}},
			want: false,
		},
	}
	for _, tc := range cases {
		if got := NotesDeferredRetryable(tc.rec); got != tc.want {
			t.Errorf("%s: got %v, want %v", tc.name, got, tc.want)
		}
	}
}

func TestNotesGateRelevanceState(t *testing.T) {
	t.Run("permanent unknown transitions to Explained with skipped annotation", func(t *testing.T) {
		g := &NotesGate{
			MinRelevance:   40,
			RelevanceState: func(ledger.Record) (float64, RelevanceKind) { return 0, RelevanceUnknown },
		}
		r, ex, l, k := scoredRunner(t, 0, g)
		if err := r.Advance(ctx, k); err != nil {
			t.Fatal(err)
		}
		got := rec(t, l, k)
		if got.Status != posting.Explained || ex.calls != 0 {
			t.Fatalf("status=%s calls=%d, want explained / 0", got.Status, ex.calls)
		}
		if got.Annotations[AnnNotesSkipped] != DeferUnknownRelevance {
			t.Fatalf("notes.skipped = %q, want %q", got.Annotations[AnnNotesSkipped], DeferUnknownRelevance)
		}
		if got.Annotations[AnnNotesDeferred] != "" {
			t.Fatalf("notes.deferred = %q, want empty", got.Annotations[AnnNotesDeferred])
		}
		if c := g.Counts(); c.UnknownRelevance != 0 {
			t.Fatalf("counts = %+v, want UnknownRelevance=0", c)
		}
	})

	t.Run("transient unavailable defers as retryable", func(t *testing.T) {
		g := &NotesGate{
			MinRelevance:   40,
			RelevanceState: func(ledger.Record) (float64, RelevanceKind) { return 0, RelevanceUnavailable },
		}
		r, ex, l, k := scoredRunner(t, 80, g)
		if err := r.Advance(ctx, k); err != nil {
			t.Fatal(err)
		}
		got := rec(t, l, k)
		if got.Status != posting.Scored || ex.calls != 0 {
			t.Fatalf("status=%s calls=%d, want scored / 0", got.Status, ex.calls)
		}
		if got.Annotations[AnnNotesDeferred] != DeferRelevanceUnavailable {
			t.Fatalf("notes.deferred = %q, want %q", got.Annotations[AnnNotesDeferred], DeferRelevanceUnavailable)
		}
		if !NotesDeferredRetryable(got) {
			t.Fatal("expected NotesDeferredRetryable to be true")
		}
		if c := g.Counts(); c.UnknownRelevance != 1 {
			t.Fatalf("counts = %+v, want UnknownRelevance=1", c)
		}
	})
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
	ps := make([]posting.Posting, n)
	keys := make([]posting.Key, n)
	for i := 0; i < n; i++ {
		ps[i] = dupPost(t, fmt.Sprintf("%d", i+1), "Remote", longDesc+fmt.Sprintf(" #%d", i+1))
		keys[i] = ps[i].Key
	}
	reconcileFunnel(t, l, ps...)
	for _, p := range ps {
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

type failingExplainer struct {
	err   error
	calls atomic.Int32
}

func (f *failingExplainer) Explain(context.Context, ledger.Record) (string, error) {
	f.calls.Add(1)
	return "", f.err
}

func TestDrainFailureIsolatedAndContinuesRun(t *testing.T) {
	t.Run("fail_streak_continues", func(t *testing.T) {
		l := openLedger(t)
		seedDeferredBudget(t, l, MaxConsecutiveFailed+5)
		g := &NotesGate{MinRelevance: 10, Relevance: fromRank, Spend: fakeSpend{}, SpendKey: "notes"}
		ex := &failingExplainer{err: errors.New("explainer down")}
		r := &Runner{
			Ledger:    l,
			Explainer: ex,
			Now:       func() time.Time { return t0 },
			Funnel:    Funnel{Notes: g},
		}
		var mainRan, backfillRan bool
		var gotRep AdvanceReport
		err := Run(ctx, RunStages{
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
					StopEarly: func() bool { return g.Exhausted() || g.Paused() },
				}, AdvanceDeps{Records: l.All(), Advance: r.Advance, Runner: r})
			},
			Deps: func() AdvanceDeps {
				mainRan = true
				return AdvanceDeps{Advance: r.Advance, Runner: r}
			},
			Advanced: func(rep AdvanceReport) { gotRep = rep },
			Backfill: func(context.Context) { backfillRan = true },
		})
		if err != nil {
			t.Fatalf("err = %v, want nil (non-cancellation drain error must not abort run)", err)
		}
		if !mainRan || !backfillRan {
			t.Fatalf("mainRan=%v backfillRan=%v, want both true after non-cancellation drain failure", mainRan, backfillRan)
		}
		if !g.Paused() {
			t.Fatal("expected NotesGate to pause after consecutive explainer failures")
		}
		if gotRep.Failed != MaxConsecutiveNotesFailed || gotRep.Attempted != MaxConsecutiveNotesFailed {
			t.Fatalf("merged report = %+v, want Failed=%d Attempted=%d", gotRep, MaxConsecutiveNotesFailed, MaxConsecutiveNotesFailed)
		}
	})

	t.Run("none_advanced_continues", func(t *testing.T) {
		l := openLedger(t)
		seedDeferredBudget(t, l, 2)
		g := &NotesGate{MinRelevance: 10, Relevance: fromRank, Spend: fakeSpend{}, SpendKey: "notes"}
		ex := &failingExplainer{err: errors.New("explainer down")}
		r := &Runner{
			Ledger:    l,
			Explainer: ex,
			Now:       func() time.Time { return t0 },
			Funnel:    Funnel{Notes: g},
		}
		var mainRan, backfillRan bool
		var gotRep AdvanceReport
		err := Run(ctx, RunStages{
			Start:    func(context.Context) (func(), error) { return nil, nil },
			Boards:   func(context.Context) (BoardCounts, error) { return BoardCounts{Configured: 1, Read: 1}, nil },
			NearDups: func(context.Context) error { return nil },
			Plan:     func() AdvancePlan { return AdvancePlan{Limit: 10, Workers: 1} },
			DrainNotes: func(ctx context.Context) (AdvanceReport, error) {
				rep, derr := Advance(ctx, AdvancePlan{
					Limit:     100,
					Workers:   1,
					Select:    NotesDeferredByBudget,
					QuietCap:  true,
					StopEarly: func() bool { return g.Exhausted() || g.Paused() },
				}, AdvanceDeps{Records: l.All(), Advance: r.Advance, Runner: r})
				if !errors.Is(derr, ErrAdvanceFailing) || rep.Stopped != StopNoneAdvanced || rep.Failed != 2 {
					t.Fatalf("drain err=%v rep=%+v", derr, rep)
				}
				return rep, derr
			},
			Deps: func() AdvanceDeps {
				mainRan = true
				return AdvanceDeps{Advance: r.Advance, Runner: r}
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
		if gotRep.Failed != 2 || gotRep.Attempted != 2 {
			t.Fatalf("merged report = %+v, want Failed=2 Attempted=2", gotRep)
		}
	})

	t.Run("context_cancelled_aborts", func(t *testing.T) {
		cctx, cancel := context.WithCancel(context.Background())
		var mainRan, backfillRan bool
		var gotRep AdvanceReport
		err := Run(cctx, RunStages{
			Start:    func(context.Context) (func(), error) { return nil, nil },
			Boards:   func(context.Context) (BoardCounts, error) { return BoardCounts{Configured: 1, Read: 1}, nil },
			NearDups: func(context.Context) error { return nil },
			Plan:     func() AdvancePlan { return AdvancePlan{Limit: 10, Workers: 1} },
			DrainNotes: func(ctx context.Context) (AdvanceReport, error) {
				cancel()
				return AdvanceReport{Attempted: 1, Stopped: StopCancelled}, ctx.Err()
			},
			Deps: func() AdvanceDeps {
				mainRan = true
				return AdvanceDeps{}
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
		if gotRep.Stopped != StopCancelled || gotRep.Attempted != 1 {
			t.Fatalf("report = %+v, want Stopped=cancelled Attempted=1", gotRep)
		}
	})
}

func TestNotesGatePausedState(t *testing.T) {
	var nilGate *NotesGate
	if nilGate.Paused() || nilGate.PauseReason() != "" || nilGate.Pause("x") || nilGate.RecordFailure(errors.New("boom")) {
		t.Fatal("nil NotesGate should be a no-op")
	}
	nilGate.RecordSuccess()

	var pauseCalls int
	var pauseReason string
	g := &NotesGate{
		MinRelevance: 40,
		Relevance:    fromRank,
		Spend:        fakeSpend{},
		SpendKey:     "notes",
		OnPause: func(reason string) {
			pauseCalls++
			pauseReason = reason
		},
	}
	if g.Paused() {
		t.Fatal("fresh NotesGate reported paused")
	}
	// Cancellation is the caller's call (the run's context, read by Runner):
	// TestExplainerErrorAfterRunCancelDoesNotPauseNotes. A per-call timeout is
	// a failure: TestMainAdvanceExplainerTimeoutsPauseNotes.
	// Non-consecutive failures reset by RecordSuccess do not pause.
	for range MaxConsecutiveNotesFailed - 1 {
		if g.RecordFailure(errors.New("503")) {
			t.Fatal("paused before MaxConsecutiveNotesFailed")
		}
	}
	g.RecordSuccess()
	for range MaxConsecutiveNotesFailed - 1 {
		if g.RecordFailure(errors.New("503")) {
			t.Fatal("paused after RecordSuccess reset")
		}
	}
	if g.Paused() {
		t.Fatal("NotesGate should not be paused yet")
	}

	if !g.Pause("notes paused: openrouter 503") {
		t.Fatal("first Pause should return true")
	}
	if g.Pause("second reason") {
		t.Fatal("second Pause should return false")
	}
	if !g.Paused() || g.PauseReason() != "notes paused: openrouter 503" || pauseCalls != 1 || pauseReason != "notes paused: openrouter 503" {
		t.Fatalf("paused=%v reason=%q calls=%d onPause=%q", g.Paused(), g.PauseReason(), pauseCalls, pauseReason)
	}

	// Above-floor scored record is deferred with DeferPaused without calling Explainer.
	r, ex, l, k := scoredRunner(t, 80, g)
	if err := r.Advance(ctx, k); err != nil {
		t.Fatal(err)
	}
	got := rec(t, l, k)
	if ex.calls != 0 || got.Status != posting.Scored || got.Annotations[AnnNotesDeferred] != DeferPaused || !NotesDeferred(got) {
		t.Fatalf("above-floor while paused: calls=%d status=%s defer=%q", ex.calls, got.Status, got.Annotations[AnnNotesDeferred])
	}
	if g.Counts().Paused != 1 {
		t.Fatalf("Counts().Paused = %d, want 1", g.Counts().Paused)
	}

	// Below-floor scored record is still explained without a note.
	rLow, exLow, lLow, kLow := scoredRunner(t, 20, g)
	if err := rLow.Advance(ctx, kLow); err != nil {
		t.Fatal(err)
	}
	gotLow := rec(t, lLow, kLow)
	if exLow.calls != 0 || gotLow.Status != posting.Explained || gotLow.Annotations[AnnNotesSkipped] == "" {
		t.Fatalf("below-floor while paused: calls=%d status=%s skipped=%q", exLow.calls, gotLow.Status, gotLow.Annotations[AnnNotesSkipped])
	}
}

func TestMainAdvanceConsecutiveExplainerFailuresPauseNotes(t *testing.T) {
	l := openLedger(t)
	total := MaxConsecutiveFailed + 5
	posts := make([]posting.Posting, 0, total)
	keys := make([]posting.Key, 0, total)
	for i := range total {
		p := dupPost(t, fmt.Sprintf("live-%d", i+1), "Remote", longDesc+fmt.Sprintf(" #%d", i+1))
		posts = append(posts, p)
		keys = append(keys, p.Key)
	}
	reconcileFunnel(t, l, posts...)
	var pauseCalls int
	g := &NotesGate{
		MinRelevance: 10,
		Relevance:    fromRank,
		Spend:        fakeSpend{},
		SpendKey:     "notes",
		OnPause:      func(string) { pauseCalls++ },
	}
	ex := &failingExplainer{err: errors.New("openrouter 503")}
	r := &Runner{
		Ledger:    l,
		Triager:   &fakeTriager{ans: okAns("remote", 0.99)},
		Scorer:    fakeScorer{},
		Explainer: ex,
		Now:       func() time.Time { return t0 },
		Funnel:    Funnel{Notes: g},
	}

	rep, err := Advance(ctx, AdvancePlan{
		Limit:      total,
		Workers:    1,
		FillFunnel: true,
	}, AdvanceDeps{Records: l.All(), Advance: r.Advance, Runner: r})
	if err != nil {
		t.Fatalf("Advance returned error %v, want nil (explainer failures should pause notes instead of StopFailStreak)", err)
	}
	if !g.Paused() || pauseCalls != 1 {
		t.Fatalf("paused=%v pauseCalls=%d, want true and 1", g.Paused(), pauseCalls)
	}
	if ex.calls.Load() != MaxConsecutiveNotesFailed {
		t.Fatalf("explainer calls = %d, want %d", ex.calls.Load(), MaxConsecutiveNotesFailed)
	}
	if rep.Attempted != total || rep.Failed != MaxConsecutiveNotesFailed || rep.Notes.Paused != total-MaxConsecutiveNotesFailed {
		t.Fatalf("rep = %+v", rep)
	}
	var deferredPaused int
	for _, k := range keys {
		got := rec(t, l, k)
		if got.Status != posting.Scored {
			t.Fatalf("%s status = %s, want scored (never explained with empty note)", k, got.Status)
		}
		if got.Annotations[AnnNotesDeferred] == DeferPaused {
			deferredPaused++
		}
	}
	if deferredPaused != total-MaxConsecutiveNotesFailed {
		t.Fatalf("deferredPaused = %d, want %d", deferredPaused, total-MaxConsecutiveNotesFailed)
	}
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
		Notes:     NotesCounts{Below: 3, BudgetSpent: 1, Paused: 2},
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
		Notes:     NotesCounts{Below: 2, UnknownRelevance: 1, BudgetSpent: 4, Paused: 1},
	}
	got := MergeAdvanceReports(drain, main)
	if got.Attempted != 55 || got.Failed != 3 || got.Unread != 1 || got.Eligible != 115 ||
		got.Deferred != 60 || got.Limit != 40 || got.Stopped != StopCap {
		t.Fatalf("merged counts wrong: %+v", got)
	}
	if got.Notes != (NotesCounts{Below: 5, UnknownRelevance: 1, BudgetSpent: 5, Paused: 3}) {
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

// A per-call timeout (http.Client.Timeout, which errors.Is
// context.DeadlineExceeded) while the run's own context is live is an explainer
// outage like a 503: it must pause paid notes, not run into StopFailStreak and
// fail the whole run. Only the run's context ending is cancellation.
func TestMainAdvanceExplainerTimeoutsPauseNotes(t *testing.T) {
	l := openLedger(t)
	total := MaxConsecutiveFailed + 5
	posts := make([]posting.Posting, 0, total)
	for i := range total {
		posts = append(posts, dupPost(t, fmt.Sprintf("live-%d", i+1), "Remote", longDesc+fmt.Sprintf(" #%d", i+1)))
	}
	reconcileFunnel(t, l, posts...)
	g := &NotesGate{MinRelevance: 10, Relevance: fromRank, Spend: fakeSpend{}, SpendKey: "notes"}
	ex := &failingExplainer{err: fmt.Errorf("openrouter: Post \"https://example.invalid\": %w (Client.Timeout exceeded while awaiting headers)", context.DeadlineExceeded)}
	r := &Runner{
		Ledger:    l,
		Triager:   &fakeTriager{ans: okAns("remote", 0.99)},
		Scorer:    fakeScorer{},
		Explainer: ex,
		Now:       func() time.Time { return t0 },
		Funnel:    Funnel{Notes: g},
	}
	rep, err := Advance(ctx, AdvancePlan{Limit: total, Workers: 1, FillFunnel: true},
		AdvanceDeps{Records: l.All(), Advance: r.Advance, Runner: r})
	if err != nil {
		t.Fatalf("Advance returned %v, want nil (explainer timeouts should pause notes)", err)
	}
	if !g.Paused() || ex.calls.Load() != MaxConsecutiveNotesFailed {
		t.Fatalf("paused=%v explainer calls=%d, want true and %d", g.Paused(), ex.calls.Load(), MaxConsecutiveNotesFailed)
	}
	if rep.Notes.Paused != total-MaxConsecutiveNotesFailed {
		t.Fatalf("rep.Notes.Paused = %d, want %d", rep.Notes.Paused, total-MaxConsecutiveNotesFailed)
	}
}

// The run's own context ending is never an explainer failure: the gate stays
// unpaused however many in-flight calls return the context's error.
func TestExplainerErrorAfterRunCancelDoesNotPauseNotes(t *testing.T) {
	l := openLedger(t)
	p := dupPost(t, "live-1", "Remote", longDesc)
	reconcileFunnel(t, l, p)
	g := &NotesGate{MinRelevance: 10, Relevance: fromRank, Spend: fakeSpend{}, SpendKey: "notes"}
	cctx, cancel := context.WithCancel(ctx)
	ex := &cancelingExplainer{cancel: cancel}
	r := &Runner{
		Ledger:    l,
		Triager:   &fakeTriager{ans: okAns("remote", 0.99)},
		Scorer:    fakeScorer{},
		Explainer: ex,
		Now:       func() time.Time { return t0 },
		Funnel:    Funnel{Notes: g},
	}
	for range MaxConsecutiveNotesFailed + 1 {
		_ = r.Advance(cctx, p.Key)
	}
	if g.Paused() {
		t.Fatal("NotesGate paused on the run's own cancellation")
	}
}

// cancelingExplainer ends the run's context and answers with its error, as an
// in-flight call does when the run is stopped.
type cancelingExplainer struct{ cancel context.CancelFunc }

func (e *cancelingExplainer) Explain(ctx context.Context, _ ledger.Record) (string, error) {
	e.cancel()
	return "", ctx.Err()
}
