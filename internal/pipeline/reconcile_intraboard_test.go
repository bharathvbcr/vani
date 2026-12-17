package pipeline

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/bharathvbcr/Vani/internal/ledger"
	"github.com/bharathvbcr/Vani/internal/posting"
)

func diceJob(t *testing.T, id, title, loc, applyURL string) posting.Posting {
	t.Helper()
	k, err := posting.DiceKey("dice", id)
	if err != nil {
		t.Fatal(err)
	}
	return posting.Posting{
		Key:         k,
		ATS:         posting.Dice,
		Company:     "Acme",
		Title:       title,
		Location:    loc,
		URL:         "https://www.dice.com/job-detail/" + id,
		ApplyURL:    applyURL,
		Description: "Same role description for " + title,
	}
}

// TestIntraBoardURLTwinsFoldInOneRun verifies that two new postings on the same
// board sharing a normalized apply URL admit the first as Live and fold the
// second as Duplicate of the first in a single Reconcile call.
func TestIntraBoardURLTwinsFoldInOneRun(t *testing.T) {
	l := openLedger(t)
	d1 := diceJob(t, "1", "Staff Software Engineer", "Remote", "https://boards.greenhouse.io/acme/jobs/4012345")
	d2 := diceJob(t, "2", "Staff Software Engineer", "Remote", "https://job-boards.greenhouse.io/acme/jobs/4012345/apply?utm_source=dice")

	rc := NewReconciler(l)
	s, err := rc.Reconcile(ctx, diceBoard, []posting.Posting{d1, d2}, t0)
	if err != nil {
		t.Fatal(err)
	}
	if s.New != 1 || s.Duplicate != 1 || s.ListedDuplicate != 1 {
		t.Fatalf("summary = %+v, want New=1 Duplicate=1 ListedDuplicate=1", s)
	}
	wantLive(t, l, d1.Key)
	wantDuplicate(t, l, d2.Key, d1.Key)
	indexEqual(t, rc.index(), buildIndex(l))
}

// TestIntraBoardSiblingRevivalRetargetsSecondCopy verifies that when an employer
// survivor dies and two folded job-board siblings appear in one listing, the
// first revives to Live and the second retargets onto the revived first in the
// same run.
func TestIntraBoardSiblingRevivalRetargetsSecondCopy(t *testing.T) {
	l := openLedger(t)
	const sharedApply = "https://boards.greenhouse.io/acme/jobs/5012345"

	emp := ghJob(t, "100", "Senior Backend Engineer", "Remote", sharedApply)
	d1 := diceJob(t, "1", "Senior Backend Engineer", "Remote", sharedApply)
	d2 := diceJob(t, "2", "Senior Backend Engineer", "Remote", sharedApply+"?utm_source=dice")

	// Run 1: employer posting arrives live, then both Dice postings fold onto it.
	rc := NewReconciler(l)
	if _, err := rc.Reconcile(ctx, board, []posting.Posting{emp}, t0); err != nil {
		t.Fatal(err)
	}
	if _, err := rc.Reconcile(ctx, diceBoard, []posting.Posting{d1, d2}, t0.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	wantLive(t, l, emp.Key)
	wantDuplicate(t, l, d1.Key, emp.Key)
	wantDuplicate(t, l, d2.Key, emp.Key)

	// Mark employer survivor Dead.
	t1 := t0.Add(24 * time.Hour)
	if err := l.Append(ctx, ledger.Event{
		V: ledger.SchemaVersion, At: t1, Key: emp.Key, Status: posting.Dead, Reason: "absent",
	}); err != nil {
		t.Fatal(err)
	}

	// Run 2: fresh Reconciler sees emp Dead; one Dice listing revives d1 Live and
	// retargets d2 onto d1 in the same loop.
	rc2 := NewReconciler(l)
	s, err := rc2.Reconcile(ctx, diceBoard, []posting.Posting{d1, d2}, t1.Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if s.Revived != 2 {
		t.Fatalf("summary = %+v, want Revived=2", s)
	}
	wantLive(t, l, d1.Key)
	wantDuplicate(t, l, d2.Key, d1.Key)
	indexEqual(t, rc2.index(), buildIndex(l))
}

// TestIntraBoardDupChildrenVisibleToReparentEvents verifies that a duplicate
// link written earlier in a board listing is immediately present in
// idx.dupChildren so reparentEvents flattens it before any board-boundary
// refresh runs.
func TestIntraBoardDupChildrenVisibleToReparentEvents(t *testing.T) {
	l := openLedger(t)
	const sharedApply = "https://boards.greenhouse.io/acme/jobs/6012345"

	d1 := diceJob(t, "1", "Platform Engineer", "Remote", sharedApply)
	d2 := diceJob(t, "2", "Platform Engineer", "Remote", sharedApply+"?utm_source=dice")
	emp := ghJob(t, "200", "Platform Engineer", "Remote", sharedApply)

	idx := buildIndex(l)
	tl := touching{Ledger: l, idx: idx}

	// Simulate intra-board writes: d1 admitted Live, d2 folded as Duplicate of d1.
	if err := tl.Append(ctx, ledger.Event{
		V: ledger.SchemaVersion, At: t0, SeenAt: t0, Key: d1.Key, Status: posting.Live,
		Posting: &d1, Annotations: map[string]string{DescHashKey: d1.DescriptionHash()}, Reason: "new",
	}); err != nil {
		t.Fatal(err)
	}
	if err := tl.Append(ctx, ledger.Event{
		V: ledger.SchemaVersion, At: t0, SeenAt: t0, Key: d2.Key, Status: posting.Duplicate,
		Posting:     &d2,
		Annotations: map[string]string{DescHashKey: d2.DescriptionHash(), DuplicateOfKey: string(d1.Key)},
		Reason:      "duplicate of " + string(d1.Key),
	}); err != nil {
		t.Fatal(err)
	}

	// Without calling idx.refresh, reparentEvents must immediately see d2 under d1.
	reparents := reparentEvents(tl, idx, d1.Key, emp.Key, t0.Add(time.Minute), nil)
	if len(reparents) != 1 || reparents[0].Key != d2.Key || reparents[0].Annotations[DuplicateOfKey] != string(emp.Key) {
		t.Fatalf("reparentEvents = %+v, want single reparent of %s -> %s", reparents, d2.Key, emp.Key)
	}

	// Apply demotion of d1 + reparent of d2 via AppendBatch and verify idx.dupChildren
	// updates immediately and refresh matches buildIndex(l).
	evs := append([]ledger.Event{{
		V: ledger.SchemaVersion, At: t0.Add(time.Minute), Key: d1.Key, Status: posting.Duplicate,
		Annotations: map[string]string{DuplicateOfKey: string(emp.Key)}, Reason: "duplicate of " + string(emp.Key),
	}}, reparents...)
	if err := tl.AppendBatch(ctx, evs); err != nil {
		t.Fatal(err)
	}
	if got := idx.dupChildren[d1.Key]; len(got) != 0 {
		t.Fatalf("idx.dupChildren[%s] = %v, want empty after reparent", d1.Key, got)
	}
	if got := idx.dupChildren[emp.Key]; len(got) != 2 || got[0] != d1.Key || got[1] != d2.Key {
		t.Fatalf("idx.dupChildren[%s] = %v, want [%s %s]", emp.Key, got, d1.Key, d2.Key)
	}
	idx.refresh(l)
	indexEqual(t, idx, buildIndex(l))
}

// TestIntraBoardVisibilityAcrossStateTransitions verifies that postings which
// reappear from Dead, reopen from Dropped, or refresh their apply URL earlier
// in a listing are immediately visible to later postings in the same listing.
func TestIntraBoardVisibilityAcrossStateTransitions(t *testing.T) {
	t.Run("reappear from dead", func(t *testing.T) {
		l := openLedger(t)
		const shared = "https://boards.greenhouse.io/acme/jobs/7012345"
		d1 := diceJob(t, "1", "Data Engineer", "Remote", shared)
		d2 := diceJob(t, "2", "Data Engineer", "Remote", shared+"?utm_source=dice")

		reconcileOne(t, l, diceBoard, t0, d1)
		t1 := t0.Add(24 * time.Hour)
		if err := l.Append(ctx, ledger.Event{
			V: ledger.SchemaVersion, At: t1, Key: d1.Key, Status: posting.Dead,
			Annotations: map[string]string{DiedFromKey: string(posting.Live)}, Reason: "absent",
		}); err != nil {
			t.Fatal(err)
		}

		rc := NewReconciler(l)
		s, err := rc.Reconcile(ctx, diceBoard, []posting.Posting{d1, d2}, t1.Add(time.Hour))
		if err != nil {
			t.Fatal(err)
		}
		if s.Reappeared != 1 || s.Duplicate != 1 || s.ListedDuplicate != 1 {
			t.Fatalf("summary = %+v, want Reappeared=1 Duplicate=1 ListedDuplicate=1", s)
		}
		wantLive(t, l, d1.Key)
		wantDuplicate(t, l, d2.Key, d1.Key)
		indexEqual(t, rc.index(), buildIndex(l))
	})

	t.Run("reopen from dropped", func(t *testing.T) {
		l := openLedger(t)
		const shared = "https://boards.greenhouse.io/acme/jobs/7012346"
		d1 := diceJob(t, "1", "Systems Engineer", "Remote", shared)
		d2 := diceJob(t, "2", "Systems Engineer", "Remote", shared+"?utm_source=dice")

		reconcileOne(t, l, diceBoard, t0, d1)
		t1 := t0.Add(time.Hour)
		if err := l.Append(ctx, ledger.Event{
			V: ledger.SchemaVersion, At: t1, Key: d1.Key, Status: posting.Dropped,
			Annotations: map[string]string{ledger.AnnTriagePrefix + "backend": TitleBackend},
			Reason:      "title: excluded",
		}); err != nil {
			t.Fatal(err)
		}

		pending := NewPendingReopens()
		pending.Items[d1.Key] = PendingReopen{Class: reopenClassTitle, At: t1}
		rc := NewReconciler(l)
		rc.ReopenOnSighting(&SightingReopen{
			Policy:  DropPolicy{},
			Scope:   ReopenScope{Watched: func(posting.Key) bool { return true }},
			Pending: pending,
		})

		s, err := rc.Reconcile(ctx, diceBoard, []posting.Posting{d1, d2}, t1.Add(time.Hour))
		if err != nil {
			t.Fatal(err)
		}
		if s.Reopened != 1 || s.Duplicate != 1 || s.ListedDuplicate != 1 {
			t.Fatalf("summary = %+v, want Reopened=1 Duplicate=1 ListedDuplicate=1", s)
		}
		wantLive(t, l, d1.Key)
		wantDuplicate(t, l, d2.Key, d1.Key)
		indexEqual(t, rc.index(), buildIndex(l))
	})

	t.Run("refreshed apply url", func(t *testing.T) {
		l := openLedger(t)
		const newApply = "https://boards.greenhouse.io/acme/jobs/7012347"
		d1Old := diceJob(t, "1", "ML Engineer", "Remote", "")
		reconcileOne(t, l, diceBoard, t0, d1Old)

		d1Refreshed := diceJob(t, "1", "ML Engineer", "Remote", newApply)
		d2 := diceJob(t, "2", "ML Engineer", "Remote", newApply+"?utm_source=dice")

		rc := NewReconciler(l)
		s, err := rc.Reconcile(ctx, diceBoard, []posting.Posting{d1Refreshed, d2}, t0.Add(time.Hour))
		if err != nil {
			t.Fatal(err)
		}
		if s.Refreshed != 1 || s.Duplicate != 1 || s.ListedDuplicate != 1 {
			t.Fatalf("summary = %+v, want Refreshed=1 Duplicate=1 ListedDuplicate=1", s)
		}
		wantLive(t, l, d1Refreshed.Key)
		wantDuplicate(t, l, d2.Key, d1Refreshed.Key)
		indexEqual(t, rc.index(), buildIndex(l))
	})
}

// TestIntraBoardPreLoopAbsenceSnapshotPreserved confirms that intra-board
// admissions, revivals, reappearances, and timestamp updates do not alter
// Summary.Open, Summary.Absent, mass-absence detection, or ClockBehind.
func TestIntraBoardPreLoopAbsenceSnapshotPreserved(t *testing.T) {
	t.Run("open absent and mass threshold use pre-listing snapshot", func(t *testing.T) {
		l := openLedger(t)
		// Seed 4 open postings on the board (mass threshold default: share >= 0.5, min >= 3).
		p1 := ghJob(t, "1", "Role 1", "Remote", "")
		p2 := ghJob(t, "2", "Role 2", "Remote", "")
		p3 := ghJob(t, "3", "Role 3", "Remote", "")
		p4 := ghJob(t, "4", "Role 4", "Remote", "")
		reconcileOne(t, l, board, t0, p1, p2, p3, p4)

		// Next listing keeps only p1 (so 3 of 4 pre-listing open records are absent -> Mass=true),
		// while admitting 6 brand-new postings in the same listing. If intra-board admissions
		// polluted the open denominator (3/10 < 0.5), Mass would wrongly become false.
		listed := []posting.Posting{p1}
		for i := 5; i <= 10; i++ {
			listed = append(listed, ghJob(t, string(rune('a'+i)), "New Role "+string(rune('a'+i)), "Remote", ""))
		}
		rc := NewReconciler(l)
		s, err := rc.Reconcile(ctx, board, listed, t0.Add(24*time.Hour))
		if err != nil {
			t.Fatal(err)
		}
		if s.Open != 4 || s.Absent != 3 || !s.Mass || s.MassMarked != 3 {
			t.Fatalf("summary = %+v, want Open=4 Absent=3 Mass=true MassMarked=3", s)
		}
		indexEqual(t, rc.index(), buildIndex(l))
	})

	t.Run("clock behind uses pre-listing timestamps", func(t *testing.T) {
		l := openLedger(t)
		future := t0.Add(2 * time.Hour)
		p1 := ghJob(t, "1", "Role 1", "Remote", "")
		p2 := ghJob(t, "2", "Role 2", "Remote", "")
		reconcileOne(t, l, board, future, p1, p2)

		// Now reconcile with a clock behind `future` by > MaxStampAhead (t0 is 2h behind).
		// Listing refreshes p1 (stamping p1's LastEvent to t0) and leaves p2 absent.
		// If clockEvidence read post-loop idx.info[p1].last, p1's future timestamp would
		// have been overwritten; pre-loop snapshot must still detect ClockBehind.
		p1Updated := p1
		p1Updated.Department = "Platform"
		rc := NewReconciler(l)
		s, err := rc.Reconcile(ctx, board, []posting.Posting{p1Updated}, t0)
		if err != nil {
			t.Fatal(err)
		}
		if !s.ClockBehind || !s.ClockAhead.Equal(future) || s.Missed != 0 {
			t.Fatalf("summary = %+v, want ClockBehind=true ClockAhead=%v Missed=0", s, future)
		}
		indexEqual(t, rc.index(), buildIndex(l))
	})
}

type failingLedger struct {
	ledger.Ledger
	failAppend bool
	failBatch  bool
}

func (f *failingLedger) Append(ctx context.Context, e ledger.Event) error {
	if f.failAppend {
		return errors.New("injected append error")
	}
	return f.Ledger.Append(ctx, e)
}

func (f *failingLedger) AppendBatch(ctx context.Context, evs []ledger.Event) error {
	if f.failBatch {
		return errors.New("injected batch error")
	}
	return f.Ledger.AppendBatch(ctx, evs)
}

// TestTouchingSkipsLiveUpdateOnFailedWrite verifies that failed Append and
// AppendBatch calls leave ledgerIndex lookup maps and pending slices untouched,
// while repeated successful writes to the same key preserve the pre-board
// timestamp for refresh.
func TestTouchingSkipsLiveUpdateOnFailedWrite(t *testing.T) {
	base := openLedger(t)
	fl := &failingLedger{Ledger: base}

	const shared = "https://boards.greenhouse.io/acme/jobs/8012345"
	p1 := diceJob(t, "1", "SRE", "Remote", shared)
	p2 := diceJob(t, "2", "SRE", "Remote", shared)

	// Seed p1 at t0 before building idx.
	if err := base.Append(ctx, ledger.Event{
		V: ledger.SchemaVersion, At: t0, SeenAt: t0, Key: p1.Key, Status: posting.Live,
		Posting: &p1, Annotations: map[string]string{DescHashKey: p1.DescriptionHash()}, Reason: "new",
	}); err != nil {
		t.Fatal(err)
	}

	idx := buildIndex(base)
	tl := touching{Ledger: fl, idx: idx}

	// Failed Append must not add p2 to idx.info, idx.byURL, or idx.pending.
	fl.failAppend = true
	if err := tl.Append(ctx, ledger.Event{
		V: ledger.SchemaVersion, At: t0.Add(time.Hour), SeenAt: t0.Add(time.Hour), Key: p2.Key, Status: posting.Live,
		Posting: &p2, Annotations: map[string]string{DescHashKey: p2.DescriptionHash()}, Reason: "new",
	}); err == nil {
		t.Fatal("expected Append error")
	}
	if _, ok := idx.info[p2.Key]; ok {
		t.Fatalf("failed Append leaked %s into idx.info", p2.Key)
	}
	if len(idx.pending) != 0 {
		t.Fatalf("failed Append leaked into idx.pending: %v", idx.pending)
	}

	// Failed AppendBatch must not mutate idx.info or idx.pending.
	fl.failAppend = false
	fl.failBatch = true
	if err := tl.AppendBatch(ctx, []ledger.Event{{
		V: ledger.SchemaVersion, At: t0.Add(time.Hour), Key: p1.Key, Status: posting.Dead, Reason: "absent",
	}}); err == nil {
		t.Fatal("expected AppendBatch error")
	}
	if idx.info[p1.Key].status != posting.Live {
		t.Fatalf("failed AppendBatch mutated idx.info[%s].status = %s, want live", p1.Key, idx.info[p1.Key].status)
	}
	if len(idx.pending) != 0 {
		t.Fatalf("failed AppendBatch leaked into idx.pending: %v", idx.pending)
	}

	// Repeated successful writes to both existing (p1) and new (p2) keys before
	// refresh must preserve p1's pre-board LastEvent (t0) and add p2 to keys once.
	fl.failBatch = false
	t1, t2 := t0.Add(time.Hour), t0.Add(2*time.Hour)
	for _, ev := range []ledger.Event{
		{V: ledger.SchemaVersion, At: t1, Key: p1.Key, Status: posting.Live, Reason: "r1"},
		{V: ledger.SchemaVersion, At: t2, Key: p1.Key, Status: posting.Live, Reason: "r2"},
		{V: ledger.SchemaVersion, At: t1, SeenAt: t1, Key: p2.Key, Status: posting.Live, Posting: &p2, Annotations: map[string]string{DescHashKey: p2.DescriptionHash()}, Reason: "new"},
		{V: ledger.SchemaVersion, At: t2, Key: p2.Key, Status: posting.Duplicate, Annotations: map[string]string{DuplicateOfKey: string(p1.Key)}, Reason: "dup"},
	} {
		if err := tl.Append(ctx, ev); err != nil {
			t.Fatal(err)
		}
	}
	idx.refresh(base)
	indexEqual(t, idx, buildIndex(base))
}
