package ledger

import (
	"crypto/sha256"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"sync"
	"sync/atomic"

	"github.com/bharathvbcr/Vani/internal/atomicfile"
	"github.com/bharathvbcr/Vani/internal/fileid"
	"github.com/bharathvbcr/Vani/internal/posting"
)

// refFile wraps an *os.File with atomic reference counting so concurrent
// lock-free readers and background checkpoint writers can call ReadAt safely
// while refold or Close retires the handle. The underlying *os.File is closed
// exactly once when the reference count drops to zero.
type refFile struct {
	f      *os.File
	refs   atomic.Int64
	onZero func(error)
}

func newRefFile(f *os.File, onZero func(error)) *refFile {
	rf := &refFile{f: f, onZero: onZero}
	rf.refs.Store(1)
	return rf
}

// acquire increments the reference count if the file has not yet been closed.
func (rf *refFile) acquire() bool {
	if rf == nil {
		return false
	}
	for {
		n := rf.refs.Load()
		if n <= 0 {
			return false
		}
		if rf.refs.CompareAndSwap(n, n+1) {
			return true
		}
	}
}

// release decrements the reference count and closes the underlying *os.File
// when it reaches zero.
func (rf *refFile) release() error {
	if rf == nil {
		return nil
	}
	n := rf.refs.Add(-1)
	if n > 0 {
		return nil
	}
	if n < 0 {
		panic("ledger: refFile negative refcount")
	}
	err := rf.f.Close()
	if rf.onZero != nil {
		rf.onZero(err)
	}
	return err
}

// readerState is an immutable snapshot of a Reader's folded state, published
// atomically via Reader.state. Once published, its cowMaps, slots, Annotations,
// and scalar fields are never mutated.
type readerState struct {
	file   *refFile
	id     FileID
	recs   *cowMap[*slot]
	bodies *cowMap[leanBody]
	fps    *cowMap[[16]byte]
	// good is the end of the last intact line folded; last is that line's start
	// and lastSum its SHA-256, which Advance checks before reading on.
	good, last int64
	lastSum    [32]byte
	torn       bool

	// cache is the sorted records slice, computed lazily at most once per
	// immutable state.
	cacheOnce sync.Once
	cache     []Record
}

func (s *readerState) sortedRecords() []Record {
	s.cacheOnce.Do(func() {
		out := make([]Record, 0, s.recs.len())
		s.recs.forEach(func(_ posting.Key, sl *slot) {
			out = append(out, sl.Record)
		})
		sort.Slice(out, func(i, j int) bool { return out[i].Key < out[j].Key })
		s.cache = out
	})
	return s.cache
}

func (s *readerState) readBody(k posting.Key) (string, error) {
	b, ok := s.bodies.get(k)
	if !ok {
		return "", fmt.Errorf("%w: %s: no intact line for it", ErrBodyUnavailable, k)
	}
	return readLeanBody(s.file.f, k, b, s.good)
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
// A Reader is safe for concurrent use. Snapshot, Body, Hydrate, and BodyFP run
// lock-free against the latest published immutable snapshot without blocking on
// Advance, refold, or background checkpoint persistence.
type Reader struct {
	path string
	opts ReaderOptions

	// state holds the latest published immutable fold snapshot.
	state atomic.Pointer[readerState]

	// advanceMu serializes Advance calls and coordinates stale recovery with
	// Close. Read methods never acquire advanceMu.
	advanceMu sync.Mutex
	stale     bool // a failed fold left the state unknown: Advance folds again

	// infoMu guards info (held only to copy/update scalar fields, never I/O).
	infoMu sync.Mutex
	info   ReaderInfo

	// Background checkpoint worker (at most one active goroutine; newer states
	// coalesce in ckptPending).
	ckptMu      sync.Mutex
	ckptRunning bool
	ckptPending *readerState
	ckptWG      sync.WaitGroup

	// Close and reference-counted file handle draining.
	closed     atomic.Bool
	closeOnce  sync.Once
	filesWG    sync.WaitGroup
	closeErrMu sync.Mutex
	closeErr   error

	// Test hooks (nil in production).
	foldHook       func()
	checkpointHook func()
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

// OpenReader folds dir/events.jsonl, from opts.Checkpoint when it holds a
// valid checkpoint of this file. A missing events file is an error wrapping
// os.ErrNotExist, and nothing is created.
func OpenReader(dir string, opts ReaderOptions) (*Reader, error) {
	r := &Reader{path: filepath.Join(dir, eventsName), opts: opts}
	st, folded, err := r.buildRefold(true)
	if err != nil {
		return nil, err
	}
	r.state.Store(st)
	r.maybeSaveSync(st, folded)
	return r, nil
}

func (r *Reader) trackFile(f *os.File) *refFile {
	r.filesWG.Add(1)
	return newRefFile(f, func(err error) {
		if err != nil {
			r.closeErrMu.Lock()
			if r.closeErr == nil {
				r.closeErr = err
			}
			r.closeErrMu.Unlock()
		}
		r.filesWG.Done()
	})
}

// acquireState atomically loads the latest published state and acquires a
// reference on its file handle. It retries if a concurrent refold retired the
// loaded file handle, and returns (nil, false) once the Reader is closed.
func (r *Reader) acquireState() (*readerState, bool) {
	for {
		if r.closed.Load() {
			return nil, false
		}
		st := r.state.Load()
		if st == nil {
			return nil, false
		}
		if st.file.acquire() {
			if r.closed.Load() {
				st.file.release()
				return nil, false
			}
			return st, true
		}
		// st.file was retired by a concurrent refold or Close; retry.
	}
}

// buildRefold opens the events file again and folds it from the checkpoint
// (when allowed and valid) or from its first byte into a new immutable
// readerState. On error, the newly opened file is closed before returning.
func (r *Reader) buildRefold(useCheckpoint bool) (*readerState, int64, error) {
	if r.foldHook != nil {
		r.foldHook()
	}
	ev, err := atomicfile.Open(r.path)
	if err != nil {
		return nil, 0, fmt.Errorf("ledger: %w", err)
	}
	fi, err := ev.Stat()
	if err != nil {
		ev.Close()
		return nil, 0, fmt.Errorf("ledger: %w", err)
	}
	id, err := fileid.Of(ev)
	if err != nil {
		ev.Close()
		return nil, 0, fmt.Errorf("ledger: %w", err)
	}

	slots := newCowSlotEditor()
	bodies := newCowEditor[leanBody]()
	fps := newCowEditor[[16]byte]()
	var good, last int64
	var lastSum [32]byte
	ckStatus := "none"

	if useCheckpoint && r.opts.Checkpoint != "" {
		ckSlots, ckBodies, ckFPs, ckGood, ckLast, ckSum, why := r.loadCheckpoint(ev, id, fi.Size())
		if why != "" {
			ckStatus = "not used: " + why
		} else {
			ckStatus = "loaded"
			slots, bodies, fps = ckSlots, ckBodies, ckFPs
			good, last, lastSum = ckGood, ckLast, ckSum
		}
	}

	from := good
	src := io.NewSectionReader(ev, from, math.MaxInt64-from)
	newGood, newLast, torn, err := replayCowFrom(src, slots, bodies, fps, from)
	if err != nil {
		ev.Close()
		return nil, 0, err
	}
	folded := newGood - from
	if newGood > from {
		sum, err := lineSum(ev, newLast, newGood)
		if err != nil {
			ev.Close()
			return nil, 0, fmt.Errorf("ledger: %w", err)
		}
		last, lastSum = newLast, sum
	}
	good = newGood

	r.infoMu.Lock()
	r.info.Checkpoint = ckStatus
	r.info.Folded = folded
	r.infoMu.Unlock()

	st := &readerState{
		file:    r.trackFile(ev),
		id:      id,
		recs:    slots.finish(),
		bodies:  bodies.finish(),
		fps:     fps.finish(),
		good:    good,
		last:    last,
		lastSum: lastSum,
		torn:    torn,
	}
	return st, folded, nil
}

// buildTail folds every line from prev.good to the end of prev.file into a new
// immutable readerState using copy-on-write over prev's cowMaps. Caller holds
// advanceMu.
func (r *Reader) buildTail(prev *readerState) (*readerState, int64, error) {
	if r.foldHook != nil {
		r.foldHook()
	}
	from := prev.good
	src := io.NewSectionReader(prev.file.f, from, math.MaxInt64-from)
	slots := editCowSlots(prev.recs)
	bodies := editCowMap(prev.bodies)
	fps := editCowMap(prev.fps)

	good, last, torn, err := replayCowFrom(src, slots, bodies, fps, from)
	if err != nil {
		r.stale = true
		return nil, 0, err
	}
	folded := good - from
	r.infoMu.Lock()
	r.info.Folded = folded
	r.infoMu.Unlock()

	if good == from {
		r.stale = false
		if torn == prev.torn {
			return prev, 0, nil
		}
		next := &readerState{
			file:    prev.file,
			id:      prev.id,
			recs:    prev.recs,
			bodies:  prev.bodies,
			fps:     prev.fps,
			good:    prev.good,
			last:    prev.last,
			lastSum: prev.lastSum,
			torn:    torn,
		}
		return next, 0, nil
	}

	sum, err := lineSum(prev.file.f, last, good)
	if err != nil {
		r.stale = true
		return nil, 0, fmt.Errorf("ledger: %w", err)
	}
	r.stale = false
	next := &readerState{
		file:    prev.file,
		id:      prev.id,
		recs:    slots.finish(),
		bodies:  bodies.finish(),
		fps:     fps.finish(),
		good:    good,
		last:    last,
		lastSum: sum,
		torn:    torn,
	}
	return next, folded, nil
}

// Advance folds the events appended since the last read, or the whole file
// again when it was replaced, shrank, or no longer holds the last line folded.
// changed reports whether the records may differ from the last Snapshot.
func (r *Reader) Advance() (changed bool, err error) {
	r.advanceMu.Lock()
	defer r.advanceMu.Unlock()
	if r.closed.Load() {
		return false, ErrClosed
	}
	prev := r.state.Load()
	if prev == nil {
		return false, ErrClosed
	}
	fi, err := os.Stat(r.path)
	if err != nil {
		return false, fmt.Errorf("ledger: %w", err)
	}
	id, err := fileid.Stat(r.path, fi)
	if err != nil {
		return false, fmt.Errorf("ledger: %w", err)
	}
	if why := r.mismatch(prev, id, fi); why != "" {
		r.infoMu.Lock()
		r.info.Refolds++
		r.infoMu.Unlock()
		next, folded, err := r.buildRefold(true)
		if err != nil {
			r.stale = true
			return false, fmt.Errorf("ledger: %s, and folding it again failed: %w", why, err)
		}
		r.stale = false
		r.state.Store(next)
		prev.file.release()
		r.maybeSaveAsync(next, folded)
		return true, nil
	}
	if fi.Size() == prev.good {
		r.infoMu.Lock()
		r.info.Folded = 0
		r.infoMu.Unlock()
		return false, nil
	}
	before := prev.good
	next, folded, err := r.buildTail(prev)
	if err != nil {
		return false, err
	}
	if next != prev {
		r.state.Store(next)
	}
	r.maybeSaveAsync(next, folded)
	return next.good != before, nil
}

// mismatch is why the fold no longer describes the file at path (its ID and
// stat), or "". Caller holds advanceMu.
func (r *Reader) mismatch(st *readerState, id FileID, fi os.FileInfo) string {
	switch {
	case r.stale:
		return "a previous read failed"
	case id != st.id:
		return "the events file was replaced"
	case fi.Size() < st.good:
		return "the events file shrank"
	case st.good > 0:
		if sum, err := lineSum(st.file.f, st.last, st.good); err != nil || sum != st.lastSum {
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
	st := r.state.Load()
	if st == nil {
		return Snapshot{}
	}
	return Snapshot{Records: slices.Clone(st.sortedRecords()), Torn: st.torn}
}

// Body reads k's description back from the events file. A body that cannot be
// read verbatim (no line for it, or the line changed) is ErrBodyUnavailable.
func (r *Reader) Body(k posting.Key) (string, error) {
	st, ok := r.acquireState()
	if !ok {
		return "", ErrClosed
	}
	defer st.file.release()
	return st.readBody(k)
}

// Hydrate reads back, into recs, the description of every record keep reports
// true for that has none (BodyEvicted). The first body that cannot be read
// verbatim stops it with ErrBodyUnavailable.
func (r *Reader) Hydrate(recs []Record, keep func(Record) bool) error {
	st, ok := r.acquireState()
	if !ok {
		return ErrClosed
	}
	defer st.file.release()
	for i := range recs {
		rec := &recs[i]
		if !rec.BodyEvicted || !keep(*rec) {
			continue
		}
		d, err := st.readBody(rec.Key)
		if err != nil {
			return err
		}
		rec.Posting.Description, rec.BodyEvicted = d, false
	}
	return nil
}

// BodyFP is the BodyFingerprint of k's current description, whether or not it
// is held in memory; false when no event carried a posting for k.
func (r *Reader) BodyFP(k posting.Key) ([16]byte, bool) {
	st := r.state.Load()
	if st == nil {
		return [16]byte{}, false
	}
	return st.fps.get(k)
}

// Info is how the fold was built.
func (r *Reader) Info() ReaderInfo {
	r.infoMu.Lock()
	defer r.infoMu.Unlock()
	return r.info
}

// Close stops new advances, drains active readers and any background checkpoint
// worker, and releases all events file handles. It is safe to call twice.
func (r *Reader) Close() error {
	var first bool
	r.closeOnce.Do(func() {
		first = true
		r.advanceMu.Lock()
		r.closed.Store(true)
		st := r.state.Load()
		r.advanceMu.Unlock()

		r.ckptMu.Lock()
		pending := r.ckptPending
		r.ckptPending = nil
		r.ckptMu.Unlock()
		if pending != nil {
			pending.file.release()
		}

		if st != nil {
			st.file.release()
		}

		r.ckptWG.Wait()
		r.filesWG.Wait()
	})
	if !first {
		return nil
	}
	r.closeErrMu.Lock()
	defer r.closeErrMu.Unlock()
	return r.closeErr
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
