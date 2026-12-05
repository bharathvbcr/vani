package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/bharathvbcr/Vani/internal/decide/kbmatch"
	"github.com/bharathvbcr/Vani/internal/eval"
	"github.com/bharathvbcr/Vani/internal/posting"
)

// kbmatch.record_readings keeps each full-digest kb_match reading as a teacher
// row (hashes and readings only), so Lappi's relevance family has teacher data
// from the same run that fills kbmatch.json. It is off by default.

func teacherRows(t *testing.T, state string) *eval.TeacherStore {
	t.Helper()
	s, err := eval.OpenTeacherStore(filepath.Join(state, eval.TeacherFile))
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func TestKBMatchRecordsNothingByDefault(t *testing.T) {
	k := twoPostings(t)
	useFake(t, &fakeKB{answer: byTitle(map[string]string{"Inference Engineer": "core"})})
	mustCode(t, 0, "kbmatch", "run", "--no-retrieve")
	if _, err := os.Stat(filepath.Join(k.state, eval.TeacherFile)); err == nil {
		t.Fatal("kbmatch run wrote teacher readings with kbmatch.record_readings off")
	}
}

func TestKBMatchRecordsStructureOnlyTeacherRowsWhenOn(t *testing.T) {
	k := twoPostings(t)
	k.cfg.KBMatch.RecordReadings = true
	k.save(t)
	// One answered, one abstained: both are readings and both are kept.
	useFake(t, &fakeKB{answer: byTitle(map[string]string{"Inference Engineer": "core"})})
	mustCode(t, 0, "kbmatch", "run", "--no-retrieve")

	s := teacherRows(t, k.state)
	if s.Len() != 2 {
		t.Fatalf("%d teacher rows, want 2 (one answered, one abstained)", s.Len())
	}
	var answered, abstained int
	for _, key := range []string{"gh:a:1", "gh:a:2"} {
		row, ok := s.Latest(posting.Key(key), kbmatch.Task, "claude-test")
		if !ok {
			t.Fatalf("no kb_match row for %s", key)
		}
		if row.DigestSHA == "" || row.FixtureSHA == "" || row.PromptHash == "" || row.RenderSHA256 == "" {
			t.Errorf("row %s lacks its identity: %+v", key, row)
		}
		switch r := row.Slots[kbmatch.Slot]; {
		case r.Reading == "answered" && r.Value == "core":
			answered++
		case r.Reading == "abstained" && r.Value == "":
			abstained++
		default:
			t.Errorf("row %s slot %+v", key, r)
		}
	}
	if answered != 1 || abstained != 1 {
		t.Errorf("answered %d abstained %d, want 1 and 1", answered, abstained)
	}

	// Structure only: no posting, title, company, digest or summary text.
	raw, err := os.ReadFile(filepath.Join(k.state, eval.TeacherFile))
	if err != nil {
		t.Fatal(err)
	}
	for _, leak := range []string{"Inference Engineer", "Marketing Lead", "SecretCo", "OtherCo", "serve large language models",
		"Cut decode latency", "early-career ML systems"} {
		if strings.Contains(string(raw), leak) {
			t.Errorf("teacher_readings.jsonl holds %q", leak)
		}
	}

	// Asking again after the store is gone adds no duplicate row.
	if err := os.Remove(filepath.Join(k.state, kbmatch.FileName)); err != nil {
		t.Fatal(err)
	}
	mustCode(t, 0, "kbmatch", "run", "--no-retrieve")
	if n := teacherRows(t, k.state).Len(); n != 2 {
		t.Errorf("%d teacher rows after a second run, want 2", n)
	}
}

// A focused question is not the full-digest question a teacher row's prompt
// hash describes, so recording with retrieval on is refused before anything is
// asked: a check that could not run must not look like one that passed.
func TestKBMatchRecordingWithRetrievalIsRefusedBeforeAsking(t *testing.T) {
	k := twoPostings(t)
	k.cfg.KBMatch.RecordReadings = true
	k.cfg.Semantic.Snapshot = filepath.Join(k.state, "semantic")
	k.save(t)
	f := &fakeKB{answer: byTitle(nil)}
	useFake(t, f)
	_, e := mustCode(t, 2, "kbmatch", "run")
	if !strings.Contains(e, "record_readings") || !strings.Contains(e, "--no-retrieve") {
		t.Errorf("refusal does not say what to do:\n%s", e)
	}
	if len(f.contexts) != 0 {
		t.Error("the model was asked before the refusal")
	}
}

// A teacher row that cannot be written fails the run, but the answer the
// model already gave (and was paid for) is kept in kbmatch.json first, so the
// next run does not ask and pay for it again.
func TestKBMatchKeepsAPaidAnswerWhenItsTeacherRowCannotBeWritten(t *testing.T) {
	k := twoPostings(t)
	k.cfg.KBMatch.RecordReadings = true
	k.save(t)
	teacher := filepath.Join(k.state, eval.TeacherFile)
	if err := os.WriteFile(teacher, nil, 0o400); err != nil {
		t.Fatal(err)
	}
	useFake(t, &fakeKB{answer: byTitle(map[string]string{"Inference Engineer": "core", "Marketing Lead": "core"})})
	_, e := mustCode(t, 1, "kbmatch", "run", "--no-retrieve")
	if !strings.Contains(e, "record reading") {
		t.Errorf("the run does not say the teacher row failed:\n%s", e)
	}
	st, err := kbmatch.OpenStore(filepath.Join(k.state, kbmatch.FileName))
	if err != nil {
		t.Fatal(err)
	}
	if st.Len() != 1 {
		t.Fatalf("kbmatch.json keeps %d answers, want the 1 the model gave before the teacher row failed", st.Len())
	}
}
