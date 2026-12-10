package worktransfer

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/bharathvbcr/Vani/internal/decide/jdtriage"
	"github.com/bharathvbcr/Vani/internal/eval"
	"github.com/bharathvbcr/Vani/internal/letterstore"
	"github.com/bharathvbcr/Vani/internal/manualtriage"
	"github.com/bharathvbcr/Vani/internal/marks"
	"github.com/bharathvbcr/Vani/internal/posting"
	"github.com/bharathvbcr/Vani/internal/resumestore"
)

func sampleSlots() map[string]string {
	out := map[string]string{}
	for name, opts := range jdtriage.SlotValues() {
		out[name] = opts[0]
	}
	return out
}

func saveResume(t *testing.T, stateDir string, key posting.Key) {
	t.Helper()
	rs, err := resumestore.Open(stateDir)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := rs.Save(context.Background(), string(key), resumestore.Meta{
		Source:    "tailored",
		Checks:    resumestore.Checks{Eligibility: "current", Lint: "passed", Fit: "passed", Figures: "verified"},
		Pages:     1,
		Selection: json.RawMessage(`{"sections":[]}`),
	}, []byte("%PDF-1.4\nresume")); err != nil {
		t.Fatal(err)
	}
}

func saveLetter(t *testing.T, stateDir string, key posting.Key, body string) {
	t.Helper()
	ls, err := letterstore.Open(stateDir)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ls.Save(context.Background(), string(key), body, "ok", nil); err != nil {
		t.Fatal(err)
	}
}

func TestTransferAllFiveStores(t *testing.T) {
	state := t.TempDir()
	ctx := context.Background()
	t0 := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	const copyKey, survKey posting.Key = "dc:dice:1", "gh:acme:1"

	if _, err := marks.SetApplied(marks.Dir(state), copyKey, 1, t0); err != nil {
		t.Fatal(err)
	}
	if _, err := marks.SetNote(marks.Dir(state), copyKey, "strong match", t0); err != nil {
		t.Fatal(err)
	}
	if _, err := marks.SetStage(marks.Dir(state), copyKey, marks.StageScreening, t0.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	survP := posting.Posting{Key: survKey, Title: "Senior ML", Location: "Remote", Description: "Build models."}
	if err := manualtriage.Set(manualtriage.Dir(state), manualtriage.Reading{
		Key: copyKey, Slots: sampleSlots(), Model: "claude-sonnet-4-6", At: t0,
		Text: strings.Repeat("a", 64), Prompt: strings.Repeat("b", 64),
	}); err != nil {
		t.Fatal(err)
	}
	es, err := eval.NewStore(filepath.Join(state, "eval", "labels"), filepath.Join(state, "eval", "text"))
	if err != nil {
		t.Fatal(err)
	}
	if err := es.Put(eval.Entry{Key: copyKey, Labels: map[string]string{eval.WouldApply: "yes"}, Source: eval.SourceManual}); err != nil {
		t.Fatal(err)
	}
	saveResume(t, state, copyKey)
	saveLetter(t, state, copyKey, "Dear Acme team.")

	c := &Coordinator{StateDir: state, Now: func() time.Time { return t0.Add(2 * time.Hour) }}
	res, err := c.Transfer(ctx, Request{
		Copy:             copyKey,
		Survivor:         survKey,
		SurvivorTextHash: manualtriage.TextSHA256(survP),
		Marks:            true,
		ManualTriage:     true,
		Labels:           true,
		Resumes:          true,
		Letters:          true,
	})
	if err != nil || !res.Transferred || res.Collision || res.Blocked {
		t.Fatalf("Transfer = %+v, %v", res, err)
	}

	// Verify all five stores now live on survivor and are gone from copy.
	m, err := marks.Read(marks.Dir(state))
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := m[copyKey]; ok {
		t.Fatal("copy still in marks")
	}
	if m[survKey].Mark != marks.Applied || m[survKey].Note != "strong match" || m[survKey].Stage != marks.StageScreening {
		t.Fatalf("survivor marks = %+v", m[survKey])
	}

	mt, err := manualtriage.Read(manualtriage.Dir(state))
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := mt[copyKey]; ok {
		t.Fatal("copy still in manualtriage")
	}
	if mt[survKey].StateOf(survP, false) != manualtriage.Current {
		t.Fatalf("survivor reading state = %s, want Current", mt[survKey].StateOf(survP, false))
	}

	labels, _, err := es.Labels()
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := labels[copyKey]; ok || labels[survKey].Labels[eval.WouldApply] != "yes" {
		t.Fatalf("labels = %+v", labels)
	}

	rs, _ := resumestore.Open(state)
	if has, _ := rs.Exists(string(copyKey)); has {
		t.Fatal("copy resume still exists")
	}
	if has, _ := rs.Exists(string(survKey)); !has {
		t.Fatal("survivor resume missing")
	}

	ls, _ := letterstore.Open(state)
	if has, _ := ls.Exists(string(copyKey)); has {
		t.Fatal("copy letter still exists")
	}
	if txt, err := ls.Text(string(survKey), 1); err != nil || txt != "Dear Acme team." {
		t.Fatalf("survivor letter = %q, %v", txt, err)
	}
}

func TestTransferCollisionRefusesWithZeroMutations(t *testing.T) {
	state := t.TempDir()
	ctx := context.Background()
	t0 := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	const copyKey, survKey posting.Key = "dc:dice:1", "gh:acme:1"

	if _, err := marks.SetMark(marks.Dir(state), copyKey, marks.Saved, t0); err != nil {
		t.Fatal(err)
	}
	saveResume(t, state, copyKey)
	// Collision in letterstore: survivor already has a letter!
	saveLetter(t, state, copyKey, "Copy letter.")
	saveLetter(t, state, survKey, "Survivor letter.")

	c := &Coordinator{StateDir: state, Now: func() time.Time { return t0.Add(time.Hour) }}
	res, err := c.Transfer(ctx, Request{
		Copy: copyKey, Survivor: survKey,
		Marks: true, Resumes: true, Letters: true,
	})
	if err != nil || !res.Collision || res.Transferred {
		t.Fatalf("Transfer collision = %+v, %v", res, err)
	}
	// Marks and resumes must NOT have moved either!
	m, _ := marks.Read(marks.Dir(state))
	if m[copyKey].Mark != marks.Saved || m[survKey].Mark != marks.None {
		t.Fatalf("marks mutated on collision: %+v", m)
	}
	rs, _ := resumestore.Open(state)
	if has, _ := rs.Exists(string(copyKey)); !has {
		t.Fatal("copy resume moved despite letter collision")
	}
	if has, _ := rs.Exists(string(survKey)); has {
		t.Fatal("survivor gained resume despite letter collision")
	}
}

func TestTransferCrashAfterResumeMoveRecoversCleanly(t *testing.T) {
	state := t.TempDir()
	ctx := context.Background()
	t0 := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	const copyKey, survKey posting.Key = "dc:dice:1", "gh:acme:1"

	if _, err := marks.SetMark(marks.Dir(state), copyKey, marks.Saved, t0); err != nil {
		t.Fatal(err)
	}
	saveResume(t, state, copyKey)
	saveLetter(t, state, copyKey, "Cover letter body.")

	boom := errors.New("power loss after resume move")
	c := &Coordinator{
		StateDir: state,
		Now:      func() time.Time { return t0.Add(time.Hour) },
		crash: func(step string) error {
			if step == StoreResumes {
				return boom
			}
			return nil
		},
	}
	_, err := c.Transfer(ctx, Request{
		Copy: copyKey, Survivor: survKey,
		Marks: true, Resumes: true, Letters: true,
	})
	if !errors.Is(err, boom) {
		t.Fatalf("crashed Transfer err = %v, want boom", err)
	}
	// Resume moved, letter did NOT move yet, journal is still pending.
	ls, _ := letterstore.Open(state)
	if has, _ := ls.Exists(string(copyKey)); !has {
		t.Fatal("expected copy letter to still be at copyKey before recovery")
	}

	// Next run recovers cleanly from the pending journal.
	c2 := &Coordinator{StateDir: state, Now: func() time.Time { return t0.Add(2 * time.Hour) }}
	recovered, err := c2.Recover(ctx)
	if err != nil || !recovered {
		t.Fatalf("Recover = %v, %v; want true, nil", recovered, err)
	}
	if has, _ := ls.Exists(string(copyKey)); has {
		t.Fatal("copy letter still exists after recovery")
	}
	if txt, err := ls.Text(string(survKey), 1); err != nil || txt != "Cover letter body." {
		t.Fatalf("survivor letter after recovery = %q, %v", txt, err)
	}
	// Second Recover is a no-op because journal is now "done".
	recovered, err = c2.Recover(ctx)
	if err != nil || recovered {
		t.Fatalf("second Recover = %v, %v; want false, nil", recovered, err)
	}
}

func TestTransferExternalLabelsReadOnlyByDefaultAndOptIn(t *testing.T) {
	state := t.TempDir()
	extDir := filepath.Join(t.TempDir(), "git-labels")
	ctx := context.Background()
	const copyKey, survKey posting.Key = "dc:dice:1", "gh:acme:1"

	es, err := eval.NewStore(extDir, filepath.Join(state, "eval", "text"))
	if err != nil {
		t.Fatal(err)
	}
	if err := es.Put(eval.Entry{Key: copyKey, Labels: map[string]string{eval.WouldApply: "yes"}, Source: eval.SourceManual}); err != nil {
		t.Fatal(err)
	}
	before, err := os.ReadFile(filepath.Join(extDir, eval.LabelsFile))
	if err != nil {
		t.Fatal(err)
	}

	// Default (RewriteExternalLabels=false): blocked, file untouched.
	c := &Coordinator{StateDir: state}
	res, err := c.Transfer(ctx, Request{Copy: copyKey, Survivor: survKey, ExternalDirs: []string{extDir}})
	if err != nil || !res.Blocked || res.Transferred {
		t.Fatalf("default Transfer = %+v, %v; want Blocked=true", res, err)
	}
	after, _ := os.ReadFile(filepath.Join(extDir, eval.LabelsFile))
	if string(after) != string(before) {
		t.Fatal("external labels file was mutated without opt-in")
	}

	// With opt-in (RewriteExternalLabels=true): transfers cleanly.
	c.RewriteExternalLabels = true
	res, err = c.Transfer(ctx, Request{Copy: copyKey, Survivor: survKey, ExternalDirs: []string{extDir}})
	if err != nil || !res.Transferred {
		t.Fatalf("opt-in Transfer = %+v, %v", res, err)
	}
	labels, _, err := es.Labels()
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := labels[copyKey]; ok || labels[survKey].Labels[eval.WouldApply] != "yes" {
		t.Fatalf("external labels after opt-in = %+v", labels)
	}
}

func TestRecoverCorruptJournalFailsClosed(t *testing.T) {
	state := t.TempDir()
	if err := os.WriteFile(filepath.Join(state, JournalName), []byte("{corrupt"), 0o600); err != nil {
		t.Fatal(err)
	}
	c := &Coordinator{StateDir: state}
	_, err := c.Recover(context.Background())
	if err == nil || StoreOf(err) != "transfer journal" {
		t.Fatalf("Recover corrupt journal err = %v (store %q)", err, StoreOf(err))
	}
}
