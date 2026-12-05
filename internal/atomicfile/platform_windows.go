//go:build windows

package atomicfile

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"syscall"
	"time"
)

// os.Root opens every file with FILE_SHARE_DELETE and renames with
// FILE_RENAME_POSIX_SEMANTICS, which together give the Unix behaviour the
// writers rely on: a file can be replaced or removed while readers hold it
// open. The leaf is a single path element under its resolved directory, so the
// root's refusal to leave its directory never changes which file is opened.

func openFile(path string, flag int, perm os.FileMode) (*os.File, error) {
	dir, base := filepath.Dir(path), filepath.Base(path)
	if base == "." || base == ".." || base == string(filepath.Separator) || filepath.Clean(path) == filepath.Clean(dir) {
		return os.OpenFile(path, flag, perm) // a volume root or "."
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		// The directory is missing or cannot be opened as a root: os.OpenFile
		// gives the error, or opens what os.Root cannot (a device path).
		return os.OpenFile(path, flag, perm)
	}
	defer root.Close()
	f, err := root.OpenFile(base, flag, perm)
	switch {
	case err == nil:
		return f, nil
	case errors.Is(err, os.ErrNotExist), errors.Is(err, os.ErrExist), errors.Is(err, os.ErrPermission):
		return nil, &os.PathError{Op: "open", Path: path, Err: underlying(err)}
	default:
		// os.Root refuses what plain opens allow, such as a leaf linked out of
		// its directory (an operator's config kept elsewhere). Those open as
		// os.OpenFile always did, without delete sharing.
		return os.OpenFile(path, flag, perm)
	}
}

func readFile(path string) ([]byte, error) {
	f, err := openFile(path, os.O_RDONLY, 0)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	var size int
	if st, err := f.Stat(); err == nil && st.Size() > 0 && st.Size() < 1<<40 {
		size = int(st.Size())
	}
	data := make([]byte, 0, size+512)
	for {
		n, err := f.Read(data[len(data):cap(data)])
		data = data[:len(data)+n]
		if err != nil {
			if errors.Is(err, io.EOF) {
				return data, nil
			}
			return data, err
		}
		if len(data) == cap(data) {
			data = append(data, 0)[:len(data)]
		}
	}
}

// rename renames through a root opened at the closest directory holding both
// paths, so a move between folders gets the same POSIX semantics as one within
// a folder. What os.Root refuses for its own reasons (a link on the way out of
// that directory, paths on two volumes) is renamed by os.Rename, as before.
func rename(oldpath, newpath string) error {
	dir, oldRel, newRel, ok := commonDir(oldpath, newpath)
	if !ok {
		return os.Rename(oldpath, newpath)
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return os.Rename(oldpath, newpath)
	}
	defer root.Close()
	delay := renameFirstDelay
	for attempt := 0; ; attempt++ {
		err = root.Rename(oldRel, newRel)
		switch {
		case err == nil:
			return nil
		case transientShare(err) && attempt < renameRetries:
			time.Sleep(delay)
			delay = min(2*delay, renameMaxDelay)
		case transientShare(err), errors.Is(err, os.ErrNotExist), errors.Is(err, os.ErrExist):
			return &os.LinkError{Op: "rename", Old: oldpath, New: newpath, Err: underlying(err)}
		default:
			return os.Rename(oldpath, newpath)
		}
	}
}

// commonDir is the closest directory above both paths' parents, with each path
// relative to it. Neither path may name a volume root or end in "..".
func commonDir(oldpath, newpath string) (dir, oldRel, newRel string, ok bool) {
	oldAbs, err1 := filepath.Abs(oldpath)
	newAbs, err2 := filepath.Abs(newpath)
	if err1 != nil || err2 != nil || !equalFold(filepath.VolumeName(oldAbs), filepath.VolumeName(newAbs)) {
		return "", "", "", false
	}
	dir = filepath.Dir(newAbs)
	if dir == newAbs || filepath.Dir(oldAbs) == oldAbs {
		return "", "", "", false // a volume root
	}
	for {
		o, err1 := filepath.Rel(dir, oldAbs)
		n, err2 := filepath.Rel(dir, newAbs)
		if err1 == nil && err2 == nil && filepath.IsLocal(o) && filepath.IsLocal(n) {
			return dir, o, n, true
		}
		up := filepath.Dir(dir)
		if up == dir {
			return "", "", "", false
		}
		dir = up
	}
}

// A handle opened without FILE_SHARE_DELETE (os.Open, os.ReadFile, a virus
// scanner) blocks the rename until it closes. Such holds are short, so the
// rename is retried for about 400 ms in all before the error is returned.
const (
	renameRetries    = 10
	renameFirstDelay = 2 * time.Millisecond
	renameMaxDelay   = 64 * time.Millisecond

	errorSharingViolation syscall.Errno = 32 // ERROR_SHARING_VIOLATION
)

// transientShare reports an error a short-lived handle on the target causes.
// ERROR_ACCESS_DENIED is also what a read-only directory gives, so that case
// costs the retries before it is returned.
func transientShare(err error) bool {
	return errors.Is(err, syscall.ERROR_ACCESS_DENIED) || errors.Is(err, errorSharingViolation)
}

func truncate(f *os.File, size int64) error {
	err := f.Truncate(size)
	if err == nil || !errors.Is(err, os.ErrPermission) {
		return err
	}
	w, oerr := openFile(f.Name(), os.O_WRONLY, 0)
	if oerr != nil {
		return fmt.Errorf("%w (reopening it for writing: %w)", err, oerr)
	}
	defer w.Close()
	fst, ferr := f.Stat()
	wst, werr := w.Stat()
	if ferr != nil || werr != nil || !os.SameFile(fst, wst) {
		return fmt.Errorf("%w (the path no longer names the open file)", err)
	}
	return w.Truncate(size)
}

func equalFold(a, b string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := 0; i < len(a); i++ {
		x, y := a[i], b[i]
		if 'A' <= x && x <= 'Z' {
			x += 'a' - 'A'
		}
		if 'A' <= y && y <= 'Z' {
			y += 'a' - 'A'
		}
		if x != y {
			return false
		}
	}
	return true
}

// underlying strips the root-relative PathError or LinkError os.Root returns,
// so the caller's error names the full path and errors.Is still sees the cause.
func underlying(err error) error {
	var pe *os.PathError
	if errors.As(err, &pe) {
		return pe.Err
	}
	var le *os.LinkError
	if errors.As(err, &le) {
		return le.Err
	}
	return err
}
