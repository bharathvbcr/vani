package pipeline

import (
	"context"
	"errors"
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

// An employer posting folded under a Digested job-board survivor stays folded:
// repairWrongWayFolds matches identityTier's survivor boundary so settled
// job-board copies do not end up alongside reopened active employer duplicates.
func TestNearDupRepairSkipsDigestedBoardSurvivor(t *testing.T) {
	jd := words("duty", 100)
	l := openLedger(t)
	liKey := ndPut(t, l, posting.Key("pg:www-linkedin-com-scrape:1"), "Acme", "Staff Engineer", "Remote", jd, t0, posting.Digested)
	empKey := ndPut(t, l, posting.Key("gh:acme:8"), "Acme", "Staff Engineer", "Remote", jd, t1, posting.Live)
	if err := l.Append(ctx, ledger.Event{
		V: ledger.SchemaVersion, At: t1, Key: empKey, Status: posting.Duplicate,
		Annotations: map[string]string{DuplicateOfKey: string(liKey), AnnDupMethod: DupMethodShingle, AnnDupScore: "1.00"},
		Reason:      "folded under digested job board",
	}); err != nil {
		t.Fatal(err)
	}

	carryCalls := 0
	t2 := t1.Add(time.Hour)
	rep := annotate(t, l, t2, NearDupOptions{
		CarryOver: func(posting.Key, posting.Key) bool { carryCalls++; return true },
	})
	if rep.WrongWayRepaired != 0 || rep.Written != 0 || rep.Duplicates != 0 {
		t.Fatalf("report %+v, want zero repairs and zero writes", rep)
	}
	if carryCalls != 0 {
		t.Fatalf("CarryOver called %d times for Digested survivor, want 0", carryCalls)
	}
	wantDuplicate(t, l, empKey, liKey)
	wantStatus(t, l, liKey, posting.Digested)
}

// When the owner marked or worked on a job-board survivor (Live or Digested)
// without successful carryover, repairWrongWayFolds leaves the employer
// duplicate folded so no second active copy is created. When a Live job-board
// survivor is WorkedOn (not Protected) and CarryOver succeeds, repair reopens
// the employer posting and folds the job-board copy onto it.
func TestNearDupRepairRespectsProtectionAndCarryOver(t *testing.T) {
	jd := words("duty", 100)
	t.Run("skips reopening when survivor is Protected or WorkedOn without carryover", func(t *testing.T) {
		for _, tc := range []struct {
			name   string
			survSt posting.Status
			opt    func(li, emp posting.Key, carryCalls *int) NearDupOptions
		}{
			{
				name:   "live-protected",
				survSt: posting.Live,
				opt: func(li, _ posting.Key, carryCalls *int) NearDupOptions {
					return NearDupOptions{
						Protected: func(k posting.Key) bool { return k == li },
						CarryOver: func(posting.Key, posting.Key) bool { *carryCalls++; return true },
					}
				},
			},
			{
				name:   "live-worked-on-nil-carryover",
				survSt: posting.Live,
				opt: func(li, emp posting.Key, _ *int) NearDupOptions {
					return NearDupOptions{
						WorkedOn: func(copyKey, survKey posting.Key) bool { return copyKey == li && survKey == emp },
					}
				},
			},
			{
				name:   "live-worked-on-carryover-false",
				survSt: posting.Live,
				opt: func(li, emp posting.Key, carryCalls *int) NearDupOptions {
					return NearDupOptions{
						WorkedOn:  func(copyKey, survKey posting.Key) bool { return copyKey == li && survKey == emp },
						CarryOver: func(copyKey, survKey posting.Key) bool { *carryCalls++; return false },
					}
				},
			},
			{
				name:   "digested-protected",
				survSt: posting.Digested,
				opt: func(li, _ posting.Key, carryCalls *int) NearDupOptions {
					return NearDupOptions{
						Protected: func(k posting.Key) bool { return k == li },
						CarryOver: func(posting.Key, posting.Key) bool { *carryCalls++; return true },
					}
				},
			},
			{
				name:   "digested-worked-on",
				survSt: posting.Digested,
				opt: func(li, _ posting.Key, carryCalls *int) NearDupOptions {
					return NearDupOptions{
						WorkedOn:  func(copyKey, _ posting.Key) bool { return copyKey == li },
						CarryOver: func(posting.Key, posting.Key) bool { *carryCalls++; return true },
					}
				},
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				l := openLedger(t)
				liKey := ndPut(t, l, posting.Key("pg:www-linkedin-com-scrape:1"), "Acme", "Staff Engineer", "Remote", jd, t0, tc.survSt)
				empKey := ndPut(t, l, posting.Key("gh:acme:8"), "Acme", "Staff Engineer", "Remote", jd, t1, posting.Live)
				if err := l.Append(ctx, ledger.Event{
					V: ledger.SchemaVersion, At: t1, Key: empKey, Status: posting.Duplicate,
					Annotations: map[string]string{
						DuplicateOfKey:   string(liKey),
						DuplicateFromKey: string(posting.Live),
						AnnDupMethod:     DupMethodShingle,
						AnnDupScore:      "1.00",
					},
					Reason: "historical wrong-way fold",
				}); err != nil {
					t.Fatal(err)
				}

				carryCalls := 0
				rep := annotate(t, l, t1.Add(time.Hour), tc.opt(liKey, empKey, &carryCalls))
				if rep.WrongWayRepaired != 0 || rep.Written != 0 || rep.Duplicates != 0 {
					t.Fatalf("report %+v, want zero repairs/writes", rep)
				}
				if tc.name == "live-worked-on-carryover-false" {
					if carryCalls != 1 {
						t.Fatalf("CarryOver calls = %d, want 1", carryCalls)
					}
				} else if carryCalls != 0 {
					t.Fatalf("CarryOver calls = %d, want 0", carryCalls)
				}
				wantDuplicate(t, l, empKey, liKey)
				wantStatus(t, l, liKey, tc.survSt)
			})
		}
	})

	t.Run("reopens when live survivor is WorkedOn and CarryOver succeeds", func(t *testing.T) {
		l := openLedger(t)
		liKey := ndPut(t, l, posting.Key("pg:www-linkedin-com-scrape:1"), "Acme", "Staff Engineer", "Remote", jd, t0, posting.Live)
		empKey := ndPut(t, l, posting.Key("gh:acme:8"), "Acme", "Staff Engineer", "Remote", jd, t1, posting.Live)
		if err := l.Append(ctx, ledger.Event{
			V: ledger.SchemaVersion, At: t1, Key: empKey, Status: posting.Duplicate,
			Annotations: map[string]string{DuplicateOfKey: string(liKey), AnnDupMethod: DupMethodShingle, AnnDupScore: "1.00"},
			Reason:      "historical wrong-way fold",
		}); err != nil {
			t.Fatal(err)
		}

		carryCalls := 0
		rep := annotate(t, l, t1.Add(time.Hour), NearDupOptions{
			WorkedOn: func(copyKey, survKey posting.Key) bool { return copyKey == liKey && survKey == empKey },
			CarryOver: func(copyKey, survKey posting.Key) bool {
				carryCalls++
				return copyKey == liKey && survKey == empKey
			},
		})
		if rep.WrongWayRepaired != 1 || rep.Duplicates != 1 || carryCalls != 1 {
			t.Fatalf("report %+v carryCalls=%d", rep, carryCalls)
		}
		wantStatus(t, l, empKey, posting.Live)
		wantNoDupAnnotations(t, l, empKey)
		wantDuplicate(t, l, liKey, empKey)
	})

	t.Run("skips chain ending in Digested or Protected job-board survivor", func(t *testing.T) {
		for _, tc := range []struct {
			name string
			st   posting.Status
			prot bool
		}{
			{"chain-to-digested", posting.Digested, false},
			{"chain-to-protected-live", posting.Live, true},
		} {
			t.Run(tc.name, func(t *testing.T) {
				l := openLedger(t)
				rootBoard := ndPut(t, l, posting.Key("pg:www-linkedin-com-scrape:1"), "Acme", "Staff Engineer", "Remote", jd, t0, tc.st)
				midBoard := ndPut(t, l, posting.Key("pg:www-indeed-com-scrape:2"), "Acme", "Staff Engineer", "Remote", jd, t0, posting.Live)
				if err := l.Append(ctx, ledger.Event{
					V: ledger.SchemaVersion, At: t0, Key: midBoard, Status: posting.Duplicate,
					Annotations: map[string]string{DuplicateOfKey: string(rootBoard)},
				}); err != nil {
					t.Fatal(err)
				}
				empKey := ndPut(t, l, posting.Key("gh:acme:8"), "Acme", "Staff Engineer", "Remote", jd, t1, posting.Live)
				if err := l.Append(ctx, ledger.Event{
					V: ledger.SchemaVersion, At: t1, Key: empKey, Status: posting.Duplicate,
					Annotations: map[string]string{DuplicateOfKey: string(midBoard)},
				}); err != nil {
					t.Fatal(err)
				}
				opt := NearDupOptions{}
				if tc.prot {
					opt.Protected = func(k posting.Key) bool { return k == rootBoard }
				}
				rep := annotate(t, l, t1.Add(time.Hour), opt)
				if rep.WrongWayRepaired != 0 {
					t.Fatalf("report %+v, want WrongWayRepaired=0", rep)
				}
				wantStatus(t, l, empKey, posting.Duplicate)
			})
		}
	})
}

// An employer posting folded onto a Digested or Protected job-board survivor
// (including via exact-identity urlTwin or crossSurvivor) stays Duplicate after
// Stage 7 runs: repair uses the same identityTier precedence as exact-identity.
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

	t.Run("urlTwin onto Digested job-board survivor stays Duplicate", func(t *testing.T) {
		l := openLedger(t)
		jb := dcJob(t, "d1", "Staff Engineer", "Remote", sharedURL)
		emp := empJob(t, "4012345", "Staff Engineer", "Remote", sharedURL)
		reconcileOne(t, l, dcBoard, t0, jb)
		if err := l.Append(ctx, ledger.Event{V: ledger.SchemaVersion, At: t0, Key: jb.Key, Status: posting.Digested}); err != nil {
			t.Fatal(err)
		}
		reconcileOne(t, l, board, t1, emp)
		wantDuplicate(t, l, emp.Key, jb.Key)

		rep := annotate(t, l, t1.Add(time.Hour), NearDupOptions{})
		if rep.WrongWayRepaired != 0 || rep.Written != 0 {
			t.Fatalf("report %+v, want WrongWayRepaired=0 Written=0", rep)
		}
		wantDuplicate(t, l, emp.Key, jb.Key)
		wantStatus(t, l, jb.Key, posting.Digested)
	})

	t.Run("crossSurvivor onto Digested job-board survivor stays Duplicate", func(t *testing.T) {
		l := openLedger(t)
		jb := dcJob(t, "d1", "Staff Engineer", "Remote", "")
		emp := empJob(t, "1", "Staff Engineer", "Remote", "")
		reconcileOne(t, l, dcBoard, t0, jb)
		if err := l.Append(ctx, ledger.Event{V: ledger.SchemaVersion, At: t0, Key: jb.Key, Status: posting.Digested}); err != nil {
			t.Fatal(err)
		}
		reconcileOne(t, l, board, t1, emp)
		wantDuplicate(t, l, emp.Key, jb.Key)

		rep := annotate(t, l, t1.Add(time.Hour), NearDupOptions{})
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

	t.Run("chained fold onto Digested or Protected job-board survivor stays Duplicate", func(t *testing.T) {
		for _, tc := range []struct {
			name    string
			status  posting.Status
			protect bool
		}{
			{"digested", posting.Digested, false},
			{"protected", posting.Live, true},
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
				var protect func(posting.Key) bool
				if tc.protect {
					protect = func(k posting.Key) bool { return k == jbRoot }
				}
				rep := annotate(t, l, t1.Add(time.Hour), NearDupOptions{Protected: protect})
				if rep.WrongWayRepaired != 0 {
					t.Fatalf("report %+v, want WrongWayRepaired=0", rep)
				}
				wantStatus(t, l, empKey, posting.Duplicate)
			})
		}
	})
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
		n, err := RepairWrongWayFolds(ctx, l, t2, nil)
		if err != nil || n != 1 {
			t.Fatalf("RepairWrongWayFolds = %d, %v; want 1, nil", n, err)
		}
		r := wantStatus(t, l, empKey, posting.Digested)
		wantNoDupAnnotations(t, l, empKey)
		if _, has := r.Annotations[DuplicateFromKey]; has {
			t.Fatalf("duplicate_from not cleared: %v", r.Annotations)
		}

		// Calling RepairWrongWayFolds again is a zero-write no-op.
		n2, err := RepairWrongWayFolds(ctx, l, t2.Add(time.Minute), nil)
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
		n, err := RepairWrongWayFolds(cctx, l, t1.Add(time.Hour), nil)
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
