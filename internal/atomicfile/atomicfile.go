// Package atomicfile replaces files so that a reader, or a crash, sees the old
// contents or the new ones and never part of either. It is the one owner of
// Vani's write-temp-then-rename step; the state, config, index and cache
// writers all go through it.
package atomicfile

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
)

// ErrLinkedLeaf means the leaf an append would open is a symbolic link. Whole
// file rewrites (Write) replace such a link, since they supply the full content;
// an append cannot, so it refuses rather than discard the history behind it.
var ErrLinkedLeaf = errors.New("atomicfile: leaf is a symbolic link")

// Write replaces path with data, mode 0600, creating the parent directory
// (0700) if it is missing. The temp file is fsynced before the rename and the
// directory after it, so once Write returns nil the new contents survive a
// crash. An error after the rename says the file was replaced but its
// durability is unknown; writing the same data again is safe.
//
// path is first resolved with ResolveLeaf: the directory part follows symlinks
// (a state dir linked to iCloud keeps working), the leaf does not. A symlink at
// the leaf is replaced by the regular file, never written through, so a planted
// link cannot move the write outside the directory. A directory, FIFO or device
// at the leaf is refused with ErrNotRegular. The operator-chosen config path,
// which must be written through its link, resolves once with Resolve and passes
// that result here.
func Write(path string, data []byte) (err error) {
	name := filepath.Base(path)
	path, err = ResolveLeaf(path)
	if err != nil {
		return fmt.Errorf("atomic write %s: %w", name, err)
	}
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("atomic write %s: create directory: %w", name, err)
	}
	tmp, err := createTemp(dir, name)
	if err != nil {
		return fmt.Errorf("atomic write %s: create temp file: %w", name, err)
	}
	tmpName := tmp.Name()
	defer func() {
		if err != nil {
			_ = tmp.Close()
			_ = os.Remove(tmpName)
		}
	}()
	if err = tmp.Chmod(0o600); err != nil {
		return fmt.Errorf("atomic write %s: chmod temp file: %w", name, err)
	}
	if _, err = tmp.Write(data); err != nil {
		return fmt.Errorf("atomic write %s: write temp file: %w", name, err)
	}
	if err = Sync(tmp); err != nil {
		return fmt.Errorf("atomic write %s: sync temp file: %w", name, err)
	}
	if err = tmp.Close(); err != nil {
		return fmt.Errorf("atomic write %s: close temp file: %w", name, err)
	}
	if err = rename(tmpName, path); err != nil {
		return fmt.Errorf("atomic write %s: replace file: %w", name, err)
	}
	if serr := SyncDir(dir); serr != nil {
		return fmt.Errorf("atomic write %s: replaced, but syncing the directory failed: %w", name, serr)
	}
	return nil
}

// createTemp makes the temp file Write fills: hidden, named after the target,
// in the target's directory so the rename stays on one filesystem.
func createTemp(dir, name string) (*os.File, error) {
	return os.CreateTemp(dir, "."+name+".tmp-*")
}

// CheckWritable reports whether Write could create its temp file in dir. It
// creates that temp file the way Write does and removes it, so a read-only
// directory is found without replacing anything.
func CheckWritable(dir string) error {
	tmp, err := createTemp(dir, "writable")
	if err != nil {
		return fmt.Errorf("directory is not writable: %w", err)
	}
	name := tmp.Name()
	cerr := tmp.Close()
	if rerr := os.Remove(name); rerr != nil {
		return fmt.Errorf("directory is not writable: %w", rerr)
	}
	if cerr != nil {
		return fmt.Errorf("directory is not writable: %w", cerr)
	}
	return nil
}

// OpenAppend opens path read-write, mode 0600, creating it when absent. created
// reports that this call made the file. Creation goes through an O_EXCL probe
// first, so of any number of racing openers exactly one is told it created the
// file and the rest open the file that won; the creator owes a SyncDir of the
// parent (see SyncNew), because a file's own fsync does not make its directory
// entry durable. path is resolved with ResolveLeaf: directories follow links,
// the leaf does not. A symlink at the leaf (live or dangling) is refused with
// ErrLinkedLeaf and nothing is created or removed, because replacing it would
// silently start an append-only log empty; a leaf that is not a regular file is
// refused with ErrNotRegular. extra is OR-ed into the flags
// (os.O_APPEND for an append-only log).
func OpenAppend(path string, extra int) (f *os.File, created bool, err error) {
	path, err = ResolveLeaf(path)
	if err != nil {
		return nil, false, err
	}
	flags := os.O_RDWR | extra
	for range 4 {
		f, err = openFile(path, flags|os.O_CREATE|os.O_EXCL, 0o600)
		if err == nil {
			if st, serr := f.Stat(); serr == nil {
				newFiles.Store(path, st)
			}
			return f, true, nil
		}
		if !errors.Is(err, os.ErrExist) {
			return nil, false, err
		}
		st, lerr := os.Lstat(path)
		if lerr != nil {
			if errors.Is(lerr, os.ErrNotExist) {
				continue // removed since the probe: probe again
			}
			return nil, false, lerr
		}
		if st.Mode()&os.ModeSymlink != 0 {
			// Nothing is created or removed: replacing the link would start an
			// append-only history empty.
			return nil, false, fmt.Errorf("%s is a symbolic link; Vani will not append through it - replace it with the file itself or link its directory instead: %w", path, ErrLinkedLeaf)
		}
		if !st.Mode().IsRegular() {
			return nil, false, fmt.Errorf("%s (%s): %w", path, st.Mode().Type(), ErrNotRegular)
		}
		f, err = openFile(path, flags, 0o600)
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				continue
			}
			return nil, false, err
		}
		// The open follows links, so prove it opened the leaf itself: a link
		// planted between the Lstat and the open names a different file.
		fst, ferr := f.Stat()
		lst, lerr := os.Lstat(path)
		if ferr == nil && lerr == nil && os.SameFile(fst, lst) {
			return f, false, nil
		}
		_ = f.Close()
	}
	return nil, false, fmt.Errorf("open %s: the file kept changing underneath the open", filepath.Base(path))
}

// newFiles remembers, per path, the file OpenAppend just created, so SyncNew can
// tell whether the path still names that very file. SyncNew consumes the entry.
var newFiles sync.Map // path -> os.FileInfo

// SyncNew makes the directory entry of a file OpenAppend just created durable.
// If that fails the new file is removed again, so the next open sees it as new
// and syncs again rather than trusting an entry that may not survive a crash;
// the caller closes f. The removal is conservative: the file is deleted only if
// the path still refers to the file OpenAppend created (os.SameFile) and it is
// still empty. If another opener has appended to it, or the path was replaced,
// the file is left alone and the sync error is returned. That narrows the race
// but does not close it (check and remove are two steps), so callers must still
// hold their lock across OpenAppend..SyncNew. The sync is SyncDir's, so a test
// sees it through ObserveSyncForTest.
func SyncNew(path string) error {
	name := filepath.Base(path)
	path, err := ResolveLeaf(path)
	if err != nil {
		return fmt.Errorf("syncing the directory of new %s: %w", name, err)
	}
	want, _ := newFiles.LoadAndDelete(path)
	err = SyncDir(filepath.Dir(path))
	if err == nil {
		return nil
	}
	err = fmt.Errorf("syncing the directory of new %s: %w", filepath.Base(path), err)
	st, serr := os.Lstat(path)
	if serr != nil || !st.Mode().IsRegular() || st.Size() != 0 {
		return err
	}
	if orig, ok := want.(os.FileInfo); ok && !os.SameFile(orig, st) {
		return err
	}
	_ = os.Remove(path)
	return err
}

// ErrChanging means OpenRead lost its race with a writer on every attempt: the
// path was replaced by another regular file between the open and the check that
// the open file is still the one at the path. It is returned only after
// openReadAttempts tries; a single lost race is retried, not reported.
var ErrChanging = errors.New("atomicfile: the file kept changing underneath the open")

// openReadAttempts bounds OpenRead's retries of a lost race. Each loss needs a
// whole atomic replace to land inside a few-microsecond window, so a handful of
// tries is far past any real writer; a path that still moves is reported.
const openReadAttempts = 8

// afterOpenHook runs in openReadOnce between the open and the identity check.
// Tests set it (export_test.go) to land a rename or a planted link exactly in
// the window the check guards.
var afterOpenHook func()

// openReadFile is the open OpenRead uses; tests replace it (export_test.go) to
// make the syscall fail in ways the filesystem will not produce on demand.
var openReadFile = openFile

// OpenRead opens path read-only without creating it. Directory components are
// resolved; a symlink leaf is ErrLinkedLeaf and is not followed. A missing
// leaf is os.ErrNotExist. A leaf that is not a regular file is ErrNotRegular
// and is not opened, so a FIFO cannot block the read.
//
// The open follows links, so after it OpenRead proves the handle is the leaf it
// inspected (os.SameFile against a second Lstat); that is what stops a link
// planted between the first Lstat and the open from redirecting the read. If
// the path now names a different regular file, a writer replaced it by atomic
// rename: the handle read the old contents, which are whole, but the caller
// asked for the file at the path, so OpenRead retries up to openReadAttempts
// times and returns the old or the new file. A link or a non-regular file seen
// at any attempt is refused at once, never retried. Still losing after the
// retries is ErrChanging.
func OpenRead(path string) (*os.File, error) {
	path, err := ResolveLeaf(path)
	if err != nil {
		return nil, err
	}
	for range openReadAttempts {
		f, retry, err := openReadOnce(path)
		if !retry {
			return f, err
		}
	}
	return nil, fmt.Errorf("open %s: %w", filepath.Base(path), ErrChanging)
}

// openReadOnce is one OpenRead attempt. retry reports that the path was replaced
// by another regular file during the attempt; every other outcome is final.
func openReadOnce(path string) (f *os.File, retry bool, err error) {
	st, err := os.Lstat(path)
	if err != nil {
		return nil, false, err
	}
	if err := refuseNonRegular(path, st); err != nil {
		return nil, false, err
	}
	f, err = openReadFile(path, os.O_RDONLY, 0)
	if err != nil {
		return classifyOpenError(path, st, err)
	}
	if afterOpenHook != nil {
		afterOpenHook()
	}
	fst, ferr := f.Stat()
	lst, lerr := os.Lstat(path)
	if ferr == nil && lerr == nil && lst.Mode().IsRegular() && os.SameFile(fst, lst) {
		return f, false, nil
	}
	_ = f.Close()
	if lerr != nil {
		return nil, false, lerr
	}
	if err := refuseNonRegular(path, lst); err != nil {
		return nil, false, err
	}
	return nil, true, nil
}

// classifyOpenError explains an open that failed. A leaf swapped while the open
// ran can make the syscall fail with an errno that says nothing about the file
// (a link racing a rename was seen as EINVAL on macOS), so the leaf is looked
// at again: a link is ErrLinkedLeaf, a non-regular file ErrNotRegular, a
// different regular file a retry (bounded by OpenRead). When the leaf is still
// the file inspected before the open, the open error is real. When the Lstat
// itself fails, including because the leaf vanished, nothing was learned that
// explains the open failure, so the open error stands, unchanged: callers read
// not-exist as "no file yet" and may write fresh state, and an ambiguous
// failure must not become that permission. (An open error that is itself
// not-exist is still not-exist.) Nothing here opens or follows anything, so no
// refusal can become a success.
func classifyOpenError(path string, before os.FileInfo, openErr error) (*os.File, bool, error) {
	lst, lerr := os.Lstat(path)
	if lerr != nil {
		return nil, false, openErr
	}
	if err := refuseNonRegular(path, lst); err != nil {
		return nil, false, err
	}
	if !os.SameFile(before, lst) {
		return nil, true, nil
	}
	return nil, false, openErr
}

// refuseNonRegular maps a link or a non-regular leaf to its sentinel error.
func refuseNonRegular(path string, st os.FileInfo) error {
	if st.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("%s is a symbolic link; Vani will not read through it: %w", path, ErrLinkedLeaf)
	}
	if !st.Mode().IsRegular() {
		return fmt.Errorf("%s (%s): %w", path, st.Mode().Type(), ErrNotRegular)
	}
	return nil
}

// TornTail reports whether f is non-empty and its last byte is not a newline:
// a crash mid-append left a partial row, and a row appended now would be glued
// onto it and lost with it. The caller writes a newline first. An error means
// the check could not run; it is never reported as "not torn".
func TornTail(f *os.File) (bool, error) {
	st, err := f.Stat()
	if err != nil {
		return false, fmt.Errorf("torn-tail check: %w", err)
	}
	if st.Size() == 0 {
		return false, nil
	}
	var last [1]byte
	if _, err := f.ReadAt(last[:], st.Size()-1); err != nil {
		return false, fmt.Errorf("torn-tail check: %w", err)
	}
	return last[0] != '\n', nil
}
