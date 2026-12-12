package pipeline

import (
	"context"
	"fmt"
	"path/filepath"
	"testing"
	"time"

	"github.com/bharathvbcr/Vani/internal/ledger"
	"github.com/bharathvbcr/Vani/internal/posting"
	"github.com/bharathvbcr/Vani/internal/sources"
)

func openSearchBoardLedger(t *testing.T) *ledger.File {
	t.Helper()
	l, err := ledger.Open(filepath.Join(t.TempDir(), "ledger"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = l.Close() })
	return l
}

// Non-windowed search boards (Dice, Himalayas, Adzuna) hold absent postings for
// SearchBoardHold (default 7 days) instead of OrdinaryHold (20h), never trigger
// false mass deaths on routine search drift, and close cleanly once the hold
// elapses with MissesToDead misses.
func TestReconcileSearchBoardHoldsForSearchBoardHold(t *testing.T) {
	ctx := context.Background()
	l := openSearchBoardLedger(t)
	b := sources.Board{ATS: posting.Dice, Token: "dice", Company: "Dice"}
	t0 := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)

	var all []posting.Posting
	for i := 1; i <= 10; i++ {
		k, err := posting.DiceKey("dice", fmt.Sprintf("00000000-0000-0000-0000-%012d", i))
		if err != nil {
			t.Fatal(err)
		}
		all = append(all, posting.Posting{
			Key: k, ATS: posting.Dice, Company: "Acme",
			Title: fmt.Sprintf("Role %d", i), Description: fmt.Sprintf("Body %d.", i),
		})
	}
	if _, err := NewReconciler(l).ReconcileSearchBoard(ctx, b, all, t0); err != nil {
		t.Fatal(err)
	}

	// Day 1 (+24h): 6 of 10 vanish (60% > DefaultMassShare). Must NOT trigger
	// Mass or close; all 6 are merely missed.
	t1 := t0.Add(24 * time.Hour)
	s1, err := NewReconciler(l).ReconcileSearchBoard(ctx, b, all[:4], t1)
	if err != nil {
		t.Fatal(err)
	}
	if s1.Mass || s1.MassMarked != 0 || s1.Dead != 0 || s1.MassDead != 0 || s1.Missed != 6 {
		t.Fatalf("day 1: %+v", s1)
	}

	// Day 2 (+48h, 24h after first miss — past OrdinaryHold 20h): still held!
	t2 := t1.Add(24 * time.Hour)
	s2, err := NewReconciler(l).ReconcileSearchBoard(ctx, b, all[:4], t2)
	if err != nil {
		t.Fatal(err)
	}
	if s2.Dead != 0 || s2.Held != 6 || s2.Mass || s2.MassDead != 0 {
		t.Fatalf("day 2 (past 20h ordinary hold): %+v", s2)
	}

	// Day 4 (+4d after first miss): one reappears, remaining 5 still held.
	t4 := t1.Add(4 * 24 * time.Hour)
	s4, err := NewReconciler(l).ReconcileSearchBoard(ctx, b, all[:5], t4)
	if err != nil {
		t.Fatal(err)
	}
	if s4.Reappeared != 1 || s4.Dead != 0 || s4.Held != 5 {
		t.Fatalf("day 4: %+v", s4)
	}
	if r, _ := l.Get(all[4].Key); r.Status != posting.Live || r.MissedRuns != 0 {
		t.Fatalf("reappeared posting: %+v", r)
	}

	// Day 6 (+6d after first miss): still inside 7d SearchBoardHold.
	t6 := t1.Add(6 * 24 * time.Hour)
	s6, err := NewReconciler(l).ReconcileSearchBoard(ctx, b, all[:5], t6)
	if err != nil {
		t.Fatal(err)
	}
	if s6.Dead != 0 || s6.Held != 5 {
		t.Fatalf("day 6: %+v", s6)
	}

	// Day 7 (+7d after first miss): hold elapsed -> 5 die cleanly, NOT MassDead.
	t7 := t1.Add(DefaultSearchBoardHold)
	s7, err := NewReconciler(l).ReconcileSearchBoard(ctx, b, all[:5], t7)
	if err != nil {
		t.Fatal(err)
	}
	if s7.Dead != 5 || s7.MassDead != 0 || s7.ShortDead != 0 || s7.Mass {
		t.Fatalf("day 7: %+v", s7)
	}
	for _, p := range all[5:] {
		r, _ := l.Get(p.Key)
		if r.Status != posting.Dead {
			t.Errorf("%s status = %s, want dead", p.Key, r.Status)
		}
	}
}

// Configurable SearchBoardHold overrides the 7-day default, and invalid values
// are rejected by Validate and SetLiveness.
func TestSearchBoardHoldValidationAndCustomDuration(t *testing.T) {
	for _, bad := range []time.Duration{-time.Hour, time.Hour, OrdinaryHold - time.Second, MaxMassHold + time.Hour} {
		if err := (Liveness{SearchBoardHold: bad}).Validate(); err == nil {
			t.Errorf("SearchBoardHold=%s accepted, want error", bad)
		}
	}
	for _, okVal := range []time.Duration{0, OrdinaryHold, 48 * time.Hour, DefaultSearchBoardHold, MaxMassHold} {
		if err := (Liveness{SearchBoardHold: okVal}).Validate(); err != nil {
			t.Errorf("SearchBoardHold=%s rejected: %v", okVal, err)
		}
	}

	ctx := context.Background()
	l := openSearchBoardLedger(t)
	b := sources.Board{ATS: posting.Himalayas, Token: "himalayas", Company: "Himalayas"}
	t0 := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	k, _ := posting.HimalayasKey("himalayas", "acme", "role-1")
	p := posting.Posting{Key: k, ATS: posting.Himalayas, Company: "Acme", Title: "SWE", Description: "Build."}

	rc := NewReconciler(l)
	if err := rc.SetLiveness(Liveness{SearchBoardHold: 48 * time.Hour}); err != nil {
		t.Fatal(err)
	}
	if _, err := rc.ReconcileSearchBoard(ctx, b, []posting.Posting{p}, t0); err != nil {
		t.Fatal(err)
	}
	t1 := t0.Add(24 * time.Hour)
	if s, err := rc.ReconcileSearchBoard(ctx, b, nil, t1); err != nil || s.Missed != 1 || s.Dead != 0 {
		t.Fatalf("miss 1: %+v %v", s, err)
	}
	// +24h after miss 1: still held under 48h custom SearchBoardHold.
	t2 := t1.Add(24 * time.Hour)
	if s, err := rc.ReconcileSearchBoard(ctx, b, nil, t2); err != nil || s.Held != 1 || s.Dead != 0 {
		t.Fatalf("miss 2 at +24h: %+v %v", s, err)
	}
	// +48h after miss 1: dies cleanly.
	t3 := t1.Add(48 * time.Hour)
	if s, err := rc.ReconcileSearchBoard(ctx, b, nil, t3); err != nil || s.Dead != 1 || s.MassDead != 0 {
		t.Fatalf("miss 3 at +48h: %+v %v", s, err)
	}
}

// An empty read of a search board (the Snap case: every open posting absent at
// once) is still a true mass absence: the 7-day search-board hold is for
// routine drift, and must not let an outage or an API change close a whole
// board silently. The postings are mass-marked, held for MassHold, and their
// deaths count as MassDead so the run names them.
func TestReconcileSearchBoardEmptyReadIsMassAbsence(t *testing.T) {
	ctx := context.Background()
	l := openSearchBoardLedger(t)
	b := sources.Board{ATS: posting.Dice, Token: "dice", Company: "Dice"}
	t0 := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)

	var all []posting.Posting
	for i := 1; i <= 10; i++ {
		k, err := posting.DiceKey("dice", fmt.Sprintf("00000000-0000-0000-0000-%012d", i))
		if err != nil {
			t.Fatal(err)
		}
		all = append(all, posting.Posting{
			Key: k, ATS: posting.Dice, Company: "Acme",
			Title: fmt.Sprintf("Role %d", i), Description: fmt.Sprintf("Body %d.", i),
		})
	}
	if _, err := NewReconciler(l).ReconcileSearchBoard(ctx, b, all, t0); err != nil {
		t.Fatal(err)
	}
	t1 := t0.Add(24 * time.Hour)
	s1, err := NewReconciler(l).ReconcileSearchBoard(ctx, b, nil, t1)
	if err != nil {
		t.Fatal(err)
	}
	if !s1.Mass || s1.MassMarked != 10 || s1.Dead != 0 {
		t.Fatalf("empty read: %+v, want a mass absence marking all 10", s1)
	}
	// Past the search-board hold, inside the mass hold: still held.
	t8 := t1.Add(DefaultSearchBoardHold + 24*time.Hour)
	s8, err := NewReconciler(l).ReconcileSearchBoard(ctx, b, nil, t8)
	if err != nil {
		t.Fatal(err)
	}
	if s8.Dead != 0 || s8.Held != 10 {
		t.Fatalf("after the search-board hold: %+v, want all 10 held for the mass hold", s8)
	}
	// Daily reads to the end of the mass hold, so no death waits on an
	// unwitnessed gap.
	tEnd := t1.Add(DefaultMassHold)
	for at := t8.Add(24 * time.Hour); at.Before(tEnd); at = at.Add(24 * time.Hour) {
		if s, err := NewReconciler(l).ReconcileSearchBoard(ctx, b, nil, at); err != nil || s.Dead != 0 {
			t.Fatalf("read at %s: %+v %v, want all held", at, s, err)
		}
	}
	sEnd, err := NewReconciler(l).ReconcileSearchBoard(ctx, b, nil, tEnd)
	if err != nil {
		t.Fatal(err)
	}
	if sEnd.Dead != 10 || sEnd.MassDead != 10 {
		t.Fatalf("after the mass hold: %+v, want 10 mass deaths", sEnd)
	}
}
