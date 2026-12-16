package ledger

import (
	"bufio"
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/bharathvbcr/Vani/internal/atomicfile"
	"github.com/bharathvbcr/Vani/internal/filelock"
	"github.com/bharathvbcr/Vani/internal/posting"
)

const (
	// SchemaVersion is the only event version this implementation reads or writes.
	SchemaVersion = 1
	// MaxLineBytes bounds one serialised event, newline included.
	MaxLineBytes = 1 << 20
	// MaxBatchEvents bounds the events in one AppendBatch.
	MaxBatchEvents = 4096
	// MaxBatchBytes bounds the serialised size of one AppendBatch.
	MaxBatchBytes = 16 << 20
	// MissedRunsKey is the reserved annotation that carries Record.MissedRuns.
	MissedRunsKey = "missed_runs"
	// MaxSeenAhead is how far past the ledger's current time (the folding
	// process's clock, not the incoming event's time) a stored sighting may
	// sit and still agree with a clock that was right. A stored LastSeenAt
	// further ahead than that was written by a clock running fast, and the
	// next sighting replaces it (newerSighting). pipeline.MaxStampAhead is
	// this bound.
	MaxSeenAhead = time.Hour

	eventsName = "events.jsonl"
	lockName   = "lock"
)

var (
	// ErrLocked means another Vani process holds the ledger directory.
	ErrLocked = errors.New("ledger: directory is locked by another process")
	// ErrLineTooLong means an event serialises past MaxLineBytes.
	ErrLineTooLong = errors.New("ledger: event line exceeds size limit")
	// ErrBatchTooLarge means a batch exceeds MaxBatchEvents or MaxBatchBytes.
	ErrBatchTooLarge = errors.New("ledger: batch exceeds size limit")
	// ErrInvalidEvent means an event failed validation.
	ErrInvalidEvent = errors.New("ledger: invalid event")
	// ErrCorrupt means the file holds invalid data before its last line.
	ErrCorrupt = errors.New("ledger: corrupt events file")
	// ErrClosed means the ledger was used after Close.
	ErrClosed = errors.New("ledger: closed")
)

// File is the JSONL-backed Ledger. The file is the source of truth; records
// are folded in memory and rebuilt by Open.
type File struct {
	// Recovered is true when Open found and ignored a torn last line: one
	// with no newline, or one that is not JSON. The bad bytes are cut off the
	// file on the next successful Append. A whole JSON line that is not a
	// valid event is never torn; Open refuses it as ErrCorrupt.
	Recovered bool

	mu       sync.Mutex
	events   *os.File
	lock     *os.File
	recs     map[posting.Key]*slot // each key's record and where its body lives; see evict.go
	goodSize int64                 // end of the last intact line
	closed   bool
	broken   error // set when the file past goodSize is unknown; every later Append returns it

	// Group commit (group.go). synced is the end of the last line known to be
	// durable: goodSize outside a group, at most goodSize inside one.
	// pendingEvents and pendingBytes are what groups wrote since the last sync.
	synced        int64
	pendingEvents int
	pendingBytes  int64

	// clock is the current time for the sighting fold (newerSighting): read
	// once per replay and once per committed batch. Nil means time.Now.
	clock func() time.Time
}

// now is the ledger's current time (clock, else time.Now).
func (f *File) now() time.Time {
	if f.clock != nil {
		return f.clock()
	}
	return time.Now()
}

// errBroken is a ledger whose events file can no longer be trusted past the
// last line it acknowledged. Get and All still answer from memory, which holds
// only acknowledged events (a failed group sync rebuilds it to the synced
// lines); Close and a fresh Open recover.
var errBroken = errors.New("ledger: events file is in an unknown state after a failed write; reopen the ledger")

var _ Ledger = (*File)(nil)

// Open locks dir, creating it (0700) if needed, and replays dir/events.jsonl.
func Open(dir string) (*File, error) {
	return openClock(dir, time.Now)
}

// openClock is Open with the clock that replay and every later fold read as
// the current time (newerSighting). Tests set it; Open uses time.Now.
func openClock(dir string, clock func() time.Time) (*File, error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, fmt.Errorf("ledger: create dir: %w", err)
	}
	lock, err := atomicfile.OpenFile(filepath.Join(dir, lockName), os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		return nil, fmt.Errorf("ledger: open lock: %w", err)
	}
	if err := filelock.TryLock(lock, true); err != nil {
		lock.Close()
		if errors.Is(err, filelock.ErrWouldBlock) {
			return nil, ErrLocked
		}
		return nil, fmt.Errorf("ledger: lock: %w", err)
	}
	evPath := filepath.Join(dir, eventsName)
	ev, created, err := atomicfile.OpenAppend(evPath, 0)
	if err != nil {
		lock.Close()
		return nil, fmt.Errorf("ledger: open events: %w", err)
	}
	if created {
		// Appends fsync the file, not the directory entry that names it.
		if err := atomicfile.SyncNew(evPath); err != nil {
			ev.Close()
			lock.Close()
			return nil, fmt.Errorf("ledger: %w", err)
		}
	}
	f := &File{events: ev, lock: lock, recs: map[posting.Key]*slot{}, clock: clock}
	if err := f.replay(); err != nil {
		_ = f.Close()
		return nil, err
	}
	return f, nil
}

// readLine returns one line without its newline. hadNL is false for a final
// line the file ended in the middle of. A line past MaxLineBytes is an error.
// A line that fits the reader's buffer is returned as a view of it, valid only
// until the next read from r (a long line is copied).
func readLine(r *bufio.Reader) (line []byte, raw int, hadNL bool, err error) {
	for {
		chunk, e := r.ReadSlice('\n')
		raw += len(chunk)
		if raw > MaxLineBytes {
			return nil, raw, false, ErrLineTooLong
		}
		if e == nil && line == nil {
			return chunk[:len(chunk)-1], raw, true, nil
		}
		line = append(line, chunk...)
		switch {
		case e == nil:
			return bytes.TrimSuffix(line, []byte("\n")), raw, true, nil
		case errors.Is(e, bufio.ErrBufferFull):
			continue
		case errors.Is(e, io.EOF):
			if raw == 0 {
				return nil, 0, false, io.EOF
			}
			return line, raw, false, nil
		default:
			return nil, raw, false, e
		}
	}
}

func (f *File) replay() error {
	off, torn, err := replay(f.events, f.recs, f.events, f.now())
	f.goodSize, f.Recovered, f.synced = off, torn, off
	if err == nil {
		packBodies(f.recs)
	}
	return err
}

const (
	packChunk = 64 << 10 // bytes of description per packed chunk
	packMax   = packChunk / 2
)

// packBodies copies the descriptions still resident after replay into dense
// chunks. Replay decoded every body, closed or not, into the same size class, so
// the ones that stay sit one to a span among freed neighbours and keep all those
// spans in use. The copies are packed back to back and the originals' spans
// empty out. A chunk is freed once every body in it is gone, so this only
// applies to what Open itself loaded: bodies added later are separate strings.
//
// Cost and benefit (BenchmarkOpen20k, 20k postings, 80% dead): Open runs once
// per process, and this pass adds about 14 ms to it (+9% min-of-5 on a loaded
// machine) for 66 MB less resident memory afterwards. Append, AppendBatch and
// ReconcileRun are neutral or faster.
func packBodies(recs map[posting.Key]*slot) {
	var todo []*slot
	size := 0
	flush := func() {
		var sb strings.Builder
		sb.Grow(size)
		for _, s := range todo {
			sb.WriteString(s.Posting.Description)
		}
		all, off := sb.String(), 0
		for _, s := range todo {
			n := len(s.Posting.Description)
			s.Posting.Description = all[off : off+n]
			off += n
		}
		todo, size = todo[:0], 0
	}
	for _, s := range recs {
		n := len(s.Posting.Description)
		if n == 0 || n > packMax {
			continue
		}
		if size+n > packChunk {
			flush()
		}
		todo, size = append(todo, s), size+n
	}
	flush()
}

// replay folds every intact event line of r into recs. It returns the end of
// the last intact line and whether a torn last line (no newline, or a final
// line that is not JSON at all, as a crash mid-write can leave) was ignored.
// Anything bad before the last line is ErrCorrupt, and so is a last line that
// is whole JSON but not a valid event: that is a writer's finished line (a
// newer schema, say), and treating it as torn would cut it off the file.
//
// With rd (the file src reads, as an io.ReaderAt) it also evicts and restores
// descriptions as evict.go describes; without, every body stays.
//
// now is the current time the sighting fold measures stored sightings against
// (newerSighting): the replaying process's clock when it reads the file. Every
// event already in the file was written at or before that time by a clock
// that was right, so no sighting it legitimately recorded can look future and
// be rolled back; only one recorded by a clock running fast past now can.
func replay(src io.Reader, recs map[posting.Key]*slot, rd io.ReaderAt, now time.Time) (good int64, torn bool, err error) {
	return replayWith(src, recs, rd, nil, now)
}

// replayWith is replay that, given lean, cuts each posting's description out of
// its line before decoding (lean.go): the record folds with an empty
// Description and BodyEvicted set, and lean remembers the line to read it back
// from. lean is for the lock-free snapshot reader and is exclusive with rd.
func replayWith(src io.Reader, recs map[posting.Key]*slot, rd io.ReaderAt, lean *leanState, now time.Time) (good int64, torn bool, err error) {
	good, _, torn, err = replayFrom(src, recs, rd, lean, 0, now)
	return good, torn, err
}

// replayFrom is replayWith over src read from byte base of the events file (a
// Reader's tail): offsets it records and returns are absolute. last is the
// start of the last intact line folded (base when none was).
func replayFrom(src io.Reader, recs map[posting.Key]*slot, rd io.ReaderAt, lean *leanState, base int64, now time.Time) (good, last int64, torn bool, err error) {
	bufSize := 64 * 1024
	if lean != nil {
		bufSize = 256 * 1024 // the scan reads every byte and decodes few
	}
	r := bufio.NewReaderSize(src, bufSize)
	in := interner{}
	good, last = base, base
	if lean != nil {
		if lean.bodies == nil {
			lean.bodies = map[posting.Key]leanBody{}
		}
		if lean.fps == nil {
			lean.fps = map[posting.Key][16]byte{}
		}
	}
	for n := 1; ; n++ {
		line, raw, hadNL, err := readLine(r)
		if errors.Is(err, io.EOF) {
			return good, last, false, nil
		}
		if err != nil {
			return good, last, false, fmt.Errorf("%w: line %d: %v", ErrCorrupt, n, err)
		}
		if !hadNL {
			return good, last, true, nil // torn tail: the writer died (or is still writing) before the newline
		}
		var e Event
		dec, cut, fp, spanned := line, 0, [16]byte{}, false
		if lean != nil {
			if l, start, end, ok := stripDescriptionSpan(line, lean.buf); ok {
				dec, cut, lean.buf = l, end-start, l
				fp, spanned = BodyFingerprint(line[start:end]), true
			} else {
				lean.whole++
			}
		}
		perr := json.Unmarshal(dec, &e)
		if perr == nil {
			perr = validate(e)
		}
		if perr != nil {
			valid := json.Valid(line) // before Peek: line may be a view of r's buffer
			if _, pe := r.Peek(1); errors.Is(pe, io.EOF) && !valid {
				return good, last, true, nil
			}
			return good, last, false, fmt.Errorf("%w: line %d: %v", ErrCorrupt, n, perr)
		}
		s := slotFor(recs, e)
		fold(&s.Record, e, in, now)
		if lean != nil && e.Posting != nil {
			if !spanned {
				fp = bodyFingerprintOf(s.Posting.Description)
			}
			lean.fps[e.Key] = fp
			if cut > 0 {
				s.BodyEvicted = true
				lean.note(e.Key, good, raw, fp)
			} else {
				delete(lean.bodies, e.Key) // the new body is resident; an older line no longer holds it
			}
		}
		if rd != nil {
			if err := s.apply(e, good, raw, nil, nil, rd, good); err != nil {
				return good, last, false, fmt.Errorf("%w: line %d: %v", ErrCorrupt, n, err)
			}
		}
		last = good
		good += int64(raw)
	}
}

// Snapshot is the folded state read from a ledger directory without its lock.
type Snapshot struct {
	Records []Record // sorted by Key
	// Torn is true when the last line was incomplete: a writer was mid-append
	// or died. The snapshot holds every event before it.
	Torn bool
}

// ReadSnapshot folds dir/events.jsonl read-only, without the directory lock,
// so a reader works while a run or the daemon holds the ledger. The events
// file is append-only and each line is written whole before the next, so
// every line before the last newline is final; a partial last line is left
// out, never repaired (that is the lock holder's job). It never creates,
// truncates or writes anything.
func ReadSnapshot(dir string) (Snapshot, error) {
	ev, err := atomicfile.Open(filepath.Join(dir, eventsName))
	if err != nil {
		return Snapshot{}, fmt.Errorf("ledger: %w", err)
	}
	defer ev.Close()
	recs := map[posting.Key]*slot{}
	_, torn, err := replay(ev, recs, nil, time.Now()) // no eviction: a one-shot read returns every body
	if err != nil {
		return Snapshot{}, err
	}
	return Snapshot{Records: sorted(recs), Torn: torn}, nil
}

func validate(e Event) error {
	switch {
	case e.V != SchemaVersion:
		return fmt.Errorf("%w: version %d", ErrInvalidEvent, e.V)
	case e.Key == "" || e.Key.ATS() == "":
		return fmt.Errorf("%w: key %q", ErrInvalidEvent, e.Key)
	case !e.Status.Valid():
		return fmt.Errorf("%w: status %q", ErrInvalidEvent, e.Status)
	case e.At.IsZero():
		return fmt.Errorf("%w: zero time", ErrInvalidEvent)
	case !e.SeenAt.IsZero() && (e.SeenAt.Year() < 1 || e.SeenAt.Year() > 9999):
		return fmt.Errorf("%w: seen_at out of range %v", ErrInvalidEvent, e.SeenAt)
	case e.Posting != nil && e.Posting.Key != e.Key:
		// A posting filed under another key would silently merge two postings.
		return fmt.Errorf("%w: posting key %q under event key %q", ErrInvalidEvent, e.Posting.Key, e.Key)
	}
	if v, ok := e.Annotations[MissedRunsKey]; ok {
		if n, err := strconv.Atoi(v); err != nil || n < 0 {
			return fmt.Errorf("%w: %s %q", ErrInvalidEvent, MissedRunsKey, v)
		}
	}
	return nil
}

// slotFor returns the slot e folds into, creating it on the key's first event.
func slotFor(recs map[posting.Key]*slot, e Event) *slot {
	s, ok := recs[e.Key]
	if !ok {
		s = &slot{Record: Record{Key: e.Key, Annotations: map[string]string{}, FirstSeen: e.At}}
		recs[e.Key] = s
	}
	return s
}

// interner makes equal short strings share one allocation. Replay decodes every
// line into fresh strings, and annotation names and values, companies and
// locations repeat across thousands of records; keeping one copy of each cuts
// what the replayed ledger holds. It is bounded (internMax strings of at most
// internLen bytes) and nil means no interning.
type interner map[string]string

const (
	internMax = 8192
	internLen = 64
)

func (in interner) of(s string) string {
	if in == nil || len(s) > internLen {
		return s
	}
	if c, ok := in[s]; ok {
		return c
	}
	if len(in) < internMax {
		in[s] = s
	}
	return s
}

// newerSighting reports whether a sighting at seen replaces the stored one,
// now being the folding process's current time (File.now on a live append,
// the reader's clock on replay). Sightings only move forward, so an older one
// is ignored: a delayed or out-of-order event never rolls LastSeenAt back.
// The exceptions are an explicit clock-repair marker (repair == true) written
// when the event repaired a fast-clock stamp, or a stored sighting more than
// MaxSeenAhead past now (which preserves repair of pre-existing ledger events
// while the fast-clock stamp remains in the future). The test is against now
// and not against the event's own time, which a delayed event and a corrected
// clock share (review on #383).
func newerSighting(stored, seen, now time.Time, repair bool) bool {
	if seen.IsZero() {
		return false
	}
	return repair || stored.IsZero() || seen.After(stored) || stored.After(now.Add(MaxSeenAhead))
}

// repairFirstSeen reports whether a sighting at seen lowers the stored
// FirstSeen timestamp. A sighting lowers FirstSeen when FirstSeen is zero, or
// when FirstSeen is later than seen and either the event carries a persisted
// ClockRepair marker or FirstSeen sits more than MaxSeenAhead past now.
func repairFirstSeen(stored, seen, now time.Time, repair bool) bool {
	if seen.IsZero() {
		return false
	}
	if stored.IsZero() {
		return true
	}
	if !stored.After(seen) {
		return false
	}
	return repair || stored.After(now.Add(MaxSeenAhead))
}

// sightingTimes calls fn for each sighting timestamp e carries, matching fold:
// non-zero Event.SeenAt, legacy non-dropped events carrying Event.Posting, or
// legacy AnnScrapeSeenAt annotations when Event.SeenAt is zero.
func sightingTimes(e Event, fn func(time.Time)) {
	if !e.SeenAt.IsZero() {
		fn(e.SeenAt)
		return
	}
	if e.Posting != nil && e.Status != posting.Dropped {
		fn(e.At)
	}
	if v := e.Annotations[AnnScrapeSeenAt]; v != "" {
		if t, err := time.Parse(time.RFC3339Nano, v); err == nil && !t.IsZero() {
			fn(t)
		}
	}
}

func foldSighting(r *Record, seen, now time.Time, repair bool) {
	if newerSighting(r.LastSeenAt, seen, now, repair) {
		r.LastSeenAt = seen
	}
	if repairFirstSeen(r.FirstSeen, seen, now, repair) {
		r.FirstSeen = seen
	}
}

// fold applies a validated event to the in-memory state. now is the current
// time for newerSighting and repairFirstSeen.
func fold(r *Record, e Event, in interner, now time.Time) {
	r.LastEvent = e.At
	r.Status = e.Status
	if !e.SeenAt.IsZero() {
		foldSighting(r, e.SeenAt, now, e.ClockRepair)
	} else if e.Posting != nil && e.Status != posting.Dropped {
		// Legacy events without SeenAt still carried Posting on non-dropped sightings.
		foldSighting(r, e.At, now, e.ClockRepair)
	}
	if e.Posting != nil {
		r.Posting = *e.Posting
		r.Posting.Company, r.Posting.Location, r.Posting.Department, r.Posting.SourceHost = in.of(r.Posting.Company), in.of(r.Posting.Location), in.of(r.Posting.Department), in.of(r.Posting.SourceHost)
		r.BodyEvicted = false
		r.MissedRuns = 0
	}
	for k, v := range e.Annotations {
		if k == MissedRunsKey {
			r.MissedRuns, _ = strconv.Atoi(v) // validated
			continue
		}
		if v == "" {
			delete(r.Annotations, k) // an empty value forgets the key
			continue
		}
		if k == AnnScrapeSeenAt && e.SeenAt.IsZero() {
			if t, err := time.Parse(time.RFC3339Nano, v); err == nil && !t.IsZero() {
				foldSighting(r, t, now, e.ClockRepair)
			}
		}
		r.Annotations[in.of(k)] = in.of(v)
	}
}

// sightingState tracks the folded FirstSeen and LastSeenAt of a key while
// stamping ClockRepair under f.mu before writing a batch.
type sightingState struct {
	firstSeen  time.Time
	lastSeenAt time.Time
}

// needsClockRepair reports whether sighting event e repairs a stored FirstSeen
// or LastSeenAt that sits past cut (now + MaxSeenAhead) using a sighting that
// is itself not ahead of cut.
func needsClockRepair(st sightingState, e Event, cut time.Time) bool {
	if e.ClockRepair || (!st.firstSeen.After(cut) && !st.lastSeenAt.After(cut)) {
		return false
	}
	repair := false
	sightingTimes(e, func(seen time.Time) {
		if !seen.After(cut) {
			repair = true
		}
	})
	return repair
}

// advanceSightingState updates st with e's sightings, matching fold.
func advanceSightingState(st *sightingState, e Event, now time.Time) {
	sightingTimes(e, func(seen time.Time) {
		if newerSighting(st.lastSeenAt, seen, now, e.ClockRepair) {
			st.lastSeenAt = seen
		}
		if repairFirstSeen(st.firstSeen, seen, now, e.ClockRepair) {
			st.firstSeen = seen
		}
	})
}

// invalidUTF8Mark is how encoding/json writes a byte that is not valid UTF-8:
// the escape of U+FFFD, in place of the byte.
var invalidUTF8Mark = []byte(`�`)

// wireForm returns the event as replay will read it back from line (e's
// encoding). Marshal replaces every invalid UTF-8 byte of a string with U+FFFD,
// so an event holding such text decodes to different text than it was given;
// folding e as given would make memory differ from the next Open (and a body
// fingerprint taken of the raw text could never match the line). Folding the
// decoded form keeps live and replayed records identical. Only a line carrying
// the marker (or a literal backslash-ufffd, which merely costs a redundant
// decode) is decoded again; any other event is its own wire form.
func wireForm(e Event, line []byte) (Event, error) {
	if !bytes.Contains(line, invalidUTF8Mark) {
		return e, nil
	}
	var w Event
	if err := json.Unmarshal(line, &w); err != nil {
		return e, fmt.Errorf("ledger: re-read %s: %w", e.Key, err)
	}
	if err := validate(w); err != nil {
		return e, err
	}
	return w, nil
}

// Append validates e, writes it durably, then folds it into memory.
func (f *File) Append(ctx context.Context, e Event) error {
	return f.appendOne(ctx, e, false)
}

// appendOne is Append; deferSync leaves the fsync to the open group (group.go).
func (f *File) appendOne(ctx context.Context, e Event, deferSync bool) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := validate(e); err != nil {
		return err
	}
	e.ClockRepair = false // the ledger alone decides it, under f.mu, below
	line, err := json.Marshal(e)
	if err != nil {
		return fmt.Errorf("ledger: marshal: %w", err)
	}
	if e, err = wireForm(e, line); err != nil {
		return err
	}
	line = append(line, '\n')
	if len(line) > MaxLineBytes {
		return ErrLineTooLong
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.closed {
		return ErrClosed
	}
	if f.broken != nil {
		return f.broken
	}
	now := f.now()
	cut := now.Add(MaxSeenAhead)
	var st sightingState
	if s := f.recs[e.Key]; s != nil {
		st = sightingState{firstSeen: s.FirstSeen, lastSeenAt: s.LastSeenAt}
	} else {
		st = sightingState{firstSeen: e.At}
	}
	if needsClockRepair(st, e, cut) {
		e.ClockRepair = true
		line, err = json.Marshal(e)
		if err != nil {
			return fmt.Errorf("ledger: marshal: %w", err)
		}
		line = append(line, '\n')
		if len(line) > MaxLineBytes {
			return ErrLineTooLong
		}
	}
	pre, err := f.prepare([]Event{e})
	if err != nil {
		return err
	}
	return f.writeLocked(line, []Event{e}, []int{len(line)}, pre, deferSync, now)
}

// writeLocked writes buf (the lines of evs, lens long each) after goodSize and
// folds evs. Without deferSync it fsyncs before folding, so memory holds only
// durable events. With it (a group) it folds at once and leaves the fsync to the
// group's end, or to the next sync once MaxBatchEvents events or MaxBatchBytes
// bytes are pending. Caller holds f.mu and has checked closed and broken.
func (f *File) writeLocked(buf []byte, evs []Event, lens []int, pre map[posting.Key]string, deferSync bool, now time.Time) error {
	if f.Recovered {
		// Cut the torn tail so the new line starts on a clean boundary.
		if err := f.events.Truncate(f.goodSize); err != nil {
			return fmt.Errorf("ledger: truncate torn tail: %w", err)
		}
		f.Recovered = false
	}
	if _, err := f.events.WriteAt(buf, f.goodSize); err != nil {
		// Do not leave a partial write behind. If it cannot be cut, the file
		// past goodSize is unknown: a later, shorter line written over it
		// would leave the old line's tail as a complete garbage line, and the
		// next Open would refuse the whole file.
		if terr := f.events.Truncate(f.goodSize); terr != nil {
			f.broken = fmt.Errorf("%w: write failed (%v) and its partial write could not be cut: %v", errBroken, err, terr)
			return f.broken
		}
		return fmt.Errorf("ledger: write: %w", err)
	}
	end := f.goodSize + int64(len(buf))
	if !deferSync {
		if err := f.syncTo(end); err != nil {
			return err
		}
	}
	offs := make([]int64, len(evs))
	at := f.goodSize
	for i, n := range lens {
		offs[i], at = at, at+int64(n)
	}
	f.goodSize = end
	f.commit(evs, offs, lens, pre, now)
	if deferSync {
		f.pendingEvents += len(evs)
		f.pendingBytes += int64(len(buf))
		if f.pendingEvents >= MaxBatchEvents || f.pendingBytes >= MaxBatchBytes {
			return f.syncTo(f.goodSize)
		}
	}
	return nil
}

// syncTo fsyncs the events file, making everything up to end durable. After a
// failed fsync the kernel may already have dropped the dirty pages, so a
// retried fsync can report success for lost data: the ledger is broken, the
// file is cut back to the last synced line, and if memory folded lines past it
// (a group's) memory is rebuilt from the file, so nothing that is not durable
// is answered. The next Open replays what the file really holds.
func (f *File) syncTo(end int64) error {
	if err := atomicfile.Sync(f.events); err != nil {
		f.broken = fmt.Errorf("%w: fsync failed: %v", errBroken, err)
		if terr := f.events.Truncate(f.synced); terr != nil {
			f.broken = fmt.Errorf("%w; cutting the unsynced lines failed too: %v", f.broken, terr)
		}
		if f.goodSize > f.synced {
			if rerr := f.rebuildLocked(); rerr != nil {
				f.broken = fmt.Errorf("%w; memory could not be rebuilt and is unverified until the ledger is reopened: %v", f.broken, rerr)
			}
		}
		f.pendingEvents, f.pendingBytes = 0, 0
		return f.broken
	}
	f.synced = end
	f.pendingEvents, f.pendingBytes = 0, 0
	return nil
}

// rebuildLocked folds memory again from the synced lines alone.
func (f *File) rebuildLocked() error {
	recs := map[posting.Key]*slot{}
	good, torn, err := replay(io.NewSectionReader(f.events, 0, f.synced), recs, f.events, f.now())
	if err != nil {
		return err
	}
	packBodies(recs)
	f.recs, f.goodSize, f.Recovered = recs, good, torn
	return nil
}

// AppendBatch validates every event of evs, writes them as one buffer with one
// fsync, then folds them in order (the same key twice: the later wins). Any
// validation, size or context failure writes nothing; a failed write or fsync
// is handled exactly as in Append. An empty batch does no I/O.
//
// Crash semantics match sequential Appends: a crash between the write and the
// fsync may leave a prefix of the batch on disk, whole lines of which replay
// folds and a torn last line of which it ignores. The batch is atomic against
// errors, not against a crash, so callers batch only events that are each
// valid on their own.
func (f *File) AppendBatch(ctx context.Context, evs []Event) error {
	return f.appendMany(ctx, evs, false)
}

// appendMany is AppendBatch; deferSync leaves the fsync to the open group.
func (f *File) appendMany(ctx context.Context, evs []Event, deferSync bool) error {
	if len(evs) == 0 {
		return nil
	}
	if len(evs) > MaxBatchEvents {
		return ErrBatchTooLarge
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	var buf bytes.Buffer
	lens := make([]int, 0, len(evs))
	evs = slices.Clone(evs) // wireForm may replace entries; the caller's slice stays as given
	for i, e := range evs {
		if err := validate(e); err != nil {
			return err
		}
		e.ClockRepair = false // the ledger alone decides it, under f.mu, below
		line, err := json.Marshal(e)
		if err != nil {
			return fmt.Errorf("ledger: marshal: %w", err)
		}
		if evs[i], err = wireForm(e, line); err != nil {
			return err
		}
		if len(line)+1 > MaxLineBytes {
			return ErrLineTooLong
		}
		if buf.Len()+len(line)+1 > MaxBatchBytes {
			return ErrBatchTooLarge
		}
		buf.Write(line)
		buf.WriteByte('\n')
		lens = append(lens, len(line)+1)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.closed {
		return ErrClosed
	}
	if f.broken != nil {
		return f.broken
	}
	now := f.now()
	cut := now.Add(MaxSeenAhead)
	possible := false
	for _, e := range evs {
		if s := f.recs[e.Key]; s != nil && (s.FirstSeen.After(cut) || s.LastSeenAt.After(cut)) {
			possible = true
			break
		}
		if e.At.After(cut) || e.SeenAt.After(cut) {
			possible = true
			break
		}
		if e.SeenAt.IsZero() {
			if v := e.Annotations[AnnScrapeSeenAt]; v != "" {
				if t, err := time.Parse(time.RFC3339Nano, v); err == nil && t.After(cut) {
					possible = true
					break
				}
			}
		}
	}
	if possible {
		batchState := make(map[posting.Key]sightingState, len(evs))
		var repaired []bool
		for i, e := range evs {
			st, ok := batchState[e.Key]
			if !ok {
				if s := f.recs[e.Key]; s != nil {
					st = sightingState{firstSeen: s.FirstSeen, lastSeenAt: s.LastSeenAt}
				} else {
					st = sightingState{firstSeen: e.At}
				}
			}
			if needsClockRepair(st, e, cut) {
				evs[i].ClockRepair = true
				e = evs[i]
				if repaired == nil {
					repaired = make([]bool, len(evs))
				}
				repaired[i] = true
			}
			advanceSightingState(&st, e, now)
			batchState[e.Key] = st
		}
		if repaired != nil {
			oldBytes := buf.Bytes()
			var rebuilt bytes.Buffer
			rebuilt.Grow(len(oldBytes) + 32)
			newLens := make([]int, len(evs))
			off := 0
			for i, n := range lens {
				if !repaired[i] {
					rebuilt.Write(oldBytes[off : off+n])
					newLens[i] = n
				} else {
					line, err := json.Marshal(evs[i])
					if err != nil {
						return fmt.Errorf("ledger: marshal: %w", err)
					}
					if len(line)+1 > MaxLineBytes {
						return ErrLineTooLong
					}
					rebuilt.Write(line)
					rebuilt.WriteByte('\n')
					newLens[i] = len(line) + 1
				}
				if rebuilt.Len() > MaxBatchBytes {
					return ErrBatchTooLarge
				}
				off += n
			}
			buf = rebuilt
			lens = newLens
		}
	}
	pre, err := f.prepare(evs)
	if err != nil {
		return err
	}
	return f.writeLocked(buf.Bytes(), evs, lens, pre, deferSync, now)
}

// Broken returns the error that poisoned this ledger, or nil. A broken ledger
// refuses every Append until it is reopened, so a long-lived holder (the
// daemon) should exit on it rather than fail every later run.
func (f *File) Broken() error {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.broken
}

func cloneRecord(r *Record) Record {
	c := *r
	c.Annotations = make(map[string]string, len(r.Annotations))
	for k, v := range r.Annotations {
		c.Annotations[k] = v
	}
	return c
}

// Get returns a copy of the record for k with its description: an evicted body
// is read back from the events file. If it cannot be (ErrBodyUnavailable, see
// Hydrate) the record comes back with an empty Description and BodyEvicted
// true, never with another body.
func (f *File) Get(k posting.Key) (Record, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	s, ok := f.recs[k]
	if !ok {
		return Record{}, false
	}
	out := cloneRecord(&s.Record)
	if s.BodyEvicted && !f.closed {
		if d, err := s.read(f.events, f.goodSize); err == nil {
			out.Posting.Description, out.BodyEvicted = d, false
		}
	}
	return out, true
}

// All returns copies of every record, sorted by Key. A Dead, Dropped or
// Duplicate record comes back without its Description and with BodyEvicted
// true; All reads nothing from disk. Use Get, Hydrate or Full for the text.
func (f *File) All() []Record {
	f.mu.Lock()
	defer f.mu.Unlock()
	return sorted(f.recs)
}

func sorted(recs map[posting.Key]*slot) []Record {
	out := make([]Record, 0, len(recs))
	for _, r := range recs {
		out = append(out, cloneRecord(&r.Record))
	}
	slices.SortFunc(out, func(a, b Record) int { return cmp.Compare(a.Key, b.Key) })
	return out
}

// Close releases the file and the directory lock. It is safe to call twice.
func (f *File) Close() error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.closed {
		return nil
	}
	var errs []error
	// A group still open on another goroutine has written lines it has not
	// synced: close makes them durable rather than leave them to the cache.
	if f.events != nil && f.broken == nil && f.goodSize > f.synced {
		errs = append(errs, f.syncTo(f.goodSize))
	}
	f.closed = true
	if f.events != nil {
		errs = append(errs, f.events.Close())
	}
	if f.lock != nil {
		errs = append(errs, filelock.Unlock(f.lock), f.lock.Close())
	}
	return errors.Join(errs...)
}
