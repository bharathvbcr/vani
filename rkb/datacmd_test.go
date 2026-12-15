package main

import (
	"archive/tar"
	"compress/gzip"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// dataFixture is a synthetic rkb root with a bank, a verify log, two resume
// records, a resume render that is not data, and the one user config in use.
type dataFixture struct {
	root, home, skill string
}

func newDataFixture(t *testing.T) dataFixture {
	t.Helper()
	f := dataFixture{root: t.TempDir(), home: t.TempDir(), skill: t.TempDir()}
	t.Setenv("HOME", f.home)
	t.Setenv("RKB_CODE_ROOT", f.root)
	t.Setenv("RKB_SKILL_DIR", f.skill)

	oldCfg, oldRoot := cfg, codeRootFlag
	t.Cleanup(func() { cfg, codeRootFlag = oldCfg, oldRoot })
	codeRootFlag = f.root
	cfg.Bank = "bank.json"
	cfg.ResumesDir = "resumes"
	cfg.VerifyLog = "Claims.verify.json"

	w := func(p, content string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	w(filepath.Join(f.root, "bank.json"), `{"bullets":{}}`)
	w(filepath.Join(f.root, "Claims.verify.json"), `{}`)
	w(filepath.Join(f.root, "resumes", "role.json"), `{"meta":{"pages":1}}`)
	w(filepath.Join(f.root, "resumes", "other.json"), `{}`)
	w(filepath.Join(f.root, "resumes", "render.pdf"), "not data")
	w(filepath.Join(f.root, "resumes", "notes", "keep.json"), "{}")
	w(filepath.Join(f.skill, "rkb", "assets", "config.json"), `{"bank":"bank.json"}`)
	// A second config that exists but is not the one in use.
	w(filepath.Join(f.home, ".config", "rkb", "config.json"), `{"bank":"bank.json"}`)
	return f
}

func readArchive(t *testing.T, out string) map[string][]byte {
	t.Helper()
	fh, err := os.Open(out)
	if err != nil {
		t.Fatal(err)
	}
	defer fh.Close()
	gr, err := gzip.NewReader(fh)
	if err != nil {
		t.Fatal(err)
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
			t.Fatal(err)
		}
		b, _ := io.ReadAll(tr)
		entries[hdr.Name] = b
	}
	return entries
}

func TestRKBDataExportAndWipe(t *testing.T) {
	f := newDataFixture(t)
	out := filepath.Join(t.TempDir(), "rkb-backup.tar.gz")
	if err := exportRKBArchive(out); err != nil {
		t.Fatalf("exportRKBArchive: %v", err)
	}
	if st, err := os.Stat(out); err != nil || st.Mode().Perm() != 0o600 {
		t.Fatalf("archive stat %v err %v, want 0600", st, err)
	}
	entries := readArchive(t, out)
	for _, want := range []string{"bank.json", "resumes/role.json", "resumes/other.json", "Claims.verify.json", "config.json", "manifest.json"} {
		if _, ok := entries[want]; !ok {
			t.Errorf("archive missing %s", want)
		}
	}
	if _, ok := entries["resumes/render.pdf"]; ok {
		t.Error("archive carries a non-json resume file")
	}
	if got := string(entries["config.json"]); !strings.Contains(got, "bank") {
		t.Errorf("config.json = %q", got)
	}
	var m rkbDataManifest
	if err := json.Unmarshal(entries["manifest.json"], &m); err != nil {
		t.Fatal(err)
	}
	if len(m.Files) != 5 {
		t.Errorf("manifest file count = %d, want 5", len(m.Files))
	}

	dry, err := wipeRKBData(true)
	if err != nil || len(dry) != 5 {
		t.Fatalf("dry-run = %v, %v; want 5 targets", dry, err)
	}
	if !pathExists(filepath.Join(f.root, "bank.json")) {
		t.Fatal("dry-run deleted bank.json")
	}

	removed, err := wipeRKBData(false)
	if err != nil {
		t.Fatalf("wipe: %v", err)
	}
	if len(removed) != 5 {
		t.Errorf("removed %d, want 5: %v", len(removed), removed)
	}
	for _, p := range dry {
		if pathExists(p) {
			t.Errorf("%s survived the wipe", p)
		}
	}
	// What export does not cover survives: the directory, a render, a nested
	// file, and the config that is not the one in use.
	for _, p := range []string{
		filepath.Join(f.root, "resumes"),
		filepath.Join(f.root, "resumes", "render.pdf"),
		filepath.Join(f.root, "resumes", "notes", "keep.json"),
		filepath.Join(f.home, ".config", "rkb", "config.json"),
	} {
		if !pathExists(p) {
			t.Errorf("wipe deleted %s, which export does not cover", p)
		}
	}
}

func TestRKBDataWipeIsExactlyWhatExportCovers(t *testing.T) {
	newDataFixture(t)
	files, err := rkbDataFiles()
	if err != nil {
		t.Fatal(err)
	}
	dry, err := wipeRKBData(true)
	if err != nil || len(dry) != len(files) {
		t.Fatalf("wipe lists %d, export covers %d (%v)", len(dry), len(files), err)
	}
}

func TestRKBDataRefusesPathsOutsideRoot(t *testing.T) {
	f := newDataFixture(t)
	outside := filepath.Join(t.TempDir(), "bank.json")
	if err := os.WriteFile(outside, []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg.Bank = outside
	if _, err := wipeRKBData(false); err == nil || !strings.Contains(err.Error(), "outside rkb root") {
		t.Fatalf("wipe with an outside bank path: %v", err)
	}
	if err := exportRKBArchive(filepath.Join(t.TempDir(), "o.tar.gz")); err == nil {
		t.Fatal("export of an outside bank path succeeded")
	}
	if !pathExists(outside) || !pathExists(filepath.Join(f.root, "Claims.verify.json")) {
		t.Fatal("a refused wipe deleted something")
	}
}

func TestRKBDataIgnoresSymlinkedResume(t *testing.T) {
	f := newDataFixture(t)
	target := filepath.Join(t.TempDir(), "secret.json")
	if err := os.WriteFile(target, []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, filepath.Join(f.root, "resumes", "link.json")); err != nil {
		t.Skip("no symlinks: ", err)
	}
	files, err := rkbDataFiles()
	if err != nil {
		t.Fatal(err)
	}
	for _, d := range files {
		if strings.HasSuffix(d.disk, "link.json") {
			t.Fatal("a symlinked resume is listed")
		}
	}
}

func TestRKBDataExportFailsOverCap(t *testing.T) {
	f := newDataFixture(t)
	old := rkbMaxFileBytes
	rkbMaxFileBytes = 4
	defer func() { rkbMaxFileBytes = old }()
	out := filepath.Join(t.TempDir(), "o.tar.gz")
	err := exportRKBArchive(out)
	if err == nil || !strings.Contains(err.Error(), "export limit") {
		t.Fatalf("over-cap export: %v", err)
	}
	if pathExists(out) {
		t.Fatal("a failed export left an archive that looks complete")
	}
	rkbMaxFileBytes = old
	oldT := rkbMaxTotalBytes
	rkbMaxTotalBytes = 10
	defer func() { rkbMaxTotalBytes = oldT }()
	if err := exportRKBArchive(out); err == nil || !strings.Contains(err.Error(), "total limit") {
		t.Fatalf("over-total export: %v", err)
	}
	_ = f
}
