package pipeline

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/bharathvbcr/Vani/internal/ledger"
	"github.com/bharathvbcr/Vani/internal/posting"
)

// recorder builds RunStages that log their own name, so a test reads the order.
type recorder struct {
	log      []string
	counts   BoardCounts
	boardErr error
	nearErr  error
	plan     AdvancePlan
	advance  func(context.Context, posting.Key) error
	reports  []AdvanceReport
}

func (r *recorder) stages() RunStages {
	mark := func(s string) { r.log = append(r.log, s) }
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
		Advanced: func(rep AdvanceReport) { mark("advanced"); r.reports = append(r.reports, rep) },
	}
}

func TestRunStageOrder(t *testing.T) {
	r := &recorder{counts: BoardCounts{Configured: 1, Read: 1}, plan: AdvancePlan{Limit: 5, Workers: 1}}
	if err := Run(context.Background(), r.stages()); err != nil {
		t.Fatal(err)
	}
	want := []string{"start", "drain", "boards", "neardups", "logos", "plan", "warm", "deps", "advance gh:a:1", "advance gh:a:2", "advanced", "stop"}
	if !slices.Equal(r.log, want) {
		t.Fatalf("order\n got %v\nwant %v", r.log, want)
	}
	if len(r.reports) != 1 || r.reports[0].Attempted != 2 {
		t.Fatalf("reports %+v", r.reports)
	}
}

func TestRunIdentitySweepStageOrderAndError(t *testing.T) {
	r := &recorder{counts: BoardCounts{Configured: 1, Read: 1}, plan: AdvancePlan{Limit: 5, Workers: 1}}
	st := r.stages()
	st.IdentitySweep = func(context.Context) error { r.log = append(r.log, "identity_sweep"); return nil }
	st.Exclusions = func(context.Context) error { r.log = append(r.log, "exclusions"); return nil }
	if err := Run(context.Background(), st); err != nil {
		t.Fatal(err)
	}
	want := []string{"start", "drain", "boards", "identity_sweep", "neardups", "exclusions", "logos", "plan", "warm", "deps", "advance gh:a:1", "advance gh:a:2", "advanced", "stop"}
	if !slices.Equal(r.log, want) {
		t.Fatalf("order\n got %v\nwant %v", r.log, want)
	}

	boom := errors.New("sweep failed")
	r2 := &recorder{counts: BoardCounts{Configured: 1, Read: 1}, plan: AdvancePlan{Limit: 5, Workers: 1}}
	st2 := r2.stages()
	st2.IdentitySweep = func(context.Context) error { r2.log = append(r2.log, "identity_sweep"); return boom }
	if err := Run(context.Background(), st2); !errors.Is(err, boom) || slices.Contains(r2.log, "neardups") || r2.log[len(r2.log)-1] != "stop" {
		t.Fatalf("identity_sweep error: %v %v", err, r2.log)
	}
}

// --list-only ends the run after the listing: nothing is warmed, advanced or
// reported, and the stop still runs.
func TestRunSkipEndsAfterTheListing(t *testing.T) {
	var warned []string
	r := &recorder{plan: AdvancePlan{Limit: 5, Workers: 1, Skip: true, Warn: func(f string, a ...any) { warned = append(warned, f) }}}
	if err := Run(context.Background(), r.stages()); err != nil {
		t.Fatal(err)
	}
	want := []string{"start", "drain", "boards", "neardups", "logos", "plan", "stop"}
	if !slices.Equal(r.log, want) || len(r.reports) != 0 {
		t.Fatalf("order %v, reports %v", r.log, r.reports)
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

// A cancelled run stops before the advance plan is read.
func TestRunCancelledBeforeAdvance(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	r := &recorder{plan: AdvancePlan{Limit: 5, Workers: 1}}
	st := r.stages()
	st.Logos = func(context.Context) { cancel() }
	if err := Run(ctx, st); !errors.Is(err, context.Canceled) || slices.Contains(r.log, "plan") {
		t.Fatalf("%v %v", err, r.log)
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
