package eval

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/bharathvbcr/Vani/internal/atomicfile"
	"github.com/bharathvbcr/Vani/internal/posting"
)

var (
	// ErrExists means the destination posting key already has a label in this store.
	ErrExists = errors.New("eval: destination key already has a label")
	// ErrTolerated means the source posting key appears on a line this version
	// cannot parse (for example a future schema version) and cannot be safely moved.
	ErrTolerated = errors.New("eval: source key has unreadable lines")
)

// ExclusiveLock holds the exclusive labels.lock so a cross-store coordinator
// can check for collisions and rekey labels in a fixed lock order.
type ExclusiveLock struct {
	s      *Store
	unlock func()
}

// LockExclusiveAt acquires the exclusive labels lock for labelDir without
// creating labelDir or labels.jsonl if labels.jsonl does not exist.
// If labels.jsonl does not exist, it returns (nil, nil).
func LockExclusiveAt(labelDir string) (*ExclusiveLock, error) {
	if labelDir == "" {
		return nil, errors.New("eval: label directory is required")
	}
	s := &Store{labelDir: labelDir}
	if _, err := os.Lstat(s.labelsPath()); errors.Is(err, os.ErrNotExist) {
		return nil, nil
	} else if err != nil {
		return nil, fmt.Errorf("eval: stat labels: %w", err)
	}
	unlock, err := s.lockLabels()
	if err != nil {
		return nil, err
	}
	return &ExclusiveLock{s: s, unlock: unlock}, nil
}

// LockExclusive acquires the exclusive labels lock on s. If labels.jsonl does
// not exist, it returns (nil, nil).
func (s *Store) LockExclusive() (*ExclusiveLock, error) {
	if s == nil {
		return nil, errors.New("eval: no label store")
	}
	if _, err := os.Lstat(s.labelsPath()); errors.Is(err, os.ErrNotExist) {
		return nil, nil
	} else if err != nil {
		return nil, fmt.Errorf("eval: stat labels: %w", err)
	}
	unlock, err := s.lockLabels()
	if err != nil {
		return nil, err
	}
	return &ExclusiveLock{s: s, unlock: unlock}, nil
}

// Labels reads all labels while holding the exclusive lock.
func (l *ExclusiveLock) Labels() (map[posting.Key]Entry, int, error) {
	if l == nil {
		return map[posting.Key]Entry{}, 0, nil
	}
	return l.s.Labels()
}

// Rekey moves all valid label lines for oldKey to newKey in labels.jsonl while
// holding the exclusive lock. All other lines are preserved byte-for-byte.
// Returns moved=false, nil when oldKey has no label. Refuses with ErrExists if
// newKey already has a label, and with ErrTolerated if any unparseable line
// names oldKey.
func (l *ExclusiveLock) Rekey(oldKey, newKey posting.Key) (bool, error) {
	if oldKey == "" || newKey == "" || oldKey == newKey {
		return false, errors.New("eval: invalid rekey keys")
	}
	if l == nil {
		return false, nil
	}
	return l.s.rekeyLocked(oldKey, newKey)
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

// Rekey moves oldKey's labels to newKey under the store's exclusive lock.
func (s *Store) Rekey(oldKey, newKey posting.Key) (bool, error) {
	if s == nil {
		return false, errors.New("eval: no label store")
	}
	if oldKey == "" || newKey == "" || oldKey == newKey {
		return false, errors.New("eval: invalid rekey keys")
	}
	lk, err := s.LockExclusive()
	if err != nil {
		return false, err
	}
	if lk == nil {
		return false, nil
	}
	moved, err := lk.Rekey(oldKey, newKey)
	_ = lk.Close()
	if err == nil && moved && s.AfterWrite != nil {
		s.AfterWrite()
	}
	return moved, err
}

func (s *Store) rekeyLocked(oldKey, newKey posting.Key) (bool, error) {
	path := s.labelsPath()
	raw, err := atomicfile.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("eval: read labels: %w", err)
	}

	var out bytes.Buffer
	out.Grow(len(raw))
	r := bufio.NewReader(bytes.NewReader(raw))
	moved := 0
	hasNew := false
	for {
		line, err := r.ReadBytes('\n')
		if len(line) == 0 {
			if errors.Is(err, io.EOF) {
				break
			}
			return false, fmt.Errorf("eval: read labels: %w", err)
		}
		trimmed := strings.TrimSpace(string(line))
		if trimmed == "" {
			out.Write(line)
			if errors.Is(err, io.EOF) {
				break
			}
			continue
		}
		var e Entry
		valid := len(line) <= maxLabelLine && json.Unmarshal([]byte(trimmed), &e) == nil && e.V == SchemaVersion && e.Validate() == nil
		if !valid {
			// Check whether an unreadable/future-schema line names oldKey or newKey.
			var probe struct {
				Key posting.Key `json:"key"`
			}
			if json.Unmarshal([]byte(trimmed), &probe) == nil {
				if probe.Key == oldKey {
					return false, ErrTolerated
				}
				if probe.Key == newKey {
					hasNew = true
				}
			}
			out.Write(line)
		} else {
			if e.Key == newKey {
				hasNew = true
			}
			if e.Key == oldKey {
				e.Key = newKey
				b, merr := json.Marshal(e)
				if merr != nil {
					return false, fmt.Errorf("eval: marshal label: %w", merr)
				}
				out.Write(b)
				out.WriteByte('\n')
				moved++
			} else {
				out.Write(line)
			}
		}
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return false, fmt.Errorf("eval: read labels: %w", err)
		}
	}
	if moved == 0 {
		return false, nil
	}
	if hasNew {
		return false, ErrExists
	}
	if err := atomicfile.Write(path, out.Bytes()); err != nil {
		return false, fmt.Errorf("eval: write labels: %w", err)
	}
	return true, nil
}
