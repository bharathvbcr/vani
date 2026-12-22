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

	"github.com/bharathvbcr/Vani/internal/eval"
	"github.com/bharathvbcr/Vani/internal/ledger"
	"github.com/bharathvbcr/Vani/internal/manualtriage"
	"github.com/bharathvbcr/Vani/internal/posting"
)

func seedExportLedger(t *testing.T, state string, descs map[string]string) {
	t.Helper()
	l, err := ledger.Open(filepath.Join(state, "ledger"))
	if err != nil {
		t.Fatal(err)
	}
	for k, d := range descs {
		p := posting.Posting{Key: posting.Key(k), ATS: "gh", Company: "Acme", Title: "Engineer", Description: d}
		ann := map[string]string{"note": "FAKE-PERSONAL-NOTE Jane Doe +1-555-0100"}
		if err := l.Append(context.Background(), ledger.Event{V: 1, At: jobsT0, Key: p.Key, Status: posting.Digested, Posting: &p, Annotations: ann}); err != nil {
			t.Fatal(err)
		}
	}
	if err := l.Close(); err != nil {
		t.Fatal(err)
	}
}

func exportFile(state string) string {
	return filepath.Join(state, "export", "heldout", "owner_labels.jsonl")
}

func TestExportHeldoutWritesKeysAndHashesOnly(t *testing.T) {
	_, state := setup(t)
	mustCode(t, 0, "init")
	seedExportLedger(t, state, map[string]string{"gh:1": "Build  things", "gh:2": "Other", "gh:3": "unlabelled"})
	putEntry(t, state, eval.Entry{Key: "gh:1", Labels: map[string]string{"role_fit": "strong_fit"}})
	putEntry(t, state, eval.Entry{Key: "gh:2", Labels: map[string]string{eval.WouldApply: "yes"}, Source: "decile:3", PSelect: 0.2})

	o, _ := mustCode(t, 0, "export", "heldout")
	if !strings.Contains(o, "exported 2") {
		t.Fatalf("stdout %q", o)
	}
	b, err := os.ReadFile(exportFile(state))
	if err != nil {
		t.Fatal(err)
	}
	want1, _ := eval.NormalizedTextSHA256("Build things")
	if !strings.Contains(string(b), `"key":"gh:1","text_sha256":"`+want1+`"`) || strings.Contains(string(b), "gh:3") {
		t.Fatalf("export:\n%s", b)
	}
	for _, leak := range []string{"FAKE-PERSONAL", "Jane", "555", "Build", "strong_fit", "decile", "Acme"} {
		if strings.Contains(string(b), leak) {
			t.Errorf("export leaks %q", leak)
		}
	}
	// Idempotent: the same labels give the same bytes.
	mustCode(t, 0, "export", "heldout")
	b2, _ := os.ReadFile(exportFile(state))
	if !bytes.Equal(b, b2) {
		t.Fatalf("re-export differs:\n%s\n%s", b, b2)
	}
}

func TestExportHeldoutCustomOutReplacesAtomicallyAndNoFollow(t *testing.T) {
	_, state := setup(t)
	mustCode(t, 0, "init")
	seedExportLedger(t, state, map[string]string{"gh:1": "text"})
	putEntry(t, state, eval.Entry{Key: "gh:1", Labels: map[string]string{"role_fit": "strong_fit"}})
	dir := t.TempDir()
	victim := filepath.Join(dir, "victim")
	if err := os.WriteFile(victim, []byte("keep"), 0o600); err != nil {
		t.Fatal(err)
	}
	out := filepath.Join(dir, "owner.jsonl")
	if err := os.Symlink(victim, out); err != nil {
		t.Fatal(err)
	}
	mustCode(t, 0, "export", "heldout", "--out", out)
	if b, _ := os.ReadFile(victim); string(b) != "keep" {
		t.Fatalf("export wrote through a symlink: %q", b)
	}
	if fi, err := os.Lstat(out); err != nil || !fi.Mode().IsRegular() {
		t.Fatalf("out is not a regular file: %v", err)
	}
	// The export lock sits beside the output as <out>.lock; nothing else.
	ents, _ := os.ReadDir(dir)
	var names []string
	for _, ent := range ents {
		names = append(names, ent.Name())
	}
	if len(names) != 3 || names[0] != "owner.jsonl" || names[1] != "owner.jsonl.lock" || names[2] != "victim" {
		t.Errorf("temp files left behind: %v", names)
	}
}

func TestExportHeldoutReportsMissingLedgerText(t *testing.T) {
	_, state := setup(t)
	mustCode(t, 0, "init")
	seedExportLedger(t, state, map[string]string{"gh:1": "text"})
	putEntry(t, state, eval.Entry{Key: "gh:1", Labels: map[string]string{"role_fit": "strong_fit"}})
	putEntry(t, state, eval.Entry{Key: "gh:ghost", Labels: map[string]string{"role_fit": "strong_fit"}})
	o, e := mustCode(t, 1, "export", "heldout")
	if !strings.Contains(e, "gh:ghost") || !strings.Contains(o, "exported 1") {
		t.Fatalf("stdout %q stderr %q", o, e)
	}
	b, _ := os.ReadFile(exportFile(state))
	if strings.Contains(string(b), "ghost") {
		t.Fatalf("missing key exported: %s", b)
	}
}

// export posting-fingerprints signs the labelled postings it has text for,
// names each it has not (exit 1), and with --json says the same as one
// document whose count is read back from the file written.
func TestExportPostingFingerprints(t *testing.T) {
	_, state := setup(t)
	mustCode(t, 0, "init")
	long := "build the inference stack for large language models on gpus at scale"
	seedExportLedger(t, state, map[string]string{"gh:1": long, "gh:2": long + " with rust"})
	putEntry(t, state, eval.Entry{Key: "gh:1", Labels: map[string]string{"role_fit": "strong_fit"}})
	putEntry(t, state, eval.Entry{Key: "gh:2", Labels: map[string]string{"role_fit": "strong_fit"}})
	path := filepath.Join(state, "export", "heldout", "signatures.json")

	o, _ := mustCode(t, 0, "export", "posting-fingerprints")
	if !strings.Contains(o, "exported 2 posting fingerprint(s) to "+path) {
		t.Fatalf("stdout %q", o)
	}
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var doc struct {
		Entries []struct {
			Key string `json:"key"`
		} `json:"entries"`
	}
	if err := json.Unmarshal(b, &doc); err != nil || len(doc.Entries) != 2 || strings.Contains(string(b), "inference") {
		t.Fatalf("export (%v):\n%s", err, b)
	}

	putEntry(t, state, eval.Entry{Key: "gh:ghost", Labels: map[string]string{"role_fit": "strong_fit"}})
	o, e := mustCode(t, 1, "export", "posting-fingerprints")
	if !strings.Contains(o, "exported 2") || !strings.Contains(e, "gh:ghost") || !strings.Contains(e, "1 labelled posting(s) have no text") {
		t.Fatalf("stdout %q stderr %q", o, e)
	}
	o, _ = mustCode(t, 1, "export", "posting-fingerprints", "--json")
	var r heldoutReply
	dec := json.NewDecoder(strings.NewReader(o))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&r); err != nil || r.Path != path || r.Exported != 2 || len(r.Missing) != 1 || r.Missing[0] != "gh:ghost" ||
		r.Code != codeRuntime || !strings.Contains(r.Error, "no text") || dec.More() {
		t.Fatalf("reply %+v (%v): %s", r, err, o)
	}
	// Nothing labelled with text is an error, not an empty export.
	_, state2 := setup(t)
	mustCode(t, 0, "init")
	putEntry(t, state2, eval.Entry{Key: "gh:ghost", Labels: map[string]string{"role_fit": "strong_fit"}})
	if _, e := mustCode(t, 1, "export", "posting-fingerprints"); !strings.Contains(e, "no held-out posting text") {
		t.Errorf("stderr %q", e)
	}
}

func TestExportUsage(t *testing.T) {
	setup(t)
	mustCode(t, 2, "export")
	mustCode(t, 2, "export", "bogus")
	mustCode(t, 2, "export", "heldout", "extra")
	mustCode(t, 2, "export", "retriage", "extra")
}

func TestExportRetriageWritesFoldedBoundTeacherCompatibleJSONL(t *testing.T) {
	_, state := setup(t)
	mustCode(t, 0, "init")
	rdir := manualtriage.Dir(state)
	fixtureSHA := strings.Repeat("f", 64)
	promptHash := strings.Repeat("a", 64)
	textHash := strings.Repeat("1", 64)
	promptStore := strings.Repeat("2", 64)

	slots := map[string]string{
		"role_fit":    "strong_fit",
		"seniority":   "senior",
		"sponsorship": "sponsors_visa",
		"work_mode":   "remote",
	}
	if err := manualtriage.Set(rdir, manualtriage.Reading{
		Key: "gh:acme:1", Slots: slots, Model: "claude-sonnet-5-5", At: jobsT0,
		Text: textHash, Prompt: promptStore,
		TextSHA256: eval.HashText("text one"), FixtureSHA: fixtureSHA, PromptHash: promptHash,
	}); err != nil {
		t.Fatal(err)
	}
	if err := manualtriage.Set(rdir, manualtriage.Reading{
		Key: "gh:acme:cleared", Slots: slots, Model: "claude-sonnet-5-5", At: jobsT0,
		Text: textHash, Prompt: promptStore,
		TextSHA256: eval.HashText("cleared"), FixtureSHA: fixtureSHA, PromptHash: promptHash,
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := manualtriage.Clear(rdir, "gh:acme:cleared", jobsT0.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	if err := manualtriage.Set(rdir, manualtriage.Reading{
		Key: "gh:acme:unbound", Slots: slots, Model: "claude-sonnet-5-5", At: jobsT0,
		Text: textHash, Prompt: promptStore,
	}); err != nil {
		t.Fatal(err)
	}

	defOut := filepath.Join(state, "export", "retriage", "readings.jsonl")
	o, _ := mustCode(t, 0, "export", "retriage")
	if !strings.Contains(o, "exported 1 bound retriage reading(s) (1 unbound skipped) to "+defOut) {
		t.Fatalf("stdout %q", o)
	}
	b1, err := os.ReadFile(defOut)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(b1), "gh:acme:cleared") || strings.Contains(string(b1), "gh:acme:unbound") {
		t.Fatalf("cleared or unbound key leaked into export:\n%s", b1)
	}
	if strings.Contains(string(b1), `"op"`) {
		t.Fatalf("event-log op field leaked into export:\n%s", b1)
	}
	var row manualtriage.ExportRow
	dec := json.NewDecoder(bytes.NewReader(b1))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&row); err != nil {
		t.Fatalf("decode export row: %v\n%s", err, b1)
	}
	if row.SchemaVersion != manualtriage.ExportSchemaVersion || row.V != manualtriage.ExportVersion || row.Key != "gh:acme:1" {
		t.Fatalf("unexpected row: %+v", row)
	}
	if row.Slots["role_fit"] != (manualtriage.ExportSlot{Reading: "answered", Value: "strong_fit"}) {
		t.Fatalf("unexpected role_fit slot: %+v", row.Slots["role_fit"])
	}

	// Deterministic re-export with --json and custom --out (symlink safe).
	dir := t.TempDir()
	victim := filepath.Join(dir, "victim")
	if err := os.WriteFile(victim, []byte("keep"), 0o600); err != nil {
		t.Fatal(err)
	}
	customOut := filepath.Join(dir, "retriage.jsonl")
	if err := os.Symlink(victim, customOut); err != nil {
		t.Fatal(err)
	}
	jo, _ := mustCode(t, 0, "export", "retriage", "--json", "--out", customOut)
	var rep retriageExportReply
	jdec := json.NewDecoder(strings.NewReader(jo))
	jdec.DisallowUnknownFields()
	if err := jdec.Decode(&rep); err != nil || rep.Path != customOut || rep.SchemaVersion != manualtriage.ExportSchemaVersion ||
		rep.Exported != 1 || rep.SkippedUnbound != 1 || jdec.More() {
		t.Fatalf("json reply %+v (%v): %s", rep, err, jo)
	}
	if vb, _ := os.ReadFile(victim); string(vb) != "keep" {
		t.Fatalf("export wrote through symlink: %q", vb)
	}
	b2, err := os.ReadFile(customOut)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(b1, b2) {
		t.Fatalf("re-export bytes differ:\n%s\n%s", b1, b2)
	}
}

// The export follows a newly written label through the store hook that every
// label path (label session, audit answer) shares.
func TestReexportOnNewLabel(t *testing.T) {
	_, state := setup(t)
	mustCode(t, 0, "init")
	seedExportLedger(t, state, map[string]string{"gh:1": "one", "gh:2": "two"})
	e := &env{stateDir: state, stdout: &bytes.Buffer{}, stderr: &bytes.Buffer{}}
	s, err := e.openEvalStore("")
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Put(eval.Entry{Key: "gh:1", Labels: map[string]string{"role_fit": "strong_fit"}}); err != nil {
		t.Fatal(err)
	}
	b1, err := os.ReadFile(exportFile(state))
	if err != nil || strings.Count(string(b1), "\n") != 1 {
		t.Fatalf("after first label: %q %v", b1, err)
	}
	if err := s.Put(eval.Entry{Key: "gh:2", Labels: map[string]string{"role_fit": "strong_fit"}}); err != nil {
		t.Fatal(err)
	}
	b2, _ := os.ReadFile(exportFile(state))
	if strings.Count(string(b2), "\n") != 2 || !strings.Contains(string(b2), "gh:2") {
		t.Fatalf("after second label: %q", b2)
	}
	// Relabelling the same posting changes no byte.
	if err := s.Put(eval.Entry{Key: "gh:2", Labels: map[string]string{"role_fit": "mismatch_domain"}}); err != nil {
		t.Fatal(err)
	}
	if b3, _ := os.ReadFile(exportFile(state)); !bytes.Equal(b2, b3) {
		t.Fatalf("relabel changed the export")
	}
}

func TestReexportUpdatesSignaturesAlongsideHeldout(t *testing.T) {
	_, state := setup(t)
	mustCode(t, 0, "init")
	unicodeDesc := "Senior engineer in Montréal and Zürich reviewing résumé drafts for ΟΔΟΣ and ΣΥΣΤΗΜΑ teams"
	seedExportLedger(t, state, map[string]string{"gh:u1": unicodeDesc})
	e := &env{stateDir: state, stdout: &bytes.Buffer{}, stderr: &bytes.Buffer{}}
	s, err := e.openEvalStore("")
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Put(eval.Entry{Key: "gh:u1", Labels: map[string]string{"role_fit": "strong_fit"}}); err != nil {
		t.Fatal(err)
	}
	if b, err := os.ReadFile(exportFile(state)); err != nil || !strings.Contains(string(b), "gh:u1") {
		t.Fatalf("owner_labels.jsonl not updated: %q %v", b, err)
	}
	sigPath := filepath.Join(state, "export", "heldout", "signatures.json")
	sigBytes, err := os.ReadFile(sigPath)
	if err != nil {
		t.Fatalf("signatures.json not written by reexportHeldout: %v", err)
	}
	var doc struct {
		Entries []struct {
			Key       string   `json:"key"`
			Ngrams    uint64   `json:"n_ngrams"`
			Signature []string `json:"signature"`
		} `json:"entries"`
	}
	if err := json.Unmarshal(sigBytes, &doc); err != nil {
		t.Fatal(err)
	}
	if len(doc.Entries) != 1 || doc.Entries[0].Key != "gh:u1" || doc.Entries[0].Ngrams != 7 || doc.Entries[0].Signature[0] != "038f698ac8a89232" {
		t.Fatalf("unexpected signatures.json: %+v", doc.Entries)
	}
}

func TestExportPostingFingerprintsSkipsShortPosting(t *testing.T) {
	_, state := setup(t)
	mustCode(t, 0, "init")
	long := "build the inference stack for large language models on gpus at scale"
	seedExportLedger(t, state, map[string]string{
		"gh:short": "five short words right here",
		"gh:valid": long,
	})
	putEntry(t, state, eval.Entry{Key: "gh:short", Labels: map[string]string{"role_fit": "strong_fit"}})
	putEntry(t, state, eval.Entry{Key: "gh:valid", Labels: map[string]string{"role_fit": "strong_fit"}})

	o, e := mustCode(t, 0, "export", "posting-fingerprints")
	if !strings.Contains(o, "exported 1 posting fingerprint(s)") {
		t.Fatalf("stdout %q", o)
	}
	if !strings.Contains(e, "gh:short") || !strings.Contains(e, "fewer than 8 words") {
		t.Fatalf("stderr missing short-posting warning: %q", e)
	}
	sigPath := filepath.Join(state, "export", "heldout", "signatures.json")
	b, err := os.ReadFile(sigPath)
	if err != nil {
		t.Fatal(err)
	}
	var doc struct {
		Entries []struct {
			Key string `json:"key"`
		} `json:"entries"`
	}
	if err := json.Unmarshal(b, &doc); err != nil || len(doc.Entries) != 1 || doc.Entries[0].Key != "gh:valid" {
		t.Fatalf("unexpected signatures.json (%v): %s", err, b)
	}
}

func TestReexportDualSnapshotOnEditedPosting(t *testing.T) {
	_, state := setup(t)
	mustCode(t, 0, "init")
	orig := "Original senior engineer description in Montréal building distributed systems for our core team"
	edited := "Edited senior engineer description in Zürich building inference systems for our platform team"
	seedExportLedger(t, state, map[string]string{"gh:ed": edited})

	e := &env{stateDir: state, stdout: &bytes.Buffer{}, stderr: &bytes.Buffer{}}
	s, err := e.openEvalStore("")
	if err != nil {
		t.Fatal(err)
	}
	hOrig, err := s.PutText(orig)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Put(eval.Entry{Key: "gh:ed", Labels: map[string]string{"role_fit": "strong_fit"}, TextSHA256: hOrig}); err != nil {
		t.Fatal(err)
	}
	heldBytes, err := os.ReadFile(exportFile(state))
	if err != nil {
		t.Fatal(err)
	}
	wantCur, _ := eval.NormalizedTextSHA256(edited)
	wantOrig, _ := eval.NormalizedTextSHA256(orig)
	if !strings.Contains(string(heldBytes), wantCur) || !strings.Contains(string(heldBytes), wantOrig) {
		t.Fatalf("owner_labels.jsonl missing edited or original hash:\n%s", heldBytes)
	}
	sigBytes, err := os.ReadFile(filepath.Join(state, "export", "heldout", "signatures.json"))
	if err != nil {
		t.Fatal(err)
	}
	var doc struct {
		Entries []struct {
			Key string `json:"key"`
		} `json:"entries"`
	}
	if err := json.Unmarshal(sigBytes, &doc); err != nil {
		t.Fatal(err)
	}
	if len(doc.Entries) != 2 || doc.Entries[0].Key != "gh:ed" || doc.Entries[1].Key != "gh:ed#orig" {
		t.Fatalf("unexpected dual-snapshot entries: %+v", doc.Entries)
	}
}
