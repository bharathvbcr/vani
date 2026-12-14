package manualtriage

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/bharathvbcr/Vani/internal/posting"
)

// withProvenance is reading() carrying the teacher store's provenance fields.
func withProvenance(k string) Reading {
	r := reading(k, t0)
	r.TextSHA256, r.FixtureSHA, r.PromptHash = hash('c'), hash('f'), hash('0')
	return r
}

// The fields are written under the teacher store's names (text_sha256,
// fixture_sha, prompt_hash), read back, and carried through a compaction; the
// store's own text and prompt are unchanged.
func TestProvenanceRoundTripsUnderTheTeacherNames(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "retriage")
	want := withProvenance("gh:acme:1")
	must(t, Set(dir, want))
	raw, err := os.ReadFile(file(dir))
	if err != nil {
		t.Fatal(err)
	}
	var line map[string]any
	if err := json.Unmarshal(bytes.TrimSpace(raw), &line); err != nil {
		t.Fatal(err)
	}
	for k, v := range map[string]string{
		"text": want.Text, "prompt": want.Prompt,
		"text_sha256": want.TextSHA256, "fixture_sha": want.FixtureSHA, "prompt_hash": want.PromptHash,
	} {
		if line[k] != v {
			t.Errorf("stored %s = %v, want %s", k, line[k], v)
		}
	}
	check := func(stage string) {
		m, err := Read(dir)
		if err != nil {
			t.Fatalf("%s: %v", stage, err)
		}
		got := m["gh:acme:1"]
		if got.TextSHA256 != want.TextSHA256 || got.FixtureSHA != want.FixtureSHA || got.PromptHash != want.PromptHash ||
			got.Text != want.Text || got.Prompt != want.Prompt {
			t.Fatalf("%s: read back %+v", stage, got)
		}
	}
	check("append")
	m, err := Read(dir)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := compact(file(dir), m); err != nil {
		t.Fatal(err)
	}
	check("compaction")
}

// A line written before the fields existed reads, and compacts, without them:
// nothing is made up for an old reading.
func TestOldLinesWithoutProvenanceStillRead(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "retriage")
	must(t, Set(dir, reading("gh:acme:1", t0)))
	m, err := Read(dir)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := compact(file(dir), m); err != nil {
		t.Fatal(err)
	}
	raw, _ := os.ReadFile(file(dir))
	for _, k := range []string{"text_sha256", "fixture_sha", "prompt_hash"} {
		if strings.Contains(string(raw), `"`+k+`"`) {
			t.Errorf("an old reading gained %s: %s", k, raw)
		}
	}
}

// A field that is present must be a sha256; a clear line carries none of them.
func TestProvenanceFieldsAreCheckedWhenPresent(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "retriage")
	for name, mut := range map[string]func(*Reading){
		"text_sha256 short":    func(r *Reading) { r.TextSHA256 = "abc" },
		"text_sha256 long":     func(r *Reading) { r.TextSHA256 = hash('a') + "a" },
		"fixture_sha not hex":  func(r *Reading) { r.FixtureSHA = strings.Repeat("g", 64) },
		"prompt_hash with\nnl": func(r *Reading) { r.PromptHash = hash('a')[:63] + "\n" },
	} {
		r := withProvenance("gh:acme:1")
		mut(&r)
		if err := Set(dir, r); !errors.Is(err, ErrInvalid) {
			t.Errorf("%s: got %v, want ErrInvalid", name, err)
		}
	}
	for _, k := range []string{"text_sha256", "fixture_sha", "prompt_hash"} {
		d := filepath.Join(t.TempDir(), "retriage")
		must(t, os.MkdirAll(d, 0o700))
		line := fmt.Sprintf(`{"v":1,"at":"2026-10-24T10:00:00Z","key":"gh:acme:1","op":"clear","%s":"%s"}`+"\n", k, hash('a'))
		must(t, os.WriteFile(file(d), []byte(line+line), 0o600))
		if _, err := Read(d); !errors.Is(err, ErrCorrupt) {
			t.Errorf("a clear line carrying %s: %v", k, err)
		}
	}
}

// A full store (MaxEntries readings, each with every field and a long key)
// still fits the file bound with room to spare, so the fields do not make a
// store fill by bytes before it reaches its entry cap: a reading refused then
// would already have been paid for.
func TestFullStoreWithProvenanceFitsTheFileBound(t *testing.T) {
	var buf bytes.Buffer
	for i := range MaxEntries {
		// 96-byte keys: longer than a board key usually is.
		r := withProvenance(fmt.Sprintf("wd:acme-corporation.wd5.myworkdayjobs.com/External_Careers_Site:JR-%027d", i))
		r.Model = "claude-sonnet-5-5"
		r.CarriedFrom = posting.Key(fmt.Sprintf("pg:www-indeed-co-uk-scrape:%020d", i))
		r.SourceText = hash('9')
		line := lineOf(t, setEvent(r))
		if len(line) > maxLineBytes {
			t.Fatalf("line %d is %d bytes, over maxLineBytes %d", i, len(line), maxLineBytes)
		}
		buf.Write(line)
	}
	if buf.Len() > MaxFileBytes {
		t.Fatalf("%d readings with provenance take %d bytes, over the %d bound", MaxEntries, buf.Len(), MaxFileBytes)
	}
	t.Logf("%d readings with provenance: %d bytes (%d per line) of %d", MaxEntries, buf.Len(), buf.Len()/MaxEntries, MaxFileBytes)
}

func TestCarryoverProvenanceRoundTripValidationAndDirectClear(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "retriage")
	want := reading("gh:acme:1", t0)
	want.CarriedFrom = "dc:dice:1"
	want.SourceText = hash('d')

	wrote, err := SetIfNoCurrent(dir, want)
	if err != nil || !wrote {
		t.Fatalf("SetIfNoCurrent = (%v, %v), want (true, nil)", wrote, err)
	}
	raw, err := os.ReadFile(file(dir))
	if err != nil {
		t.Fatal(err)
	}
	var line map[string]any
	if err := json.Unmarshal(bytes.TrimSpace(raw), &line); err != nil {
		t.Fatal(err)
	}
	if line["carried_from"] != string(want.CarriedFrom) || line["source_text"] != want.SourceText {
		t.Fatalf("stored carryover fields = (%v, %v), want (%s, %s)",
			line["carried_from"], line["source_text"], want.CarriedFrom, want.SourceText)
	}

	check := func(stage string) {
		m, err := Read(dir)
		if err != nil {
			t.Fatalf("%s: %v", stage, err)
		}
		got := m["gh:acme:1"]
		if got.CarriedFrom != want.CarriedFrom || got.SourceText != want.SourceText || got.Text != want.Text {
			t.Fatalf("%s: got %+v, want carried_from=%s source_text=%s", stage, got, want.CarriedFrom, want.SourceText)
		}
	}
	check("SetIfNoCurrent")
	m, err := Read(dir)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := compact(file(dir), m); err != nil {
		t.Fatal(err)
	}
	check("compact")

	// A subsequent direct Set replaces the carried-over reading and clears
	// CarriedFrom and SourceText.
	direct := reading("gh:acme:1", t0.Add(time.Hour))
	if err := Set(dir, direct); err != nil {
		t.Fatal(err)
	}
	m, err = Read(dir)
	if err != nil {
		t.Fatal(err)
	}
	got := m["gh:acme:1"]
	if got.CarriedFrom != "" || got.SourceText != "" {
		t.Fatalf("direct Set kept carryover provenance: %+v", got)
	}

	// Malformed CarriedFrom or non-hex SourceText are rejected with ErrInvalid.
	for name, mut := range map[string]func(*Reading){
		"carried_from invalid key": func(r *Reading) { r.CarriedFrom = "bad key with spaces" },
		"carried_from control":     func(r *Reading) { r.CarriedFrom = "dc:dice:1\n" },
		"source_text short":        func(r *Reading) { r.SourceText = "abc" },
		"source_text non-hex":      func(r *Reading) { r.SourceText = strings.Repeat("z", 64) },
	} {
		r := reading("gh:acme:2", t0)
		mut(&r)
		if err := Set(dir, r); !errors.Is(err, ErrInvalid) {
			t.Errorf("%s: Set got %v, want ErrInvalid", name, err)
		}
		if _, err := SetIfNoCurrent(dir, r); !errors.Is(err, ErrInvalid) {
			t.Errorf("%s: SetIfNoCurrent got %v, want ErrInvalid", name, err)
		}
	}

	// Clear lines carrying carried_from or source_text are rejected.
	for field, val := range map[string]string{
		"carried_from": "dc:dice:1",
		"source_text":  hash('a'),
	} {
		d := filepath.Join(t.TempDir(), "retriage")
		must(t, os.MkdirAll(d, 0o700))
		bad := fmt.Sprintf(`{"v":1,"at":"2026-10-24T10:00:00Z","key":"gh:acme:1","op":"clear","%s":"%s"}`+"\n", field, val)
		must(t, os.WriteFile(file(d), []byte(bad+bad), 0o600))
		if _, err := Read(d); !errors.Is(err, ErrCorrupt) {
			t.Errorf("clear line carrying %s: got %v, want ErrCorrupt", field, err)
		}
	}
}
