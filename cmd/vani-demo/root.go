package main

import (
	"encoding/json/v2"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

const (
	markerName    = ".vani-demo"
	markerVersion = 1
	// maxSocketPath is what sockaddr_un holds on macOS less its NUL. A longer
	// path fails in bind and connect with an error that names neither.
	maxSocketPath = 103
	maxMarker     = 4 << 10
)

// layout names the files of a demo root.
type layout struct{ root string }

func (l layout) marker() string   { return filepath.Join(l.root, markerName) }
func (l layout) store() string    { return filepath.Join(l.root, "store") }
func (l layout) config() string   { return filepath.Join(l.root, "config.json") }
func (l layout) state() string    { return filepath.Join(l.root, "state") }
func (l layout) home() string     { return filepath.Join(l.root, "home") }
func (l layout) tmp() string      { return filepath.Join(l.root, "home", "tmp") }
func (l layout) bin() string      { return filepath.Join(l.root, "bin") }
func (l layout) shim() string     { return filepath.Join(l.root, "bin", "vani") }
func (l layout) realVani() string { return filepath.Join(l.root, "bin", "vani-real") }
func (l layout) socket() string   { return filepath.Join(l.root, "control.sock") }
func (l layout) out() string      { return filepath.Join(l.root, "out") }

// rootEnv names the root when --root does not, for vani-demo as for demo.sh.
// Ignoring it here would work on another root than the one asked for.
const rootEnv = "VANI_DEMO_ROOT"

// resolveRoot makes the root absolute and refuses one whose control socket no
// program could open.
func resolveRoot(given string) (string, error) {
	if given == "" {
		given = os.Getenv(rootEnv)
	}
	if given == "" {
		caches, err := os.UserCacheDir()
		if err != nil {
			return "", fmt.Errorf("no default root: %w (pass --root)", err)
		}
		given = filepath.Join(caches, "VaniDemo", "default")
	}
	abs, err := filepath.Abs(given)
	if err != nil {
		return "", fmt.Errorf("root %q: %w", given, err)
	}
	if n := len(layout{abs}.socket()); n > maxSocketPath {
		return "", usagef("root %q is too long: its control socket path is %d bytes and the system allows %d; pass a shorter --root", abs, n, maxSocketPath)
	}
	return abs, nil
}

// errNoRoot is a root that was never set up.
var errNoRoot = errors.New("no demo root there (run vani-demo setup)")

// checkRoot accepts only a real directory of this user, private to them, that
// holds a valid marker. Every command goes through it, and a deletion above
// all: the marker is what tells a demo root from a directory that merely has
// the name.
func checkRoot(root string) (layout, error) {
	l := layout{root}
	if err := checkOwnDir(root); err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return l, fmt.Errorf("%s: %w", root, errNoRoot)
		}
		return l, err
	}
	return l, checkMarker(l.marker())
}

func checkOwnDir(dir string) error {
	st, err := os.Lstat(dir)
	switch {
	case err != nil:
		return err
	case st.Mode()&fs.ModeSymlink != 0:
		return fmt.Errorf("%s is a symbolic link; a demo root is a real directory", dir)
	case !st.IsDir():
		return fmt.Errorf("%s is not a directory", dir)
	}
	if err := checkOwner(dir, st); err != nil {
		return err
	}
	if privateModes && st.Mode().Perm() != 0o700 {
		return fmt.Errorf("%s has mode %04o; a demo root is 0700", dir, st.Mode().Perm())
	}
	return nil
}

func checkMarker(path string) error {
	st, err := os.Lstat(path)
	if errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("%s has no %s marker, so it is not a demo root", filepath.Dir(path), markerName)
	}
	if err != nil {
		return err
	}
	if !st.Mode().IsRegular() || st.Size() > maxMarker {
		return fmt.Errorf("%s is not a demo marker (%s, %d bytes)", path, st.Mode().Type(), st.Size())
	}
	if err := checkOwner(path, st); err != nil {
		return err
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	var m struct {
		Version int `json:"version"`
	}
	if err := json.Unmarshal(raw, &m, json.RejectUnknownMembers(true)); err != nil {
		return fmt.Errorf("%s is not a demo marker: %w", path, err)
	}
	if m.Version != markerVersion {
		return fmt.Errorf("%s has version %d, this vani-demo knows %d", path, m.Version, markerVersion)
	}
	return nil
}

const markerText = "{\"version\":1}\n"

// createRoot makes a new root, or adopts an empty directory of this user. A
// directory with anything in it is not touched: it is someone's.
func createRoot(root string) (layout, error) {
	l := layout{root}
	if err := os.MkdirAll(filepath.Dir(root), 0o700); err != nil {
		return l, err
	}
	err := os.Mkdir(root, 0o700)
	if errors.Is(err, fs.ErrExist) {
		if err := checkOwnDir(root); err != nil {
			return l, err
		}
		names, err := os.ReadDir(root)
		if err != nil {
			return l, err
		}
		if len(names) > 0 {
			return l, fmt.Errorf("%s is not empty and has no %s marker; choose another --root", root, markerName)
		}
	} else if err != nil {
		return l, err
	}
	// The marker is first: a setup that dies half way leaves a root reset can
	// still delete.
	if err := os.WriteFile(l.marker(), []byte(markerText), 0o600); err != nil {
		return l, err
	}
	return l, l.makeDirs()
}

// makeDirs makes a root's directories. Only out may be there, kept by a reset.
func (l layout) makeDirs() error {
	for _, d := range []string{l.store(), l.state(), l.home(), l.tmp(), l.bin(), l.out()} {
		if err := os.Mkdir(d, 0o700); err != nil && (d != l.out() || !errors.Is(err, fs.ErrExist)) {
			return err
		}
	}
	return nil
}

// emptyRoot deletes what a checked root holds, the marker last. os.Root keeps
// every step inside the directory that was opened, so a link planted in it, or
// swapped in while this runs, is removed as a link and never followed.
//
// With keepOut the videos and pictures in out stay, and the root stays marked: the
// marker is replaced by a new one, which tells a second reset that waited for this
// one that the root it was asked to reset is gone.
func emptyRoot(root string, keepOut bool) error {
	if _, err := checkRoot(root); err != nil {
		return err
	}
	r, err := os.OpenRoot(root)
	if err != nil {
		return err
	}
	defer func() { _ = r.Close() }()
	// What was opened is what is deleted: check the marker again through it.
	if st, err := r.Lstat(markerName); err != nil || !st.Mode().IsRegular() {
		return fmt.Errorf("%s changed while it was being reset; nothing deleted", root)
	}
	entries, err := fs.ReadDir(r.FS(), ".")
	if err != nil {
		return err
	}
	for _, e := range entries {
		if e.Name() == markerName || keepOut && e.IsDir() && e.Name() == filepath.Base(layout{root}.out()) {
			continue
		}
		if err := r.RemoveAll(e.Name()); err != nil {
			return fmt.Errorf("reset %s: %w", root, err)
		}
	}
	if !keepOut {
		return r.Remove(markerName)
	}
	next := markerName + ".new"
	if err := r.WriteFile(next, []byte(markerText), 0o600); err != nil {
		return err
	}
	return r.Rename(next, markerName)
}

var fileName = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{0,63}$`)

func checkFileName(name string) error {
	if !fileName.MatchString(name) {
		return usagef("name %q: want 1 to 64 of a-z, 0-9, dot, dash and underscore, starting with a letter or digit", name)
	}
	return nil
}

// insideOut is path if it names a file under the root's out directory, links
// resolved. The app reports paths; only one it could rightly have written is
// believed.
func (l layout) insideOut(path string) (string, error) {
	real, err := filepath.EvalSymlinks(path)
	if err != nil {
		return "", err
	}
	out, err := filepath.EvalSymlinks(l.out())
	if err != nil {
		return "", err
	}
	rel, err := filepath.Rel(out, real)
	if err != nil || rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return "", fmt.Errorf("%s is not in %s", path, out)
	}
	return real, nil
}
