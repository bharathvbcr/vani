package main

import (
	"cmp"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/bharathvbcr/Vani/internal/atomicfile"
)

// The run history keeps every finished run, not only the last. When a run's
// record is finalised (outcome other than "running") saveRunRecord also writes
// it, byte for byte what last.json holds, to
// <state dir>/runs/history/<id>.json, then prunes the directory to the newest
// maxRunHistory records and maxRunHistoryBytes. last.json stays the one record
// `vani status --json` and the Mac app read; the history is only for looking
// back (`vani runs`). A record that never ended (the process died) is last.json
// until the next run starts, which first keeps it in the history as
// "interrupted" (archiveInterruptedRun) before replacing it.
//
// The directory also holds log files. runs/history/<id>.log is the per-run log
// of a daemon or shell run that named no VANI_RUN_LOG; pruning a record removes
// that sibling and no other log. manual-<id>.log files are the app's rotated
// runs/manual.log (macos RunLogs). This file lists only *.json names that match
// runID, so a manual log is never a record and is never removed.

const (
	runHistoryDir = "history"
	// maxRunHistory is how many finished runs are kept: a month of daily runs.
	maxRunHistory = 30
	// maxRunHistoryBytes bounds the records together. The worst-case record is
	// under maxRunRecord/2 (TestWorstCaseRunRecordIsReadable) and a usual one
	// is some tens of KB, so the count is the bound that usually binds; this
	// one keeps a pathological run from filling the disk.
	maxRunHistoryBytes = 4 << 20
	// maxRunHistoryScan bounds the records one `vani runs list` reads. Pruning
	// keeps the directory far under it; a directory past it (records copied in
	// by hand) is listed to this many, newest first, and says how many it left.
	maxRunHistoryScan = 200
)

// runIDLayout is a run's start in UTC to the millisecond, fixed width so ids
// sort in time order, with no colon so an id is a safe file name and CLI
// argument.
const runIDLayout = "20060102T150405.000Z"

// runIDPattern is the only shape of id the history reads or writes, so an id
// from the command line can never name a path outside the directory.
var runIDPattern = regexp.MustCompile(`^[0-9]{8}T[0-9]{6}\.[0-9]{3}Z-[0-9]{1,10}$`)

// runID names a run: its start and the pid that made it.
func runID(r runRecord) string {
	return r.StartedAt.UTC().Format(runIDLayout) + "-" + strconv.Itoa(r.PID)
}

func validRunID(id string) bool { return runIDPattern.MatchString(id) }

func runHistoryPath(stateDir, id string) string {
	return filepath.Join(stateDir, runRecordDir, runHistoryDir, id+".json")
}

// writeRunHistory writes a finished run's record to the history, atomically,
// then prunes. Writing the same run twice replaces its file, so a retry is safe.
func writeRunHistory(stateDir string, r runRecord) error {
	if stateDir == "" {
		return errNoStateDir
	}
	if r.Outcome == outcomeRunning {
		return errors.New("a run that has not ended is not history")
	}
	raw, err := marshalRunRecord(r)
	if err != nil {
		return err
	}
	if err := atomicfile.Write(runHistoryPath(stateDir, runID(r)), raw); err != nil {
		return err
	}
	_, err = pruneRunHistory(stateDir, maxRunHistory, maxRunHistoryBytes)
	return err
}

// writeFinishedHistory is writeRunHistory for the flush below. A test counts
// the calls. Production stays at two: one try, and one retry if that fails.
var writeFinishedHistory = writeRunHistory

// historyFileKept reports whether path is the history record itself.
// Lstat does not follow a symlink leaf, and anything that is not a regular
// file (a link, a directory, a device) is not a keep.
func historyFileKept(path string) bool {
	info, err := os.Lstat(path)
	if err != nil {
		return false
	}
	return info.Mode().IsRegular()
}

// flushFinishedLast copies a finished last.json into the history when that
// file is not already a regular record, so the caller can replace last.json
// without dropping the only copy. No record and a running record need nothing.
// An unreadable last.json is not invented: the caller writes as it does today.
// The leaf is classified with Lstat before any open. A missing file is no
// record. A symlink, FIFO, directory, socket or device is not opened, and a
// symlink is not followed, so the caller writes the new record. An empty
// state dir is left to that write, which refuses it. writeRunHistory is
// tried, and on failure tried once more, then stopped. A prune error after
// the file is present does not block; a file that is still not regular does.
func flushFinishedLast(stateDir string) error {
	if stateDir == "" {
		return nil
	}
	// os.Open would follow a symlink and block on a FIFO, so a leaf that is
	// not shown to be a regular file is left for the caller to replace.
	info, err := os.Lstat(runRecordPath(stateDir))
	if err != nil || !info.Mode().IsRegular() {
		return nil
	}
	prev, err := readRunRecord(stateDir)
	if err != nil || prev == nil || prev.Outcome == outcomeRunning {
		return nil
	}
	path := runHistoryPath(stateDir, runID(*prev))
	if historyFileKept(path) {
		return nil
	}
	werr := writeFinishedHistory(stateDir, *prev)
	if werr != nil {
		werr = writeFinishedHistory(stateDir, *prev)
	}
	if historyFileKept(path) {
		return nil
	}
	if werr == nil {
		return fmt.Errorf("run history %s is not a regular file", filepath.Base(path))
	}
	return werr
}

// archiveInterruptedRun keeps, in the history as "interrupted", the run that
// last.json says is still going when it is not: it is called by a run that has
// just taken the ledger (dailyJob), before that run replaces last.json, so the
// record of a run whose process died is not lost with it.
//
// Holding the ledger is the proof that no other run is live: every run holds
// it from before its record is first written until after its last write, so a
// `running` record seen here belongs to a process that is gone, or to an
// earlier run of this same process that never wrote its end. That is why the
// record's pid is not asked whether it lives: a pid is reused (after a reboot
// above all), and a live reader of it would hide the run for good. The one
// check kept is the daemon's: if daemon.json names this vani process and it
// is the record's pid, the record is left alone. A pid that merely exists, or
// whose executable is not this binary, is not that daemon.
//
// It returns the record it archived, or nil when it archived nothing: no
// record, a finished one (already in the history), a live daemon's, or one the
// history holds already (an earlier archive that was not followed by the new
// run's first write; the file is never replaced, so the first archive stands).
// An unreadable last.json is an error and nothing is archived: its replacement
// is the caller's to report.
func archiveInterruptedRun(stateDir string) (*runRecord, error) {
	r, err := readRunRecord(stateDir)
	if err != nil {
		return nil, fmt.Errorf("read the previous run's record: %w", err)
	}
	if r == nil || r.Outcome != outcomeRunning {
		return nil, nil
	}
	if r.PID != os.Getpid() {
		if d, derr := liveDaemon(stateDir); derr == nil && d.PID == r.PID {
			return nil, nil
		}
	}
	if _, err := os.Lstat(runHistoryPath(stateDir, runID(*r))); err == nil {
		return nil, nil
	} else if !errors.Is(err, fs.ErrNotExist) {
		return nil, fmt.Errorf("check the run history: %w", err)
	}
	r.Outcome = outcomeInterrupted
	// The next beginLive overwrites the snapshot. Copy its totals first, and
	// only when they are this run's. A snapshot from before listing is not a
	// report of zero boards. A report already on the record is left as it is.
	if r.Boards == nil {
		if rep := boardsFromProgress(stateDir, *r, now()); rep != nil {
			r.Boards = rep
		}
	}
	if err := writeRunHistory(stateDir, *r); err != nil {
		return nil, fmt.Errorf("keep the interrupted run in the history: %w", err)
	}
	return r, nil
}

// historyFile is one record file of the history, as the directory shows it.
type historyFile struct {
	ID   string
	Size int64
	// Regular is false for a link, directory or device wearing a record's name;
	// it is never read, only listed (as a problem) or pruned.
	Regular bool
}

// listRunHistory returns the history's record files newest first. limit > 0
// keeps the newest limit of them and says how many further names it left out;
// 0 returns every one (pruning needs them all). A missing directory is no
// history, not an error.
func listRunHistory(stateDir string, limit int) (files []historyFile, more int, err error) {
	entries, err := os.ReadDir(filepath.Join(stateDir, runRecordDir, runHistoryDir))
	if errors.Is(err, fs.ErrNotExist) {
		return nil, 0, nil
	}
	if err != nil {
		return nil, 0, err
	}
	for _, en := range entries {
		id, ok := strings.CutSuffix(en.Name(), ".json")
		if !ok || !validRunID(id) {
			continue // not ours: the app's logs, a temp file, a note
		}
		f := historyFile{ID: id}
		if info, ierr := en.Info(); ierr == nil && info.Mode().IsRegular() {
			f.Regular, f.Size = true, info.Size()
		}
		files = append(files, f)
	}
	slices.SortFunc(files, func(a, b historyFile) int { return compareIDNewer(a.ID, b.ID) })
	if limit > 0 && len(files) > limit {
		more = len(files) - limit
		files = files[:limit]
	}
	return files, more, nil
}

// compareIDNewer orders ids by start time, then pid, newest first.
func compareIDNewer(a, b string) int {
	ta, pa, _ := strings.Cut(a, "-")
	tb, pb, _ := strings.Cut(b, "-")
	if c := cmp.Compare(tb, ta); c != 0 {
		return c
	}
	na, _ := strconv.Atoi(pa)
	nb, _ := strconv.Atoi(pb)
	return cmp.Compare(nb, na)
}

// idNewer orders ids by start time, then pid, newest first.
func idNewer(a, b string) bool {
	return compareIDNewer(a, b) < 0
}

// pruneRunHistory keeps the newest keep record files whose sizes together stay
// within maxBytes, and removes the rest. The newest is always kept, however
// large: the run that just finished is the one a reader came for. A file
// already gone (another process pruned it) is not an error. It returns how
// many it removed and the first real failure, having tried the rest.
func pruneRunHistory(stateDir string, keep int, maxBytes int64) (removed int, err error) {
	files, _, err := listRunHistory(stateDir, 0)
	if err != nil {
		return 0, err
	}
	var total int64
	for i, f := range files {
		total += f.Size
		if i < keep && (i == 0 || total <= maxBytes) {
			continue
		}
		total -= f.Size // it goes: it does not count against the ones after it
		switch rerr := os.Remove(runHistoryPath(stateDir, f.ID)); {
		case rerr == nil:
			removed++
			// The per-run log shares the record's id. A manual-<id>.log does not.
			if lerr := os.Remove(filepath.Join(stateDir, runRecordDir, runHistoryDir, f.ID+".log")); lerr != nil && !errors.Is(lerr, fs.ErrNotExist) && err == nil {
				err = fmt.Errorf("prune run log: %w", lerr)
			}
		case errors.Is(rerr, fs.ErrNotExist):
		case err == nil:
			err = fmt.Errorf("prune run history: %w", rerr)
		}
	}
	return removed, err
}
