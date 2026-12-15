package pipeline

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/bharathvbcr/Vani/internal/ledger"
	"github.com/bharathvbcr/Vani/internal/posting"
	"github.com/bharathvbcr/Vani/internal/sources"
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

// An employer posting folded onto a WorkedOn Digested or Protected job-board
// survivor (including via exact-identity urlTwin or crossSurvivor) stays
// Duplicate after Stage 7 runs: repair uses the same survivorPolicy precedence
// as exact-identity.
func TestNearDupRepairSparesDigestedAndProtectedJobBoardSurvivors(t *testing.T) {
	jd := words("duty", 100)
	dcBoard := sources.Board{ATS: posting.Dice, Token: "dice", Company: "Dice"}
	dcJob := func(t *testing.T, id, title, loc, url string) posting.Posting {
		t.Helper()
		k, err := posting.DiceKey("dice", id)
		if err != nil {
			t.Fatal(err)
		}
		if url == "" {
			url = roleLink("www.dice.com", id, title, loc)
		}
		return posting.Posting{Key: k, ATS: posting.Dice, Company: "Acme", Title: title, Location: loc, URL: url, Description: jd}
	}
	empJob := func(t *testing.T, id, title, loc, url string) posting.Posting {
		t.Helper()
		p := ghJob(t, id, title, loc, url)
		p.Description = jd
		return p
	}

	const sharedURL = "https://boards.greenhouse.io/acme/jobs/4012345"

	t.Run("urlTwin onto WorkedOn Digested job-board survivor stays Duplicate", func(t *testing.T) {
		l := openLedger(t)
		jb := dcJob(t, "d1", "Staff Engineer", "Remote", sharedURL)
		emp := empJob(t, "4012345", "Staff Engineer", "Remote", sharedURL)
		reconcileOne(t, l, dcBoard, t0, jb)
		if err := l.Append(ctx, ledger.Event{V: ledger.SchemaVersion, At: t0, Key: jb.Key, Status: posting.Digested}); err != nil {
			t.Fatal(err)
		}
		worked := func(copyKey, _ posting.Key) bool { return copyKey == jb.Key }
		rc := NewReconciler(l)
		rc.WorkedOn(worked)
		if _, err := rc.Reconcile(ctx, board, []posting.Posting{emp}, t1); err != nil {
			t.Fatal(err)
		}
		wantDuplicate(t, l, emp.Key, jb.Key)

		rep := annotate(t, l, t1.Add(time.Hour), NearDupOptions{WorkedOn: worked})
		if rep.WrongWayRepaired != 0 || rep.Written != 0 {
			t.Fatalf("report %+v, want WrongWayRepaired=0 Written=0", rep)
		}
		wantDuplicate(t, l, emp.Key, jb.Key)
		wantStatus(t, l, jb.Key, posting.Digested)
	})

	t.Run("crossSurvivor onto WorkedOn Digested job-board survivor stays Duplicate", func(t *testing.T) {
		l := openLedger(t)
		jb := dcJob(t, "d1", "Staff Engineer", "Remote", "")
		emp := empJob(t, "1", "Staff Engineer", "Remote", "")
		reconcileOne(t, l, dcBoard, t0, jb)
		if err := l.Append(ctx, ledger.Event{V: ledger.SchemaVersion, At: t0, Key: jb.Key, Status: posting.Digested}); err != nil {
			t.Fatal(err)
		}
		worked := func(copyKey, _ posting.Key) bool { return copyKey == jb.Key }
		rc := NewReconciler(l)
		rc.WorkedOn(worked)
		if _, err := rc.Reconcile(ctx, board, []posting.Posting{emp}, t1); err != nil {
			t.Fatal(err)
		}
		wantDuplicate(t, l, emp.Key, jb.Key)

		rep := annotate(t, l, t1.Add(time.Hour), NearDupOptions{WorkedOn: worked})
		if rep.WrongWayRepaired != 0 || rep.Written != 0 {
			t.Fatalf("report %+v, want WrongWayRepaired=0 Written=0", rep)
		}
		wantDuplicate(t, l, emp.Key, jb.Key)
		wantStatus(t, l, jb.Key, posting.Digested)
	})

	t.Run("urlTwin and crossSurvivor onto Protected Live job-board survivor stay Duplicate", func(t *testing.T) {
		for _, tc := range []struct {
			name string
			url  string
		}{
			{"urlTwin", sharedURL},
			{"crossSurvivor", ""},
		} {
			t.Run(tc.name, func(t *testing.T) {
				l := openLedger(t)
				jb := dcJob(t, "d1", "Staff Engineer", "Remote", tc.url)
				emp := empJob(t, "4012345", "Staff Engineer", "Remote", tc.url)
				reconcileOne(t, l, dcBoard, t0, jb)
				protect := func(k posting.Key) bool { return k == jb.Key }
				rc := NewReconciler(l)
				rc.Protect(protect)
				if _, err := rc.Reconcile(ctx, board, []posting.Posting{emp}, t1); err != nil {
					t.Fatal(err)
				}
				wantDuplicate(t, l, emp.Key, jb.Key)

				rep := annotate(t, l, t1.Add(time.Hour), NearDupOptions{Protected: protect})
				if rep.WrongWayRepaired != 0 || rep.Written != 0 {
					t.Fatalf("report %+v, want WrongWayRepaired=0 Written=0", rep)
				}
				wantDuplicate(t, l, emp.Key, jb.Key)
				wantStatus(t, l, jb.Key, posting.Live)
			})
		}
	})

	t.Run("chained fold onto WorkedOn Digested or Protected job-board survivor stays Duplicate", func(t *testing.T) {
		for _, tc := range []struct {
			name    string
			status  posting.Status
			protect bool
			worked  bool
		}{
			{"worked_on_digested", posting.Digested, false, true},
			{"protected", posting.Live, true, false},
		} {
			t.Run(tc.name, func(t *testing.T) {
				l := openLedger(t)
				jbRoot := ndPut(t, l, posting.Key("pg:www-linkedin-com-scrape:1"), "Acme", "Staff Engineer", "Remote", jd, t0, tc.status)
				jbMid := ndPut(t, l, posting.Key("pg:www-indeed-com-scrape:2"), "Acme", "Staff Engineer", "Remote", jd, t0, posting.Live)
				if err := l.Append(ctx, ledger.Event{
					V: ledger.SchemaVersion, At: t0, Key: jbMid, Status: posting.Duplicate,
					Annotations: map[string]string{DuplicateOfKey: string(jbRoot)},
				}); err != nil {
					t.Fatal(err)
				}
				empKey := ndPut(t, l, posting.Key("gh:acme:8"), "Acme", "Staff Engineer", "Remote", jd, t1, posting.Live)
				if err := l.Append(ctx, ledger.Event{
					V: ledger.SchemaVersion, At: t1, Key: empKey, Status: posting.Duplicate,
					Annotations: map[string]string{DuplicateOfKey: string(jbMid)},
				}); err != nil {
					t.Fatal(err)
				}
				var opt NearDupOptions
				if tc.protect {
					opt.Protected = func(k posting.Key) bool { return k == jbRoot }
				}
				if tc.worked {
					opt.WorkedOn = func(copyKey, _ posting.Key) bool { return copyKey == jbRoot }
				}
				rep := annotate(t, l, t1.Add(time.Hour), opt)
				if rep.WrongWayRepaired != 0 {
					t.Fatalf("report %+v, want WrongWayRepaired=0", rep)
				}
				wantStatus(t, l, empKey, posting.Duplicate)
			})
		}
	})

	// From PR #379, restated under survivorPolicy (#320): WorkedOn guards a
	// Digested job-board survivor, and it is asked about (survivor, employer).
	t.Run("WorkedOn Digested job-board survivor of a historical fold stays Duplicate", func(t *testing.T) {
		l := openLedger(t)
		jb := ndPut(t, l, posting.Key("dc:dice:100"), "Acme", "Staff Engineer", "Remote", jd, t0, posting.Digested)
		emp := ndPut(t, l, posting.Key("gh:acme:12345"), "Acme", "Staff Engineer", "Remote", jd, t1, posting.Live)
		if err := l.Append(ctx, ledger.Event{
			V: ledger.SchemaVersion, At: t1, Key: emp, Status: posting.Duplicate,
			Annotations: map[string]string{DuplicateOfKey: string(jb)},
			Reason:      "folded onto job board",
		}); err != nil {
			t.Fatal(err)
		}

		var gotCopy, gotSurv posting.Key
		worked := func(copyKey, survKey posting.Key) bool {
			gotCopy, gotSurv = copyKey, survKey
			return copyKey == jb
		}
		rep := annotate(t, l, t1.Add(time.Hour), NearDupOptions{WorkedOn: worked})
		if rep.WrongWayRepaired != 0 || rep.Written != 0 {
			t.Fatalf("report %+v, want WrongWayRepaired=0 Written=0", rep)
		}
		if gotCopy != jb || gotSurv != emp {
			t.Fatalf("WorkedOn called with (%s, %s), want (%s, %s)", gotCopy, gotSurv, jb, emp)
		}
		wantDuplicate(t, l, emp, jb)
		wantStatus(t, l, jb, posting.Digested)
	})
}

// When the owner marked or worked on (e.g. drafted a resume for) the digested
// LinkedIn copy, the shared survivor policy treats it as an immutable survivor
// so repairWrongWayFolds does not reopen the folded employer duplicate.
func TestNearDupRepairPreservesWorkedOnOrMarkedLinkedInCopy(t *testing.T) {
	jd := words("duty", 100)
	for _, tc := range []struct {
		name string
		opt  func(li posting.Key) NearDupOptions
	}{
		{
			name: "marked",
			opt: func(li posting.Key) NearDupOptions {
				return NearDupOptions{Protected: func(k posting.Key) bool { return k == li }}
			},
		},
		{
			name: "worked-on-drafted",
			opt: func(li posting.Key) NearDupOptions {
				return NearDupOptions{WorkedOn: func(copyKey, _ posting.Key) bool { return copyKey == li }}
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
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
				Reason: "folded onto protected/worked-on survivor",
			}); err != nil {
				t.Fatal(err)
			}

			t2 := t1.Add(time.Hour)
			rep := annotate(t, l, t2, tc.opt(liKey))
			if rep.WrongWayRepaired != 0 || rep.Duplicates != 0 || rep.Written != 0 {
				t.Fatalf("report %+v", rep)
			}
			// Employer duplicate stays folded and worked-on LinkedIn copy stays Digested.
			wantDuplicate(t, l, empKey, liKey)
			wantStatus(t, l, liKey, posting.Digested)
		})
	}
}

// RepairWrongWayFolds can be called before AnnotateNearDuplicates (with
// SkipRepair: true) so callers can read owner-work state after reopened
// employer records are visible, while remaining idempotent and guarded.
func TestRepairWrongWayFoldsExportedAndSkipRepair(t *testing.T) {
	jd := words("duty", 100)

	t.Run("reopens unprotected non-terminal fold and SkipRepair avoids double repair", func(t *testing.T) {
		l := openLedger(t)
		liKey := ndPut(t, l, posting.Key("pg:www-linkedin-com-scrape:1"), "Acme", "Staff Engineer", "Remote", jd, t0, posting.Live)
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

		t2 := t1.Add(time.Hour)
		n, err := RepairWrongWayFolds(ctx, l, t2, nil, nil, nil)
		if err != nil || n != 1 {
			t.Fatalf("RepairWrongWayFolds = %d, %v; want 1, nil", n, err)
		}
		r := wantStatus(t, l, empKey, posting.Digested)
		wantNoDupAnnotations(t, l, empKey)
		if _, has := r.Annotations[DuplicateFromKey]; has {
			t.Fatalf("duplicate_from not cleared: %v", r.Annotations)
		}

		// Calling RepairWrongWayFolds again is a zero-write no-op.
		n2, err := RepairWrongWayFolds(ctx, l, t2.Add(time.Minute), nil, nil, nil)
		if err != nil || n2 != 0 {
			t.Fatalf("second RepairWrongWayFolds = %d, %v; want 0, nil", n2, err)
		}

		// AnnotateNearDuplicates with SkipRepair: true folds the Live job-board copy onto empKey.
		rep := annotate(t, l, t2, NearDupOptions{SkipRepair: true})
		if rep.WrongWayRepaired != 0 || rep.Duplicates != 1 {
			t.Fatalf("report %+v, want WrongWayRepaired=0 Duplicates=1", rep)
		}
		wantDuplicate(t, l, liKey, empKey)
	})

	t.Run("RepairWrongWayFolds followed by AnnotateNearDuplicates appends reopen event only once", func(t *testing.T) {
		dir := t.TempDir()
		l, err := ledger.Open(dir)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = l.Close() })

		liKey := ndPut(t, l, posting.Key("pg:www-linkedin-com-scrape:1"), "Acme", "Staff Engineer", "Remote", jd, t0, posting.Live)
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

		t2 := t1.Add(time.Hour)
		n, err := RepairWrongWayFolds(ctx, l, t2, nil, nil, nil)
		if err != nil || n != 1 {
			t.Fatalf("RepairWrongWayFolds = %d, %v; want 1, nil", n, err)
		}

		// Running AnnotateNearDuplicates without SkipRepair must not append a second reopen event.
		rep := annotate(t, l, t2, NearDupOptions{})
		if rep.WrongWayRepaired != 0 || rep.Duplicates != 1 || rep.Written != 1 {
			t.Fatalf("report %+v, want WrongWayRepaired=0 Duplicates=1 Written=1", rep)
		}
		wantStatus(t, l, empKey, posting.Digested)
		wantDuplicate(t, l, liKey, empKey)

		raw, err := os.ReadFile(filepath.Join(dir, "events.jsonl"))
		if err != nil {
			t.Fatal(err)
		}
		reopens := 0
		for _, line := range strings.Split(strings.TrimSpace(string(raw)), "\n") {
			var ev ledger.Event
			if err := json.Unmarshal([]byte(line), &ev); err != nil {
				t.Fatalf("unmarshal ledger event: %v", err)
			}
			if ev.Key == empKey && strings.Contains(ev.Reason, "wrong-way fold") && strings.Contains(ev.Reason, "reopened") {
				reopens++
			}
		}
		if reopens != 1 {
			t.Fatalf("reopen events for %s = %d, want 1", empKey, reopens)
		}
	})

	t.Run("SkipRepair skips un-repaired folds inside AnnotateNearDuplicates", func(t *testing.T) {
		l := openLedger(t)
		liKey := ndPut(t, l, posting.Key("pg:www-linkedin-com-scrape:1"), "Acme", "Staff Engineer", "Remote", jd, t0, posting.Live)
		empKey := ndPut(t, l, posting.Key("gh:acme:8"), "Acme", "Staff Engineer", "Remote", jd, t1, posting.Live)
		if err := l.Append(ctx, ledger.Event{
			V: ledger.SchemaVersion, At: t1, Key: empKey, Status: posting.Duplicate,
			Annotations: map[string]string{DuplicateOfKey: string(liKey)},
		}); err != nil {
			t.Fatal(err)
		}

		rep := annotate(t, l, t1.Add(time.Hour), NearDupOptions{SkipRepair: true})
		if rep.WrongWayRepaired != 0 || rep.Written != 0 {
			t.Fatalf("report %+v, want WrongWayRepaired=0 Written=0", rep)
		}
		wantDuplicate(t, l, empKey, liKey)
	})

	t.Run("cancelled context returns error without writing", func(t *testing.T) {
		l := openLedger(t)
		liKey := ndPut(t, l, posting.Key("pg:www-linkedin-com-scrape:1"), "Acme", "Staff Engineer", "Remote", jd, t0, posting.Live)
		empKey := ndPut(t, l, posting.Key("gh:acme:8"), "Acme", "Staff Engineer", "Remote", jd, t1, posting.Live)
		if err := l.Append(ctx, ledger.Event{
			V: ledger.SchemaVersion, At: t1, Key: empKey, Status: posting.Duplicate,
			Annotations: map[string]string{DuplicateOfKey: string(liKey)},
		}); err != nil {
			t.Fatal(err)
		}
		cctx, cancel := context.WithCancel(ctx)
		cancel()
		n, err := RepairWrongWayFolds(cctx, l, t1.Add(time.Hour), nil, nil, nil)
		if !errors.Is(err, context.Canceled) || n != 0 {
			t.Fatalf("RepairWrongWayFolds(canceled) = %d, %v; want 0, context.Canceled", n, err)
		}
		wantDuplicate(t, l, empKey, liKey)
	})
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

// Wrong-way fold repair consults CanCarryOver for WorkedOn Digested job-board
// survivors: carryover-only copies reopen the folded employer posting (both
// standalone and inside AnnotateNearDuplicates when SkipRepair is false), while
// non-carryover WorkedOn and Protected copies stay fail-closed.
func TestRepairWrongWayFoldsCarryOverEligible(t *testing.T) {
	jd := words("carryover repair", 100)
	const (
		liKey  posting.Key = "pg:www-linkedin-com-scrape:1"
		empKey posting.Key = "gh:acme:8"
	)
	seedFold := func(t *testing.T, l ledger.Ledger, fromStatus posting.Status) {
		t.Helper()
		ndPut(t, l, liKey, "Acme", "Staff Engineer", "Remote", jd, t0, posting.Digested)
		ndPut(t, l, empKey, "Acme", "Staff Engineer", "Remote", jd, t1, posting.Live)
		ann := map[string]string{DuplicateOfKey: string(liKey)}
		if fromStatus != "" {
			ann[DuplicateFromKey] = string(fromStatus)
		}
		if err := l.Append(ctx, ledger.Event{
			V: ledger.SchemaVersion, At: t1, Key: empKey, Status: posting.Duplicate,
			Annotations: ann, Reason: "historical wrong-way fold",
		}); err != nil {
			t.Fatal(err)
		}
	}

	worked := func(copyKey, _ posting.Key) bool { return copyKey == liKey }
	canCarry := func(copyKey, _ posting.Key) bool { return copyKey == liKey }
	noCarry := func(_, _ posting.Key) bool { return false }
	protectJB := func(k posting.Key) bool { return k == liKey }

	t.Run("standalone RepairWrongWayFolds reopens carryover-only fold", func(t *testing.T) {
		l := openLedger(t)
		seedFold(t, l, "")
		n, err := RepairWrongWayFolds(ctx, l, t1.Add(time.Hour), nil, worked, canCarry)
		if err != nil || n != 1 {
			t.Fatalf("RepairWrongWayFolds = %d, %v; want 1, nil", n, err)
		}
		wantStatus(t, l, empKey, posting.Live)
		wantStatus(t, l, liKey, posting.Digested)
	})

	t.Run("standalone RepairWrongWayFolds stays closed when CanCarryOver is nil, false, or Protected", func(t *testing.T) {
		for _, tc := range []struct {
			name    string
			protect func(posting.Key) bool
			carry   func(copy, survivor posting.Key) bool
		}{
			{"nil_canCarryOver", nil, nil},
			{"false_canCarryOver", nil, noCarry},
			{"protected_overrides_canCarryOver", protectJB, canCarry},
		} {
			t.Run(tc.name, func(t *testing.T) {
				l := openLedger(t)
				seedFold(t, l, "")
				n, err := RepairWrongWayFolds(ctx, l, t1.Add(time.Hour), tc.protect, worked, tc.carry)
				if err != nil || n != 0 {
					t.Fatalf("RepairWrongWayFolds = %d, %v; want 0, nil", n, err)
				}
				wantDuplicate(t, l, empKey, liKey)
			})
		}
	})

	t.Run("AnnotateNearDuplicates with SkipRepair false reopens and completes carryover", func(t *testing.T) {
		l := openLedger(t)
		seedFold(t, l, posting.Digested)
		carried := 0
		rep := annotate(t, l, t1.Add(time.Hour), NearDupOptions{
			WorkedOn:     worked,
			CanCarryOver: canCarry,
			CarryOver: func(copyKey, survKey posting.Key) bool {
				if copyKey == liKey && survKey == empKey {
					carried++
					return true
				}
				return false
			},
		})
		if rep.WrongWayRepaired != 1 || rep.DigestedBoardCarriedOver != 1 || rep.DigestedBoardDuplicates != 1 || carried != 1 {
			t.Fatalf("report %+v carried=%d, want WrongWayRepaired=1 CarriedOver=1 Duplicates=1 carried=1", rep, carried)
		}
		wantStatus(t, l, empKey, posting.Digested)
		wantDuplicate(t, l, liKey, empKey)
	})
}
