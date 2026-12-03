package exefile

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

func write(t *testing.T, p string, mode os.FileMode) string {
	t.Helper()
	if err := os.WriteFile(p, []byte("x"), mode); err != nil {
		t.Fatal(err)
	}
	return p
}

// The Windows rule is by name alone, so it is checked on every host.
func TestWindowsRunsRegularFilesNamedExe(t *testing.T) {
	dir := t.TempDir()
	for name, want := range map[string]bool{
		"tool.exe":     true,
		"TOOL.EXE":     true,
		"tool":         false,
		"tool.exe.bak": false,
		"tool.sh":      false,
	} {
		p := write(t, filepath.Join(dir, name), 0o644)
		if got := is("windows", p); got != want {
			t.Errorf("windows %s: %v, want %v", name, got, want)
		}
	}
	if err := os.Mkdir(filepath.Join(dir, "folder.exe"), 0o755); err != nil {
		t.Fatal(err)
	}
	if is("windows", filepath.Join(dir, "folder.exe")) || is("windows", filepath.Join(dir, "missing.exe")) {
		t.Error("a folder or a missing path named .exe counted as a program")
	}
}

func TestUnixRunsRegularFilesWithAnExecuteBit(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Windows keeps no execute bit to set")
	}
	dir := t.TempDir()
	if !is("linux", write(t, filepath.Join(dir, "x"), 0o755)) || !is("darwin", write(t, filepath.Join(dir, "u"), 0o700)) {
		t.Error("an executable file was refused")
	}
	if is("linux", write(t, filepath.Join(dir, "n"), 0o644)) || is("darwin", write(t, filepath.Join(dir, "n.exe"), 0o644)) {
		t.Error("a file with no execute bit was accepted, .exe or not")
	}
	if err := os.Mkdir(filepath.Join(dir, "d"), 0o755); err != nil {
		t.Fatal(err)
	}
	if is("linux", filepath.Join(dir, "d")) {
		t.Error("a folder was accepted")
	}
}

func TestNameAndIsAgreeOnThisHost(t *testing.T) {
	if nameFor("windows", "claude") != "claude.exe" || nameFor("darwin", "claude") != "claude" || nameFor("linux", "agy") != "agy" {
		t.Fatal("nameFor")
	}
	p := write(t, filepath.Join(t.TempDir(), Name("tool")), 0o755)
	if !Is(p) {
		t.Fatalf("%s, written under Name with mode 0755, is not a program here", p)
	}
}
