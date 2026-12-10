package pipeline

import (
	"context"
	"errors"
	"math"
	"reflect"
	"testing"
	"time"

	"github.com/bharathvbcr/Vani/internal/ledger"
	"github.com/bharathvbcr/Vani/internal/posting"
)

func TestFoldDigestedEmployersBasicAndIdempotent(t *testing.T) {
	jd := words("duty", 100)
	l := openLedger(t)
	first := ndPut(t, l, boardKey(t, "gh", "9a"), "Acme", "Senior Engineer", "Austin, TX", jd, t0, posting.Digested)
	repost := ndPut(t, l, boardKey(t, "gh", "9b"), "Acme", "Senior Engineer", "Austin, TX", jd, t1, posting.Digested)

	// Dry-run previews without writing.
	dry, err := FoldDigestedEmployers(ctx, l, t1, EmployerDedupOptions{DryRun: true})
	if err != nil {
		t.Fatalf("dry-run: %v", err)
	}
	if dry.Records != 2 || dry.Subjects != 2 || dry.Examined != 2 || dry.Foldable != 1 || dry.Written != 0 || dry.Kept != 0 || dry.Waiting != 0 || len(dry.Mirrors) != 0 {
		t.Fatalf("dry-run report = %+v", dry)
	}
	wantStatus(t, l, first, posting.Digested)
	wantStatus(t, l, repost, posting.Digested)

	// Apply folds the repost with DupMethodShingle and duplicate_from=digested.
	rep, err := FoldDigestedEmployers(ctx, l, t1, EmployerDedupOptions{})
	if err != nil {
		t.Fatalf("apply: %v", err)
	}
	if rep.Foldable != 1 || rep.Written != 1 || rep.Examined != 2 {
		t.Fatalf("apply report = %+v", rep)
	}
	wantDuplicate(t, l, repost, first)
	r := rec(t, l, repost)
	if r.Annotations[AnnDupMethod] != DupMethodShingle || r.Annotations[DuplicateFromKey] != string(posting.Digested) {
		t.Fatalf("folded annotations = %v", r.Annotations)
	}
	wantStatus(t, l, first, posting.Digested)
	wantNoDupAnnotations(t, l, first)

	// Immediate rerun writes zero events.
	after := l.All()
	again, err := FoldDigestedEmployers(ctx, l, t1.Add(time.Hour), EmployerDedupOptions{})
	if err != nil {
		t.Fatalf("rerun: %v", err)
	}
	if again.Written != 0 || again.Foldable != 0 || !reflect.DeepEqual(l.All(), after) {
		t.Fatalf("rerun report = %+v", again)
	}
}

func TestFoldDigestedEmployersRevivesAsDigested(t *testing.T) {
	jd := words("duty", 100)
	for _, survivorEnd := range []posting.Status{posting.Dead, posting.Dropped} {
		t.Run(string(survivorEnd), func(t *testing.T) {
			l := openLedger(t)
			first := ndPut(t, l, boardKey(t, "gh", "9a"), "Acme", "Senior Engineer", "Austin, TX", jd, t0, posting.Digested)
			repost := ndPut(t, l, boardKey(t, "gh", "9b"), "Acme", "Senior Engineer", "Austin, TX", jd, t1, posting.Digested)

			rep, err := FoldDigestedEmployers(ctx, l, t1, EmployerDedupOptions{})
			if err != nil || rep.Written != 1 {
				t.Fatalf("fold: %+v %v", rep, err)
			}
			wantDuplicate(t, l, repost, first)

			// Close the survivor (Dead or Dropped).
			if err := l.Append(ctx, ledger.Event{
				V: ledger.SchemaVersion, At: t1.Add(time.Hour), Key: first, Status: survivorEnd, Reason: "test close",
			}); err != nil {
				t.Fatal(err)
			}

			// Reconciling a listing that still includes repost revives it as Digested.
			p := rec(t, l, repost).Posting
			reconcileOne(t, l, board, t1.Add(2*time.Hour), p)
			got := wantStatus(t, l, repost, posting.Digested)
			if got.Annotations[DuplicateOfKey] != "" || got.Annotations[DuplicateFromKey] != "" {
				t.Fatalf("revived annotations not cleared: %v", got.Annotations)
			}
		})
	}
}

func TestFoldDigestedEmployersChainProtectionWaitingAndFoldOnly(t *testing.T) {
	jd := words("duty", 100)

	t.Run("chain folds onto highest-ranked survivor", func(t *testing.T) {
		l := openLedger(t)
		a := ndPut(t, l, boardKey(t, "gh", "1"), "Acme", "Engineer", "Remote", jd, t0, posting.Digested)
		b := ndPut(t, l, boardKey(t, "gh", "2"), "Acme", "Engineer", "Remote", jd, t0.Add(time.Minute), posting.Digested)
		c := ndPut(t, l, boardKey(t, "gh", "3"), "Acme", "Engineer", "Remote", jd, t1, posting.Digested)

		rep, err := FoldDigestedEmployers(ctx, l, t1, EmployerDedupOptions{})
		if err != nil || rep.Foldable != 2 || rep.Written != 2 {
			t.Fatalf("report = %+v, err = %v", rep, err)
		}
		wantStatus(t, l, a, posting.Digested)
		wantDuplicate(t, l, b, a)
		wantDuplicate(t, l, c, a)
	})

	t.Run("waiting on non-digested employer survivor writes nothing", func(t *testing.T) {
		l := openLedger(t)
		live := ndPut(t, l, boardKey(t, "gh", "1"), "Acme", "Engineer", "Remote", jd, t0, posting.Live)
		dig := ndPut(t, l, boardKey(t, "gh", "2"), "Acme", "Engineer", "Remote", jd, t1, posting.Digested)

		rep, err := FoldDigestedEmployers(ctx, l, t1, EmployerDedupOptions{})
		if err != nil {
			t.Fatalf("err = %v", err)
		}
		if rep.Waiting != 1 || rep.Foldable != 0 || rep.Written != 0 {
			t.Fatalf("report = %+v", rep)
		}
		wantStatus(t, l, live, posting.Live)
		wantStatus(t, l, dig, posting.Digested)
		wantNoDupAnnotations(t, l, dig)
	})

	t.Run("Protected and WorkedOn keep postings open without candidate annotations", func(t *testing.T) {
		l := openLedger(t)
		surv := ndPut(t, l, boardKey(t, "gh", "1"), "Acme", "Engineer", "Remote", jd, t0, posting.Digested)
		prot := ndPut(t, l, boardKey(t, "gh", "2"), "Acme", "Engineer", "Remote", jd, t0.Add(time.Minute), posting.Digested)
		worked := ndPut(t, l, boardKey(t, "gh", "3"), "Acme", "Engineer", "Remote", jd, t1, posting.Digested)

		var workedCopy, workedSurv posting.Key
		rep, err := FoldDigestedEmployers(ctx, l, t1, EmployerDedupOptions{
			Protected: func(k posting.Key) bool { return k == prot },
			WorkedOn: func(copy, survivor posting.Key) bool {
				workedCopy, workedSurv = copy, survivor
				return copy == worked
			},
		})
		if err != nil {
			t.Fatalf("err = %v", err)
		}
		if rep.Kept != 2 || rep.Foldable != 0 || rep.Written != 0 {
			t.Fatalf("report = %+v", rep)
		}
		if workedCopy != worked || workedSurv != surv {
			t.Fatalf("WorkedOn called with (%q, %q), want (%q, %q)", workedCopy, workedSurv, worked, surv)
		}
		wantStatus(t, l, prot, posting.Digested)
		wantStatus(t, l, worked, posting.Digested)
		wantNoDupAnnotations(t, l, prot)
		wantNoDupAnnotations(t, l, worked)
	})

	t.Run("fold-only: no widenings and no sibling or candidate annotations", func(t *testing.T) {
		l := openLedger(t)
		// Base posting.
		ndPut(t, l, boardKey(t, "gh", "1"), "Acme", "Software Engineer", "Denver, CO", jd, t0, posting.Digested)
		// Different place (would be sibling in NearDupStage, or boardPlaceFit for job boards).
		diffPlace := ndPut(t, l, boardKey(t, "gh", "2"), "Acme", "Software Engineer", "United States", jd, t0.Add(time.Minute), posting.Digested)
		// Related company (job-board widening only).
		relCo := ndPut(t, l, boardKey(t, "gh", "3"), "Acme Systems", "Software Engineer", "Denver, CO", jd, t0.Add(2*time.Minute), posting.Digested)
		// Partial overlap (0.75 -> candidate in NearDupStage, ignored here).
		cand := ndPut(t, l, boardKey(t, "gh", "4"), "Acme", "Software Engineer", "Denver, CO", shares(75, 100), t0.Add(3*time.Minute), posting.Digested)
		// Wrapped text (full-text containment widening only).
		wrapped := ndPut(t, l, boardKey(t, "gh", "5"), "Acme", "Software Engineer", "Denver, CO", words("wrap", 120)+" "+jd, t0.Add(4*time.Minute), posting.Digested)
		// Job board posting (never a subject or survivor here).
		jb := ndPut(t, l, boardKey(t, "dc", "1"), "Acme", "Software Engineer", "Denver, CO", jd, t0.Add(5*time.Minute), posting.Digested)

		rep, err := FoldDigestedEmployers(ctx, l, t1, EmployerDedupOptions{})
		if err != nil {
			t.Fatalf("err = %v", err)
		}
		if rep.Foldable != 0 || rep.Written != 0 || rep.Records != 5 || rep.Subjects != 5 {
			t.Fatalf("report = %+v", rep)
		}
		for _, k := range []posting.Key{diffPlace, relCo, cand, wrapped, jb} {
			wantStatus(t, l, k, posting.Digested)
			wantNoDupAnnotations(t, l, k)
		}
	})
}

func TestFoldDigestedEmployersMirrorDetection(t *testing.T) {
	jd1 := words("alpha", 100)
	jd2 := words("beta", 100)
	jd3 := words("gamma", 100)
	l := openLedger(t)

	k := func(key posting.Key, co, title, loc, desc string, at time.Time) posting.Key {
		return ndPut(t, l, key, co, title, loc, desc, at, posting.Digested)
	}
	ab1, _ := posting.AshbyKey("shield", "1")
	ab2, _ := posting.AshbyKey("shield", "2")
	ab3, _ := posting.AshbyKey("shield", "3")
	abm1, _ := posting.AshbyKey("shieldai", "101")
	abm2, _ := posting.AshbyKey("shieldai", "102")

	k(ab1, "Shield AI", "Robotics Engineer", "San Diego, CA", jd1, t0)
	k(ab2, "Shield AI", "Autonomy Engineer", "San Diego, CA", jd2, t0.Add(time.Minute))
	k(ab3, "Shield AI", "Flight Test Engineer", "San Diego, CA", jd3, t0.Add(2*time.Minute))
	k(abm1, "Shield AI", "Robotics Engineer", "San Diego, CA", jd1, t1)
	k(abm2, "Shield AI", "Autonomy Engineer", "San Diego, CA", jd2, t1.Add(time.Minute))

	// Oracle HCM 4-part key mirror pair: oc:jpmc:jobsearch:1 vs oc:jpmc:cx_2001:2.
	oc1, _ := posting.OracleHCMKey("jpmc", "jobsearch", "10")
	oc2, _ := posting.OracleHCMKey("jpmc", "cx_2001", "20")
	k(oc1, "JPMorgan Chase", "Quantitative Developer", "New York, NY", jd1, t0)
	k(oc2, "JPMorgan Chase", "Quantitative Developer", "New York, NY", jd1, t1)

	rep, err := FoldDigestedEmployers(ctx, l, t1, EmployerDedupOptions{DryRun: true})
	if err != nil {
		t.Fatalf("err = %v", err)
	}
	if rep.Foldable != 3 || rep.Written != 0 || len(rep.Mirrors) != 2 {
		t.Fatalf("report = %+v", rep)
	}

	m0 := rep.Mirrors[0]
	if m0.Keep != (BoardRef{ATS: posting.Ashby, Token: "shield"}) ||
		m0.Drop != (BoardRef{ATS: posting.Ashby, Token: "shieldai"}) ||
		m0.Shared != 2 || m0.Folded != 2 || m0.KeepTotal != 3 || m0.DropTotal != 2 ||
		math.Abs(m0.Overlap-1.0) > 1e-9 {
		t.Fatalf("mirror[0] = %+v", m0)
	}

	m1 := rep.Mirrors[1]
	if m1.Keep != (BoardRef{ATS: posting.OracleHCM, Token: "jpmc/jobsearch"}) ||
		m1.Drop != (BoardRef{ATS: posting.OracleHCM, Token: "jpmc/cx_2001"}) ||
		m1.Shared != 1 || m1.Folded != 1 || m1.KeepTotal != 1 || m1.DropTotal != 1 ||
		math.Abs(m1.Overlap-1.0) > 1e-9 {
		t.Fatalf("mirror[1] = %+v", m1)
	}
}

func TestFoldDigestedEmployersCancellationAndBatching(t *testing.T) {
	jd := words("duty", 100)
	t.Run("cancelled context writes nothing", func(t *testing.T) {
		l := openLedger(t)
		ndPut(t, l, boardKey(t, "gh", "1"), "Acme", "Engineer", "Remote", jd, t0, posting.Digested)
		ndPut(t, l, boardKey(t, "gh", "2"), "Acme", "Engineer", "Remote", jd, t1, posting.Digested)

		cctx, cancel := context.WithCancel(context.Background())
		cancel()
		rep, err := FoldDigestedEmployers(cctx, l, t1, EmployerDedupOptions{})
		if !errors.Is(err, context.Canceled) || rep.Written != 0 {
			t.Fatalf("cancelled: rep=%+v err=%v", rep, err)
		}
		wantStatus(t, l, boardKey(t, "gh", "2"), posting.Digested)
	})

	t.Run("writes via AppendBatch", func(t *testing.T) {
		inner := openLedger(t)
		ndPut(t, inner, boardKey(t, "gh", "1"), "Acme", "Engineer", "Remote", jd, t0, posting.Digested)
		ndPut(t, inner, boardKey(t, "gh", "2"), "Acme", "Engineer", "Remote", jd, t0.Add(time.Minute), posting.Digested)
		ndPut(t, inner, boardKey(t, "gh", "3"), "Acme", "Engineer", "Remote", jd, t1, posting.Digested)

		c := &countingBatchLedger{Ledger: inner}
		rep, err := FoldDigestedEmployers(ctx, c, t1, EmployerDedupOptions{})
		if err != nil {
			t.Fatalf("err = %v", err)
		}
		if rep.Written != 2 || c.appends != 0 || c.batches != 1 {
			t.Fatalf("rep=%+v appends=%d batches=%d", rep, c.appends, c.batches)
		}
	})
}

type countingBatchLedger struct {
	ledger.Ledger
	appends int
	batches int
}

func (c *countingBatchLedger) Append(ctx context.Context, e ledger.Event) error {
	c.appends++
	return c.Ledger.Append(ctx, e)
}

func (c *countingBatchLedger) AppendBatch(ctx context.Context, evs []ledger.Event) error {
	c.batches++
	return c.Ledger.AppendBatch(ctx, evs)
}
