package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"
)

type setupResult struct {
	Root    string `json:"root"`
	Seeded  bool   `json:"seeded"` // false: the data was there and only the binaries are new
	Vani    string `json:"vani"`
	Version string `json:"version"`
}

func (r setupResult) text() string {
	did := "seeded with invented data"
	if !r.Seeded {
		did = "already set up; its programs are fresh and its data is as it was (--reset seeds again)"
	}
	return fmt.Sprintf("%s: %s\nvani: %s (%s)", r.Root, did, r.Vani, r.Version)
}

func cmdSetup(ctx context.Context, t *tool, argv []string) (any, error) {
	fs := t.flags("setup")
	reset := fs.Bool("reset", false, "delete the root's data and seed it again; what is in out/ stays")
	vani := fs.String("vani", "", "the vani this root runs (default: vani beside vani-demo)")
	if _, err := t.parse(fs, argv, 0, 0); err != nil {
		return nil, err
	}
	src, err := findVani(*vani)
	if err != nil {
		return nil, err
	}
	_, err = checkRoot(t.root)
	marked := err == nil
	if err != nil && !errors.Is(err, errNoRoot) {
		if _, serr := os.Lstat(layout{t.root}.marker()); serr == nil {
			return nil, err // a root of ours with something wrong: say what
		}
	}
	if marked && *reset {
		if err := refuseRunning(ctx, t.root); err != nil {
			return nil, err
		}
		if err := resetRoot(ctx, layout{t.root}, true); err != nil {
			return nil, err
		}
	}
	l := layout{t.root}
	if marked && *reset {
		if err := l.makeDirs(); err != nil {
			return nil, err
		}
	} else if !marked {
		if l, err = createRoot(t.root); err != nil {
			return nil, err
		}
	} else if !l.seeded() {
		return nil, fmt.Errorf("%s was only partly set up; run vani-demo setup --reset", t.root)
	} else if err := os.Remove(l.stopFile()); err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, err // left by a reset that was killed, it would stop every vani here
	}
	if err := installPrograms(l, src); err != nil {
		return nil, err
	}
	res := setupResult{Root: l.root, Vani: src}
	if !l.seeded() {
		if err := seed(ctx, l, time.Now()); err != nil {
			return nil, err
		}
		res.Seeded = true
	}
	res.Version, err = proveSetup(ctx, l)
	return res, err
}

// resetRoot empties a checked root once nothing runs in it.
func resetRoot(ctx context.Context, l layout, keepOut bool) error {
	release, err := takeRoot(ctx, l)
	if err != nil {
		return err
	}
	defer release()
	return emptyRoot(l.root, keepOut)
}

// findVani is the vani to install in the root: the one named, or the one built
// beside this program. Never one found on PATH, which is the owner's.
func findVani(given string) (string, error) {
	if given == "" {
		exe, err := os.Executable()
		if err != nil {
			return "", err
		}
		given = filepath.Join(filepath.Dir(exe), "vani"+exeSuffix())
	}
	path, err := filepath.Abs(given)
	if err != nil {
		return "", err
	}
	st, err := os.Stat(path)
	if err != nil {
		return "", fmt.Errorf("no vani to install: %w (build one with go build ./cmd/vani and pass --vani)", err)
	}
	if !st.Mode().IsRegular() || privateModes && st.Mode()&0o100 == 0 {
		return "", fmt.Errorf("%s is not a program", path)
	}
	return path, nil
}

func exeSuffix() string {
	if runtime.GOOS == "windows" {
		return ".exe"
	}
	return ""
}

func installPrograms(l layout, vani string) error {
	self, err := os.Executable()
	if err != nil {
		return err
	}
	if err := copyProgram(vani, l.realVani()); err != nil {
		return err
	}
	return copyProgram(self, l.shim())
}

// copyProgram puts src at dst by a rename, so a running program keeps its file
// and a crash leaves no half of one.
func copyProgram(src, dst string) (err error) {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer func() { _ = in.Close() }()
	tmp, err := os.CreateTemp(filepath.Dir(dst), ".install-*")
	if err != nil {
		return err
	}
	defer func() {
		if err != nil {
			_ = os.Remove(tmp.Name())
		}
	}()
	if _, err = io.Copy(tmp, in); err != nil {
		return errors.Join(err, tmp.Close())
	}
	if err = errors.Join(tmp.Chmod(0o700), tmp.Close()); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), dst)
}

// proveSetup runs the shim the way the app does. A setup whose data the real
// vani cannot read is a failed setup, found here and not in front of a camera.
func proveSetup(ctx context.Context, l layout) (string, error) {
	if !canSandbox {
		return "not run: the demo runs on a Mac", nil
	}
	ctx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()
	var version string
	for _, args := range [][]string{{"version"}, {"config", "check"}, {"jobs", "stats", "--json"}} {
		cmd := exec.CommandContext(ctx, l.shim(), args...)
		cmd.Env = append(shimEnv(l), "VANI_DEMO_FAST=1")
		cmd.Dir = l.root
		out, err := cmd.CombinedOutput()
		if err != nil {
			return "", fmt.Errorf("the seeded root does not read: vani %s: %w: %s", strings.Join(args, " "), err, clip(string(out), 600))
		}
		if version == "" {
			version, _, _ = strings.Cut(strings.TrimSpace(string(out)), "\n")
		}
	}
	return version, nil
}

func clip(s string, n int) string {
	s = strings.TrimSpace(s)
	if len(s) > n {
		return s[:n] + "..."
	}
	return s
}
