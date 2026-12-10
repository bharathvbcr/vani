// Package worktransfer coordinates crash-safe migration of owner work from a
// digested job-board duplicate posting to its survivor across all five
// owner-work stores:
//
//  1. marks (marks.jsonl and stages.jsonl)
//  2. manualtriage (retriage/readings.jsonl)
//  3. eval labels (<state>/eval/labels and optional external --labels dirs)
//  4. resumestore (resumes/<hash>/)
//  5. letterstore (letters/<hash>/)
//
// Modeled on internal/rekey, it acquires per-store exclusive locks in the fixed
// order above (avoiding deadlocks with concurrent writes from the Mac app or
// browser extension), refuses any transfer where the survivor already holds
// conflicting work in a store where the copy holds work, writes a durable
// pending transfer journal before mutating any store, executes idempotent
// per-store transfers, and marks the journal done before the caller appends the
// ledger Duplicate event.
package worktransfer

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"time"

	"github.com/bharathvbcr/Vani/internal/atomicfile"
	"github.com/bharathvbcr/Vani/internal/eval"
	"github.com/bharathvbcr/Vani/internal/letterstore"
	"github.com/bharathvbcr/Vani/internal/manualtriage"
	"github.com/bharathvbcr/Vani/internal/marks"
	"github.com/bharathvbcr/Vani/internal/posting"
	"github.com/bharathvbcr/Vani/internal/resumestore"
)

const (
	// JournalName is the durable transfer journal file in stateDir.
	JournalName    = "near-dup-transfer.json"
	journalVersion = 1

	// Store names in their fixed canonical lock and execution order.
	StoreMarks          = "marks"
	StoreManualTriage   = "manualtriage"
	StoreLabels         = "labels"
	StoreExternalLabels = "external_labels"
	StoreResumes        = "resumes"
	StoreLetters        = "letters"
)

// StoreError identifies which store (or "transfer journal") failed so callers
// can report the store name in WorkedOnUnread without leaking posting keys.
type StoreError struct {
	Store string
	Err   error
}

func (e *StoreError) Error() string {
	return fmt.Sprintf("worktransfer: %s: %v", e.Store, e.Err)
}

func (e *StoreError) Unwrap() error { return e.Err }

// StoreOf returns the store name from a *StoreError in err's chain, or "".
func StoreOf(err error) string {
	var se *StoreError
	if errors.As(err, &se) {
		return se.Store
	}
	return ""
}

// Journal is the durable record written before cross-store mutations begin and
// updated to "done" once every store move completes.
type Journal struct {
	V                 int         `json:"v"`
	State             string      `json:"state"` // "pending" or "done"
	At                time.Time   `json:"at"`
	Copy              posting.Key `json:"copy"`
	Survivor          posting.Key `json:"survivor"`
	SurvivorTextHash  string      `json:"survivor_text_hash,omitempty"`
	Stores            []string    `json:"stores"`
	ExternalLabelDirs []string    `json:"external_label_dirs,omitempty"`
}

// Request describes a candidate cross-store transfer from Copy to Survivor.
type Request struct {
	Copy             posting.Key
	Survivor         posting.Key
	SurvivorTextHash string // manualtriage.TextSHA256(survivor.Posting)
	Marks            bool
	ManualTriage     bool
	Labels           bool
	ExternalDirs     []string
	Resumes          bool
	Letters          bool
}

// Result describes the outcome of Coordinator.Transfer.
type Result struct {
	Transferred bool
	Collision   bool
	Blocked     bool
	Stores      []string
}

// Coordinator executes and recovers cross-store owner-work transfers under
// StateDir.
type Coordinator struct {
	StateDir              string
	RewriteExternalLabels bool
	Now                   func() time.Time
	// crash is a test seam called at each step ("journal", StoreMarks, ...).
	crash func(step string) error
}

func (c *Coordinator) now() time.Time {
	if c.Now != nil {
		return c.Now().UTC()
	}
	return time.Now().UTC()
}

func (c *Coordinator) journalPath() string {
	return filepath.Join(c.StateDir, JournalName)
}

func (c *Coordinator) hitCrash(step string) error {
	if c.crash != nil {
		return c.crash(step)
	}
	return nil
}

// Recover finishes any pending transfer recorded in the journal by a previous
// crashed run. Returns (true, nil) if a pending transfer was resumed and
// completed, (false, nil) if there was no pending transfer, or a *StoreError
// if the journal is corrupt or a store could not be recovered.
func (c *Coordinator) Recover(ctx context.Context) (bool, error) {
	j, err := c.readJournal()
	if err != nil {
		return false, err
	}
	if j == nil || j.State == "done" {
		return false, nil
	}
	if err := ctx.Err(); err != nil {
		return false, err
	}
	req := Request{
		Copy:             j.Copy,
		Survivor:         j.Survivor,
		SurvivorTextHash: j.SurvivorTextHash,
		Marks:            slices.Contains(j.Stores, StoreMarks),
		ManualTriage:     slices.Contains(j.Stores, StoreManualTriage),
		Labels:           slices.Contains(j.Stores, StoreLabels),
		ExternalDirs:     j.ExternalLabelDirs,
		Resumes:          slices.Contains(j.Stores, StoreResumes),
		Letters:          slices.Contains(j.Stores, StoreLetters),
	}
	locks, err := c.acquireLocks(ctx, req)
	if err != nil {
		return false, err
	}
	defer locks.closeAll()

	if err := c.executeStores(ctx, locks, j.Stores, j.Copy, j.Survivor, j.SurvivorTextHash, true); err != nil {
		return false, err
	}
	j.State = "done"
	if err := c.writeJournal(j); err != nil {
		return false, err
	}
	return true, nil
}

// Transfer migrates owner work from req.Copy to req.Survivor across all
// requested stores. It acquires per-store exclusive locks in fixed canonical
// order, checks for collisions across all locked stores before mutating
// anything, records a durable pending journal, executes the moves, and marks
// the journal done.
func (c *Coordinator) Transfer(ctx context.Context, req Request) (Result, error) {
	if err := ctx.Err(); err != nil {
		return Result{}, err
	}
	if len(req.ExternalDirs) > 0 && !c.RewriteExternalLabels {
		return Result{Blocked: true}, nil
	}
	if !req.Marks && !req.ManualTriage && !req.Labels && len(req.ExternalDirs) == 0 && !req.Resumes && !req.Letters {
		return Result{}, nil
	}
	// Normalize and sort external dirs for deterministic lock order.
	var extDirs []string
	if len(req.ExternalDirs) > 0 {
		extDirs = slices.Clone(req.ExternalDirs)
		for i, d := range extDirs {
			extDirs[i] = filepath.Clean(d)
		}
		slices.Sort(extDirs)
		extDirs = slices.Compact(extDirs)
		req.ExternalDirs = extDirs
	}

	locks, err := c.acquireLocks(ctx, req)
	if err != nil {
		return Result{}, err
	}
	defer locks.closeAll()

	// Re-check under the held exclusive locks which stores actually hold work
	// on Copy and whether Survivor has conflicting work in any of them.
	var active []string
	var activeExtDirs []string

	if req.Marks && locks.marks != nil {
		m, err := locks.marks.Read()
		if err != nil {
			return Result{}, &StoreError{Store: StoreMarks, Err: err}
		}
		if _, hasCopy := m[req.Copy]; hasCopy {
			if _, hasSurv := m[req.Survivor]; hasSurv {
				return Result{Collision: true}, nil
			}
			active = append(active, StoreMarks)
		}
	}
	if req.ManualTriage && locks.triage != nil {
		m, err := locks.triage.Read()
		if err != nil {
			return Result{}, &StoreError{Store: StoreManualTriage, Err: err}
		}
		if _, hasCopy := m[req.Copy]; hasCopy {
			if _, hasSurv := m[req.Survivor]; hasSurv {
				return Result{Collision: true}, nil
			}
			active = append(active, StoreManualTriage)
		}
	}
	if req.Labels && locks.labels != nil {
		m, _, err := locks.labels.Labels()
		if err != nil {
			return Result{}, &StoreError{Store: StoreLabels, Err: err}
		}
		if _, hasCopy := m[req.Copy]; hasCopy {
			if _, hasSurv := m[req.Survivor]; hasSurv {
				return Result{Collision: true}, nil
			}
			active = append(active, StoreLabels)
		}
	}
	for _, el := range locks.extLabels {
		if el.lk == nil {
			continue
		}
		m, _, err := el.lk.Labels()
		if err != nil {
			return Result{}, &StoreError{Store: StoreExternalLabels, Err: err}
		}
		if _, hasCopy := m[req.Copy]; hasCopy {
			if _, hasSurv := m[req.Survivor]; hasSurv {
				return Result{Collision: true}, nil
			}
			activeExtDirs = append(activeExtDirs, el.dir)
		}
	}
	if len(activeExtDirs) > 0 {
		active = append(active, StoreExternalLabels)
	}
	if req.Resumes && locks.resumes != nil {
		hasCopy, err := locks.resumes.Exists(string(req.Copy))
		if err != nil {
			return Result{}, &StoreError{Store: StoreResumes, Err: err}
		}
		if hasCopy {
			hasSurv, err := locks.resumes.Exists(string(req.Survivor))
			if err != nil {
				return Result{}, &StoreError{Store: StoreResumes, Err: err}
			}
			if hasSurv {
				return Result{Collision: true}, nil
			}
			active = append(active, StoreResumes)
		}
	}
	if req.Letters && locks.letters != nil {
		hasCopy, err := locks.letters.Exists(string(req.Copy))
		if err != nil {
			return Result{}, &StoreError{Store: StoreLetters, Err: err}
		}
		if hasCopy {
			hasSurv, err := locks.letters.Exists(string(req.Survivor))
			if err != nil {
				return Result{}, &StoreError{Store: StoreLetters, Err: err}
			}
			if hasSurv {
				return Result{Collision: true}, nil
			}
			active = append(active, StoreLetters)
		}
	}

	if len(active) == 0 {
		return Result{}, nil
	}

	j := &Journal{
		V:                 journalVersion,
		State:             "pending",
		At:                c.now(),
		Copy:              req.Copy,
		Survivor:          req.Survivor,
		SurvivorTextHash:  req.SurvivorTextHash,
		Stores:            active,
		ExternalLabelDirs: activeExtDirs,
	}
	if err := c.writeJournal(j); err != nil {
		return Result{}, err
	}
	if err := c.hitCrash("journal"); err != nil {
		return Result{}, err
	}
	if err := c.executeStores(ctx, locks, active, req.Copy, req.Survivor, req.SurvivorTextHash, false); err != nil {
		return Result{}, err
	}
	j.State = "done"
	if err := c.writeJournal(j); err != nil {
		return Result{}, err
	}
	return Result{Transferred: true, Stores: active}, nil
}

type extLock struct {
	dir string
	lk  *eval.ExclusiveLock
}

type storeLocks struct {
	marks     *marks.ExclusiveLock
	triage    *manualtriage.ExclusiveLock
	labels    *eval.ExclusiveLock
	extLabels []extLock
	resumes   *resumestore.ExclusiveLock
	letters   *letterstore.ExclusiveLock
}

// closeAll releases locks in reverse acquisition order.
func (s *storeLocks) closeAll() {
	if s.letters != nil {
		_ = s.letters.Close()
	}
	if s.resumes != nil {
		_ = s.resumes.Close()
	}
	for i := len(s.extLabels) - 1; i >= 0; i-- {
		if s.extLabels[i].lk != nil {
			_ = s.extLabels[i].lk.Close()
		}
	}
	if s.labels != nil {
		_ = s.labels.Close()
	}
	if s.triage != nil {
		_ = s.triage.Close()
	}
	if s.marks != nil {
		_ = s.marks.Close()
	}
}

// acquireLocks acquires per-store exclusive locks in fixed canonical order:
// marks -> manualtriage -> labels -> external_labels (sorted) -> resumes -> letters.
func (c *Coordinator) acquireLocks(ctx context.Context, req Request) (*storeLocks, error) {
	sl := &storeLocks{}
	ok := false
	defer func() {
		if !ok {
			sl.closeAll()
		}
	}()

	if req.Marks {
		lk, err := marks.LockExclusive(marks.Dir(c.StateDir))
		if err != nil {
			return nil, &StoreError{Store: StoreMarks, Err: err}
		}
		sl.marks = lk
	}
	if req.ManualTriage {
		lk, err := manualtriage.LockExclusive(manualtriage.Dir(c.StateDir))
		if err != nil {
			return nil, &StoreError{Store: StoreManualTriage, Err: err}
		}
		sl.triage = lk
	}
	if req.Labels {
		lk, err := eval.LockExclusiveAt(filepath.Join(c.StateDir, "eval", "labels"))
		if err != nil {
			return nil, &StoreError{Store: StoreLabels, Err: err}
		}
		sl.labels = lk
	}
	if len(req.ExternalDirs) > 0 {
		dirs := slices.Clone(req.ExternalDirs)
		slices.Sort(dirs)
		dirs = slices.Compact(dirs)
		for _, dir := range dirs {
			lk, err := eval.LockExclusiveAt(dir)
			if err != nil {
				return nil, &StoreError{Store: StoreExternalLabels, Err: err}
			}
			sl.extLabels = append(sl.extLabels, extLock{dir: dir, lk: lk})
		}
	}
	if req.Resumes {
		rs, err := resumestore.Open(c.StateDir)
		if err != nil {
			return nil, &StoreError{Store: StoreResumes, Err: err}
		}
		lk, err := rs.LockExclusive(ctx)
		if err != nil {
			return nil, &StoreError{Store: StoreResumes, Err: err}
		}
		sl.resumes = lk
	}
	if req.Letters {
		ls, err := letterstore.Open(c.StateDir)
		if err != nil {
			return nil, &StoreError{Store: StoreLetters, Err: err}
		}
		lk, err := ls.LockExclusive(ctx)
		if err != nil {
			return nil, &StoreError{Store: StoreLetters, Err: err}
		}
		sl.letters = lk
	}
	ok = true
	return sl, nil
}

func (c *Coordinator) executeStores(ctx context.Context, locks *storeLocks, stores []string, copyKey, survKey posting.Key, survTextHash string, resume bool) error {
	now := c.now()
	for _, st := range stores {
		switch st {
		case StoreMarks:
			if locks.marks != nil {
				if _, err := locks.marks.Rekey(copyKey, survKey, now, resume); err != nil {
					return &StoreError{Store: StoreMarks, Err: err}
				}
			}
		case StoreManualTriage:
			if locks.triage != nil {
				if _, err := locks.triage.Rekey(copyKey, survKey, survTextHash, now, resume); err != nil {
					return &StoreError{Store: StoreManualTriage, Err: err}
				}
			}
		case StoreLabels:
			if locks.labels != nil {
				if _, err := locks.labels.Rekey(copyKey, survKey); err != nil {
					return &StoreError{Store: StoreLabels, Err: err}
				}
			}
		case StoreExternalLabels:
			for _, el := range locks.extLabels {
				if el.lk != nil {
					if _, err := el.lk.Rekey(copyKey, survKey); err != nil {
						return &StoreError{Store: StoreExternalLabels, Err: err}
					}
				}
			}
		case StoreResumes:
			if locks.resumes != nil {
				if err := locks.resumes.Rekey(ctx, string(copyKey), string(survKey)); err != nil && !errors.Is(err, resumestore.ErrNotFound) {
					return &StoreError{Store: StoreResumes, Err: err}
				}
			}
		case StoreLetters:
			if locks.letters != nil {
				if err := locks.letters.Rekey(ctx, string(copyKey), string(survKey)); err != nil && letterstore.CodeOf(err) != letterstore.CodeNotFound {
					return &StoreError{Store: StoreLetters, Err: err}
				}
			}
		default:
			return &StoreError{Store: "transfer journal", Err: fmt.Errorf("unknown store %q", st)}
		}
		if err := c.hitCrash(st); err != nil {
			return err
		}
	}
	return nil
}

func (c *Coordinator) readJournal() (*Journal, error) {
	path := c.journalPath()
	b, err := atomicfile.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, &StoreError{Store: "transfer journal", Err: err}
	}
	var j Journal
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&j); err != nil || j.V != journalVersion || (j.State != "pending" && j.State != "done") ||
		marks.CheckKey(j.Copy) != nil || marks.CheckKey(j.Survivor) != nil || j.Copy == j.Survivor {
		return nil, &StoreError{Store: "transfer journal", Err: errors.New("unreadable journal")}
	}
	return &j, nil
}

func (c *Coordinator) writeJournal(j *Journal) error {
	b, err := json.MarshalIndent(j, "", "  ")
	if err != nil {
		return &StoreError{Store: "transfer journal", Err: err}
	}
	if err := atomicfile.Write(c.journalPath(), append(b, '\n')); err != nil {
		return &StoreError{Store: "transfer journal", Err: err}
	}
	return nil
}
