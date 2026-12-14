package main

import (
	"archive/tar"
	"compress/gzip"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"testing"
)

func TestRKBDataExportAndWipe(t *testing.T) {
	root := t.TempDir()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("RKB_CODE_ROOT", root)

	oldCfg := cfg
	oldCodeRoot := codeRootFlag
	defer func() {
		cfg = oldCfg
		codeRootFlag = oldCodeRoot
	}()
	codeRootFlag = root
	cfg.Bank = "bank.json"
	cfg.ResumesDir = "resumes"
	cfg.VerifyLog = "Claims.verify.json"

	mustWrite := func(p, content string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			t.Fatalf("mkdir %s: %v", p, err)
		}
		if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
			t.Fatalf("write %s: %v", p, err)
		}
	}

	mustWrite(filepath.Join(root, "bank.json"), `{"bullets":{}}`)
	mustWrite(filepath.Join(root, "resumes", "role.json"), `{"meta":{"pages":1}}`)
	mustWrite(filepath.Join(root, "Claims.verify.json"), `{}`)
	mustWrite(filepath.Join(home, ".config", "rkb", "config.json"), `{"bank":"bank.json"}`)

	out := filepath.Join(t.TempDir(), "rkb-backup.tar.gz")
	if err := exportRKBArchive(out); err != nil {
		t.Fatalf("exportRKBArchive: %v", err)
	}
	st, err := os.Stat(out)
	if err != nil {
		t.Fatalf("stat archive: %v", err)
	}
	if got := st.Mode().Perm(); got != 0o600 {
		t.Errorf("archive mode = %o, want 0600", got)
	}

	// Verify archive contents
	f, err := os.Open(out)
	if err != nil {
		t.Fatalf("open archive: %v", err)
	}
	defer f.Close()
	gr, err := gzip.NewReader(f)
	if err != nil {
		t.Fatalf("gzip: %v", err)
	}
	defer gr.Close()
	tr := tar.NewReader(gr)
	entries := map[string][]byte{}
	for {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			t.Fatalf("tar next: %v", err)
		}
		b, err := io.ReadAll(tr)
		if err != nil {
			t.Fatalf("read entry: %v", err)
		}
		entries[hdr.Name] = b
	}
	for _, want := range []string{"bank.json", "resumes/role.json", "Claims.verify.json", "config.json", "manifest.json"} {
		if _, ok := entries[want]; !ok {
			t.Errorf("archive missing %s", want)
		}
	}
	var m rkbDataManifest
	if err := json.Unmarshal(entries["manifest.json"], &m); err != nil {
		t.Fatalf("unmarshal manifest: %v", err)
	}
	if len(m.Files) != 4 {
		t.Errorf("manifest file count = %d, want 4", len(m.Files))
	}

	// Dry-run wipe leaves files intact
	dryTargets, err := wipeRKBData(true)
	if err != nil {
		t.Fatalf("wipeRKBData dry-run: %v", err)
	}
	if len(dryTargets) != 4 {
		t.Errorf("dry-run targets = %d, want 4 (%v)", len(dryTargets), dryTargets)
	}
	if !pathExists(filepath.Join(root, "bank.json")) {
		t.Fatalf("dry-run deleted bank.json")
	}

	// Real wipe removes all 4 targets
	if _, err := wipeRKBData(false); err != nil {
		t.Fatalf("wipeRKBData real: %v", err)
	}
	for _, p := range dryTargets {
		if pathExists(p) {
			t.Errorf("expected %s to be deleted", p)
		}
	}
}
