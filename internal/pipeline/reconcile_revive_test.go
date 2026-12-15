package pipeline

import (
	"testing"
	"time"

	"github.com/bharathvbcr/Vani/internal/ledger"
	"github.com/bharathvbcr/Vani/internal/posting"
	"github.com/bharathvbcr/Vani/internal/sources"
)

func reviveDay(n int) time.Time { return t0.Add(time.Duration(n) * 24 * time.Hour) }

// reviveWorld lists one role on two ATSes at t0: the Lever record is the
// duplicate of the Greenhouse one. The Lever record also carries near-duplicate
// annotations, as AnnotateNearDuplicates leaves on one it demoted.
func reviveWorld(t *testing.T) (l *ledger.File, gh, lv posting.Posting) {
	t.Helper()
	l = openLedger(t)
	gh = ghJob(t, "1", "Staff Engineer", "Remote", "")
	lv = lvJob(t, "a1", "Staff Engineer", "Remote", "")
	reconcileOne(t, l, board, t0, gh)
	reconcileOne(t, l, lvBoard, t0, lv)
	wantDuplicate(t, l, lv.Key, gh.Key)
	if err := l.Append(ctx, ledger.Event{V: ledger.SchemaVersion, At: t0, Key: lv.Key, Status: posting.Duplicate,
		Annotations: map[string]string{AnnDupMethod: DupMethodShingle, AnnDupScore: "0.95"}, Reason: "near-duplicate"}); err != nil {
		t.Fatal(err)
	}
	return l, gh, lv
}

func wantRevived(t *testing.T, l ledger.Ledger, k posting.Key, survivor posting.Key) {
	t.Helper()
	r := rec(t, l, k)
	if r.Status != posting.Live {
		t.Fatalf("%s: %s, want live", k, r.Status)
	}
	for _, a := range []string{DuplicateOfKey, AnnDupMethod, AnnDupScore} {
		if v, ok := r.Annotations[a]; ok {
			t.Fatalf("%s: annotation %s=%q not cleared", k, a, v)
		}
	}
	if r.Annotations[DescHashKey] == "" {
		t.Fatalf("%s: lost %s", k, DescHashKey)
	}
}

// A survivor that dies while its duplicate is still listed leaves the job
// visible: the duplicate comes back live with its duplicate annotations gone.
func TestDuplicateRevivesWhenSurvivorDies(t *testing.T) {
	l, gh, lv := reviveWorld(t)
	for i := 1; i <= MissesToDead; i++ {
		reconcileOne(t, l, board, reviveDay(i)) // the survivor is no longer listed
		s := reconcileOne(t, l, lvBoard, reviveDay(i), lv)
		if i < MissesToDead {
			if s.Revived != 0 || s.Unchanged != 1 {
				t.Fatalf("run %d, survivor not dead yet: %+v", i, s)
			}
			wantDuplicate(t, l, lv.Key, gh.Key)
			continue
		}
		if r := rec(t, l, gh.Key); r.Status != posting.Dead {
			t.Fatalf("survivor %s, want dead", r.Status)
		}
		if s.Revived != 1 || s.Unchanged != 0 {
			t.Fatalf("run %d: %+v", i, s)
		}
	}
	wantRevived(t, l, lv.Key, gh.Key)
	if r := rec(t, l, lv.Key); r.LastEvent.IsZero() || r.MissedRuns != 0 {
		t.Fatalf("revived record: %+v", r)
	}
}

// The survivor is not in the ledger at all (a rekey or a pruned ledger): the
// duplicate is revived all the same.
func TestDuplicateRevivesWhenSurvivorMissing(t *testing.T) {
	l := openLedger(t)
	lv := lvJob(t, "a1", "Staff Engineer", "Remote", "")
	if err := l.Append(ctx, ledger.Event{V: ledger.SchemaVersion, At: t0, Key: lv.Key, Status: posting.Duplicate, Posting: &lv,
		Annotations: map[string]string{DuplicateOfKey: "greenhouse:acme:404"}, Reason: "duplicate of greenhouse:acme:404"}); err != nil {
		t.Fatal(err)
	}
	s := reconcileOne(t, l, lvBoard, reviveDay(1), lv)
	if s.Revived != 1 {
		t.Fatalf("%+v", s)
	}
	wantRevived(t, l, lv.Key, "")
}

func TestDuplicateStaysWhileSurvivorStands(t *testing.T) {
	for _, st := range []posting.Status{posting.Live, posting.Triaged, posting.Digested, posting.Dropped, posting.Duplicate} {
		t.Run(string(st), func(t *testing.T) {
			l, gh, lv := reviveWorld(t)
			ev := ledger.Event{V: ledger.SchemaVersion, At: reviveDay(1), Key: gh.Key, Status: st, Reason: "test"}
			if st == posting.Duplicate {
				root := ghJob(t, "root", "Other Role", "Remote", "")
				reconcileOne(t, l, board, t0, gh, root)
				ev.Annotations = map[string]string{DuplicateOfKey: string(root.Key)}
			}
			if err := l.Append(ctx, ev); err != nil {
				t.Fatal(err)
			}
			before := rec(t, l, lv.Key)
			s := reconcileOne(t, l, lvBoard, reviveDay(2), lv)
			if s.Revived != 0 || s.Unchanged != 1 {
				t.Fatalf("%+v", s)
			}
			if after := rec(t, l, lv.Key); after.Status != posting.Duplicate || after.LastEvent != before.LastEvent {
				t.Fatalf("changed: %+v -> %+v", before, after)
			}
		})
	}
}

// Only a listed duplicate is revived: absence says nothing about a record the
// board no longer shows, and a closed record is never aged.
func TestDuplicateNotListedStaysDuplicate(t *testing.T) {
	l, gh, lv := reviveWorld(t)
	for i := 1; i <= MissesToDead; i++ {
		reconcileOne(t, l, board, reviveDay(i))
	}
	if r := rec(t, l, gh.Key); r.Status != posting.Dead {
		t.Fatalf("survivor %s, want dead", r.Status)
	}
	before := rec(t, l, lv.Key)
	s := reconcileOne(t, l, lvBoard, reviveDay(5)) // lv is not listed
	if s.Revived != 0 {
		t.Fatalf("%+v", s)
	}
	if after := rec(t, l, lv.Key); after.Status != posting.Duplicate || after.LastEvent != before.LastEvent || after.Annotations[DuplicateOfKey] != string(gh.Key) {
		t.Fatalf("changed: %+v -> %+v", before, after)
	}
}

func TestReviveIsIdempotent(t *testing.T) {
	l, gh, lv := reviveWorld(t)
	for i := 1; i <= MissesToDead; i++ {
		reconcileOne(t, l, board, reviveDay(i))
	}
	reconcileOne(t, l, lvBoard, reviveDay(5), lv)
	wantRevived(t, l, lv.Key, gh.Key)
	first := rec(t, l, lv.Key)
	events := len(l.All())
	for i := 6; i <= 8; i++ {
		s := reconcileOne(t, l, lvBoard, reviveDay(i), lv)
		if s.Revived != 0 || s.Unchanged != 1 || s.Duplicate != 0 {
			t.Fatalf("rerun %d: %+v", i, s)
		}
	}
	if after := rec(t, l, lv.Key); after.Status != posting.Live || after.LastEvent != first.LastEvent || len(l.All()) != events {
		t.Fatalf("rerun changed the record: %+v -> %+v", first, after)
	}
}

// Another live record is the same job: the revived record is marked against
// it in the same event, never against the dead survivor.
func TestReviveFindsAnotherLiveTwin(t *testing.T) {
	setup := func(t *testing.T) (*ledger.File, posting.Posting, posting.Posting, posting.Posting) {
		l := openLedger(t)
		gh1 := ghJob(t, "1", "Staff Engineer", "Remote", "")
		gh2 := ghJob(t, "2", "Staff Engineer", "Remote", "")
		lv := lvJob(t, "a1", "Staff Engineer", "Remote", "")
		reconcileOne(t, l, board, t0, gh1, gh2)
		reconcileOne(t, l, lvBoard, reviveDay(1), lv)
		wantDuplicate(t, l, lv.Key, gh1.Key)
		for i := 2; i <= MissesToDead+1; i++ { // gh1 leaves the board, gh2 stays
			reconcileOne(t, l, board, reviveDay(i), gh2)
		}
		if r := rec(t, l, gh1.Key); r.Status != posting.Dead {
			t.Fatalf("survivor %s, want dead", r.Status)
		}
		return l, gh1, gh2, lv
	}
	t.Run("retargeted", func(t *testing.T) {
		l, gh1, gh2, lv := setup(t)
		s := reconcileOne(t, l, lvBoard, reviveDay(6), lv)
		if s.Revived != 1 {
			t.Fatalf("%+v", s)
		}
		wantDuplicate(t, l, lv.Key, gh2.Key)
		if r := rec(t, l, lv.Key); r.Annotations[DuplicateOfKey] == string(gh1.Key) {
			t.Fatalf("still points at the dead survivor: %+v", r)
		}
		s = reconcileOne(t, l, lvBoard, reviveDay(7), lv)
		if s.Revived != 0 || s.Unchanged != 1 {
			t.Fatalf("rerun %+v", s)
		}
		wantDuplicate(t, l, lv.Key, gh2.Key)
	})
	t.Run("user-marked record is not demoted", func(t *testing.T) {
		l, _, _, lv := setup(t)
		rc := NewReconciler(l)
		rc.Protect(func(k posting.Key) bool { return k == lv.Key })
		s, err := rc.Reconcile(ctx, lvBoard, []posting.Posting{lv}, reviveDay(6))
		if err != nil || s.Revived != 1 {
			t.Fatalf("%+v %v", s, err)
		}
		wantRevived(t, l, lv.Key, "")
	})
}

// A user-marked record that is live stays untouched by the rule.
func TestReviveLeavesLiveRecordsAlone(t *testing.T) {
	l := openLedger(t)
	gh := ghJob(t, "1", "Staff Engineer", "Remote", "")
	reconcileOne(t, l, board, t0, gh)
	before := rec(t, l, gh.Key)
	s := reconcileOne(t, l, board, reviveDay(1), gh)
	if s.Revived != 0 || s.Unchanged != 1 {
		t.Fatalf("%+v", s)
	}
	if after := rec(t, l, gh.Key); after.LastEvent != before.LastEvent || after.Status != posting.Live {
		t.Fatalf("changed: %+v -> %+v", before, after)
	}
}

// seedDuplicate files p as a duplicate of a survivor the ledger lacks, first
// seen at `at`, with the given annotations on top of duplicate_of.
func seedDuplicate(t *testing.T, l ledger.Ledger, p posting.Posting, at time.Time, ann map[string]string) {
	t.Helper()
	a := map[string]string{DuplicateOfKey: "greenhouse:acme:404", DescHashKey: p.DescriptionHash()}
	for k, v := range ann {
		a[k] = v
	}
	if err := l.Append(ctx, ledger.Event{V: ledger.SchemaVersion, At: at, Key: p.Key, Status: posting.Duplicate, Posting: &p,
		Annotations: a, Reason: "seed"}); err != nil {
		t.Fatal(err)
	}
}

// A listing whose text changed since the duplicate was written invalidates the
// triage and score results the record carries; an unchanged text keeps them.
func TestReviveStaleAnnotationsFollowTheDescription(t *testing.T) {
	derived := map[string]string{ledger.AnnTriagePrefix + "role": "match", "score.fit": "0.8", "gap.skills": "go", ledger.AnnRank: "3"}
	for _, tc := range []struct {
		name, desc string
		keep       bool
	}{
		{"changed description clears them", "an entirely different job text", false},
		{"unchanged description keeps them", "d", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			l := openLedger(t)
			lv := lvJob(t, "a1", "Staff Engineer", "Remote", "")
			seedDuplicate(t, l, lv, t0, derived)
			listed := lv
			listed.Description = tc.desc
			if s := reconcileOne(t, l, lvBoard, reviveDay(1), listed); s.Revived != 1 {
				t.Fatalf("%+v", s)
			}
			r := rec(t, l, lv.Key)
			for k, v := range derived {
				got, has := r.Annotations[k]
				if tc.keep && got != v || !tc.keep && has {
					t.Fatalf("%s: keep=%v, got %q (present %v), want %q", k, tc.keep, got, has, v)
				}
			}
			if r.Annotations[DescHashKey] != listed.DescriptionHash() {
				t.Fatalf("desc hash %q", r.Annotations[DescHashKey])
			}
		})
	}
}

// A revived record does what a newly written live one does: the live records
// it outranks become its duplicates in the same Reconcile.
func TestReviveDemotesTheLiveTwinsItOutranks(t *testing.T) {
	t.Run("cross-ATS twin", func(t *testing.T) {
		l := openLedger(t)
		lv := lvJob(t, "a1", "Staff Engineer", "Remote", "")
		gh := ghJob(t, "1", "Staff Engineer", "Remote", "")
		seedDuplicate(t, l, lv, t0, nil) // first seen before gh
		reconcileOne(t, l, board, reviveDay(1), gh)
		wantLive(t, l, gh.Key)
		s := reconcileOne(t, l, lvBoard, reviveDay(2), lv)
		if s.Revived != 1 || s.Duplicate != 1 {
			t.Fatalf("%+v", s)
		}
		wantLive(t, l, lv.Key)
		wantDuplicate(t, l, gh.Key, lv.Key)
		// The next run finds nothing left to do.
		if s := reconcileOne(t, l, lvBoard, reviveDay(3), lv); s.Revived != 0 || s.Duplicate != 0 {
			t.Fatalf("rerun %+v", s)
		}
		wantDuplicate(t, l, gh.Key, lv.Key)
	})
	t.Run("a twin that ranks first is left alone", func(t *testing.T) {
		l := openLedger(t)
		lv := lvJob(t, "a1", "Staff Engineer", "Remote", "")
		gh := ghJob(t, "1", "Staff Engineer", "Remote", "")
		reconcileOne(t, l, board, t0, gh)
		seedDuplicate(t, l, lv, reviveDay(1), nil) // first seen after gh
		s := reconcileOne(t, l, lvBoard, reviveDay(2), lv)
		if s.Revived != 1 {
			t.Fatalf("%+v", s)
		}
		wantDuplicate(t, l, lv.Key, gh.Key) // retargeted at the live twin
		wantLive(t, l, gh.Key)
	})
	t.Run("weak twin", func(t *testing.T) {
		l := openLedger(t)
		gh := ghJob(t, "1", "Staff Engineer", "Remote", "")
		fk, err := posting.FallbackKey("Acme", "Staff Engineer", "Remote")
		if err != nil {
			t.Fatal(err)
		}
		weak := posting.Posting{Key: fk, ATS: posting.Other, Company: "Acme", Title: "Staff Engineer", Location: "Remote", Description: "d", URL: roleLink("agg.example", "1", "Staff Engineer", "Remote")}
		if err := l.Append(ctx, ledger.Event{V: ledger.SchemaVersion, At: reviveDay(1), Key: fk, Status: posting.Live, Posting: &weak, Reason: "seed"}); err != nil {
			t.Fatal(err)
		}
		seedDuplicate(t, l, gh, t0, nil)
		s := reconcileOne(t, l, board, reviveDay(2), gh)
		if s.Revived != 1 || s.Duplicate != 1 {
			t.Fatalf("%+v", s)
		}
		wantLive(t, l, gh.Key)
		wantDuplicate(t, l, fk, gh.Key)
	})
}

// seedChain creates a three-link chain dc:dice:7 -> hm:himalayas:7 -> gh:acme:7
// where gh:acme:7 has rootStatus, hm:himalayas:7 is Duplicate of gh:acme:7, and
// dc:dice:7 is Duplicate of hm:himalayas:7 (carrying extra annotations if given).
func seedChain(t *testing.T, rootStatus posting.Status, dcAnn map[string]string) (l *ledger.File, dc, hm, gh posting.Posting) {
	t.Helper()
	l = openLedger(t)
	gh = posting.Posting{Key: "gh:acme:7", ATS: posting.Greenhouse, Company: "Acme", Title: "Staff Engineer", Location: "Remote", Description: "d", URL: "https://boards.greenhouse.io/acme/jobs/7"}
	hm = posting.Posting{Key: "hm:himalayas:7", ATS: posting.Himalayas, Company: "Acme", Title: "Staff Engineer", Location: "Remote", Description: "d", URL: "https://himalayas.app/jobs/7"}
	dc = posting.Posting{Key: "dc:dice:7", ATS: posting.Dice, Company: "Acme", Title: "Staff Engineer", Location: "Remote", Description: "d", URL: "https://dice.com/job-detail/7"}
	if err := l.Append(ctx, ledger.Event{V: ledger.SchemaVersion, At: t0, Key: gh.Key, Status: rootStatus, Posting: &gh,
		Annotations: map[string]string{DescHashKey: gh.DescriptionHash()}, Reason: "seed root"}); err != nil {
		t.Fatal(err)
	}
	if err := l.Append(ctx, ledger.Event{V: ledger.SchemaVersion, At: t0, Key: hm.Key, Status: posting.Duplicate, Posting: &hm,
		Annotations: map[string]string{DescHashKey: hm.DescriptionHash(), DuplicateOfKey: string(gh.Key), AnnDupMethod: DupMethodShingleBoard, AnnDupScore: "0.95"}, Reason: "seed mid"}); err != nil {
		t.Fatal(err)
	}
	ann := map[string]string{DescHashKey: dc.DescriptionHash(), DuplicateOfKey: string(hm.Key), AnnDupMethod: DupMethodShingle, AnnDupScore: "0.96"}
	for k, v := range dcAnn {
		ann[k] = v
	}
	if err := l.Append(ctx, ledger.Event{V: ledger.SchemaVersion, At: t0, Key: dc.Key, Status: posting.Duplicate, Posting: &dc,
		Annotations: ann, Reason: "seed leaf"}); err != nil {
		t.Fatal(err)
	}
	return l, dc, hm, gh
}

// A three-link chain dc:dice:7 -> hm:himalayas:7 -> gh:acme:7 revives dc:dice:7
// when gh:acme:7 dies while hm:himalayas:7 is absent and stays Duplicate.
func TestDuplicateChainRevivesWhenRootDies(t *testing.T) {
	l, dc, hm, gh := seedChain(t, posting.Live, nil)
	for i := 1; i <= MissesToDead; i++ {
		reconcileOne(t, l, board, reviveDay(i)) // gh:acme:7 is no longer listed
		s := reconcileOne(t, l, diceBoard, reviveDay(i), dc)
		if i < MissesToDead {
			if s.Revived != 0 || s.Unchanged != 1 {
				t.Fatalf("run %d, root not dead yet: %+v", i, s)
			}
			wantDuplicate(t, l, dc.Key, hm.Key)
			continue
		}
		if r := rec(t, l, gh.Key); r.Status != posting.Dead {
			t.Fatalf("root %s, want dead", r.Status)
		}
		if s.Revived != 1 || s.Unchanged != 0 {
			t.Fatalf("run %d: %+v", i, s)
		}
	}
	wantRevived(t, l, dc.Key, hm.Key)
	// The absent intermediate link retains its original ledger provenance.
	mid := rec(t, l, hm.Key)
	if mid.Status != posting.Duplicate || mid.Annotations[DuplicateOfKey] != string(gh.Key) || mid.Annotations[AnnDupMethod] != DupMethodShingleBoard {
		t.Fatalf("intermediate record altered: %+v", mid)
	}
	// Rerun is idempotent.
	if s := reconcileOne(t, l, diceBoard, reviveDay(MissesToDead+1), dc); s.Revived != 0 || s.Unchanged != 1 {
		t.Fatalf("rerun: %+v", s)
	}
}

// A three-link chain where the root stands (Live, Triaged, Digested, or Dropped
// without duplicate_from) keeps the leaf Duplicate with no new ledger event.
func TestDuplicateChainStaysWhileRootStands(t *testing.T) {
	for _, st := range []posting.Status{posting.Live, posting.Triaged, posting.Digested, posting.Dropped} {
		t.Run(string(st), func(t *testing.T) {
			l, dc, _, _ := seedChain(t, st, nil)
			before := rec(t, l, dc.Key)
			s := reconcileOne(t, l, diceBoard, reviveDay(1), dc)
			if s.Revived != 0 || s.Unchanged != 1 {
				t.Fatalf("%+v", s)
			}
			if after := rec(t, l, dc.Key); after.Status != posting.Duplicate || after.LastEvent != before.LastEvent {
				t.Fatalf("changed: %+v -> %+v", before, after)
			}
		})
	}
}

// For a leaf duplicate that remembers a prior shown status (duplicate_from),
// a Dropped root in a multi-hop chain is gone and revives the leaf.
func TestDuplicateChainDroppedRootRevivesRememberedStatus(t *testing.T) {
	for _, tc := range []struct {
		name       string
		desc       string
		wantStatus posting.Status
	}{
		{"unchanged text restores Digested", "d", posting.Digested},
		{"changed text revives Live", "an entirely different job description", posting.Live},
	} {
		t.Run(tc.name, func(t *testing.T) {
			l, dc, _, _ := seedChain(t, posting.Dropped, map[string]string{DuplicateFromKey: string(posting.Digested)})
			listed := dc
			listed.Description = tc.desc
			s := reconcileOne(t, l, diceBoard, reviveDay(1), listed)
			if s.Revived != 1 || s.Unchanged != 0 {
				t.Fatalf("%+v", s)
			}
			r := rec(t, l, dc.Key)
			if r.Status != tc.wantStatus {
				t.Fatalf("status %s, want %s", r.Status, tc.wantStatus)
			}
			if _, ok := r.Annotations[DuplicateFromKey]; ok {
				t.Fatalf("%s not cleared: %v", DuplicateFromKey, r.Annotations)
			}
			if _, ok := r.Annotations[DuplicateOfKey]; ok {
				t.Fatalf("%s not cleared: %v", DuplicateOfKey, r.Annotations)
			}
		})
	}
}

// Cyclic chains and dangling Duplicate records with an empty duplicate_of
// terminate safely and revive the listed posting.
func TestDuplicateChainAdversarialTerminatesAndRevives(t *testing.T) {
	t.Run("two-node cycle A->B->A", func(t *testing.T) {
		l := openLedger(t)
		a := lvJob(t, "a1", "Staff Engineer", "Remote", "")
		b := ghJob(t, "b1", "Staff Engineer", "Remote", "")
		if err := l.Append(ctx, ledger.Event{V: ledger.SchemaVersion, At: t0, Key: a.Key, Status: posting.Duplicate, Posting: &a,
			Annotations: map[string]string{DescHashKey: a.DescriptionHash(), DuplicateOfKey: string(b.Key)}, Reason: "cycle a"}); err != nil {
			t.Fatal(err)
		}
		if err := l.Append(ctx, ledger.Event{V: ledger.SchemaVersion, At: t0, Key: b.Key, Status: posting.Duplicate, Posting: &b,
			Annotations: map[string]string{DescHashKey: b.DescriptionHash(), DuplicateOfKey: string(a.Key)}, Reason: "cycle b"}); err != nil {
			t.Fatal(err)
		}
		s := reconcileOne(t, l, lvBoard, reviveDay(1), a)
		if s.Revived != 1 {
			t.Fatalf("%+v", s)
		}
		wantRevived(t, l, a.Key, b.Key)
	})
	t.Run("self-cycle A->A", func(t *testing.T) {
		l := openLedger(t)
		a := lvJob(t, "a1", "Staff Engineer", "Remote", "")
		if err := l.Append(ctx, ledger.Event{V: ledger.SchemaVersion, At: t0, Key: a.Key, Status: posting.Duplicate, Posting: &a,
			Annotations: map[string]string{DescHashKey: a.DescriptionHash(), DuplicateOfKey: string(a.Key)}, Reason: "self cycle"}); err != nil {
			t.Fatal(err)
		}
		s := reconcileOne(t, l, lvBoard, reviveDay(1), a)
		if s.Revived != 1 {
			t.Fatalf("%+v", s)
		}
		wantRevived(t, l, a.Key, a.Key)
	})
	t.Run("three-node cycle A->B->C->B", func(t *testing.T) {
		l := openLedger(t)
		a := lvJob(t, "a1", "Staff Engineer", "Remote", "")
		b := ghJob(t, "b1", "Staff Engineer", "Remote", "")
		c := ghJob(t, "c1", "Staff Engineer", "Remote", "")
		for _, ev := range []ledger.Event{
			{V: ledger.SchemaVersion, At: t0, Key: a.Key, Status: posting.Duplicate, Posting: &a, Annotations: map[string]string{DescHashKey: a.DescriptionHash(), DuplicateOfKey: string(b.Key)}, Reason: "a"},
			{V: ledger.SchemaVersion, At: t0, Key: b.Key, Status: posting.Duplicate, Posting: &b, Annotations: map[string]string{DescHashKey: b.DescriptionHash(), DuplicateOfKey: string(c.Key)}, Reason: "b"},
			{V: ledger.SchemaVersion, At: t0, Key: c.Key, Status: posting.Duplicate, Posting: &c, Annotations: map[string]string{DescHashKey: c.DescriptionHash(), DuplicateOfKey: string(b.Key)}, Reason: "c"},
		} {
			if err := l.Append(ctx, ev); err != nil {
				t.Fatal(err)
			}
		}
		s := reconcileOne(t, l, lvBoard, reviveDay(1), a)
		if s.Revived != 1 {
			t.Fatalf("%+v", s)
		}
		wantRevived(t, l, a.Key, b.Key)
	})
	t.Run("dangling target Duplicate with empty duplicate_of", func(t *testing.T) {
		l := openLedger(t)
		a := lvJob(t, "a1", "Staff Engineer", "Remote", "")
		b := ghJob(t, "b1", "Staff Engineer", "Remote", "")
		if err := l.Append(ctx, ledger.Event{V: ledger.SchemaVersion, At: t0, Key: b.Key, Status: posting.Duplicate, Posting: &b,
			Annotations: map[string]string{DescHashKey: b.DescriptionHash()}, Reason: "dangling"}); err != nil {
			t.Fatal(err)
		}
		if err := l.Append(ctx, ledger.Event{V: ledger.SchemaVersion, At: t0, Key: a.Key, Status: posting.Duplicate, Posting: &a,
			Annotations: map[string]string{DescHashKey: a.DescriptionHash(), DuplicateOfKey: string(b.Key)}, Reason: "points to dangling"}); err != nil {
			t.Fatal(err)
		}
		s := reconcileOne(t, l, lvBoard, reviveDay(1), a)
		if s.Revived != 1 {
			t.Fatalf("%+v", s)
		}
		wantRevived(t, l, a.Key, b.Key)
	})
	t.Run("dangling self Duplicate with empty duplicate_of", func(t *testing.T) {
		l := openLedger(t)
		a := lvJob(t, "a1", "Staff Engineer", "Remote", "")
		if err := l.Append(ctx, ledger.Event{V: ledger.SchemaVersion, At: t0, Key: a.Key, Status: posting.Duplicate, Posting: &a,
			Annotations: map[string]string{DescHashKey: a.DescriptionHash()}, Reason: "dangling self"}); err != nil {
			t.Fatal(err)
		}
		s := reconcileOne(t, l, lvBoard, reviveDay(1), a)
		if s.Revived != 1 {
			t.Fatalf("%+v", s)
		}
		wantRevived(t, l, a.Key, "")
	})
	t.Run("missing root in chain", func(t *testing.T) {
		l := openLedger(t)
		a := lvJob(t, "a1", "Staff Engineer", "Remote", "")
		b := ghJob(t, "b1", "Staff Engineer", "Remote", "")
		if err := l.Append(ctx, ledger.Event{V: ledger.SchemaVersion, At: t0, Key: b.Key, Status: posting.Duplicate, Posting: &b,
			Annotations: map[string]string{DescHashKey: b.DescriptionHash(), DuplicateOfKey: "gh:acme:404"}, Reason: "mid"}); err != nil {
			t.Fatal(err)
		}
		if err := l.Append(ctx, ledger.Event{V: ledger.SchemaVersion, At: t0, Key: a.Key, Status: posting.Duplicate, Posting: &a,
			Annotations: map[string]string{DescHashKey: a.DescriptionHash(), DuplicateOfKey: string(b.Key)}, Reason: "leaf"}); err != nil {
			t.Fatal(err)
		}
		s := reconcileOne(t, l, lvBoard, reviveDay(1), a)
		if s.Revived != 1 {
			t.Fatalf("%+v", s)
		}
		wantRevived(t, l, a.Key, b.Key)
	})
}

// When a dead chain is walked during revival, every key in the dead chain is
// excluded from twin retargeting, while a live exact-identity twin outside the
// chain is selected.
func TestDuplicateChainExcludesDeadChainWhenRetargeting(t *testing.T) {
	l := openLedger(t)
	gh1 := ghJob(t, "1", "Staff Engineer", "Remote", "")
	gh2 := ghJob(t, "2", "Staff Engineer", "Remote", "")
	gh3 := ghJob(t, "3", "Staff Engineer", "Remote", "")
	lv := lvJob(t, "a1", "Staff Engineer", "Remote", "")
	// Chain: lv -> gh1 -> gh2 (Dead); gh3 is a live exact-identity twin.
	if err := l.Append(ctx, ledger.Event{V: ledger.SchemaVersion, At: t0, Key: gh2.Key, Status: posting.Dead, Posting: &gh2,
		Annotations: map[string]string{DescHashKey: gh2.DescriptionHash()}, Reason: "dead root"}); err != nil {
		t.Fatal(err)
	}
	if err := l.Append(ctx, ledger.Event{V: ledger.SchemaVersion, At: t0, Key: gh1.Key, Status: posting.Duplicate, Posting: &gh1,
		Annotations: map[string]string{DescHashKey: gh1.DescriptionHash(), DuplicateOfKey: string(gh2.Key)}, Reason: "mid"}); err != nil {
		t.Fatal(err)
	}
	if err := l.Append(ctx, ledger.Event{V: ledger.SchemaVersion, At: t0, Key: gh3.Key, Status: posting.Live, Posting: &gh3,
		Annotations: map[string]string{DescHashKey: gh3.DescriptionHash()}, Reason: "live twin"}); err != nil {
		t.Fatal(err)
	}
	if err := l.Append(ctx, ledger.Event{V: ledger.SchemaVersion, At: reviveDay(1), Key: lv.Key, Status: posting.Duplicate, Posting: &lv,
		Annotations: map[string]string{DescHashKey: lv.DescriptionHash(), DuplicateOfKey: string(gh1.Key)}, Reason: "leaf"}); err != nil {
		t.Fatal(err)
	}

	gone, chain := survivorGone(l, lv.Key, gh1.Key, false)
	if !gone {
		t.Fatalf("expected chain to be gone")
	}
	for _, k := range []posting.Key{lv.Key, gh1.Key, gh2.Key} {
		if !chain[k] {
			t.Fatalf("chain missing dead-chain key %s: %v", k, chain)
		}
	}
	if chain[gh3.Key] {
		t.Fatalf("chain unexpectedly includes live twin %s: %v", gh3.Key, chain)
	}

	s := reconcileOne(t, l, lvBoard, reviveDay(2), lv)
	if s.Revived != 1 {
		t.Fatalf("%+v", s)
	}
	wantDuplicate(t, l, lv.Key, gh3.Key)
}

// A Digested job-board copy that was demoted to Duplicate and then worked on
// (WorkedOn) is not folded onto an employer twin when its survivor goes: its
// work is keyed to it and Reconcile cannot carry it over, so it comes back
// open as Digested, as canDemote keeps such a copy in AnnotateNearDuplicates
// (PR #587 review). An unworked copy still folds onto the twin.
func TestReviveKeepsWorkedDigestedBoardCopyOpen(t *testing.T) {
	dcBoard := sources.Board{ATS: posting.Dice, Token: "dice", Company: "Dice"}
	const u = "https://boards.greenhouse.io/acme/jobs/5559999"
	jbKey, err := posting.DiceKey("dice", "d-worked")
	if err != nil {
		t.Fatal(err)
	}
	empKey, err := posting.GreenhouseKey("acme", "5559999")
	if err != nil {
		t.Fatal(err)
	}
	jb := posting.Posting{Key: jbKey, ATS: posting.Dice, Company: "Acme", Title: "Engineer", Location: "Austin, TX",
		URL: "https://www.dice.com/job-detail/d-worked", ApplyURL: u, Description: "d"}
	emp := posting.Posting{Key: empKey, ATS: posting.Greenhouse, Company: "Acme", Title: "Staff Engineer", Location: "Austin, TX",
		URL: u, Description: "e"}
	for _, worked := range []bool{false, true} {
		t.Run(map[bool]string{false: "unworked_folds", true: "worked_stays_open"}[worked], func(t *testing.T) {
			l := openLedger(t)
			reconcileOne(t, l, dcBoard, t0, jb)
			for _, ev := range []ledger.Event{
				{V: ledger.SchemaVersion, At: t0.Add(time.Minute), Key: jbKey, Status: posting.Digested, Reason: "digested"},
				{V: ledger.SchemaVersion, At: t0.Add(2 * time.Minute), Key: jbKey, Status: posting.Duplicate,
					Annotations: map[string]string{DuplicateOfKey: "greenhouse:acme:404", DuplicateFromKey: string(posting.Digested)}, Reason: "duplicate of greenhouse:acme:404"},
				{V: ledger.SchemaVersion, At: t1, Key: empKey, Status: posting.Live, Posting: &emp},
				{V: ledger.SchemaVersion, At: t1.Add(time.Second), Key: empKey, Status: posting.Digested, Reason: "digested"},
			} {
				if err := l.Append(ctx, ev); err != nil {
					t.Fatal(err)
				}
			}
			rc := NewReconciler(l)
			if worked {
				rc.WorkedOn(func(copyKey, _ posting.Key) bool { return copyKey == jbKey })
			}
			s, err := rc.Reconcile(ctx, dcBoard, []posting.Posting{jb}, reviveDay(2))
			if err != nil || s.Revived != 1 {
				t.Fatalf("%+v %v", s, err)
			}
			if !worked {
				wantDuplicate(t, l, jbKey, empKey)
				return
			}
			r := rec(t, l, jbKey)
			if r.Status != posting.Digested || r.Annotations[DuplicateOfKey] != "" {
				t.Fatalf("worked copy: %s %v, want Digested and open", r.Status, r.Annotations)
			}
		})
	}
}

// When a weak-keyed duplicate revives and a Dropped ATS record sorts before an
// open Digested ATS record for the same tuple and requisition id, atsTwinSharing
// skips the Dropped record so reviveDuplicate retargets onto the open Digested
// ATS record instead of reviving as Live beside it.
func TestReviveWeakCopySkipsDroppedATSRecordSortingBeforeOpenDigestedATS(t *testing.T) {
	fk, err := posting.FallbackKey("Acme", "Staff Engineer", "Remote")
	if err != nil {
		t.Fatal(err)
	}
	xBoard := sources.Board{ATS: posting.Other, Token: "x"}
	weak := posting.Posting{
		Key: fk, ATS: posting.Other, Company: "Acme", Title: "Staff Engineer",
		Location: "Remote", URL: "https://x.example/a?req_id=R-10234", Description: "d",
	}

	for _, tc := range []struct {
		name string
		ann  map[string]string
	}{
		{"plain duplicate", nil},
		{"remembered digested duplicate", map[string]string{DuplicateFromKey: string(posting.Digested)}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			l := openLedger(t)
			// gh1 sorts before gh2; gh1 is Dropped and gh2 is Digested.
			gh1 := ghBare(t, "1", "Staff Engineer", "Remote")
			gh1.URL = "https://boards.greenhouse.io/acme/jobs/1?req_id=R-10234"
			gh2 := ghBare(t, "2", "Staff Engineer", "Remote")
			gh2.URL = "https://boards.greenhouse.io/acme/jobs/2?req_id=R-10234"
			reconcileOne(t, l, board, t0, gh1, gh2)
			for _, ev := range []ledger.Event{
				{V: ledger.SchemaVersion, At: t0.Add(time.Minute), Key: gh1.Key, Status: posting.Dropped, Reason: "dropped"},
				{V: ledger.SchemaVersion, At: t0.Add(2 * time.Minute), Key: gh2.Key, Status: posting.Digested, Reason: "digested"},
			} {
				if err := l.Append(ctx, ev); err != nil {
					t.Fatal(err)
				}
			}
			// Seed weak as a duplicate of a missing survivor so reviveDuplicate triggers.
			seedDuplicate(t, l, weak, t0, tc.ann)

			s := reconcileOne(t, l, xBoard, reviveDay(1), weak)
			if s.Revived != 1 {
				t.Fatalf("summary %+v, want Revived=1", s)
			}
			wantDuplicate(t, l, weak.Key, gh2.Key)
		})
	}
}

// reviveDuplicate gates direct retargeting of a worked-on Digested job-board
// copy onto an open Digested employer twin with policy.canDemote (running
// CarryOver): returning true folds the copy in one event, returning false or
// leaving CarryOver nil keeps the copy open as Digested fail-closed, and
// failing any retarget precondition (non-Digested twin, unkept text edit, or
// non-Digested remembered status) never invokes CarryOver.
func TestReviveCarryOverOnDigestedEmployerTwin(t *testing.T) {
	dcBoard := sources.Board{ATS: posting.Dice, Token: "dice", Company: "Dice"}
	const u = "https://boards.greenhouse.io/acme/jobs/5560001"
	jbKey, err := posting.DiceKey("dice", "d-carry")
	if err != nil {
		t.Fatal(err)
	}
	empKey, err := posting.GreenhouseKey("acme", "5560001")
	if err != nil {
		t.Fatal(err)
	}
	origDesc := "Senior Staff Engineer role working on distributed systems and data pipelines in Go."
	jb := posting.Posting{
		Key: jbKey, ATS: posting.Dice, Company: "Acme", Title: "Staff Engineer", Location: "Austin, TX",
		URL: "https://www.dice.com/job-detail/d-carry", ApplyURL: u, Description: origDesc,
	}
	emp := posting.Posting{
		Key: empKey, ATS: posting.Greenhouse, Company: "Acme", Title: "Staff Engineer", Location: "Austin, TX",
		URL: u, Description: origDesc,
	}

	type testCase struct {
		name           string
		dupFrom        posting.Status
		twinStatus     posting.Status
		listedDesc     string
		carryOverSet   bool
		carryOverRet   bool
		wantCarryCalls int
		wantStatus     posting.Status
		wantDupOf      posting.Key
	}
	cases := []testCase{
		{
			name:           "carryover_succeeds_folds_copy",
			dupFrom:        posting.Digested,
			twinStatus:     posting.Digested,
			listedDesc:     origDesc,
			carryOverSet:   true,
			carryOverRet:   true,
			wantCarryCalls: 1,
			wantStatus:     posting.Duplicate,
			wantDupOf:      empKey,
		},
		{
			name:           "carryover_false_keeps_open",
			dupFrom:        posting.Digested,
			twinStatus:     posting.Digested,
			listedDesc:     origDesc,
			carryOverSet:   true,
			carryOverRet:   false,
			wantCarryCalls: 1,
			wantStatus:     posting.Digested,
		},
		{
			name:           "carryover_nil_keeps_open",
			dupFrom:        posting.Digested,
			twinStatus:     posting.Digested,
			listedDesc:     origDesc,
			carryOverSet:   false,
			wantCarryCalls: 0,
			wantStatus:     posting.Digested,
		},
		{
			name:           "twin_not_digested_skips_carryover",
			dupFrom:        posting.Digested,
			twinStatus:     posting.Live,
			listedDesc:     origDesc,
			carryOverSet:   true,
			carryOverRet:   true,
			wantCarryCalls: 0,
			wantStatus:     posting.Digested,
		},
		{
			name:           "unkept_text_edit_skips_carryover",
			dupFrom:        posting.Digested,
			twinStatus:     posting.Digested,
			listedDesc:     "Completely rewritten product management role with zero overlapping text.",
			carryOverSet:   true,
			carryOverRet:   true,
			wantCarryCalls: 0,
			wantStatus:     posting.Duplicate,
			wantDupOf:      empKey,
		},
		// The owner's work protects every browsable status (#659), not
		// Digested alone, so a worked-on copy revived as Triaged is carried
		// over before it folds, and kept when the carryover fails.
		{
			name:           "non_digested_remembered_status_carries_over",
			dupFrom:        posting.Triaged,
			twinStatus:     posting.Digested,
			listedDesc:     origDesc,
			carryOverSet:   true,
			carryOverRet:   true,
			wantCarryCalls: 1,
			wantStatus:     posting.Duplicate,
			wantDupOf:      empKey,
		},
		{
			name:           "non_digested_remembered_status_carryover_false_keeps_open",
			dupFrom:        posting.Triaged,
			twinStatus:     posting.Digested,
			listedDesc:     origDesc,
			carryOverSet:   true,
			carryOverRet:   false,
			wantCarryCalls: 1,
			wantStatus:     posting.Triaged,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			l := openLedger(t)
			reconcileOne(t, l, dcBoard, t0, jb)
			for _, ev := range []ledger.Event{
				{V: ledger.SchemaVersion, At: t0.Add(time.Minute), Key: jbKey, Status: tc.dupFrom, Reason: "prior status"},
				{
					V: ledger.SchemaVersion, At: t0.Add(2 * time.Minute), Key: jbKey, Status: posting.Duplicate,
					Annotations: map[string]string{
						DuplicateOfKey:   "greenhouse:acme:404",
						DuplicateFromKey: string(tc.dupFrom),
					},
					Reason: "duplicate of greenhouse:acme:404",
				},
				{V: ledger.SchemaVersion, At: t1, Key: empKey, Status: posting.Live, Posting: &emp},
				{V: ledger.SchemaVersion, At: t1.Add(time.Second), Key: empKey, Status: tc.twinStatus, Reason: "twin status"},
			} {
				if err := l.Append(ctx, ev); err != nil {
					t.Fatal(err)
				}
			}

			var carryCalls int
			var carryCopy, carrySurv posting.Key
			rc := NewReconciler(l)
			rc.WorkedOn(func(copyKey, _ posting.Key) bool { return copyKey == jbKey })
			rc.CanCarryOver(func(copyKey, _ posting.Key) bool { return copyKey == jbKey })
			if tc.carryOverSet {
				rc.CarryOver(func(copyKey, survKey posting.Key) bool {
					carryCalls++
					carryCopy, carrySurv = copyKey, survKey
					// Verify CarryOver runs BEFORE the ledger retargets jbKey.
					if cur := rec(t, l, jbKey); cur.Annotations[DuplicateOfKey] == string(empKey) {
						t.Errorf("CarryOver invoked after jbKey was already retargeted to %s", empKey)
					}
					return tc.carryOverRet
				})
			}

			listed := jb
			listed.Description = tc.listedDesc
			s, err := rc.Reconcile(ctx, dcBoard, []posting.Posting{listed}, reviveDay(2))
			if err != nil || s.Revived != 1 {
				t.Fatalf("Reconcile = %+v, err=%v; want Revived=1", s, err)
			}
			if carryCalls != tc.wantCarryCalls {
				t.Fatalf("CarryOver calls = %d, want %d", carryCalls, tc.wantCarryCalls)
			}
			if tc.wantCarryCalls > 0 && (carryCopy != jbKey || carrySurv != empKey) {
				t.Fatalf("CarryOver(%s, %s), want (%s, %s)", carryCopy, carrySurv, jbKey, empKey)
			}
			got := rec(t, l, jbKey)
			if got.Status != tc.wantStatus {
				t.Fatalf("jbKey status = %s, want %s (ann=%v)", got.Status, tc.wantStatus, got.Annotations)
			}
			if tc.wantDupOf != "" {
				wantDuplicate(t, l, jbKey, tc.wantDupOf)
			} else if got.Annotations[DuplicateOfKey] != "" {
				t.Fatalf("jbKey still has duplicate_of=%q", got.Annotations[DuplicateOfKey])
			}
		})
	}
}
