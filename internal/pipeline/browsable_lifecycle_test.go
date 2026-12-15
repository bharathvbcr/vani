package pipeline

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/bharathvbcr/Vani/internal/ledger"
	"github.com/bharathvbcr/Vani/internal/posting"
	"github.com/bharathvbcr/Vani/internal/sources"
)

var nonDigestedBrowsable = []posting.Status{
	posting.Triaged,
	posting.Unsure,
	posting.Scored,
	posting.Explained,
}

func browsableTestJD(tag string) string {
	return "We are seeking a Staff Distributed Systems Engineer to design, build, and operate fault-tolerant " +
		"storage pipelines, consensus services, and low-latency RPC gateways across multi-region clusters. " +
		"You will partner with infrastructure teams on capacity planning, observability, incident response, " +
		"and performance benchmarking for high-throughput production workloads. Requirements include deep " +
		"Go or Rust systems experience, distributed databases, and Linux networking fundamentals. " + tag
}

func openTestLedger(t *testing.T) ledger.Ledger {
	t.Helper()
	led, err := ledger.Open(filepath.Join(t.TempDir(), "ledger"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = led.Close() })
	return led
}

func seedTestRecord(t *testing.T, led ledger.Ledger, p posting.Posting, st posting.Status, at time.Time) {
	t.Helper()
	if err := led.Append(context.Background(), ledger.Event{
		V:           ledger.SchemaVersion,
		At:          at,
		Key:         p.Key,
		Status:      st,
		Posting:     &p,
		Annotations: map[string]string{DescHashKey: p.DescriptionHash()},
		Reason:      "seed " + string(st),
	}); err != nil {
		t.Fatal(err)
	}
}

// TestSurvivorPolicyProtectsAllBrowsableStatuses verifies that survivorPolicy
// applies WorkedOn, CanCarryOver, CarryOver, and blocksExactDemotion across
// every Browsable() status fail-closed.
func TestSurvivorPolicyProtectsAllBrowsableStatuses(t *testing.T) {
	jbKey := posting.Key("dc:dice:200")
	empKey := posting.Key("gh:acme:100")

	for _, st := range append(append([]posting.Status{}, nonDigestedBrowsable...), posting.Digested) {
		t.Run(string(st), func(t *testing.T) {
			rec := ledger.Record{Key: jbKey, Status: st, Posting: posting.Posting{Key: jbKey}}

			// Unworked browsable record: does not retain survivor, but blocksExactDemotion holds it open for handoff.
			unworked := survivorPolicy{}
			if unworked.jobBoardRetainsSurvivor(jbKey, st, "", empKey) {
				t.Fatalf("unworked %s should not retain survivor", st)
			}
			if !unworked.blocksExactDemotion(rec, empKey) {
				t.Fatalf("unworked %s should block exact demotion for handoff", st)
			}
			if demote, carried := unworked.canDemote(rec, empKey); !demote || carried {
				t.Fatalf("unworked %s canDemote = (%v,%v), want (true,false)", st, demote, carried)
			}

			// Worked-on non-carryover: retains survivor, blocks exact demotion, cannot demote.
			workedNoCarry := survivorPolicy{
				WorkedOn: func(c, s posting.Key) bool { return c == jbKey && s == empKey },
			}
			if !workedNoCarry.jobBoardRetainsSurvivor(jbKey, st, "", empKey) {
				t.Fatalf("worked-on %s without CarryOver must retain survivor", st)
			}
			if !workedNoCarry.blocksExactDemotion(rec, empKey) {
				t.Fatalf("worked-on %s must block exact demotion", st)
			}
			if demote, carried := workedNoCarry.canDemote(rec, empKey); demote || carried {
				t.Fatalf("worked-on %s without CarryOver canDemote = (%v,%v), want (false,false)", st, demote, carried)
			}

			// Worked-on with failing CarryOver: fails closed.
			workedFailCarry := survivorPolicy{
				WorkedOn:  func(c, s posting.Key) bool { return c == jbKey && s == empKey },
				CarryOver: func(c, s posting.Key) bool { return false },
			}
			if demote, carried := workedFailCarry.canDemote(rec, empKey); demote || carried {
				t.Fatalf("worked-on %s with CarryOver=false canDemote = (%v,%v), want (false,false)", st, demote, carried)
			}

			// Worked-on carryover-eligible: releases survivor for handoff, demotes with carriedOver=true.
			workedCarry := survivorPolicy{
				WorkedOn:     func(c, s posting.Key) bool { return c == jbKey && s == empKey },
				CanCarryOver: func(c, s posting.Key) bool { return c == jbKey && s == empKey },
				CarryOver:    func(c, s posting.Key) bool { return c == jbKey && s == empKey },
			}
			if workedCarry.jobBoardRetainsSurvivor(jbKey, st, "", empKey) {
				t.Fatalf("carryover-eligible %s should not retain survivor", st)
			}
			if !workedCarry.blocksExactDemotion(rec, empKey) {
				t.Fatalf("carryover-eligible %s should block exact demotion for handoff", st)
			}
			if demote, carried := workedCarry.canDemote(rec, empKey); !demote || !carried {
				t.Fatalf("carryover-eligible %s canDemote = (%v,%v), want (true,true)", st, demote, carried)
			}

			// Employer copy with WorkedOn: never carries over, fails closed.
			empRec := ledger.Record{Key: empKey, Status: st, Posting: posting.Posting{Key: empKey}}
			empWorked := survivorPolicy{
				WorkedOn:  func(c, s posting.Key) bool { return c == empKey },
				CarryOver: func(c, s posting.Key) bool { return true },
			}
			if demote, carried := empWorked.canDemote(empRec, "gh:acme:050"); demote || carried {
				t.Fatalf("worked-on employer %s canDemote = (%v,%v), want (false,false)", st, demote, carried)
			}
		})
	}
}

// TestBrowsableBoardCopyHandoffWaitingAndNoOscillation verifies that an
// unworked browsable job-board copy stays open during Reconcile when a Live
// employer twin arrives (same URL), enters waiting in AnnotateNearDuplicates
// with zero oscillation across consecutive runs, then folds cleanly with
// duplicate_from once the employer reaches Digested.
func TestBrowsableBoardCopyHandoffWaitingAndNoOscillation(t *testing.T) {
	ctx := context.Background()
	t0 := time.Date(2026, 12, 10, 9, 0, 0, 0, time.UTC)

	for _, st := range nonDigestedBrowsable {
		t.Run(string(st), func(t *testing.T) {
			led := openTestLedger(t)
			jd := browsableTestJD("handoff-" + string(st))
			sharedURL := "https://boards.greenhouse.io/acme/jobs/123456"

			jb := posting.Posting{
				Key: "dc:dice:200", ATS: posting.Dice, Company: "Acme",
				Title: "Staff Distributed Systems Engineer", Location: "Remote",
				URL: sharedURL, Description: jd,
			}
			emp := posting.Posting{
				Key: "gh:acme:123456", ATS: posting.Greenhouse, Company: "Acme",
				Title: "Staff Distributed Systems Engineer", Location: "Remote",
				URL: sharedURL, Description: jd,
			}
			seedTestRecord(t, led, jb, st, t0)

			// 1. Reconcile admits the employer posting as Live and holds the browsable job-board copy open.
			empBoard := sources.Board{ATS: posting.Greenhouse, Company: "Acme", Token: "acme"}
			recRep, err := Reconcile(ctx, led, empBoard, []posting.Posting{emp}, t0.Add(time.Hour))
			if err != nil {
				t.Fatal(err)
			}
			if recRep.New != 1 || recRep.Duplicate != 0 {
				t.Fatalf("Reconcile report = %+v, want New=1 Duplicate=0", recRep)
			}
			if got, _ := led.Get(emp.Key); got.Status != posting.Live {
				t.Fatalf("employer status = %s, want Live", got.Status)
			}
			if got, _ := led.Get(jb.Key); got.Status != st {
				t.Fatalf("job-board status = %s, want %s (held open for handoff)", got.Status, st)
			}

			// 2. AnnotateNearDuplicates puts the browsable copy in waiting state while employer is Live.
			nd1, err := AnnotateNearDuplicates(ctx, led, t0.Add(2*time.Hour), NearDupOptions{})
			if err != nil {
				t.Fatal(err)
			}
			if nd1.DigestedBoardWaiting != 1 || nd1.Duplicates != 0 {
				t.Fatalf("nd1 = %+v, want DigestedBoardWaiting=1 Duplicates=0", nd1)
			}
			if got, _ := led.Get(jb.Key); got.Status != st || got.Annotations[AnnDupCandidateOf] != string(emp.Key) {
				t.Fatalf("waiting copy = %+v, want status=%s candidate=%s", got, st, emp.Key)
			}

			// 3. Consecutive runs of Reconcile + RepairWrongWayFolds + AnnotateNearDuplicates produce zero writes.
			repaired, err := RepairWrongWayFolds(ctx, led, t0.Add(3*time.Hour), nil, nil, nil)
			if err != nil {
				t.Fatal(err)
			}
			if repaired != 0 {
				t.Fatalf("repaired = %d, want 0", repaired)
			}
			nd2, err := AnnotateNearDuplicates(ctx, led, t0.Add(3*time.Hour), NearDupOptions{})
			if err != nil {
				t.Fatal(err)
			}
			if nd2.Written != 0 || nd2.DigestedBoardWaiting != 1 || nd2.Duplicates != 0 {
				t.Fatalf("second run nd2 = %+v, want Written=0 DigestedBoardWaiting=1 Duplicates=0", nd2)
			}

			// 4. Employer reaches Digested -> AnnotateNearDuplicates folds the browsable copy with duplicate_from.
			if err := led.Append(ctx, ledger.Event{
				V: ledger.SchemaVersion, At: t0.Add(4 * time.Hour), Key: emp.Key,
				Status: posting.Digested, Reason: "digested",
			}); err != nil {
				t.Fatal(err)
			}
			nd3, err := AnnotateNearDuplicates(ctx, led, t0.Add(5*time.Hour), NearDupOptions{})
			if err != nil {
				t.Fatal(err)
			}
			if nd3.DigestedBoardDuplicates != 1 || nd3.Duplicates != 1 || nd3.DigestedBoardWaiting != 0 {
				t.Fatalf("nd3 = %+v, want DigestedBoardDuplicates=1 Duplicates=1 DigestedBoardWaiting=0", nd3)
			}
			gotJB, _ := led.Get(jb.Key)
			if gotJB.Status != posting.Duplicate || gotJB.Annotations[DuplicateOfKey] != string(emp.Key) || gotJB.Annotations[DuplicateFromKey] != string(st) {
				t.Fatalf("folded copy = status=%s dup_of=%q dup_from=%q, want Duplicate of %s from %s",
					gotJB.Status, gotJB.Annotations[DuplicateOfKey], gotJB.Annotations[DuplicateFromKey], emp.Key, st)
			}

			// 5. Post-fold run writes nothing.
			nd4, err := AnnotateNearDuplicates(ctx, led, t0.Add(6*time.Hour), NearDupOptions{})
			if err != nil {
				t.Fatal(err)
			}
			if nd4.Written != 0 {
				t.Fatalf("post-fold nd4.Written = %d, want 0", nd4.Written)
			}
		})
	}
}

// TestBrowsableURLClaimResolvesEmployerBesideWaitingCopy verifies that urlClaim
// resolves a third posting sharing the same URL to the open employer record
// when an unworked browsable job-board copy is waiting for handoff.
func TestBrowsableURLClaimResolvesEmployerBesideWaitingCopy(t *testing.T) {
	ctx := context.Background()
	t0 := time.Date(2026, 12, 10, 9, 0, 0, 0, time.UTC)
	led := openTestLedger(t)
	sharedURL := "https://boards.greenhouse.io/acme/jobs/777888"
	jd := browsableTestJD("urlclaim")

	jb := posting.Posting{
		Key: "dc:dice:777", ATS: posting.Dice, Company: "Acme",
		Title: "Staff Distributed Systems Engineer", Location: "Remote",
		URL: sharedURL, Description: jd,
	}
	emp := posting.Posting{
		Key: "gh:acme:777888", ATS: posting.Greenhouse, Company: "Acme",
		Title: "Staff Distributed Systems Engineer", Location: "Remote",
		URL: sharedURL, Description: jd,
	}
	third := posting.Posting{
		Key: "hm:himalayas:777", ATS: posting.Himalayas, Company: "Acme",
		Title: "Staff Distributed Systems Engineer", Location: "Remote",
		URL: sharedURL, Description: jd,
	}
	seedTestRecord(t, led, jb, posting.Explained, t0)
	seedTestRecord(t, led, emp, posting.Live, t0.Add(time.Hour))

	hmBoard := sources.Board{ATS: posting.Himalayas, Company: "Himalayas", Token: "himalayas"}
	rep, err := Reconcile(ctx, led, hmBoard, []posting.Posting{third}, t0.Add(2*time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if rep.Duplicate != 1 {
		t.Fatalf("Reconcile report = %+v, want Duplicate=1", rep)
	}
	got, _ := led.Get(third.Key)
	if got.Status != posting.Duplicate || got.Annotations[DuplicateOfKey] != string(emp.Key) {
		t.Fatalf("third copy = status=%s dup_of=%q, want Duplicate of %s", got.Status, got.Annotations[DuplicateOfKey], emp.Key)
	}
}

// TestBrowsableDuplicateFromRevival verifies that a folded browsable copy
// revives to its remembered status when its Digested survivor is dropped or dies.
func TestBrowsableDuplicateFromRevival(t *testing.T) {
	ctx := context.Background()
	t0 := time.Date(2026, 12, 10, 9, 0, 0, 0, time.UTC)

	for _, st := range nonDigestedBrowsable {
		for _, deathStatus := range []posting.Status{posting.Dropped, posting.Dead} {
			t.Run(string(st)+"_survivor_"+string(deathStatus), func(t *testing.T) {
				led := openTestLedger(t)
				jd := browsableTestJD("revive-" + string(st) + "-" + string(deathStatus))
				emp := posting.Posting{
					Key: "gh:acme:100", ATS: posting.Greenhouse, Company: "Acme",
					Title: "Staff Distributed Systems Engineer", Location: "Remote", Description: jd,
				}
				jb := posting.Posting{
					Key: "dc:dice:200", ATS: posting.Dice, Company: "Acme",
					Title: "Staff Distributed Systems Engineer", Location: "Remote", Description: jd,
				}
				seedTestRecord(t, led, emp, posting.Digested, t0)
				seedTestRecord(t, led, jb, st, t0.Add(time.Minute))

				nd, err := AnnotateNearDuplicates(ctx, led, t0.Add(time.Hour), NearDupOptions{})
				if err != nil {
					t.Fatal(err)
				}
				if nd.Duplicates != 1 {
					t.Fatalf("nd = %+v, want Duplicates=1", nd)
				}
				folded, _ := led.Get(jb.Key)
				if folded.Annotations[DuplicateFromKey] != string(st) {
					t.Fatalf("duplicate_from = %q, want %q", folded.Annotations[DuplicateFromKey], st)
				}

				// Survivor dies or is dropped.
				if err := led.Append(ctx, ledger.Event{
					V: ledger.SchemaVersion, At: t0.Add(2 * time.Hour), Key: emp.Key,
					Status: deathStatus, Reason: "test " + string(deathStatus),
				}); err != nil {
					t.Fatal(err)
				}

				// Reconcile sees jb still listed -> revives to remembered status st.
				jbBoard := sources.Board{ATS: posting.Dice, Company: "Dice", Token: "dice"}
				recRep, err := Reconcile(ctx, led, jbBoard, []posting.Posting{jb}, t0.Add(3*time.Hour))
				if err != nil {
					t.Fatal(err)
				}
				if recRep.Revived != 1 {
					t.Fatalf("Reconcile report = %+v, want Revived=1", recRep)
				}
				revived, _ := led.Get(jb.Key)
				if revived.Status != st {
					t.Fatalf("revived status = %s, want %s", revived.Status, st)
				}
				if revived.Annotations[DuplicateFromKey] != "" || revived.Annotations[DuplicateOfKey] != "" {
					t.Fatalf("revived annotations not cleared: dup_from=%q dup_of=%q",
						revived.Annotations[DuplicateFromKey], revived.Annotations[DuplicateOfKey])
				}
			})
		}
	}
}

// TestBrowsableDecideOrderPreservesLivePriority verifies that Live postings
// remain subjOpen and are decided first (keeping primary similarity budget
// priority), followed by browsable job-board postings and browsable employer
// postings.
func TestBrowsableDecideOrderPreservesLivePriority(t *testing.T) {
	t0 := time.Date(2026, 12, 10, 9, 0, 0, 0, time.UTC)
	recs := []*dupRec{
		{rec: ledger.Record{Key: "gh:acme:1", Status: posting.Explained, FirstSeen: t0.Add(4 * time.Hour)}, tier: tierEmployer, subj: subjectOf(posting.Explained, tierEmployer)},
		{rec: ledger.Record{Key: "dc:dice:1", Status: posting.Unsure, FirstSeen: t0.Add(3 * time.Hour)}, tier: tierJobBoard, subj: subjectOf(posting.Unsure, tierJobBoard)},
		{rec: ledger.Record{Key: "gh:acme:2", Status: posting.Live, FirstSeen: t0.Add(1 * time.Hour)}, tier: tierEmployer, subj: subjectOf(posting.Live, tierEmployer)},
		{rec: ledger.Record{Key: "dc:dice:2", Status: posting.Live, FirstSeen: t0.Add(2 * time.Hour)}, tier: tierJobBoard, subj: subjectOf(posting.Live, tierJobBoard)},
		{rec: ledger.Record{Key: "dc:dice:3", Status: posting.Digested, FirstSeen: t0.Add(5 * time.Hour)}, tier: tierJobBoard, subj: subjectOf(posting.Digested, tierJobBoard)},
	}
	order := decideOrder(recs)
	gotKeys := make([]string, len(order))
	for i, idx := range order {
		gotKeys[i] = string(recs[idx].rec.Key)
	}
	want := []string{"dc:dice:2", "gh:acme:2", "dc:dice:3", "dc:dice:1", "gh:acme:1"}
	if strings.Join(gotKeys, ",") != strings.Join(want, ",") {
		t.Fatalf("decideOrder = %v, want %v", gotKeys, want)
	}
}
