package pipeline

import (
	"context"
	"testing"
	"time"

	"github.com/bharathvbcr/Vani/internal/ledger"
	"github.com/bharathvbcr/Vani/internal/posting"
	"github.com/bharathvbcr/Vani/internal/sources"
)

func TestBoardLivenessStateMachineTransitions(t *testing.T) {
	t0 := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	policy := DefaultBoardLivenessPolicy()

	// Healthy -> Windowed -> Healthy -> EmptySuspect -> Stale -> Gone404 -> Healthy.
	var r BoardHealthRecord
	r = r.ApplyAttempt(BoardAttempt{GoodRead: true, Outcome: "read", ListedKnown: true, ListedCount: 5}, t0, policy)
	if r.State != BoardHealthy {
		t.Fatalf("initial healthy = %q, want %q", r.State, BoardHealthy)
	}

	// Windowed read transitions to BoardWindowed.
	r = r.ApplyAttempt(BoardAttempt{GoodRead: true, Outcome: "read", Windowed: true, ListedKnown: true, ListedCount: 5}, t0.Add(time.Hour), policy)
	if r.State != BoardWindowed || !r.Windowed {
		t.Fatalf("windowed = %q (windowed=%v), want %q", r.State, r.Windowed, BoardWindowed)
	}

	// Zero-listing streak for 7+ days and 3+ reads -> empty_suspect.
	var z BoardHealthRecord
	z = z.ApplyAttempt(BoardAttempt{GoodRead: true, Outcome: "read", ListedKnown: true, ListedCount: 0}, t0, policy)
	z = z.ApplyAttempt(BoardAttempt{GoodRead: true, Outcome: "read", ListedKnown: true, ListedCount: 0}, t0.Add(3*24*time.Hour), policy)
	if z.State != BoardHealthy {
		t.Fatalf("2 zero reads = %q, want healthy", z.State)
	}
	z = z.ApplyAttempt(BoardAttempt{GoodRead: true, Outcome: "read", ListedKnown: true, ListedCount: 0}, t0.Add(7*24*time.Hour), policy)
	if z.State != BoardEmptySuspect {
		t.Fatalf("3 zero reads over 7d = %q, want %q", z.State, BoardEmptySuspect)
	}

	// Consecutive 404s -> stale after 36h, then gone_404 after 7d & 3+ runs.
	var g BoardHealthRecord
	g = g.ApplyAttempt(BoardAttempt{GoodRead: true, Outcome: "read", ListedKnown: true, ListedCount: 3}, t0, policy)
	g = g.ApplyAttempt(BoardAttempt{Outcome: "failed", LastError: "sources: board not found", NotFound: true}, t0.Add(24*time.Hour), policy)
	if g.State != BoardHealthy || g.NotFoundRuns != 1 {
		t.Fatalf("first 404 = %q runs=%d, want healthy runs=1", g.State, g.NotFoundRuns)
	}
	g = g.ApplyAttempt(BoardAttempt{Outcome: "failed", LastError: "sources: board not found", NotFound: true}, t0.Add(48*time.Hour), policy)
	if g.State != BoardStale || g.NotFoundRuns != 2 {
		t.Fatalf("second 404 at 48h = %q runs=%d, want stale runs=2", g.State, g.NotFoundRuns)
	}
	// Transient 500 resets the consecutive 404 streak.
	g = g.ApplyAttempt(BoardAttempt{Outcome: "failed", LastError: "HTTP 500", NotFound: false}, t0.Add(72*time.Hour), policy)
	if g.NotFoundRuns != 0 || !g.NotFoundSince.IsZero() {
		t.Fatalf("transient 500 did not reset 404 streak: runs=%d since=%v", g.NotFoundRuns, g.NotFoundSince)
	}
	// Restart 404 streak: 3 runs over 7 days transitions to gone_404.
	g = g.ApplyAttempt(BoardAttempt{Outcome: "failed", LastError: "sources: board not found", NotFound: true}, t0.Add(4*24*time.Hour), policy)
	g = g.ApplyAttempt(BoardAttempt{Outcome: "failed", LastError: "sources: board not found", NotFound: true}, t0.Add(8*24*time.Hour), policy)
	if g.State != BoardStale {
		t.Fatalf("only 2 404 runs = %q, want stale", g.State)
	}
	g = g.ApplyAttempt(BoardAttempt{Outcome: "failed", LastError: "sources: board not found", NotFound: true}, t0.Add(11*24*time.Hour), policy)
	if g.State != BoardGone404 || !g.IsGone404(t0.Add(11*24*time.Hour), policy) {
		t.Fatalf("3 404 runs over 7d = %q, want %q", g.State, BoardGone404)
	}

	// Recovery resets all failure and 404 counters immediately.
	g = g.ApplyAttempt(BoardAttempt{GoodRead: true, Outcome: "read", ListedKnown: true, ListedCount: 2}, t0.Add(12*24*time.Hour), policy)
	if g.State != BoardHealthy || g.Fails != 0 || g.NotFoundRuns != 0 || !g.NotFoundSince.IsZero() {
		t.Fatalf("recovered = %+v, want healthy with zero counters", g)
	}
}

func TestBoardLivenessClockSkewSanitizesNotFound(t *testing.T) {
	now := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	policy := DefaultBoardLivenessPolicy()
	r := BoardHealthRecord{
		Fails:         5,
		FailSince:     now.Add(-10 * 24 * time.Hour),
		NotFoundSince: now.Add(MaxStampAhead + 2*time.Hour),
		NotFoundRuns:  5,
	}
	if r.IsGone404(now, policy) {
		t.Fatal("future NotFoundSince must be sanitized and never trigger gone_404")
	}
}

func TestSnapshotBoardStatesPresentFlag(t *testing.T) {
	at := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	wl := []sources.Board{
		{ATS: posting.Greenhouse, Token: "ok"},
		{ATS: posting.Ashby, Token: "dead"},
	}
	keyFn := func(ats, tok string) string { return ats + ":" + tok }
	recs := map[string]BoardHealthRecord{
		"gh:ok":   {LastOK: at, Outcome: "read"},
		"ab:dead": {LastOK: at, Outcome: "read"},
	}
	snap := SnapshotBoardStates(recs, wl, keyFn, at, DefaultBoardLivenessPolicy())
	if !snap.Present {
		t.Fatal("SnapshotBoardStates must set Present=true even when no board is stale")
	}
	if len(snap.Stale) != 0 || len(snap.Gone404) != 0 {
		t.Fatalf("expected empty Stale/Gone404, got stale=%v gone=%v", snap.Stale, snap.Gone404)
	}
}

func TestExpireGoneBoardsOptInAndProtection(t *testing.T) {
	ctx := context.Background()
	l := openLedger(t)
	now := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	b := sources.Board{ATS: posting.Greenhouse, Token: "migrated", Company: "MigratedCo"}
	pOpen := ghJob(t, "1", "Open Role", "Remote", "https://boards.greenhouse.io/migrated/jobs/1")
	pOpen.Key = "gh:migrated:1"
	pProtected := ghJob(t, "2", "Saved Role", "Remote", "https://boards.greenhouse.io/migrated/jobs/2")
	pProtected.Key = "gh:migrated:2"
	pWorked := ghJob(t, "3", "Worked Role", "Remote", "https://boards.greenhouse.io/migrated/jobs/3")
	pWorked.Key = "gh:migrated:3"
	pOther := ghJob(t, "4", "Healthy Board Role", "Remote", "https://boards.greenhouse.io/acme/jobs/4")
	pOther.Key = "gh:acme:4"

	rc := NewReconciler(l)
	if _, err := rc.Reconcile(ctx, b, []posting.Posting{pOpen, pProtected, pWorked}, now.Add(-10*24*time.Hour)); err != nil {
		t.Fatal(err)
	}
	if _, err := rc.Reconcile(ctx, board, []posting.Posting{pOther}, now.Add(-10*24*time.Hour)); err != nil {
		t.Fatal(err)
	}

	gone := map[string]bool{b.KeyPrefix(): true}

	// Disabled by default: nothing closes.
	rep, err := ExpireGoneBoards(ctx, l, gone, now, GoneExpiryOptions{Enabled: false})
	if err != nil || rep.Closed != 0 {
		t.Fatalf("disabled ExpireGoneBoards = %+v %v, want Closed=0", rep, err)
	}

	// Clock behind guard: skip closing when ledger has events ahead of now.
	rep, err = ExpireGoneBoards(ctx, l, gone, now.Add(-11*24*time.Hour), GoneExpiryOptions{Enabled: true})
	if err != nil || !rep.ClockBehind || rep.Closed != 0 {
		t.Fatalf("clock-behind ExpireGoneBoards = %+v %v, want ClockBehind=true Closed=0", rep, err)
	}

	// Enabled: closes only unmarked, unworked-on postings on gone boards.
	rep, err = ExpireGoneBoards(ctx, l, gone, now, GoneExpiryOptions{
		Enabled:   true,
		Protected: func(k posting.Key) bool { return k == pProtected.Key },
		WorkedOn:  func(k posting.Key) bool { return k == pWorked.Key },
	})
	if err != nil {
		t.Fatalf("ExpireGoneBoards: %v", err)
	}
	if rep.Open != 3 || rep.Closed != 1 || rep.Protected != 2 {
		t.Fatalf("ExpireGoneBoards = %+v, want Open=3 Closed=1 Protected=2", rep)
	}
	if r := rec(t, l, pOpen.Key); r.Status != posting.Dead || r.Annotations[DiedFromKey] != string(posting.Live) {
		t.Fatalf("pOpen = %s ann=%v, want Dead with DiedFromKey=live", r.Status, r.Annotations)
	}
	if r := rec(t, l, pProtected.Key); r.Status != posting.Live {
		t.Fatalf("pProtected was closed: %s", r.Status)
	}
	if r := rec(t, l, pWorked.Key); r.Status != posting.Live {
		t.Fatalf("pWorked was closed: %s", r.Status)
	}
	if r := rec(t, l, pOther.Key); r.Status != posting.Live {
		t.Fatalf("pOther on healthy board was closed: %s", r.Status)
	}
}

func TestBoardPolicyDiceChurnWithoutEngineEdits(t *testing.T) {
	ctx := context.Background()
	t.Run("custom ordinary hold keeps churning Dice postings open for 7 days", func(t *testing.T) {
		l := openLedger(t)
		b := sources.Board{ATS: posting.Dice, Token: "go", Company: "Dice"}
		p1 := posting.Posting{Key: "dc:go:1", ATS: posting.Dice, Company: "Co", Title: "Go Eng", Description: "Body 1"}
		p2 := posting.Posting{Key: "dc:go:2", ATS: posting.Dice, Company: "Co", Title: "Go Eng 2", Description: "Body 2"}
		p3 := posting.Posting{Key: "dc:go:3", ATS: posting.Dice, Company: "Co", Title: "Go Eng 3", Description: "Body 3"}
		p4 := posting.Posting{Key: "dc:go:4", ATS: posting.Dice, Company: "Co", Title: "Go Eng 4", Description: "Body 4"}
		p5 := posting.Posting{Key: "dc:go:5", ATS: posting.Dice, Company: "Co", Title: "Go Eng 5", Description: "Body 5"}
		all := []posting.Posting{p1, p2, p3, p4, p5}

		rc := NewReconciler(l)
		if err := rc.SetBoardPolicies(map[string]BoardPolicy{
			string(posting.Dice): {OrdinaryHold: 7 * 24 * time.Hour},
		}); err != nil {
			t.Fatal(err)
		}
		if _, err := rc.Reconcile(ctx, b, all, t0); err != nil {
			t.Fatal(err)
		}
		// Absent for 6 days: still held (under 7-day ordinary hold).
		for d := 1; d <= 6; d++ {
			s, err := rc.Reconcile(ctx, b, all[1:], day(d))
			if err != nil {
				t.Fatal(err)
			}
			if s.Dead != 0 {
				t.Fatalf("day %d: died early under 7d Dice ordinary hold: %+v", d, s)
			}
		}
		// Day 8: now past 7 days since first miss (day 1) -> closes cleanly.
		s, err := rc.Reconcile(ctx, b, all[1:], day(8))
		if err != nil {
			t.Fatal(err)
		}
		if s.Dead != 1 || s.MassDead != 0 {
			t.Fatalf("day 8: %+v, want Dead=1 MassDead=0", s)
		}
	})

	t.Run("windowed board policy folds Dice as ReconcileWindow", func(t *testing.T) {
		l := openLedger(t)
		b := sources.Board{ATS: posting.Dice, Token: "ml", Company: "Dice"}
		p1 := posting.Posting{Key: "dc:ml:1", ATS: posting.Dice, Company: "Co", Title: "ML Eng 1", Description: "Body 1"}
		p2 := posting.Posting{Key: "dc:ml:2", ATS: posting.Dice, Company: "Co", Title: "ML Eng 2", Description: "Body 2"}

		rc := NewReconciler(l)
		if err := rc.SetBoardPolicies(map[string]BoardPolicy{
			b.KeyPrefix(): {Windowed: true},
		}); err != nil {
			t.Fatal(err)
		}
		if _, err := rc.Reconcile(ctx, b, []posting.Posting{p1, p2}, t0); err != nil {
			t.Fatal(err)
		}
		// Empty listing on a windowed-policy board is not a true mass absence.
		s, err := rc.Reconcile(ctx, b, nil, day(1))
		if err != nil {
			t.Fatal(err)
		}
		if s.Mass || s.MassMarked != 0 || s.Missed != 2 {
			t.Fatalf("windowed policy day 1: %+v, want Mass=false Missed=2", s)
		}
		if r := rec(t, l, p1.Key); r.Annotations[MassShortKey] != massShortValue {
			t.Fatalf("p1 MassShortKey = %q, want %q", r.Annotations[MassShortKey], massShortValue)
		}
	})
}

func TestSurfaceVisibilityBoardGone(t *testing.T) {
	now := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	r := ledger.Record{Key: "gh:migrated:1", Status: posting.Live, FirstSeen: now, LastEvent: now}
	vis := VisibilityOptions{
		Now:        now,
		GoneBoards: map[string]bool{"gh:migrated:": true},
	}
	if got := SurfaceVisibility(r, vis); got != VisibilityBoardGone {
		t.Fatalf("SurfaceVisibility = %q, want %q", got, VisibilityBoardGone)
	}
	if IsActiveForSurface(r, vis) {
		t.Fatal("gone_404 board posting must not be active for surface")
	}
}
