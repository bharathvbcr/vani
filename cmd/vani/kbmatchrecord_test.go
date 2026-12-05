package main

import (
	"encoding/json/v2"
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
	f := &fakeKB{answer: byTitle(map[string]string{"Inference Engineer": "core"})}
	useFake(t, f)
	mustCode(t, 0, "kbmatch", "run", "--no-retrieve")

	s := teacherRows(t, k.state)
	if s.Len() != 2 {
		t.Fatalf("%d teacher rows, want 2 (one answered, one abstained)", s.Len())
	}
	// Each row's identity is the run's own: the digest kbmatch.json keeps, the
	// shared kb_match fixture, one prompt hash for the run, and the hash of the
	// question that posting was actually asked.
	var kept struct {
		Entries map[string]struct {
			KB string `json:"kb"`
		} `json:"entries"`
	}
	rawStore, err := os.ReadFile(filepath.Join(k.state, kbmatch.FileName))
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(rawStore, &kept); err != nil {
		t.Fatal(err)
	}
	render := map[string]string{} // title -> hash of the question asked about it
	for _, c := range f.contexts {
		if i := strings.Index(c, "Title: "); i >= 0 {
			render[strings.SplitN(c[i+len("Title: "):], "\n", 2)[0]] = posting.RawSHA256(c)
		}
	}
	want := []struct{ key, title, reading, value string }{
		{"gh:a:1", "Inference Engineer", "answered", "core"},
		{"gh:a:2", "Marketing Lead", "abstained", ""},
	}
	prompt := ""
	for _, w := range want {
		row, ok := s.Latest(posting.Key(w.key), kbmatch.Task, "claude-test")
		if !ok {
			t.Fatalf("no kb_match row for %s", w.key)
		}
		if r := row.Slots[kbmatch.Slot]; r.Reading != w.reading || r.Value != w.value {
			t.Errorf("row %s slot %+v, want %s %q", w.key, r, w.reading, w.value)
		}
		// kbmatch.json keeps the answered posting under the run's digest: the
		// row must name the same one.
		if e, ok := kept.Entries[w.key]; w.reading == "answered" && (!ok || row.DigestSHA != e.KB) {
			t.Errorf("row %s digest %q, want the run's digest %q", w.key, row.DigestSHA, e.KB)
		}
		if row.DigestSHA == "" {
			t.Errorf("row %s has no digest", w.key)
		}
		if row.FixtureSHA != teacherKBMatchFixture() {
			t.Errorf("row %s fixture %q, want %q", w.key, row.FixtureSHA, teacherKBMatchFixture())
		}
		if row.PromptHash == "" || (prompt != "" && row.PromptHash != prompt) {
			t.Errorf("row %s prompt hash %q, want the run's one hash %q", w.key, row.PromptHash, prompt)
		}
		prompt = row.PromptHash
		if row.RenderSHA256 == "" || row.RenderSHA256 != render[w.title] {
			t.Errorf("row %s render %q, want the hash of the question asked about %q", w.key, row.RenderSHA256, w.title)
		}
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

// The same failure under --json: the reply is printed on the error exit too,
// and its result must say what was asked, answered and saved (one question,
// one answer, one kept), not the zero value of a run that never started.
func TestKBMatchJSONResultCountsThePaidAnswerWhenItsTeacherRowCannotBeWritten(t *testing.T) {
	k := twoPostings(t)
	k.cfg.KBMatch.RecordReadings = true
	k.save(t)
	teacher := filepath.Join(k.state, eval.TeacherFile)
	if err := os.WriteFile(teacher, nil, 0o400); err != nil {
		t.Fatal(err)
	}
	useFake(t, &fakeKB{answer: byTitle(map[string]string{"Inference Engineer": "core", "Marketing Lead": "core"})})
	o, _ := mustCode(t, 1, "--json", "kbmatch", "run", "--no-retrieve")
	var got kbmatchRunReply
	if err := json.Unmarshal([]byte(o), &got); err != nil {
		t.Fatalf("stdout is not one JSON object: %v\n%s", err, o)
	}
	if got.Result == nil {
		t.Fatalf("the failed run reports no result:\n%s", o)
	}
	r := got.Result
	if r.Asked != 1 || r.Answered != 1 || r.NotRead != 0 || r.ByValue["core"] != 1 {
		t.Errorf("result = asked %d answered %d not_read %d by_value %v, want 1 asked, 1 answered, 0 not read, core 1:\n%s", r.Asked, r.Answered, r.NotRead, r.ByValue, o)
	}
}

// The model abstains (Ask returns an error, but the backend did answer, so an
// abstention row is due) and that row cannot be written: nothing was answered,
// the question counts as not read, and the run still returns the teacher-row
// error. Asked equals answered plus not read.
func TestKBMatchJSONResultCountsAnAbstentionWhenItsTeacherRowCannotBeWritten(t *testing.T) {
	k := twoPostings(t)
	k.cfg.KBMatch.RecordReadings = true
	k.save(t)
	teacher := filepath.Join(k.state, eval.TeacherFile)
	if err := os.WriteFile(teacher, nil, 0o400); err != nil {
		t.Fatal(err)
	}
	useFake(t, &fakeKB{answer: byTitle(nil)})
	o, _ := mustCode(t, 1, "--json", "kbmatch", "run", "--no-retrieve")
	var got kbmatchRunReply
	if err := json.Unmarshal([]byte(o), &got); err != nil {
		t.Fatalf("stdout is not one JSON object: %v\n%s", err, o)
	}
	if !strings.Contains(got.Error, "record reading") {
		t.Errorf("the reply does not carry the teacher-row error:\n%s", o)
	}
	if got.Result == nil {
		t.Fatalf("the failed run reports no result:\n%s", o)
	}
	r := got.Result
	if r.Asked != 1 || r.Answered != 0 || r.NotRead != 1 || len(r.ByValue) != 0 {
		t.Errorf("result = asked %d answered %d not_read %d by_value %v, want 1, 0, 1, empty:\n%s", r.Asked, r.Answered, r.NotRead, r.ByValue, o)
	}
}
