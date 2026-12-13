package pipeline

import (
	"context"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/bharathvbcr/Vani/internal/ledger"
	"github.com/bharathvbcr/Vani/internal/posting"
	"github.com/bharathvbcr/Vani/internal/sources"
)

// TestSameBoardURLTwinsFoldAndEmployerDemotesSurvivor verifies that two
// postings on the same job board sharing an employer ApplyURL fold immediately
// within the same listing, and a subsequent employer posting demotes the
// survivor and reparents the duplicate directly to the employer posting.
func TestSameBoardURLTwinsFoldAndEmployerDemotesSurvivor(t *testing.T) {
	l := openLedger(t)
	rc := NewReconciler(l)

	diceBoard := sources.Board{ATS: posting.Dice, Token: "dice", Company: "Dice"}
	const applyURL = "https://boards.greenhouse.io/acme/jobs/555"

	k1, err := posting.DiceKey("dice", "101")
	if err != nil {
		t.Fatal(err)
	}
	k2, err := posting.DiceKey("dice", "102")
	if err != nil {
		t.Fatal(err)
	}
	p1 := posting.Posting{
		Key: k1, ATS: posting.Dice, Company: "Acme", Title: "Senior Go Engineer",
		Location: "Remote", URL: "https://www.dice.com/job-detail/101", ApplyURL: applyURL, Description: "desc",
	}
	p2 := posting.Posting{
		Key: k2, ATS: posting.Dice, Company: "Acme", Title: "Senior Go Engineer",
		Location: "Remote", URL: "https://www.dice.com/job-detail/102", ApplyURL: applyURL, Description: "desc",
	}

	s1, err := rc.Reconcile(ctx, diceBoard, []posting.Posting{p1, p2}, t0)
	if err != nil {
		t.Fatal(err)
	}
	if s1.New != 1 || s1.Duplicate != 1 || s1.ListedDuplicate != 1 {
		t.Fatalf("dice listing summary = %+v, want New=1 Duplicate=1 ListedDuplicate=1", s1)
	}
	wantLive(t, l, k1)
	wantDuplicate(t, l, k2, k1)
	indexEqual(t, rc.index(), buildIndex(l))

	gh := ghJob(t, "555", "Senior Go Engineer", "Remote", applyURL)
	s2, err := rc.Reconcile(ctx, board, []posting.Posting{gh}, t0.Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if s2.New != 1 || s2.Duplicate != 1 {
		t.Fatalf("greenhouse listing summary = %+v, want New=1 Duplicate=1", s2)
	}
	wantLive(t, l, gh.Key)
	wantDuplicate(t, l, k1, gh.Key)
	wantDuplicate(t, l, k2, gh.Key)
	assertNoDuplicateChains(t, l)
	indexEqual(t, rc.index(), buildIndex(l))
}

// TestSameListingDuplicateChainFlattensImmediately verifies that when record B
// folds onto A earlier in a board listing and A later folds onto C in the same
// listing, reparentEvents sees the same-listing B -> A link via idx.dupChildren
// and updates both A and B to point directly to C with zero multi-hop chains.
func TestSameListingDuplicateChainFlattensImmediately(t *testing.T) {
	l := openLedger(t)
	rc := NewReconciler(l)

	// A (Lever) is live at t0+1h.
	a := lvJob(t, "a1", "Staff Engineer", "Remote", "")
	if _, err := rc.Reconcile(ctx, lvBoard, []posting.Posting{a}, t0.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	wantLive(t, l, a.Key)

	// B (fallback key, permitted on any board) shares tuple + requisition id
	// with A; C (Greenhouse) arrives at t0 (< t0+1h) so C outranks A in
	// markCrossTwins. Both B and C arrive in one Greenhouse listing.
	fk, err := posting.FallbackKey("Acme", "Staff Engineer", "Remote")
	if err != nil {
		t.Fatal(err)
	}
	b := posting.Posting{
		Key: fk, ATS: posting.Other, Company: "Acme", Title: "Staff Engineer",
		Location: "Remote", URL: "https://inbox.acme.test/j?req_id=" + roleReq("Staff Engineer", "Remote"),
		Description: "desc",
	}
	c := ghJob(t, "1", "Staff Engineer", "Remote", "")

	s, err := rc.Reconcile(ctx, board, []posting.Posting{b, c}, t0)
	if err != nil {
		t.Fatal(err)
	}
	if s.New != 1 || s.ListedDuplicate != 1 || s.Duplicate != 2 {
		t.Fatalf("summary = %+v, want New=1 ListedDuplicate=1 Duplicate=2", s)
	}
	wantLive(t, l, c.Key)
	wantDuplicate(t, l, a.Key, c.Key)
	wantDuplicate(t, l, b.Key, c.Key)
	assertNoDuplicateChains(t, l)
	indexEqual(t, rc.index(), buildIndex(l))
}

// TestPreListingLivenessSnapshotUnaffectedByMidLoopWrites verifies that
// Summary.Open, mass-absence share calculation, and clockEvidence freeze use
// start-of-board state even when the listing loop writes new, reappeared, or
// changed records into ledgerIndex's map tables.
func TestPreListingLivenessSnapshotUnaffectedByMidLoopWrites(t *testing.T) {
	t.Run("open count and mass absence use start-of-board open set", func(t *testing.T) {
		l := openLedger(t)
		rc := NewReconciler(l)

		p1 := ghJob(t, "1", "Engineer 1", "Remote", "")
		p2 := ghJob(t, "2", "Engineer 2", "Remote", "")
		p3 := ghJob(t, "3", "Engineer 3", "Remote", "")
		p4 := ghJob(t, "4", "Engineer 4", "Remote", "")

		// Start with p1 and p2 open, p3 Dead.
		if _, err := rc.Reconcile(ctx, board, []posting.Posting{p1, p2, p3}, t0); err != nil {
			t.Fatal(err)
		}
		if err := l.Append(ctx, ledger.Event{
			V: ledger.SchemaVersion, At: t0.Add(time.Hour), Key: p3.Key, Status: posting.Dead,
			Annotations: map[string]string{DiedFromKey: string(posting.Live)}, Reason: "seed dead",
		}); err != nil {
			t.Fatal(err)
		}
		rc = NewReconciler(l)

		// Full listing shows p3 (reappears Live) and p4 (new Live), leaving
		// both pre-listing open postings (p1, p2) absent.
		s, err := rc.Reconcile(ctx, board, []posting.Posting{p3, p4}, t0.Add(24*time.Hour))
		if err != nil {
			t.Fatal(err)
		}
		if s.Open != 2 || s.Absent != 2 || !s.Mass || s.MassMarked != 2 {
			t.Fatalf("summary = %+v, want Open=2 Absent=2 Mass=true MassMarked=2", s)
		}
		indexEqual(t, rc.index(), buildIndex(l))
	})

	t.Run("clockEvidence freeze uses start-of-board LastEvent before listing writes", func(t *testing.T) {
		l := openLedger(t)
		rc := NewReconciler(l)

		p1 := ghJob(t, "1", "Engineer 1", "Remote", "")
		p2 := ghJob(t, "2", "Engineer 2", "Remote", "")
		ahead := t0.Add(26 * time.Hour)
		now := t0.Add(24 * time.Hour) // 2h behind p1's last event (within ClockWindow)

		if _, err := rc.Reconcile(ctx, board, []posting.Posting{p2}, t0); err != nil {
			t.Fatal(err)
		}
		if _, err := rc.Reconcile(ctx, board, []posting.Posting{p1, p2}, ahead); err != nil {
			t.Fatal(err)
		}

		// List p1 with changed description at now (overwriting p1.LastEvent
		// from ahead -> now during the listing loop) and omit p2.
		p1Changed := p1
		p1Changed.Description = "completely rewritten description for clock test"
		s, err := rc.Reconcile(ctx, board, []posting.Posting{p1Changed}, now)
		if err != nil {
			t.Fatal(err)
		}
		if s.Changed != 1 {
			t.Fatalf("expected p1 to change, got %+v", s)
		}
		if !s.ClockBehind || !s.ClockAhead.Equal(ahead) || s.Missed != 0 {
			t.Fatalf("summary = %+v, want ClockBehind=true ClockAhead=%v Missed=0", s, ahead)
		}
		if got := rec(t, l, p2.Key).MissedRuns; got != 0 {
			t.Fatalf("p2 MissedRuns = %d, want 0 under clock freeze", got)
		}
		indexEqual(t, rc.index(), buildIndex(l))
	})
}

// TestTouchingAppendBatchedPartialFailureSyncsOnlyCommitted verifies that when
// appendBatched fails on a later sub-batch, touching syncs only the committed
// sub-batches into ledgerIndex and leaves failed keys absent from map tables,
// while refresh still reconciles to exact buildIndex parity.
func TestTouchingAppendBatchedPartialFailureSyncsOnlyCommitted(t *testing.T) {
	l := openLedger(t)
	idx := buildIndex(l)
	fl := &failSecond{Ledger: l}
	tl := touching{Ledger: fl, idx: idx}

	total := ledger.MaxBatchEvents + 3
	evs := make([]ledger.Event, total)
	for i := range total {
		k, err := posting.GreenhouseKey("acme", fmt.Sprintf("%04d", i))
		if err != nil {
			t.Fatal(err)
		}
		p := posting.Posting{
			Key: k, ATS: posting.Greenhouse, Company: "Acme",
			Title: fmt.Sprintf("Engineer %d", i), Location: "Remote",
			URL: fmt.Sprintf("https://boards.greenhouse.io/acme/jobs/%04d", i), Description: "desc",
		}
		evs[i] = ledger.Event{
			V: ledger.SchemaVersion, At: t0, SeenAt: t0, Key: k, Status: posting.Live, Posting: &p,
			Annotations: map[string]string{DescHashKey: p.DescriptionHash()}, Reason: "new",
		}
	}

	written, err := appendBatched(context.Background(), tl, evs)
	if err == nil || written != ledger.MaxBatchEvents {
		t.Fatalf("appendBatched = (%d, %v), want (%d, non-nil)", written, err, ledger.MaxBatchEvents)
	}

	// Committed batch 1 keys must be present in map tables, while sorted
	// slices (keys, events) remain deferred until refresh.
	if len(idx.keys) != 0 || len(idx.events) != 0 {
		t.Fatalf("sorted slices mutated before refresh: keys=%d events=%d", len(idx.keys), len(idx.events))
	}
	for i := range ledger.MaxBatchEvents {
		k := evs[i].Key
		if _, ok := idx.info[k]; !ok {
			t.Fatalf("committed key %s missing from idx.info", k)
		}
	}
	// Uncommitted batch 2 keys must NOT be in idx.info or idx.byURL.
	for i := ledger.MaxBatchEvents; i < total; i++ {
		k := evs[i].Key
		if _, ok := idx.info[k]; ok {
			t.Fatalf("uncommitted key %s leaked into idx.info", k)
		}
		if u, ok := identityURL(evs[i].Posting.URL); ok && len(idx.byURL[u]) > 0 {
			t.Fatalf("uncommitted key %s leaked into idx.byURL[%s]", k, u)
		}
	}

	// Refresh reconciles deferred slices and matches buildIndex(l) exactly.
	idx.refresh(l)
	indexEqual(t, idx, buildIndex(l))
	if !slices.IsSorted(idx.keys) || !slices.IsSortedFunc(idx.events, time.Time.Compare) {
		t.Fatalf("refreshed slices not sorted")
	}
}

// TestLedgerIndexSyncKeyMultiWriteAndRefreshParity verifies that syncing a key
// multiple times before refresh (including new keys and existing keys whose
// status, URL, dupOf, and LastEvent change) preserves exact buildIndex parity.
func TestLedgerIndexSyncKeyMultiWriteAndRefreshParity(t *testing.T) {
	l := openLedger(t)
	t1 := t0
	t2 := t0.Add(time.Hour)
	t3 := t0.Add(2 * time.Hour)

	pOld := ghJob(t, "1", "Engineer", "Remote", "https://boards.greenhouse.io/acme/jobs/1001")
	pNew := ghJob(t, "2", "Engineer", "Remote", "https://boards.greenhouse.io/acme/jobs/1002")
	if err := l.Append(ctx, ledger.Event{
		V: ledger.SchemaVersion, At: t1, Key: pOld.Key, Status: posting.Live, Posting: &pOld,
		Annotations: map[string]string{DescHashKey: pOld.DescriptionHash()}, Reason: "new",
	}); err != nil {
		t.Fatal(err)
	}

	idx := buildIndex(l)
	tl := touching{Ledger: l, idx: idx}

	// Write pNew Live at t2, then demote it to Duplicate of pOld at t3.
	if err := tl.Append(ctx, ledger.Event{
		V: ledger.SchemaVersion, At: t2, Key: pNew.Key, Status: posting.Live, Posting: &pNew,
		Annotations: map[string]string{DescHashKey: pNew.DescriptionHash()}, Reason: "new",
	}); err != nil {
		t.Fatal(err)
	}
	if err := tl.Append(ctx, ledger.Event{
		V: ledger.SchemaVersion, At: t3, Key: pNew.Key, Status: posting.Duplicate,
		Annotations: map[string]string{DuplicateOfKey: string(pOld.Key)}, Reason: "dup",
	}); err != nil {
		t.Fatal(err)
	}
	// Update pOld twice (t2 then t3).
	if err := tl.Append(ctx, ledger.Event{
		V: ledger.SchemaVersion, At: t2, Key: pOld.Key, Status: posting.Triaged, Reason: "triaged",
	}); err != nil {
		t.Fatal(err)
	}
	if err := tl.Append(ctx, ledger.Event{
		V: ledger.SchemaVersion, At: t3, Key: pOld.Key, Status: posting.Digested, Reason: "digested",
	}); err != nil {
		t.Fatal(err)
	}

	// Before refresh: map tables are current, sorted slices still hold pre-sync baseline.
	if got := idx.dupChildren[pOld.Key]; !slices.Equal(got, []posting.Key{pNew.Key}) {
		t.Fatalf("dupChildren[%s] = %v, want [%s]", pOld.Key, got, pNew.Key)
	}
	if len(idx.keys) != 1 || idx.keys[0] != pOld.Key {
		t.Fatalf("idx.keys mutated before refresh: %v", idx.keys)
	}
	if len(idx.events) != 1 || !idx.events[0].Equal(t1) {
		t.Fatalf("idx.events mutated before refresh: %v", idx.events)
	}

	idx.refresh(l)
	if len(idx.touched) != 0 || len(idx.deferred) != 0 {
		t.Fatalf("refresh did not clear touched=%v deferred=%v", idx.touched, idx.deferred)
	}
	indexEqual(t, idx, buildIndex(l))
}
