package semantic

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"fmt"
	"hash/crc32"
	"io"
	"math"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"time"

	"github.com/bharathvbcr/Vani/internal/atomicfile"
)

// DupVectorLog is an append-only, little-endian binary log for KindSimilarity
// vectors used by cross-board near-duplicate detection (dup-vectors.log):
//
//	header: "VANIDUP\0" | u32 format | u64 generation | u32 modelLen | model id
//	record: u32 len | [32]B sha256(text) | u16 dim | f32 x dim | u32 crc32
//
// len counts the bytes after itself (32 + 2 + 4*dim + 4), so a record is 4+len
// bytes; the CRC32 covers the bytes between len and itself.
//
// Reads (Get) are served from an in-memory map populated on open so the
// near-duplicate stage stays cache-only within its 2-second deadline. All
// appends and compactions serialize through dup-vectors.lock, reopening and
// tail-scanning the log after acquiring the lock so concurrent CLI and daemon
// writers never overwrite each other. Corrupt headers, truncated records, or
// bad CRCs fail closed with ErrCache; callers recover with ResetDupVectorLog.

const (
	// DupVectorLogFileName is the filename of the duplicate-vector binary log
	// under the semantic cache directory.
	DupVectorLogFileName = "dup-vectors.log"

	dupVecMagic    = "VANIDUP\x00"
	dupVecFormat   = 1
	dupVecHdrFixed = len(dupVecMagic) + 4 + 8 + 4
	dupRecFixed    = sha256.Size + 2 // [32]B textHash + u16 dim
	dupMinRecLen   = dupRecFixed + 4 + 4
	dupMaxRecLen   = dupRecFixed + 4*maxVectorDim + 4

	// dupCompactMinBytes is the minimum dead bytes before automatic live-set
	// compaction runs during WarmDupVectors.
	dupCompactMinBytes = 4 << 20
)

// DupTextHash returns the fixed-width 32-byte key stored in dup-vectors.log
// for a KindSimilarity text (typically DupText(title, description)).
func DupTextHash(text string) [sha256.Size]byte {
	return sha256.Sum256([]byte(text))
}

func dupRecSize(dim int) int64 {
	return 4 + dupRecFixed + 4*int64(dim) + 4
}

func dupCorrupt(format string, a ...any) error {
	return fmt.Errorf("%w: dup-vector log is corrupt: %s", ErrCache, fmt.Sprintf(format, a...))
}

type dupVecHeader struct {
	gen    uint64
	model  string
	hdrLen int64
}

func encodeDupHeader(model string, gen uint64) []byte {
	b := make([]byte, 0, dupVecHdrFixed+len(model))
	b = append(b, dupVecMagic...)
	b = binary.LittleEndian.AppendUint32(b, dupVecFormat)
	b = binary.LittleEndian.AppendUint64(b, gen)
	b = binary.LittleEndian.AppendUint32(b, uint32(len(model)))
	return append(b, model...)
}

func parseDupHeader(r io.ReaderAt, size int64) (dupVecHeader, error) {
	var h dupVecHeader
	if size < int64(dupVecHdrFixed) {
		return h, dupCorrupt("header truncated (%d bytes)", size)
	}
	var fixed [dupVecHdrFixed]byte
	if _, err := r.ReadAt(fixed[:], 0); err != nil {
		return h, fmt.Errorf("%w: read dup-vector log header: %v", ErrCache, err)
	}
	if string(fixed[:len(dupVecMagic)]) != dupVecMagic {
		return h, dupCorrupt("not a dup-vector log")
	}
	o := len(dupVecMagic)
	if f := binary.LittleEndian.Uint32(fixed[o:]); f != dupVecFormat {
		return h, dupCorrupt("format %d, want %d", f, dupVecFormat)
	}
	h.gen = binary.LittleEndian.Uint64(fixed[o+4:])
	mlen := int64(binary.LittleEndian.Uint32(fixed[o+12:]))
	if mlen == 0 || mlen > maxModelIDLen {
		return h, dupCorrupt("model id of %d bytes", mlen)
	}
	h.hdrLen = int64(dupVecHdrFixed) + mlen
	if size < h.hdrLen {
		return h, dupCorrupt("header truncated at model id (%d < %d)", size, h.hdrLen)
	}
	mb := make([]byte, mlen)
	if _, err := r.ReadAt(mb, int64(dupVecHdrFixed)); err != nil {
		return h, fmt.Errorf("%w: read dup-vector log model id: %v", ErrCache, err)
	}
	h.model = string(mb)
	return h, nil
}

func encodeDupRecord(h [sha256.Size]byte, v []float32) ([]byte, error) {
	dim := len(v)
	if dim == 0 || dim > maxVectorDim {
		return nil, fmt.Errorf("%w: dup vector width %d", ErrCache, dim)
	}
	buf := make([]byte, 0, dupRecSize(dim))
	buf = binary.LittleEndian.AppendUint32(buf, uint32(dupRecFixed+4*dim+4))
	buf = append(buf, h[:]...)
	buf = binary.LittleEndian.AppendUint16(buf, uint16(dim))
	for _, x := range v {
		buf = binary.LittleEndian.AppendUint32(buf, math.Float32bits(x))
	}
	return binary.LittleEndian.AppendUint32(buf, crc32.ChecksumIEEE(buf[4:])), nil
}

func decodeDupRecord(b []byte, expectedDim int) ([sha256.Size]byte, []float32, error) {
	var h [sha256.Size]byte
	if len(b) < 4+dupMinRecLen {
		return h, nil, dupCorrupt("record too short (%d bytes)", len(b))
	}
	ln := int(binary.LittleEndian.Uint32(b[:4]))
	if ln+4 != len(b) {
		return h, nil, dupCorrupt("record length mismatch")
	}
	body := b[4 : len(b)-4]
	if crc32.ChecksumIEEE(body) != binary.LittleEndian.Uint32(b[len(b)-4:]) {
		return h, nil, dupCorrupt("record checksum mismatch")
	}
	copy(h[:], body[:sha256.Size])
	dim := int(binary.LittleEndian.Uint16(body[sha256.Size:]))
	if dim == 0 || dim > maxVectorDim {
		return h, nil, dupCorrupt("record vector width %d", dim)
	}
	if ln != dupRecFixed+4*dim+4 {
		return h, nil, dupCorrupt("record length %d does not match width %d", ln, dim)
	}
	if expectedDim != 0 && dim != expectedDim {
		return h, nil, dupCorrupt("record width %d differs from log width %d", dim, expectedDim)
	}
	data := body[dupRecFixed:]
	v := make([]float32, dim)
	var sq float64
	for i := range v {
		x := math.Float32frombits(binary.LittleEndian.Uint32(data[4*i:]))
		f := float64(x)
		if math.IsNaN(f) || math.IsInf(f, 0) {
			return h, nil, dupCorrupt("non-finite vector value")
		}
		sq += f * f
		v[i] = x
	}
	if sq == 0 {
		return h, nil, dupCorrupt("zero vector")
	}
	return h, v, nil
}

// DupCompactStats reports the outcome of a live-set compaction of dup-vectors.log.
type DupCompactStats struct {
	Compacted   bool
	Kept        int
	Evicted     int
	BytesBefore int64
	BytesAfter  int64
	Generation  uint64
}

// DupVectorLog holds the in-memory index and pending appends for dup-vectors.log.
// It is safe for concurrent use within a process and coordinates cross-process
// writes through dup-vectors.lock.
type DupVectorLog struct {
	mu       sync.Mutex
	dir      string
	path     string
	model    string
	lockWait time.Duration

	gen           uint64
	hdrLen        int64
	end           int64
	dim           int
	recordCount   int
	valid         bool // in-memory entries cover the file up to end for generation gen
	modelMismatch bool // on-disk file belongs to a different model and will be replaced on write

	entries map[[sha256.Size]byte][]float32
	pending map[[sha256.Size]byte][]float32
}

// OpenDupVectorLog opens (or initializes an empty handle for) dup-vectors.log
// under dir for model. A missing file starts empty without creating it until
// Save/Flush. A corrupt header, truncated record, or bad CRC fails closed with
// ErrCache so the caller can rebuild via ResetDupVectorLog.
func OpenDupVectorLog(dir, model string) (*DupVectorLog, error) {
	if dir == "" {
		return nil, fmt.Errorf("%w: no directory", ErrCache)
	}
	if model == "" || len(model) > maxModelIDLen {
		return nil, fmt.Errorf("%w: invalid model id for dup-vector log", ErrCache)
	}
	l := &DupVectorLog{
		dir:      dir,
		path:     filepath.Join(dir, DupVectorLogFileName),
		model:    model,
		lockWait: DefaultLockWait,
		entries:  map[[sha256.Size]byte][]float32{},
		pending:  map[[sha256.Size]byte][]float32{},
	}
	if _, err := os.Stat(l.path); errors.Is(err, os.ErrNotExist) {
		return l, nil
	}
	unlock, err := lockDupVectorsShared(context.Background(), l.dir, l.lockWait)
	if err != nil {
		return nil, err
	}
	defer unlock()

	f, err := atomicfile.OpenFile(l.path, os.O_RDONLY, 0)
	if errors.Is(err, os.ErrNotExist) {
		return l, nil
	}
	if err != nil {
		return nil, fmt.Errorf("%w: open dup-vector log: %v", ErrCache, err)
	}
	defer f.Close()

	st, err := f.Stat()
	if err != nil {
		return nil, fmt.Errorf("%w: stat dup-vector log: %v", ErrCache, err)
	}
	if !st.Mode().IsRegular() {
		return nil, fmt.Errorf("%w: %s is not a regular file", ErrCache, DupVectorLogFileName)
	}
	size := st.Size()
	h, err := parseDupHeader(f, size)
	if err != nil {
		return nil, err
	}
	if h.model != model {
		l.modelMismatch = true
		return l, nil
	}
	if err := l.scanRangeLocked(f, h.hdrLen, size, l.entries); err != nil {
		return nil, err
	}
	l.gen = h.gen
	l.hdrLen = h.hdrLen
	l.end = size
	l.valid = true
	return l, nil
}

// scanRangeLocked reads and CRC-verifies every record in [start, size) into dst.
func (l *DupVectorLog) scanRangeLocked(f *os.File, start, size int64, dst map[[sha256.Size]byte][]float32) error {
	if start == size {
		return nil
	}
	if _, err := f.Seek(start, io.SeekStart); err != nil {
		return fmt.Errorf("%w: seek dup-vector log: %v", ErrCache, err)
	}
	br := bufio.NewReaderSize(f, 256<<10)
	off := start
	var lenBuf [4]byte
	var recBuf []byte
	for off < size {
		if size-off < 4 {
			return dupCorrupt("truncated record length at offset %d", off)
		}
		if _, err := io.ReadFull(br, lenBuf[:]); err != nil {
			return fmt.Errorf("%w: read dup-vector log at %d: %v", ErrCache, off, err)
		}
		ln := int64(binary.LittleEndian.Uint32(lenBuf[:]))
		if ln < dupMinRecLen || ln > dupMaxRecLen {
			return dupCorrupt("record at %d has length %d", off, ln)
		}
		if off+4+ln > size {
			return dupCorrupt("truncated record at offset %d (need %d, have %d)", off, 4+ln, size-off)
		}
		total := int(4 + ln)
		if cap(recBuf) < total {
			recBuf = make([]byte, total)
		}
		b := recBuf[:total]
		copy(b[:4], lenBuf[:])
		if _, err := io.ReadFull(br, b[4:]); err != nil {
			return fmt.Errorf("%w: read dup-vector record at %d: %v", ErrCache, off, err)
		}
		h, v, err := decodeDupRecord(b, l.dim)
		if err != nil {
			return err
		}
		l.dim = len(v)
		dst[h] = v
		l.recordCount++
		off += 4 + ln
	}
	return nil
}

// Get returns a copy of the cached KindSimilarity unit vector for text from
// the in-memory index, without touching the disk.
func (l *DupVectorLog) Get(model string, kind Kind, text string) ([]float32, bool) {
	if l == nil || model == "" || kind != KindSimilarity {
		return nil, false
	}
	h := DupTextHash(text)
	l.mu.Lock()
	defer l.mu.Unlock()
	if model != l.model {
		return nil, false
	}
	if v, ok := l.pending[h]; ok {
		return append([]float32(nil), v...), true
	}
	v, ok := l.entries[h]
	if !ok {
		return nil, false
	}
	return append([]float32(nil), v...), true
}

// Put stores v (normalized) for text in memory and queues it to be appended
// on the next Flush/Save.
func (l *DupVectorLog) Put(model string, kind Kind, text string, v []float32) error {
	if l == nil {
		return fmt.Errorf("%w: nil dup-vector log", ErrCache)
	}
	if model == "" || model != l.model {
		return fmt.Errorf("%w: model %q does not match dup-vector log model %q", ErrCache, model, l.model)
	}
	if kind != KindSimilarity {
		return fmt.Errorf("%w: dup-vector log only stores %s vectors (got %s)", ErrCache, KindSimilarity, kind)
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	u, ok := validRow(v, l.dim)
	if !ok || len(u) > maxVectorDim {
		return fmt.Errorf("%w: refusing to cache an unusable vector", ErrEmbed)
	}
	h := DupTextHash(text)
	if old, exists := l.pending[h]; exists && equalVec(old, u) {
		return nil
	}
	if old, exists := l.entries[h]; exists && equalVec(old, u) {
		delete(l.pending, h)
		return nil
	}
	l.dim = len(u)
	l.pending[h] = u
	return nil
}

// Len returns the number of unique vectors currently indexed in memory.
func (l *DupVectorLog) Len() int {
	if l == nil {
		return 0
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	n := len(l.entries)
	for h := range l.pending {
		if _, ok := l.entries[h]; !ok {
			n++
		}
	}
	return n
}

// Save flushes any pending vectors to dup-vectors.log under dup-vectors.lock.
func (l *DupVectorLog) Save() error {
	return l.Flush(context.Background())
}

// Flush acquires dup-vectors.lock, reopens and tail-scans dup-vectors.log to
// absorb any concurrent appends, appends pending records in one fsynced write,
// and releases the lock.
func (l *DupVectorLog) Flush(ctx context.Context) error {
	if l == nil {
		return nil
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if len(l.pending) == 0 {
		return nil
	}
	unlock, err := lockDupVectors(ctx, l.dir, l.lockWait)
	if err != nil {
		return err
	}
	defer unlock()

	f, err := l.syncLocked(ctx)
	if err != nil {
		return err
	}
	defer f.Close()

	// Collect pending entries not already identical on disk, in deterministic hash order.
	hashes := make([][sha256.Size]byte, 0, len(l.pending))
	for h, v := range l.pending {
		if onDisk, ok := l.entries[h]; ok && equalVec(onDisk, v) {
			continue
		}
		hashes = append(hashes, h)
	}
	if len(hashes) == 0 {
		clear(l.pending)
		return nil
	}
	slices.SortFunc(hashes, func(a, b [sha256.Size]byte) int {
		return bytes.Compare(a[:], b[:])
	})

	var buf bytes.Buffer
	for _, h := range hashes {
		v := l.pending[h]
		if l.dim != 0 && len(v) != l.dim {
			return dupCorrupt("pending vector width %d differs from log width %d", len(v), l.dim)
		}
		rec, err := encodeDupRecord(h, v)
		if err != nil {
			return err
		}
		buf.Write(rec)
	}

	raw := buf.Bytes()
	var werr error
	if _, werr = f.Write(raw); werr == nil {
		werr = atomicfile.Sync(f)
	}
	if werr != nil {
		if terr := atomicfile.Truncate(f, l.end); terr == nil {
			_ = atomicfile.Sync(f)
		}
		return fmt.Errorf("%w: append dup-vector log: %v", ErrCache, werr)
	}
	for _, h := range hashes {
		v := l.pending[h]
		l.entries[h] = v
		l.dim = len(v)
		l.recordCount++
	}
	l.end += int64(len(raw))
	clear(l.pending)
	return nil
}

// syncLocked reopens dup-vectors.log for appending (creating or replacing it on
// model mismatch) and tail-scans (or full-scans after a generation change) any
// records written by other processes into l.entries. Caller holds l.mu and
// dup-vectors.lock.
func (l *DupVectorLog) syncLocked(ctx context.Context) (*os.File, error) {
	if _, err := os.Stat(l.path); errors.Is(err, os.ErrNotExist) {
		// Create the initial file atomically via temp+rename so concurrent
		// readers never observe a 0-byte headerless file.
		if _, err := l.rewriteLocked(ctx, nil); err != nil {
			return nil, err
		}
		f, _, err := atomicfile.OpenAppend(l.path, os.O_APPEND)
		if err != nil {
			return nil, fmt.Errorf("%w: open dup-vector log: %v", ErrCache, err)
		}
		return f, nil
	}
	f, _, err := atomicfile.OpenAppend(l.path, os.O_APPEND)
	if err != nil {
		return nil, fmt.Errorf("%w: open dup-vector log: %v", ErrCache, err)
	}

	st, err := f.Stat()
	if err != nil {
		_ = f.Close()
		return nil, fmt.Errorf("%w: stat dup-vector log: %v", ErrCache, err)
	}
	size := st.Size()
	h, err := parseDupHeader(f, size)
	if err != nil {
		_ = f.Close()
		return nil, err
	}
	if h.model != l.model {
		_ = f.Close()
		if _, err := l.rewriteLocked(ctx, nil); err != nil {
			return nil, err
		}
		f2, _, err := atomicfile.OpenAppend(l.path, os.O_APPEND)
		if err != nil {
			return nil, fmt.Errorf("%w: reopen dup-vector log: %v", ErrCache, err)
		}
		return f2, nil
	}

	if l.valid && !l.modelMismatch && l.gen == h.gen && l.hdrLen == h.hdrLen && size >= l.end {
		// Same generation: tail-scan only new records appended by concurrent writers.
		if size > l.end {
			if err := l.scanRangeLocked(f, l.end, size, l.entries); err != nil {
				_ = f.Close()
				return nil, err
			}
			l.end = size
		}
		return f, nil
	}

	// New generation (another process compacted) or first sync: full-scan from header.
	diskEntries := map[[sha256.Size]byte][]float32{}
	l.dim = 0
	l.recordCount = 0
	if err := l.scanRangeLocked(f, h.hdrLen, size, diskEntries); err != nil {
		_ = f.Close()
		return nil, err
	}
	l.gen = h.gen
	l.hdrLen = h.hdrLen
	l.end = size
	l.entries = diskEntries
	l.valid = true
	l.modelMismatch = false
	return f, nil
}

// Compact rewrites dup-vectors.log under dup-vectors.lock, retaining every
// unique vector whose hash is in live (or all unique vectors when live is nil)
// and dropping dead, evicted, or superseded records. There is no fixed entry cap.
func (l *DupVectorLog) Compact(ctx context.Context, live map[[sha256.Size]byte]bool) (DupCompactStats, error) {
	var stats DupCompactStats
	if l == nil {
		return stats, nil
	}
	l.mu.Lock()
	defer l.mu.Unlock()

	unlock, err := lockDupVectors(ctx, l.dir, l.lockWait)
	if err != nil {
		return stats, err
	}
	defer unlock()

	// If the file doesn't exist yet and there's nothing pending, nothing to compact.
	if _, err := os.Stat(l.path); errors.Is(err, os.ErrNotExist) && len(l.pending) == 0 {
		return stats, nil
	}
	f, err := l.syncLocked(ctx)
	if err != nil {
		return stats, err
	}
	_ = f.Close()

	// Merge any pending entries into the live view before filtering.
	for h, v := range l.pending {
		l.entries[h] = v
	}
	clear(l.pending)

	stats.BytesBefore = l.end
	kept := make(map[[sha256.Size]byte][]float32, len(l.entries))
	for h, v := range l.entries {
		if live != nil && !live[h] {
			stats.Evicted++
			continue
		}
		kept[h] = v
	}
	gen, err := l.rewriteLocked(ctx, kept)
	if err != nil {
		return stats, err
	}
	stats.Compacted = true
	stats.Kept = len(kept)
	stats.BytesAfter = l.end
	stats.Generation = gen
	return stats, nil
}

// CompactLive compacts dup-vectors.log keeping only the DupText hashes of docs
// (all non-terminal open employer and digested board postings).
func (l *DupVectorLog) CompactLive(ctx context.Context, docs []Doc) (DupCompactStats, error) {
	live := dupLiveHashes(docs)
	return l.Compact(ctx, live)
}

func dupLiveHashes(docs []Doc) map[[sha256.Size]byte]bool {
	live := make(map[[sha256.Size]byte]bool, len(docs))
	for _, d := range docs {
		if isBlank(d.Description) {
			continue
		}
		live[DupTextHash(DupText(d.Title, d.Description))] = true
	}
	return live
}

// compactIfNeeded runs live-set compaction when the log has accumulated enough
// dead or superseded bytes to warrant rewriting.
func (l *DupVectorLog) compactIfNeeded(ctx context.Context, live map[[sha256.Size]byte]bool) (DupCompactStats, error) {
	if l == nil || len(live) == 0 {
		return DupCompactStats{}, nil
	}
	l.mu.Lock()
	dim := l.dim
	end := l.end
	hdrLen := l.hdrLen
	totalUnique := len(l.entries)
	liveUnique := 0
	for h := range l.entries {
		if live[h] {
			liveUnique++
		}
	}
	l.mu.Unlock()

	if dim == 0 || end <= hdrLen {
		return DupCompactStats{}, nil
	}
	liveBytes := int64(liveUnique) * dupRecSize(dim)
	deadBytes := end - hdrLen - liveBytes
	deadUnique := totalUnique - liveUnique
	if deadBytes < dupCompactMinBytes || (deadBytes <= liveBytes && deadUnique <= liveUnique) {
		return DupCompactStats{}, nil
	}
	return l.Compact(ctx, live)
}

// rewriteLocked writes kept entries into a temp file with a new generation,
// fsyncs, atomically renames over l.path, and syncs the directory. Caller holds
// l.mu and dup-vectors.lock.
func (l *DupVectorLog) rewriteLocked(ctx context.Context, kept map[[sha256.Size]byte][]float32) (uint64, error) {
	if err := os.MkdirAll(l.dir, 0o700); err != nil {
		return 0, fmt.Errorf("%w: create dir: %v", ErrCache, err)
	}
	gen := nextGeneration(l.gen)
	hdr := encodeDupHeader(l.model, gen)
	tmpPath := l.path + ".tmp"
	if rerr := os.Remove(tmpPath); rerr != nil && !errors.Is(rerr, os.ErrNotExist) {
		return 0, fmt.Errorf("%w: remove stale dup-vector compaction file: %v", ErrCache, rerr)
	}
	tmp, err := atomicfile.OpenFile(tmpPath, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return 0, fmt.Errorf("%w: create dup-vector compaction file: %v", ErrCache, err)
	}
	defer func() {
		if err != nil {
			_ = tmp.Close()
			_ = os.Remove(tmpPath)
		}
	}()

	bw := bufio.NewWriterSize(tmp, 1<<20)
	if _, err = bw.Write(hdr); err != nil {
		return 0, fmt.Errorf("%w: write dup-vector compaction header: %v", ErrCache, err)
	}
	off := int64(len(hdr))
	hashes := make([][sha256.Size]byte, 0, len(kept))
	for h := range kept {
		hashes = append(hashes, h)
	}
	slices.SortFunc(hashes, func(a, b [sha256.Size]byte) int {
		return bytes.Compare(a[:], b[:])
	})
	dim := 0
	for _, h := range hashes {
		if cerr := ctx.Err(); cerr != nil {
			err = fmt.Errorf("%w: dup-vector compaction cancelled: %w", ErrCache, cerr)
			return 0, err
		}
		v := kept[h]
		rec, rerr := encodeDupRecord(h, v)
		if rerr != nil {
			err = rerr
			return 0, err
		}
		if _, err = bw.Write(rec); err != nil {
			return 0, fmt.Errorf("%w: write dup-vector compaction record: %v", ErrCache, err)
		}
		off += int64(len(rec))
		dim = len(v)
	}
	if err = bw.Flush(); err != nil {
		return 0, fmt.Errorf("%w: flush dup-vector compaction: %v", ErrCache, err)
	}
	if err = atomicfile.Sync(tmp); err != nil {
		return 0, fmt.Errorf("%w: sync dup-vector compaction: %v", ErrCache, err)
	}
	if err = tmp.Close(); err != nil {
		return 0, fmt.Errorf("%w: close dup-vector compaction: %v", ErrCache, err)
	}
	if cerr := ctx.Err(); cerr != nil {
		err = fmt.Errorf("%w: dup-vector compaction cancelled: %w", ErrCache, cerr)
		return 0, err
	}
	if err = atomicfile.Rename(tmpPath, l.path); err != nil {
		return 0, fmt.Errorf("%w: replace dup-vector log: %v", ErrCache, err)
	}
	if serr := atomicfile.SyncDir(l.dir); serr != nil {
		return gen, fmt.Errorf("%w: sync dup-vector dir: %v", ErrCache, serr)
	}
	if kept == nil {
		kept = map[[sha256.Size]byte][]float32{}
	}
	l.gen = gen
	l.hdrLen = int64(len(hdr))
	l.end = off
	l.dim = dim
	l.recordCount = len(kept)
	l.entries = kept
	l.valid = true
	l.modelMismatch = false
	return gen, nil
}

// ResetDupVectorLog removes dup-vectors.log (and any leftover compaction temp
// file) under dir so OpenDupVectorLog starts empty, matching ResetVectorCache.
func ResetDupVectorLog(dir string) error {
	for _, name := range []string{DupVectorLogFileName, DupVectorLogFileName + ".tmp"} {
		if err := os.Remove(filepath.Join(dir, name)); err != nil && !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("%w: %v", ErrCache, err)
		}
	}
	return nil
}
