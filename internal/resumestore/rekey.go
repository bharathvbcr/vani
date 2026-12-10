package resumestore

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"time"

	"github.com/bharathvbcr/Vani/internal/atomicfile"
	"github.com/bharathvbcr/Vani/internal/filelock"
)

// Exists reports whether key's job folder is there, whatever it holds: a folder
// with only an attempts log counts, since Rekey (and a Save) would meet it.
func (s *Store) Exists(key string) (bool, error) {
	if err := CheckKey(key); err != nil {
		return false, err
	}
	_, err := os.Lstat(s.dir(key))
	switch {
	case err == nil:
		return true, nil
	case errors.Is(err, os.ErrNotExist):
		return false, nil
	}
	return false, fmt.Errorf("resumestore: %w", err)
}

// Rekey moves oldKey's job to newKey, so a posting that was re-keyed keeps its
// resume versions, current and used pointers and attempts log. The folder is
// named by the key's hash, so the move is a rename of the folder, then the key
// file and each version record are rewritten to name newKey.
//
// What a reader sees at each step is never a quiet wrong answer. The rename is
// the only atomic step and comes first, so a crash after it leaves the folder
// under newKey's hash with files that still name oldKey: openJob(newKey) says
// ErrDamaged ("names a different posting"), which is what the check is for, and
// oldKey is ErrNotFound. After the key file, a crash between version records
// leaves List(newKey) returning the rewritten versions beside an ErrDamaged for
// the ones not yet rewritten. Rekey run again with the same arguments finishes
// the move: it recognises the half-moved folder because a folder under newKey's
// hash whose key file or records name oldKey can only be this move.
//
// It refuses to merge: when newKey already has a job folder it returns
// ErrExists and changes nothing (also when the folder under newKey's hash names
// some third key). It returns ErrNotFound when there is nothing to move (no
// folder under either key) and nil when the job is already at newKey. A job
// whose key file or records are not what the store wrote is ErrDamaged and is
// not moved.
//
// The store lock is held through the rename, so no Save can create newKey's
// folder between the check and the move, and oldKey's job lock is taken first,
// so a Save in flight finishes before the folder moves. Version records keep
// their modification times: pruning orders jobs by them, and a re-key must not
// make a job look newly saved.
//
// The job lock is let go for the rename and taken again on the moved folder,
// because Windows will not rename a folder holding an open file; the store lock
// keeps every other job-lock taker out meanwhile. internal/rekey, the only
// caller, still refuses on Windows.
// ExclusiveLock holds the store-wide exclusive lock so a cross-store
// coordinator can check for collisions and call Rekey in a fixed lock order
// without releasing the store lock in between.
type ExclusiveLock struct {
	s    *Store
	lock *filelock.Lock
}

// LockExclusive acquires the store-wide exclusive lock without creating s.root.
// If s.root does not exist, it returns (nil, nil).
func (s *Store) LockExclusive(ctx context.Context) (*ExclusiveLock, error) {
	if _, err := os.Lstat(s.root); errors.Is(err, os.ErrNotExist) {
		return nil, nil
	} else if err != nil {
		return nil, fmt.Errorf("resumestore: %w", err)
	}
	lctx, cancel := context.WithTimeout(ctx, lockWait)
	defer cancel()
	lk, err := filelock.Acquire(lctx, filepath.Join(s.root, lockFile))
	if err != nil {
		return nil, busy(err)
	}
	return &ExclusiveLock{s: s, lock: lk}, nil
}

// Exists reports whether key's job folder exists while the store lock is held.
func (l *ExclusiveLock) Exists(key string) (bool, error) {
	if l == nil {
		if err := CheckKey(key); err != nil {
			return false, err
		}
		return false, nil
	}
	return l.s.Exists(key)
}

// Rekey moves oldKey's job folder to newKey while the store lock is held.
func (l *ExclusiveLock) Rekey(ctx context.Context, oldKey, newKey string) error {
	if l == nil {
		if err := CheckKey(oldKey); err != nil {
			return err
		}
		if err := CheckKey(newKey); err != nil {
			return err
		}
		if oldKey == newKey {
			return fmt.Errorf("%w: the old and new keys are the same", ErrInvalid)
		}
		return ErrNotFound
	}
	return l.s.rekeyLocked(ctx, oldKey, newKey, nil)
}

// Close releases the store-wide exclusive lock.
func (l *ExclusiveLock) Close() error {
	if l == nil || l.lock == nil {
		return nil
	}
	lk := l.lock
	l.lock = nil
	return lk.Release()
}

func (s *Store) Rekey(ctx context.Context, oldKey, newKey string) error {
	if err := CheckKey(oldKey); err != nil {
		return err
	}
	if err := CheckKey(newKey); err != nil {
		return err
	}
	if oldKey == newKey {
		return fmt.Errorf("%w: the old and new keys are the same", ErrInvalid)
	}
	if _, err := os.Lstat(s.root); errors.Is(err, os.ErrNotExist) {
		return ErrNotFound
	}
	ctx, cancel := context.WithTimeout(ctx, lockWait)
	defer cancel()
	storeLock, err := filelock.Acquire(ctx, filepath.Join(s.root, lockFile))
	if err != nil {
		return busy(err)
	}
	storeHeld := true
	releaseStore := func() {
		if storeHeld {
			storeLock.Release()
			storeHeld = false
		}
	}
	defer releaseStore()
	return s.rekeyLocked(ctx, oldKey, newKey, releaseStore)
}

func (s *Store) rekeyLocked(ctx context.Context, oldKey, newKey string, releaseStore func()) error {
	if err := CheckKey(oldKey); err != nil {
		return err
	}
	if err := CheckKey(newKey); err != nil {
		return err
	}
	if oldKey == newKey {
		return fmt.Errorf("%w: the old and new keys are the same", ErrInvalid)
	}
	ctx, cancel := context.WithTimeout(ctx, lockWait)
	defer cancel()

	oldDir, newDir := s.dir(oldKey), s.dir(newKey)
	oldThere, err := folderState(oldDir)
	if err != nil {
		return err
	}
	newThere, err := folderState(newDir)
	if err != nil {
		return err
	}
	var dir string // the job folder, under newKey's hash, once it is there
	switch {
	case !oldThere && !newThere:
		return ErrNotFound
	case oldThere && newThere:
		return fmt.Errorf("%w: %s already has a resume folder", ErrExists, jobFolder(newKey)[:12])
	case oldThere:
		jl, err := filelock.Acquire(ctx, filepath.Join(oldDir, lockFile))
		if err != nil {
			return busy(err)
		}
		defer func() { _ = jl.Release() }()
		_, l, err := s.openJob(oldKey)
		if err != nil {
			return err
		}
		// Every record is checked before anything moves, so a refusal changes
		// nothing.
		if len(l.jsons) > 2*MaxVersions {
			return fmt.Errorf("%w: %d versions, over %d", ErrDamaged, len(l.jsons), 2*MaxVersions)
		}
		for _, n := range l.jsons {
			if _, _, err := loadRecord(versionFile(oldDir, n, "json"), n, oldKey, newKey); err != nil {
				return err
			}
		}
		// The job lock is let go for the move and taken again on the moved
		// folder: Windows refuses to rename a folder while any file in it is
		// open, the lock file included. No one can take the job lock in
		// between, because every job lock is taken under the store lock
		// (lockJob, makeRoom), which this holds until the lock is back.
		if err := jl.Release(); err != nil {
			return fmt.Errorf("resumestore: rekey: release the job lock: %w", err)
		}
		if err := atomicfile.Rename(oldDir, newDir); err != nil {
			return fmt.Errorf("resumestore: rekey: %w", err)
		}
		if beforeRelock != nil {
			beforeRelock(newDir)
		}
		// A lock not retaken leaves the move part done, as a crash after the
		// rename does: the next Rekey finishes it under newKey's folder.
		moved, err := filelock.Acquire(ctx, filepath.Join(newDir, lockFile))
		if err != nil {
			return busy(err)
		}
		jl = moved
		dir = newDir
		if releaseStore != nil {
			releaseStore()
		}
		if err := afterStage("rename"); err != nil {
			return err
		}
	default: // only newKey's folder: done, or a move that stopped part way
		got, err := readRegular(filepath.Join(newDir, keyFile), MaxKeyBytes)
		switch {
		case errors.Is(err, os.ErrNotExist):
			return fmt.Errorf("%w: %s has no key file", ErrNotFound, jobFolder(newKey)[:12])
		case err != nil:
			return fmt.Errorf("%w: key file: %w", ErrDamaged, err)
		case string(got) != oldKey && string(got) != newKey:
			return fmt.Errorf("%w: %s belongs to another posting", ErrExists, jobFolder(newKey)[:12])
		}
		jl, err := filelock.Acquire(ctx, filepath.Join(newDir, lockFile))
		if err != nil {
			return busy(err)
		}
		defer func() { _ = jl.Release() }()
		dir = newDir
		if releaseStore != nil {
			releaseStore()
		}
	}
	return s.rewriteKeys(dir, oldKey, newKey)
}

// beforeRelock is called by Rekey between moving a job folder and taking its
// job lock again, with the moved folder's path. Tests set it to play another
// process in that window; nothing else does.
var beforeRelock func(dir string)

// folderState says whether dir is there; something that is not a folder is
// damage.
func folderState(dir string) (bool, error) {
	st, err := os.Lstat(dir)
	switch {
	case err == nil && !st.IsDir():
		return false, fmt.Errorf("%w: %s is not a folder", ErrDamaged, filepath.Base(dir)[:12])
	case err == nil:
		return true, nil
	case errors.Is(err, os.ErrNotExist):
		return false, nil
	}
	return false, fmt.Errorf("resumestore: %w", err)
}

// rewriteKeys makes the key file and every version record of the folder at dir
// name newKey. A file that already does is left alone; one that names neither
// key is damage. The caller holds the job lock.
func (s *Store) rewriteKeys(dir, oldKey, newKey string) error {
	got, err := readRegular(filepath.Join(dir, keyFile), MaxKeyBytes)
	switch {
	case err != nil:
		return fmt.Errorf("%w: key file: %w", ErrDamaged, err)
	case string(got) == oldKey:
		if err := atomicfile.Write(filepath.Join(dir, keyFile), []byte(newKey)); err != nil {
			return fmt.Errorf("resumestore: %w", err)
		}
	case string(got) != newKey:
		return fmt.Errorf("%w: key file names another posting", ErrDamaged)
	}
	if err := afterStage("key"); err != nil {
		return err
	}
	l, err := scan(dir, s.now())
	if err != nil {
		return fmt.Errorf("resumestore: %w", err)
	}
	if len(l.jsons) > 2*MaxVersions {
		return fmt.Errorf("%w: %d versions, over %d", ErrDamaged, len(l.jsons), 2*MaxVersions)
	}
	for _, n := range l.jsons {
		path := versionFile(dir, n, "json")
		body, at, err := loadRecord(path, n, oldKey, newKey)
		if err == nil && body != nil {
			err = writeRecord(path, body, at)
		}
		if err != nil {
			return err
		}
		if err := afterStage("v" + strconv.Itoa(n)); err != nil {
			return err
		}
	}
	return nil
}

// loadRecord reads one vN.json for a rekey. It returns the bytes the record
// takes under newKey and its modification time, or nil bytes when the record
// already names newKey. Whatever readMeta would reject for the key the record
// names — version, parent, checkMeta, or a PDF hash whose path is missing or
// not a regular file — is damage. Rekey asks before it renames.
func loadRecord(path string, n int, oldKey, newKey string) ([]byte, time.Time, error) {
	dir := filepath.Dir(path)
	// The key chooses which posting readMeta checks against. The checks
	// themselves stay in readMeta; a second copy would drift.
	ask := oldKey
	if key, err := postingKeyOf(path); err == nil && key == newKey {
		ask = newKey
	}
	m, err := readMeta(dir, ask, n)
	if err != nil {
		return nil, time.Time{}, err
	}
	st, err := os.Lstat(path)
	if err != nil {
		return nil, time.Time{}, fmt.Errorf("v%d: %w", n, damaged(err))
	}
	if ask == newKey {
		return nil, st.ModTime(), nil
	}
	m.Key = newKey
	body, err := json.Marshal(m)
	if err != nil {
		return nil, time.Time{}, fmt.Errorf("resumestore: marshal: %w", err)
	}
	if len(body) > MaxMetaBytes {
		return nil, time.Time{}, fmt.Errorf("%w: v%d would be %d bytes under the new key, over %d", ErrInvalid, n, len(body), MaxMetaBytes)
	}
	return body, st.ModTime(), nil
}

// postingKeyOf reads only the record's key, so loadRecord can ask readMeta
// about the posting the record already names. It is not a validator.
func postingKeyOf(path string) (string, error) {
	b, err := readRegular(path, MaxMetaBytes)
	if err != nil {
		return "", err
	}
	var probe struct {
		Key string `json:"key"`
	}
	if err := json.Unmarshal(b, &probe); err != nil {
		return "", err
	}
	return probe.Key, nil
}

// writeRecord replaces a record atomically and gives it back its modification
// time.
func writeRecord(path string, body []byte, at time.Time) error {
	if err := atomicfile.Write(path, body); err != nil {
		return fmt.Errorf("resumestore: %w", err)
	}
	if err := os.Chtimes(path, at, at); err != nil {
		return fmt.Errorf("resumestore: %w", err)
	}
	return nil
}
