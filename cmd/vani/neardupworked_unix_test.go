//go:build unix

package main

import (
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/bharathvbcr/Vani/internal/eval"
	"github.com/bharathvbcr/Vani/internal/letterstore"
	"github.com/bharathvbcr/Vani/internal/manualtriage"
)

// A store the owner's process cannot read (mode 000) protects every posting,
// and a per-posting probe that fails protects that posting; the note names the
// store and says the check could not run. Mode 000 does not stop root, so the
// test skips there.
func TestWorkedOnStoreWithoutReadPermission(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root reads a mode-000 file")
	}
	t.Run("manual triage unreadable", func(t *testing.T) {
		state := t.TempDir()
		dir := manualtriage.Dir(state)
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(manualtriage.File(dir), []byte("x"), 0o000); err != nil {
			t.Fatal(err)
		}
		w := readWorkedOn(state, nil, nil)
		if !w.protects("dc:dice:anything", noSurvivor) || !w.protects("gh:acme:2", noSurvivor) {
			t.Fatal("an unreadable store let a posting through")
		}
		if n := w.note(); !strings.Contains(n, "no digested job-board posting demoted: manual triage") {
			t.Fatalf("note %q", n)
		}
	})
	t.Run("letters folder unreadable", func(t *testing.T) {
		state := t.TempDir()
		dir := letterstore.Dir(state)
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(dir, 0o000); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Chmod(dir, 0o700) })
		w := readWorkedOn(state, nil, nil)
		if !w.protects("dc:dice:probe", noSurvivor) || !w.protects("dc:dice:other", noSurvivor) {
			t.Fatal("a failed probe let the posting through")
		}
		if n := w.note(); !strings.Contains(n, "unreadable for some postings, kept: letters (2)") || strings.Contains(n, "dc:dice") {
			t.Fatalf("note %q", n)
		}
	})
	t.Run("configured eval_labels_dirs unreadable", func(t *testing.T) {
		state := t.TempDir()
		customDir := filepath.Join(t.TempDir(), "custom-labels")
		if err := os.MkdirAll(customDir, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(customDir, eval.LabelsFile), []byte("{\"key\":\"dc:dice:1\"}\n"), 0o000); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Chmod(filepath.Join(customDir, eval.LabelsFile), 0o600) })
		w := readWorkedOn(state, nil, []string{customDir})
		if !w.protects("dc:dice:anything", noSurvivor) || !w.protects("gh:acme:2", noSurvivor) {
			t.Fatal("an unreadable configured labels file let a posting through")
		}
		if n := w.note(); !strings.Contains(n, "no digested job-board posting demoted: eval_labels_dirs[0]") {
			t.Fatalf("note %q", n)
		}
	})
}

// A labels path that is not a regular file is not read: a FIFO would block
// the stage on its open, and a symlink is not the store. Either reports the
// store unread and protects every posting. A missing file stays no labels.
func TestWorkedOnLabelsPathNotARegularFile(t *testing.T) {
	labelsPath := func(state string) string {
		dir := filepath.Join(state, "eval", "labels")
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		return filepath.Join(dir, eval.LabelsFile)
	}
	read := func(t *testing.T, state string) *workedOn {
		t.Helper()
		done := make(chan *workedOn, 1)
		go func() { done <- readWorkedOn(state, nil, nil) }()
		select {
		case w := <-done:
			return w
		case <-time.After(10 * time.Second):
			t.Fatal("readWorkedOn blocked on the labels path")
			return nil
		}
	}
	t.Run("fifo", func(t *testing.T) {
		state := t.TempDir()
		p := labelsPath(state)
		if err := syscall.Mkfifo(p, 0o600); err != nil {
			t.Skipf("mkfifo: %v", err)
		}
		// Unblock a reader a regression left waiting on the open.
		t.Cleanup(func() {
			if f, err := os.OpenFile(p, os.O_WRONLY|syscall.O_NONBLOCK, 0); err == nil {
				_ = f.Close()
			}
		})
		w := read(t, state)
		if !w.protects("dc:dice:anything", noSurvivor) || !w.protects("gh:acme:2", noSurvivor) {
			t.Fatal("a labels FIFO let a posting through")
		}
		if n := w.note(); !strings.Contains(n, "no digested job-board posting demoted: labels") {
			t.Fatalf("note %q", n)
		}
	})
	t.Run("symlink", func(t *testing.T) {
		state := t.TempDir()
		real := filepath.Join(t.TempDir(), eval.LabelsFile)
		if err := os.WriteFile(real, []byte("{\"key\":\"gh:acme:1\"}\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(real, labelsPath(state)); err != nil {
			t.Fatal(err)
		}
		w := read(t, state)
		if !w.protects("dc:dice:anything", noSurvivor) || !w.protects("gh:acme:2", noSurvivor) {
			t.Fatal("a labels symlink let a posting through")
		}
		if n := w.note(); !strings.Contains(n, "no digested job-board posting demoted: labels") {
			t.Fatalf("note %q", n)
		}
	})
	t.Run("missing", func(t *testing.T) {
		state := t.TempDir()
		labelsPath(state)
		if w := read(t, state); w.protects("dc:dice:anything", noSurvivor) || w.note() != "" {
			t.Fatalf("a missing labels file protected a posting (note %q)", w.note())
		}
	})
}
