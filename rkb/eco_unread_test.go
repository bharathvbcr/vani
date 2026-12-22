package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// A line over the scanner's limit ends the read of that file. The reference after it is then
// missed, so the result has to name the file instead of looking like a complete search.
func TestEcoScansNameFilesTheyCouldNotFinish(t *testing.T) {
	long := "// " + strings.Repeat("x", 1<<20) + "\n"
	al := []string{"widgetlib"}
	write := func(t *testing.T, name, body string) string {
		t.Helper()
		repo := t.TempDir()
		p := filepath.Join(repo, name)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
		return repo
	}
	for _, c := range []struct {
		name, file, ref string
		scan            func(repo string, unread *[]string) []string
	}{
		{"manifest", "go.mod", "require example.invalid/widgetlib v1.0.0\n",
			func(r string, u *[]string) []string { return scanManifests(r, al, u) }},
		{"source", "main.go", "import \"example.invalid/widgetlib\"\n",
			func(r string, u *[]string) []string { return scanSource(r, al, u) }},
		{"tooling", "docs/dev.md", "Run widgetlib first.\n",
			func(r string, u *[]string) []string { return scanTooling(r, "Widgetlib", al, u) }},
	} {
		t.Run(c.name, func(t *testing.T) {
			var unread []string
			if hits := c.scan(write(t, c.file, c.ref), &unread); len(hits) != 1 || len(unread) != 0 {
				t.Fatalf("readable file: hits %q, unread %q", hits, unread)
			}
			hits := c.scan(write(t, c.file, long+c.ref), &unread)
			if len(hits) != 0 || len(unread) != 1 || !strings.HasPrefix(unread[0], c.file+": ") {
				t.Fatalf("oversized line: hits %q, unread %q", hits, unread)
			}
		})
	}
}
