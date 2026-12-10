package pipeline

import (
	"testing"
	"time"

	"github.com/bharathvbcr/Vani/internal/ledger"
	"github.com/bharathvbcr/Vani/internal/posting"
	"github.com/bharathvbcr/Vani/internal/sources"
)

func TestAdvanceableSkipsHeld(t *testing.T) {
	for _, tc := range []struct {
		st   posting.Status
		want bool
	}{
		{posting.Live, true},
		{posting.Triaged, true},
		{posting.Unsure, true},
		{posting.Scored, true},
		{posting.Held, false},
		{posting.Explained, false},
		{posting.Digested, false},
		{posting.Dead, false},
		{posting.Dropped, false},
		{posting.Duplicate, false},
	} {
		if got := Advanceable(ledger.Record{Status: tc.st}); got != tc.want {
			t.Errorf("Advanceable(%s) = %v, want %v", tc.st, got, tc.want)
		}
	}
}

// Reappearing after being Held restores held_from for every active status,
// preserves triage/scoring annotations, and clears miss and hold marks.
func TestHeldRestoresPreHoldStatusOnReSighting(t *testing.T) {
	for _, orig := range []posting.Status{posting.Live, posting.Triaged, posting.Unsure, posting.Scored, posting.Explained, posting.Digested} {
		t.Run(string(orig), func(t *testing.T) {
			l := openLedger(t)
			a := ghPost(t, "1", "a")
			if _, err := Reconcile(ctx, l, board, []posting.Posting{a}, t0); err != nil {
				t.Fatal(err)
			}
			if orig != posting.Live {
				if err := l.Append(ctx, ledger.Event{
					V: ledger.SchemaVersion, At: t0.Add(time.Minute), Key: a.Key, Status: orig,
					Annotations: map[string]string{"triage.role_fit": "strong_fit", "rank": "92"},
					Reason:      "setup",
				}); err != nil {
					t.Fatal(err)
				}
			}
			// Absent once -> Held with held_from=orig.
			if _, err := Reconcile(ctx, l, board, nil, t0.Add(time.Hour)); err != nil {
				t.Fatal(err)
			}
			r := rec(t, l, a.Key)
			if r.Status != posting.Held || r.Annotations[HeldFromKey] != string(orig) || r.MissedRuns != 1 {
				t.Fatalf("after miss: %+v", r)
			}
			// Reappears -> restored to orig, annotations preserved, hold/miss marks cleared.
			s, err := Reconcile(ctx, l, board, []posting.Posting{a}, t0.Add(2*time.Hour))
			if err != nil {
				t.Fatal(err)
			}
			r = rec(t, l, a.Key)
			if s.Reappeared != 1 || r.Status != orig || r.MissedRuns != 0 {
				t.Fatalf("after reappear: summary=%+v rec=%+v", s, r)
			}
			if r.Annotations[HeldFromKey] != "" || r.Annotations[HeldReasonKey] != "" || r.Annotations[MissedSinceKey] != "" {
				t.Fatalf("hold/miss annotations not cleared: %v", r.Annotations)
			}
			if orig != posting.Live && (r.Annotations["triage.role_fit"] != "strong_fit" || r.Annotations["rank"] != "92") {
				t.Fatalf("prior triage/score annotations lost: %v", r.Annotations)
			}
		})
	}
}

// Multiple consecutive holds (e.g. stale hold followed by mass absence misses)
// must never overwrite held_from with "held", and eventual death must record
// DiedFromKey as the original pre-hold status.
func TestHeldPreservesOriginalStatusAcrossRepeatedHoldsAndDeath(t *testing.T) {
	l := openLedger(t)
	a := ghPost(t, "1", "a")
	b := ghPost(t, "2", "b")
	if _, err := Reconcile(ctx, l, board, []posting.Posting{a, b}, t0); err != nil {
		t.Fatal(err)
	}
	if err := l.Append(ctx, ledger.Event{V: ledger.SchemaVersion, At: t0.Add(time.Minute), Key: a.Key, Status: posting.Explained}); err != nil {
		t.Fatal(err)
	}
	// First held by stale board sweep.
	sh, err := HoldStaleBoards(ctx, l, []string{board.KeyPrefix()}, t0.Add(40*time.Hour))
	if err != nil || sh.Held != 2 || sh.Boards != 1 {
		t.Fatalf("stale hold: %+v %v", sh, err)
	}
	if r := rec(t, l, a.Key); r.Status != posting.Held || r.Annotations[HeldFromKey] != string(posting.Explained) || r.Annotations[HeldReasonKey] != StaleBoardHoldReason {
		t.Fatalf("after stale hold: %+v", r)
	}
	// Idempotency: a second stale hold sweep emits 0 events.
	sh2, err := HoldStaleBoards(ctx, l, []string{board.KeyPrefix()}, t0.Add(64*time.Hour))
	if err != nil || sh2.Held != 0 || sh2.Boards != 0 {
		t.Fatalf("second stale hold should be idempotent: %+v %v", sh2, err)
	}
	// Board recovers listing only b; a is absent -> stays Held with held_from STILL "explained" (not "held").
	if _, err := Reconcile(ctx, l, board, []posting.Posting{b}, t0.Add(72*time.Hour)); err != nil {
		t.Fatal(err)
	}
	if rb := rec(t, l, b.Key); rb.Status != posting.Live || rb.Annotations[HeldFromKey] != "" || rb.Annotations[HeldReasonKey] != "" {
		t.Fatalf("b should be restored to Live: %+v", rb)
	}
	if ra := rec(t, l, a.Key); ra.Status != posting.Held || ra.Annotations[HeldFromKey] != string(posting.Explained) || ra.MissedRuns != 1 {
		t.Fatalf("a lost original held_from on subsequent miss: %+v", ra)
	}
	// Second miss past OrdinaryHold -> Dead with died_from="explained" and held_from cleared.
	if _, err := Reconcile(ctx, l, board, []posting.Posting{b}, t0.Add(96*time.Hour)); err != nil {
		t.Fatal(err)
	}
	ra := rec(t, l, a.Key)
	if ra.Status != posting.Dead || ra.Annotations[DiedFromKey] != string(posting.Explained) || ra.Annotations[HeldFromKey] != "" {
		t.Fatalf("a after death: %+v", ra)
	}
}

func TestHoldStaleBoardsRejectsInvalidPrefixesAndFutureSkew(t *testing.T) {
	l := openLedger(t)
	a := ghPost(t, "1", "a")
	if _, err := Reconcile(ctx, l, board, []posting.Posting{a}, t0); err != nil {
		t.Fatal(err)
	}
	// Invalid/broad prefixes must match nothing.
	sh, err := HoldStaleBoards(ctx, l, []string{"", "gh:", "x:foo:", "bad"}, t0.Add(48*time.Hour))
	if err != nil || sh.Held != 0 {
		t.Fatalf("invalid prefixes held records: %+v %v", sh, err)
	}
	// Clock set back before FirstSeen (> MaxStampAhead): skip record.
	sh, err = HoldStaleBoards(ctx, l, []string{board.KeyPrefix()}, t0.Add(-2*time.Hour))
	if err != nil || sh.Held != 0 {
		t.Fatalf("clock-skewed sweep held future record: %+v %v", sh, err)
	}
}

func TestExpirePartialIngestsTTLRefreshWatchedAndClockSkew(t *testing.T) {
	l := openLedger(t)
	unwatchedBoard := sources.Board{ATS: posting.Page, Token: "indeed", Company: "Indeed"}
	watchedBoard := sources.Board{ATS: posting.Page, Token: "chroma", Company: "Chroma"}
	watched := WatchedBy([]sources.Board{watchedBoard})

	kOld, _ := posting.PageKey("indeed", "https://indeed.example/job/old")
	kRefreshed, _ := posting.PageKey("indeed", "https://indeed.example/job/refreshed")
	kWatched, _ := posting.PageKey("chroma", "https://chroma.example/job/1")
	pOld := posting.Posting{Key: kOld, ATS: posting.Page, Company: "Indeed", Title: "Old Partial", Description: "Old partial body.", SeenAt: t0}
	pRef := posting.Posting{Key: kRefreshed, ATS: posting.Page, Company: "Indeed", Title: "Refreshed Partial", Description: "Refreshed partial body.", SeenAt: t0}
	pWatched := posting.Posting{Key: kWatched, ATS: posting.Page, Company: "Chroma", Title: "Watched Page", Description: "Watched page body.", SeenAt: t0}

	rc := NewReconciler(l)
	if _, err := rc.ReconcilePartial(ctx, unwatchedBoard, []posting.Posting{pOld, pRef}, t0); err != nil {
		t.Fatal(err)
	}
	if _, err := rc.Reconcile(ctx, watchedBoard, []posting.Posting{pWatched}, t0); err != nil {
		t.Fatal(err)
	}
	// Advance pOld to Digested so we verify DiedFromKey preserves Digested.
	if err := l.Append(ctx, ledger.Event{V: ledger.SchemaVersion, At: t0.Add(time.Hour), Key: kOld, Status: posting.Digested}); err != nil {
		t.Fatal(err)
	}
	// Re-ingest pRef at day 15 -> refreshes LastSightedKey.
	day15 := t0.Add(15 * 24 * time.Hour)
	pRef2 := pRef
	pRef2.SeenAt = day15
	if _, err := rc.ReconcilePartial(ctx, unwatchedBoard, []posting.Posting{pRef2}, day15); err != nil {
		t.Fatal(err)
	}

	// Non-positive TTL expires nothing.
	if rep, err := ExpirePartialIngests(ctx, l, watched, 0, t0.Add(30*24*time.Hour)); err != nil || rep.Expired != 0 {
		t.Fatalf("zero ttl: %+v %v", rep, err)
	}

	// At day 22 (> 21d DefaultPartialTTL): pOld expires to Dead (BodyEvicted), pRef stays Live, pWatched stays Live.
	day22 := t0.Add(22 * 24 * time.Hour)
	rep, err := ExpirePartialIngests(ctx, l, watched, DefaultPartialTTL, day22)
	if err != nil || rep.Expired != 1 || rep.ClockBehind {
		t.Fatalf("day 22 expiry: %+v %v", rep, err)
	}
	// Check via All() that pOld's body was evicted!
	byKey := map[posting.Key]ledger.Record{}
	for _, r := range l.All() {
		byKey[r.Key] = r
	}
	if r := byKey[kOld]; r.Status != posting.Dead || !r.BodyEvicted || r.Annotations[DiedFromKey] != string(posting.Digested) {
		t.Fatalf("pOld after TTL expiry: %+v", r)
	}
	if r := byKey[kRefreshed]; r.Status != posting.Live {
		t.Fatalf("pRef should not expire (re-sighted at day 15): %+v", r)
	}
	if r := byKey[kWatched]; r.Status != posting.Live {
		t.Fatalf("pWatched on watched pg board should not expire: %+v", r)
	}

	// Clock-skew safety: if ClockQuorum records have LastEvent ahead of now within ClockWindow, freeze!
	for i := 0; i < ClockQuorum; i++ {
		k := posting.Key("gh:acme:future-" + string(rune('a'+i)))
		if err := l.Append(ctx, ledger.Event{
			V: ledger.SchemaVersion, At: day22.Add(24 * time.Hour), Key: k, Status: posting.Live,
			Posting: &posting.Posting{Key: k, ATS: posting.Greenhouse, Company: "Acme", Title: "Future", Description: "body"},
		}); err != nil {
			t.Fatal(err)
		}
	}
	// Even with a tiny 1-hour TTL, clock-behind quorum freezes expiration.
	skewRep, err := ExpirePartialIngests(ctx, l, watched, time.Hour, day22)
	if err != nil || !skewRep.ClockBehind || skewRep.Expired != 0 {
		t.Fatalf("clock-behind sweep should freeze: %+v %v", skewRep, err)
	}

	// Re-ingesting expired pOld revives it to Digested!
	day25 := t0.Add(25 * 24 * time.Hour)
	pOld.SeenAt = day25
	if _, err := rc.ReconcilePartial(ctx, unwatchedBoard, []posting.Posting{pOld}, day25); err != nil {
		t.Fatal(err)
	}
	if r := rec(t, l, kOld); r.Status != posting.Digested {
		t.Fatalf("re-ingested pOld should revive to Digested: %+v", r)
	}
}
