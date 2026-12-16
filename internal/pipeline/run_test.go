package pipeline

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/bharathvbcr/Vani/internal/ledger"
	"github.com/bharathvbcr/Vani/internal/posting"
)

// recorder builds RunStages that log their own name, so a test reads the order.
type recorder struct {
	mu       sync.Mutex
	log      []string
	counts   BoardCounts
	boardErr error
	nearErr  error
	plan     AdvancePlan
	advance  func(context.Context, posting.Key) error
	reports  []AdvanceReport
}

func (r *recorder) mark(s string) {
	r.mu.Lock()
	r.log = append(r.log, s)
	r.mu.Unlock()
}

func (r *recorder) snapshot() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.log)
}

func (r *recorder) withoutLogos() []string {
	var out []string
	for _, s := range r.snapshot() {
		if s != "logos" {
			out = append(out, s)
		}
	}
	return out
}

func (r *recorder) stages() RunStages {
	mark := r.mark
	return RunStages{
		Start: func(context.Context) (func(), error) { mark("start"); return func() { mark("stop") }, nil },
		Drain: func(context.Context) { mark("drain") },
		Boards: func(context.Context) (BoardCounts, error) {
			mark("boards")
			return r.counts, r.boardErr
		},
		NearDups: func(context.Context) error { mark("neardups"); return r.nearErr },
		Logos:    func(context.Context) { mark("logos") },
		Plan:     func() AdvancePlan { mark("plan"); return r.plan },
		Warm:     func(context.Context) { mark("warm") },
		Deps: func() AdvanceDeps {
			mark("deps")
			recs := []ledger.Record{{Key: "gh:a:1", Status: posting.Live}, {Key: "gh:a:2", Status: posting.Live}}
			return AdvanceDeps{Records: recs, Advance: func(ctx context.Context, k posting.Key) error {
				mark("advance " + string(k))
				if r.advance != nil {
					return r.advance(ctx, k)
				}
				return nil
			}}
		},
		Advanced: func(rep AdvanceReport) {
			mark("advanced")
			r.mu.Lock()
			r.reports = append(r.reports, rep)
			r.mu.Unlock()
		},
	}
}

func TestRunStageOrder(t *testing.T) {
	r := &recorder{counts: BoardCounts{Configured: 1, Read: 1}, plan: AdvancePlan{Limit: 5, Workers: 1}}
	if err := Run(context.Background(), r.stages()); err != nil {
		t.Fatal(err)
	}
	want := []string{"start", "drain", "boards", "neardups", "plan", "warm", "deps", "advance gh:a:1", "advance gh:a:2", "advanced", "stop"}
	if got := r.withoutLogos(); !slices.Equal(got, want) {
		t.Fatalf("order\n got %v\nwant %v", got, want)
	}
	all := r.snapshot()
	logoIdx := slices.Index(all, "logos")
	nearIdx := slices.Index(all, "neardups")
	stopIdx := slices.Index(all, "stop")
	if logoIdx <= nearIdx || logoIdx >= stopIdx {
		t.Fatalf("logos must run after neardups and before stop: %v", all)
	}
	if len(r.reports) != 1 || r.reports[0].Attempted != 2 {
		t.Fatalf("reports %+v", r.reports)
	}
}

// --list-only ends the run after the listing: nothing is warmed, advanced or
// reported, and both logos and stop still finish.
func TestRunSkipEndsAfterTheListing(t *testing.T) {
	var warned []string
	r := &recorder{plan: AdvancePlan{Limit: 5, Workers: 1, Skip: true, Warn: func(f string, a ...any) { warned = append(warned, f) }}}
	if err := Run(context.Background(), r.stages()); err != nil {
		t.Fatal(err)
	}
	want := []string{"start", "drain", "boards", "neardups", "plan", "stop"}
	if got := r.withoutLogos(); !slices.Equal(got, want) || len(r.reports) != 0 {
		t.Fatalf("order %v, reports %v", got, r.reports)
	}
	all := r.snapshot()
	logoIdx := slices.Index(all, "logos")
	nearIdx := slices.Index(all, "neardups")
	stopIdx := slices.Index(all, "stop")
	if logoIdx <= nearIdx || logoIdx >= stopIdx {
		t.Fatalf("logos must run after neardups and before stop: %v", all)
	}
	if len(warned) != 1 || !strings.Contains(warned[0], "advance phase skipped") {
		t.Fatalf("warnings %v", warned)
	}
}

// Boards configured and none read fails the run before near-duplicates and
// advance; no boards configured is not that failure.
func TestRunNoBoardRead(t *testing.T) {
	r := &recorder{counts: BoardCounts{Configured: 2}, plan: AdvancePlan{Limit: 5, Workers: 1}}
	err := Run(context.Background(), r.stages())
	if !errors.Is(err, ErrNoBoardRead) || err.Error() != "no board could be read" {
		t.Fatalf("err = %v", err)
	}
	if want := []string{"start", "drain", "boards", "stop"}; !slices.Equal(r.log, want) {
		t.Fatalf("order %v, want %v", r.log, want)
	}
	r = &recorder{plan: AdvancePlan{Limit: 5, Workers: 1}}
	if err := Run(context.Background(), r.stages()); err != nil {
		t.Fatalf("zero configured boards: %v", err)
	}
}

func TestRunStageErrorsStopTheRun(t *testing.T) {
	boom := errors.New("boom")
	r := &recorder{boardErr: boom, plan: AdvancePlan{Limit: 5, Workers: 1}}
	if err := Run(context.Background(), r.stages()); !errors.Is(err, boom) || slices.Contains(r.log, "neardups") {
		t.Fatalf("board error: %v %v", err, r.log)
	}
	r = &recorder{nearErr: boom, plan: AdvancePlan{Limit: 5, Workers: 1}}
	if err := Run(context.Background(), r.stages()); !errors.Is(err, boom) || slices.Contains(r.log, "plan") || r.log[len(r.log)-1] != "stop" {
		t.Fatalf("near-dup error: %v %v", err, r.log)
	}
}

// A cancelled run stops before Logos and before the advance plan is read.
func TestRunCancelledBeforeAdvance(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	r := &recorder{plan: AdvancePlan{Limit: 5, Workers: 1}}
	st := r.stages()
	st.Exclusions = func(context.Context) error { cancel(); return nil }
	if err := Run(ctx, st); !errors.Is(err, context.Canceled) || slices.Contains(r.snapshot(), "plan") || slices.Contains(r.snapshot(), "logos") {
		t.Fatalf("%v %v", err, r.snapshot())
	}
}

// Warm and Advance start immediately without waiting for Logos to finish, and
// Logos is always joined before stop() runs.
func TestRunLogosOverlapsWithWarmAndAdvance(t *testing.T) {
	logoStarted := make(chan struct{})
	releaseLogos := make(chan struct{})
	var (
		logosFinished atomic.Bool
		warmSawLogos  atomic.Bool
		advSawLogos   atomic.Bool
		stopSawLogos  atomic.Bool
	)
	r := &recorder{counts: BoardCounts{Configured: 1, Read: 1}, plan: AdvancePlan{Limit: 5, Workers: 1}}
	st := r.stages()
	st.Start = func(context.Context) (func(), error) {
		r.mark("start")
		return func() {
			stopSawLogos.Store(logosFinished.Load())
			r.mark("stop")
		}, nil
	}
	st.Logos = func(ctx context.Context) {
		close(logoStarted)
		<-releaseLogos
		logosFinished.Store(true)
		r.mark("logos")
	}
	st.Warm = func(context.Context) {
		<-logoStarted
		warmSawLogos.Store(!logosFinished.Load())
		r.mark("warm")
	}
	r.advance = func(context.Context, posting.Key) error {
		advSawLogos.Store(!logosFinished.Load())
		return nil
	}
	st.Backfill = func(context.Context) {
		r.mark("backfill")
		close(releaseLogos)
	}
	if err := Run(context.Background(), st); err != nil {
		t.Fatalf("Run: %v", err)
	}
	if !warmSawLogos.Load() || !advSawLogos.Load() {
		t.Fatalf("Warm (%v) and Advance (%v) must start while Logos is still running", warmSawLogos.Load(), advSawLogos.Load())
	}
	if !stopSawLogos.Load() {
		t.Fatal("stop() ran before Logos finished")
	}
}

// --list-only waits for the concurrent Logos goroutine to finish naturally
// before returning and before stop() runs.
func TestRunSkipWaitsForLogosBeforeReturning(t *testing.T) {
	var (
		logosFinished atomic.Bool
		stopSawLogos  atomic.Bool
	)
	r := &recorder{plan: AdvancePlan{Limit: 5, Workers: 1, Skip: true}}
	st := r.stages()
	st.Start = func(context.Context) (func(), error) {
		return func() {
			stopSawLogos.Store(logosFinished.Load())
		}, nil
	}
	st.Logos = func(ctx context.Context) {
		time.Sleep(25 * time.Millisecond)
		if ctx.Err() != nil {
			t.Errorf("logoCtx unexpectedly cancelled during --list-only: %v", ctx.Err())
		}
		logosFinished.Store(true)
	}
	if err := Run(context.Background(), st); err != nil {
		t.Fatalf("Run: %v", err)
	}
	if !logosFinished.Load() || !stopSawLogos.Load() {
		t.Fatalf("logosFinished=%v stopSawLogos=%v; both must be true", logosFinished.Load(), stopSawLogos.Load())
	}
}

// Parent ctx cancellation cancels the logo sub-context and joins the logo
// goroutine before Run returns and before stop() executes.
func TestRunCancelShutsDownLogosBeforeStop(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	logoStarted := make(chan struct{})
	var (
		logosExited  atomic.Bool
		stopSawLogos atomic.Bool
	)
	r := &recorder{counts: BoardCounts{Configured: 1, Read: 1}, plan: AdvancePlan{Limit: 5, Workers: 1}}
	st := r.stages()
	st.Start = func(context.Context) (func(), error) {
		return func() {
			stopSawLogos.Store(logosExited.Load())
		}, nil
	}
	st.Logos = func(logoCtx context.Context) {
		close(logoStarted)
		<-logoCtx.Done()
		time.Sleep(10 * time.Millisecond)
		logosExited.Store(true)
	}
	r.advance = func(context.Context, posting.Key) error {
		<-logoStarted
		cancel()
		return context.Canceled
	}
	err := Run(ctx, st)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want context.Canceled", err)
	}
	if !logosExited.Load() || !stopSawLogos.Load() {
		t.Fatalf("logosExited=%v stopSawLogos=%v; Logos must exit before stop()", logosExited.Load(), stopSawLogos.Load())
	}
}

// An early error in Advance (here a refused phase) leaves the logo refresh
// running on the run's ctx: it is not cut short, and it finishes before stop()
// runs. A refusal for a backend outage must not keep icons from refreshing.
func TestRunEarlyErrorLetsLogosFinishBeforeStop(t *testing.T) {
	advanced := make(chan struct{})
	var (
		logoCancelled atomic.Bool
		logosExited   atomic.Bool
		stopSawLogos  atomic.Bool
	)
	r := &recorder{plan: AdvancePlan{Limit: 0, Workers: 1}}
	st := r.stages()
	st.Start = func(context.Context) (func(), error) {
		return func() {
			stopSawLogos.Store(logosExited.Load())
		}, nil
	}
	st.Advanced = func(AdvanceReport) { close(advanced) }
	st.Logos = func(logoCtx context.Context) {
		<-advanced
		select {
		case <-logoCtx.Done():
			logoCancelled.Store(true)
		case <-time.After(200 * time.Millisecond):
		}
		logosExited.Store(true)
	}
	if err := Run(context.Background(), st); err == nil {
		t.Fatal("expected Advance refusal error")
	}
	if logoCancelled.Load() {
		t.Fatal("an advance error cancelled the logo refresh")
	}
	if !logosExited.Load() || !stopSawLogos.Load() {
		t.Fatalf("logosExited=%v stopSawLogos=%v; Logos must finish before stop()", logosExited.Load(), stopSawLogos.Load())
	}
}

// A refused advance phase still hands its (empty) report to the run and fails it.
func TestRunAdvanceRefusalReachesAdvanced(t *testing.T) {
	r := &recorder{plan: AdvancePlan{Limit: 0, Workers: 1}}
	err := Run(context.Background(), r.stages())
	if err == nil || !strings.Contains(err.Error(), "advance limit 0 must be above 0") || len(r.reports) != 1 {
		t.Fatalf("%v %v", err, r.reports)
	}
}

func TestRunRequiresItsStages(t *testing.T) {
	for name, drop := range map[string]func(*RunStages){
		"start":    func(s *RunStages) { s.Start = nil },
		"boards":   func(s *RunStages) { s.Boards = nil },
		"neardups": func(s *RunStages) { s.NearDups = nil },
		"plan":     func(s *RunStages) { s.Plan = nil },
		"deps":     func(s *RunStages) { s.Deps = nil },
	} {
		r := &recorder{}
		st := r.stages()
		drop(&st)
		if err := Run(context.Background(), st); !errors.Is(err, ErrStageMissing) || len(r.log) != 0 {
			t.Errorf("%s: err %v, ran %v", name, err, r.log)
		}
	}
	// Optional stages may be absent.
	r := &recorder{plan: AdvancePlan{Limit: 1, Workers: 1}}
	st := r.stages()
	st.Drain, st.Logos, st.Warm, st.Advanced = nil, nil, nil, nil
	if err := Run(context.Background(), st); err != nil {
		t.Fatal(err)
	}
}

// A failing Start never reaches the other stages, and no stop is owed.
func TestRunStartFailure(t *testing.T) {
	boom := errors.New("no backend")
	r := &recorder{}
	st := r.stages()
	st.Start = func(context.Context) (func(), error) { return nil, boom }
	if err := Run(context.Background(), st); !errors.Is(err, boom) || len(r.log) != 0 {
		t.Fatalf("%v %v", err, r.log)
	}
}

func TestPrefilterDropperOnlyDropsLivePostings(t *testing.T) {
	if (DropPolicy{}).TitleDrops() != nil || (DropPolicy{}).PrefilterDropper() != nil || (DropPolicy{}).PrefilterDropperProtected(func(posting.Key) bool { return true }) != nil {
		t.Fatal("a policy that reads no titles must give nil")
	}
}

func TestPrefilterDropperProtectedMatchesRunnerAndOutageAccounting(t *testing.T) {
	p := DropPolicy{
		Rules:     titleRules,
		ReadTitle: readsOn(map[string]TitleReading{"Staff": {Slot: "seniority", Value: "staff_plus"}}),
		Exclude:   excludeTitle("Intern"),
	}
	markedKey := posting.Key("gh:acme:1")
	unmarkedKey := posting.Key("gh:acme:2")
	bothKey := posting.Key("gh:acme:3")
	protect := func(k posting.Key) bool { return k == markedKey || k == bothKey }

	drop := p.PrefilterDropperProtected(protect)
	if drop == nil {
		t.Fatal("expected non-nil dropper")
	}
	markedRec := ledger.Record{Key: markedKey, Status: posting.Live, Posting: posting.Posting{Key: markedKey, Title: "Engineer Intern"}}
	unmarkedRec := ledger.Record{Key: unmarkedKey, Status: posting.Live, Posting: posting.Posting{Key: unmarkedKey, Title: "Engineer Intern"}}
	bothRec := ledger.Record{Key: bothKey, Status: posting.Live, Posting: posting.Posting{Key: bothKey, Title: "Staff Intern",
		// A staff_plus title reading drops only on description text (#94).
		Description: "Requires 10+ years of engineering experience."}}
	scoredRec := unmarkedRec
	scoredRec.Status = posting.Scored

	if drop(markedRec) {
		t.Error("protected Live posting matching only an exclusion must not be dropped")
	}
	if !drop(unmarkedRec) {
		t.Error("unprotected Live posting matching an exclusion must be dropped")
	}
	if !drop(bothRec) {
		t.Error("protected Live posting matching a title rule must still be dropped")
	}
	if drop(scoredRec) {
		t.Error("non-Live record must not be dropped")
	}

	// Listing-time droppers stay unprotected.
	if !p.TitleDrops()("Engineer Intern") || !p.ListedDrops()(posting.Posting{Title: "Engineer Intern"}) {
		t.Error("TitleDrops and ListedDrops must stay unprotected")
	}

	// Advance outage accounting: a protected Live posting is not counted as a
	// free drop, so when the backend returns ErrTriageUnavailable on it, Advance
	// reports an unread outage rather than silently succeeding.
	rep, err := Advance(context.Background(), AdvancePlan{
		Limit:     5,
		Workers:   1,
		TitleDrop: drop,
	}, AdvanceDeps{
		Records: []ledger.Record{markedRec},
		Advance: func(context.Context, posting.Key) error { return ErrTriageUnavailable },
	})
	if err == nil || rep.Unread != 1 {
		t.Fatalf("expected backend outage error with Unread=1 for protected posting, got err=%v rep=%+v", err, rep)
	}
}

// BenchmarkRunLogosOverlapWithAdvance measures pipeline.Run wall time when
// Logos takes 40ms and Advance takes 60ms, confirming overlap removes logo
// latency from the critical path.
func BenchmarkRunLogosOverlapWithAdvance(b *testing.B) {
	const (
		logoDur    = 40 * time.Millisecond
		advanceDur = 60 * time.Millisecond
	)
	recs := []ledger.Record{{Key: "gh:a:1", Status: posting.Live}}
	b.ResetTimer()
	for b.Loop() {
		err := Run(context.Background(), RunStages{
			Start:    func(context.Context) (func(), error) { return func() {}, nil },
			Boards:   func(context.Context) (BoardCounts, error) { return BoardCounts{Configured: 1, Read: 1}, nil },
			NearDups: func(context.Context) error { return nil },
			Logos: func(ctx context.Context) {
				t := time.NewTimer(logoDur)
				defer t.Stop()
				select {
				case <-ctx.Done():
				case <-t.C:
				}
			},
			Plan: func() AdvancePlan { return AdvancePlan{Limit: 5, Workers: 1} },
			Deps: func() AdvanceDeps {
				return AdvanceDeps{
					Records: recs,
					Advance: func(ctx context.Context, _ posting.Key) error {
						t := time.NewTimer(advanceDur)
						defer t.Stop()
						select {
						case <-ctx.Done():
							return ctx.Err()
						case <-t.C:
							return nil
						}
					},
				}
			},
		})
		if err != nil {
			b.Fatalf("Run: %v", err)
		}
	}
}

// A list-only run whose ctx ends while it waits at the logo join is a
// cancelled run, not a finished one (PR #673 review 4941283748).
func TestRunListOnlyCancelledAtTheLogoJoinReturnsCtxErr(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	r := &recorder{plan: AdvancePlan{Limit: 5, Workers: 1, Skip: true}}
	st := r.stages()
	st.Logos = func(logoCtx context.Context) {
		cancel()
		<-logoCtx.Done()
	}
	if err := Run(ctx, st); !errors.Is(err, context.Canceled) {
		t.Fatalf("Run = %v, want context.Canceled", err)
	}
}

// A stage error already chosen is kept when ctx also ends at the join.
func TestRunStageErrorKeptWhenCancelledAtTheLogoJoin(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	advanced := make(chan struct{})
	r := &recorder{plan: AdvancePlan{Limit: 0, Workers: 1}}
	st := r.stages()
	st.Advanced = func(AdvanceReport) { close(advanced) }
	st.Logos = func(context.Context) {
		<-advanced
		cancel()
	}
	err := Run(ctx, st)
	if err == nil || errors.Is(err, context.Canceled) {
		t.Fatalf("Run = %v, want the advance refusal", err)
	}
}

// The logo stage's own budget ending is its business: the run still ends well.
func TestRunLogoBudgetTimeoutStaysWarnOnly(t *testing.T) {
	r := &recorder{plan: AdvancePlan{Limit: 5, Workers: 1, Skip: true}}
	st := r.stages()
	st.Logos = func(ctx context.Context) {
		budget, cancel := context.WithTimeout(ctx, time.Millisecond)
		defer cancel()
		<-budget.Done()
	}
	if err := Run(context.Background(), st); err != nil {
		t.Fatalf("Run = %v, want nil", err)
	}
}

// A panic in the logo stage is re-raised on Run's goroutine at the join, where
// the caller's per-run recover (guardedRun) can record it, and stop still runs.
func TestRunLogoPanicIsReraisedOnTheRunGoroutine(t *testing.T) {
	var stopped atomic.Bool
	r := &recorder{plan: AdvancePlan{Limit: 5, Workers: 1}}
	st := r.stages()
	st.Start = func(context.Context) (func(), error) { return func() { stopped.Store(true) }, nil }
	st.Logos = func(context.Context) { panic("logo boom") }
	var got any
	func() {
		defer func() { got = recover() }()
		_ = Run(context.Background(), st)
	}()
	if got != "logo boom" {
		t.Fatalf("recovered %v, want the logo stage's panic", got)
	}
	if !stopped.Load() {
		t.Fatal("stop did not run after the logo panic")
	}
}
