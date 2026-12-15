package eval

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func mkSnapshot(t *testing.T, modelDir, rev string, mod time.Time) string {
	t.Helper()
	p := filepath.Join(modelDir, "snapshots", rev)
	if err := os.MkdirAll(p, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(p, mod, mod); err != nil {
		t.Fatal(err)
	}
	return p
}

func writeRef(t *testing.T, modelDir, rev string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Join(modelDir, "refs"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(modelDir, "refs", "main"), []byte(rev+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestFindSnapshotPicksOneOfSeveral(t *testing.T) {
	base := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)

	t.Run("refs/main pins the revision even when another is newer", func(t *testing.T) {
		dir := t.TempDir()
		pinned := mkSnapshot(t, dir, "aaaa1111", base)
		mkSnapshot(t, dir, "bbbb2222", base.Add(time.Hour))
		writeRef(t, dir, "aaaa1111")
		got, err := findSnapshot(dir)
		if err != nil || got != pinned {
			t.Fatalf("findSnapshot = %q, %v; want %q", got, err, pinned)
		}
	})

	t.Run("no pin: the newest by modification time", func(t *testing.T) {
		dir := t.TempDir()
		mkSnapshot(t, dir, "zzzz9999", base)
		newest := mkSnapshot(t, dir, "aaaa1111", base.Add(2*time.Hour))
		mkSnapshot(t, dir, "mmmm5555", base.Add(time.Hour))
		for i := 0; i < 5; i++ { // the same answer every run
			got, err := findSnapshot(dir)
			if err != nil || got != newest {
				t.Fatalf("findSnapshot = %q, %v; want %q", got, err, newest)
			}
		}
	})

	t.Run("a pin naming a missing snapshot falls back to the newest", func(t *testing.T) {
		dir := t.TempDir()
		newest := mkSnapshot(t, dir, "bbbb2222", base.Add(time.Hour))
		mkSnapshot(t, dir, "aaaa1111", base)
		writeRef(t, dir, "cccc3333")
		got, err := findSnapshot(dir)
		if err != nil || got != newest {
			t.Fatalf("findSnapshot = %q, %v; want %q", got, err, newest)
		}
	})

	t.Run("a pin that is not one path element is not used as a path", func(t *testing.T) {
		dir := t.TempDir()
		only := mkSnapshot(t, dir, "aaaa1111", base)
		outside := filepath.Join(dir, "outside")
		if err := os.MkdirAll(outside, 0o755); err != nil {
			t.Fatal(err)
		}
		writeRef(t, dir, "../outside")
		got, err := findSnapshot(dir)
		if err != nil || got != only {
			t.Fatalf("findSnapshot = %q, %v; want %q", got, err, only)
		}
	})

	t.Run("equal times break by name", func(t *testing.T) {
		dir := t.TempDir()
		mkSnapshot(t, dir, "aaaa1111", base)
		want := mkSnapshot(t, dir, "bbbb2222", base)
		got, err := findSnapshot(dir)
		if err != nil || got != want {
			t.Fatalf("findSnapshot = %q, %v; want %q", got, err, want)
		}
	})

	t.Run("a stray file in snapshots is not a snapshot", func(t *testing.T) {
		dir := t.TempDir()
		want := mkSnapshot(t, dir, "aaaa1111", base)
		if err := os.WriteFile(filepath.Join(dir, "snapshots", "zz-file"), nil, 0o644); err != nil {
			t.Fatal(err)
		}
		got, err := findSnapshot(dir)
		if err != nil || got != want {
			t.Fatalf("findSnapshot = %q, %v; want %q", got, err, want)
		}
	})

	for name, setup := range map[string]func(dir string){
		"missing model folder": func(string) {},
		"empty snapshots":      func(dir string) { _ = os.MkdirAll(filepath.Join(dir, "snapshots"), 0o755) },
	} {
		t.Run(name+" is an error that names VANI_TESSL_SNAPSHOT", func(t *testing.T) {
			dir := filepath.Join(t.TempDir(), "model")
			setup(dir)
			_, err := findSnapshot(dir)
			if err == nil || !strings.Contains(err.Error(), "VANI_TESSL_SNAPSHOT") {
				t.Fatalf("findSnapshot err = %v; want one naming VANI_TESSL_SNAPSHOT", err)
			}
		})
	}
}
