package manualtriage

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"time"

	"github.com/bharathvbcr/Vani/internal/atomicfile"
	"github.com/bharathvbcr/Vani/internal/marks"
	"github.com/bharathvbcr/Vani/internal/posting"
)

// ErrExists means the destination posting key already has a manual reading.
var ErrExists = errors.New("manualtriage: destination key already has a reading")

// ExclusiveLock holds the exclusive manualtriage lock so a cross-store
// coordinator can check for collisions and rekey readings in a fixed lock order.
type ExclusiveLock struct {
	dir    string
	unlock func()
}

// LockExclusive acquires the exclusive store lock without creating dir.
// If dir does not exist, it returns (nil, nil).
func LockExclusive(dir string) (*ExclusiveLock, error) {
	if _, err := os.Lstat(dir); errors.Is(err, os.ErrNotExist) {
		return nil, nil
	} else if err != nil {
		return nil, fmt.Errorf("manualtriage: %w", err)
	}
	unlock, err := lock(dir)
	if err != nil {
		return nil, err
	}
	return &ExclusiveLock{dir: dir, unlock: unlock}, nil
}

// Read returns all current readings while holding the exclusive lock.
func (l *ExclusiveLock) Read() (map[posting.Key]Reading, error) {
	if l == nil {
		return map[posting.Key]Reading{}, nil
	}
	return Read(l.dir)
}

// Rekey moves oldKey's reading to newKey (updating Text to newTextHash when
// non-empty so the reading binds to the survivor's rendered text) and clears
// oldKey at now. Returns moved=false, nil when oldKey has no reading. Refuses
// with ErrExists if newKey already has a reading, unless resume is true and
// newKey already holds the identical transferred reading.
func (l *ExclusiveLock) Rekey(oldKey, newKey posting.Key, newTextHash string, now time.Time, resume bool) (bool, error) {
	if err := checkRekeyArgs(oldKey, newKey, newTextHash, now); err != nil {
		return false, err
	}
	if l == nil {
		return false, nil
	}
	return rekeyLocked(l.dir, oldKey, newKey, newTextHash, now, resume)
}

// Close releases the exclusive lock.
func (l *ExclusiveLock) Close() error {
	if l == nil || l.unlock == nil {
		return nil
	}
	u := l.unlock
	l.unlock = nil
	u()
	return nil
}

// Rekey moves oldKey's reading to newKey under the store's exclusive lock.
func Rekey(dir string, oldKey, newKey posting.Key, newTextHash string, now time.Time) (bool, error) {
	if err := checkRekeyArgs(oldKey, newKey, newTextHash, now); err != nil {
		return false, err
	}
	l, err := LockExclusive(dir)
	if err != nil {
		return false, err
	}
	if l == nil {
		return false, nil
	}
	defer l.Close()
	return l.Rekey(oldKey, newKey, newTextHash, now, false)
}

func checkRekeyArgs(oldKey, newKey posting.Key, newTextHash string, now time.Time) error {
	if err := marks.CheckKey(oldKey); err != nil {
		return fmt.Errorf("%w: %v", ErrInvalid, err)
	}
	if err := marks.CheckKey(newKey); err != nil {
		return fmt.Errorf("%w: %v", ErrInvalid, err)
	}
	if oldKey == newKey {
		return fmt.Errorf("%w: old and new keys are the same", ErrInvalid)
	}
	if now.IsZero() {
		return fmt.Errorf("%w: zero time", ErrInvalid)
	}
	if newTextHash != "" && !hexOK(newTextHash) {
		return fmt.Errorf("%w: new text hash is not a sha256", ErrInvalid)
	}
	return nil
}

func sameTransferredReading(a, b Reading) bool {
	return a.Model == b.Model && a.At.Equal(b.At) && a.Prompt == b.Prompt && maps.Equal(a.Slots, b.Slots)
}

func rekeyLocked(dir string, oldKey, newKey posting.Key, newTextHash string, now time.Time, resume bool) (bool, error) {
	path := filepath.Join(dir, fileName)
	if _, err := os.Lstat(path); errors.Is(err, os.ErrNotExist) {
		return false, nil
	} else if err != nil {
		return false, fmt.Errorf("manualtriage: stat: %w", err)
	}
	f, _, err := atomicfile.OpenAppend(path, 0)
	if err != nil {
		return false, fmt.Errorf("manualtriage: open: %w", err)
	}
	defer func() { _ = f.Close() }()
	if st, err := f.Stat(); err != nil {
		return false, fmt.Errorf("manualtriage: stat: %w", err)
	} else if st.Size() > MaxFileBytes {
		return false, fmt.Errorf("%w: %d bytes, over %d", ErrCorrupt, st.Size(), MaxFileBytes)
	}
	r, err := replay(f)
	if err != nil {
		return false, err
	}
	oldRd, hasOld := r.m[oldKey]
	if !hasOld {
		return false, nil
	}
	newRd, hasNew := r.m[newKey]
	if hasNew {
		if !resume || !sameTransferredReading(oldRd, newRd) {
			return false, ErrExists
		}
	}

	var buf bytes.Buffer
	appendEv := func(e event) error {
		if err := validate(e); err != nil {
			return err
		}
		line, err := json.Marshal(e)
		if err != nil {
			return fmt.Errorf("manualtriage: marshal: %w", err)
		}
		line = append(line, '\n')
		if len(line) > maxLineBytes {
			return fmt.Errorf("%w: line is over %d bytes", ErrInvalid, maxLineBytes)
		}
		buf.Write(line)
		return nil
	}
	if !hasNew {
		moved := oldRd
		moved.Key = newKey
		if newTextHash != "" {
			moved.Text = newTextHash
		}
		if err := appendEv(setEvent(moved)); err != nil {
			return false, err
		}
	}
	if err := appendEv(event{V: Version, At: now.UTC(), Key: oldKey, Op: opClear}); err != nil {
		return false, err
	}
	payload := buf.Bytes()

	good := r.good
	if good+int64(len(payload)) > MaxFileBytes {
		if err := f.Close(); err != nil {
			return false, fmt.Errorf("manualtriage: close: %w", err)
		}
		size, err := compact(path, r.m)
		if err != nil {
			return false, err
		}
		afterCompact(path)
		nf, err := reopenCompacted(path)
		if err != nil {
			return false, fmt.Errorf("manualtriage: reopen after compaction: %w", err)
		}
		f = nf
		good = size
		if good+int64(len(payload)) > MaxFileBytes {
			return false, ErrFull
		}
	} else if r.torn {
		if err := f.Truncate(good); err != nil {
			return false, fmt.Errorf("manualtriage: truncate torn tail: %w", err)
		}
	}
	if _, err := f.WriteAt(payload, good); err != nil {
		return false, cutBack(f, good, fmt.Errorf("manualtriage: write: %w", err))
	}
	if err := atomicfile.Sync(f); err != nil {
		return false, cutBack(f, good, fmt.Errorf("manualtriage: fsync: %w", err))
	}
	return true, nil
}
