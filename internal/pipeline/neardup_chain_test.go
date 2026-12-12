package pipeline

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/bharathvbcr/Vani/internal/ledger"
	"github.com/bharathvbcr/Vani/internal/posting"
	"github.com/bharathvbcr/Vani/internal/sources"
)

// batchSpyLedger wraps a ledger.Ledger and records every AppendBatch call's
// event keys so tests can verify that a demotion and its child reparenting
// land in the same batch.
type batchSpyLedger struct {
	ledger.Ledger
	batches [][]posting.Key
}

func (s *batchSpyLedger) AppendBatch(ctx context.Context, evs []ledger.Event) error {
	keys := make([]posting.Key, len(evs))
	for i, e := range evs {
		keys[i] = e.Key
	}
	s.batches = append(s.batches, keys)
	return s.Ledger.AppendBatch(ctx, evs)
}

var himalayasBoard = sources.Board{ATS: posting.Himalayas, Token: "himalayas", Company: ""}

// Folding hm:himalayas:7 onto gh:acme:7 when dc:dice:7 already points to
// hm:himalayas:7 reparents dc:dice:7 directly to gh:acme:7 in the same batch,
// preserving duplicate_from and original dup.* audit annotations.
func TestNearDupReparentsChildrenInSameBatch(t *testing.T) {
	jd := words("duty", 100)
	l := openLedger(t)
	ghKey := boardKey(t, "gh", "7")
	hmKey := boardKey(t, "hm", "7")
	dcKey := boardKey(t, "dc", "7")

	ndPut(t, l, ghKey, "Acme", "Engineer", "Denver, CO", jd, t0, posting.Digested)
	ndPut(t, l, hmKey, "Acme", "Engineer", "United States", jd, t0.Add(time.Minute), posting.Digested)
	ndPut(t, l, dcKey, "Acme", "Engineer", "United States", jd, t0.Add(2*time.Minute), posting.Digested)
	// Seed dc:dice:7 as already Duplicate of hm:himalayas:7 (with duplicate_from
	// and dup.* audit annotations).
	if err := l.Append(ctx, ledger.Event{
		V: ledger.SchemaVersion, At: t0.Add(3 * time.Minute), Key: dcKey, Status: posting.Duplicate,
		Annotations: map[string]string{
			DuplicateOfKey:   string(hmKey),
			DuplicateFromKey: string(posting.Digested),
			AnnDupMethod:     DupMethodShingle,
			AnnDupScore:      "0.98",
		},
		Reason: "duplicate of " + string(hmKey) + " (shingle 0.98)",
	}); err != nil {
		t.Fatal(err)
	}

	spy := &batchSpyLedger{Ledger: l}
	rep, err := AnnotateNearDuplicates(ctx, spy, t1, NearDupOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if rep.Duplicates != 1 || rep.DigestedBoardDuplicates != 1 || rep.Written != 2 {
		t.Fatalf("report %+v", rep)
	}
	wantDuplicate(t, l, hmKey, ghKey)
	wantDuplicate(t, l, dcKey, ghKey)

	// Both hm and dc were written in the same batch.
	if len(spy.batches) != 1 || !slices.Contains(spy.batches[0], hmKey) || !slices.Contains(spy.batches[0], dcKey) {
		t.Fatalf("expected hm and dc in the same batch, got batches %v", spy.batches)
	}

	// dc preserves duplicate_from and its original dup.method / dup.score.
	dcRec := rec(t, l, dcKey)
	if dcRec.Annotations[DuplicateFromKey] != string(posting.Digested) {
		t.Fatalf("duplicate_from lost: %v", dcRec.Annotations)
	}
	if dcRec.Annotations[AnnDupMethod] != DupMethodShingle || dcRec.Annotations[AnnDupScore] != "0.98" {
		t.Fatalf("audit annotations changed: %v", dcRec.Annotations)
	}

	// Zero Duplicate -> Duplicate chains remain, and a rerun writes nothing.
	assertNoDuplicateChains(t, l)
	if again := annotate(t, l, t1.Add(time.Hour), NearDupOptions{}); again.Written != 0 {
		t.Fatalf("rerun wrote %d events: %+v", again.Written, again)
	}
}

// Running the compaction pass on a pre-widening ledger with
// dc:dice:7 -> hm:himalayas:7 -> gh:acme:7 leaves dc:dice:7 pointing directly
// to gh:acme:7, and also handles deeper chains and dead roots.
func TestNearDupCompactsLegacyChains(t *testing.T) {
	jd := words("duty", 100)
	t.Run("2-hop and 3-hop chains to open root", func(t *testing.T) {
		l := openLedger(t)
		ghKey := boardKey(t, "gh", "7")
		hmKey := boardKey(t, "hm", "7")
		dcKey := boardKey(t, "dc", "7")
		roKey := boardKey(t, "ro", "7")

		ndPut(t, l, ghKey, "Acme", "Engineer", "Denver, CO", jd, t0, posting.Digested)
		ndPut(t, l, hmKey, "Acme", "Engineer", "United States", jd, t0.Add(time.Minute), posting.Duplicate)
		ndPut(t, l, dcKey, "Acme", "Engineer", "United States", jd, t0.Add(2*time.Minute), posting.Duplicate)
		ndPut(t, l, roKey, "Acme", "Engineer", "United States", jd, t0.Add(3*time.Minute), posting.Duplicate)

		// Pre-widening chain: ro -> dc -> hm -> gh.
		for _, ev := range []ledger.Event{
			{V: ledger.SchemaVersion, At: t0.Add(4 * time.Minute), Key: hmKey, Status: posting.Duplicate,
				Annotations: map[string]string{DuplicateOfKey: string(ghKey), AnnDupMethod: DupMethodShingleBoard, AnnDupScore: "0.95"}, Reason: "legacy"},
			{V: ledger.SchemaVersion, At: t0.Add(4 * time.Minute), Key: dcKey, Status: posting.Duplicate,
				Annotations: map[string]string{DuplicateOfKey: string(hmKey), DuplicateFromKey: string(posting.Digested), AnnDupMethod: DupMethodShingle, AnnDupScore: "0.99"}, Reason: "legacy"},
			{V: ledger.SchemaVersion, At: t0.Add(4 * time.Minute), Key: roKey, Status: posting.Duplicate,
				Annotations: map[string]string{DuplicateOfKey: string(dcKey)}, Reason: "legacy"},
		} {
			if err := l.Append(ctx, ev); err != nil {
				t.Fatal(err)
			}
		}

		rep := annotate(t, l, t1, NearDupOptions{})
		if rep.Written != 2 {
			t.Fatalf("expected 2 compaction events (dc and ro), got %+v", rep)
		}
		wantDuplicate(t, l, hmKey, ghKey)
		wantDuplicate(t, l, dcKey, ghKey)
		wantDuplicate(t, l, roKey, ghKey)
		if got := rec(t, l, dcKey).Annotations; got[DuplicateFromKey] != string(posting.Digested) || got[AnnDupMethod] != DupMethodShingle || got[AnnDupScore] != "0.99" {
			t.Fatalf("dc annotations not preserved: %v", got)
		}
		assertNoDuplicateChains(t, l)
		if again := annotate(t, l, t1.Add(time.Hour), NearDupOptions{}); again.Written != 0 {
			t.Fatalf("compaction not idempotent: %+v", again)
		}
	})

	t.Run("legacy chain with dead root compacts so next reconcile revives leaf", func(t *testing.T) {
		l := openLedger(t)
		ghKey := boardKey(t, "gh", "7")
		hmKey := boardKey(t, "hm", "7")
		dcPost := listedCopy(t, jd)
		dcPost.Key = boardKey(t, "dc", "7")

		ndPut(t, l, ghKey, "Acme", "Engineer", "Denver, CO", jd, t0, posting.Dead)
		ndPut(t, l, hmKey, "Acme", "Engineer", "United States", jd, t0.Add(time.Minute), posting.Duplicate)
		if err := l.Append(ctx, ledger.Event{
			V: ledger.SchemaVersion, At: t0.Add(2 * time.Minute), Key: hmKey, Status: posting.Duplicate,
			Annotations: map[string]string{DuplicateOfKey: string(ghKey)}, Reason: "legacy",
		}); err != nil {
			t.Fatal(err)
		}
		if err := l.Append(ctx, ledger.Event{
			V: ledger.SchemaVersion, At: t0.Add(2 * time.Minute), Key: dcPost.Key, Status: posting.Duplicate, Posting: &dcPost,
			Annotations: map[string]string{DuplicateOfKey: string(hmKey), DuplicateFromKey: string(posting.Digested), DescHashKey: dcPost.DescriptionHash()}, Reason: "legacy",
		}); err != nil {
			t.Fatal(err)
		}

		rep := annotate(t, l, t1, NearDupOptions{})
		if rep.Written != 1 {
			t.Fatalf("expected 1 compaction event, got %+v", rep)
		}
		wantDuplicate(t, l, dcPost.Key, ghKey)
		assertNoDuplicateChains(t, l)

		// Next Dice reconcile sees ghKey is Dead and revives dc:dice:7 as Digested.
		s := reconcileOne(t, l, diceBoard, reviveDay(1), dcPost)
		if s.Revived != 1 {
			t.Fatalf("expected revive, got %+v", s)
		}
		wantStatus(t, l, dcPost.Key, posting.Digested)
	})
}

// End-to-end: dc:dice:7 points to hm:himalayas:7; near-dup folds hm:himalayas:7
// onto gh:acme:7 (reparenting dc:dice:7 directly to gh:acme:7); killing
// gh:acme:7 while hm:himalayas:7 is absent revives dc:dice:7 on the next Dice
// reconcile run.
func TestKillingRootWhileIntermediateAbsentRevivesLeaf(t *testing.T) {
	jd := words("duty", 100)
	l := openLedger(t)

	gh := listedOwn(t, jd)
	gh.Key = boardKey(t, "gh", "7")
	hm := posting.Posting{
		Key: posting.Key("hm:himalayas:7"), ATS: posting.Himalayas, Company: "Acme", Title: "Engineer",
		Location: "United States", URL: "https://himalayas.example/jobs/7", Description: jd,
	}
	dc := listedCopy(t, jd)
	dc.Key = posting.Key("dc:dice:7")

	reconcileOne(t, l, himalayasBoard, t0, hm)
	digest(t, l, hm.Key, t0)
	reconcileOne(t, l, diceBoard, t0.Add(time.Minute), dc)
	digest(t, l, dc.Key, t0.Add(time.Minute))

	// First near-dup run (before gh exists) folds dc onto hm.
	if rep := annotate(t, l, t0.Add(2*time.Minute), NearDupOptions{}); rep.Duplicates != 1 {
		t.Fatalf("first near-dup: %+v", rep)
	}
	wantDuplicate(t, l, dc.Key, hm.Key)

	// Now gh arrives and is digested; second near-dup folds hm onto gh and
	// reparents dc directly to gh.
	reconcileOne(t, l, board, t1, gh)
	digest(t, l, gh.Key, t1)
	if rep := annotate(t, l, t1, NearDupOptions{}); rep.Duplicates != 1 || rep.Written != 2 {
		t.Fatalf("second near-dup: %+v", rep)
	}
	wantDuplicate(t, l, hm.Key, gh.Key)
	wantDuplicate(t, l, dc.Key, gh.Key)

	// Kill gh while hm is never listed again.
	for i := 1; i <= MissesToDead; i++ {
		reconcileOne(t, l, board, reviveDay(i))
	}
	wantStatus(t, l, gh.Key, posting.Dead)

	// Next Dice reconcile revives dc in one hop as Digested.
	s := reconcileOne(t, l, diceBoard, reviveDay(MissesToDead+1), dc)
	if s.Revived != 1 {
		t.Fatalf("expected dc to revive, got %+v", s)
	}
	wantStatus(t, l, dc.Key, posting.Digested)
	wantNoDupAnnotations(t, l, dc.Key)
}

// Damaged ledgers with cycles or empty duplicate_of targets must not loop
// infinitely or write bogus reparenting events during compaction.
func TestNearDupCompactionCycleGuard(t *testing.T) {
	l := openLedger(t)
	seed := func(k, of posting.Key) {
		p := posting.Posting{Key: k, ATS: posting.Greenhouse, Company: "Acme", Title: "Engineer", Location: "Remote", Description: words("duty", 40)}
		ann := map[string]string{DescHashKey: p.DescriptionHash()}
		if of != "" {
			ann[DuplicateOfKey] = string(of)
		}
		if err := l.Append(ctx, ledger.Event{V: ledger.SchemaVersion, At: t0, Key: k, Status: posting.Duplicate, Posting: &p, Annotations: ann, Reason: "damaged"}); err != nil {
			t.Fatal(err)
		}
	}
	// Self-loop: self -> self.
	self := boardKey(t, "gh", "self")
	seed(self, self)
	// 2-cycle: a <-> b.
	a, b := boardKey(t, "gh", "a"), boardKey(t, "gh", "b")
	seed(a, b)
	seed(b, a)
	// Tail into cycle: tail -> a -> b -> a.
	tail := boardKey(t, "gh", "tail")
	seed(tail, a)
	// Chain ending in Duplicate with empty duplicate_of: dangling -> empty.
	empty := boardKey(t, "gh", "empty")
	dangling := boardKey(t, "gh", "dangling")
	seed(empty, "")
	seed(dangling, empty)

	rep := annotate(t, l, t1, NearDupOptions{})
	if rep.Written != 0 {
		t.Fatalf("damaged cycles should write 0 events, got %+v", rep)
	}
	wantDuplicate(t, l, self, self)
	wantDuplicate(t, l, a, b)
	wantDuplicate(t, l, b, a)
	wantDuplicate(t, l, tail, a)
	wantDuplicate(t, l, dangling, empty)
}

// Protected and worked-on postings are never demoted, so their children remain
// attached to them; compaction never demotes any open posting.
func TestNearDupProtectedIntermediateNotDemoted(t *testing.T) {
	jd := words("duty", 100)
	l := openLedger(t)
	ghKey := boardKey(t, "gh", "7")
	hmKey := boardKey(t, "hm", "7")
	dcKey := boardKey(t, "dc", "7")

	ndPut(t, l, ghKey, "Acme", "Engineer", "Denver, CO", jd, t0, posting.Digested)
	ndPut(t, l, hmKey, "Acme", "Engineer", "United States", jd, t0.Add(time.Minute), posting.Digested)
	ndPut(t, l, dcKey, "Acme", "Engineer", "United States", jd, t0.Add(2*time.Minute), posting.Duplicate)
	if err := l.Append(ctx, ledger.Event{
		V: ledger.SchemaVersion, At: t0.Add(3 * time.Minute), Key: dcKey, Status: posting.Duplicate,
		Annotations: map[string]string{DuplicateOfKey: string(hmKey)}, Reason: "seed",
	}); err != nil {
		t.Fatal(err)
	}

	rep := annotate(t, l, t1, NearDupOptions{
		WorkedOn: func(cp, surv posting.Key) bool { return cp == hmKey },
	})
	if rep.Duplicates != 0 || rep.DigestedBoardKept != 1 {
		t.Fatalf("report %+v", rep)
	}
	wantStatus(t, l, hmKey, posting.Digested)
	wantDuplicate(t, l, dcKey, hmKey)
	assertNoDuplicateChains(t, l)
}

// A deadline cut still compacts legacy chains in the write phase (outside
// NearDupDeadline), while a cancelled caller context writes nothing.
func TestNearDupDeadlineCutAndCancelCompaction(t *testing.T) {
	jd := words("duty", 100)
	t.Run("expired deadline still compacts in write phase", func(t *testing.T) {
		l := openLedger(t)
		ghKey := boardKey(t, "gh", "7")
		hmKey := boardKey(t, "hm", "7")
		dcKey := boardKey(t, "dc", "7")

		ndPut(t, l, ghKey, "Acme", "Engineer", "Denver, CO", jd, t0, posting.Digested)
		ndPut(t, l, hmKey, "Acme", "Engineer", "United States", jd, t0.Add(time.Minute), posting.Duplicate)
		ndPut(t, l, dcKey, "Acme", "Engineer", "United States", jd, t0.Add(2*time.Minute), posting.Duplicate)
		for _, ev := range []ledger.Event{
			{V: ledger.SchemaVersion, At: t0.Add(3 * time.Minute), Key: hmKey, Status: posting.Duplicate,
				Annotations: map[string]string{DuplicateOfKey: string(ghKey)}, Reason: "legacy"},
			{V: ledger.SchemaVersion, At: t0.Add(3 * time.Minute), Key: dcKey, Status: posting.Duplicate,
				Annotations: map[string]string{DuplicateOfKey: string(hmKey)}, Reason: "legacy"},
		} {
			if err := l.Append(ctx, ev); err != nil {
				t.Fatal(err)
			}
		}

		rep, err := AnnotateNearDuplicates(ctx, l, t1, NearDupOptions{Deadline: -time.Second})
		if err != nil {
			t.Fatal(err)
		}
		if rep.Written != 1 {
			t.Fatalf("expected compaction write, got %+v", rep)
		}
		wantDuplicate(t, l, dcKey, ghKey)
		assertNoDuplicateChains(t, l)
	})

	t.Run("cancelled context writes nothing", func(t *testing.T) {
		l := openLedger(t)
		ghKey := boardKey(t, "gh", "7")
		hmKey := boardKey(t, "hm", "7")
		dcKey := boardKey(t, "dc", "7")
		ndPut(t, l, ghKey, "Acme", "Engineer", "Denver, CO", jd, t0, posting.Digested)
		ndPut(t, l, hmKey, "Acme", "Engineer", "United States", jd, t0.Add(time.Minute), posting.Duplicate)
		ndPut(t, l, dcKey, "Acme", "Engineer", "United States", jd, t0.Add(2*time.Minute), posting.Duplicate)
		for _, ev := range []ledger.Event{
			{V: ledger.SchemaVersion, At: t0.Add(3 * time.Minute), Key: hmKey, Status: posting.Duplicate,
				Annotations: map[string]string{DuplicateOfKey: string(ghKey)}, Reason: "legacy"},
			{V: ledger.SchemaVersion, At: t0.Add(3 * time.Minute), Key: dcKey, Status: posting.Duplicate,
				Annotations: map[string]string{DuplicateOfKey: string(hmKey)}, Reason: "legacy"},
		} {
			if err := l.Append(ctx, ev); err != nil {
				t.Fatal(err)
			}
		}
		cctx, cancel := context.WithCancel(ctx)
		cancel()
		rep, err := AnnotateNearDuplicates(cctx, l, t1, NearDupOptions{})
		if err == nil || rep.Written != 0 {
			t.Fatalf("expected error and 0 writes, got %+v %v", rep, err)
		}
		wantDuplicate(t, l, dcKey, hmKey)
	})
}

// Reconcile reparents existing duplicate children in the same batch when
// markCrossTwins or markWeakTwins demotes their parent, and keeps ledgerIndex
// synchronized across multi-board runs.
func TestReconcileReparentsChildrenAndSyncsIndex(t *testing.T) {
	l := openLedger(t)
	rc := NewReconciler(l)

	lv := lvJob(t, "a1", "Staff Engineer", "Remote", "")
	gh := ghJob(t, "1", "Staff Engineer", "Remote", "")
	dcKey := boardKey(t, "dc", "99")

	// lv arrives at t0+1h; dc is already a Duplicate of lv (with duplicate_from).
	if _, err := rc.Reconcile(ctx, lvBoard, []posting.Posting{lv}, t0.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	if err := l.Append(ctx, ledger.Event{
		V: ledger.SchemaVersion, At: t0.Add(2 * time.Hour), Key: dcKey, Status: posting.Duplicate,
		Annotations: map[string]string{DuplicateOfKey: string(lv.Key), DuplicateFromKey: string(posting.Digested)},
		Reason:      "seed",
	}); err != nil {
		t.Fatal(err)
	}
	// Reset reconciler after out-of-band seed so it sees dc in its index.
	rc = NewReconciler(l)

	// gh arrives with earlier timestamp (t0), so markCrossTwins demotes lv to
	// Duplicate of gh and reparents dc directly to gh in the same batch.
	s, err := rc.Reconcile(ctx, board, []posting.Posting{gh}, t0)
	if err != nil {
		t.Fatal(err)
	}
	if s.New != 1 || s.Duplicate != 1 {
		t.Fatalf("summary %+v", s)
	}
	wantDuplicate(t, l, lv.Key, gh.Key)
	wantDuplicate(t, l, dcKey, gh.Key)
	if got := rec(t, l, dcKey).Annotations[DuplicateFromKey]; got != string(posting.Digested) {
		t.Fatalf("duplicate_from not preserved: %q", got)
	}
	assertNoDuplicateChains(t, l)
	indexEqual(t, rc.index(), buildIndex(l))
}

// Acceptance criterion 4: a digested copy whose survivor dies revives open
// rather than retargeting onto an undigested (Live/Triaged/Scored) exact-
// identity twin, while still retargeting onto a Digested twin.
func TestReviveDigestedCopyDoesNotRetargetOntoUndigestedTwin(t *testing.T) {
	for _, tc := range []struct {
		name       string
		twinStatus posting.Status
		wantStatus posting.Status
		wantDupOf  posting.Key
	}{
		{"live twin: revives open as Digested", posting.Live, posting.Digested, ""},
		{"triaged twin: revives open as Digested", posting.Triaged, posting.Digested, ""},
		{"scored twin: revives open as Digested", posting.Scored, posting.Digested, ""},
		{"digested twin: retargets onto Digested twin", posting.Digested, posting.Duplicate, "gh:acme:2"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			l := openLedger(t)
			gh1 := ghJob(t, "1", "Staff Engineer", "Remote", "")
			gh2 := ghJob(t, "2", "Staff Engineer", "Remote", "")
			lv := lvJob(t, "a1", "Staff Engineer", "Remote", "")
			// gh1 and gh2 both first seen at t0; lv arrives at reviveDay(1) so
			// gh2 outranks lv in twinOf.
			reconcileOne(t, l, board, t0, gh1, gh2)
			if tc.twinStatus != posting.Live {
				if err := l.Append(ctx, ledger.Event{V: ledger.SchemaVersion, At: t0, Key: gh2.Key, Status: tc.twinStatus, Reason: "test"}); err != nil {
					t.Fatal(err)
				}
			}
			reconcileOne(t, l, lvBoard, reviveDay(1), lv)
			wantDuplicate(t, l, lv.Key, gh1.Key)
			// Mark lv as having been digested before folding.
			if err := l.Append(ctx, ledger.Event{V: ledger.SchemaVersion, At: reviveDay(1), Key: lv.Key, Status: posting.Duplicate,
				Annotations: map[string]string{DuplicateFromKey: string(posting.Digested)}, Reason: "seed digested"}); err != nil {
				t.Fatal(err)
			}
			// Kill gh1 while gh2 stays listed.
			for i := 2; i <= MissesToDead+1; i++ {
				reconcileOne(t, l, board, reviveDay(i), gh2)
			}
			wantStatus(t, l, gh1.Key, posting.Dead)

			s := reconcileOne(t, l, lvBoard, reviveDay(6), lv)
			if s.Revived != 1 {
				t.Fatalf("summary %+v", s)
			}
			r := wantStatus(t, l, lv.Key, tc.wantStatus)
			if tc.wantDupOf != "" {
				wantDuplicate(t, l, lv.Key, tc.wantDupOf)
				if r.Annotations[DuplicateFromKey] != string(posting.Digested) {
					t.Fatalf("expected duplicate_from=digested, got %v", r.Annotations)
				}
			} else {
				if _, has := r.Annotations[DuplicateFromKey]; has {
					t.Fatalf("duplicate_from should be cleared on open revive: %v", r.Annotations)
				}
				wantNoDupAnnotations(t, l, lv.Key)
			}
		})
	}
}

// Acceptance criterion 5: a digested copy retargeted onto a Digested twin with
// an unkept text edit retains duplicate_from=live and revives as Live if that
// twin is later Dropped.
func TestReviveRetargetedUnkeptEditDowngradesDuplicateFromToLive(t *testing.T) {
	l := openLedger(t)
	gh1 := ghJob(t, "1", "Staff Engineer", "Remote", "")
	gh2 := ghJob(t, "2", "Staff Engineer", "Remote", "")
	lv := lvJob(t, "a1", "Staff Engineer", "Remote", "")
	lv.Description = words("duty", 100)

	reconcileOne(t, l, board, t0, gh1, gh2)
	digest(t, l, gh2.Key, t0)
	reconcileOne(t, l, lvBoard, reviveDay(1), lv)
	wantDuplicate(t, l, lv.Key, gh1.Key)
	if err := l.Append(ctx, ledger.Event{V: ledger.SchemaVersion, At: reviveDay(1), Key: lv.Key, Status: posting.Duplicate,
		Annotations: map[string]string{DuplicateFromKey: string(posting.Digested), ledger.AnnTriagePrefix + "role": "match"}, Reason: "seed"}); err != nil {
		t.Fatal(err)
	}

	// Kill gh1 while gh2 stays Digested.
	for i := 2; i <= MissesToDead+1; i++ {
		reconcileOne(t, l, board, reviveDay(i), gh2)
	}
	wantStatus(t, l, gh1.Key, posting.Dead)

	// Relist lv with a large (unkept) text edit: it retargets onto gh2 and
	// downgrades duplicate_from to "live" (not cleared), clearing stale triage.
	edited := lv
	edited.Description = words("completely", 100)
	s := reconcileOne(t, l, lvBoard, reviveDay(6), edited)
	if s.Revived != 1 {
		t.Fatalf("summary %+v", s)
	}
	wantDuplicate(t, l, lv.Key, gh2.Key)
	r := rec(t, l, lv.Key)
	if r.Annotations[DuplicateFromKey] != string(posting.Live) {
		t.Fatalf("duplicate_from = %q, want %q", r.Annotations[DuplicateFromKey], posting.Live)
	}
	if _, has := r.Annotations[ledger.AnnTriagePrefix+"role"]; has {
		t.Fatalf("stale triage annotation not cleared: %v", r.Annotations)
	}

	// Now gh2 is Dropped; on the next Lever reconcile, lv revives as Live!
	if err := l.Append(ctx, ledger.Event{V: ledger.SchemaVersion, At: reviveDay(7), Key: gh2.Key, Status: posting.Dropped, Reason: "dropped"}); err != nil {
		t.Fatal(err)
	}
	s = reconcileOne(t, l, lvBoard, reviveDay(8), edited)
	if s.Revived != 1 {
		t.Fatalf("expected lv to revive after gh2 dropped, got %+v", s)
	}
	revived := wantStatus(t, l, lv.Key, posting.Live)
	if _, has := revived.Annotations[DuplicateFromKey]; has {
		t.Fatalf("duplicate_from should be cleared after reviving Live: %v", revived.Annotations)
	}
	wantNoDupAnnotations(t, l, lv.Key)
}

func assertNoDuplicateChains(t *testing.T, l ledger.Ledger) {
	t.Helper()
	for _, r := range l.All() {
		if r.Status != posting.Duplicate {
			continue
		}
		of := posting.Key(r.Annotations[DuplicateOfKey])
		if target, ok := l.Get(of); ok && target.Status == posting.Duplicate {
			t.Fatalf("multi-hop duplicate chain remains: %s -> %s -> %s", r.Key, target.Key, target.Annotations[DuplicateOfKey])
		}
	}
}
