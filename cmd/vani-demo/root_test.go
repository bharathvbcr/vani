package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestResetRefusesWhatIsNotADemoRoot(t *testing.T) {
	keep := func(t *testing.T, dir string) string {
		t.Helper()
		f := filepath.Join(dir, "precious")
		if err := os.WriteFile(f, []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
		return f
	}
	for name, prepare := range map[string]func(t *testing.T, root string) (kept string){
		"unmarked": func(t *testing.T, root string) string {
			if err := os.Mkdir(root, 0o700); err != nil {
				t.Fatal(err)
			}
			return keep(t, root)
		},
		"bad marker": func(t *testing.T, root string) string {
			if err := os.Mkdir(root, 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(root, markerName), []byte(`{"version":1,"x":2}`), 0o600); err != nil {
				t.Fatal(err)
			}
			return keep(t, root)
		},
		"newer marker": func(t *testing.T, root string) string {
			if err := os.Mkdir(root, 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(root, markerName), []byte(`{"version":2}`), 0o600); err != nil {
				t.Fatal(err)
			}
			return keep(t, root)
		},
		"linked marker": func(t *testing.T, root string) string {
			if err := os.Mkdir(root, 0o700); err != nil {
				t.Fatal(err)
			}
			real := filepath.Join(filepath.Dir(root), "m")
			if err := os.WriteFile(real, []byte(`{"version":1}`), 0o600); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(real, filepath.Join(root, markerName)); err != nil {
				t.Skip(err)
			}
			return keep(t, root)
		},
		"linked root": func(t *testing.T, root string) string {
			l, err := createRoot(root + "-real")
			if err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(l.root, root); err != nil {
				t.Skip(err)
			}
			return keep(t, l.root)
		},
		"open to others": func(t *testing.T, root string) string {
			if !privateModes {
				t.Skip("no modes here")
			}
			l, err := createRoot(root)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.Chmod(l.root, 0o755); err != nil {
				t.Fatal(err)
			}
			return keep(t, l.root)
		},
	} {
		t.Run(name, func(t *testing.T) {
			root := filepath.Join(shortDir(t), "r")
			kept := prepare(t, root)
			if code, _, out := runTool(t, t.Context(), "reset", "--root", root); code == exitOK {
				t.Fatalf("reset went through: %s", out)
			}
			if err := emptyRoot(root, false); err == nil {
				t.Fatal("emptyRoot went through")
			}
			if _, err := os.Stat(kept); err != nil {
				t.Fatalf("it deleted something: %v", err)
			}
		})
	}
}

func TestResetDoesNotFollowLinks(t *testing.T) {
	l := newRoot(t)
	outside := t.TempDir()
	precious := filepath.Join(outside, "precious")
	if err := os.WriteFile(precious, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(l.state(), "way-out")); err != nil {
		t.Skip(err)
	}
	if code, _, out := runTool(t, t.Context(), "reset", "--root", l.root); code != exitOK {
		t.Fatal(out)
	}
	if _, err := os.Stat(precious); err != nil {
		t.Fatalf("reset followed a link out: %v", err)
	}
	if _, err := os.Lstat(l.root); !os.IsNotExist(err) {
		t.Fatalf("the root is still there: %v", err)
	}
}

// A new start for the data is not one for the videos made from the old.
func TestReseedingKeepsRecordings(t *testing.T) {
	l := newRoot(t)
	take, old := filepath.Join(l.out(), "take.mp4"), filepath.Join(l.state(), "old")
	for _, f := range []string{take, old} {
		if err := os.WriteFile(f, []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	was, err := os.Open(l.marker())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = was.Close() }()
	if err := resetRoot(t.Context(), l, true); err != nil {
		t.Fatal(err)
	}
	if _, err := checkRoot(l.root); err != nil {
		t.Fatalf("a reset that stopped here could not be done again: %v", err)
	}
	if sameMarker(was, l) {
		t.Error("a reset that waited for this one would go on to delete what is seeded next")
	}
	if err := l.makeDirs(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(take); err != nil {
		t.Errorf("the recording is gone: %v", err)
	}
	if _, err := os.Stat(old); !os.IsNotExist(err) {
		t.Errorf("the old data is still there: %v", err)
	}
	// Only a real directory is kept.
	if err := os.RemoveAll(l.out()); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(t.TempDir(), l.out()); err != nil {
		t.Skip(err)
	}
	if err := resetRoot(t.Context(), l, true); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(l.out()); !os.IsNotExist(err) {
		t.Errorf("a link in place of out was kept: %v", err)
	}
}

func TestSetupRefusesAFullDirectory(t *testing.T) {
	root := filepath.Join(shortDir(t), "r")
	if err := os.Mkdir(root, 0o700); err != nil {
		t.Fatal(err)
	}
	f := filepath.Join(root, "precious")
	if err := os.WriteFile(f, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	for _, extra := range [][]string{nil, {"--reset"}} {
		if code, _, out := runTool(t, t.Context(), append([]string{"setup", "--vani", self, "--root", root}, extra...)...); code == exitOK {
			t.Fatalf("setup took over a directory: %s", out)
		}
	}
	if _, err := os.Stat(f); err != nil {
		t.Fatal(err)
	}
}

func TestTheEnvironmentPicksTheRoot(t *testing.T) {
	t.Setenv(rootEnv, "/x/env")
	for _, c := range []struct{ given, want string }{{"", "/x/env"}, {"/x/flag", "/x/flag"}} {
		if got, err := resolveRoot(c.given); err != nil || got != c.want {
			t.Errorf("--root %q: %q, %v; want %q", c.given, got, err, c.want)
		}
	}
	t.Setenv(rootEnv, "")
	if got, err := resolveRoot(""); err != nil || !strings.HasSuffix(got, "VaniDemo/default") {
		t.Errorf("no root named: %q, %v", got, err)
	}
}

func TestRootLimits(t *testing.T) {
	if _, err := resolveRoot("/" + strings.Repeat("x", 100)); err == nil {
		t.Fatal("a root whose socket path does not fit was taken")
	}
	l := newRoot(t)
	for _, p := range []string{l.out(), l.root, filepath.Join(l.out(), "..", "config.json"), "/etc/hosts"} {
		if _, err := l.insideOut(p); err == nil {
			t.Errorf("%s passed for a file in out", p)
		}
	}
	for _, n := range []string{"", "../x", "A", ".x", "a/b", strings.Repeat("a", 65)} {
		if checkFileName(n) == nil {
			t.Errorf("file name %q passed", n)
		}
	}
}
