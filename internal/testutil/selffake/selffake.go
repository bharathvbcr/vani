// Package selffake lets a test binary stand in for an external program on
// every platform, with no shell script: the test copies its own executable
// under a name that says which part to play, and TestMain plays it.
//
// The part is carried by the file name, not the environment, because the code
// under test usually starts its child with a minimal environment
// (childenv.Minimal) that would drop a variable naming the part.
package selffake

import (
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/bharathvbcr/Vani/internal/exefile"
)

// Role reports the part this process was started to play: the rest of its
// program name after prefix (".exe" dropped), and whether it has one. Call it
// first thing in TestMain.
func Role(prefix string) (string, bool) {
	name := strings.TrimSuffix(filepath.Base(os.Args[0]), ".exe")
	return strings.CutPrefix(name, prefix)
}

// Program puts a copy of the running test binary in dir, named prefix+role
// (with .exe on Windows), and returns its path.
func Program(t testing.TB, dir, prefix, role string) string {
	t.Helper()
	return Install(t, filepath.Join(dir, prefix+role))
}

// Install puts a copy of the running test binary at path, with ".exe" added on
// Windows when path lacks it, and returns where it went. A hard link is used
// when the file system allows one. A program already there is kept, so a test
// can change what it does between runs through a file beside it.
func Install(t testing.TB, path string) string {
	t.Helper()
	if runtime.GOOS == "windows" && !strings.EqualFold(filepath.Ext(path), ".exe") {
		path += ".exe"
	}
	if exefile.Is(path) {
		return path
	}
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Link(self, path); err != nil {
		if err := copyFile(self, path); err != nil {
			t.Fatal(err)
		}
	}
	if !exefile.Is(path) {
		t.Fatalf("fake program at %s is not runnable", path)
	}
	return path
}

func copyFile(from, to string) error {
	in, err := os.Open(from)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(to, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o755)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		out.Close()
		return err
	}
	return out.Close()
}
