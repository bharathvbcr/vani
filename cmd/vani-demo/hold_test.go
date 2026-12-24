//go:build unix

package main

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"
)

// startRun has the shim start a run the way the app does, and waits until it writes.
// The run is in a session of its own: nothing here is its parent.
func startRun(t *testing.T, l layout) {
	t.Helper()
	cmd := exec.CommandContext(t.Context(), l.shim(), "run-request", "--json")
	cmd.Env = []string{}
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("run-request: %v: %s", err, out)
	}
	deadline := time.Now().Add(30 * time.Second)
	for {
		if _, err := os.Stat(filepath.Join(l.state(), "runs", "progress.json")); err == nil {
			return
		}
		if time.Now().After(deadline) {
			t.Fatal("the run never wrote")
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// A run goes on after the app is gone. A reset under it stops it first, so it never
// writes into the root that was reset.
func TestResetUnderARun(t *testing.T) {
	l := seededRoot(t)
	t.Run("setup --reset", func(t *testing.T) {
		kept := filepath.Join(l.out(), "take.mp4")
		if err := os.WriteFile(kept, []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
		startRun(t, l)
		if code, _, out := runTool(t, t.Context(), "setup", "--reset", "--vani", realVani(t), "--root", l.root); code != exitOK {
			t.Fatal(out)
		}
		if _, err := os.Stat(kept); err != nil {
			t.Fatalf("setup --reset deleted a recording: %v", err)
		}
		time.Sleep(time.Second) // a run that still went would write several times
		if _, err := os.Stat(filepath.Join(l.state(), "runs", "progress.json")); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("a run still writes in the new root: %v", err)
		}
		if _, err := os.Stat(l.stopFile()); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("the new root is told to stop: %v", err)
		}
		if st := ask(t, l, "", "status", "--json"); at(st, "last_run", "state") == "cancelled" || at(st, "last_run", "state") == "running" {
			t.Fatalf("the old run is in the new root: %v", at(st, "last_run"))
		}
	})
	t.Run("reset", func(t *testing.T) {
		startRun(t, l)
		if code, _, out := runTool(t, t.Context(), "reset", "--root", l.root); code != exitOK {
			t.Fatal(out)
		}
		time.Sleep(time.Second)
		if _, err := os.Lstat(l.root); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("the root came back: %v", err)
		}
	})
}

// A vani that does not stop keeps its root whole, and the reset says so.
func TestResetGivesUpOnAStuckVani(t *testing.T) {
	l := newRoot(t)
	f, err := os.Open(l.marker())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = f.Close() }()
	if ok, err := tryLock(f, false); !ok || err != nil {
		t.Fatal(ok, err)
	}
	if code, _, out := runTool(t, t.Context(), "reset", "--root", l.root); code == exitOK {
		t.Fatal(out)
	}
	for p, want := range map[string]bool{l.marker(): true, l.state(): true, l.stopFile(): false} {
		if _, err := os.Stat(p); (err == nil) != want {
			t.Errorf("%s: %v", p, err)
		}
	}
	// While a reset has the root, nothing new starts in it.
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	release, err := takeRoot(t.Context(), l)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := holdRoot(t.Context(), l); !errors.Is(err, errResetting) {
		t.Fatalf("held under a reset: %v", err)
	}
	release()
	ctx, held, err := holdRoot(t.Context(), l)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(l.stopFile(), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	select {
	case <-ctx.Done():
	case <-time.After(10 * time.Second):
		t.Error("a holder was not told to stop")
	}
	if err := held.Close(); err != nil {
		t.Fatal(err)
	}
}
