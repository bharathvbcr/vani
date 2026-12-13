package pipeline

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/bharathvbcr/Vani/internal/ledger"
	"github.com/bharathvbcr/Vani/internal/posting"
	"github.com/bharathvbcr/Vani/internal/sources"
)

type sweepCountingLedger struct {
	ledger.Ledger
	appends      int
	batchAppends int
	batchEvents  int
}

func (c *sweepCountingLedger) Append(ctx context.Context, e ledger.Event) error {
	c.appends++
	return c.Ledger.Append(ctx, e)
}

func (c *sweepCountingLedger) AppendBatch(ctx context.Context, evs []ledger.Event) error {
	c.batchAppends++
	c.batchEvents += len(evs)
	return c.Ledger.AppendBatch(ctx, evs)
}

func seedOpen(t *testing.T, l ledger.Ledger, p posting.Posting, st posting.Status, at time.Time) {
	t.Helper()
	if err := l.Append(ctx, ledger.Event{
		V:           ledger.SchemaVersion,
		At:          at,
		SeenAt:      at,
		Key:         p.Key,
		Status:      st,
		Posting:     &p,
		Annotations: map[string]string{DescHashKey: p.DescriptionHash()},
		Reason:      "seed",
	}); err != nil {
		t.Fatal(err)
	}
}

func sweepDiceJob(t *testing.T, id, title, loc, url string) posting.Posting {
	t.Helper()
	k, err := posting.DiceKey("dice", id)
	if err != nil {
		t.Fatal(err)
	}
	if url == "" {
		url = roleLink("www.dice.com", id, title, loc)
	}
	return posting.Posting{Key: k, ATS: posting.Dice, Company: "Acme", Title: title, Location: loc, URL: url, Description: "d"}
}

func TestConvergeExactIdentities_PreExistingSplitLedgerAndIdempotency(t *testing.T) {
	const sharedURL = "https://boards.greenhouse.io/acme/jobs/100"
	l := openLedger(t)
	emp := ghJob(t, "100", "Staff Engineer", "Remote", sharedURL)
	jb := sweepDiceJob(t, "200", "Staff Engineer", "Remote", sharedURL)

	// Pre-existing split ledger where both are already Live.
	seedOpen(t, l, jb, posting.Live, t0)
	seedOpen(t, l, emp, posting.Live, t0.Add(time.Hour))

	cl := &sweepCountingLedger{Ledger: l}
	rep, err := ConvergeExactIdentities(ctx, cl, t0.Add(2*time.Hour), nil, nil)
	if err != nil {
		t.Fatalf("ConvergeExactIdentities: %v", err)
	}
	if rep.Demoted != 1 || rep.Reparented != 0 || rep.Written != 1 {
		t.Fatalf("report = %+v, want Demoted=1 Reparented=0 Written=1", rep)
	}
	wantLive(t, l, emp.Key)
	wantDuplicate(t, l, jb.Key, emp.Key)

	// Second pass is idempotent and writes zero events.
	beforeAppends, beforeBatches := cl.appends, cl.batchAppends
	rep2, err := ConvergeExactIdentities(ctx, cl, t0.Add(3*time.Hour), nil, nil)
	if err != nil {
		t.Fatalf("second ConvergeExactIdentities: %v", err)
	}
	if rep2 != (ExactIdentitySweepReport{}) {
		t.Fatalf("second report = %+v, want zero", rep2)
	}
	if cl.appends != beforeAppends || cl.batchAppends != beforeBatches {
		t.Fatalf("second pass wrote events: appends=%d->%d batches=%d->%d", beforeAppends, cl.appends, beforeBatches, cl.batchAppends)
	}
}

func TestConvergeExactIdentities_URLTwinningAndAmbiguity(t *testing.T) {
	const canonical = "https://boards.greenhouse.io/acme/jobs/4012345"

	t.Run("multi-way url group converges onto employer survivor", func(t *testing.T) {
		l := openLedger(t)
		jb1 := sweepDiceJob(t, "d1", "Platform Lead", "Berlin", canonical+"?utm_source=dice")
		jb2Key := boardKey(t, "hm", "h1")
		jb2 := posting.Posting{
			Key: jb2Key, ATS: posting.Himalayas, Company: "Acme", Title: "Staff Eng", Location: "US",
			URL: "https://himalayas.app/jobs/h1", ApplyURL: "http://job-boards.greenhouse.io/acme/jobs/4012345/#apply", Description: "d",
		}
		emp := ghJob(t, "4012345", "Staff Engineer", "Remote", canonical)

		seedOpen(t, l, jb1, posting.Live, t0)
		seedOpen(t, l, jb2, posting.Live, t0.Add(time.Minute))
		seedOpen(t, l, emp, posting.Live, t0.Add(time.Hour))

		rep, err := ConvergeExactIdentities(ctx, l, t0.Add(2*time.Hour), nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		if rep.Demoted != 2 || rep.Reparented != 0 || rep.Written != 2 {
			t.Fatalf("report = %+v, want Demoted=2 Reparented=0 Written=2", rep)
		}
		wantLive(t, l, emp.Key)
		wantDuplicate(t, l, jb1.Key, emp.Key)
		wantDuplicate(t, l, jb2.Key, emp.Key)
	})

	t.Run("ambiguous url shared by two same-ATS records does not collapse", func(t *testing.T) {
		l := openLedger(t)
		a := ghJob(t, "1", "Staff Engineer", "Remote", canonical)
		b := ghJob(t, "2", "Staff Designer", "Remote", canonical)
		c := lvJob(t, "a1", "Platform Lead", "Berlin", canonical+"?utm_source=x")
		seedOpen(t, l, a, posting.Live, t0)
		seedOpen(t, l, b, posting.Live, t0)
		seedOpen(t, l, c, posting.Live, t0.Add(time.Hour))

		cl := &sweepCountingLedger{Ledger: l}
		rep, err := ConvergeExactIdentities(ctx, cl, t0.Add(2*time.Hour), nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		if rep != (ExactIdentitySweepReport{}) || cl.appends != 0 || cl.batchAppends != 0 {
			t.Fatalf("ambiguous url wrote events: rep=%+v appends=%d batches=%d", rep, cl.appends, cl.batchAppends)
		}
		wantLive(t, l, a.Key, b.Key, c.Key)
	})

	t.Run("conflicting URL and ApplyURL pointing to two distinct ATS records does not bridge them", func(t *testing.T) {
		l := openLedger(t)
		const u1 = "https://boards.greenhouse.io/acme/jobs/111111"
		const u2 = "https://boards.greenhouse.io/acme/jobs/222222"
		a := ghJob(t, "111111", "Engineer A", "Remote", u1)
		b := ghJob(t, "222222", "Engineer B", "Remote", u2)
		bridge := sweepDiceJob(t, "d1", "Confused Role", "Remote", u1)
		bridge.ApplyURL = u2
		seedOpen(t, l, a, posting.Live, t0)
		seedOpen(t, l, b, posting.Live, t0)
		seedOpen(t, l, bridge, posting.Live, t0.Add(time.Hour))

		rep, err := ConvergeExactIdentities(ctx, l, t0.Add(2*time.Hour), nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		if rep != (ExactIdentitySweepReport{}) {
			t.Fatalf("conflicting dual-URL record bridged records: rep=%+v", rep)
		}
		wantLive(t, l, a.Key, b.Key, bridge.Key)
	})
}

func TestConvergeExactIdentities_CrossATSRequisition(t *testing.T) {
	t.Run("same tuple and requisition across ATSes keeps earliest FirstSeen", func(t *testing.T) {
		l := openLedger(t)
		gh := ghJob(t, "1", "Staff Engineer", "Remote", "")
		lv := lvJob(t, "a1", "Staff Engineer", "Remote", "")
		seedOpen(t, l, lv, posting.Live, t0)
		seedOpen(t, l, gh, posting.Live, t0.Add(time.Hour))

		rep, err := ConvergeExactIdentities(ctx, l, t0.Add(2*time.Hour), nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		if rep.Demoted != 1 || rep.Written != 1 {
			t.Fatalf("report = %+v", rep)
		}
		wantLive(t, l, lv.Key)
		wantDuplicate(t, l, gh.Key, lv.Key)
	})

	t.Run("equal FirstSeen breaks tie deterministically by key", func(t *testing.T) {
		l := openLedger(t)
		gh := ghJob(t, "1", "Staff Engineer", "Remote", "")
		lv := lvJob(t, "a1", "Staff Engineer", "Remote", "")
		seedOpen(t, l, lv, posting.Live, t0)
		seedOpen(t, l, gh, posting.Live, t0)

		rep, err := ConvergeExactIdentities(ctx, l, t0.Add(time.Hour), nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		if rep.Demoted != 1 {
			t.Fatalf("report = %+v", rep)
		}
		// "gh:acme:1" < "lv:acmelv:a1"
		wantLive(t, l, gh.Key)
		wantDuplicate(t, l, lv.Key, gh.Key)
	})

	t.Run("employer beats earlier job-board on cross-ATS requisition", func(t *testing.T) {
		l := openLedger(t)
		jb := sweepDiceJob(t, "d1", "Staff Engineer", "Remote", "")
		emp := ghJob(t, "1", "Staff Engineer", "Remote", "")
		seedOpen(t, l, jb, posting.Live, t0)
		seedOpen(t, l, emp, posting.Live, t0.Add(time.Hour))

		rep, err := ConvergeExactIdentities(ctx, l, t0.Add(2*time.Hour), nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		if rep.Demoted != 1 {
			t.Fatalf("report = %+v", rep)
		}
		wantLive(t, l, emp.Key)
		wantDuplicate(t, l, jb.Key, emp.Key)
	})

	t.Run("same tuple without shared requisition stays separate", func(t *testing.T) {
		l := openLedger(t)
		gh := ghBare(t, "1", "Staff Engineer", "Remote")
		lv := lvBare(t, "a1", "Staff Engineer", "Remote")
		seedOpen(t, l, gh, posting.Live, t0)
		seedOpen(t, l, lv, posting.Live, t0.Add(time.Hour))

		rep, err := ConvergeExactIdentities(ctx, l, t0.Add(2*time.Hour), nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		if rep != (ExactIdentitySweepReport{}) {
			t.Fatalf("report = %+v, want zero", rep)
		}
		wantLive(t, l, gh.Key, lv.Key)
	})

	t.Run("same ATS with shared requisition stays separate", func(t *testing.T) {
		l := openLedger(t)
		a := ghJob(t, "1", "Staff Engineer", "Remote", "")
		b := ghJob(t, "2", "Staff Engineer", "Remote", "")
		seedOpen(t, l, a, posting.Live, t0)
		seedOpen(t, l, b, posting.Live, t0.Add(time.Hour))

		rep, err := ConvergeExactIdentities(ctx, l, t0.Add(2*time.Hour), nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		if rep != (ExactIdentitySweepReport{}) {
			t.Fatalf("report = %+v, want zero", rep)
		}
		wantLive(t, l, a.Key, b.Key)
	})
}

func TestConvergeExactIdentities_WeakKey(t *testing.T) {
	t.Run("weak employer page folds onto employer ATS even when seen earlier", func(t *testing.T) {
		l := openLedger(t)
		const u = "https://acme.example/careers/jobs/12345"
		pgKey, err := posting.PageKey("acme", u)
		if err != nil {
			t.Fatal(err)
		}
		pg := posting.Posting{Key: pgKey, ATS: posting.Page, Company: "Acme", Title: "Staff Engineer", Location: "Remote", URL: u, Description: "d"}
		gh := ghJob(t, "12345", "Staff Engineer", "Remote", u)
		seedOpen(t, l, pg, posting.Live, t0)
		seedOpen(t, l, gh, posting.Live, t0.Add(time.Hour))

		rep, err := ConvergeExactIdentities(ctx, l, t0.Add(2*time.Hour), nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		if rep.Demoted != 1 {
			t.Fatalf("report = %+v", rep)
		}
		wantLive(t, l, gh.Key)
		wantDuplicate(t, l, pg.Key, gh.Key)
	})

	t.Run("weak employer page beats unprotected Live job-board copy", func(t *testing.T) {
		l := openLedger(t)
		const u = "https://acme.example/careers/jobs/12345"
		pgKey, err := posting.PageKey("acme", u)
		if err != nil {
			t.Fatal(err)
		}
		pg := posting.Posting{Key: pgKey, ATS: posting.Page, Company: "Acme", Title: "Staff Engineer", Location: "Remote", URL: u, Description: "d"}
		jb := sweepDiceJob(t, "d1", "Staff Engineer", "Remote", u)
		seedOpen(t, l, jb, posting.Live, t0)
		seedOpen(t, l, pg, posting.Live, t0.Add(time.Hour))

		rep, err := ConvergeExactIdentities(ctx, l, t0.Add(2*time.Hour), nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		if rep.Demoted != 1 {
			t.Fatalf("report = %+v", rep)
		}
		wantLive(t, l, pg.Key)
		wantDuplicate(t, l, jb.Key, pg.Key)
	})

	t.Run("weak key sharing only tuple without URL or reqID stays open", func(t *testing.T) {
		l := openLedger(t)
		pgKey, err := posting.PageKey("acme", "https://acme.example/careers/eng")
		if err != nil {
			t.Fatal(err)
		}
		pg := posting.Posting{Key: pgKey, ATS: posting.Page, Company: "Acme", Title: "Staff Engineer", Location: "Remote", URL: "https://acme.example/careers/eng", Description: "d"}
		gh := ghBare(t, "1", "Staff Engineer", "Remote")
		seedOpen(t, l, pg, posting.Live, t0)
		seedOpen(t, l, gh, posting.Live, t0.Add(time.Hour))

		rep, err := ConvergeExactIdentities(ctx, l, t0.Add(2*time.Hour), nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		if rep != (ExactIdentitySweepReport{}) {
			t.Fatalf("report = %+v, want zero", rep)
		}
		wantLive(t, l, pg.Key, gh.Key)
	})

	t.Run("weak key sharing tuple and requisition ID folds onto ATS", func(t *testing.T) {
		l := openLedger(t)
		req := roleReq("Staff Engineer", "Remote")
		pgKey, err := posting.PageKey("acme", "https://acme.example/careers?req_id="+req)
		if err != nil {
			t.Fatal(err)
		}
		pg := posting.Posting{Key: pgKey, ATS: posting.Page, Company: "Acme", Title: "Staff Engineer", Location: "Remote", URL: "https://acme.example/careers?req_id=" + req, Description: "d"}
		gh := ghJob(t, "1", "Staff Engineer", "Remote", "")
		seedOpen(t, l, pg, posting.Live, t0)
		seedOpen(t, l, gh, posting.Live, t0.Add(time.Hour))

		rep, err := ConvergeExactIdentities(ctx, l, t0.Add(2*time.Hour), nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		if rep.Demoted != 1 {
			t.Fatalf("report = %+v", rep)
		}
		wantLive(t, l, gh.Key)
		wantDuplicate(t, l, pg.Key, gh.Key)
	})
}

func TestConvergeExactIdentities_ReparentsDuplicateChildrenInSameBatch(t *testing.T) {
	const sharedURL = "https://boards.greenhouse.io/acme/jobs/4012345"
	l := openLedger(t)
	jb := sweepDiceJob(t, "d1", "Staff Engineer", "Remote", sharedURL)
	emp := ghJob(t, "4012345", "Staff Engineer", "Remote", sharedURL)

	seedOpen(t, l, jb, posting.Live, t0)
	seedOpen(t, l, emp, posting.Live, t0.Add(time.Hour))

	// Direct Duplicate child of jb.
	childKey := boardKey(t, "hm", "h1")
	child := posting.Posting{Key: childKey, ATS: posting.Himalayas, Company: "Acme", Title: "Staff Engineer", Location: "Remote", URL: "https://himalayas.app/jobs/h1", Description: "d"}
	if err := l.Append(ctx, ledger.Event{
		V: ledger.SchemaVersion, At: t0.Add(time.Minute), Key: childKey, Status: posting.Duplicate, Posting: &child,
		Annotations: map[string]string{DuplicateOfKey: string(jb.Key)}, Reason: "seed child",
	}); err != nil {
		t.Fatal(err)
	}

	// Transitive Duplicate grandchild of child.
	grandKey := posting.Key("pg:www-indeed-com-scrape:9")
	grand := posting.Posting{Key: grandKey, ATS: posting.Page, Company: "Acme", Title: "Staff Engineer", Location: "Remote", URL: "https://indeed.example/9", Description: "d"}
	if err := l.Append(ctx, ledger.Event{
		V: ledger.SchemaVersion, At: t0.Add(2 * time.Minute), Key: grandKey, Status: posting.Duplicate, Posting: &grand,
		Annotations: map[string]string{DuplicateOfKey: string(childKey)}, Reason: "seed grandchild",
	}); err != nil {
		t.Fatal(err)
	}

	cl := &sweepCountingLedger{Ledger: l}
	rep, err := ConvergeExactIdentities(ctx, cl, t0.Add(2*time.Hour), nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if rep.Demoted != 1 || rep.Reparented != 2 || rep.Written != 3 {
		t.Fatalf("report = %+v, want Demoted=1 Reparented=2 Written=3", rep)
	}
	if cl.batchAppends != 1 || cl.batchEvents != 3 {
		t.Fatalf("expected single batch of 3 events, got batches=%d events=%d", cl.batchAppends, cl.batchEvents)
	}
	wantLive(t, l, emp.Key)
	wantDuplicate(t, l, jb.Key, emp.Key)
	wantDuplicate(t, l, childKey, emp.Key)
	wantDuplicate(t, l, grandKey, emp.Key)
}

func TestConvergeExactIdentities_SurvivorPolicyGuards(t *testing.T) {
	const sharedURL = "https://boards.greenhouse.io/acme/jobs/4012345"

	t.Run("Protected job-board record with earlier FirstSeen retains survivor status", func(t *testing.T) {
		l := openLedger(t)
		jb := sweepDiceJob(t, "d1", "Staff Engineer", "Remote", sharedURL)
		emp := ghJob(t, "4012345", "Staff Engineer", "Remote", sharedURL)
		seedOpen(t, l, jb, posting.Live, t0)
		seedOpen(t, l, emp, posting.Live, t0.Add(time.Hour))

		protect := func(k posting.Key) bool { return k == jb.Key }
		rep, err := ConvergeExactIdentities(ctx, l, t0.Add(2*time.Hour), protect, nil)
		if err != nil {
			t.Fatal(err)
		}
		if rep.Demoted != 1 {
			t.Fatalf("report = %+v, want Demoted=1", rep)
		}
		wantLive(t, l, jb.Key)
		wantDuplicate(t, l, emp.Key, jb.Key)
	})

	t.Run("Protected job-board record with later FirstSeen is never demoted", func(t *testing.T) {
		l := openLedger(t)
		emp := ghJob(t, "4012345", "Staff Engineer", "Remote", sharedURL)
		jb := sweepDiceJob(t, "d1", "Staff Engineer", "Remote", sharedURL)
		seedOpen(t, l, emp, posting.Live, t0)
		seedOpen(t, l, jb, posting.Live, t0.Add(time.Hour))

		protect := func(k posting.Key) bool { return k == jb.Key }
		rep, err := ConvergeExactIdentities(ctx, l, t0.Add(2*time.Hour), protect, nil)
		if err != nil {
			t.Fatal(err)
		}
		if rep != (ExactIdentitySweepReport{}) {
			t.Fatalf("report = %+v, want zero", rep)
		}
		wantLive(t, l, emp.Key, jb.Key)
	})

	t.Run("WorkedOn Digested job-board record retains survivor status", func(t *testing.T) {
		l := openLedger(t)
		jb := sweepDiceJob(t, "d1", "Staff Engineer", "Remote", sharedURL)
		emp := ghJob(t, "4012345", "Staff Engineer", "Remote", sharedURL)
		seedOpen(t, l, jb, posting.Digested, t0)
		seedOpen(t, l, emp, posting.Live, t0.Add(time.Hour))

		worked := func(copyKey, _ posting.Key) bool { return copyKey == jb.Key }
		rep, err := ConvergeExactIdentities(ctx, l, t0.Add(2*time.Hour), nil, worked)
		if err != nil {
			t.Fatal(err)
		}
		if rep.Demoted != 1 {
			t.Fatalf("report = %+v, want Demoted=1", rep)
		}
		wantStatus(t, l, jb.Key, posting.Digested)
		wantDuplicate(t, l, emp.Key, jb.Key)
	})

	t.Run("unworked Digested job-board record stays untouched beside Live employer for handoff", func(t *testing.T) {
		l := openLedger(t)
		jb := sweepDiceJob(t, "d1", "Staff Engineer", "Remote", sharedURL)
		emp := ghJob(t, "4012345", "Staff Engineer", "Remote", sharedURL)
		seedOpen(t, l, jb, posting.Digested, t0)
		seedOpen(t, l, emp, posting.Live, t0.Add(time.Hour))

		cl := &sweepCountingLedger{Ledger: l}
		rep, err := ConvergeExactIdentities(ctx, cl, t0.Add(2*time.Hour), nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		if rep != (ExactIdentitySweepReport{}) || cl.appends != 0 || cl.batchAppends != 0 {
			t.Fatalf("unworked digested job-board was touched: rep=%+v appends=%d batches=%d", rep, cl.appends, cl.batchAppends)
		}
		wantStatus(t, l, jb.Key, posting.Digested)
		wantLive(t, l, emp.Key)
	})

	t.Run("unworked Digested job-board record stays untouched beside Digested employer for handoff", func(t *testing.T) {
		l := openLedger(t)
		jb := sweepDiceJob(t, "d1", "Staff Engineer", "Remote", sharedURL)
		emp := ghJob(t, "4012345", "Staff Engineer", "Remote", sharedURL)
		seedOpen(t, l, jb, posting.Digested, t0)
		seedOpen(t, l, emp, posting.Digested, t0.Add(time.Hour))

		cl := &sweepCountingLedger{Ledger: l}
		rep, err := ConvergeExactIdentities(ctx, cl, t0.Add(2*time.Hour), nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		if rep != (ExactIdentitySweepReport{}) || cl.appends != 0 || cl.batchAppends != 0 {
			t.Fatalf("unworked digested job-board was touched: rep=%+v appends=%d batches=%d", rep, cl.appends, cl.batchAppends)
		}
		wantStatus(t, l, jb.Key, posting.Digested)
		wantStatus(t, l, emp.Key, posting.Digested)
	})

	t.Run("Digested employer record is never demoted onto non-Digested survivor", func(t *testing.T) {
		l := openLedger(t)
		gh := ghJob(t, "1", "Staff Engineer", "Remote", sharedURL)
		lv := lvJob(t, "a1", "Staff Engineer", "Remote", sharedURL)
		seedOpen(t, l, gh, posting.Live, t0)
		seedOpen(t, l, lv, posting.Digested, t0.Add(time.Hour))

		cl := &sweepCountingLedger{Ledger: l}
		rep, err := ConvergeExactIdentities(ctx, cl, t0.Add(2*time.Hour), nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		if rep != (ExactIdentitySweepReport{}) || cl.appends != 0 || cl.batchAppends != 0 {
			t.Fatalf("digested record demoted onto non-digested survivor: rep=%+v", rep)
		}
		wantLive(t, l, gh.Key)
		wantStatus(t, l, lv.Key, posting.Digested)
	})

	t.Run("unworked Digested employer record demotes onto Digested survivor with DuplicateFromKey", func(t *testing.T) {
		l := openLedger(t)
		gh := ghJob(t, "1", "Staff Engineer", "Remote", sharedURL)
		lv := lvJob(t, "a1", "Staff Engineer", "Remote", sharedURL)
		seedOpen(t, l, gh, posting.Digested, t0)
		seedOpen(t, l, lv, posting.Digested, t0.Add(time.Hour))

		rep, err := ConvergeExactIdentities(ctx, l, t0.Add(2*time.Hour), nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		if rep.Demoted != 1 {
			t.Fatalf("report = %+v, want Demoted=1", rep)
		}
		wantStatus(t, l, gh.Key, posting.Digested)
		wantDuplicate(t, l, lv.Key, gh.Key)
		if got := rec(t, l, lv.Key).Annotations[DuplicateFromKey]; got != string(posting.Digested) {
			t.Fatalf("duplicate_from = %q, want %q", got, posting.Digested)
		}
	})
}

func TestConvergeExactIdentities_ZeroConflictAndCancellation(t *testing.T) {
	t.Run("no conflicts writes zero events", func(t *testing.T) {
		l := openLedger(t)
		seedOpen(t, l, ghJob(t, "1", "Staff Engineer", "Remote", "https://boards.greenhouse.io/acme/jobs/101"), posting.Live, t0)
		seedOpen(t, l, ghJob(t, "2", "Staff Designer", "Remote", "https://boards.greenhouse.io/acme/jobs/102"), posting.Live, t0)

		cl := &sweepCountingLedger{Ledger: l}
		rep, err := ConvergeExactIdentities(ctx, cl, t0.Add(time.Hour), nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		if rep != (ExactIdentitySweepReport{}) || cl.appends != 0 || cl.batchAppends != 0 {
			t.Fatalf("unexpected writes: rep=%+v appends=%d batches=%d", rep, cl.appends, cl.batchAppends)
		}
	})

	t.Run("cancelled context returns error with zero writes", func(t *testing.T) {
		const sharedURL = "https://boards.greenhouse.io/acme/jobs/100"
		l := openLedger(t)
		seedOpen(t, l, sweepDiceJob(t, "200", "Staff Engineer", "Remote", sharedURL), posting.Live, t0)
		seedOpen(t, l, ghJob(t, "100", "Staff Engineer", "Remote", sharedURL), posting.Live, t0.Add(time.Hour))

		cctx, cancel := context.WithCancel(ctx)
		cancel()
		cl := &sweepCountingLedger{Ledger: l}
		rep, err := ConvergeExactIdentities(cctx, cl, t0.Add(2*time.Hour), nil, nil)
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("err = %v, want context.Canceled", err)
		}
		if rep != (ExactIdentitySweepReport{}) || cl.appends != 0 || cl.batchAppends != 0 {
			t.Fatalf("cancelled sweep wrote events: rep=%+v appends=%d batches=%d", rep, cl.appends, cl.batchAppends)
		}
	})
}

// End-to-end pipeline.Run integration tests verifying that survivor-returns,
// copy-returns, edited-text reappearance, and dropped-reopen all converge onto
// the canonical survivor before NearDups and Exclusions run.
func TestConvergeExactIdentities_RunIntegrationReopenPaths(t *testing.T) {
	dcBoard := sources.Board{ATS: posting.Dice, Token: "dice", Company: "Dice"}
	const sharedURL = "https://boards.greenhouse.io/acme/jobs/100"

	runWithSweep := func(t *testing.T, l ledger.Ledger, at time.Time, boardsFn func(context.Context) (BoardCounts, error)) ExactIdentitySweepReport {
		t.Helper()
		var sweepRep ExactIdentitySweepReport
		err := Run(ctx, RunStages{
			Start:  func(context.Context) (func(), error) { return nil, nil },
			Boards: boardsFn,
			IdentitySweep: func(ctx context.Context) error {
				var err error
				sweepRep, err = ConvergeExactIdentities(ctx, l, at, nil, nil)
				return err
			},
			NearDups: func(context.Context) error { return nil },
			Plan:     func() AdvancePlan { return AdvancePlan{Limit: 1, Workers: 1, Skip: true} },
			Deps:     func() AdvanceDeps { return AdvanceDeps{} },
		})
		if err != nil {
			t.Fatalf("Run: %v", err)
		}
		return sweepRep
	}

	t.Run("survivor returns from Dead", func(t *testing.T) {
		l := openLedger(t)
		emp := ghJob(t, "100", "Staff Engineer", "Remote", sharedURL)
		jb := sweepDiceJob(t, "200", "Staff Engineer", "Remote", sharedURL)

		seedOpen(t, l, emp, posting.Live, t0)
		if err := l.Append(ctx, ledger.Event{
			V: ledger.SchemaVersion, At: t0.Add(time.Hour), Key: emp.Key, Status: posting.Dead,
			Annotations: map[string]string{DiedFromKey: string(posting.Live)}, Reason: "absent",
		}); err != nil {
			t.Fatal(err)
		}
		// Copy arrives while survivor is Dead and stays Live.
		reconcileOne(t, l, dcBoard, t0.Add(2*time.Hour), jb)
		wantLive(t, l, jb.Key)

		// Survivor reappears in Boards; IdentitySweep converges jb onto emp.
		tReappear := t0.Add(3 * time.Hour)
		rep := runWithSweep(t, l, tReappear, func(ctx context.Context) (BoardCounts, error) {
			rc := NewReconciler(l)
			if _, err := rc.Reconcile(ctx, board, []posting.Posting{emp}, tReappear); err != nil {
				return BoardCounts{}, err
			}
			if _, err := rc.Reconcile(ctx, dcBoard, []posting.Posting{jb}, tReappear); err != nil {
				return BoardCounts{}, err
			}
			return BoardCounts{Configured: 2, Read: 2}, nil
		})
		if rep.Demoted != 1 {
			t.Fatalf("sweep report = %+v, want Demoted=1", rep)
		}
		wantLive(t, l, emp.Key)
		wantDuplicate(t, l, jb.Key, emp.Key)
	})

	t.Run("copy returns from Dead", func(t *testing.T) {
		l := openLedger(t)
		emp := ghJob(t, "100", "Staff Engineer", "Remote", sharedURL)
		jb := sweepDiceJob(t, "200", "Staff Engineer", "Remote", sharedURL)

		seedOpen(t, l, jb, posting.Live, t0)
		if err := l.Append(ctx, ledger.Event{
			V: ledger.SchemaVersion, At: t0.Add(time.Hour), Key: jb.Key, Status: posting.Dead,
			Annotations: map[string]string{DiedFromKey: string(posting.Live)}, Reason: "absent",
		}); err != nil {
			t.Fatal(err)
		}
		reconcileOne(t, l, board, t0.Add(2*time.Hour), emp)
		wantLive(t, l, emp.Key)

		// Copy reappears from Dead; IdentitySweep demotes jb onto emp.
		tReappear := t0.Add(3 * time.Hour)
		rep := runWithSweep(t, l, tReappear, func(ctx context.Context) (BoardCounts, error) {
			rc := NewReconciler(l)
			if _, err := rc.Reconcile(ctx, dcBoard, []posting.Posting{jb}, tReappear); err != nil {
				return BoardCounts{}, err
			}
			return BoardCounts{Configured: 1, Read: 1}, nil
		})
		if rep.Demoted != 1 {
			t.Fatalf("sweep report = %+v, want Demoted=1", rep)
		}
		wantLive(t, l, emp.Key)
		wantDuplicate(t, l, jb.Key, emp.Key)
	})

	t.Run("edited-text reappearance", func(t *testing.T) {
		l := openLedger(t)
		emp := ghJob(t, "100", "Staff Engineer", "Remote", sharedURL)
		jb := sweepDiceJob(t, "200", "Staff Engineer", "Remote", sharedURL)

		seedOpen(t, l, emp, posting.Live, t0)
		if err := l.Append(ctx, ledger.Event{
			V: ledger.SchemaVersion, At: t0.Add(time.Hour), Key: emp.Key, Status: posting.Dead,
			Annotations: map[string]string{DiedFromKey: string(posting.Live)}, Reason: "absent",
		}); err != nil {
			t.Fatal(err)
		}
		reconcileOne(t, l, dcBoard, t0.Add(2*time.Hour), jb)

		// Survivor reappears with completely different description (hits case changed).
		edited := emp
		edited.Description = "Completely rewritten description with new responsibilities and requirements."
		tReappear := t0.Add(3 * time.Hour)
		rep := runWithSweep(t, l, tReappear, func(ctx context.Context) (BoardCounts, error) {
			rc := NewReconciler(l)
			if _, err := rc.Reconcile(ctx, board, []posting.Posting{edited}, tReappear); err != nil {
				return BoardCounts{}, err
			}
			return BoardCounts{Configured: 1, Read: 1}, nil
		})
		if rep.Demoted != 1 {
			t.Fatalf("sweep report = %+v, want Demoted=1", rep)
		}
		wantLive(t, l, emp.Key)
		wantDuplicate(t, l, jb.Key, emp.Key)
	})

	t.Run("dropped reopen", func(t *testing.T) {
		l := openLedger(t)
		emp := ghJob(t, "100", "Staff Engineer", "Remote", sharedURL)
		jb := sweepDiceJob(t, "200", "Staff Engineer", "Remote", sharedURL)

		seedOpen(t, l, emp, posting.Live, t0)
		if err := l.Append(ctx, ledger.Event{
			V: ledger.SchemaVersion, At: t0.Add(time.Hour), Key: emp.Key, Status: posting.Dropped,
			Annotations: map[string]string{AnnExcluded: "title:old"},
			Reason:      "excluded",
		}); err != nil {
			t.Fatal(err)
		}
		reconcileOne(t, l, dcBoard, t0.Add(2*time.Hour), jb)
		wantLive(t, l, jb.Key)

		pending := NewPendingReopens()
		pending.Items[emp.Key] = PendingReopen{Class: reopenClassExclusion, At: t0.Add(2 * time.Hour)}
		tReopen := t0.Add(3 * time.Hour)
		rep := runWithSweep(t, l, tReopen, func(ctx context.Context) (BoardCounts, error) {
			rc := NewReconciler(l)
			rc.ReopenOnSighting(&SightingReopen{Pending: pending})
			if _, err := rc.Reconcile(ctx, board, []posting.Posting{emp}, tReopen); err != nil {
				return BoardCounts{}, err
			}
			return BoardCounts{Configured: 1, Read: 1}, nil
		})
		if rep.Demoted != 1 {
			t.Fatalf("sweep report = %+v, want Demoted=1", rep)
		}
		wantLive(t, l, emp.Key)
		wantDuplicate(t, l, jb.Key, emp.Key)
	})
}
