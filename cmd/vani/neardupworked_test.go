package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/bharathvbcr/Vani/internal/config"
	"github.com/bharathvbcr/Vani/internal/eval"
	"github.com/bharathvbcr/Vani/internal/ledger"
	"github.com/bharathvbcr/Vani/internal/letterstore"
	"github.com/bharathvbcr/Vani/internal/manualtriage"
	"github.com/bharathvbcr/Vani/internal/marks"
	"github.com/bharathvbcr/Vani/internal/pipeline"
	"github.com/bharathvbcr/Vani/internal/posting"
	"github.com/bharathvbcr/Vani/internal/sources"
)

// Each store of the owner's work protects the postings it names, and only
// those; an empty state directory protects nothing and every check ran.
func TestWorkedOnReadsEachStoreOfTheOwnersWork(t *testing.T) {
	state := t.TempDir()
	at := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	if w := readWorkedOn(state, nil, nil); w.protects("dc:dice:x", noSurvivor) || w.note() != "" {
		t.Fatalf("an empty state protected a posting (note %q)", w.note())
	}
	if _, err := marks.SetMark(marks.Dir(state), "dc:dice:marked", marks.Saved, at); err != nil {
		t.Fatal(err)
	}
	if _, err := marks.SetNote(marks.Dir(state), "dc:dice:noted", "a note", at); err != nil {
		t.Fatal(err)
	}
	putEntry(t, state, eval.Entry{Key: "dc:dice:labelled", Labels: map[string]string{eval.WouldApply: "yes"}, Source: eval.SourceManual})
	rvSave(t, state, "dc:dice:resume", nil)
	st, err := letterstore.Open(state)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.Save(context.Background(), "dc:dice:letter", "Letter for Acme.", "", nil); err != nil {
		t.Fatal(err)
	}
	w := readWorkedOn(state, nil, nil)
	for _, k := range []posting.Key{"dc:dice:marked", "dc:dice:noted", "dc:dice:labelled", "dc:dice:resume", "dc:dice:letter"} {
		if !w.protects(k, noSurvivor) {
			t.Errorf("%s is not protected", k)
		}
	}
	for _, k := range []posting.Key{"dc:dice:untouched", "gh:acme:1"} {
		if w.protects(k, noSurvivor) {
			t.Errorf("%s is protected", k)
		}
	}
	if n := w.note(); n != "" {
		t.Fatalf("note %q", n)
	}
}

// A line its store does not read but that names a posting key protects that
// posting and is counted, and the store is not failed: an older schema
// version, a store whose own reader refuses it (marks without their lock), a
// manual triage line its reader rejects. Other postings are not protected and
// the note stays empty: nothing of the owner's could be hidden.
func TestWorkedOnToleratesLinesThatNameAPosting(t *testing.T) {
	for _, tc := range []struct {
		name          string
		break_        func(t *testing.T, state string)
		want          []posting.Key
		wantTolerated string
	}{
		{"marks without their lock", func(t *testing.T, state string) {
			writeStoreFile(t, filepath.Join(marks.Dir(state), "marks.jsonl"), "{\"v\":1,\"key\":\"gh:acme:1\",\"mark\":\"saved\"}\n")
		}, []posting.Key{"gh:acme:1"}, "marks: read by key"},
		{"a label line of another schema version", func(t *testing.T, state string) {
			putEntry(t, state, eval.Entry{Key: "gh:acme:1", Labels: map[string]string{eval.WouldApply: "yes"}, Source: eval.SourceManual})
			appendStoreFile(t, filepath.Join(state, "eval", "labels", "labels.jsonl"), "{\"v\":99,\"key\":\"dc:dice:7\",\"future\":true}\n")
		}, []posting.Key{"gh:acme:1", "dc:dice:7"}, "labels: 1 line(s) read by key"},
		{"a manual triage line its reader rejects", func(t *testing.T, state string) {
			writeStoreFile(t, manualtriage.File(manualtriage.Dir(state)), "{\"v\":1,\"key\":\"dc:dice:3\",\"op\":\"unknown\"}\n{\"v\":1,\"key\":\"dc:dice:4\",\"op\":\"unknown\"}\n")
		}, []posting.Key{"dc:dice:3", "dc:dice:4"}, "manual triage: read by key"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			state := t.TempDir()
			tc.break_(t, state)
			w := readWorkedOn(state, nil, nil)
			for _, k := range tc.want {
				if !w.protects(k, noSurvivor) {
					t.Errorf("%s is not protected", k)
				}
			}
			if w.protects("dc:dice:untouched", noSurvivor) {
				t.Error("a posting no store names is protected")
			}
			if n := w.note(); n != "" {
				t.Fatalf("note %q: a tolerated line is not a check that could not run", n)
			}
			if got := w.tolerated(); got != tc.wantTolerated {
				t.Fatalf("tolerated %q, want %q", got, tc.wantTolerated)
			}
		})
	}
}

// A line whose posting key cannot be read, or a file over its bound, could
// hide the owner's work on any posting: every posting is protected and the
// note names the store, never quoting it, so it cannot carry a posting key.
// (The cases that need a file mode the owner cannot read are in
// neardupworked_unix_test.go.)
func TestWorkedOnUnreadableStoreProtectsEverything(t *testing.T) {
	for _, tc := range []struct {
		name   string
		break_ func(t *testing.T, state string)
		want   string
	}{
		{"a label line with no readable key", func(t *testing.T, state string) {
			putEntry(t, state, eval.Entry{Key: "gh:acme:1", Labels: map[string]string{eval.WouldApply: "yes"}, Source: eval.SourceManual})
			appendStoreFile(t, filepath.Join(state, "eval", "labels", "labels.jsonl"), "{\"key\":\"gh:acme:1\",torn\n")
		}, "demoted: labels: 1 line(s) without a readable posting key"},
		{"a marks line with no key", func(t *testing.T, state string) {
			writeStoreFile(t, filepath.Join(marks.Dir(state), "marks.jsonl"), "{\"key\":\"gh:acme:1\"}\n{}\n")
		}, "demoted: marks: 1 line(s) without a readable posting key"},
		{"a key that is no posting key", func(t *testing.T, state string) {
			writeStoreFile(t, manualtriage.File(manualtriage.Dir(state)), "{\"key\":\"not a key\",\"op\":\"x\"}\n")
		}, "demoted: manual triage: 1 line(s) without a readable posting key"},
		{"labels over their bound", func(t *testing.T, state string) {
			putEntry(t, state, eval.Entry{Key: "gh:acme:1", Labels: map[string]string{eval.WouldApply: "yes"}, Source: eval.SourceManual})
			if err := os.Truncate(filepath.Join(state, "eval", "labels", "labels.jsonl"), maxLabelsFileBytes+1); err != nil {
				t.Fatal(err)
			}
		}, "demoted: labels"},
		{"marks over their bound, read by key", func(t *testing.T, state string) {
			p := filepath.Join(marks.Dir(state), "marks.jsonl")
			writeStoreFile(t, p, "")
			if err := os.Truncate(p, marks.MaxFileBytes+1); err != nil {
				t.Fatal(err)
			}
		}, "demoted: marks"},
		{"more lines than the bound", func(t *testing.T, state string) {
			writeStoreFile(t, filepath.Join(marks.Dir(state), "marks.jsonl"), strings.Repeat("\n", maxKeyedLines+1))
		}, "demoted: marks"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			state := t.TempDir()
			tc.break_(t, state)
			w := readWorkedOn(state, nil, nil)
			if !w.protects("dc:dice:anything", noSurvivor) || !w.protects("gh:acme:2", noSurvivor) {
				t.Fatal("an unreadable store let a posting through")
			}
			n := w.note()
			if !strings.Contains(n, "no browsable posting demoted") || !strings.Contains(n, tc.want) {
				t.Fatalf("note %q, want it to name %q", n, tc.want)
			}
			if strings.Contains(n, "acme:1") {
				t.Fatalf("note %q quotes a posting key", n)
			}
		})
	}
}

func writeStoreFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

func appendStoreFile(t *testing.T, path, content string) {
	t.Helper()
	f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if _, err := f.WriteString(content); err != nil {
		t.Fatal(err)
	}
}

// The summary carries the stage's new counters and the unread note, and the
// run report treats an owner's-work check that could not run as needing
// attention.
func TestNearDupSummaryCarriesDigestedBoardCounts(t *testing.T) {
	s := summarizeNearDup(pipeline.NearDupReport{Records: 9, Subjects: 7, Examined: 7, DigestedBoardSubjects: 2,
		DigestedEmployerSubjects: 3, DigestedEmployerDuplicates: 2, DigestedEmployerKept: 1, DigestedEmployerWaiting: 4,
		Duplicates: 5, DigestedBoardDuplicates: 1, DigestedBoardCarriedOver: 1, DigestedBoardKept: 1, DigestedBoardWaiting: 3, PlaceWidened: 2,
		PlaceFitWidened: 1, CompanyWidened: 2, TextWidened: 1, TitleWidened: 1, AgencyFolds: 6, ExcerptFolds: 7, TwoSidedBodyFolds: 10, SnippetFolds: 11, MetaFolds: 12, ExactRoleRescued: 8,
		RelatedCapped: 4, RelatedSkipped: 5, WrongWayRepaired: 9}, nil)
	if s.Subjects != 7 || s.DigestedBoardSubjects != 2 || s.DigestedBoardDuplicates != 1 || s.DigestedBoardCarriedOver != 1 || s.DigestedBoardKept != 1 || s.DigestedBoardWaiting != 3 || s.PlaceWidened != 2 {
		t.Fatalf("summary %+v", s)
	}
	if s.DigestedEmployerSubjects != 3 || s.DigestedEmployerDuplicates != 2 || s.DigestedEmployerKept != 1 || s.DigestedEmployerWaiting != 4 {
		t.Fatalf("digested employer counts %+v", s)
	}
	if s.PlaceFitWidened != 1 || s.CompanyWidened != 2 || s.TextWidened != 1 || s.TitleWidened != 1 || s.AgencyFolds != 6 || s.ExcerptFolds != 7 || s.TwoSidedBodyFolds != 10 || s.SnippetFolds != 11 || s.MetaFolds != 12 || s.ExactRoleRescued != 8 || s.RelatedCapped != 4 || s.RelatedSkipped != 5 || s.WrongWayRepaired != 9 {
		t.Fatalf("widened counts %+v", s)
	}
	b, err := json.Marshal(s)
	if err != nil {
		t.Fatal(err)
	}
	for _, k := range []string{`"digested_board_carried_over":1`, `"place_fit_widened":1`, `"company_widened":2`, `"text_widened":1`, `"title_widened":1`, `"agency_folds":6`, `"excerpt_folds":7`, `"two_sided_body_folds":10`, `"snippet_folds":11`, `"meta_folds":12`, `"exact_role_rescued":8`, `"related_capped":4`, `"related_skipped":5`, `"wrong_way_repaired":9`,
		`"digested_employer_subjects":3`, `"digested_employer_duplicates":2`, `"digested_employer_kept":1`, `"digested_employer_waiting":4`} {
		if !strings.Contains(string(b), k) {
			t.Fatalf("%s missing from %s", k, b)
		}
	}
	rec := histRec(1, outcomeOK)
	rec.NearDup = s
	text := (&env{stateDir: t.TempDir(), stderr: &bytes.Buffer{}}).runReportOf(runRef{ID: runID(rec), Source: "last", Path: "last.json", Rec: rec}, histT0, true)
	if text.HasFailures {
		t.Fatalf("a clean stage needs attention:\n%s", text.Text)
	}
	if !strings.Contains(text.Text, "Near-duplicates: 1 reading(s) carried over") {
		t.Fatalf("carried-over line missing from run report:\n%s", text.Text)
	}
	rec.NearDup.WorkedOnTolerated = "labels: 2 line(s) read by key"
	if text := (&env{stateDir: t.TempDir(), stderr: &bytes.Buffer{}}).runReportOf(runRef{ID: runID(rec), Source: "last", Path: "last.json", Rec: rec}, histT0, true); text.HasFailures {
		t.Fatalf("a tolerated line needs attention:\n%s", text.Text)
	}
	s.WorkedOnUnread = "owner's work unreadable, no browsable posting demoted: marks"
	text = (&env{stateDir: t.TempDir(), stderr: &bytes.Buffer{}}).runReportOf(runRef{ID: runID(rec), Source: "last", Path: "last.json", Rec: rec}, histT0, true)
	if !text.HasFailures || !strings.Contains(text.Text, "owner's work unreadable") {
		t.Fatalf("an unread check passed:\n%s", text.Text)
	}
}

// noSurvivor is a survivor no store names, for the checks that do not depend
// on the survivor.
const noSurvivor posting.Key = "gh:acme:survivor"

// The owner's work on a copy is weighed against the survivor it would fold
// onto. A re-triage reading on the copy alone keeps it (folding would drop the
// reading that ranks the job); one the survivor also carries, in a reading
// or a mark, lets it fold. A mark, a label, a resume or a letter on the copy
// keeps it whatever the survivor has.
func TestWorkedOnWeighsTheCopyAgainstItsSurvivor(t *testing.T) {
	at := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	const copyK, surv posting.Key = "dc:dice:copy", "gh:acme:own"
	reading := func(t *testing.T, state string, k posting.Key) { rtSetReading(t, state, string(k), "Engineer") }
	mark := func(t *testing.T, state string, k posting.Key) {
		if _, err := marks.SetMark(marks.Dir(state), k, marks.Applied, at); err != nil {
			t.Fatal(err)
		}
	}
	label := func(t *testing.T, state string, k posting.Key) {
		putEntry(t, state, eval.Entry{Key: k, Labels: map[string]string{eval.WouldApply: "yes"}, Source: eval.SourceManual})
	}
	resume := func(t *testing.T, state string, k posting.Key) { rvSave(t, state, string(k), nil) }
	letter := func(t *testing.T, state string, k posting.Key) {
		st, err := letterstore.Open(state)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := st.Save(context.Background(), string(k), "Letter for Acme.", "", nil); err != nil {
			t.Fatal(err)
		}
	}
	note := func(t *testing.T, state string, k posting.Key) {
		if _, err := marks.SetNote(marks.Dir(state), k, "a note", at); err != nil {
			t.Fatal(err)
		}
	}
	type put func(t *testing.T, state string, k posting.Key)
	openRecs := []ledger.Record{
		{Key: copyK, Status: posting.Digested, Posting: rtPosting(string(copyK), "Engineer")},
		{Key: surv, Status: posting.Digested, Posting: rtPosting(string(surv), "Engineer")},
	}
	for _, tc := range []struct {
		name       string
		onCopy     []put
		onSurvivor []put
		kept       bool
	}{
		{"nothing on either", nil, nil, false},
		{"reading on the copy only", []put{reading}, nil, true},
		{"reading on both", []put{reading}, []put{reading}, false},
		{"reading on the copy, mark on the survivor", []put{reading}, []put{mark}, false},
		{"reading on the copy, label on the survivor", []put{reading}, []put{label}, true},
		// A note is not the owner's decision: only a mark on the survivor
		// carries one over.
		{"reading on the copy, note only on the survivor", []put{reading}, []put{note}, true},
		{"reading on the copy, note and mark on the survivor", []put{reading}, []put{note, mark}, false},
		{"note on the copy, reading and mark on the survivor", []put{note}, []put{reading, mark}, true},
		{"mark on the copy, reading on the survivor", []put{mark}, []put{reading}, true},
		{"label on the copy, reading and mark on the survivor", []put{label}, []put{reading, mark}, true},
		{"resume on the copy, reading and mark on the survivor", []put{resume}, []put{reading, mark}, true},
		{"letter on the copy, reading and mark on the survivor", []put{letter}, []put{reading, mark}, true},
		{"reading and resume on the copy, reading on the survivor", []put{reading, resume}, []put{reading}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			state := t.TempDir()
			for _, p := range tc.onCopy {
				p(t, state, copyK)
			}
			for _, p := range tc.onSurvivor {
				p(t, state, surv)
			}
			w := readWorkedOn(state, openRecs, nil)
			if got := w.protects(copyK, surv); got != tc.kept {
				t.Fatalf("protects = %v, want %v", got, tc.kept)
			}
			if n := w.note(); n != "" {
				t.Fatalf("note %q", n)
			}
		})
	}
	// A store that could not be read keeps every copy and is named, whatever
	// the survivor carries.
	t.Run("a store unread", func(t *testing.T) {
		state := t.TempDir()
		reading(t, state, copyK)
		reading(t, state, surv)
		appendStoreFile(t, manualtriage.File(manualtriage.Dir(state)), "{\"key\":\"not a key\"}\n")
		w := readWorkedOn(state, openRecs, nil)
		if !w.protects(copyK, surv) || !w.protects("dc:dice:other", surv) {
			t.Fatal("an unreadable store let a copy through")
		}
		if n := w.note(); !strings.Contains(n, "no browsable posting demoted: manual triage") {
			t.Fatalf("note %q", n)
		}
	})
	// A store read by key protects the copies it names, as before, but its
	// keys release no copy: a line the store's own reader refused is not
	// evidence that the survivor carries the work.
	t.Run("a reading read by key releases nothing", func(t *testing.T) {
		state := t.TempDir()
		writeStoreFile(t, manualtriage.File(manualtriage.Dir(state)),
			"{\"v\":1,\"key\":\""+string(copyK)+"\",\"op\":\"unknown\"}\n{\"v\":1,\"key\":\""+string(surv)+"\",\"op\":\"unknown\"}\n")
		w := readWorkedOn(state, openRecs, nil)
		if !w.protects(copyK, surv) {
			t.Fatal("a survivor known only by key released the copy")
		}
		if w.tolerated() != "manual triage: read by key" || w.note() != "" {
			t.Fatalf("tolerated %q, note %q", w.tolerated(), w.note())
		}
	})
}

// Stale readings (TextChanged) on the survivor do not release a copy with a
// current reading, and a stale reading on the copy does not block folding when
// no other owner work exists on the copy.
func TestWorkedOnReadingCurrency(t *testing.T) {
	const copyK, surv posting.Key = "dc:dice:copy", "gh:acme:own"
	copyP := rtPosting(string(copyK), "Engineer")
	survP := rtPosting(string(surv), "Engineer")

	t.Run("stale survivor reading does not release current copy reading", func(t *testing.T) {
		state := t.TempDir()
		rtSetReading(t, state, string(copyK), "Engineer")
		rtSetReading(t, state, string(surv), "Engineer")
		editedSurv := survP
		editedSurv.Description = survP.Description + " Updated requirements."
		recs := []ledger.Record{
			{Key: copyK, Status: posting.Digested, Posting: copyP},
			{Key: surv, Status: posting.Digested, Posting: editedSurv},
		}
		w := readWorkedOn(state, recs, nil)
		if !w.protects(copyK, surv) {
			t.Fatal("stale survivor reading released a copy with a current reading")
		}
	})

	t.Run("stale copy reading does not block folding", func(t *testing.T) {
		state := t.TempDir()
		rtSetReading(t, state, string(copyK), "Engineer")
		editedCopy := copyP
		editedCopy.Description = copyP.Description + " Updated requirements."
		recs := []ledger.Record{
			{Key: copyK, Status: posting.Digested, Posting: editedCopy},
			{Key: surv, Status: posting.Digested, Posting: survP},
		}
		w := readWorkedOn(state, recs, nil)
		if w.protects(copyK, surv) {
			t.Fatal("stale copy reading blocked folding when no other work exists")
		}
	})
}

func neardupTestJD(extra string) string {
	var b strings.Builder
	for i := range 100 {
		fmt.Fprintf(&b, "duty%d ", i)
	}
	b.WriteString(extra)
	return b.String()
}

func neardupSeedPosting(t *testing.T, led *ledger.File, p posting.Posting, st posting.Status, at time.Time) {
	t.Helper()
	if err := led.Append(context.Background(), ledger.Event{
		V: ledger.SchemaVersion, At: at, Key: p.Key, Status: st, Posting: &p, Reason: "seed",
	}); err != nil {
		t.Fatal(err)
	}
}

// End-to-end carryover through AnnotateNearDuplicates: a digested job-board
// copy holding only a current re-triage reading transfers it to its digested
// employer survivor and folds only when the rendered (Title, Location,
// Description) TextSHA256 matches exactly; any difference fails closed and
// keeps the copy unfolded under DigestedBoardKept.
func TestWorkedOnCarryOverEndToEnd(t *testing.T) {
	t0 := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	t1 := t0.Add(time.Hour)
	provHash := strings.Repeat("a", 64)
	fixHash := strings.Repeat("b", 64)
	promptHash := strings.Repeat("c", 64)

	t.Run("identical rendered text carries over with exact provenance", func(t *testing.T) {
		state := t.TempDir()
		led, err := ledger.Open(filepath.Join(state, "ledger"))
		if err != nil {
			t.Fatal(err)
		}
		defer led.Close()

		jd := neardupTestJD("exact match")
		surv := posting.Posting{Key: "gh:acme:1", ATS: posting.Greenhouse, Company: "Acme", Title: "Senior ML Engineer", Location: "Remote", Description: jd}
		copyP := posting.Posting{Key: "dc:dice:1", ATS: posting.Dice, Company: "Acme", Title: "Senior ML Engineer", Location: "Remote", Description: jd}
		neardupSeedPosting(t, led, surv, posting.Digested, t0)
		neardupSeedPosting(t, led, copyP, posting.Digested, t1)

		orig := manualtriage.Reading{
			Key:        copyP.Key,
			Slots:      map[string]string{"role_fit": "strong_fit", "seniority": "senior", "sponsorship": "not_stated", "work_mode": "remote"},
			Model:      rtSonnet,
			At:         t1,
			Text:       manualtriage.TextSHA256(copyP),
			Prompt:     manualtriage.PromptSHA256("test-prompt"),
			TextSHA256: provHash,
			FixtureSHA: fixHash,
			PromptHash: promptHash,
		}
		if err := manualtriage.Set(manualtriage.Dir(state), orig); err != nil {
			t.Fatal(err)
		}

		w := readWorkedOn(state, led.All(), nil)
		rep, err := pipeline.AnnotateNearDuplicates(context.Background(), led, t1.Add(time.Minute), pipeline.NearDupOptions{
			WorkedOn:  w.protects,
			CarryOver: w.carryOver,
		})
		if err != nil {
			t.Fatal(err)
		}
		if rep.DigestedBoardDuplicates != 1 || rep.DigestedBoardCarriedOver != 1 || rep.DigestedBoardKept != 0 {
			t.Fatalf("report %+v", rep)
		}
		if n := w.note(); n != "" {
			t.Fatalf("unexpected note: %q", n)
		}
		rec, ok := led.Get(copyP.Key)
		if !ok || rec.Status != posting.Duplicate || rec.Annotations[pipeline.DuplicateOfKey] != string(surv.Key) {
			t.Fatalf("copy record = %+v, want Duplicate of %s", rec, surv.Key)
		}

		stored := rtStored(t, state)
		got, ok := stored[surv.Key]
		if !ok {
			t.Fatalf("survivor %s has no carried-over reading", surv.Key)
		}
		if got.Key != surv.Key || got.Text != orig.Text || got.Model != orig.Model || !got.At.Equal(orig.At) || got.Prompt != orig.Prompt {
			t.Fatalf("carried reading mismatch:\ngot  %+v\norig %+v", got, orig)
		}
		if got.StateOf(surv, false) != manualtriage.Current {
			t.Fatalf("carried reading state = %s, want current", got.StateOf(surv, false))
		}
		if got.Slots["role_fit"] != "strong_fit" || got.Slots["seniority"] != "senior" {
			t.Fatalf("slots not preserved: %v", got.Slots)
		}
		if got.TextSHA256 != provHash || got.FixtureSHA != fixHash || got.PromptHash != promptHash {
			t.Fatalf("expected provenance preserved, got %+v", got)
		}
	})

	t.Run("differing title, location, or description fails closed without carryover", func(t *testing.T) {
		base := neardupTestJD("")
		for _, tc := range []struct {
			name                         string
			copyTitle, copyLoc, copyDesc string
			survTitle, survLoc, survDesc string
		}{
			{"different description", "Senior ML Engineer", "Remote", base + " Apply via Dice today.", "Senior ML Engineer", "Remote", base},
			{"different title", "URGENT: Senior ML Engineer", "Remote", base, "Senior ML Engineer", "Remote", base},
			{"different location", "Senior ML Engineer", "United States", base, "Senior ML Engineer", "Denver, CO", base},
		} {
			t.Run(tc.name, func(t *testing.T) {
				state := t.TempDir()
				led, err := ledger.Open(filepath.Join(state, "ledger"))
				if err != nil {
					t.Fatal(err)
				}
				defer led.Close()

				surv := posting.Posting{Key: "gh:acme:1", ATS: posting.Greenhouse, Company: "Acme", Title: tc.survTitle, Location: tc.survLoc, Description: tc.survDesc}
				copyP := posting.Posting{Key: "dc:dice:1", ATS: posting.Dice, Company: "Acme", Title: tc.copyTitle, Location: tc.copyLoc, Description: tc.copyDesc}
				neardupSeedPosting(t, led, surv, posting.Digested, t0)
				neardupSeedPosting(t, led, copyP, posting.Digested, t1)

				orig := manualtriage.Reading{
					Key:        copyP.Key,
					Slots:      map[string]string{"role_fit": "strong_fit", "seniority": "senior", "sponsorship": "not_stated", "work_mode": "remote"},
					Model:      rtSonnet,
					At:         t1,
					Text:       manualtriage.TextSHA256(copyP),
					Prompt:     manualtriage.PromptSHA256("test-prompt"),
					TextSHA256: provHash,
					FixtureSHA: fixHash,
					PromptHash: promptHash,
				}
				if err := manualtriage.Set(manualtriage.Dir(state), orig); err != nil {
					t.Fatal(err)
				}

				w := readWorkedOn(state, led.All(), nil)
				if w.carryOver(copyP.Key, surv.Key) {
					t.Fatalf("carryOver returned true for %s", tc.name)
				}
				rep, err := pipeline.AnnotateNearDuplicates(context.Background(), led, t1.Add(time.Minute), pipeline.NearDupOptions{
					WorkedOn:  w.protects,
					CarryOver: w.carryOver,
				})
				if err != nil {
					t.Fatal(err)
				}
				if rep.DigestedBoardKept != 1 || rep.DigestedBoardCarriedOver != 0 || rep.Duplicates != 0 {
					t.Fatalf("report %+v, want kept=1 carriedOver=0 duplicates=0", rep)
				}
				if n := w.note(); n != "" {
					t.Fatalf("unexpected note: %q", n)
				}
				rec, ok := led.Get(copyP.Key)
				if !ok || rec.Status != posting.Digested {
					t.Fatalf("copy status = %v, want Digested", rec.Status)
				}
				if _, has := rtStored(t, state)[surv.Key]; has {
					t.Fatalf("survivor unexpectedly received a carried-over reading for %s", tc.name)
				}
			})
		}
	})

	t.Run("carryOver rejects reading whose Text hash does not match copy", func(t *testing.T) {
		state := t.TempDir()
		jd := neardupTestJD("exact")
		surv := posting.Posting{Key: "gh:acme:1", ATS: posting.Greenhouse, Company: "Acme", Title: "Senior ML Engineer", Location: "Remote", Description: jd}
		copyP := posting.Posting{Key: "dc:dice:1", ATS: posting.Dice, Company: "Acme", Title: "Senior ML Engineer", Location: "Remote", Description: jd}
		recs := []ledger.Record{
			{Key: surv.Key, Status: posting.Digested, Posting: surv},
			{Key: copyP.Key, Status: posting.Digested, Posting: copyP},
		}
		w := readWorkedOn(state, recs, nil)
		w.readings[copyP.Key] = manualtriage.Reading{
			Key:    copyP.Key,
			Slots:  map[string]string{"role_fit": "strong_fit", "seniority": "senior", "sponsorship": "not_stated", "work_mode": "remote"},
			Model:  rtSonnet,
			At:     t1,
			Text:   strings.Repeat("0", 64),
			Prompt: manualtriage.PromptSHA256("test-prompt"),
		}
		if w.carryOver(copyP.Key, surv.Key) {
			t.Fatal("carryOver succeeded despite rd.Text != TextSHA256(copy)")
		}
		if _, has := rtStored(t, state)[surv.Key]; has {
			t.Fatal("survivor unexpectedly received a reading when rd.Text mismatched")
		}
	})

	t.Run("descriptions differing past the rendered cut carry over without teacher provenance", func(t *testing.T) {
		state := t.TempDir()
		long := neardupTestJD("") + strings.Repeat(" shared filler words", 2000)
		surv := posting.Posting{Key: "gh:acme:1", ATS: posting.Greenhouse, Company: "Acme", Title: "Senior ML Engineer", Location: "Remote", Description: long}
		copyP := posting.Posting{Key: "dc:dice:1", ATS: posting.Dice, Company: "Acme", Title: "Senior ML Engineer", Location: "Remote", Description: long + " Apply via Dice today."}
		if manualtriage.TextSHA256(copyP) != manualtriage.TextSHA256(surv) {
			t.Fatal("test setup: rendered hashes differ; the tail must sit past the rendered cut")
		}
		recs := []ledger.Record{
			{Key: surv.Key, Status: posting.Digested, Posting: surv},
			{Key: copyP.Key, Status: posting.Digested, Posting: copyP},
		}
		// Stored, as the owner's reading is: the transfer checks the store
		// still holds it (TransferIfSourceUnchanged).
		if err := manualtriage.Set(manualtriage.Dir(state), manualtriage.Reading{
			Key:        copyP.Key,
			Slots:      map[string]string{"role_fit": "strong_fit", "seniority": "senior", "sponsorship": "not_stated", "work_mode": "remote"},
			Model:      rtSonnet,
			At:         t1,
			Text:       manualtriage.TextSHA256(copyP),
			Prompt:     manualtriage.PromptSHA256("test-prompt"),
			TextSHA256: provHash,
			FixtureSHA: fixHash,
			PromptHash: promptHash,
		}); err != nil {
			t.Fatal(err)
		}
		w := readWorkedOn(state, recs, nil)
		if !w.carryOver(copyP.Key, surv.Key) {
			t.Fatal("carryOver refused a reading whose rendered text matches the survivor")
		}
		got, ok := rtStored(t, state)[surv.Key]
		if !ok {
			t.Fatal("survivor has no carried-over reading")
		}
		if got.StateOf(surv, false) != manualtriage.Current {
			t.Fatalf("carried reading state = %s, want current", got.StateOf(surv, false))
		}
		if got.TextSHA256 != "" || got.FixtureSHA != "" || got.PromptHash != "" {
			t.Fatalf("teacher provenance copied although raw descriptions differ: %+v", got)
		}
	})

	t.Run("two copies targeting same survivor do not overwrite", func(t *testing.T) {
		state := t.TempDir()
		led, err := ledger.Open(filepath.Join(state, "ledger"))
		if err != nil {
			t.Fatal(err)
		}
		defer led.Close()

		jd := neardupTestJD("shared")
		surv := posting.Posting{Key: "gh:acme:1", ATS: posting.Greenhouse, Company: "Acme", Title: "Senior ML Engineer", Location: "Remote", Description: jd}
		c1 := posting.Posting{Key: "dc:dice:1", ATS: posting.Dice, Company: "Acme", Title: "Senior ML Engineer", Location: "Remote", Description: jd}
		c2 := posting.Posting{Key: "dc:dice:2", ATS: posting.Dice, Company: "Acme", Title: "Senior ML Engineer", Location: "Remote", Description: jd}
		neardupSeedPosting(t, led, surv, posting.Digested, t0)
		neardupSeedPosting(t, led, c1, posting.Digested, t1)
		neardupSeedPosting(t, led, c2, posting.Digested, t1.Add(time.Minute))

		for _, item := range []struct {
			p   posting.Posting
			fit string
		}{
			{c1, "strong_fit"},
			{c2, "partial_fit"},
		} {
			rd := manualtriage.Reading{
				Key: item.p.Key, Model: rtSonnet, At: t1,
				Slots:  map[string]string{"role_fit": item.fit, "seniority": "senior", "sponsorship": "not_stated", "work_mode": "remote"},
				Text:   manualtriage.TextSHA256(item.p),
				Prompt: manualtriage.PromptSHA256("p"),
			}
			if err := manualtriage.Set(manualtriage.Dir(state), rd); err != nil {
				t.Fatal(err)
			}
		}

		w := readWorkedOn(state, led.All(), nil)
		writes := 0
		w.setReading = func(dir string, rd manualtriage.Reading) (bool, error) {
			wrote, err := manualtriage.SetIfNoCurrent(dir, rd)
			if wrote {
				writes++
			}
			return wrote, err
		}
		rep, err := pipeline.AnnotateNearDuplicates(context.Background(), led, t1.Add(2*time.Minute), pipeline.NearDupOptions{
			WorkedOn:  w.protects,
			CarryOver: w.carryOver,
		})
		if err != nil {
			t.Fatal(err)
		}
		if writes != 1 || rep.DigestedBoardCarriedOver != 1 || rep.DigestedBoardDuplicates != 2 {
			t.Fatalf("writes=%d report=%+v, want 1 write, 1 carried over, 2 duplicates", writes, rep)
		}
	})

	t.Run("copy with mark or note or label stays protected without carryover", func(t *testing.T) {
		state := t.TempDir()
		led, err := ledger.Open(filepath.Join(state, "ledger"))
		if err != nil {
			t.Fatal(err)
		}
		defer led.Close()

		jd := neardupTestJD("protected")
		surv := posting.Posting{Key: "gh:acme:1", ATS: posting.Greenhouse, Company: "Acme", Title: "Senior ML Engineer", Location: "Remote", Description: jd}
		copyP := posting.Posting{Key: "dc:dice:1", ATS: posting.Dice, Company: "Acme", Title: "Senior ML Engineer", Location: "Remote", Description: jd}
		neardupSeedPosting(t, led, surv, posting.Digested, t0)
		neardupSeedPosting(t, led, copyP, posting.Digested, t1)

		rd := manualtriage.Reading{
			Key: copyP.Key, Model: rtSonnet, At: t1,
			Slots:  map[string]string{"role_fit": "strong_fit", "seniority": "senior", "sponsorship": "not_stated", "work_mode": "remote"},
			Text:   manualtriage.TextSHA256(copyP),
			Prompt: manualtriage.PromptSHA256("p"),
		}
		if err := manualtriage.Set(manualtriage.Dir(state), rd); err != nil {
			t.Fatal(err)
		}
		if _, err := marks.SetNote(marks.Dir(state), copyP.Key, "owner note", t1); err != nil {
			t.Fatal(err)
		}

		w := readWorkedOn(state, led.All(), nil)
		rep, err := pipeline.AnnotateNearDuplicates(context.Background(), led, t1.Add(time.Minute), pipeline.NearDupOptions{
			WorkedOn:  w.protects,
			CarryOver: w.carryOver,
		})
		if err != nil {
			t.Fatal(err)
		}
		if rep.DigestedBoardKept != 1 || rep.DigestedBoardCarriedOver != 0 || rep.Duplicates != 0 {
			t.Fatalf("report %+v", rep)
		}
		if _, has := rtStored(t, state)[surv.Key]; has {
			t.Fatal("survivor unexpectedly received a carried-over reading for a noted copy")
		}
	})

	t.Run("concurrent owner reading on survivor skips carryover and preserves owner reading", func(t *testing.T) {
		state := t.TempDir()
		led, err := ledger.Open(filepath.Join(state, "ledger"))
		if err != nil {
			t.Fatal(err)
		}
		defer led.Close()

		jd := neardupTestJD("concurrent owner")
		surv := posting.Posting{Key: "gh:acme:1", ATS: posting.Greenhouse, Company: "Acme", Title: "Senior ML Engineer", Location: "Remote", Description: jd}
		copyP := posting.Posting{Key: "dc:dice:1", ATS: posting.Dice, Company: "Acme", Title: "Senior ML Engineer", Location: "Remote", Description: jd}
		neardupSeedPosting(t, led, surv, posting.Digested, t0)
		neardupSeedPosting(t, led, copyP, posting.Digested, t1)

		copyRd := manualtriage.Reading{
			Key: copyP.Key, Model: rtSonnet, At: t1,
			Slots:  map[string]string{"role_fit": "strong_fit", "seniority": "senior", "sponsorship": "not_stated", "work_mode": "remote"},
			Text:   manualtriage.TextSHA256(copyP),
			Prompt: manualtriage.PromptSHA256("p"),
		}
		if err := manualtriage.Set(manualtriage.Dir(state), copyRd); err != nil {
			t.Fatal(err)
		}

		// Snapshot owner work before the concurrent owner re-triage on survivor.
		w := readWorkedOn(state, led.All(), nil)

		// Owner concurrently re-triages the survivor while NearDupStage is running.
		ownerRd := manualtriage.Reading{
			Key: surv.Key, Model: rtSonnet, At: t1.Add(30 * time.Second),
			Slots:  map[string]string{"role_fit": "partial_fit", "seniority": "mid", "sponsorship": "not_stated", "work_mode": "remote"},
			Text:   manualtriage.TextSHA256(surv),
			Prompt: manualtriage.PromptSHA256("p"),
		}
		if err := manualtriage.Set(manualtriage.Dir(state), ownerRd); err != nil {
			t.Fatal(err)
		}

		rep, err := pipeline.AnnotateNearDuplicates(context.Background(), led, t1.Add(time.Minute), pipeline.NearDupOptions{
			WorkedOn:  w.protects,
			CarryOver: w.carryOver,
		})
		if err != nil {
			t.Fatal(err)
		}
		if rep.DigestedBoardCarriedOver != 0 || rep.DigestedBoardKept != 1 || rep.Duplicates != 0 {
			t.Fatalf("report %+v, want carriedOver=0 kept=1 duplicates=0", rep)
		}
		if n := w.note(); n != "" {
			t.Fatalf("unexpected note: %q", n)
		}
		gotSurv := rtStored(t, state)[surv.Key]
		if gotSurv.Slots["role_fit"] != "partial_fit" || gotSurv.Slots["seniority"] != "mid" {
			t.Fatalf("concurrent owner reading was overwritten: %+v", gotSurv)
		}
		if w.protects(copyP.Key, surv.Key) {
			t.Fatal("w.protects still protects copy after carryOver observed concurrent survivor reading")
		}

		// Next run sees the survivor's reading via workedOn.protects and folds
		// the copy without inflating DigestedBoardCarriedOver.
		w2 := readWorkedOn(state, led.All(), nil)
		rep2, err := pipeline.AnnotateNearDuplicates(context.Background(), led, t1.Add(2*time.Minute), pipeline.NearDupOptions{
			WorkedOn:  w2.protects,
			CarryOver: w2.carryOver,
		})
		if err != nil {
			t.Fatal(err)
		}
		if rep2.DigestedBoardDuplicates != 1 || rep2.DigestedBoardCarriedOver != 0 || rep2.DigestedBoardKept != 0 {
			t.Fatalf("next run report %+v, want duplicates=1 carriedOver=0 kept=0", rep2)
		}
		gotSurv = rtStored(t, state)[surv.Key]
		if gotSurv.Slots["role_fit"] != "partial_fit" || gotSurv.Slots["seniority"] != "mid" {
			t.Fatalf("owner reading changed on next run: %+v", gotSurv)
		}
	})

	t.Run("non-job-board copy is rejected by carryOver", func(t *testing.T) {
		state := t.TempDir()
		jd := neardupTestJD("employer copy")
		surv := posting.Posting{Key: "gh:acme:1", ATS: posting.Greenhouse, Company: "Acme", Title: "Senior ML Engineer", Location: "Remote", Description: jd}
		empCopy := posting.Posting{Key: "gh:acme:2", ATS: posting.Greenhouse, Company: "Acme", Title: "Senior ML Engineer", Location: "Remote", Description: jd}
		rd := manualtriage.Reading{
			Key: empCopy.Key, Model: rtSonnet, At: t1,
			Slots:  map[string]string{"role_fit": "strong_fit", "seniority": "senior", "sponsorship": "not_stated", "work_mode": "remote"},
			Text:   manualtriage.TextSHA256(empCopy),
			Prompt: manualtriage.PromptSHA256("p"),
		}
		if err := manualtriage.Set(manualtriage.Dir(state), rd); err != nil {
			t.Fatal(err)
		}
		recs := []ledger.Record{
			{Key: surv.Key, Status: posting.Digested, Posting: surv},
			{Key: empCopy.Key, Status: posting.Digested, Posting: empCopy},
		}
		w := readWorkedOn(state, recs, nil)
		if w.carryOver(empCopy.Key, surv.Key) {
			t.Fatal("carryOver succeeded for a non-job-board employer copy")
		}
		if _, has := rtStored(t, state)[surv.Key]; has {
			t.Fatal("survivor unexpectedly received a reading from an employer copy")
		}
		if n := w.note(); n != "" {
			t.Fatalf("unexpected note: %q", n)
		}
	})

	t.Run("stale reading on survivor is replaced by carryover", func(t *testing.T) {
		state := t.TempDir()
		led, err := ledger.Open(filepath.Join(state, "ledger"))
		if err != nil {
			t.Fatal(err)
		}
		defer led.Close()

		jd := neardupTestJD("stale survivor")
		surv := posting.Posting{Key: "gh:acme:1", ATS: posting.Greenhouse, Company: "Acme", Title: "Senior ML Engineer", Location: "Remote", Description: jd}
		copyP := posting.Posting{Key: "dc:dice:1", ATS: posting.Dice, Company: "Acme", Title: "Senior ML Engineer", Location: "Remote", Description: jd}
		neardupSeedPosting(t, led, surv, posting.Digested, t0)
		neardupSeedPosting(t, led, copyP, posting.Digested, t1)

		staleSurv := manualtriage.Reading{
			Key: surv.Key, Model: rtSonnet, At: t0,
			Slots:  map[string]string{"role_fit": "partial_fit", "seniority": "mid", "sponsorship": "not_stated", "work_mode": "remote"},
			Text:   strings.Repeat("f", 64),
			Prompt: manualtriage.PromptSHA256("p"),
		}
		copyRd := manualtriage.Reading{
			Key: copyP.Key, Model: rtSonnet, At: t1,
			Slots:  map[string]string{"role_fit": "strong_fit", "seniority": "senior", "sponsorship": "not_stated", "work_mode": "remote"},
			Text:   manualtriage.TextSHA256(copyP),
			Prompt: manualtriage.PromptSHA256("p"),
		}
		if err := manualtriage.Set(manualtriage.Dir(state), staleSurv); err != nil {
			t.Fatal(err)
		}
		if err := manualtriage.Set(manualtriage.Dir(state), copyRd); err != nil {
			t.Fatal(err)
		}

		w := readWorkedOn(state, led.All(), nil)
		rep, err := pipeline.AnnotateNearDuplicates(context.Background(), led, t1.Add(time.Minute), pipeline.NearDupOptions{
			WorkedOn:  w.protects,
			CarryOver: w.carryOver,
		})
		if err != nil {
			t.Fatal(err)
		}
		if rep.DigestedBoardDuplicates != 1 || rep.DigestedBoardCarriedOver != 1 || rep.DigestedBoardKept != 0 {
			t.Fatalf("report %+v, want duplicates=1 carriedOver=1 kept=0", rep)
		}
		got := rtStored(t, state)[surv.Key]
		if got.StateOf(surv, false) != manualtriage.Current || got.Slots["role_fit"] != "strong_fit" {
			t.Fatalf("stale survivor reading was not replaced: %+v", got)
		}
	})
}

// If manualtriage.Set returns ErrBusy, ErrFull, or any I/O error during
// carryover, the copy stays open, counts under DigestedBoardKept, and adds a
// sanitized warning to WorkedOnUnread (w.note()).
func TestWorkedOnCarryOverFailureFailsClosed(t *testing.T) {
	t0 := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	t1 := t0.Add(time.Hour)
	jd := neardupTestJD("fail closed")

	for _, tc := range []struct {
		name string
		err  error
	}{
		{"ErrBusy", manualtriage.ErrBusy},
		{"ErrFull", manualtriage.ErrFull},
		{"io error", errors.New("disk full on dc:dice:1")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			state := t.TempDir()
			led, err := ledger.Open(filepath.Join(state, "ledger"))
			if err != nil {
				t.Fatal(err)
			}
			defer led.Close()

			surv := posting.Posting{Key: "gh:acme:1", ATS: posting.Greenhouse, Company: "Acme", Title: "Senior ML Engineer", Location: "Remote", Description: jd}
			copyP := posting.Posting{Key: "dc:dice:1", ATS: posting.Dice, Company: "Acme", Title: "Senior ML Engineer", Location: "Remote", Description: jd}
			neardupSeedPosting(t, led, surv, posting.Digested, t0)
			neardupSeedPosting(t, led, copyP, posting.Digested, t1)

			rd := manualtriage.Reading{
				Key: copyP.Key, Model: rtSonnet, At: t1,
				Slots:  map[string]string{"role_fit": "strong_fit", "seniority": "senior", "sponsorship": "not_stated", "work_mode": "remote"},
				Text:   manualtriage.TextSHA256(copyP),
				Prompt: manualtriage.PromptSHA256("p"),
			}
			if err := manualtriage.Set(manualtriage.Dir(state), rd); err != nil {
				t.Fatal(err)
			}

			w := readWorkedOn(state, led.All(), nil)
			w.setReading = func(string, manualtriage.Reading) (bool, error) { return false, tc.err }
			rep, err := pipeline.AnnotateNearDuplicates(context.Background(), led, t1.Add(time.Minute), pipeline.NearDupOptions{
				WorkedOn:  w.protects,
				CarryOver: w.carryOver,
			})
			if err != nil {
				t.Fatal(err)
			}
			if rep.DigestedBoardKept != 1 || rep.DigestedBoardCarriedOver != 0 || rep.Duplicates != 0 {
				t.Fatalf("report %+v", rep)
			}
			rec, ok := led.Get(copyP.Key)
			if !ok || rec.Status != posting.Digested {
				t.Fatalf("copy status = %v, want Digested", rec.Status)
			}
			note := w.note()
			if !strings.Contains(note, "manual triage carryover failed for 1 posting(s), kept") {
				t.Fatalf("note %q, want carryover failure warning", note)
			}
			if strings.Contains(note, "dc:dice:1") {
				t.Fatalf("note %q leaked posting key", note)
			}
		})
	}
}

// A copy labeled in a configured eval_labels_dirs directory stays protected
// and unfolded, and an oversized or malformed configured label file causes
// WorkedOn to fail closed.
func TestWorkedOnCustomEvalLabelsDirs(t *testing.T) {
	t0 := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	t1 := t0.Add(time.Hour)
	jd := neardupTestJD("custom labels")

	t.Run("labeled copy in custom dir stays protected", func(t *testing.T) {
		state := t.TempDir()
		customDir := filepath.Join(t.TempDir(), "git-labels")
		s, err := eval.NewStore(customDir, filepath.Join(state, "eval", "text"))
		if err != nil {
			t.Fatal(err)
		}
		if err := s.Put(eval.Entry{Key: "dc:dice:1", Labels: map[string]string{eval.WouldApply: "yes"}, Source: eval.SourceManual}); err != nil {
			t.Fatal(err)
		}

		led, err := ledger.Open(filepath.Join(state, "ledger"))
		if err != nil {
			t.Fatal(err)
		}
		defer led.Close()

		surv := posting.Posting{Key: "gh:acme:1", ATS: posting.Greenhouse, Company: "Acme", Title: "Senior ML Engineer", Location: "Remote", Description: jd}
		copyP := posting.Posting{Key: "dc:dice:1", ATS: posting.Dice, Company: "Acme", Title: "Senior ML Engineer", Location: "Remote", Description: jd}
		neardupSeedPosting(t, led, surv, posting.Digested, t0)
		neardupSeedPosting(t, led, copyP, posting.Digested, t1)

		w := readWorkedOn(state, led.All(), []string{customDir})
		rep, err := pipeline.AnnotateNearDuplicates(context.Background(), led, t1.Add(time.Minute), pipeline.NearDupOptions{
			WorkedOn:  w.protects,
			CarryOver: w.carryOver,
		})
		if err != nil {
			t.Fatal(err)
		}
		if rep.DigestedBoardKept != 1 || rep.Duplicates != 0 {
			t.Fatalf("report %+v, want labeled copy kept", rep)
		}
		if n := w.note(); n != "" {
			t.Fatalf("unexpected note %q", n)
		}
	})

	t.Run("oversized custom labels file fails closed", func(t *testing.T) {
		state := t.TempDir()
		customDir := filepath.Join(t.TempDir(), "oversized-labels")
		p := filepath.Join(customDir, eval.LabelsFile)
		writeStoreFile(t, p, "{\"key\":\"dc:dice:1\"}\n")
		if err := os.Truncate(p, maxLabelsFileBytes+1); err != nil {
			t.Fatal(err)
		}
		w := readWorkedOn(state, nil, []string{customDir})
		if !w.protects("dc:dice:other", noSurvivor) {
			t.Fatal("oversized configured labels file did not fail closed")
		}
		if n := w.note(); !strings.Contains(n, "eval_labels_dirs[0]") {
			t.Fatalf("note %q, want eval_labels_dirs[0]", n)
		}
	})
}

// Exactly the line bound is within it, with or without a trailing newline;
// one more line is over it.
func TestKeysByLineLineBound(t *testing.T) {
	const bound = 3
	line := "{\"key\":\"gh:acme:1\"}\n"
	dir := t.TempDir()
	for _, tc := range []struct {
		name    string
		content string
		wantErr bool
	}{
		{"bound lines", strings.Repeat(line, bound-1) + strings.TrimSuffix(line, "\n"), false},
		{"bound lines, trailing newline", strings.Repeat(line, bound), false},
		{"bound+1 lines", strings.Repeat(line, bound+1), true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := filepath.Join(dir, strings.ReplaceAll(tc.name, " ", "_"))
			writeStoreFile(t, p, tc.content)
			keys, unreadable, err := keysByLine(p, int64(len(tc.content))+1, bound)
			if tc.wantErr {
				if !errors.Is(err, errOverBound) {
					t.Fatalf("err %v, want errOverBound", err)
				}
				return
			}
			if err != nil || unreadable != 0 || len(keys) != bound {
				t.Fatalf("keys %d, unreadable %d, err %v", len(keys), unreadable, err)
			}
		})
	}
}

// A line longer than max keeps no byte past where it went over, even when a
// later chunk of it would fit again; a last line without a newline is read.
// A line over maxKeyedLineBytes is unreadable even when the part kept is
// blank: a key past the cut is not protected, so it must be counted.
func TestKeysByLineOversizedBlankPrefixIsUnreadable(t *testing.T) {
	p := filepath.Join(t.TempDir(), "keys.jsonl")
	content := strings.Repeat(" ", maxKeyedLineBytes+10) + `{"key":"gh:acme:1"}` + "\n"
	if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	keys, unreadable, err := keysByLine(p, int64(len(content))+1, 10)
	if err != nil || len(keys) != 0 || unreadable != 1 {
		t.Fatalf("keys %d, unreadable %d, err %v: want the line unreadable", len(keys), unreadable, err)
	}
}

func TestReadBoundedLineDropsPastMax(t *testing.T) {
	long := strings.Repeat("a", 16) + strings.Repeat("b", 16) + "cccc" // read in chunks of 16, 16, 4
	r := bufio.NewReaderSize(strings.NewReader(long+"\nlast"), 16)
	line, tooLong, err := readBoundedLine(r, 20)
	if err != nil || !tooLong || len(line) > 20 || !strings.HasPrefix(long, line) {
		t.Fatalf("line %q tooLong %v err %v: want a prefix of at most 20 bytes", line, tooLong, err)
	}
	line, tooLong, err = readBoundedLine(r, 20)
	if line != "last" || tooLong || err != nil {
		t.Fatalf("last line %q tooLong %v err %v", line, tooLong, err)
	}
	if _, _, err := readBoundedLine(r, 20); !errors.Is(err, io.EOF) {
		t.Fatalf("after the last line: %v", err)
	}
}

// readWorkedOn protects digested employer postings with any owner work (mark,
// note, eval label, resume, cover letter, sole manual triage reading) and
// fails closed when any owner-work store is unreadable.
func TestWorkedOnProtectsDigestedEmployerPostings(t *testing.T) {
	t0 := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	t1 := t0.Add(time.Hour)
	// A varied description: since PR #197 a text of one repeated word has too
	// few distinct shingles to fold at all.
	var jdb strings.Builder
	for i := range 120 {
		fmt.Fprintf(&jdb, "engineering%d ", i)
	}
	jd := jdb.String()
	const surv, copyK posting.Key = "gh:acme:9a", "gh:acme:9b"
	postFor := func(k posting.Key) posting.Posting {
		post := posting.Posting{Key: k, ATS: posting.Greenhouse, Company: "Acme", Title: "Software Engineer", Location: "Austin, TX", Description: jd}
		return post
	}
	// A reading counts only while it is current for the posting's text (PR
	// #177), so it is written against the posting the ledger holds.
	setReading := func(t *testing.T, state string, k posting.Key) {
		t.Helper()
		rd := manualtriage.Reading{Key: k, Model: rtSonnet, At: jobsT0,
			Slots: map[string]string{"role_fit": "partial_fit", "seniority": "mid", "sponsorship": "not_stated", "work_mode": "remote"},
			Text:  manualtriage.TextSHA256(postFor(k)), Prompt: manualtriage.PromptSHA256("earlier")}
		if err := manualtriage.Set(manualtriage.Dir(state), rd); err != nil {
			t.Fatal(err)
		}
	}

	for _, tc := range []struct {
		name     string
		setup    func(t *testing.T, state string)
		wantKept bool
	}{
		{"untouched folds", func(t *testing.T, state string) {}, false},
		{"mark keeps", func(t *testing.T, state string) {
			if _, err := marks.SetMark(marks.Dir(state), copyK, marks.Saved, t1); err != nil {
				t.Fatal(err)
			}
		}, true},
		{"note keeps", func(t *testing.T, state string) {
			if _, err := marks.SetNote(marks.Dir(state), copyK, "worth a look", t1); err != nil {
				t.Fatal(err)
			}
		}, true},
		{"eval label keeps", func(t *testing.T, state string) {
			putEntry(t, state, eval.Entry{Key: copyK, Labels: map[string]string{eval.WouldApply: "yes"}, Source: eval.SourceManual})
		}, true},
		{"resume keeps", func(t *testing.T, state string) {
			rvSave(t, state, string(copyK), nil)
		}, true},
		{"cover letter keeps", func(t *testing.T, state string) {
			st, err := letterstore.Open(state)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := st.Save(context.Background(), string(copyK), "Letter for Acme.", "", nil); err != nil {
				t.Fatal(err)
			}
		}, true},
		{"sole manual triage reading keeps", func(t *testing.T, state string) {
			setReading(t, state, copyK)
		}, true},
		{"shared manual triage reading folds", func(t *testing.T, state string) {
			setReading(t, state, copyK)
			setReading(t, state, surv)
		}, false},
		{"unreadable store fails closed and keeps", func(t *testing.T, state string) {
			writeStoreFile(t, filepath.Join(marks.Dir(state), "marks.jsonl"), "{}\n")
		}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			state := t.TempDir()
			tc.setup(t, state)
			led, err := ledger.Open(filepath.Join(state, "ledger.jsonl"))
			if err != nil {
				t.Fatal(err)
			}
			for _, p := range []struct {
				k  posting.Key
				at time.Time
			}{{surv, t0}, {copyK, t1}} {
				post := postFor(p.k)
				if err := led.Append(context.Background(), ledger.Event{V: ledger.SchemaVersion, At: p.at, Key: p.k, Status: posting.Digested, Posting: &post}); err != nil {
					t.Fatal(err)
				}
			}
			w := readWorkedOn(state, led.All(), nil)
			rep, err := pipeline.AnnotateNearDuplicates(context.Background(), led, t1, pipeline.NearDupOptions{WorkedOn: w.protects})
			if err != nil {
				t.Fatal(err)
			}
			got, ok := led.Get(copyK)
			if !ok {
				t.Fatalf("missing %s", copyK)
			}
			if tc.wantKept {
				if rep.DigestedEmployerKept != 1 || rep.DigestedEmployerDuplicates != 0 || got.Status != posting.Digested {
					t.Fatalf("report %+v, status %s", rep, got.Status)
				}
			} else {
				if rep.DigestedEmployerKept != 0 || rep.DigestedEmployerDuplicates != 1 || got.Status != posting.Duplicate {
					t.Fatalf("report %+v, status %s", rep, got.Status)
				}
			}
		})
	}
}

// A Duplicate employer posting folded onto a non-terminal, unprotected
// job-board record is reopened by RepairWrongWayFolds before readWorkedOn runs
// in annotateNearDups, so its current manual-triage reading is loaded into
// openRecs, triage, survTriage, and readings during the same Stage 7 run.
func TestAnnotateNearDupsRepairsBeforeReadingWorkedOn(t *testing.T) {
	t0 := time.Date(2026, 10, 1, 9, 0, 0, 0, time.UTC)
	t1 := t0.Add(time.Hour)
	t2 := t1.Add(time.Hour)
	jd := ndWords("duty", 100)

	const (
		jbKey  posting.Key = "pg:www-linkedin-com-scrape:1"
		empOld posting.Key = "gh:acme:1"
		empRep posting.Key = "gh:acme:8"
	)
	empRepPost := posting.Posting{Key: empRep, ATS: posting.Greenhouse, Company: "Acme", Title: "Staff Engineer", Location: "Remote", Description: jd}
	empOldPost := posting.Posting{Key: empOld, ATS: posting.Greenhouse, Company: "Acme", Title: "Staff Engineer", Location: "Remote", Description: jd}
	jbPost := posting.Posting{Key: jbKey, ATS: posting.Page, Company: "Acme", Title: "Staff Engineer", Location: "Remote", Description: jd}

	t.Run("reopened employer keeps manual triage protection in the same run", func(t *testing.T) {
		state := t.TempDir()
		led, err := ledger.Open(filepath.Join(state, "ledger.jsonl"))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = led.Close() })

		// Older Digested employer posting (no manual-triage reading), an
		// unprotected Live job-board copy, and a newer employer posting wrong-way
		// folded onto the job-board copy with DuplicateFromKey=Digested.
		for _, ev := range []ledger.Event{
			{V: ledger.SchemaVersion, At: t0, Key: empOld, Status: posting.Digested, Posting: &empOldPost},
			{V: ledger.SchemaVersion, At: t0, Key: jbKey, Status: posting.Live, Posting: &jbPost},
			{V: ledger.SchemaVersion, At: t1, Key: empRep, Status: posting.Live, Posting: &empRepPost},
			{
				V: ledger.SchemaVersion, At: t1, Key: empRep, Status: posting.Duplicate,
				Annotations: map[string]string{
					pipeline.DuplicateOfKey:   string(jbKey),
					pipeline.DuplicateFromKey: string(posting.Digested),
					pipeline.AnnDupMethod:     pipeline.DupMethodShingle,
					pipeline.AnnDupScore:      "1.00",
				},
				Reason: "historical wrong-way fold",
			},
		} {
			if err := led.Append(context.Background(), ev); err != nil {
				t.Fatal(err)
			}
		}

		// Current manual-triage reading on the wrong-way folded employer posting.
		rd := manualtriage.Reading{
			Key:    empRep,
			Model:  rtSonnet,
			At:     jobsT0,
			Slots:  map[string]string{"role_fit": "partial_fit", "seniority": "mid", "sponsorship": "not_stated", "work_mode": "remote"},
			Text:   manualtriage.TextSHA256(empRepPost),
			Prompt: manualtriage.PromptSHA256("p"),
		}
		if err := manualtriage.Set(manualtriage.Dir(state), rd); err != nil {
			t.Fatal(err)
		}

		// Before repair, readWorkedOn does not see empRep because it is Duplicate.
		before := readWorkedOn(state, led.All(), nil)
		if _, ok := before.openRecs[empRep]; ok || before.triage[empRep] || before.survTriage[empRep] {
			t.Fatalf("before repair: empRep unexpectedly present in workedOn")
		}

		w := &wired{cfg: config.Default(), stateDir: state, led: led, warn: &bytes.Buffer{}}
		rep, err := w.annotateNearDups(context.Background(), nil, t2)
		if err != nil {
			t.Fatal(err)
		}
		if rep.WrongWayRepaired != 1 || rep.Written != 2 {
			t.Fatalf("WrongWayRepaired=%d Written=%d, want 1, 2 (report %+v)", rep.WrongWayRepaired, rep.Written, rep)
		}
		if w.nearDup == nil || w.nearDup.WrongWayRepaired != 1 {
			t.Fatalf("nearDup summary = %+v, want WrongWayRepaired=1", w.nearDup)
		}
		// Because readWorkedOn ran after RepairWrongWayFolds, empRep's current
		// manual-triage reading was loaded into the owner-work state and
		// protects it in the same run. CarryOver is limited to digested
		// job-board copies (#252), so the reopened employer posting is kept
		// (DigestedEmployerKept) with its own reading rather than folded onto
		// empOld.
		readings, err := manualtriage.Read(manualtriage.Dir(state))
		if err != nil {
			t.Fatal(err)
		}
		if _, ok := readings[empOld]; ok {
			t.Fatalf("empOld received a carried-over reading from an employer posting; readings=%v", readings)
		}
		if _, ok := readings[empRep]; !ok {
			t.Fatalf("empRep lost its manual triage reading; readings=%v", readings)
		}
		if gotRep, ok := led.Get(empRep); !ok || gotRep.Status != posting.Digested {
			t.Fatalf("empRep = %v (%v), want Digested (kept by its manual triage reading)", gotRep.Status, ok)
		}
		if rep.DigestedEmployerKept != 1 {
			t.Fatalf("DigestedEmployerKept = %d, want 1 (report %+v)", rep.DigestedEmployerKept, rep)
		}
		gotJB, ok := led.Get(jbKey)
		if !ok || gotJB.Status != posting.Duplicate {
			t.Fatalf("jbKey = %v (%v), want Duplicate", gotJB.Status, ok)
		}
	})

	t.Run("digested job-board copy carries over reading to repaired employer survivor", func(t *testing.T) {
		state := t.TempDir()
		led, err := ledger.Open(filepath.Join(state, "ledger.jsonl"))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = led.Close() })

		const jbDig posting.Key = "pg:www-indeed-com-scrape:2"
		jbDigPost := posting.Posting{Key: jbDig, ATS: posting.Page, Company: "Acme", Title: "Staff Engineer", Location: "Remote", Description: jd}

		// Unprotected Live job-board copy (jbKey), a Digested job-board copy
		// (jbDig) with a current manual-triage reading, and an employer posting
		// (empRep) wrong-way folded onto jbKey with DuplicateFromKey=Digested.
		for _, ev := range []ledger.Event{
			{V: ledger.SchemaVersion, At: t0, Key: jbKey, Status: posting.Live, Posting: &jbPost},
			{V: ledger.SchemaVersion, At: t0, Key: jbDig, Status: posting.Digested, Posting: &jbDigPost},
			{V: ledger.SchemaVersion, At: t1, Key: empRep, Status: posting.Live, Posting: &empRepPost},
			{
				V: ledger.SchemaVersion, At: t1, Key: empRep, Status: posting.Duplicate,
				Annotations: map[string]string{
					pipeline.DuplicateOfKey:   string(jbKey),
					pipeline.DuplicateFromKey: string(posting.Digested),
					pipeline.AnnDupMethod:     pipeline.DupMethodShingle,
					pipeline.AnnDupScore:      "1.00",
				},
				Reason: "historical wrong-way fold",
			},
		} {
			if err := led.Append(context.Background(), ev); err != nil {
				t.Fatal(err)
			}
		}

		// Current manual-triage reading on the digested job-board copy.
		rd := manualtriage.Reading{
			Key:    jbDig,
			Model:  rtSonnet,
			At:     jobsT0,
			Slots:  map[string]string{"role_fit": "partial_fit", "seniority": "mid", "sponsorship": "not_stated", "work_mode": "remote"},
			Text:   manualtriage.TextSHA256(jbDigPost),
			Prompt: manualtriage.PromptSHA256("p"),
		}
		if err := manualtriage.Set(manualtriage.Dir(state), rd); err != nil {
			t.Fatal(err)
		}

		w := &wired{cfg: config.Default(), stateDir: state, led: led, warn: &bytes.Buffer{}}
		rep, err := w.annotateNearDups(context.Background(), nil, t2)
		if err != nil {
			t.Fatal(err)
		}
		if rep.WrongWayRepaired != 1 || rep.Written != 3 {
			t.Fatalf("WrongWayRepaired=%d Written=%d, want 1, 3 (report %+v)", rep.WrongWayRepaired, rep.Written, rep)
		}
		if rep.DigestedBoardCarriedOver != 1 || rep.DigestedBoardDuplicates != 1 || rep.DigestedBoardKept != 0 {
			t.Fatalf("report %+v, want DigestedBoardCarriedOver=1 DigestedBoardDuplicates=1 DigestedBoardKept=0", rep)
		}
		if w.nearDup == nil || w.nearDup.WrongWayRepaired != 1 || w.nearDup.DigestedBoardCarriedOver != 1 {
			t.Fatalf("nearDup summary = %+v, want WrongWayRepaired=1 DigestedBoardCarriedOver=1", w.nearDup)
		}
		readings, err := manualtriage.Read(manualtriage.Dir(state))
		if err != nil {
			t.Fatal(err)
		}
		gotReading, ok := readings[empRep]
		if !ok {
			t.Fatalf("empRep missing carried-over manual triage reading; readings=%v", readings)
		}
		if gotReading.Slots["role_fit"] != "partial_fit" || gotReading.Slots["seniority"] != "mid" {
			t.Fatalf("empRep carried-over slots = %v, want role_fit=partial_fit seniority=mid", gotReading.Slots)
		}
		if gotRep, ok := led.Get(empRep); !ok || gotRep.Status != posting.Digested {
			t.Fatalf("empRep = %v (%v), want Digested", gotRep.Status, ok)
		}
		if gotDig, ok := led.Get(jbDig); !ok || gotDig.Status != posting.Duplicate || gotDig.Annotations[pipeline.DuplicateOfKey] != string(empRep) {
			t.Fatalf("jbDig = %v %v (%v), want Duplicate of %s", gotDig.Status, gotDig.Annotations, ok, empRep)
		}
	})

	t.Run("repair error is recorded in nearDup summary", func(t *testing.T) {
		state := t.TempDir()
		led, err := ledger.Open(filepath.Join(state, "ledger.jsonl"))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = led.Close() })

		for _, ev := range []ledger.Event{
			{V: ledger.SchemaVersion, At: t0, Key: jbKey, Status: posting.Live, Posting: &jbPost},
			{V: ledger.SchemaVersion, At: t1, Key: empRep, Status: posting.Live, Posting: &empRepPost},
			{
				V: ledger.SchemaVersion, At: t1, Key: empRep, Status: posting.Duplicate,
				Annotations: map[string]string{pipeline.DuplicateOfKey: string(jbKey)},
			},
		} {
			if err := led.Append(context.Background(), ev); err != nil {
				t.Fatal(err)
			}
		}

		cctx, cancel := context.WithCancel(context.Background())
		cancel()
		w := &wired{cfg: config.Default(), stateDir: state, led: led, warn: &bytes.Buffer{}}
		rep, err := w.annotateNearDups(cctx, nil, t2)
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("err = %v, want context.Canceled", err)
		}
		if rep.WrongWayRepaired != 0 || rep.Written != 0 {
			t.Fatalf("report %+v, want WrongWayRepaired=0 Written=0", rep)
		}
		if w.nearDup == nil || !strings.Contains(w.nearDup.Note, "context canceled") {
			t.Fatalf("nearDup summary = %+v, want Note containing context canceled", w.nearDup)
		}
	})

	t.Run("reopened employer stays Digested when carryover cannot run and appears in all workedOn maps", func(t *testing.T) {
		state := t.TempDir()
		led, err := ledger.Open(filepath.Join(state, "ledger.jsonl"))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = led.Close() })

		// Older Digested employer posting (with no manual-triage reading) and
		// newer employer posting wrong-way folded onto an unprotected Live
		// job-board copy.
		for _, ev := range []ledger.Event{
			{V: ledger.SchemaVersion, At: t0, Key: empOld, Status: posting.Digested, Posting: &empOldPost},
			{V: ledger.SchemaVersion, At: t0, Key: jbKey, Status: posting.Live, Posting: &jbPost},
			{V: ledger.SchemaVersion, At: t1, Key: empRep, Status: posting.Live, Posting: &empRepPost},
			{
				V: ledger.SchemaVersion, At: t1, Key: empRep, Status: posting.Duplicate,
				Annotations: map[string]string{
					pipeline.DuplicateOfKey:   string(jbKey),
					pipeline.DuplicateFromKey: string(posting.Digested),
					pipeline.AnnDupMethod:     pipeline.DupMethodShingle,
					pipeline.AnnDupScore:      "1.00",
				},
				Reason: "historical wrong-way fold",
			},
		} {
			if err := led.Append(context.Background(), ev); err != nil {
				t.Fatal(err)
			}
		}

		rd := manualtriage.Reading{
			Key:    empRep,
			Model:  rtSonnet,
			At:     jobsT0,
			Slots:  map[string]string{"role_fit": "partial_fit", "seniority": "mid", "sponsorship": "not_stated", "work_mode": "remote"},
			Text:   manualtriage.TextSHA256(empRepPost),
			Prompt: manualtriage.PromptSHA256("p"),
		}
		if err := manualtriage.Set(manualtriage.Dir(state), rd); err != nil {
			t.Fatal(err)
		}

		n, err := pipeline.RepairWrongWayFolds(context.Background(), led, t2, nil, nil, nil)
		if err != nil || n != 1 {
			t.Fatalf("RepairWrongWayFolds = %d, %v; want 1, nil", n, err)
		}

		after := readWorkedOn(state, led.All(), nil)
		if _, ok := after.openRecs[empRep]; !ok {
			t.Fatalf("empRep missing from openRecs")
		}
		if !after.triage[empRep] || !after.survTriage[empRep] {
			t.Fatalf("empRep missing from triage/survTriage: triage=%v survTriage=%v", after.triage[empRep], after.survTriage[empRep])
		}
		if _, ok := after.readings[empRep]; !ok {
			t.Fatalf("empRep missing from readings")
		}

		// With CarryOver disabled, WorkedOn protects empRep so it stays Digested.
		rep, err := pipeline.AnnotateNearDuplicates(context.Background(), led, t2, pipeline.NearDupOptions{
			WorkedOn:   after.protects,
			SkipRepair: true,
		})
		if err != nil {
			t.Fatal(err)
		}
		if rep.WrongWayRepaired != 0 || rep.DigestedEmployerKept != 1 || rep.DigestedEmployerDuplicates != 0 {
			t.Fatalf("report %+v, want WrongWayRepaired=0 DigestedEmployerKept=1 DigestedEmployerDuplicates=0", rep)
		}
		gotRep, ok := led.Get(empRep)
		if !ok || gotRep.Status != posting.Digested {
			t.Fatalf("empRep = %v (%v), want Digested", gotRep.Status, ok)
		}
	})

	t.Run("non-carryover worked-on digested or protected job-board survivor is not reopened by annotateNearDups", func(t *testing.T) {
		for _, tc := range []struct {
			name    string
			status  posting.Status
			protect bool
			worked  bool
		}{
			{"worked_on_digested_non_carryover", posting.Digested, false, true},
			{"protected", posting.Live, true, false},
		} {
			t.Run(tc.name, func(t *testing.T) {
				state := t.TempDir()
				led, err := ledger.Open(filepath.Join(state, "ledger.jsonl"))
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { _ = led.Close() })
				for _, ev := range []ledger.Event{
					{V: ledger.SchemaVersion, At: t0, Key: jbKey, Status: tc.status, Posting: &jbPost},
					{V: ledger.SchemaVersion, At: t1, Key: empRep, Status: posting.Live, Posting: &empRepPost},
					{
						V: ledger.SchemaVersion, At: t1, Key: empRep, Status: posting.Duplicate,
						Annotations: map[string]string{pipeline.DuplicateOfKey: string(jbKey)},
					},
				} {
					if err := led.Append(context.Background(), ev); err != nil {
						t.Fatal(err)
					}
				}
				if tc.worked {
					putEntry(t, state, eval.Entry{Key: jbKey, Labels: map[string]string{eval.WouldApply: "yes"}, Source: eval.SourceManual})
				}
				var protect func(posting.Key) bool
				if tc.protect {
					protect = func(k posting.Key) bool { return k == jbKey }
				}
				w := &wired{cfg: config.Default(), stateDir: state, led: led, warn: &bytes.Buffer{}}
				rep, err := w.annotateNearDups(context.Background(), protect, t2)
				if err != nil {
					t.Fatal(err)
				}
				if rep.WrongWayRepaired != 0 || rep.Written != 0 {
					t.Fatalf("report %+v, want WrongWayRepaired=0 Written=0", rep)
				}
				gotRep, _ := led.Get(empRep)
				if gotRep.Status != posting.Duplicate || gotRep.Annotations[pipeline.DuplicateOfKey] != string(jbKey) {
					t.Fatalf("empRep = %s %v, want Duplicate of %s", gotRep.Status, gotRep.Annotations, jbKey)
				}
			})
		}
	})

	t.Run("carryover-only digested job-board survivor reopens employer and completes reading carryover", func(t *testing.T) {
		state := t.TempDir()
		led, err := ledger.Open(filepath.Join(state, "ledger.jsonl"))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = led.Close() })
		for _, ev := range []ledger.Event{
			{V: ledger.SchemaVersion, At: t0, Key: jbKey, Status: posting.Digested, Posting: &jbPost},
			{V: ledger.SchemaVersion, At: t1, Key: empRep, Status: posting.Live, Posting: &empRepPost},
			{
				V: ledger.SchemaVersion, At: t1, Key: empRep, Status: posting.Duplicate,
				Annotations: map[string]string{
					pipeline.DuplicateOfKey:   string(jbKey),
					pipeline.DuplicateFromKey: string(posting.Digested),
				},
			},
		} {
			if err := led.Append(context.Background(), ev); err != nil {
				t.Fatal(err)
			}
		}
		rd := manualtriage.Reading{
			Key:    jbKey,
			Model:  rtSonnet,
			At:     jobsT0,
			Slots:  map[string]string{"role_fit": "partial_fit", "seniority": "mid", "sponsorship": "not_stated", "work_mode": "remote"},
			Text:   manualtriage.TextSHA256(jbPost),
			Prompt: manualtriage.PromptSHA256("p"),
		}
		if err := manualtriage.Set(manualtriage.Dir(state), rd); err != nil {
			t.Fatal(err)
		}

		w := &wired{cfg: config.Default(), stateDir: state, led: led, warn: &bytes.Buffer{}}
		rep, err := w.annotateNearDups(context.Background(), nil, t2)
		if err != nil {
			t.Fatal(err)
		}
		if rep.WrongWayRepaired != 1 || rep.DigestedBoardCarriedOver != 1 || rep.DigestedBoardDuplicates != 1 {
			t.Fatalf("report %+v, want WrongWayRepaired=1 DigestedBoardCarriedOver=1 DigestedBoardDuplicates=1", rep)
		}
		if gotRep, ok := led.Get(empRep); !ok || gotRep.Status != posting.Digested {
			t.Fatalf("empRep = %v (%v), want Digested", gotRep.Status, ok)
		}
		if gotJB, ok := led.Get(jbKey); !ok || gotJB.Status != posting.Duplicate || gotJB.Annotations[pipeline.DuplicateOfKey] != string(empRep) {
			t.Fatalf("jbKey = %v %v (%v), want Duplicate of %s", gotJB.Status, gotJB.Annotations, ok, empRep)
		}
		readings, err := manualtriage.Read(manualtriage.Dir(state))
		if err != nil {
			t.Fatal(err)
		}
		if got, ok := readings[empRep]; !ok || got.Slots["role_fit"] != "partial_fit" {
			t.Fatalf("empRep reading = %+v (ok=%v), want carried-over reading", got, ok)
		}
	})
}

// carryOver's job-board guard classifies the copy the way the near-dup stage
// does (posting.SourceOfPosting with the record's SourceHost), not by key
// alone: a scraped page whose real host is not an aggregator is an employer
// posting even when its flattened scrape slug resembles one.
func TestWorkedOnCarryOverGuardUsesSourceHost(t *testing.T) {
	t1 := time.Date(2026, 12, 1, 11, 0, 0, 0, time.UTC)
	jd := neardupTestJD("source host guard")
	surv := posting.Posting{Key: "gh:acme:1", ATS: posting.Greenhouse, Company: "Acme", Title: "Senior ML Engineer", Location: "Remote", Description: jd}
	for _, tc := range []struct {
		name       string
		key        posting.Key
		sourceHost string
		want       bool
	}{
		{"slug looks like Dice but host is an employer site", "pg:my-dice-com-scrape:1", "my-dice.com", false},
		{"aggregator host on a scraped page", "pg:www-indeed-com-scrape:1", "www.indeed.com", true},
		{"legacy scraped aggregator without SourceHost", "pg:www-indeed-com-scrape:2", "", true},
		{"employer ATS key", "gh:acme:2", "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if tc.sourceHost != "" && posting.SourceOf(tc.key).Name == "" && !tc.want {
				t.Fatalf("fixture %s does not exercise the key-only classification", tc.key)
			}
			state := t.TempDir()
			cp := posting.Posting{Key: tc.key, ATS: tc.key.ATS(), SourceHost: tc.sourceHost, Company: "Acme", Title: "Senior ML Engineer", Location: "Remote", Description: jd}
			rd := manualtriage.Reading{
				Key: cp.Key, Model: rtSonnet, At: t1,
				Slots:  map[string]string{"role_fit": "strong_fit", "seniority": "senior", "sponsorship": "not_stated", "work_mode": "remote"},
				Text:   manualtriage.TextSHA256(cp),
				Prompt: manualtriage.PromptSHA256("p"),
			}
			if err := manualtriage.Set(manualtriage.Dir(state), rd); err != nil {
				t.Fatal(err)
			}
			recs := []ledger.Record{
				{Key: surv.Key, Status: posting.Digested, Posting: surv},
				{Key: cp.Key, Status: posting.Digested, Posting: cp},
			}
			w := readWorkedOn(state, recs, nil)
			if got := w.carryOver(cp.Key, surv.Key); got != tc.want {
				t.Fatalf("carryOver(%s, host %q) = %v, want %v", cp.Key, tc.sourceHost, got, tc.want)
			}
			if _, has := rtStored(t, state)[surv.Key]; has != tc.want {
				t.Fatalf("survivor has carried reading = %v, want %v", has, tc.want)
			}
		})
	}
}

// canCarryOver is read-only, concurrency-safe, and returns true only for open
// non-evicted job-board records whose sole owner work is a cleanly read current
// manual triage reading.
func TestWorkedOnCanCarryOver(t *testing.T) {
	t1 := time.Date(2026, 12, 1, 11, 0, 0, 0, time.UTC)
	jd := neardupTestJD("canCarryOver")
	const survKey posting.Key = "gh:acme:1"

	seedReading := func(t *testing.T, state string, cp posting.Posting) {
		t.Helper()
		rd := manualtriage.Reading{
			Key: cp.Key, Model: rtSonnet, At: t1,
			Slots:  map[string]string{"role_fit": "strong_fit", "seniority": "senior", "sponsorship": "not_stated", "work_mode": "remote"},
			Text:   manualtriage.TextSHA256(cp),
			Prompt: manualtriage.PromptSHA256("p"),
		}
		if err := manualtriage.Set(manualtriage.Dir(state), rd); err != nil {
			t.Fatal(err)
		}
	}

	t.Run("eligible job-board copy is read-only and concurrency-safe", func(t *testing.T) {
		state := t.TempDir()
		cp := posting.Posting{Key: "dc:dice:1", ATS: posting.Dice, Company: "Acme", Title: "Senior ML Engineer", Location: "Remote", Description: jd}
		seedReading(t, state, cp)
		recs := []ledger.Record{{Key: cp.Key, Status: posting.Digested, Posting: cp}}
		w := readWorkedOn(state, recs, nil)

		var wg sync.WaitGroup
		for range 8 {
			wg.Add(1)
			go func() {
				defer wg.Done()
				if !w.canCarryOver(cp.Key, survKey) {
					t.Errorf("canCarryOver(%s) = false, want true", cp.Key)
				}
			}()
		}
		wg.Wait()

		// Must perform no disk writes (survivor has no reading written).
		if _, has := rtStored(t, state)[survKey]; has {
			t.Fatalf("canCarryOver unexpectedly wrote reading for %s", survKey)
		}
	})

	t.Run("fails closed on non-carryover work, evicted body, non-board source, key-only fallback, and unread store", func(t *testing.T) {
		for _, tc := range []struct {
			name        string
			key         posting.Key
			sourceHost  string
			bodyEvicted bool
			setup       func(t *testing.T, state string, cp posting.Posting)
		}{
			{
				name: "employer ATS key",
				key:  "gh:acme:2",
				setup: func(t *testing.T, state string, cp posting.Posting) {
					seedReading(t, state, cp)
				},
			},
			{
				name:       "scraped page with employer SourceHost",
				key:        "pg:my-dice-com-scrape:1",
				sourceHost: "my-dice.com",
				setup: func(t *testing.T, state string, cp posting.Posting) {
					seedReading(t, state, cp)
				},
			},
			{
				name: "mark on copy",
				key:  "dc:dice:mark",
				setup: func(t *testing.T, state string, cp posting.Posting) {
					seedReading(t, state, cp)
					if _, err := marks.SetMark(marks.Dir(state), cp.Key, marks.Saved, t1); err != nil {
						t.Fatal(err)
					}
				},
			},
			{
				name: "note on copy",
				key:  "dc:dice:note",
				setup: func(t *testing.T, state string, cp posting.Posting) {
					seedReading(t, state, cp)
					if _, err := marks.SetNote(marks.Dir(state), cp.Key, "owner note", t1); err != nil {
						t.Fatal(err)
					}
				},
			},
			{
				name: "eval label on copy",
				key:  "dc:dice:label",
				setup: func(t *testing.T, state string, cp posting.Posting) {
					seedReading(t, state, cp)
					putEntry(t, state, eval.Entry{Key: cp.Key, Labels: map[string]string{eval.WouldApply: "yes"}, Source: eval.SourceManual})
				},
			},
			{
				name: "resume on copy",
				key:  "dc:dice:resume",
				setup: func(t *testing.T, state string, cp posting.Posting) {
					seedReading(t, state, cp)
					rvSave(t, state, string(cp.Key), nil)
				},
			},
			{
				name: "cover letter on copy",
				key:  "dc:dice:letter",
				setup: func(t *testing.T, state string, cp posting.Posting) {
					seedReading(t, state, cp)
					folder, err := letterstore.Folder(string(cp.Key))
					if err != nil {
						t.Fatal(err)
					}
					if err := os.MkdirAll(filepath.Join(letterstore.Dir(state), folder), 0o700); err != nil {
						t.Fatal(err)
					}
				},
			},
			{
				name:        "evicted body",
				key:         "dc:dice:evicted",
				bodyEvicted: true,
				setup: func(t *testing.T, state string, cp posting.Posting) {
					seedReading(t, state, cp)
				},
			},
			{
				name: "key-only manual triage fallback",
				key:  "dc:dice:keyonly",
				setup: func(t *testing.T, state string, cp posting.Posting) {
					dir := manualtriage.Dir(state)
					if err := os.MkdirAll(dir, 0o700); err != nil {
						t.Fatal(err)
					}
					// Unknown schema version causes manualtriage.Read to refuse the file
					// and fall back to readByKey, leaving w.readings empty.
					line := fmt.Sprintf(`{"v":999,"key":%q}`+"\n", cp.Key)
					if err := os.WriteFile(manualtriage.File(dir), []byte(line), 0o600); err != nil {
						t.Fatal(err)
					}
				},
			},
			{
				name: "unreadable labels store",
				key:  "dc:dice:unread",
				setup: func(t *testing.T, state string, cp posting.Posting) {
					seedReading(t, state, cp)
					if err := os.MkdirAll(filepath.Join(state, "eval", "labels", eval.LabelsFile), 0o700); err != nil {
						t.Fatal(err)
					}
				},
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				state := t.TempDir()
				cp := posting.Posting{Key: tc.key, ATS: tc.key.ATS(), SourceHost: tc.sourceHost, Company: "Acme", Title: "Senior ML Engineer", Location: "Remote", Description: jd}
				tc.setup(t, state, cp)
				recs := []ledger.Record{{Key: cp.Key, Status: posting.Digested, Posting: cp, BodyEvicted: tc.bodyEvicted}}
				w := readWorkedOn(state, recs, nil)
				if w.canCarryOver(cp.Key, survKey) {
					t.Fatalf("canCarryOver(%s) = true, want false", cp.Key)
				}
			})
		}
	})
}

// A survivor already in the ledger must pass carryOver's survivor-side checks
// too: canCarryOver saying yes where carryOver will say no lets wrong-way
// repair reopen an employer posting that annotation then cannot fold the copy
// onto, so both stay shown.
func TestWorkedOnCanCarryOverChecksRecordedSurvivor(t *testing.T) {
	t1 := time.Date(2026, 12, 1, 11, 0, 0, 0, time.UTC)
	jd := neardupTestJD("canCarryOverSurvivor")
	cp := posting.Posting{Key: "dc:dice:7", ATS: posting.Dice, Company: "Acme", Title: "Senior ML Engineer", Location: "Remote", Description: jd}
	seed := func(t *testing.T, state string) {
		t.Helper()
		rd := manualtriage.Reading{
			Key: cp.Key, Model: rtSonnet, At: t1,
			Slots:  map[string]string{"role_fit": "strong_fit", "seniority": "senior", "sponsorship": "not_stated", "work_mode": "remote"},
			Text:   manualtriage.TextSHA256(cp),
			Prompt: manualtriage.PromptSHA256("p"),
		}
		if err := manualtriage.Set(manualtriage.Dir(state), rd); err != nil {
			t.Fatal(err)
		}
	}
	for _, tc := range []struct {
		name    string
		status  posting.Status
		desc    string
		evicted bool
		absent  bool
		want    bool
	}{
		{name: "not yet recorded", absent: true, want: true},
		{name: "open with the same text", status: posting.Digested, desc: jd, want: true},
		{name: "folded with the same text", status: posting.Duplicate, desc: jd, want: true},
		{name: "open with other text", status: posting.Digested, desc: jd + " Extra employer paragraph.", want: false},
		{name: "folded with other text", status: posting.Duplicate, desc: jd + " Extra employer paragraph.", want: false},
		{name: "folded with an evicted body", status: posting.Duplicate, desc: jd, evicted: true, want: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			state := t.TempDir()
			seed(t, state)
			const survKey posting.Key = "gh:acme:7"
			recs := []ledger.Record{{Key: cp.Key, Status: posting.Digested, Posting: cp}}
			if !tc.absent {
				sp := posting.Posting{Key: survKey, ATS: posting.Greenhouse, Company: "Acme", Title: "Senior ML Engineer", Location: "Remote", Description: tc.desc}
				recs = append(recs, ledger.Record{Key: survKey, Status: tc.status, Posting: sp, BodyEvicted: tc.evicted})
			}
			w := readWorkedOn(state, recs, nil)
			if got := w.canCarryOver(cp.Key, survKey); got != tc.want {
				t.Fatalf("canCarryOver = %v, want %v", got, tc.want)
			}
		})
	}
}

// A folded survivor read from a real ledger snapshot (ledger.All) has no
// description: canCarryOver must read its body back (withBodies) before
// comparing text, and refuse when it cannot.
func TestWorkedOnCanCarryOverReadsFoldedSurvivorBody(t *testing.T) {
	t0 := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	t1 := t0.Add(time.Hour)
	jd := neardupTestJD("canCarryOver folded body")
	cp := posting.Posting{Key: "dc:dice:9", ATS: posting.Dice, Company: "Acme", Title: "Senior ML Engineer", Location: "Remote", Description: jd}
	const survKey posting.Key = "gh:acme:9"
	for _, tc := range []struct {
		name   string
		desc   string
		bodies bool
		want   bool
	}{
		{name: "same text, body read back", desc: jd, bodies: true, want: true},
		{name: "same text, no body reader", desc: jd, bodies: false, want: false},
		{name: "other text, body read back", desc: jd + " Extra employer paragraph.", bodies: true, want: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			state := t.TempDir()
			led, err := ledger.Open(filepath.Join(state, "ledger.jsonl"))
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = led.Close() })
			sp := posting.Posting{Key: survKey, ATS: posting.Greenhouse, Company: "Acme", Title: "Senior ML Engineer", Location: "Remote", Description: tc.desc}
			for _, ev := range []ledger.Event{
				{V: ledger.SchemaVersion, At: t0, Key: cp.Key, Status: posting.Digested, Posting: &cp},
				{V: ledger.SchemaVersion, At: t1, Key: survKey, Status: posting.Live, Posting: &sp},
				{V: ledger.SchemaVersion, At: t1, Key: survKey, Status: posting.Duplicate, Annotations: map[string]string{
					pipeline.DuplicateOfKey: string(cp.Key), pipeline.DuplicateFromKey: string(posting.Digested),
				}},
			} {
				if err := led.Append(context.Background(), ev); err != nil {
					t.Fatal(err)
				}
			}
			rd := manualtriage.Reading{
				Key: cp.Key, Model: rtSonnet, At: t1,
				Slots:  map[string]string{"role_fit": "strong_fit", "seniority": "senior", "sponsorship": "not_stated", "work_mode": "remote"},
				Text:   manualtriage.TextSHA256(cp),
				Prompt: manualtriage.PromptSHA256("p"),
			}
			if err := manualtriage.Set(manualtriage.Dir(state), rd); err != nil {
				t.Fatal(err)
			}
			recs := led.All()
			for _, r := range recs {
				if r.Key == survKey && (!r.BodyEvicted || r.Posting.Description != "") {
					t.Fatalf("fixture: ledger.All returned the folded survivor with its body (evicted=%v)", r.BodyEvicted)
				}
			}
			w := readWorkedOn(state, recs, nil)
			if tc.bodies {
				w = w.withBodies(led.Get)
			}
			if got := w.canCarryOver(cp.Key, survKey); got != tc.want {
				t.Fatalf("canCarryOver = %v, want %v", got, tc.want)
			}
		})
	}
}

// End-to-end production wiring: protectReconciler admits an arriving employer
// posting as Live beside a carryover-only Digested job-board copy; once the
// employer posting reaches Digested, annotateNearDups carries over an
// identical-text reading (DigestedBoardCarriedOver == 1) and fails closed when
// descriptions differ.
func TestProtectReconcilerCarryOverEndToEnd(t *testing.T) {
	t0 := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	t1 := t0.Add(time.Hour)
	t2 := t1.Add(time.Hour)
	jd := neardupTestJD("protectReconciler carryover")
	jdDiff := neardupTestJD("completely different description text for fail closed check")
	const sharedURL = "https://boards.greenhouse.io/acme/jobs/8012345"

	for _, tc := range []struct {
		name     string
		empDesc  string
		wantFold bool
	}{
		{"identical_text_carries_over", jd, true},
		{"different_text_fails_closed", jdDiff, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			state := t.TempDir()
			led, err := ledger.Open(filepath.Join(state, "ledger.jsonl"))
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = led.Close() })

			jbKey := posting.Key("dc:dice:801")
			empKey := posting.Key("gh:acme:8012345")
			jbPost := posting.Posting{
				Key: jbKey, ATS: posting.Dice, Company: "Acme",
				Title: "Senior ML Engineer", Location: "Remote", URL: sharedURL, Description: jd,
			}
			empPost := posting.Posting{
				Key: empKey, ATS: posting.Greenhouse, Company: "Acme",
				Title: "Senior ML Engineer", Location: "Remote", URL: sharedURL, Description: tc.empDesc,
			}
			for _, ev := range []ledger.Event{
				{V: ledger.SchemaVersion, At: t0, Key: jbKey, Status: posting.Live, Posting: &jbPost},
				{V: ledger.SchemaVersion, At: t0.Add(time.Minute), Key: jbKey, Status: posting.Digested},
			} {
				if err := led.Append(context.Background(), ev); err != nil {
					t.Fatal(err)
				}
			}
			rd := manualtriage.Reading{
				Key: jbKey, Model: rtSonnet, At: t0.Add(2 * time.Minute),
				Slots:  map[string]string{"role_fit": "strong_fit", "seniority": "senior", "sponsorship": "not_stated", "work_mode": "remote"},
				Text:   manualtriage.TextSHA256(jbPost),
				Prompt: manualtriage.PromptSHA256("p"),
			}
			if err := manualtriage.Set(manualtriage.Dir(state), rd); err != nil {
				t.Fatal(err)
			}

			rec := pipeline.NewReconciler(led)
			workedNote := protectReconciler(rec, led, state, nil, func(posting.Key) bool { return false })
			sum, err := rec.Reconcile(context.Background(), sources.Board{ATS: posting.Greenhouse, Token: "acme", Company: "Acme"}, []posting.Posting{empPost}, t1)
			if err != nil {
				t.Fatal(err)
			}
			if note := workedNote(); note != "" {
				t.Fatalf("protectReconciler note = %q, want empty", note)
			}
			if sum.New != 1 || sum.Duplicate != 0 {
				t.Fatalf("Reconcile = %+v, want New=1 Duplicate=0", sum)
			}
			if got, ok := led.Get(empKey); !ok || got.Status != posting.Live {
				t.Fatalf("empKey = %v (%v), want Live", got.Status, ok)
			}
			if got, ok := led.Get(jbKey); !ok || got.Status != posting.Digested {
				t.Fatalf("jbKey = %v (%v), want Digested", got.Status, ok)
			}

			// Employer reaches Digested, then annotateNearDups runs.
			if err := led.Append(context.Background(), ledger.Event{V: ledger.SchemaVersion, At: t1.Add(time.Minute), Key: empKey, Status: posting.Digested}); err != nil {
				t.Fatal(err)
			}
			w := &wired{cfg: config.Default(), stateDir: state, led: led, warn: &bytes.Buffer{}}
			rep, err := w.annotateNearDups(context.Background(), nil, t2)
			if err != nil {
				t.Fatal(err)
			}
			if tc.wantFold {
				if rep.DigestedBoardCarriedOver != 1 || rep.DigestedBoardDuplicates != 1 {
					t.Fatalf("report %+v, want DigestedBoardCarriedOver=1 DigestedBoardDuplicates=1", rep)
				}
				if got, ok := led.Get(jbKey); !ok || got.Status != posting.Duplicate || got.Annotations[pipeline.DuplicateOfKey] != string(empKey) {
					t.Fatalf("jbKey = %v %v (%v), want Duplicate of %s", got.Status, got.Annotations, ok, empKey)
				}
				if _, has := rtStored(t, state)[empKey]; !has {
					t.Fatalf("empKey missing carried-over reading")
				}
			} else {
				if rep.DigestedBoardCarriedOver != 0 || rep.DigestedBoardDuplicates != 0 {
					t.Fatalf("report %+v, want DigestedBoardCarriedOver=0 DigestedBoardDuplicates=0", rep)
				}
				if got, ok := led.Get(jbKey); !ok || got.Status != posting.Digested {
					t.Fatalf("jbKey = %v (%v), want Digested (fail closed)", got.Status, ok)
				}
				if got, ok := led.Get(empKey); !ok || got.Status != posting.Digested {
					t.Fatalf("empKey = %v (%v), want Digested", got.Status, ok)
				}
				if _, has := rtStored(t, state)[empKey]; has {
					t.Fatalf("empKey unexpectedly received reading despite different description")
				}
			}
		})
	}
}

// End-to-end production wiring: protectReconciler wired into Reconcile revival
// transfers an identical-text manual triage reading from a folded Digested
// job-board copy onto an open Digested employer twin during Reconcile (folding
// the copy in one event), while a differing-text twin keeps the copy open as
// Digested without transferring the reading.
func TestProtectReconcilerReviveCarryOverEndToEnd(t *testing.T) {
	t0 := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	t1 := t0.Add(time.Hour)
	t2 := t1.Add(time.Hour)
	jd := neardupTestJD("protectReconciler revive carryover")
	jdDiff := neardupTestJD("different employer description text during revival")
	const sharedURL = "https://boards.greenhouse.io/acme/jobs/8023456"

	for _, tc := range []struct {
		name     string
		empDesc  string
		wantFold bool
	}{
		{"identical_text_transfers_during_reconcile", jd, true},
		{"different_text_keeps_copy_open", jdDiff, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			state := t.TempDir()
			led, err := ledger.Open(filepath.Join(state, "ledger.jsonl"))
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = led.Close() })

			jbKey := posting.Key("dc:dice:802")
			empKey := posting.Key("gh:acme:8023456")
			jbPost := posting.Posting{
				Key: jbKey, ATS: posting.Dice, Company: "Acme",
				Title: "Senior ML Engineer", Location: "Remote",
				URL: "https://www.dice.com/job-detail/802", ApplyURL: sharedURL, Description: jd,
			}
			empPost := posting.Posting{
				Key: empKey, ATS: posting.Greenhouse, Company: "Acme",
				Title: "Senior ML Engineer", Location: "Remote",
				URL: sharedURL, Description: tc.empDesc,
			}
			for _, ev := range []ledger.Event{
				{V: ledger.SchemaVersion, At: t0, Key: jbKey, Status: posting.Live, Posting: &jbPost, Annotations: map[string]string{pipeline.DescHashKey: jbPost.DescriptionHash()}},
				{V: ledger.SchemaVersion, At: t0.Add(time.Minute), Key: jbKey, Status: posting.Digested},
				{
					V: ledger.SchemaVersion, At: t0.Add(2 * time.Minute), Key: jbKey, Status: posting.Duplicate,
					Annotations: map[string]string{
						pipeline.DuplicateOfKey:   "gh:acme:404",
						pipeline.DuplicateFromKey: string(posting.Digested),
					},
				},
				{V: ledger.SchemaVersion, At: t1, Key: empKey, Status: posting.Live, Posting: &empPost, Annotations: map[string]string{pipeline.DescHashKey: empPost.DescriptionHash()}},
				{V: ledger.SchemaVersion, At: t1.Add(time.Minute), Key: empKey, Status: posting.Digested},
			} {
				if err := led.Append(context.Background(), ev); err != nil {
					t.Fatal(err)
				}
			}
			rd := manualtriage.Reading{
				Key: jbKey, Model: rtSonnet, At: t0.Add(3 * time.Minute),
				Slots:  map[string]string{"role_fit": "strong_fit", "seniority": "senior", "sponsorship": "not_stated", "work_mode": "remote"},
				Text:   manualtriage.TextSHA256(jbPost),
				Prompt: manualtriage.PromptSHA256("p"),
			}
			if err := manualtriage.Set(manualtriage.Dir(state), rd); err != nil {
				t.Fatal(err)
			}

			rec := pipeline.NewReconciler(led)
			workedNote := protectReconciler(rec, led, state, nil, func(posting.Key) bool { return false })
			sum, err := rec.Reconcile(context.Background(), sources.Board{ATS: posting.Dice, Token: "dice", Company: "Dice"}, []posting.Posting{jbPost}, t2)
			if err != nil {
				t.Fatal(err)
			}
			if note := workedNote(); note != "" {
				t.Fatalf("workedNote() = %q, want empty", note)
			}
			if sum.Revived != 1 {
				t.Fatalf("Reconcile = %+v, want Revived=1", sum)
			}
			if tc.wantFold {
				if got, ok := led.Get(jbKey); !ok || got.Status != posting.Duplicate || got.Annotations[pipeline.DuplicateOfKey] != string(empKey) {
					t.Fatalf("jbKey = %v %v (%v), want Duplicate of %s", got.Status, got.Annotations, ok, empKey)
				}
				gotRd, has := rtStored(t, state)[empKey]
				if !has {
					t.Fatalf("empKey missing carried-over reading after Reconcile revival")
				}
				if gotRd.Text != rd.Text || gotRd.Slots["role_fit"] != "strong_fit" {
					t.Fatalf("carried-over reading mismatch: %+v", gotRd)
				}
			} else {
				if got, ok := led.Get(jbKey); !ok || got.Status != posting.Digested || got.Annotations[pipeline.DuplicateOfKey] != "" {
					t.Fatalf("jbKey = %v %v (%v), want open Digested", got.Status, got.Annotations, ok)
				}
				if _, has := rtStored(t, state)[empKey]; has {
					t.Fatalf("empKey unexpectedly received reading despite differing text")
				}
			}
		})
	}
}

// A setReading failure during Reconcile revival keeps the revived job-board
// copy open as Digested fail-closed and surfaces a non-empty post-reconcile
// worked.note() warning.
func TestWorkedOnReviveCarryOverFailureFailsClosedAndWarns(t *testing.T) {
	t0 := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	t1 := t0.Add(time.Hour)
	t2 := t1.Add(time.Hour)
	jd := neardupTestJD("revive carryover write failure")
	const sharedURL = "https://boards.greenhouse.io/acme/jobs/8034567"

	state := t.TempDir()
	led, err := ledger.Open(filepath.Join(state, "ledger.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = led.Close() })

	jbKey := posting.Key("dc:dice:803")
	empKey := posting.Key("gh:acme:8034567")
	jbPost := posting.Posting{
		Key: jbKey, ATS: posting.Dice, Company: "Acme",
		Title: "Senior ML Engineer", Location: "Remote",
		URL: "https://www.dice.com/job-detail/803", ApplyURL: sharedURL, Description: jd,
	}
	empPost := posting.Posting{
		Key: empKey, ATS: posting.Greenhouse, Company: "Acme",
		Title: "Senior ML Engineer", Location: "Remote",
		URL: sharedURL, Description: jd,
	}
	for _, ev := range []ledger.Event{
		{V: ledger.SchemaVersion, At: t0, Key: jbKey, Status: posting.Live, Posting: &jbPost, Annotations: map[string]string{pipeline.DescHashKey: jbPost.DescriptionHash()}},
		{V: ledger.SchemaVersion, At: t0.Add(time.Minute), Key: jbKey, Status: posting.Digested},
		{
			V: ledger.SchemaVersion, At: t0.Add(2 * time.Minute), Key: jbKey, Status: posting.Duplicate,
			Annotations: map[string]string{
				pipeline.DuplicateOfKey:   "gh:acme:404",
				pipeline.DuplicateFromKey: string(posting.Digested),
			},
		},
		{V: ledger.SchemaVersion, At: t1, Key: empKey, Status: posting.Live, Posting: &empPost, Annotations: map[string]string{pipeline.DescHashKey: empPost.DescriptionHash()}},
		{V: ledger.SchemaVersion, At: t1.Add(time.Minute), Key: empKey, Status: posting.Digested},
	} {
		if err := led.Append(context.Background(), ev); err != nil {
			t.Fatal(err)
		}
	}
	rd := manualtriage.Reading{
		Key: jbKey, Model: rtSonnet, At: t0.Add(3 * time.Minute),
		Slots:  map[string]string{"role_fit": "strong_fit", "seniority": "senior", "sponsorship": "not_stated", "work_mode": "remote"},
		Text:   manualtriage.TextSHA256(jbPost),
		Prompt: manualtriage.PromptSHA256("p"),
	}
	if err := manualtriage.Set(manualtriage.Dir(state), rd); err != nil {
		t.Fatal(err)
	}

	worked := readWorkedOn(state, led.All(), nil).withBodies(led.Get)
	worked.setReading = func(string, manualtriage.Reading) (bool, error) {
		return false, errors.New("simulated disk full")
	}
	if pre := worked.note(); pre != "" {
		t.Fatalf("pre-reconcile note = %q, want empty", pre)
	}

	rec := pipeline.NewReconciler(led)
	rec.WorkedOn(worked.protects)
	rec.CanCarryOver(worked.canCarryOver)
	rec.CarryOver(worked.carryOver)

	sum, err := rec.Reconcile(context.Background(), sources.Board{ATS: posting.Dice, Token: "dice", Company: "Dice"}, []posting.Posting{jbPost}, t2)
	if err != nil || sum.Revived != 1 {
		t.Fatalf("Reconcile = %+v, err=%v; want Revived=1", sum, err)
	}
	if got, ok := led.Get(jbKey); !ok || got.Status != posting.Digested || got.Annotations[pipeline.DuplicateOfKey] != "" {
		t.Fatalf("jbKey = %v %v (%v), want open Digested fail-closed", got.Status, got.Annotations, ok)
	}
	if _, has := rtStored(t, state)[empKey]; has {
		t.Fatalf("empKey unexpectedly received reading after setReading failure")
	}
	post := worked.note()
	if !strings.Contains(post, "manual triage carryover failed") {
		t.Fatalf("post-reconcile note = %q, want carryover failure warning", post)
	}
}

// A folded copy with a manual triage reading never enters w.survTriage and
// fails closed (protects=true, canCarryOver=false, carryOver=false) when
// withBodies is unset or returns an evicted body.
func TestWorkedOnFoldedCopyBodyEvictedFailsClosed(t *testing.T) {
	t0 := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	t1 := t0.Add(time.Hour)
	jd := neardupTestJD("folded copy fail closed")
	jbKey := posting.Key("dc:dice:804")
	empKey := posting.Key("gh:acme:8045678")
	jbPost := posting.Posting{
		Key: jbKey, ATS: posting.Dice, Company: "Acme",
		Title: "Senior ML Engineer", Location: "Remote", Description: jd,
	}
	empPost := posting.Posting{
		Key: empKey, ATS: posting.Greenhouse, Company: "Acme",
		Title: "Senior ML Engineer", Location: "Remote", Description: jd,
	}

	state := t.TempDir()
	led, err := ledger.Open(filepath.Join(state, "ledger.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = led.Close() })

	for _, ev := range []ledger.Event{
		{V: ledger.SchemaVersion, At: t0, Key: jbKey, Status: posting.Live, Posting: &jbPost},
		{V: ledger.SchemaVersion, At: t0.Add(time.Minute), Key: jbKey, Status: posting.Digested},
		{
			V: ledger.SchemaVersion, At: t0.Add(2 * time.Minute), Key: jbKey, Status: posting.Duplicate,
			Annotations: map[string]string{
				pipeline.DuplicateOfKey:   "gh:acme:404",
				pipeline.DuplicateFromKey: string(posting.Digested),
			},
		},
		{V: ledger.SchemaVersion, At: t1, Key: empKey, Status: posting.Live, Posting: &empPost},
		{V: ledger.SchemaVersion, At: t1.Add(time.Minute), Key: empKey, Status: posting.Digested},
	} {
		if err := led.Append(context.Background(), ev); err != nil {
			t.Fatal(err)
		}
	}
	rd := manualtriage.Reading{
		Key: jbKey, Model: rtSonnet, At: t0.Add(3 * time.Minute),
		Slots:  map[string]string{"role_fit": "strong_fit", "seniority": "senior", "sponsorship": "not_stated", "work_mode": "remote"},
		Text:   manualtriage.TextSHA256(jbPost),
		Prompt: manualtriage.PromptSHA256("p"),
	}
	if err := manualtriage.Set(manualtriage.Dir(state), rd); err != nil {
		t.Fatal(err)
	}

	recs := led.All()
	for _, r := range recs {
		if r.Key == jbKey && !r.BodyEvicted {
			t.Fatalf("fixture: expected folded copy %s to have BodyEvicted=true in ledger.All()", jbKey)
		}
	}

	t.Run("withBodies_unset", func(t *testing.T) {
		w := readWorkedOn(state, recs, nil)
		if w.survTriage[jbKey] {
			t.Fatalf("folded copy %s must never enter survTriage", jbKey)
		}
		if !w.protects(jbKey, empKey) {
			t.Fatalf("protects = false, want true (fail closed without body reader)")
		}
		if w.canCarryOver(jbKey, empKey) {
			t.Fatalf("canCarryOver = true, want false without body reader")
		}
		if w.carryOver(jbKey, empKey) {
			t.Fatalf("carryOver = true, want false without body reader")
		}
	})

	t.Run("withBodies_returns_evicted", func(t *testing.T) {
		w := readWorkedOn(state, recs, nil).withBodies(func(k posting.Key) (ledger.Record, bool) {
			return ledger.Record{Key: k, Status: posting.Duplicate, BodyEvicted: true}, true
		})
		if w.survTriage[jbKey] {
			t.Fatalf("folded copy %s must never enter survTriage", jbKey)
		}
		if !w.protects(jbKey, empKey) {
			t.Fatalf("protects = false, want true (fail closed when body remains evicted)")
		}
		if w.canCarryOver(jbKey, empKey) {
			t.Fatalf("canCarryOver = true, want false when body remains evicted")
		}
		if w.carryOver(jbKey, empKey) {
			t.Fatalf("carryOver = true, want false when body remains evicted")
		}
	})

	t.Run("withBodies_hydrates_stale_reading", func(t *testing.T) {
		w := readWorkedOn(state, recs, nil).withBodies(func(k posting.Key) (ledger.Record, bool) {
			stale := jbPost
			stale.Description = "completely changed description text"
			return ledger.Record{Key: k, Status: posting.Duplicate, Posting: stale, BodyEvicted: false}, true
		})
		if w.survTriage[jbKey] {
			t.Fatalf("folded copy %s must never enter survTriage", jbKey)
		}
		if w.protects(jbKey, empKey) {
			t.Fatalf("protects = true, want false for stale reading on hydrated folded copy")
		}
		if w.canCarryOver(jbKey, empKey) {
			t.Fatalf("canCarryOver = true, want false for stale reading")
		}
		if w.carryOver(jbKey, empKey) {
			t.Fatalf("carryOver = true, want false for stale reading")
		}
	})

	t.Run("withBodies_hydrates_current_reading", func(t *testing.T) {
		w := readWorkedOn(state, recs, nil).withBodies(led.Get)
		if w.survTriage[jbKey] {
			t.Fatalf("folded copy %s must never enter survTriage", jbKey)
		}
		if !w.protects(jbKey, empKey) {
			t.Fatalf("protects = false, want true for current reading on hydrated folded copy")
		}
		if !w.canCarryOver(jbKey, empKey) {
			t.Fatalf("canCarryOver = false, want true for current reading on hydrated folded copy")
		}
		if !w.carryOver(jbKey, empKey) {
			t.Fatalf("carryOver = false, want true for current reading on hydrated folded copy")
		}
		if _, has := rtStored(t, state)[empKey]; !has {
			t.Fatalf("empKey missing carried-over reading")
		}
	})
}

// The owner clearing the copy's reading after readWorkedOn took its snapshot
// must not let carryOver publish the cleared reading on the survivor: the
// transfer checks, under the store's lock, that the source is still stored.
func TestWorkedOnCarryOverRefusesAClearedSource(t *testing.T) {
	t0 := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	jd := neardupTestJD("cleared source")
	jbKey := posting.Key("dc:dice:806")
	empKey := posting.Key("gh:acme:8065678")
	jbPost := posting.Posting{Key: jbKey, ATS: posting.Dice, Company: "Acme", Title: "Senior ML Engineer", Location: "Remote", Description: jd}
	empPost := posting.Posting{Key: empKey, ATS: posting.Greenhouse, Company: "Acme", Title: "Senior ML Engineer", Location: "Remote", Description: jd}
	state := t.TempDir()
	led, err := ledger.Open(filepath.Join(state, "ledger.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = led.Close() })
	for _, ev := range []ledger.Event{
		{V: ledger.SchemaVersion, At: t0, Key: jbKey, Status: posting.Live, Posting: &jbPost},
		{V: ledger.SchemaVersion, At: t0.Add(time.Minute), Key: jbKey, Status: posting.Digested},
		{V: ledger.SchemaVersion, At: t0, Key: empKey, Status: posting.Live, Posting: &empPost},
		{V: ledger.SchemaVersion, At: t0.Add(time.Minute), Key: empKey, Status: posting.Digested},
	} {
		if err := led.Append(context.Background(), ev); err != nil {
			t.Fatal(err)
		}
	}
	rd := manualtriage.Reading{
		Key: jbKey, Model: rtSonnet, At: t0.Add(3 * time.Minute),
		Slots:  map[string]string{"role_fit": "strong_fit", "seniority": "senior", "sponsorship": "not_stated", "work_mode": "remote"},
		Text:   manualtriage.TextSHA256(jbPost),
		Prompt: manualtriage.PromptSHA256("p"),
	}
	if err := manualtriage.Set(manualtriage.Dir(state), rd); err != nil {
		t.Fatal(err)
	}
	w := readWorkedOn(state, led.All(), nil).withBodies(led.Get)
	if had, err := manualtriage.Clear(manualtriage.Dir(state), jbKey, t0.Add(time.Hour)); err != nil || !had {
		t.Fatalf("Clear = %v, %v", had, err)
	}
	if w.carryOver(jbKey, empKey) {
		t.Fatal("carryOver = true after the source reading was cleared")
	}
	if _, stored := rtStored(t, state)[empKey]; stored {
		t.Fatal("the cleared reading was published on the survivor")
	}
	if w.note() != "" {
		t.Errorf("a cleared source is not a store failure, note = %q", w.note())
	}
}

// carryOver judges the survivor the ledger holds when it writes, not the
// snapshot readWorkedOn took: a survivor an earlier listing item changed since
// must not receive a reading of the old text.
func TestWorkedOnCarryOverReadsCurrentSurvivor(t *testing.T) {
	t0 := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	jd := neardupTestJD("current survivor")
	jbKey := posting.Key("dc:dice:805")
	empKey := posting.Key("gh:acme:8055678")
	jbPost := posting.Posting{Key: jbKey, ATS: posting.Dice, Company: "Acme", Title: "Senior ML Engineer", Location: "Remote", Description: jd}
	empPost := posting.Posting{Key: empKey, ATS: posting.Greenhouse, Company: "Acme", Title: "Senior ML Engineer", Location: "Remote", Description: jd}
	for _, changed := range []bool{false, true} {
		t.Run(map[bool]string{false: "unchanged survivor transfers", true: "changed survivor refuses"}[changed], func(t *testing.T) {
			state := t.TempDir()
			led, err := ledger.Open(filepath.Join(state, "ledger.jsonl"))
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = led.Close() })
			for _, ev := range []ledger.Event{
				{V: ledger.SchemaVersion, At: t0, Key: jbKey, Status: posting.Live, Posting: &jbPost},
				{V: ledger.SchemaVersion, At: t0.Add(time.Minute), Key: jbKey, Status: posting.Digested},
				{V: ledger.SchemaVersion, At: t0, Key: empKey, Status: posting.Live, Posting: &empPost},
				{V: ledger.SchemaVersion, At: t0.Add(time.Minute), Key: empKey, Status: posting.Digested},
			} {
				if err := led.Append(context.Background(), ev); err != nil {
					t.Fatal(err)
				}
			}
			rd := manualtriage.Reading{
				Key: jbKey, Model: rtSonnet, At: t0.Add(3 * time.Minute),
				Slots:  map[string]string{"role_fit": "strong_fit", "seniority": "senior", "sponsorship": "not_stated", "work_mode": "remote"},
				Text:   manualtriage.TextSHA256(jbPost),
				Prompt: manualtriage.PromptSHA256("p"),
			}
			if err := manualtriage.Set(manualtriage.Dir(state), rd); err != nil {
				t.Fatal(err)
			}
			w := readWorkedOn(state, led.All(), nil).withBodies(led.Get)
			if changed {
				edited := empPost
				edited.Description = jd + " Now also requires on-call rotation."
				if err := led.Append(context.Background(), ledger.Event{V: ledger.SchemaVersion, At: t0.Add(time.Hour), Key: empKey, Status: posting.Digested, Posting: &edited}); err != nil {
					t.Fatal(err)
				}
			}
			got := w.carryOver(jbKey, empKey)
			_, stored := rtStored(t, state)[empKey]
			if got != !changed || stored != !changed {
				t.Fatalf("carryOver = %v, survivor reading stored = %v; want %v", got, stored, !changed)
			}
		})
	}
}
