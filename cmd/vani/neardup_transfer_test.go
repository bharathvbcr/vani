package main

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/bharathvbcr/Vani/internal/config"
	"github.com/bharathvbcr/Vani/internal/decide/jdtriage"
	"github.com/bharathvbcr/Vani/internal/eval"
	"github.com/bharathvbcr/Vani/internal/ledger"
	"github.com/bharathvbcr/Vani/internal/letterstore"
	"github.com/bharathvbcr/Vani/internal/manualtriage"
	"github.com/bharathvbcr/Vani/internal/marks"
	"github.com/bharathvbcr/Vani/internal/posting"
	"github.com/bharathvbcr/Vani/internal/resumestore"
	"github.com/bharathvbcr/Vani/internal/worktransfer"
)

func ndTransferFixture(t *testing.T, cfgMod func(*config.Config)) (*wired, string, ledger.Ledger) {
	t.Helper()
	state := t.TempDir()
	led, err := ledger.Open(filepath.Join(state, "ledger"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = led.Close() })
	cfg := config.Default()
	if cfgMod != nil {
		cfgMod(&cfg)
	}
	w := &wired{
		cfg:      cfg,
		stateDir: state,
		led:      led,
		warn:     &bytes.Buffer{},
	}
	return w, state, led
}

func seedDigested(t *testing.T, led ledger.Ledger, key posting.Key, company, title, loc, desc string, at time.Time) ledger.Record {
	t.Helper()
	p := posting.Posting{
		Key:         key,
		Company:     company,
		Title:       title,
		Location:    loc,
		Description: desc,
	}
	if err := led.Append(context.Background(), ledger.Event{
		V:       ledger.SchemaVersion,
		At:      at,
		Key:     key,
		Status:  posting.Digested,
		Posting: &p,
	}); err != nil {
		t.Fatal(err)
	}
	rec, _ := led.Get(key)
	return rec
}

func ndSampleJD() string {
	var b strings.Builder
	for i := range 60 {
		if i > 0 {
			b.WriteByte(' ')
		}
		b.WriteString("engineer")
		b.WriteByte(byte('a' + i%26))
	}
	return b.String()
}

func ndValidSlots() map[string]string {
	out := map[string]string{}
	for name, opts := range jdtriage.SlotValues() {
		out[name] = opts[0]
	}
	return out
}

// Acceptance Criterion 1: A digested job-board copy with a mark, note, resume,
// cover letter, label, and re-triage reading transfers its work to a clean
// digested employer survivor and folds to Duplicate.
func TestNearDupTransfersAllOwnerWorkBeforeFolding(t *testing.T) {
	w, state, led := ndTransferFixture(t, nil)
	t0 := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	t1 := t0.Add(time.Hour)
	jd := ndSampleJD()

	surv := seedDigested(t, led, "gh:acme:1", "Acme", "Senior Engineer", "Remote", jd, t0)
	copyRec := seedDigested(t, led, "dc:dice:1", "Acme", "Senior Engineer", "Remote", jd, t1)

	if _, err := marks.SetApplied(marks.Dir(state), copyRec.Key, 1, t1); err != nil {
		t.Fatal(err)
	}
	if _, err := marks.SetNote(marks.Dir(state), copyRec.Key, "applied via dice", t1); err != nil {
		t.Fatal(err)
	}
	if _, err := marks.SetStage(marks.Dir(state), copyRec.Key, marks.StageInterview, t1.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	if err := manualtriage.Set(manualtriage.Dir(state), manualtriage.Reading{
		Key: copyRec.Key, Slots: ndValidSlots(), Model: "claude-sonnet-4-6", At: t1,
		Text: manualtriage.TextSHA256(copyRec.Posting), Prompt: strings.Repeat("b", 64),
	}); err != nil {
		t.Fatal(err)
	}
	putEntry(t, state, eval.Entry{Key: copyRec.Key, Labels: map[string]string{eval.WouldApply: "yes"}, Source: eval.SourceManual})
	rvSave(t, state, string(copyRec.Key), nil)
	ls, err := letterstore.Open(state)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ls.Save(context.Background(), string(copyRec.Key), "Cover letter for Acme.", "ok", nil); err != nil {
		t.Fatal(err)
	}

	protect := w.markProtector()
	rep, err := w.annotateNearDups(context.Background(), protect, t1.Add(2*time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if rep.DigestedBoardDuplicates != 1 || rep.DigestedBoardKept != 0 {
		t.Fatalf("report = %+v", rep)
	}
	if w.nearDup.WorkedOnUnread != "" {
		t.Fatalf("WorkedOnUnread = %q", w.nearDup.WorkedOnUnread)
	}

	// Copy is now folded to Duplicate in the ledger.
	gotCopy, _ := led.Get(copyRec.Key)
	if gotCopy.Status != posting.Duplicate {
		t.Fatalf("copy status = %s, want Duplicate", gotCopy.Status)
	}

	// Every store's work now lives on survivor.
	m, err := marks.Read(marks.Dir(state))
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := m[copyRec.Key]; ok {
		t.Fatal("copy still has marks")
	}
	if m[surv.Key].Mark != marks.Applied || m[surv.Key].Note != "applied via dice" || m[surv.Key].Stage != marks.StageInterview {
		t.Fatalf("survivor marks = %+v", m[surv.Key])
	}

	mt, err := manualtriage.Read(manualtriage.Dir(state))
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := mt[copyRec.Key]; ok {
		t.Fatal("copy still has manualtriage reading")
	}
	if mt[surv.Key].StateOf(surv.Posting, false) != manualtriage.Current {
		t.Fatalf("survivor reading state = %s, want Current", mt[surv.Key].StateOf(surv.Posting, false))
	}

	labels, _, err := eval.LabelsAt(filepath.Join(state, "eval", "labels"))
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := labels[copyRec.Key]; ok || labels[surv.Key].Labels[eval.WouldApply] != "yes" {
		t.Fatalf("labels = %+v", labels)
	}

	rs, _ := resumestore.Open(state)
	if has, _ := rs.Exists(string(copyRec.Key)); has {
		t.Fatal("copy resume still exists")
	}
	if has, _ := rs.Exists(string(surv.Key)); !has {
		t.Fatal("survivor resume missing")
	}
	if has, _ := ls.Exists(string(copyRec.Key)); has {
		t.Fatal("copy letter still exists")
	}
	if txt, err := ls.Text(string(surv.Key), 1); err != nil || txt != "Cover letter for Acme." {
		t.Fatalf("survivor letter = %q, %v", txt, err)
	}
}

// Acceptance Criterion 2: A copy whose survivor already has a mark, resume, or
// letter stays open and counts under DigestedBoardKept with zero mutations to
// either posting.
func TestNearDupCollisionKeepsCopyOpenWithoutMutations(t *testing.T) {
	for _, kind := range []string{"mark", "resume", "letter"} {
		t.Run(kind, func(t *testing.T) {
			w, state, led := ndTransferFixture(t, nil)
			t0 := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
			t1 := t0.Add(time.Hour)
			jd := ndSampleJD()

			surv := seedDigested(t, led, "gh:acme:1", "Acme", "Senior Engineer", "Remote", jd, t0)
			copyRec := seedDigested(t, led, "dc:dice:1", "Acme", "Senior Engineer", "Remote", jd, t1)

			// Put a mark on copy in every case so we also verify zero partial mutations.
			if _, err := marks.SetMark(marks.Dir(state), copyRec.Key, marks.Saved, t1); err != nil {
				t.Fatal(err)
			}
			switch kind {
			case "mark":
				if _, err := marks.SetMark(marks.Dir(state), surv.Key, marks.Applied, t0); err != nil {
					t.Fatal(err)
				}
			case "resume":
				rvSave(t, state, string(copyRec.Key), nil)
				rvSave(t, state, string(surv.Key), nil)
			case "letter":
				ls, _ := letterstore.Open(state)
				_, _ = ls.Save(context.Background(), string(copyRec.Key), "Copy letter.", "ok", nil)
				_, _ = ls.Save(context.Background(), string(surv.Key), "Survivor letter.", "ok", nil)
			}

			rep, err := w.annotateNearDups(context.Background(), w.markProtector(), t1.Add(2*time.Hour))
			if err != nil {
				t.Fatal(err)
			}
			if rep.DigestedBoardKept != 1 || rep.DigestedBoardDuplicates != 0 {
				t.Fatalf("report = %+v, want DigestedBoardKept=1", rep)
			}
			gotCopy, _ := led.Get(copyRec.Key)
			if gotCopy.Status != posting.Digested {
				t.Fatalf("copy status = %s, want Digested", gotCopy.Status)
			}
			m, _ := marks.Read(marks.Dir(state))
			if m[copyRec.Key].Mark != marks.Saved {
				t.Fatalf("copy mark mutated: %+v", m[copyRec.Key])
			}
			if kind != "mark" && m[surv.Key].Mark != marks.None {
				t.Fatalf("survivor gained mark despite %s collision: %+v", kind, m[surv.Key])
			}
		})
	}
}

// Acceptance Criterion 3: A simulated crash after moving a resume folder but
// before moving the letter and appending the ledger Duplicate event recovers
// cleanly on the next run using the pending transfer journal.
func TestNearDupRecoversFromPendingJournalOnNextRun(t *testing.T) {
	w, state, led := ndTransferFixture(t, nil)
	t0 := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	t1 := t0.Add(time.Hour)
	jd := ndSampleJD()

	surv := seedDigested(t, led, "gh:acme:1", "Acme", "Senior Engineer", "Remote", jd, t0)
	copyRec := seedDigested(t, led, "dc:dice:1", "Acme", "Senior Engineer", "Remote", jd, t1)

	// Simulate state left behind by a crash right after resumestore.Rekey:
	// - resume folder already moved to survivor
	// - cover letter still at copy
	// - journal is "pending"
	// - ledger still has copy as Digested (not yet Duplicate)
	rvSave(t, state, string(surv.Key), nil)
	ls, err := letterstore.Open(state)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ls.Save(context.Background(), string(copyRec.Key), "Pending letter.", "ok", nil); err != nil {
		t.Fatal(err)
	}
	j := worktransfer.Journal{
		V:        1,
		State:    "pending",
		At:       t1,
		Copy:     copyRec.Key,
		Survivor: surv.Key,
		Stores:   []string{worktransfer.StoreResumes, worktransfer.StoreLetters},
	}
	jb, err := json.Marshal(j)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(state, worktransfer.JournalName), jb, 0o600); err != nil {
		t.Fatal(err)
	}

	// Next run recovers from the pending journal, finishes moving the letter,
	// and folds the copy to Duplicate.
	rep, err := w.annotateNearDups(context.Background(), w.markProtector(), t1.Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if rep.DigestedBoardDuplicates != 1 || rep.DigestedBoardKept != 0 {
		t.Fatalf("report = %+v", rep)
	}
	if w.nearDup.WorkedOnUnread != "" {
		t.Fatalf("WorkedOnUnread = %q", w.nearDup.WorkedOnUnread)
	}
	gotCopy, _ := led.Get(copyRec.Key)
	if gotCopy.Status != posting.Duplicate {
		t.Fatalf("copy status = %s, want Duplicate", gotCopy.Status)
	}
	if has, _ := ls.Exists(string(copyRec.Key)); has {
		t.Fatal("copy letter still exists after recovery")
	}
	if txt, err := ls.Text(string(surv.Key), 1); err != nil || txt != "Pending letter." {
		t.Fatalf("survivor letter = %q, %v", txt, err)
	}
}

// Acceptance Criterion 4: A stale survivor reading (manualtriage.TextChanged)
// does not release a copy with a current reading, and a stale copy reading does
// not block folding.
func TestWorkedOnReadingCurrencyChecks(t *testing.T) {
	state := t.TempDir()
	t0 := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	const copyKey, survKey posting.Key = "dc:dice:1", "gh:acme:1"

	copyP := posting.Posting{Key: copyKey, Company: "Acme", Title: "Engineer", Location: "Remote", Description: "Current copy text."}
	survP := posting.Posting{Key: survKey, Company: "Acme", Title: "Engineer", Location: "Remote", Description: "Updated survivor text."}
	staleSurvP := posting.Posting{Key: survKey, Company: "Acme", Title: "Engineer", Location: "Remote", Description: "Old survivor text before edit."}

	recs := []ledger.Record{
		{Key: copyKey, Status: posting.Digested, Posting: copyP},
		{Key: survKey, Status: posting.Digested, Posting: survP},
	}

	// Copy has a CURRENT reading; survivor has a STALE reading (TextChanged).
	if err := manualtriage.Set(manualtriage.Dir(state), manualtriage.Reading{
		Key: copyKey, Slots: ndValidSlots(), Model: "claude-sonnet-4-6", At: t0,
		Text: manualtriage.TextSHA256(copyP), Prompt: strings.Repeat("b", 64),
	}); err != nil {
		t.Fatal(err)
	}
	if err := manualtriage.Set(manualtriage.Dir(state), manualtriage.Reading{
		Key: survKey, Slots: ndValidSlots(), Model: "claude-sonnet-4-6", At: t0,
		Text: manualtriage.TextSHA256(staleSurvP), Prompt: strings.Repeat("b", 64),
	}); err != nil {
		t.Fatal(err)
	}

	w := readWorkedOnWith(state, recs, nil)
	if !w.protects(copyKey, survKey) {
		t.Fatal("stale survivor reading (TextChanged) released a copy with a current reading")
	}

	// Stale copy reading does not block folding.
	staleCopyState := t.TempDir()
	if err := manualtriage.Set(manualtriage.Dir(staleCopyState), manualtriage.Reading{
		Key: copyKey, Slots: ndValidSlots(), Model: "claude-sonnet-4-6", At: t0,
		Text: manualtriage.TextSHA256(staleSurvP), Prompt: strings.Repeat("b", 64),
	}); err != nil {
		t.Fatal(err)
	}
	w2 := readWorkedOnWith(staleCopyState, recs, nil)
	if w2.protects(copyKey, survKey) {
		t.Fatal("stale copy reading blocked folding")
	}
}

// Acceptance Criterion 5: A copy labeled in a configured eval_labels_dirs path
// stays protected, and external label files are not mutated without explicit
// opt-in.
func TestNearDupExternalLabelsProtectedAndReadOnlyByDefault(t *testing.T) {
	extDir := filepath.Join(t.TempDir(), "git-labels")
	w, state, led := ndTransferFixture(t, func(c *config.Config) {
		c.EvalLabelsDirs = []string{extDir}
	})
	t0 := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	t1 := t0.Add(time.Hour)
	jd := ndSampleJD()

	surv := seedDigested(t, led, "gh:acme:1", "Acme", "Senior Engineer", "Remote", jd, t0)
	copyRec := seedDigested(t, led, "dc:dice:1", "Acme", "Senior Engineer", "Remote", jd, t1)

	es, err := eval.NewStore(extDir, filepath.Join(state, "eval", "text"))
	if err != nil {
		t.Fatal(err)
	}
	if err := es.Put(eval.Entry{Key: copyRec.Key, Labels: map[string]string{eval.WouldApply: "yes"}, Source: eval.SourceManual}); err != nil {
		t.Fatal(err)
	}
	before, err := os.ReadFile(filepath.Join(extDir, eval.LabelsFile))
	if err != nil {
		t.Fatal(err)
	}

	// Default (RewriteExternalEvalLabels=false): copy stays open and file is untouched.
	rep, err := w.annotateNearDups(context.Background(), w.markProtector(), t1.Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if rep.DigestedBoardKept != 1 || rep.DigestedBoardDuplicates != 0 {
		t.Fatalf("report without opt-in = %+v, want DigestedBoardKept=1", rep)
	}
	after, _ := os.ReadFile(filepath.Join(extDir, eval.LabelsFile))
	if string(after) != string(before) {
		t.Fatal("external labels file was mutated without opt-in")
	}

	// With explicit opt-in: external label migrates and copy folds.
	w.cfg.RewriteExternalEvalLabels = true
	rep, err = w.annotateNearDups(context.Background(), w.markProtector(), t1.Add(2*time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if rep.DigestedBoardDuplicates != 1 || rep.DigestedBoardKept != 0 {
		t.Fatalf("report with opt-in = %+v, want DigestedBoardDuplicates=1", rep)
	}
	labels, _, err := es.Labels()
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := labels[copyRec.Key]; ok || labels[surv.Key].Labels[eval.WouldApply] != "yes" {
		t.Fatalf("external labels after opt-in = %+v", labels)
	}
}

// Guardrail 4: A corrupt transfer journal fails closed, leaves copies open,
// and reports in WorkedOnUnread without quoting any posting key.
func TestNearDupCorruptJournalFailsClosedAndReportsWorkedOnUnread(t *testing.T) {
	w, state, led := ndTransferFixture(t, nil)
	t0 := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	t1 := t0.Add(time.Hour)
	jd := ndSampleJD()

	seedDigested(t, led, "gh:acme:1", "Acme", "Senior Engineer", "Remote", jd, t0)
	copyRec := seedDigested(t, led, "dc:dice:1", "Acme", "Senior Engineer", "Remote", jd, t1)

	if err := os.WriteFile(filepath.Join(state, worktransfer.JournalName), []byte("{corrupt"), 0o600); err != nil {
		t.Fatal(err)
	}

	rep, err := w.annotateNearDups(context.Background(), w.markProtector(), t1.Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if rep.DigestedBoardKept != 1 || rep.DigestedBoardDuplicates != 0 {
		t.Fatalf("report = %+v, want DigestedBoardKept=1", rep)
	}
	if !strings.Contains(w.nearDup.WorkedOnUnread, "transfer journal") {
		t.Fatalf("WorkedOnUnread = %q, want mention of transfer journal", w.nearDup.WorkedOnUnread)
	}
	if strings.Contains(w.nearDup.WorkedOnUnread, string(copyRec.Key)) {
		t.Fatalf("WorkedOnUnread %q quotes posting key", w.nearDup.WorkedOnUnread)
	}
}
