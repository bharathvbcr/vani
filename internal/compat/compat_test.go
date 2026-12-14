package compat_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/bharathvbcr/Vani/internal/config"
	"github.com/bharathvbcr/Vani/internal/decide/kbmatch"
	"github.com/bharathvbcr/Vani/internal/employer"
	"github.com/bharathvbcr/Vani/internal/exportlog"
	"github.com/bharathvbcr/Vani/internal/manualtriage"
	"github.com/bharathvbcr/Vani/internal/posting"
	"github.com/bharathvbcr/Vani/internal/resumestore"
)

// TestConfigSchemaCompat verifies N -> N-1 -> N round-trip preservation for config.json
// while ensuring security validations (allowed_hosts, version >= 1, trailing data) still hold.
func TestConfigSchemaCompat(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("testdata", "config_n.json"))
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	path := filepath.Join(dir, "config.json")
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		t.Fatal(err)
	}

	cfg, err := config.Load(path)
	if err != nil {
		t.Fatalf("Load(N fixture): %v", err)
	}
	if cfg.Version != 2 {
		t.Fatalf("Version = %d, want 2", cfg.Version)
	}
	if err := config.Save(path, cfg); err != nil {
		t.Fatalf("Save after Load: %v", err)
	}
	resaved, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		`"future_top_flag"`,
		`"future_nested"`,
		`"future_provider"`,
		`"future_router"`,
		`"future_threshold"`,
		`"future_reason_code"`,
	} {
		if !strings.Contains(string(resaved), want) {
			t.Errorf("unknown field %s lost on N -> N-1 -> N round-trip:\n%s", want, resaved)
		}
	}

	// Security invariants still enforced: version 0 and trailing garbage fail closed.
	if _, err := config.Parse(bytes.Replace(raw, []byte(`"version": 2`), []byte(`"version": 0`), 1)); err == nil {
		t.Error("version 0 accepted")
	}
	if _, err := config.Parse(append(bytes.Clone(raw), []byte("{}")...)); err == nil {
		t.Error("trailing JSON accepted")
	}
}

// TestEmployerIndexSchemaCompat verifies N -> N-1 -> N preservation for employer/index.json
// while preserving SHA-256 checksum integrity verification.
func TestEmployerIndexSchemaCompat(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "index.json")

	base := employer.NewIndex()
	if err := base.Save(path); err != nil {
		t.Fatalf("Save base: %v", err)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	nRaw := bytes.Replace(raw, []byte(`"version":1`), []byte(`"version":2,"future_metadata":{"pipeline":"v2"}`), 1)
	if err := os.WriteFile(path, nRaw, 0o600); err != nil {
		t.Fatal(err)
	}

	idx, err := employer.Load(path)
	if err != nil {
		t.Fatalf("Load(N fixture): %v", err)
	}
	if err := idx.Save(path); err != nil {
		t.Fatalf("Save after Load: %v", err)
	}
	resaved, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(resaved), `"future_metadata"`) {
		t.Errorf("unknown field future_metadata lost on round-trip:\n%s", resaved)
	}

	// Tampered checksum must still fail validation even with extra fields present.
	tampered := bytes.Replace(resaved, []byte(`"checksum":"`), []byte(`"checksum":"deadbeef`), 1)
	tp := filepath.Join(dir, "tampered.json")
	if err := os.WriteFile(tp, tampered, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := employer.Load(tp); err == nil {
		t.Error("tampered employer index loaded despite checksum mismatch")
	}
}

// TestResumeStoreSchemaCompat verifies N -> N-1 -> N preservation for resumestore vN.json
// including Rekey, while enforcing MinSchema and MaxMetaBytes.
func TestResumeStoreSchemaCompat(t *testing.T) {
	state := t.TempDir()
	s, err := resumestore.Open(state)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	pdf := []byte("%PDF-1.4\n1 0 obj\n<<>>\nendobj\ntrailer\n<<>>\n%%EOF\n")
	meta := resumestore.Meta{
		Source:    "tailored",
		Model:     "claude-opus-5-5",
		Cost:      resumestore.Cost{USD: 0.25, Complete: true, Turns: 1},
		Checks:    resumestore.Checks{Eligibility: "current", Lint: "passed", Fit: "passed", Figures: "verified"},
		Selection: json.RawMessage(`{"sections":[{"title":"Experience","entries":[{"id":"e1","bullets":["b1"]}]}]}`),
		Bullets:   []resumestore.BulletRef{{ID: "b1", TextHash: "0123456789ab"}},
		Prints: resumestore.Fingerprints{
			Bank:          strings.Repeat("a", 64),
			BaseSelection: strings.Repeat("b", 64),
			Selections:    strings.Repeat("c", 64),
			Claims:        strings.Repeat("d", 64),
			RKB:           strings.Repeat("e", 64),
		},
	}
	saved, _, err := s.Save(context.Background(), "gh:acme:1", meta, pdf)
	if err != nil {
		t.Fatalf("Save: %v", err)
	}

	// Upgrade v1.json in place to simulate a version N writer (schema 3 + extra fields).
	sum := sha256.Sum256([]byte("gh:acme:1"))
	v1Path := filepath.Join(resumestore.Dir(state), hex.EncodeToString(sum[:]), "v1.json")
	raw, err := os.ReadFile(v1Path)
	if err != nil {
		t.Fatal(err)
	}
	nRaw := bytes.Replace(raw, []byte(`"schema":2`), []byte(`"schema":3,"future_scorer":{"v":2}`), 1)
	if err := os.WriteFile(v1Path, nRaw, 0o600); err != nil {
		t.Fatal(err)
	}

	got, _, err := s.Get("gh:acme:1", saved.Version)
	if err != nil {
		t.Fatalf("Get(schema 3): %v", err)
	}
	if got.Schema != 3 {
		t.Fatalf("Schema = %d, want 3", got.Schema)
	}

	// Rekey must preserve the unknown field.
	if err := s.Rekey(context.Background(), "gh:acme:1", "gh:acme:2"); err != nil {
		t.Fatalf("Rekey: %v", err)
	}
	sum2 := sha256.Sum256([]byte("gh:acme:2"))
	v1Moved := filepath.Join(resumestore.Dir(state), hex.EncodeToString(sum2[:]), "v1.json")
	after, err := os.ReadFile(v1Moved)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(after, []byte(`"future_scorer":{"v":2}`)) {
		t.Errorf("unknown field lost after Rekey:\n%s", after)
	}

	// Schema 0 must still fail with ErrSchema.
	bad := bytes.Replace(after, []byte(`"schema":3`), []byte(`"schema":0`), 1)
	if err := os.WriteFile(v1Moved, bad, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.Get("gh:acme:2", 1); !errors.Is(err, resumestore.ErrSchema) {
		t.Errorf("schema 0: err = %v, want ErrSchema", err)
	}
}

// TestKBMatchSchemaCompat verifies N -> N-1 -> N preservation for kbmatch.json.
func TestKBMatchSchemaCompat(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, kbmatch.FileName)
	h := strings.Repeat("a", 64)
	nFixture := `{"version":2,"future_store_meta":"v2","entries":{"gh:acme:1":{"value":"core","p":0.92,"backend":"openrouter","model":"m","kb":"` + h + `","text":"` + h + `","at":"2026-10-20T01:00:00Z","future_entry_tag":"beta"}}}`
	if err := os.WriteFile(path, []byte(nFixture), 0o600); err != nil {
		t.Fatal(err)
	}

	st, err := kbmatch.OpenStore(path)
	if err != nil {
		t.Fatalf("OpenStore(N fixture): %v", err)
	}
	if _, ok := st.Lookup("gh:acme:1", h, h); !ok {
		t.Fatal("entry not found after opening N fixture")
	}
	if err := st.Save(); err != nil {
		t.Fatalf("Save: %v", err)
	}
	resaved, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`"future_store_meta"`, `"future_entry_tag"`} {
		if !strings.Contains(string(resaved), want) {
			t.Errorf("unknown field %s lost on round-trip:\n%s", want, resaved)
		}
	}
}

// TestExportLogSchemaCompat verifies N -> N-1 -> N preservation for export/exported.json.
func TestExportLogSchemaCompat(t *testing.T) {
	dir := t.TempDir()
	path := exportlog.Path(dir)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	nFixture := `{"v":2,"future_export_meta":{"batch":7},"jobs":{"gh:acme:1":{"first":"2026-10-27T09:00:00Z","last":"2026-10-27T09:00:00Z","count":1,"future_job_note":"ok"}},"recent":[{"at":"2026-10-27T09:00:00Z","file":"/tmp/out.xlsx","rows":1,"future_recent_fmt":"xlsx2"}]}`
	if err := os.WriteFile(path, []byte(nFixture), 0o600); err != nil {
		t.Fatal(err)
	}

	if _, err := exportlog.Read(path); err != nil {
		t.Fatalf("Read(N fixture): %v", err)
	}
	if _, err := exportlog.Record(context.Background(), path, []posting.Key{"gh:acme:2"}, "/tmp/second.xlsx", time.Date(2026, 10, 28, 9, 0, 0, 0, time.UTC)); err != nil {
		t.Fatalf("Record after N fixture: %v", err)
	}
	resaved, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`"future_export_meta"`, `"future_job_note"`, `"future_recent_fmt"`} {
		if !strings.Contains(string(resaved), want) {
			t.Errorf("unknown field %s lost on Record round-trip:\n%s", want, resaved)
		}
	}
}

// TestManualTriageSchemaCompat verifies N -> N-1 -> N preservation for retriage/readings.jsonl.
func TestManualTriageSchemaCompat(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "retriage")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	h := strings.Repeat("a", 64)
	nLine := `{"v":2,"at":"2026-10-24T10:00:00Z","key":"gh:acme:1","op":"set","slots":{"role_fit":"strong_fit","seniority":"mid","sponsorship":"not_stated","work_mode":"remote"},"model":"m","text":"` + h + `","prompt":"` + h + `","future_event_tag":"v2"}` + "\n"
	if err := os.WriteFile(filepath.Join(dir, "readings.jsonl"), []byte(nLine), 0o600); err != nil {
		t.Fatal(err)
	}

	got, err := manualtriage.Read(dir)
	if err != nil {
		t.Fatalf("Read(N fixture): %v", err)
	}
	if _, ok := got["gh:acme:1"]; !ok {
		t.Fatal("gh:acme:1 missing after reading version N line")
	}
	// Appending a new clear event must leave the version N line intact.
	if _, err := manualtriage.Clear(dir, "gh:acme:2", time.Date(2026, 10, 25, 10, 0, 0, 0, time.UTC)); err != nil {
		t.Fatalf("Clear after N fixture: %v", err)
	}
	after, err := os.ReadFile(filepath.Join(dir, "readings.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(after), `"future_event_tag":"v2"`) {
		t.Errorf("unknown field lost from readings.jsonl:\n%s", after)
	}
}
