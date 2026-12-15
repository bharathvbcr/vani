package main

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/bharathvbcr/Vani/internal/eval"
	"github.com/bharathvbcr/Vani/internal/ledger"
	"github.com/bharathvbcr/Vani/internal/letterstore"
	"github.com/bharathvbcr/Vani/internal/manualtriage"
	"github.com/bharathvbcr/Vani/internal/marks"
	"github.com/bharathvbcr/Vani/internal/pipeline"
	"github.com/bharathvbcr/Vani/internal/posting"
)

// TestWorkedOnProtectsAllBrowsableStatuses verifies end-to-end that unmarked
// Triaged, Unsure, Scored, and Explained copies with notes, eval labels,
// resumes, or cover letters stay open across RepairWrongWayFolds and
// AnnotateNearDuplicates, and fail closed when stores are unreadable.
func TestWorkedOnProtectsAllBrowsableStatuses(t *testing.T) {
	t0 := time.Date(2026, 12, 10, 10, 0, 0, 0, time.UTC)
	t1 := t0.Add(time.Hour)
	statuses := []posting.Status{posting.Triaged, posting.Unsure, posting.Scored, posting.Explained}

	workKinds := []struct {
		name  string
		setup func(t *testing.T, state string, copyKey posting.Key)
	}{
		{
			name: "note",
			setup: func(t *testing.T, state string, copyKey posting.Key) {
				if _, err := marks.SetNote(marks.Dir(state), copyKey, "promising team", t1); err != nil {
					t.Fatal(err)
				}
			},
		},
		{
			name: "eval_label",
			setup: func(t *testing.T, state string, copyKey posting.Key) {
				putEntry(t, state, eval.Entry{Key: copyKey, Labels: map[string]string{eval.WouldApply: "yes"}, Source: eval.SourceManual})
			},
		},
		{
			name: "resume",
			setup: func(t *testing.T, state string, copyKey posting.Key) {
				rvSave(t, state, string(copyKey), nil)
			},
		},
		{
			name: "cover_letter",
			setup: func(t *testing.T, state string, copyKey posting.Key) {
				st, err := letterstore.Open(state)
				if err != nil {
					t.Fatal(err)
				}
				if _, err := st.Save(context.Background(), string(copyKey), "Letter for Acme.", "", nil); err != nil {
					t.Fatal(err)
				}
			},
		},
	}

	for _, st := range statuses {
		for _, wk := range workKinds {
			t.Run(string(st)+"_"+wk.name, func(t *testing.T) {
				state := t.TempDir()
				led, err := ledger.Open(filepath.Join(state, "ledger"))
				if err != nil {
					t.Fatal(err)
				}
				defer led.Close()

				jd := neardupTestJD("browsable-work-" + string(st) + "-" + wk.name)
				surv := posting.Posting{Key: "gh:acme:100", ATS: posting.Greenhouse, Company: "Acme", Title: "Senior ML Engineer", Location: "Remote", Description: jd}
				copyP := posting.Posting{Key: "dc:dice:200", ATS: posting.Dice, Company: "Acme", Title: "Senior ML Engineer", Location: "Remote", Description: jd}
				neardupSeedPosting(t, led, surv, posting.Digested, t0)
				neardupSeedPosting(t, led, copyP, st, t1)

				wk.setup(t, state, copyP.Key)

				w := readWorkedOn(state, led.All(), nil).withBodies(led.Get)
				repaired, err := pipeline.RepairWrongWayFolds(context.Background(), led, t1.Add(time.Minute), nil, w.protects, w.canCarryOver)
				if err != nil {
					t.Fatal(err)
				}
				if repaired != 0 {
					t.Fatalf("repaired = %d, want 0", repaired)
				}
				rep, err := pipeline.AnnotateNearDuplicates(context.Background(), led, t1.Add(2*time.Minute), pipeline.NearDupOptions{
					WorkedOn:     w.protects,
					CanCarryOver: w.canCarryOver,
					CarryOver:    w.carryOver,
					SkipRepair:   true,
				})
				if err != nil {
					t.Fatal(err)
				}
				if rep.DigestedBoardKept != 1 || rep.Duplicates != 0 {
					t.Fatalf("report = %+v, want DigestedBoardKept=1 Duplicates=0", rep)
				}
				got, _ := led.Get(copyP.Key)
				if got.Status != st {
					t.Fatalf("copy status = %s, want %s (kept open)", got.Status, st)
				}
			})
		}
	}

	t.Run("unreadable store fails closed for Unsure copy", func(t *testing.T) {
		state := t.TempDir()
		led, err := ledger.Open(filepath.Join(state, "ledger"))
		if err != nil {
			t.Fatal(err)
		}
		defer led.Close()

		jd := neardupTestJD("unreadable-unsure")
		surv := posting.Posting{Key: "gh:acme:100", ATS: posting.Greenhouse, Company: "Acme", Title: "Senior ML Engineer", Location: "Remote", Description: jd}
		copyP := posting.Posting{Key: "dc:dice:200", ATS: posting.Dice, Company: "Acme", Title: "Senior ML Engineer", Location: "Remote", Description: jd}
		neardupSeedPosting(t, led, surv, posting.Digested, t0)
		neardupSeedPosting(t, led, copyP, posting.Unsure, t1)

		// Corrupt marks.jsonl with a line containing no readable posting key.
		writeStoreFile(t, filepath.Join(marks.Dir(state), marksFile), `{"not_a_key":true}`+"\n")

		w := readWorkedOn(state, led.All(), nil).withBodies(led.Get)
		rep, err := pipeline.AnnotateNearDuplicates(context.Background(), led, t1.Add(time.Minute), pipeline.NearDupOptions{
			WorkedOn:     w.protects,
			CanCarryOver: w.canCarryOver,
			CarryOver:    w.carryOver,
		})
		if err != nil {
			t.Fatal(err)
		}
		if rep.DigestedBoardKept != 1 || rep.Duplicates != 0 {
			t.Fatalf("report = %+v, want DigestedBoardKept=1 Duplicates=0", rep)
		}
		got, _ := led.Get(copyP.Key)
		if got.Status != posting.Unsure {
			t.Fatalf("copy status = %s, want Unsure", got.Status)
		}
		note := w.note()
		if !strings.Contains(note, "no browsable posting demoted: marks") {
			t.Fatalf("note = %q, want browsable wording naming marks", note)
		}
		if strings.Contains(note, string(copyP.Key)) || strings.Contains(note, string(surv.Key)) {
			t.Fatalf("note %q leaked a posting key", note)
		}
	})
}

// TestWorkedOnBrowsableManualTriageWaitsThenCarriesOver verifies that an
// unmarked browsable job-board copy with only a current manual triage reading
// waits while its employer survivor is Live, then transfers the reading via
// CarryOver and folds with duplicate_from set once the employer is Digested.
func TestWorkedOnBrowsableManualTriageWaitsThenCarriesOver(t *testing.T) {
	t0 := time.Date(2026, 12, 10, 10, 0, 0, 0, time.UTC)
	t1 := t0.Add(time.Hour)

	for _, st := range []posting.Status{posting.Triaged, posting.Unsure, posting.Scored, posting.Explained} {
		t.Run(string(st), func(t *testing.T) {
			state := t.TempDir()
			led, err := ledger.Open(filepath.Join(state, "ledger"))
			if err != nil {
				t.Fatal(err)
			}
			defer led.Close()

			jd := neardupTestJD("browsable-carry-" + string(st))
			surv := posting.Posting{Key: "gh:acme:100", ATS: posting.Greenhouse, Company: "Acme", Title: "Senior ML Engineer", Location: "Remote", Description: jd}
			copyP := posting.Posting{Key: "dc:dice:200", ATS: posting.Dice, Company: "Acme", Title: "Senior ML Engineer", Location: "Remote", Description: jd}
			neardupSeedPosting(t, led, surv, posting.Live, t0)
			neardupSeedPosting(t, led, copyP, st, t1)

			orig := manualtriage.Reading{
				Key:    copyP.Key,
				Slots:  map[string]string{"role_fit": "strong_fit", "seniority": "senior", "sponsorship": "not_stated", "work_mode": "remote"},
				Model:  rtSonnet,
				At:     t1,
				Text:   manualtriage.TextSHA256(copyP),
				Prompt: manualtriage.PromptSHA256("test-prompt"),
			}
			if err := manualtriage.Set(manualtriage.Dir(state), orig); err != nil {
				t.Fatal(err)
			}

			// While employer is Live, the browsable copy waits without carrying over or folding.
			w1 := readWorkedOn(state, led.All(), nil).withBodies(led.Get)
			rep1, err := pipeline.AnnotateNearDuplicates(context.Background(), led, t1.Add(time.Minute), pipeline.NearDupOptions{
				WorkedOn:     w1.protects,
				CanCarryOver: w1.canCarryOver,
				CarryOver:    w1.carryOver,
			})
			if err != nil {
				t.Fatal(err)
			}
			if rep1.DigestedBoardWaiting != 1 || rep1.DigestedBoardCarriedOver != 0 || rep1.Duplicates != 0 {
				t.Fatalf("waiting run report = %+v, want DigestedBoardWaiting=1 CarriedOver=0 Duplicates=0", rep1)
			}
			if got, _ := led.Get(copyP.Key); got.Status != st {
				t.Fatalf("copy status while waiting = %s, want %s", got.Status, st)
			}

			// Employer reaches Digested -> reading carries over and copy folds with duplicate_from.
			if err := led.Append(context.Background(), ledger.Event{
				V: ledger.SchemaVersion, At: t1.Add(2 * time.Minute), Key: surv.Key,
				Status: posting.Digested, Reason: "digested",
			}); err != nil {
				t.Fatal(err)
			}
			w2 := readWorkedOn(state, led.All(), nil).withBodies(led.Get)
			rep2, err := pipeline.AnnotateNearDuplicates(context.Background(), led, t1.Add(3*time.Minute), pipeline.NearDupOptions{
				WorkedOn:     w2.protects,
				CanCarryOver: w2.canCarryOver,
				CarryOver:    w2.carryOver,
			})
			if err != nil {
				t.Fatal(err)
			}
			if rep2.DigestedBoardCarriedOver != 1 || rep2.DigestedBoardDuplicates != 1 || rep2.DigestedBoardKept != 0 {
				t.Fatalf("handoff run report = %+v, want CarriedOver=1 Duplicates=1 Kept=0", rep2)
			}
			got, _ := led.Get(copyP.Key)
			if got.Status != posting.Duplicate || got.Annotations[pipeline.DuplicateOfKey] != string(surv.Key) || got.Annotations[pipeline.DuplicateFromKey] != string(st) {
				t.Fatalf("folded copy = status=%s dup_of=%q dup_from=%q, want Duplicate of %s from %s",
					got.Status, got.Annotations[pipeline.DuplicateOfKey], got.Annotations[pipeline.DuplicateFromKey], surv.Key, st)
			}
			stored := rtStored(t, state)
			if rd, ok := stored[surv.Key]; !ok || rd.Slots["role_fit"] != "strong_fit" {
				t.Fatalf("survivor reading = %+v (ok=%v), want carried-over strong_fit", rd, ok)
			}
		})
	}
}
