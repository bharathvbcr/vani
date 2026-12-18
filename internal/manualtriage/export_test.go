package manualtriage

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/bharathvbcr/Vani/internal/decide/jdtriage"
	"github.com/bharathvbcr/Vani/internal/posting"
)

func sha256Str(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}

func TestExportMatchesGoldenContractAndFoldsClearEvents(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "retriage")
	t1 := time.Date(2026, 11, 9, 21, 15, 0, 0, time.UTC)
	t2 := time.Date(2026, 11, 9, 21, 20, 0, 0, time.UTC)
	t3 := time.Date(2026, 11, 9, 21, 25, 0, 0, time.UTC)
	t4 := time.Date(2026, 11, 9, 21, 30, 0, 0, time.UTC)

	fixtureSHA := strings.Repeat("f", 64)
	promptHash := strings.Repeat("a", 64)

	// 1. Initial set for gh:acme:1 (will be overwritten by a later set).
	must(t, Set(dir, Reading{
		Key: "gh:acme:1",
		Slots: map[string]string{
			"role_fit":    "adjacent",
			"seniority":   "mid",
			"sponsorship": "not_stated",
			"work_mode":   "onsite",
		},
		Model:      "claude-sonnet-5-5",
		At:         t1,
		Text:       hash('1'),
		Prompt:     hash('2'),
		TextSHA256: sha256Str("stale text"),
		FixtureSHA: fixtureSHA,
		PromptHash: promptHash,
	}))
	// 2. Set for gh:acme:2 (will be cleared below).
	must(t, Set(dir, Reading{
		Key: "gh:acme:2",
		Slots: map[string]string{
			"role_fit":    "strong_fit",
			"seniority":   "senior",
			"sponsorship": "sponsors_visa",
			"work_mode":   "remote",
		},
		Model:      "claude-sonnet-5-5",
		At:         t1,
		Text:       hash('3'),
		Prompt:     hash('2'),
		TextSHA256: sha256Str("cleared text"),
		FixtureSHA: fixtureSHA,
		PromptHash: promptHash,
	}))
	// 3. Re-set gh:acme:1 with final live reading.
	must(t, Set(dir, Reading{
		Key: "gh:acme:1",
		Slots: map[string]string{
			"role_fit":    "strong_fit",
			"seniority":   "senior",
			"sponsorship": "sponsors_visa",
			"work_mode":   "remote",
		},
		Model:      "claude-sonnet-5-5",
		At:         t2,
		Text:       hash('4'),
		Prompt:     hash('2'),
		TextSHA256: sha256Str("text one"),
		FixtureSHA: fixtureSHA,
		PromptHash: promptHash,
	}))
	// 4. Clear gh:acme:2: must not appear in export.
	had, err := Clear(dir, "gh:acme:2", t3)
	must(t, err)
	if !had {
		t.Fatal("expected gh:acme:2 to be present before clear")
	}
	// 5. Unbound reading (pre-2026-11-11, no provenance hashes): must be skipped.
	must(t, Set(dir, Reading{
		Key: "gh:acme:3",
		Slots: map[string]string{
			"role_fit":    "strong_fit",
			"seniority":   "senior",
			"sponsorship": "sponsors_visa",
			"work_mode":   "remote",
		},
		Model:  "claude-sonnet-5-5",
		At:     t3,
		Text:   hash('5'),
		Prompt: hash('2'),
	}))
	// 6. Set gh:acme:0 last in time, but must sort before gh:acme:1 by key.
	must(t, Set(dir, Reading{
		Key: "gh:acme:0",
		Slots: map[string]string{
			"role_fit":    "partial_fit",
			"seniority":   "mid",
			"sponsorship": "not_stated",
			"work_mode":   "hybrid",
		},
		Model:      "claude-sonnet-5-5",
		At:         t4,
		Text:       hash('6'),
		Prompt:     hash('2'),
		TextSHA256: sha256Str("text zero"),
		FixtureSHA: fixtureSHA,
		PromptHash: promptHash,
	}))

	got, err := Export(dir)
	must(t, err)
	if got.Rows != 2 {
		t.Fatalf("Rows = %d, want 2", got.Rows)
	}
	if got.SkippedUnbound != 1 {
		t.Fatalf("SkippedUnbound = %d, want 1", got.SkippedUnbound)
	}

	golden, err := os.ReadFile(filepath.Join("testdata", "retriage_export.v1.golden.jsonl"))
	must(t, err)
	if !bytes.Equal(got.Data, golden) {
		t.Fatalf("export bytes differ from golden fixture:\ngot:\n%s\nwant:\n%s", got.Data, golden)
	}

	// Deterministic: a second export produces identical bytes.
	got2, err := Export(dir)
	must(t, err)
	if !bytes.Equal(got.Data, got2.Data) {
		t.Fatal("repeated export produced different bytes")
	}
}

func TestGoldenFixtureSatisfiesSchemaContract(t *testing.T) {
	schemaBytes, err := os.ReadFile(filepath.Join("testdata", "retriage_export.v1.schema.json"))
	must(t, err)
	var schema map[string]any
	must(t, json.Unmarshal(schemaBytes, &schema))

	props, _ := schema["properties"].(map[string]any)
	svProp, _ := props["schema_version"].(map[string]any)
	if svProp["const"] != ExportSchemaVersion {
		t.Fatalf("schema schema_version const = %v, want %q", svProp["const"], ExportSchemaVersion)
	}
	vProp, _ := props["v"].(map[string]any)
	if vProp["const"] != float64(ExportVersion) {
		t.Fatalf("schema v const = %v, want %d", vProp["const"], ExportVersion)
	}

	requiredAny, _ := schema["required"].([]any)
	required := make([]string, 0, len(requiredAny))
	for _, r := range requiredAny {
		required = append(required, r.(string))
	}

	goldenBytes, err := os.ReadFile(filepath.Join("testdata", "retriage_export.v1.golden.jsonl"))
	must(t, err)
	lines := strings.Split(strings.TrimSuffix(string(goldenBytes), "\n"), "\n")
	if len(lines) == 0 {
		t.Fatal("golden fixture is empty")
	}

	validOpts := jdtriage.SlotValues()
	var prevKey posting.Key
	for i, line := range lines {
		var raw map[string]any
		if err := json.Unmarshal([]byte(line), &raw); err != nil {
			t.Fatalf("line %d: invalid json: %v", i+1, err)
		}
		if _, hasOp := raw["op"]; hasOp {
			t.Fatalf("line %d: exported row must not contain event-log field 'op'", i+1)
		}
		for _, req := range required {
			if _, ok := raw[req]; !ok {
				t.Fatalf("line %d: missing required schema field %q", i+1, req)
			}
		}
		for k := range raw {
			if _, ok := props[k]; !ok {
				t.Fatalf("line %d: unknown field %q not in schema", i+1, k)
			}
		}

		// Strict decode into ExportRow as well.
		var row ExportRow
		dec := json.NewDecoder(strings.NewReader(line))
		dec.DisallowUnknownFields()
		if err := dec.Decode(&row); err != nil {
			t.Fatalf("line %d: strict ExportRow decode failed: %v", i+1, err)
		}
		if row.SchemaVersion != ExportSchemaVersion {
			t.Fatalf("line %d: schema_version = %q, want %q", i+1, row.SchemaVersion, ExportSchemaVersion)
		}
		if row.V != ExportVersion {
			t.Fatalf("line %d: v = %d, want %d", i+1, row.V, ExportVersion)
		}
		if prevKey != "" && row.Key <= prevKey {
			t.Fatalf("line %d: keys not strictly sorted (%q <= %q)", i+1, row.Key, prevKey)
		}
		prevKey = row.Key
		for _, h := range []string{row.TextSHA256, row.FixtureSHA, row.PromptHash} {
			if !hexOK(h) {
				t.Fatalf("line %d: invalid sha256 %q", i+1, h)
			}
		}
		for name, opts := range validOpts {
			slot, ok := row.Slots[name]
			if !ok {
				t.Fatalf("line %d: missing slot %q", i+1, name)
			}
			if slot.Reading != "answered" {
				t.Fatalf("line %d: slot %q reading = %q, want answered", i+1, name, slot.Reading)
			}
			if !slices.Contains(opts, slot.Value) {
				t.Fatalf("line %d: slot %q value %q not in %v", i+1, name, slot.Value, opts)
			}
		}
	}
}

func TestExportEmptyMissingAndCorruptStore(t *testing.T) {
	// Missing store exports 0 rows cleanly.
	res, err := Export(filepath.Join(t.TempDir(), "absent"))
	must(t, err)
	if res.Rows != 0 || res.SkippedUnbound != 0 || len(res.Data) != 0 {
		t.Fatalf("absent store: got %+v", res)
	}

	// Corrupt store returns ErrCorrupt.
	dir := filepath.Join(t.TempDir(), "corrupt")
	must(t, os.MkdirAll(dir, 0o700))
	must(t, os.WriteFile(file(dir), []byte("not json\nnot json\n"), 0o600))
	if _, err := Export(dir); !errors.Is(err, ErrCorrupt) {
		t.Fatalf("corrupt store: got %v, want ErrCorrupt", err)
	}
}

func TestWriteExportDoesNotFollowSymlink(t *testing.T) {
	dir := t.TempDir()
	victim := filepath.Join(dir, "victim")
	must(t, os.WriteFile(victim, []byte("keep"), 0o600))
	out := filepath.Join(dir, "export.jsonl")
	must(t, os.Symlink(victim, out))

	must(t, WriteExport(out, []byte("{\"ok\":true}\n")))
	if b, _ := os.ReadFile(victim); string(b) != "keep" {
		t.Fatalf("WriteExport wrote through symlink: %q", b)
	}
	if fi, err := os.Lstat(out); err != nil || !fi.Mode().IsRegular() {
		t.Fatalf("out is not a regular file: %v", err)
	}
}
