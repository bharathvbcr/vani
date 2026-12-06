//go:build unix

package main

import (
	"os"
	"strings"
	"testing"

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
		w := readWorkedOn(state)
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
		w := readWorkedOn(state)
		if !w.protects("dc:dice:probe", noSurvivor) || !w.protects("dc:dice:other", noSurvivor) {
			t.Fatal("a failed probe let the posting through")
		}
		if n := w.note(); !strings.Contains(n, "unreadable for some postings, kept: letters (2)") || strings.Contains(n, "dc:dice") {
			t.Fatalf("note %q", n)
		}
	})
}
