package marks

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/bharathvbcr/Vani/internal/atomicfile"
	"github.com/bharathvbcr/Vani/internal/posting"
)

// ErrExists means the destination posting key already has a mark or note in the store.
var ErrExists = errors.New("marks: destination key already has an entry")

// ExclusiveLock holds the exclusive marks flock so a cross-store coordinator
// can check for collisions and rekey entries in a fixed lock order.
type ExclusiveLock struct {
	dir string
	h   *held
}

// LockExclusive acquires the exclusive marks lock without creating dir.
// If the store has never been written, it returns (nil, nil). If marks.jsonl
// exists without its lock file, it returns ErrCorrupt.
func LockExclusive(dir string) (*ExclusiveLock, error) {
	l, err := lock(dir, true, false)
	if err != nil {
		return nil, err
	}
	if l == nil {
		if _, serr := os.Lstat(filepath.Join(dir, fileName)); errors.Is(serr, os.ErrNotExist) {
			return nil, nil
		}
		if l, err = lock(dir, true, false); err != nil {
			return nil, err
		}
		if l == nil {
			return nil, fmt.Errorf("%w: %s exists without its lock file", ErrCorrupt, fileName)
		}
	}
	return &ExclusiveLock{dir: dir, h: l}, nil
}

// Read returns all entries (marks, notes, and stages) while holding the lock.
func (l *ExclusiveLock) Read() (map[posting.Key]Entry, error) {
	if l == nil {
		return map[posting.Key]Entry{}, nil
	}
	m, err := loadMarks(l.dir)
	if err != nil {
		return nil, err
	}
	log, err := readStageLog(l.dir)
	if err != nil {
		return nil, err
	}
	log.join(m)
	return m, nil
}

// Rekey moves oldKey's mark, note, and application stage history to newKey and
// clears oldKey at now. It returns moved=false, nil when oldKey has no entry.
// If newKey already has an entry, it returns ErrExists and writes nothing,
// unless resume is true and newKey already holds the identical entry (finishing
// an interrupted transfer).
func (l *ExclusiveLock) Rekey(oldKey, newKey posting.Key, now time.Time, resume bool) (bool, error) {
	if err := CheckKey(oldKey); err != nil {
		return false, err
	}
	if err := CheckKey(newKey); err != nil {
		return false, err
	}
	if oldKey == newKey {
		return false, fmt.Errorf("%w: old and new keys are the same", ErrInvalid)
	}
	if now.IsZero() {
		return false, fmt.Errorf("%w: zero time", ErrInvalid)
	}
	if l == nil {
		return false, nil
	}
	return rekeyLocked(l.dir, oldKey, newKey, now, resume)
}

// Close releases the exclusive lock.
func (l *ExclusiveLock) Close() error {
	if l == nil || l.h == nil {
		return nil
	}
	h := l.h
	l.h = nil
	h.Close()
	return nil
}

// Rekey moves oldKey's mark, note, and application stage history to newKey
// under the store's exclusive lock.
func Rekey(dir string, oldKey, newKey posting.Key, now time.Time) (bool, error) {
	if err := CheckKey(oldKey); err != nil {
		return false, err
	}
	if err := CheckKey(newKey); err != nil {
		return false, err
	}
	if oldKey == newKey {
		return false, fmt.Errorf("%w: old and new keys are the same", ErrInvalid)
	}
	if now.IsZero() {
		return false, fmt.Errorf("%w: zero time", ErrInvalid)
	}
	l, err := LockExclusive(dir)
	if err != nil {
		return false, err
	}
	if l == nil {
		return false, nil
	}
	defer l.Close()
	return l.Rekey(oldKey, newKey, now, false)
}

func sameTransferredEntry(a, b Entry) bool {
	return a.Mark == b.Mark &&
		a.MarkedAt.Equal(b.MarkedAt) &&
		a.ResumeVersion == b.ResumeVersion &&
		a.Note == b.Note &&
		a.NoteAt.Equal(b.NoteAt) &&
		a.Stage == b.Stage &&
		a.Furthest == b.Furthest
}

func rekeyLocked(dir string, oldKey, newKey posting.Key, now time.Time, resume bool) (bool, error) {
	path := filepath.Join(dir, fileName)
	if _, err := os.Lstat(path); errors.Is(err, os.ErrNotExist) {
		return false, nil
	} else if err != nil {
		return false, fmt.Errorf("marks: stat: %w", err)
	}
	f, _, err := atomicfile.OpenAppend(path, 0)
	if err != nil {
		return false, fmt.Errorf("marks: open: %w", err)
	}
	defer func() { _ = f.Close() }()
	if st, err := f.Stat(); err != nil {
		return false, fmt.Errorf("marks: stat: %w", err)
	} else if st.Size() > MaxFileBytes {
		return false, fmt.Errorf("%w: %d bytes, over %d", ErrCorrupt, st.Size(), MaxFileBytes)
	}
	r, err := replay(f)
	if err != nil {
		return false, err
	}
	oldEntry, hasOld := r.m[oldKey]
	if !hasOld {
		return false, nil
	}
	log, err := readStageLog(dir)
	if err != nil {
		return false, err
	}
	oldFull := log.stagesOf(oldEntry)
	newEntry, hasNew := r.m[newKey]
	if hasNew {
		newFull := log.stagesOf(newEntry)
		if !resume || !sameTransferredEntry(oldFull, newFull) {
			return false, ErrExists
		}
	}

	// Build stage lines for newKey first (if Applied with any stage history and
	// not already present on newKey). Stage lines are dormant until newKey has
	// Mark == Applied with matching MarkedAt in marks.jsonl.
	var stagePayload []byte
	if !hasNew && oldFull.Mark == Applied {
		if app := log.apps[appKeyOf(oldKey, oldFull.MarkedAt)]; app != nil {
			var sbuf bytes.Buffer
			putStage := func(st Stage, at time.Time) error {
				se := stageEvent{V: stageVersion, At: at.UTC(), Key: newKey, AppliedAt: oldFull.MarkedAt.UTC(), Stage: st}
				if err := validateStage(se); err != nil {
					return err
				}
				line, err := json.Marshal(se)
				if err != nil {
					return fmt.Errorf("marks: marshal stage: %w", err)
				}
				line = append(line, '\n')
				if len(line) > maxStageLineBytes {
					return fmt.Errorf("%w: stage line is over %d bytes", ErrInvalid, maxStageLineBytes)
				}
				sbuf.Write(line)
				return nil
			}
			if app.furthest != StageNone {
				if err := putStage(app.furthest, app.furthestAt); err != nil {
					return false, err
				}
			}
			if app.stage != app.furthest || !app.at.Equal(app.furthestAt) {
				if err := putStage(app.stage, app.at); err != nil {
					return false, err
				}
			}
			stagePayload = sbuf.Bytes()
		}
	}

	// Build marks.jsonl lines: copy to newKey (unless already copied on resume)
	// and clear oldKey, all in a single atomic WriteAt + Sync.
	var mbuf bytes.Buffer
	putMark := func(e event) error {
		if err := validate(e); err != nil {
			return err
		}
		line, err := json.Marshal(e)
		if err != nil {
			return fmt.Errorf("marks: marshal: %w", err)
		}
		line = append(line, '\n')
		if len(line) > maxLineBytes {
			return fmt.Errorf("%w: line is over %d bytes", ErrInvalid, maxLineBytes)
		}
		mbuf.Write(line)
		return nil
	}
	if !hasNew {
		if oldFull.Mark != None {
			mk := oldFull.Mark
			if err := putMark(event{V: Version, At: oldFull.MarkedAt.UTC(), Key: newKey, Mark: &mk, ResumeVersion: oldFull.ResumeVersion}); err != nil {
				return false, err
			}
		}
		if oldFull.Note != "" {
			nt := oldFull.Note
			if err := putMark(event{V: Version, At: oldFull.NoteAt.UTC(), Key: newKey, Note: &nt}); err != nil {
				return false, err
			}
		}
	}
	if oldFull.Mark != None {
		none := None
		if err := putMark(event{V: Version, At: now.UTC(), Key: oldKey, Mark: &none}); err != nil {
			return false, err
		}
	}
	if oldFull.Note != "" {
		empty := ""
		if err := putMark(event{V: Version, At: now.UTC(), Key: oldKey, Note: &empty}); err != nil {
			return false, err
		}
	}
	markPayload := mbuf.Bytes()

	// Write stages.jsonl first so newKey's stages are already durable before
	// marks.jsonl switches the entry from oldKey to newKey.
	if len(stagePayload) > 0 {
		// Pass a snapshot of m that includes newKey as Applied so compaction of
		// stages.jsonl (if triggered) retains newKey's application.
		mWithNew := make(map[posting.Key]Entry, len(r.m)+1)
		for k, v := range r.m {
			mWithNew[k] = v
		}
		ne := oldEntry
		ne.Key = newKey
		mWithNew[newKey] = ne
		if err := appendStage(dir, stagePayload, mWithNew); err != nil {
			return false, err
		}
	}

	good := r.good
	if needsCompaction(r, int64(len(markPayload))) {
		if err := f.Close(); err != nil {
			return false, fmt.Errorf("marks: close: %w", err)
		}
		if err := writeCompacted(path, r.m); err != nil {
			return false, err
		}
		afterCompact(path)
		nf, err := reopenCompacted(path)
		if err != nil {
			return false, fmt.Errorf("marks: reopen after compaction: %w", err)
		}
		f = nf
		st, err := f.Stat()
		if err != nil {
			return false, fmt.Errorf("marks: stat: %w", err)
		}
		good = st.Size()
	} else if r.torn {
		if err := f.Truncate(good); err != nil {
			return false, fmt.Errorf("marks: truncate torn tail: %w", err)
		}
	}
	if good+int64(len(markPayload)) > MaxFileBytes {
		return false, ErrFull
	}
	if _, err := f.WriteAt(markPayload, good); err != nil {
		return false, cutBack(f, good, fmt.Errorf("marks: write: %w", err))
	}
	if err := atomicfile.Sync(f); err != nil {
		return false, cutBack(f, good, fmt.Errorf("marks: fsync: %w", err))
	}
	return true, nil
}
