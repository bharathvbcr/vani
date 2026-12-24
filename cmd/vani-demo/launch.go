package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"
)

const (
	demoAppName  = "Vani Apply Demo.app"
	demoBundleID = "dev.vbcr.vani.apply.demo"
	launchWait   = 30 * time.Second
)

type launchResult struct {
	Root    string `json:"root"`
	App     string `json:"app,omitempty"`
	PID     int    `json:"pid,omitzero"`
	Already bool   `json:"already_running,omitzero"`
}

func (r launchResult) text() string {
	if r.Already {
		return fmt.Sprintf("the demo app was already running on %s (pid %d)", r.Root, r.PID)
	}
	return fmt.Sprintf("started %s on %s (pid %d)", r.App, r.Root, r.PID)
}

func cmdLaunch(ctx context.Context, t *tool, argv []string) (any, error) {
	fs := t.flags("launch")
	app := fs.String("app", "", "the demo bundle (default: build/demo/"+demoAppName+" in this checkout)")
	activate := fs.Bool("activate", false, "bring the app to the front; without it the app starts in the background")
	if _, err := t.parse(fs, argv, 0, 0); err != nil {
		return nil, err
	}
	l, err := checkRoot(t.root)
	if err != nil {
		return nil, err
	}
	if !l.seeded() {
		return nil, fmt.Errorf("%s was only partly set up; run vani-demo setup --reset", l.root)
	}
	if c, h, err := connect(ctx, l); err == nil {
		c.Close()
		return launchResult{Root: l.root, PID: h.PID, Already: true}, nil
	} else if !errors.Is(err, errNotRunning) {
		return nil, err
	}
	if runtime.GOOS != "darwin" {
		return nil, errors.New("the demo app runs on a Mac")
	}
	path, err := findApp(*app)
	if err != nil {
		return nil, err
	}
	if err := checkBundle(ctx, path); err != nil {
		return nil, err
	}
	if out, err := exec.CommandContext(ctx, "/usr/bin/open", openArgs(path, l.root, *activate)...).CombinedOutput(); err != nil {
		return nil, fmt.Errorf("open %s: %w: %s", path, err, clip(string(out), 400))
	}
	wait, cancel := context.WithTimeout(ctx, launchWait)
	defer cancel()
	for {
		c, h, err := connect(wait, l)
		if err == nil {
			c.Close()
			return launchResult{Root: l.root, App: path, PID: h.PID}, nil
		}
		if pause(wait, 250*time.Millisecond) != nil {
			return nil, fmt.Errorf("the demo app did not answer on %s within %s: %w", l.socket(), launchWait, err)
		}
	}
}

// openArgs starts a new instance, so the owner's own running app is never the
// one that answers. -g keeps the keyboard where it is.
func openArgs(app, root string, activate bool) []string {
	args := []string{"-n"}
	if !activate {
		args = append(args, "-g")
	}
	return append(args, "-a", app, "--args", "-VaniApplyDemo", root)
}

// findApp is the bundle named, or the one demo-bundle.sh built in the checkout
// this runs from or was built in.
func findApp(given string) (string, error) {
	if given != "" {
		return filepath.Abs(given)
	}
	var from []string
	if wd, err := os.Getwd(); err == nil {
		from = append(from, wd)
	}
	if exe, err := os.Executable(); err == nil {
		from = append(from, filepath.Dir(exe))
	}
	for _, dir := range from {
		for {
			for _, sub := range []string{"build/demo", "macos/build/demo"} {
				p := filepath.Join(dir, filepath.FromSlash(sub), demoAppName)
				if st, err := os.Stat(p); err == nil && st.IsDir() {
					return p, nil
				}
			}
			up := filepath.Dir(dir)
			if up == dir {
				break
			}
			dir = up
		}
	}
	return "", fmt.Errorf("no %s found; build it with macos/scripts/demo-bundle.sh or pass --app", demoAppName)
}

// checkBundle refuses any app but the demo one: the owner's own app would open
// on the owner's own answers.
func checkBundle(ctx context.Context, app string) error {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, "/usr/bin/plutil", "-extract", "CFBundleIdentifier", "raw", "-o", "-", filepath.Join(app, "Contents", "Info.plist")).CombinedOutput()
	if err != nil {
		return fmt.Errorf("%s is not an app bundle: %w: %s", app, err, clip(string(out), 200))
	}
	if id := strings.TrimSpace(string(out)); id != demoBundleID {
		return fmt.Errorf("%s has the bundle id %q; only the demo app (%s) is started", app, id, demoBundleID)
	}
	return nil
}
