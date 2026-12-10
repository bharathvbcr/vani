package letterstore

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/bharathvbcr/Vani/internal/atomicfile"
	"github.com/bharathvbcr/Vani/internal/filelock"
)

// afterRekeyStage is a test seam called at crash points inside Rekey.
var afterRekeyStage = func(stage string) error { return nil }

// Exists reports whether key's letter folder is present, whatever it holds.
func (s *Store) Exists(key string) (bool, error) {
	if err := checkKey(key); err != nil {
		return false, err
	}
	_, err := os.Lstat(s.dir(key))
	switch {
	case err == nil:
		return true, nil
	case errors.Is(err, os.ErrNotExist):
		return false, nil
	}
	return false, fail(CodeIO, fmt.Errorf("letterstore: %w", err))
}

// ExclusiveLock holds the store-wide exclusive lock so a cross-store
// coordinator can check for collisions and call Rekey in a fixed lock order
// without releasing the store lock in between.
type ExclusiveLock struct {
	s    *Store
	lock *filelock.Lock
}

// LockExclusive acquires the store-wide exclusive lock (without creating the
// store root). If the store root does not exist, it returns (nil, nil).
func (s *Store) LockExclusive(ctx context.Context) (*ExclusiveLock, error) {
	if _, err := os.Lstat(s.root); errors.Is(err, os.ErrNotExist) {
		return nil, nil
	} else if err != nil {
		return nil, fail(CodeIO, fmt.Errorf("letterstore: %w", err))
	}
	lctx, cancel := context.WithTimeout(ctx, lockWait)
	defer cancel()
	lk, err := filelock.Acquire(lctx, filepath.Join(s.root, ".lock"))
	if err != nil {
		return nil, lockFailure(lctx, err)
	}
	return &ExclusiveLock{s: s, lock: lk}, nil
}

// Exists reports whether key's letter folder is present while the store lock is held.
func (l *ExclusiveLock) Exists(key string) (bool, error) {
	if l == nil {
		if err := checkKey(key); err != nil {
			return false, err
		}
		return false, nil
	}
	return l.s.Exists(key)
}

// Rekey moves oldKey's letter folder to newKey while the store lock is held.
func (l *ExclusiveLock) Rekey(ctx context.Context, oldKey, newKey string) error {
	if l == nil {
		if err := checkKey(oldKey); err != nil {
			return err
		}
		if err := checkKey(newKey); err != nil {
			return err
		}
		if oldKey == newKey {
			return fail(CodeBadRequest, errors.New("letterstore: the old and new keys are the same"))
		}
		return fail(CodeNotFound, errors.New("letterstore: no letter for this posting"))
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

// Rekey moves oldKey's letter folder to newKey, preserving all saved versions,
// current and used pointers. It mirrors resumestore.Store.Rekey:
//
//   - Refuses to merge: if newKey already has a folder, returns CodeExists and
//     changes nothing.
//   - Returns CodeNotFound when neither key has a folder.
//   - Idempotent on resume: if a previous run crashed after renaming the folder
//     to newKey's hash but before rewriting the key file, calling Rekey again
//     with the same (oldKey, newKey) finishes rewriting the key file and
//     returns nil. If already at newKey, returns nil.
//   - Releases the per-job lock across the directory rename (while keeping the
//     store lock held) so Windows does not refuse the rename over an open file.
func (s *Store) Rekey(ctx context.Context, oldKey, newKey string) error {
	if err := checkKey(oldKey); err != nil {
		return err
	}
	if err := checkKey(newKey); err != nil {
		return err
	}
	if oldKey == newKey {
		return fail(CodeBadRequest, errors.New("letterstore: the old and new keys are the same"))
	}
	if _, err := os.Lstat(s.root); errors.Is(err, os.ErrNotExist) {
		return fail(CodeNotFound, errors.New("letterstore: no letter for this posting"))
	} else if err != nil {
		return fail(CodeIO, fmt.Errorf("letterstore: %w", err))
	}
	lctx, cancel := context.WithTimeout(ctx, lockWait)
	defer cancel()
	storeLock, err := filelock.Acquire(lctx, filepath.Join(s.root, ".lock"))
	if err != nil {
		return lockFailure(lctx, err)
	}
	storeHeld := true
	releaseStore := func() {
		if storeHeld {
			_ = storeLock.Release()
			storeHeld = false
		}
	}
	defer releaseStore()
	return s.rekeyLocked(lctx, oldKey, newKey, releaseStore)
}

// rekeyLocked performs the rekey with the store lock already held. If
// releaseStore is non-nil, it is called once the job lock on newDir is held.
func (s *Store) rekeyLocked(ctx context.Context, oldKey, newKey string, releaseStore func()) error {
	if err := checkKey(oldKey); err != nil {
		return err
	}
	if err := checkKey(newKey); err != nil {
		return err
	}
	if oldKey == newKey {
		return fail(CodeBadRequest, errors.New("letterstore: the old and new keys are the same"))
	}
	lctx, cancel := context.WithTimeout(ctx, lockWait)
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

	var dir string
	switch {
	case !oldThere && !newThere:
		return fail(CodeNotFound, errors.New("letterstore: no letter for this posting"))
	case oldThere && newThere:
		return fail(CodeExists, fmt.Errorf("letterstore: %s already has a letter folder", folder(newKey)[:12]))
	case oldThere:
		jl, err := filelock.Acquire(lctx, filepath.Join(oldDir, ".lock"))
		if err != nil {
			return lockFailure(lctx, err)
		}
		defer func() { _ = jl.Release() }()
		if err := verifyKey(oldDir, oldKey); err != nil {
			return err
		}
		if err := checkSaveTargets(oldDir); err != nil {
			return err
		}
		// Release the per-job lock before renaming the folder: Windows refuses
		// to rename a directory while any file inside it is open. The store
		// lock stays held so no other writer can acquire the job lock in between.
		if err := jl.Release(); err != nil {
			return fail(CodeIO, fmt.Errorf("letterstore: rekey: release job lock: %w", err))
		}
		if err := atomicfile.Rename(oldDir, newDir); err != nil {
			return fail(CodeIO, fmt.Errorf("letterstore: rekey: %w", err))
		}
		moved, err := filelock.Acquire(lctx, filepath.Join(newDir, ".lock"))
		if err != nil {
			return lockFailure(lctx, err)
		}
		jl = moved
		dir = newDir
		if releaseStore != nil {
			releaseStore()
		}
		if err := afterRekeyStage("rename"); err != nil {
			return err
		}
	default: // only newDir exists: already moved or crashed after rename
		got, err := readBounded(filepath.Join(newDir, "key"), maxKey)
		switch {
		case errors.Is(err, os.ErrNotExist):
			return fail(CodeDamaged, fmt.Errorf("letterstore: %s has no key file", folder(newKey)[:12]))
		case err != nil:
			return ioOr(err)
		case string(got) != oldKey && string(got) != newKey:
			return fail(CodeExists, fmt.Errorf("letterstore: %s belongs to another posting", folder(newKey)[:12]))
		}
		jl, err := filelock.Acquire(lctx, filepath.Join(newDir, ".lock"))
		if err != nil {
			return lockFailure(lctx, err)
		}
		defer func() { _ = jl.Release() }()
		dir = newDir
		if releaseStore != nil {
			releaseStore()
		}
	}

	got, err := readBounded(filepath.Join(dir, "key"), maxKey)
	switch {
	case err != nil:
		return ioOr(err)
	case string(got) == oldKey:
		if err := atomicfile.Write(filepath.Join(dir, "key"), []byte(newKey)); err != nil {
			return fail(CodeIO, fmt.Errorf("letterstore: write key: %w", err))
		}
	case string(got) != newKey:
		return fail(CodeDamaged, errors.New("letterstore: key file names another posting"))
	}
	return nil
}

func folderState(dir string) (bool, error) {
	st, err := os.Lstat(dir)
	switch {
	case err == nil && !st.IsDir():
		return false, fail(CodeDamaged, fmt.Errorf("letterstore: %s is not a folder", filepath.Base(dir)[:min(12, len(filepath.Base(dir)))]))
	case err == nil:
		return true, nil
	case errors.Is(err, os.ErrNotExist):
		return false, nil
	}
	return false, fail(CodeIO, fmt.Errorf("letterstore: %w", err))
}
