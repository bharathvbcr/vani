package ledger

import (
	"crypto/sha256"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"sync/atomic"

	"github.com/bharathvbcr/Vani/internal/atomicfile"
	"github.com/bharathvbcr/Vani/internal/fileid"
	"github.com/bharathvbcr/Vani/internal/posting"
)

// evFile is a reference-counted *os.File for events.jsonl. Concurrent Body and
// Hydrate calls and background checkpoint sampling pin the active evFile under
// Reader.mu.RLock and perform ReadAt outside the lock; refold and Close release
// the Reader's own reference so the descriptor closes once the last reader
// finishes.
type evFile struct {
	f    *os.File
	refs atomic.Int32
}

func newEvFile(f *os.File) *evFile {
	e := &evFile{f: f}
	e.refs.Store(1) // owned by Reader
	return e
}

// pin adds a reference. Caller must hold Reader.mu while e is r.ev (refs >= 1).
func (e *evFile) pin() *evFile {
	e.refs.Add(1)
	return e
}

// unpin releases a reference and closes the file when the last one is dropped.
func (e *evFile) unpin() error {
	if e.refs.Add(-1) == 0 {
		return e.f.Close()
	}
	return nil
}

// Reader is a lock-free fold of dir/events.jsonl that holds no description in
// memory and keeps its fold between reads, so a long-lived reader (vani jobs
// serve) pays only for the events appended since its last read, and a one-shot
// reader with a checkpoint (checkpoint.go) pays only for those appended since
// the checkpoint was written.
//
// It folds the way ReadSnapshotScoped always has: no lock is taken and nothing
// in the ledger directory is written; a torn last line is left out and read
// again once it is whole; mid-file corruption is ErrCorrupt. Descriptions are
// cut out of each line as it is folded (lean.go) and read back on demand by
// Body or Hydrate, verified against the fingerprint they were folded with.
//
// Advance keeps the fold current. The events file is append-only for every
// writer except two, and Advance detects both: a writer that rolls back a line
// after a failed write (File.Append truncates to its last good size, and may
// then append a different line where the old one was), and rekey, which
// renames a new file over the old. A file that was replaced, shrank, or no
// longer holds the last line this Reader folded, byte for byte, is folded
// again from the start. An in-place edit of earlier lines that leaves the last
// one intact is outside that contract and is not detected by Advance (the
// checkpoint loader samples more lines; see checkpoint.go).
//
// A Reader is safe for concurrent use.
type Reader struct {
	// advMu serializes Advance calls so stat/mismatch/refold disk I/O runs
	// outside mu without two concurrent Advances racing.
	// Lock order: advMu -> mu -> ckptMu. ckptWriteMu is never acquired while
	// holding any of those locks.
	advMu sync.Mutex

	mu   sync.RWMutex
	path string
	opts ReaderOptions
	ev   *evFile
	id   FileID
	recs map[posting.Key]*slot
	lean *leanState
	// good is the end of the last intact line folded; last is that line's start
	// and lastSum its SHA-256, which Advance checks before reading on.
	good, last int64
	lastSum    [32]byte
	torn       bool
	stale      bool     // a failed fold left the state unknown: Advance folds again
	cache      []Record // sorted records, nil until asked for after a change
	info       ReaderInfo
	closed     bool

	// inFlight tracks active Advance, Body, Hydrate, and SaveCheckpoint calls
	// so Close waits for every pinned file handle to be released before
	// closing the underlying descriptor.
	inFlight sync.WaitGroup

	// Background checkpoint worker state, guarded by ckptMu. At most one
	// worker goroutine runs per Reader; a newer threshold trigger coalesces
	// into ckptPending.
	ckptMu      sync.Mutex
	ckptPending *checkpointJob
	ckptRunning bool
	ckptClosed  bool
	ckptDone    chan struct{}

	// ckptWriteMu serializes actual checkpoint encoding and atomicfile.Write
	// between SaveCheckpoint and the background worker so at most one gob
	// buffer exists in flight at a time per Reader.
	ckptWriteMu sync.Mutex

	// readHook (nil in production) runs in Body and Hydrate right before
	// lock-free ReadAt; tests set it to verify parallel execution.
	readHook func()
}

// ReaderOptions configures OpenReader.
type ReaderOptions struct {
	// Checkpoint is the file a Reader starts from and saves to (checkpoint.go).
	// Empty: no checkpoint is read or written.
	Checkpoint string
	// SaveAfter saves a new checkpoint (best effort) after a fold that read at
	// least this many bytes. Zero never saves on its own; SaveCheckpoint still does.
	SaveAfter int64
}

// ReaderInfo says how a Reader's fold was built, for a caller to report.
type ReaderInfo struct {
	// Checkpoint is how the last full fold started: "none" (no checkpoint
	// configured), "loaded", or "not used: <why>".
	Checkpoint string `json:"checkpoint"`
	// Folded is how many bytes of events the last OpenReader or Advance read.
	Folded int64 `json:"folded"`
	// Refolds counts the full folds Advance had to make.
	Refolds int `json:"refolds,omitempty"`
	// Saved is the last checkpoint save: "" (none tried), "saved",
	// "skipped: <why>" or "failed: <why>". A failed save costs only speed.
	Saved string `json:"saved,omitempty"`
}

// foldState is a self-contained fold built from scratch (or from a checkpoint)
// outside Reader.mu before being installed into Reader.
type foldState struct {
	ev         *evFile
	id         FileID
	recs       map[posting.Key]*slot
	lean       *leanState
	good, last int64
	lastSum    [32]byte
	torn       bool
	checkpoint string
	folded     int64
}

// OpenReader folds dir/events.jsonl, from opts.Checkpoint when it holds a
// valid checkpoint of this file. A missing events file is an error wrapping
// os.ErrNotExist, and nothing is created.
func OpenReader(dir string, opts ReaderOptions) (*Reader, error) {
	r := &Reader{path: filepath.Join(dir, eventsName), opts: opts}
	fs, err := buildFold(r.path, r.opts, true)
	if err != nil {
		return nil, err
	}
	r.installFold(fs)
	r.maybeSaveSync()
	return r, nil
}

// buildFold opens path and folds it from opts.Checkpoint (when allowed and
// valid) or from its first byte, without touching any Reader fields.
func buildFold(path string, opts ReaderOptions, useCheckpoint bool) (foldState, error) {
	ev, err := atomicfile.Open(path)
	if err != nil {
		return foldState{}, fmt.Errorf("ledger: %w", err)
	}
	fi, err := ev.Stat()
	if err != nil {
		ev.Close()
		return foldState{}, fmt.Errorf("ledger: %w", err)
	}
	id, err := fileid.Of(ev)
	if err != nil {
		ev.Close()
		return foldState{}, fmt.Errorf("ledger: %w", err)
	}
	fs := foldState{
		ev:         newEvFile(ev),
		id:         id,
		recs:       map[posting.Key]*slot{},
		lean:       newLeanState(),
		checkpoint: "none",
	}
	if useCheckpoint && opts.Checkpoint != "" {
		if why := loadCheckpointInto(opts.Checkpoint, ev, id, fi.Size(), &fs); why != "" {
			fs.checkpoint = "not used: " + why
			fs.recs, fs.lean = map[posting.Key]*slot{}, newLeanState()
			fs.good, fs.last, fs.lastSum = 0, 0, [32]byte{}
		} else {
			fs.checkpoint = "loaded"
		}
	}
	from := fs.good
	src := io.NewSectionReader(ev, from, math.MaxInt64-from)
	good, last, torn, err := replayFrom(src, fs.recs, nil, fs.lean, from)
	if err != nil {
		fs.ev.unpin()
		return foldState{}, err
	}
	fs.folded = good - from
	if good > from {
		sum, err := lineSum(ev, last, good)
		if err != nil {
			fs.ev.unpin()
			return foldState{}, fmt.Errorf("ledger: %w", err)
		}
		fs.last, fs.lastSum = last, sum
	}
	fs.good, fs.torn = good, torn
	return fs, nil
}

// installFold installs fs into r and returns the previous evFile (if any) for
// the caller to unpin outside r.mu. Caller holds r.mu.Lock (or owns r alone).
func (r *Reader) installFold(fs foldState) *evFile {
	oldEv := r.ev
	r.ev, r.id = fs.ev, fs.id
	r.recs, r.lean = fs.recs, fs.lean
	r.good, r.last, r.lastSum, r.torn = fs.good, fs.last, fs.lastSum, fs.torn
	r.stale, r.cache = false, nil
	r.info.Checkpoint, r.info.Folded = fs.checkpoint, fs.folded
	return oldEv
}

// foldTail folds every line from r.good to the end of the file. Caller holds r.mu.Lock.
func (r *Reader) foldTail() error {
	from := r.good
	src := io.NewSectionReader(r.ev.f, from, math.MaxInt64-from)
	good, last, torn, err := replayFrom(src, r.recs, nil, r.lean, from)
	if err != nil {
		r.stale = true
		return err
	}
	r.info.Folded = good - from
	if good > from {
		sum, err := lineSum(r.ev.f, last, good)
		if err != nil {
			r.stale = true
			return fmt.Errorf("ledger: %w", err)
		}
		r.last, r.lastSum, r.cache = last, sum, nil
	}
	r.good, r.torn, r.stale = good, torn, false
	return nil
}

// Advance folds the events appended since the last read, or the whole file
// again when it was replaced, shrank, or no longer holds the last line folded.
// changed reports whether the records may differ from the last Snapshot.
//
// When a fold crosses ReaderOptions.SaveAfter, checkpoint persistence is
// dispatched to a single bounded background worker instead of blocking Advance.
func (r *Reader) Advance() (changed bool, err error) {
	r.advMu.Lock()
	defer r.advMu.Unlock()

	r.mu.RLock()
	if r.closed || r.ev == nil {
		r.mu.RUnlock()
		return false, ErrClosed
	}
	ev := r.ev.pin()
	id, good, last, lastSum, stale := r.id, r.good, r.last, r.lastSum, r.stale
	r.inFlight.Add(1)
	r.mu.RUnlock()
	defer func() {
		ev.unpin()
		r.inFlight.Done()
	}()

	fi, err := os.Stat(r.path)
	if err != nil {
		return false, fmt.Errorf("ledger: %w", err)
	}
	newID, err := fileid.Stat(r.path, fi)
	if err != nil {
		return false, fmt.Errorf("ledger: %w", err)
	}
	if why := mismatchState(ev.f, id, good, last, lastSum, stale, newID, fi); why != "" {
		fs, ferr := buildFold(r.path, r.opts, true)
		if ferr != nil {
			r.mu.Lock()
			if !r.closed {
				r.info.Refolds++
				r.stale = true
			}
			r.mu.Unlock()
			return false, fmt.Errorf("ledger: %s, and folding it again failed: %w", why, ferr)
		}
		r.mu.Lock()
		if r.closed {
			r.mu.Unlock()
			fs.ev.unpin()
			return false, ErrClosed
		}
		oldEv := r.installFold(fs)
		r.info.Refolds++
		if r.shouldSaveLocked() {
			r.enqueueCheckpoint(r.captureCheckpointLocked())
		}
		r.mu.Unlock()
		if oldEv != nil {
			oldEv.unpin()
		}
		return true, nil
	}
	if fi.Size() == good {
		r.mu.Lock()
		if r.closed {
			r.mu.Unlock()
			return false, ErrClosed
		}
		r.info.Folded = 0
		r.mu.Unlock()
		return false, nil
	}

	r.mu.Lock()
	if r.closed || r.ev == nil {
		r.mu.Unlock()
		return false, ErrClosed
	}
	before := r.good
	if err := r.foldTail(); err != nil {
		r.mu.Unlock()
		return false, err
	}
	changed = r.good != before
	if r.shouldSaveLocked() {
		r.enqueueCheckpoint(r.captureCheckpointLocked())
	}
	r.mu.Unlock()
	return changed, nil
}

// mismatchState is why the fold no longer describes the file at path (its ID
// and stat), or "". Safe to call outside Reader.mu with a pinned ev handle.
func mismatchState(ev *os.File, curID FileID, good, last int64, lastSum [32]byte, stale bool, newID FileID, fi os.FileInfo) string {
	switch {
	case stale:
		return "a previous read failed"
	case newID != curID:
		return "the events file was replaced"
	case fi.Size() < good:
		return "the events file shrank"
	case good > 0:
		if sum, err := lineSum(ev, last, good); err != nil || sum != lastSum {
			return "the last line read changed"
		}
	}
	return ""
}

// Snapshot returns the records as folded, sorted by Key, with no description
// where one was cut out (BodyEvicted). The slice is the caller's: its records
// may be changed, but their Annotations maps are shared with the Reader and
// must not be.
func (r *Reader) Snapshot() Snapshot {
	r.mu.RLock()
	if r.cache != nil {
		snap := Snapshot{Records: slices.Clone(r.cache), Torn: r.torn}
		r.mu.RUnlock()
		return snap
	}
	r.mu.RUnlock()

	r.mu.Lock()
	defer r.mu.Unlock()
	if r.cache == nil {
		r.cache = sorted(r.recs)
	}
	return Snapshot{Records: slices.Clone(r.cache), Torn: r.torn}
}

// Body reads k's description back from the events file. A body that cannot be
// read verbatim (no line for it, or the line changed) is ErrBodyUnavailable.
// Disk I/O and JSON string decoding run lock-free so concurrent callers run in
// parallel.
func (r *Reader) Body(k posting.Key) (string, error) {
	r.mu.RLock()
	if r.closed || r.ev == nil {
		r.mu.RUnlock()
		return "", ErrClosed
	}
	b, ok := r.lean.bodies[k]
	ev := r.ev.pin()
	limit := r.good
	hook := r.readHook
	r.inFlight.Add(1)
	r.mu.RUnlock()
	defer func() {
		ev.unpin()
		r.inFlight.Done()
	}()
	if hook != nil {
		hook()
	}
	return readLeanBody(ev.f, k, b, ok, limit)
}

// Hydrate reads back, into recs, the description of every record keep reports
// true for that has none (BodyEvicted). The first body that cannot be read
// verbatim stops it with ErrBodyUnavailable. Disk I/O and JSON string decoding
// run lock-free so concurrent callers run in parallel.
func (r *Reader) Hydrate(recs []Record, keep func(Record) bool) error {
	r.mu.RLock()
	if r.closed || r.ev == nil {
		r.mu.RUnlock()
		return ErrClosed
	}
	r.inFlight.Add(1)
	r.mu.RUnlock()
	defer r.inFlight.Done()

	type target struct {
		idx int
		key posting.Key
	}
	var targets []target
	for i := range recs {
		if recs[i].BodyEvicted && keep(recs[i]) {
			targets = append(targets, target{idx: i, key: recs[i].Key})
		}
	}
	if len(targets) == 0 {
		return nil
	}

	type item struct {
		idx int
		key posting.Key
		b   leanBody
		ok  bool
	}
	items := make([]item, len(targets))
	r.mu.RLock()
	if r.closed || r.ev == nil {
		r.mu.RUnlock()
		return ErrClosed
	}
	ev := r.ev.pin()
	limit := r.good
	hook := r.readHook
	for i, t := range targets {
		b, ok := r.lean.bodies[t.key]
		items[i] = item{idx: t.idx, key: t.key, b: b, ok: ok}
	}
	r.mu.RUnlock()
	defer ev.unpin()

	if hook != nil {
		hook()
	}
	for _, it := range items {
		d, err := readLeanBody(ev.f, it.key, it.b, it.ok, limit)
		if err != nil {
			return err
		}
		recs[it.idx].Posting.Description, recs[it.idx].BodyEvicted = d, false
	}
	return nil
}

// BodyFP is the BodyFingerprint of k's current description, whether or not it
// is held in memory; false when no event carried a posting for k.
func (r *Reader) BodyFP(k posting.Key) ([16]byte, bool) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	fp, ok := r.lean.fps[k]
	return fp, ok
}

// Info is how the fold was built.
func (r *Reader) Info() ReaderInfo {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return r.info
}

// Close stops any background checkpoint worker, waits for in-flight reads and
// checkpoint sampling to release the events file, and closes it. It is safe to
// call twice.
func (r *Reader) Close() error {
	r.mu.Lock()
	if r.closed {
		r.mu.Unlock()
		return nil
	}
	r.closed = true
	ev := r.ev
	r.ev = nil
	r.mu.Unlock()

	r.ckptMu.Lock()
	r.ckptClosed = true
	dropped := r.ckptPending
	r.ckptPending = nil
	done := r.ckptDone
	r.ckptMu.Unlock()
	if dropped != nil {
		dropped.ev.unpin()
	}
	if done != nil {
		<-done
	}

	r.inFlight.Wait()
	if ev == nil {
		return nil
	}
	return ev.unpin()
}

// lineSum is the SHA-256 of the bytes [off, end) of rd, one line at most.
func lineSum(rd io.ReaderAt, off, end int64) ([32]byte, error) {
	n := end - off
	if off < 0 || n <= 0 || n > MaxLineBytes {
		return [32]byte{}, fmt.Errorf("line at %d..%d is out of bounds", off, end)
	}
	buf := make([]byte, n)
	if _, err := rd.ReadAt(buf, off); err != nil {
		return [32]byte{}, err
	}
	return sha256.Sum256(buf), nil
}
