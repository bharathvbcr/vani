package pipeline

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/bharathvbcr/Vani/internal/ledger"
	"github.com/bharathvbcr/Vani/internal/posting"
)

// All 17 scraped aggregator domains classify as tierJobBoard so an earlier
// scraped copy never demotes a later employer ATS posting.
func TestNearDupAll17AggregatorDomainsRankAsJobBoard(t *testing.T) {
	domains := []string{
		"linkedin.com", "indeed.com", "glassdoor.com", "ziprecruiter.com", "wellfound.com", "dice.com", "monster.com", "simplyhired.com",
		"naukri.com", "glassdoor.co.in", "glassdoor.co.uk", "glassdoor.ca", "glassdoor.com.au", "glassdoor.sg", "glassdoor.de", "glassdoor.fr", "glassdoor.ie",
	}
	jd := words("duty", 100)
	for _, domain := range domains {
		t.Run(domain, func(t *testing.T) {
			slug := strings.ReplaceAll(domain, ".", "-")
			aggKey := posting.Key("pg:www-" + slug + "-scrape:1")
			if tierOf(aggKey) != tierJobBoard {
				t.Fatalf("tierOf(%q) = %d, want tierJobBoard (%d)", aggKey, tierOf(aggKey), tierJobBoard)
			}
			l := openLedger(t)
			ndPut(t, l, aggKey, "Acme", "Staff Engineer", "Remote", jd, t0, posting.Live)
			empKey := ndPut(t, l, boardKey(t, "gh", "1"), "Acme", "Staff Engineer", "Remote", jd, t1, posting.Live)
			rep := annotate(t, l, t1, NearDupOptions{})
			if rep.Duplicates != 1 || rep.WrongWayRepaired != 0 {
				t.Fatalf("report %+v", rep)
			}
			wantDuplicate(t, l, aggKey, empKey)
			wantStatus(t, l, empKey, posting.Live)
			wantNoDupAnnotations(t, l, empKey)
		})
	}
}

// Historical wrong-way fold: gh:acme:8 was closed as Duplicate of an earlier
// LinkedIn scrape (pg:www-linkedin-com-scrape:1). On the next run, the repair
// pass reopens gh:acme:8, clears its duplicate annotations, indexes it in the
// same run, and folds the LinkedIn copy onto gh:acme:8. A second run writes
// zero events and reports zero repairs.
func TestNearDupRepairsWrongWayFoldAndIsIdempotent(t *testing.T) {
	jd := words("duty", 100)
	l := openLedger(t)
	liKey := ndPut(t, l, posting.Key("pg:www-linkedin-com-scrape:1"), "Acme", "Staff Engineer", "Remote", jd, t0, posting.Live)
	empKey := ndPut(t, l, posting.Key("gh:acme:8"), "Acme", "Staff Engineer", "Remote", jd, t1, posting.Live)
	if err := l.Append(ctx, ledger.Event{
		V: ledger.SchemaVersion, At: t1, Key: empKey, Status: posting.Duplicate,
		Annotations: map[string]string{
			DuplicateOfKey: string(liKey),
			AnnDupMethod:   DupMethodShingle,
			AnnDupScore:    "1.00",
		},
		Reason: "historical wrong-way fold",
	}); err != nil {
		t.Fatal(err)
	}

	t2 := t1.Add(time.Hour)
	rep := annotate(t, l, t2, NearDupOptions{})
	if rep.WrongWayRepaired != 1 || rep.Duplicates != 1 || rep.Written != 2 {
		t.Fatalf("first run report %+v", rep)
	}
	wantStatus(t, l, empKey, posting.Live)
	wantNoDupAnnotations(t, l, empKey)
	wantDuplicate(t, l, liKey, empKey)

	// Second run on the repaired ledger writes zero new events and reports zero repairs.
	rep2 := annotate(t, l, t2.Add(time.Hour), NearDupOptions{})
	if rep2.WrongWayRepaired != 0 || rep2.Written != 0 || rep2.Duplicates != 0 {
		t.Fatalf("second run report %+v", rep2)
	}
	wantStatus(t, l, empKey, posting.Live)
	wantDuplicate(t, l, liKey, empKey)
}

// A never-digested employer posting folded onto a Digested LinkedIn copy
// reopens as Live (so it flows through exclusions and triage rather than
// skipping directly to Digested). The Digested LinkedIn copy waits as a
// candidate until the employer posting is digested, then folds on the next run.
func TestNearDupRepairDigestedBoardCopyWaitsForReopenedLiveEmployer(t *testing.T) {
	jd := words("duty", 100)
	l := openLedger(t)
	liKey := ndPut(t, l, posting.Key("pg:www-linkedin-com-scrape:1"), "Acme", "Staff Engineer", "Remote", jd, t0, posting.Digested)
	empKey := ndPut(t, l, posting.Key("gh:acme:8"), "Acme", "Staff Engineer", "Remote", jd, t1, posting.Live)
	if err := l.Append(ctx, ledger.Event{
		V: ledger.SchemaVersion, At: t1, Key: empKey, Status: posting.Duplicate,
		Annotations: map[string]string{DuplicateOfKey: string(liKey), AnnDupMethod: DupMethodShingle, AnnDupScore: "1.00"},
		Reason:      "historical wrong-way fold",
	}); err != nil {
		t.Fatal(err)
	}

	t2 := t1.Add(time.Hour)
	rep := annotate(t, l, t2, NearDupOptions{})
	if rep.WrongWayRepaired != 1 || rep.DigestedBoardWaiting != 1 || rep.Duplicates != 0 {
		t.Fatalf("first run report %+v", rep)
	}
	wantStatus(t, l, empKey, posting.Live)
	wantNoDupAnnotations(t, l, empKey)
	wantStatus(t, l, liKey, posting.Digested)

	// Once the employer posting completes triage and is Digested, the next run
	// folds the LinkedIn copy onto it and reports zero repairs.
	if err := l.Append(ctx, ledger.Event{V: ledger.SchemaVersion, At: t2.Add(time.Minute), Key: empKey, Status: posting.Digested, Reason: "digested"}); err != nil {
		t.Fatal(err)
	}
	rep2 := annotate(t, l, t2.Add(time.Hour), NearDupOptions{})
	if rep2.WrongWayRepaired != 0 || rep2.Duplicates != 1 || rep2.DigestedBoardDuplicates != 1 {
		t.Fatalf("second run report %+v", rep2)
	}
	wantStatus(t, l, empKey, posting.Digested)
	wantDuplicate(t, l, liKey, empKey)
}

// When the owner marked or worked on (e.g. drafted a resume for) the digested
// LinkedIn copy, the repair pass skips reopening the employer posting so the
// acted-on LinkedIn copy stays the sole open record without creating a duplicate.
func TestNearDupRepairPreservesWorkedOnOrMarkedLinkedInCopy(t *testing.T) {
	jd := words("duty", 100)
	for _, tc := range []struct {
		name string
		st   posting.Status
		opt  func(li posting.Key) NearDupOptions
	}{
		{
			name: "marked-digested",
			st:   posting.Digested,
			opt: func(li posting.Key) NearDupOptions {
				return NearDupOptions{Protected: func(k posting.Key) bool { return k == li }}
			},
		},
		{
			name: "marked-live",
			st:   posting.Live,
			opt: func(li posting.Key) NearDupOptions {
				return NearDupOptions{Protected: func(k posting.Key) bool { return k == li }}
			},
		},
		{
			name: "worked-on-drafted",
			st:   posting.Digested,
			opt: func(li posting.Key) NearDupOptions {
				return NearDupOptions{WorkedOn: func(copyKey, _ posting.Key) bool { return copyKey == li }}
			},
		},
		{
			name: "worked-on-unreadable-fail-closed",
			st:   posting.Digested,
			opt: func(_ posting.Key) NearDupOptions {
				return NearDupOptions{WorkedOn: func(_, _ posting.Key) bool { return true }}
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			l := openLedger(t)
			liKey := ndPut(t, l, posting.Key("pg:www-linkedin-com-scrape:1"), "Acme", "Staff Engineer", "Remote", jd, t0, tc.st)
			empKey := ndPut(t, l, posting.Key("gh:acme:8"), "Acme", "Staff Engineer", "Remote", jd, t1, posting.Live)
			if err := l.Append(ctx, ledger.Event{
				V: ledger.SchemaVersion, At: t1, Key: empKey, Status: posting.Duplicate,
				Annotations: map[string]string{
					DuplicateOfKey:   string(liKey),
					DuplicateFromKey: string(posting.Digested),
					AnnDupMethod:     DupMethodShingle,
					AnnDupScore:      "1.00",
				},
				Reason: "historical wrong-way fold",
			}); err != nil {
				t.Fatal(err)
			}

			var onRepairedCalled bool
			opt := tc.opt(liKey)
			opt.OnRepaired = func(map[posting.Key]ledger.Record) { onRepairedCalled = true }

			t2 := t1.Add(time.Hour)
			rep := annotate(t, l, t2, opt)
			if rep.WrongWayRepaired != 0 || rep.Written != 0 || rep.Duplicates != 0 {
				t.Fatalf("report %+v", rep)
			}
			if onRepairedCalled {
				t.Fatal("OnRepaired must not be called when no wrong-way fold was repaired")
			}
			wantDuplicate(t, l, empKey, liKey)
			wantStatus(t, l, liKey, tc.st)
		})
	}
}

// When the digested LinkedIn copy is neither Protected nor WorkedOn, Stage 7
// repair reopens the employer posting (restoring its remembered Digested
// status), invokes OnRepaired with the reopened record before scoring, and
// folds the unworked-on LinkedIn copy onto the employer survivor.
func TestNearDupRepairUpgradesUnworkedDigestedBoardAndCallsOnRepaired(t *testing.T) {
	jd := words("duty", 100)
	l := openLedger(t)
	liKey := ndPut(t, l, posting.Key("pg:www-linkedin-com-scrape:1"), "Acme", "Staff Engineer", "Remote", jd, t0, posting.Digested)
	empKey := ndPut(t, l, posting.Key("gh:acme:8"), "Acme", "Staff Engineer", "Remote", jd, t1, posting.Live)
	if err := l.Append(ctx, ledger.Event{
		V: ledger.SchemaVersion, At: t1, Key: empKey, Status: posting.Duplicate,
		Annotations: map[string]string{
			DuplicateOfKey:   string(liKey),
			DuplicateFromKey: string(posting.Digested),
			AnnDupMethod:     DupMethodShingle,
			AnnDupScore:      "1.00",
		},
		Reason: "historical wrong-way fold",
	}); err != nil {
		t.Fatal(err)
	}

	var gotRepaired map[posting.Key]ledger.Record
	rep := annotate(t, l, t1.Add(time.Hour), NearDupOptions{
		Protected: func(posting.Key) bool { return false },
		WorkedOn:  func(posting.Key, posting.Key) bool { return false },
		OnRepaired: func(m map[posting.Key]ledger.Record) {
			gotRepaired = m
		},
	})
	if rep.WrongWayRepaired != 1 || rep.Duplicates != 1 || rep.DigestedBoardDuplicates != 1 {
		t.Fatalf("report %+v", rep)
	}
	rec, ok := gotRepaired[empKey]
	if !ok || rec.Status != posting.Digested {
		t.Fatalf("OnRepaired = %+v, want %s with status Digested", gotRepaired, empKey)
	}
	r := wantStatus(t, l, empKey, posting.Digested)
	wantNoDupAnnotations(t, l, empKey)
	if _, has := r.Annotations[DuplicateFromKey]; has {
		t.Fatalf("duplicate_from not cleared: %v", r.Annotations)
	}
	wantDuplicate(t, l, liKey, empKey)
}

// Guardrails: never reopen Dead or Dropped employer postings; never reopen
// when the job-board survivor is Dead, Dropped, missing, or chains onto a
// closed/dead employer posting; handle cycles and invalid DuplicateFromKey.
func TestNearDupRepairGuardrails(t *testing.T) {
	jd := words("duty", 100)

	t.Run("never reopens Dead or Dropped employer postings", func(t *testing.T) {
		for _, st := range []posting.Status{posting.Dead, posting.Dropped} {
			l := openLedger(t)
			liKey := ndPut(t, l, posting.Key("pg:www-linkedin-com-scrape:1"), "Acme", "Engineer", "Remote", jd, t0, posting.Live)
			empKey := ndPut(t, l, posting.Key("gh:acme:8"), "Acme", "Engineer", "Remote", jd, t1, posting.Live)
			if err := l.Append(ctx, ledger.Event{
				V: ledger.SchemaVersion, At: t1, Key: empKey, Status: st,
				Annotations: map[string]string{DuplicateOfKey: string(liKey)},
				Reason:      "closed",
			}); err != nil {
				t.Fatal(err)
			}
			rep := annotate(t, l, t1.Add(time.Hour), NearDupOptions{})
			if rep.WrongWayRepaired != 0 || rep.Written != 0 {
				t.Fatalf("%s: report %+v", st, rep)
			}
			wantStatus(t, l, empKey, st)
		}
	})

	t.Run("never reopens when job-board survivor is Dead, Dropped, or missing", func(t *testing.T) {
		for _, tc := range []struct {
			name   string
			create bool
			st     posting.Status
		}{
			{"dead", true, posting.Dead},
			{"dropped", true, posting.Dropped},
			{"missing", false, ""},
		} {
			t.Run(tc.name, func(t *testing.T) {
				l := openLedger(t)
				liKey := posting.Key("pg:www-linkedin-com-scrape:1")
				if tc.create {
					ndPut(t, l, liKey, "Acme", "Engineer", "Remote", jd, t0, tc.st)
				}
				empKey := ndPut(t, l, posting.Key("gh:acme:8"), "Acme", "Engineer", "Remote", jd, t1, posting.Live)
				if err := l.Append(ctx, ledger.Event{
					V: ledger.SchemaVersion, At: t1, Key: empKey, Status: posting.Duplicate,
					Annotations: map[string]string{DuplicateOfKey: string(liKey)},
					Reason:      "historical fold",
				}); err != nil {
					t.Fatal(err)
				}
				rep := annotate(t, l, t1.Add(time.Hour), NearDupOptions{})
				if rep.WrongWayRepaired != 0 || rep.Written != 0 {
					t.Fatalf("report %+v", rep)
				}
				wantStatus(t, l, empKey, posting.Duplicate)
			})
		}
	})

	t.Run("avoids reopening chains onto closed or dead employer postings", func(t *testing.T) {
		for _, st := range []posting.Status{posting.Dead, posting.Dropped, posting.Digested} {
			l := openLedger(t)
			origEmp := ndPut(t, l, posting.Key("gh:acme:7"), "Acme", "Engineer", "Remote", jd, t0, st)
			liKey := ndPut(t, l, posting.Key("pg:www-linkedin-com-scrape:1"), "Acme", "Engineer", "Remote", jd, t0, posting.Live)
			if err := l.Append(ctx, ledger.Event{
				V: ledger.SchemaVersion, At: t0, Key: liKey, Status: posting.Duplicate,
				Annotations: map[string]string{DuplicateOfKey: string(origEmp)},
				Reason:      "folded onto employer",
			}); err != nil {
				t.Fatal(err)
			}
			empKey := ndPut(t, l, posting.Key("gh:acme:8"), "Acme", "Engineer", "Remote", jd, t1, posting.Live)
			if err := l.Append(ctx, ledger.Event{
				V: ledger.SchemaVersion, At: t1, Key: empKey, Status: posting.Duplicate,
				Annotations: map[string]string{DuplicateOfKey: string(liKey)},
				Reason:      "chained fold",
			}); err != nil {
				t.Fatal(err)
			}
			rep := annotate(t, l, t1.Add(time.Hour), NearDupOptions{})
			// Legacy chain compaction (PR #157) may retarget empKey straight
			// at the chain's root; the repair itself must write nothing.
			if rep.WrongWayRepaired != 0 {
				t.Fatalf("chain ending in %s: report %+v", st, rep)
			}
			wantStatus(t, l, empKey, posting.Duplicate)
			if r, _ := l.Get(empKey); posting.Key(r.Annotations[DuplicateOfKey]) != liKey && posting.Key(r.Annotations[DuplicateOfKey]) != origEmp {
				t.Fatalf("chain ending in %s: duplicate_of = %q", st, r.Annotations[DuplicateOfKey])
			}
		}
	})

	t.Run("handles job-board duplicate cycles without hanging", func(t *testing.T) {
		l := openLedger(t)
		li1 := ndPut(t, l, posting.Key("pg:www-linkedin-com-scrape:1"), "Acme", "Engineer", "Remote", jd, t0, posting.Live)
		li2 := ndPut(t, l, posting.Key("pg:www-indeed-com-scrape:2"), "Acme", "Engineer", "Remote", jd, t0, posting.Live)
		if err := l.Append(ctx, ledger.Event{V: ledger.SchemaVersion, At: t0, Key: li1, Status: posting.Duplicate, Annotations: map[string]string{DuplicateOfKey: string(li2)}}); err != nil {
			t.Fatal(err)
		}
		if err := l.Append(ctx, ledger.Event{V: ledger.SchemaVersion, At: t0, Key: li2, Status: posting.Duplicate, Annotations: map[string]string{DuplicateOfKey: string(li1)}}); err != nil {
			t.Fatal(err)
		}
		empKey := ndPut(t, l, posting.Key("gh:acme:8"), "Acme", "Engineer", "Remote", jd, t1, posting.Live)
		if err := l.Append(ctx, ledger.Event{V: ledger.SchemaVersion, At: t1, Key: empKey, Status: posting.Duplicate, Annotations: map[string]string{DuplicateOfKey: string(li1)}}); err != nil {
			t.Fatal(err)
		}
		rep := annotate(t, l, t1.Add(time.Hour), NearDupOptions{})
		if rep.WrongWayRepaired != 0 || rep.Written != 0 {
			t.Fatalf("cycle report %+v", rep)
		}
		wantStatus(t, l, empKey, posting.Duplicate)
	})

	t.Run("invalid or closed duplicate_from falls back to Live", func(t *testing.T) {
		l := openLedger(t)
		liKey := ndPut(t, l, posting.Key("pg:www-linkedin-com-scrape:1"), "Acme", "Engineer", "Remote", jd, t0, posting.Live)
		empKey := ndPut(t, l, posting.Key("gh:acme:8"), "Acme", "Engineer", "Remote", jd, t1, posting.Live)
		if err := l.Append(ctx, ledger.Event{
			V: ledger.SchemaVersion, At: t1, Key: empKey, Status: posting.Duplicate,
			Annotations: map[string]string{DuplicateOfKey: string(liKey), DuplicateFromKey: "dead"},
		}); err != nil {
			t.Fatal(err)
		}
		rep := annotate(t, l, t1.Add(time.Hour), NearDupOptions{})
		if rep.WrongWayRepaired != 1 {
			t.Fatalf("report %+v", rep)
		}
		r := wantStatus(t, l, empKey, posting.Live)
		if _, has := r.Annotations[DuplicateFromKey]; has {
			t.Fatalf("duplicate_from not cleared: %v", r.Annotations)
		}
	})

	t.Run("cancelled context returns error without writing", func(t *testing.T) {
		l := openLedger(t)
		liKey := ndPut(t, l, posting.Key("pg:www-linkedin-com-scrape:1"), "Acme", "Engineer", "Remote", jd, t0, posting.Live)
		empKey := ndPut(t, l, posting.Key("gh:acme:8"), "Acme", "Engineer", "Remote", jd, t1, posting.Live)
		if err := l.Append(ctx, ledger.Event{
			V: ledger.SchemaVersion, At: t1, Key: empKey, Status: posting.Duplicate,
			Annotations: map[string]string{DuplicateOfKey: string(liKey)},
		}); err != nil {
			t.Fatal(err)
		}
		cctx, cancel := context.WithCancel(ctx)
		cancel()
		rep, err := AnnotateNearDuplicates(cctx, l, t1.Add(time.Hour), NearDupOptions{})
		if !errors.Is(err, context.Canceled) || rep.WrongWayRepaired != 0 || rep.Written != 0 {
			t.Fatalf("cancelled: rep=%+v err=%v", rep, err)
		}
		wantStatus(t, l, empKey, posting.Duplicate)
	})
}
