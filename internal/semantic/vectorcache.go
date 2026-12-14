package semantic

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"

	"github.com/bharathvbcr/Vani/internal/atomicfile"
)

// VectorCacheVersion is the vector-cache file format. Any other version is an
// ErrCache error, as in cache.go.
const VectorCacheVersion = 1

const (
	vectorsFileName = "semantic-vectors.json"
	// DefaultVectorEntries caps cached vectors; the oldest are evicted first.
	// Sized so large open employer backlogs and digested job-board postings fit
	// together while staying well within MaxCacheBytes.
	DefaultVectorEntries = 25000
	// maxVectorDim bounds one cached vector's width.
	maxVectorDim = 8192
)

// VectorCache maps a text to its embedding, keyed by model id, kind and the
// sha256 of the text, so a changed model or prompt never reads another's
// vectors. It is the one place a label's or description's vector is kept: the
// similar-wording pass and the near-duplicate tiebreaker share it.
//
// It lives under dir (the stateDir/semantic folder) as semantic-vectors.json
// (the compacted snapshot) paired with semantic-vectors.journal (an append-only
// CRC32-checked binary delta log). Put changes memory only; Save acquires
// semantic-vectors.lock, replays any unseen journal tail from other processes,
// and appends only locally mutated keys to the journal in O(K) time. When the
// journal crosses its size, record-count, or byte-cap thresholds, Save
// atomically compacts all live entries into semantic-vectors.json and resets
// the journal under a bumped generation. A snapshot that cannot be read, is too
// big, has another version or holds a malformed vector is an ErrCache error at
// open: nothing is guessed from it.
type VectorCache struct {
	mu          sync.RWMutex
	path        string
	journalPath string
	max         int
	nextSeq     uint64
	entries     map[string]*vecEntry
	mutated     map[string]struct{} // keys added or updated locally since the last Save
	dirty       bool

	snapInfo       os.FileInfo
	snapBytes      int64
	snapshotGen    uint64
	journalInfo    os.FileInfo
	journalGen     uint64
	journalOffset  int64
	journalRecords int
}

type vecEntry struct {
	vec []float32
	seq uint64 // write order; the smallest is evicted first
}

type vectorFile struct {
	Version    int                `json:"version"`
	NextSeq    uint64             `json:"next_seq"`
	Generation uint64             `json:"generation,omitempty"`
	Entries    map[string]vecWire `json:"entries"`
}

// vecWire is one stored vector: base64 little-endian float32.
type vecWire struct {
	V string `json:"v"`
	S uint64 `json:"s"`
}

// OpenVectorCache opens (or starts) the vector cache under dir. maxEntries <= 0
// means DefaultVectorEntries.
func OpenVectorCache(dir string, maxEntries int) (*VectorCache, error) {
	if dir == "" {
		return nil, fmt.Errorf("%w: no directory", ErrCache)
	}
	if maxEntries <= 0 {
		maxEntries = DefaultVectorEntries
	}
	path := filepath.Join(dir, vectorsFileName)
	journalPath := filepath.Join(dir, vectorsJournalFileName)
	c := &VectorCache{
		path:        path,
		journalPath: journalPath,
		max:         maxEntries,
		entries:     map[string]*vecEntry{},
	}
	if err := c.loadFullLocked(); err != nil {
		return nil, err
	}
	return c, nil
}

type snapshotLoad struct {
	entries map[string]*vecEntry
	nextSeq uint64
	gen     uint64
	info    os.FileInfo
	bytes   int64
	missing bool
}

func loadVectorSnapshot(path string) (snapshotLoad, error) {
	res := snapshotLoad{entries: map[string]*vecEntry{}}
	f, err := atomicfile.Open(path)
	if errors.Is(err, os.ErrNotExist) {
		res.missing = true
		return res, nil
	}
	if err != nil {
		return snapshotLoad{}, fmt.Errorf("%w: %v", ErrCache, err)
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return snapshotLoad{}, fmt.Errorf("%w: stat: %v", ErrCache, err)
	}
	if st.Size() > MaxCacheBytes {
		return snapshotLoad{}, fmt.Errorf("%w: %s is larger than %d bytes", ErrCache, path, MaxCacheBytes)
	}
	raw, err := readBoundedFile(f, st.Size(), MaxCacheBytes)
	if err != nil {
		return snapshotLoad{}, fmt.Errorf("%w: read %s: %v", ErrCache, path, err)
	}
	if len(raw) > MaxCacheBytes {
		return snapshotLoad{}, fmt.Errorf("%w: %s is larger than %d bytes", ErrCache, path, MaxCacheBytes)
	}
	var vf vectorFileDecode
	vf.Entries.path = path
	if err := json.Unmarshal(raw, &vf); err != nil {
		return snapshotLoad{}, fmt.Errorf("%w: %s: %v", ErrCache, path, err)
	}
	if vf.Version != VectorCacheVersion {
		return snapshotLoad{}, fmt.Errorf("%w: %s has version %d, want %d", ErrCache, path, vf.Version, VectorCacheVersion)
	}
	entries := vf.Entries.entries
	if entries == nil {
		entries = map[string]*vecEntry{}
	}
	nextSeq := vf.Entries.nextSeq
	if vf.NextSeq > nextSeq {
		nextSeq = vf.NextSeq
	}
	res.entries = entries
	res.nextSeq = nextSeq
	res.gen = vf.Generation
	res.info = st
	res.bytes = int64(len(raw))
	return res, nil
}

// readBoundedFile reads f into a pre-sized buffer (avoiding io.ReadAll's
// repeated doubling copies) while still capping reads at maxBytes+1.
func readBoundedFile(f *os.File, hintSize int64, maxBytes int) ([]byte, error) {
	capSize := int(hintSize) + 1
	if capSize < 512 {
		capSize = 512
	}
	if capSize > maxBytes+1 {
		capSize = maxBytes + 1
	}
	buf := make([]byte, 0, capSize)
	for {
		if len(buf) == cap(buf) {
			if len(buf) > maxBytes {
				return buf, nil
			}
			nextCap := cap(buf) * 2
			if nextCap > maxBytes+1 {
				nextCap = maxBytes + 1
			}
			nb := make([]byte, len(buf), nextCap)
			copy(nb, buf)
			buf = nb
		}
		n, err := f.Read(buf[len(buf):cap(buf)])
		buf = buf[:len(buf)+n]
		if err == io.EOF {
			return buf, nil
		}
		if err != nil {
			return nil, err
		}
		if len(buf) > maxBytes {
			return buf, nil
		}
	}
}

type vectorFileDecode struct {
	Version    int           `json:"version"`
	NextSeq    uint64        `json:"next_seq"`
	Generation uint64        `json:"generation,omitempty"`
	Entries    vecEntriesMap `json:"entries"`
}

// vecEntriesMap decodes the "entries" JSON object directly into vecEntry values
// in a single pass, reusing one base64 scratch buffer and slab-allocating
// float32 backing arrays to eliminate intermediate vecWire/string allocations.
type vecEntriesMap struct {
	path    string
	entries map[string]*vecEntry
	nextSeq uint64
}

func (m *vecEntriesMap) UnmarshalJSON(data []byte) error {
	i := skipJSONWS(data, 0)
	if i >= len(data) {
		return errors.New("unexpected end of JSON input")
	}
	if bytes.Equal(bytes.TrimSpace(data[i:]), []byte("null")) {
		m.entries = map[string]*vecEntry{}
		return nil
	}
	if data[i] != '{' {
		return fmt.Errorf("cannot unmarshal %c into entries map", data[i])
	}
	i = skipJSONWS(data, i+1)

	// Estimate entry count (~4 KiB per entry) to minimize map growth.
	est := max(len(data)/4096, 16)
	entries := make(map[string]*vecEntry, est)
	var (
		nextSeq uint64
		b64Buf  = make([]byte, maxVectorDim*4+4)
		slab    []float32
	)
	const slabFloats = 1024 * 768 // ~3 MiB per slab

	if i < len(data) && data[i] == '}' {
		i = skipJSONWS(data, i+1)
		if i != len(data) {
			return errors.New("trailing data in entries")
		}
		m.entries = entries
		m.nextSeq = 0
		return nil
	}

	for {
		// Parse key string.
		keyRaw, nextI, escaped, err := scanJSONString(data, i)
		if err != nil {
			return err
		}
		var key string
		if escaped {
			if err := json.Unmarshal(data[i:nextI], &key); err != nil {
				return err
			}
		} else {
			key = string(keyRaw)
		}
		if !validVectorKey(key) {
			return errors.New("holds a malformed key")
		}
		i = skipJSONWS(data, nextI)
		if i >= len(data) || data[i] != ':' {
			return errors.New("expected ':' after entry key")
		}
		i = skipJSONWS(data, i+1)
		if i >= len(data) || data[i] != '{' {
			return errors.New("expected '{' for entry value")
		}
		i = skipJSONWS(data, i+1)

		var (
			vSlice   []byte
			vEscaped bool
			vFull    []byte
			seq      uint64
		)
		if i < len(data) && data[i] == '}' {
			i++
		} else {
			for {
				fk, nIdx, fkEsc, err := scanJSONString(data, i)
				if err != nil {
					return err
				}
				var field string
				if fkEsc {
					if err := json.Unmarshal(data[i:nIdx], &field); err != nil {
						return err
					}
				} else {
					field = string(fk)
				}
				i = skipJSONWS(data, nIdx)
				if i >= len(data) || data[i] != ':' {
					return errors.New("expected ':' after field name")
				}
				i = skipJSONWS(data, i+1)
				switch field {
				case "v":
					vs, nIdx2, esc, err := scanJSONString(data, i)
					if err != nil {
						return err
					}
					vSlice = vs
					vEscaped = esc
					if esc {
						vFull = data[i:nIdx2]
					}
					i = nIdx2
				case "s":
					u, nIdx2, err := scanJSONUint64(data, i)
					if err != nil {
						return err
					}
					seq = u
					i = nIdx2
				default:
					// Skip unknown field value cleanly via json.RawMessage.
					nIdx2, err := skipJSONValue(data, i)
					if err != nil {
						return err
					}
					i = nIdx2
				}
				i = skipJSONWS(data, i)
				if i >= len(data) {
					return errors.New("unexpected end of entry object")
				}
				if data[i] == ',' {
					i = skipJSONWS(data, i+1)
					continue
				}
				if data[i] == '}' {
					i++
					break
				}
				return errors.New("expected ',' or '}' in entry object")
			}
		}

		// Decode base64 vector once into b64Buf, then into slab.
		if vEscaped {
			var unescaped string
			if err := json.Unmarshal(vFull, &unescaped); err != nil {
				return fmt.Errorf("vector %q: %v", key, err)
			}
			vSlice = []byte(unescaped)
		}
		maxDec := base64.StdEncoding.DecodedLen(len(vSlice))
		if maxDec > len(b64Buf) {
			return fmt.Errorf("vector %q: vector has %d bytes", key, maxDec)
		}
		nDec, err := base64.StdEncoding.Decode(b64Buf, vSlice)
		if err != nil {
			return fmt.Errorf("vector %q: %v", key, err)
		}
		if nDec == 0 || nDec%4 != 0 || nDec/4 > maxVectorDim {
			return fmt.Errorf("vector %q: vector has %d bytes", key, nDec)
		}
		dim := nDec / 4
		if len(slab) < dim {
			slab = make([]float32, max(slabFloats, dim))
		}
		vec := slab[:dim:dim]
		slab = slab[dim:]
		if err := decodeVecBytesInto(b64Buf[:nDec], vec); err != nil {
			return fmt.Errorf("vector %q: %v", key, err)
		}
		entries[key] = &vecEntry{vec: vec, seq: seq}
		if seq >= nextSeq {
			nextSeq = seq + 1
		}

		i = skipJSONWS(data, i)
		if i >= len(data) {
			return errors.New("unexpected end of entries object")
		}
		if data[i] == ',' {
			i = skipJSONWS(data, i+1)
			continue
		}
		if data[i] == '}' {
			i = skipJSONWS(data, i+1)
			if i != len(data) {
				return errors.New("trailing data in entries")
			}
			m.entries = entries
			m.nextSeq = nextSeq
			return nil
		}
		return errors.New("expected ',' or '}' in entries object")
	}
}

func skipJSONWS(b []byte, i int) int {
	for i < len(b) {
		switch b[i] {
		case ' ', '\t', '\n', '\r':
			i++
		default:
			return i
		}
	}
	return i
}

// scanJSONString scans a JSON string starting at data[i] == '"', returning the
// raw interior bytes, the index immediately after the closing '"', and whether
// any backslash escape was encountered.
func scanJSONString(data []byte, i int) (raw []byte, next int, escaped bool, err error) {
	if i >= len(data) || data[i] != '"' {
		return nil, i, false, errors.New("expected '\"'")
	}
	start := i + 1
	for j := start; j < len(data); j++ {
		c := data[j]
		if c == '"' {
			return data[start:j], j + 1, escaped, nil
		}
		if c == '\\' {
			escaped = true
			j++ // skip escaped byte
			continue
		}
		if c < 0x20 {
			return nil, i, false, errors.New("invalid control character in string")
		}
	}
	return nil, i, false, errors.New("unterminated JSON string")
}

func scanJSONUint64(data []byte, i int) (uint64, int, error) {
	if i >= len(data) || data[i] < '0' || data[i] > '9' {
		return 0, i, errors.New("expected unsigned integer")
	}
	var v uint64
	start := i
	for i < len(data) && data[i] >= '0' && data[i] <= '9' {
		d := uint64(data[i] - '0')
		if v > (^uint64(0)-d)/10 {
			return 0, start, errors.New("uint64 overflow")
		}
		v = v*10 + d
		i++
	}
	return v, i, nil
}

func skipJSONValue(data []byte, i int) (int, error) {
	dec := json.NewDecoder(bytes.NewReader(data[i:]))
	var raw json.RawMessage
	if err := dec.Decode(&raw); err != nil {
		return i, err
	}
	return i + int(dec.InputOffset()), nil
}

func (c *VectorCache) loadFullLocked() error {
	snap, err := loadVectorSnapshot(c.path)
	if err != nil {
		return err
	}
	c.entries = snap.entries
	c.nextSeq = snap.nextSeq
	c.snapInfo = snap.info
	c.snapBytes = snap.bytes
	c.snapshotGen = snap.gen
	c.journalInfo = nil
	c.journalGen = 0
	c.journalOffset = 0
	c.journalRecords = 0

	if !snap.missing {
		jRes, err := replayJournalFile(c.journalPath, snap.gen, vecJournalHdrSize, c.entries, nil, c.nextSeq)
		if err != nil {
			return err
		}
		if jRes.matched {
			c.nextSeq = jRes.nextSeq
			c.journalInfo = jRes.info
			c.journalGen = jRes.gen
			c.journalOffset = jRes.validEnd
			c.journalRecords = jRes.records
		}
	}
	evictVectorEntries(c.entries, c.max)
	return nil
}

// Refresh brings an existing VectorCache handle up to date with on-disk changes
// made by other processes. When semantic-vectors.json is unchanged, it tails
// only newly appended bytes from semantic-vectors.journal without reopening or
// decoding the JSON snapshot. If the snapshot was compacted or replaced, it
// reloads the snapshot and replays its matching journal. Any unsaved local
// mutations are preserved.
func (c *VectorCache) Refresh() error {
	c.mu.Lock()
	defer c.mu.Unlock()

	st, err := os.Lstat(c.path)
	if errors.Is(err, os.ErrNotExist) {
		if c.snapInfo != nil {
			muts := c.snapshotMutatedLocked()
			c.entries = map[string]*vecEntry{}
			c.nextSeq = 0
			c.snapInfo = nil
			c.snapBytes = 0
			c.snapshotGen = 0
			c.journalInfo = nil
			c.journalGen = 0
			c.journalOffset = 0
			c.journalRecords = 0
			c.reapplyMutatedLocked(muts)
		}
		return nil
	}
	if err != nil {
		return fmt.Errorf("%w: %v", ErrCache, err)
	}

	if sameFileState(c.snapInfo, st) {
		// Snapshot unchanged; check journal for new tail records.
		jst, jerr := os.Lstat(c.journalPath)
		if errors.Is(jerr, os.ErrNotExist) {
			return nil
		}
		if jerr != nil {
			return fmt.Errorf("%w: %v", ErrCache, jerr)
		}
		if sameFileState(c.journalInfo, jst) && jst.Size() == c.journalOffset {
			return nil
		}
		startOff := int64(vecJournalHdrSize)
		incremental := false
		if c.journalGen == c.snapshotGen && c.journalOffset >= vecJournalHdrSize && jst.Size() >= c.journalOffset && sameFileInode(c.journalInfo, jst) {
			startOff = c.journalOffset
			incremental = true
		}
		jRes, err := replayJournalFile(c.journalPath, c.snapshotGen, startOff, c.entries, c.mutated, c.nextSeq)
		if err != nil {
			return err
		}
		if jRes.tornHdr {
			return nil
		}
		if jRes.matched {
			c.nextSeq = jRes.nextSeq
			c.journalInfo = jRes.info
			c.journalGen = jRes.gen
			c.journalOffset = jRes.validEnd
			if incremental {
				c.journalRecords += jRes.records
			} else {
				c.journalRecords = jRes.records
			}
			if jRes.records > 0 {
				evictVectorEntries(c.entries, c.max)
			}
			return nil
		}
		// Journal generation diverged (concurrent compaction raced our stat):
		// fall through to a full reload.
	}

	muts := c.snapshotMutatedLocked()
	if err := c.loadFullLocked(); err != nil {
		return err
	}
	c.reapplyMutatedLocked(muts)
	return nil
}

func sameFileState(a, b os.FileInfo) bool {
	return a != nil && b != nil && os.SameFile(a, b) && a.Size() == b.Size() && a.ModTime().Equal(b.ModTime())
}

func sameFileInode(a, b os.FileInfo) bool {
	return a != nil && b != nil && os.SameFile(a, b)
}

type pendingMut struct {
	key string
	vec []float32
	seq uint64
}

func (c *VectorCache) snapshotMutatedLocked() []pendingMut {
	if len(c.mutated) == 0 {
		return nil
	}
	muts := make([]pendingMut, 0, len(c.mutated))
	for k := range c.mutated {
		if e := c.entries[k]; e != nil {
			muts = append(muts, pendingMut{key: k, vec: e.vec, seq: e.seq})
		}
	}
	sort.Slice(muts, func(i, j int) bool {
		if muts[i].seq != muts[j].seq {
			return muts[i].seq < muts[j].seq
		}
		return muts[i].key < muts[j].key
	})
	return muts
}

func (c *VectorCache) reapplyMutatedLocked(muts []pendingMut) {
	if len(muts) == 0 {
		return
	}
	if c.mutated == nil {
		c.mutated = make(map[string]struct{}, len(muts))
	}
	for _, m := range muts {
		c.entries[m.key] = &vecEntry{vec: m.vec, seq: c.nextSeq}
		c.nextSeq++
		c.mutated[m.key] = struct{}{}
	}
	c.dirty = true
}

// vectorKey is model|kind|sha256(text). The model id and kind come from the
// embedder and this package, never from the text, so '|' cannot be forged by one.
func vectorKey(model string, kind Kind, text string) (string, bool) {
	if model == "" || strings.ContainsRune(model, '|') || kind == "" {
		return "", false
	}
	sum := sha256.Sum256([]byte(text))
	return model + "|" + string(kind) + "|" + hex.EncodeToString(sum[:]), true
}

func validVectorKey(k string) bool {
	parts := strings.Split(k, "|")
	return len(parts) == 3 && parts[0] != "" && parts[1] != "" && len(parts[2]) == 2*sha256.Size
}

func decodeAnyVec(s string) ([]float32, error) {
	b, err := base64.StdEncoding.DecodeString(s)
	if err != nil {
		return nil, err
	}
	if len(b) == 0 || len(b)%4 != 0 || len(b)/4 > maxVectorDim {
		return nil, fmt.Errorf("vector has %d bytes", len(b))
	}
	return decodeVecBytes(b, len(b)/4)
}

// Get returns a copy of the cached unit vector for text, if there is one.
func (c *VectorCache) Get(model string, kind Kind, text string) ([]float32, bool) {
	k, ok := vectorKey(model, kind, text)
	if !ok {
		return nil, false
	}
	c.mu.RLock()
	defer c.mu.RUnlock()
	e := c.entries[k]
	if e == nil {
		return nil, false
	}
	return append([]float32(nil), e.vec...), true
}

// GetReadOnly returns the cached unit vector for text without copying, if
// there is one. Callers must not mutate the returned slice; cached vectors are
// immutable once stored.
func (c *VectorCache) GetReadOnly(model string, kind Kind, text string) ([]float32, bool) {
	k, ok := vectorKey(model, kind, text)
	if !ok {
		return nil, false
	}
	c.mu.RLock()
	defer c.mu.RUnlock()
	e := c.entries[k]
	if e == nil {
		return nil, false
	}
	return e.vec, true
}

// Has reports whether a cached vector exists for (model, kind, text) without
// copying the vector.
func (c *VectorCache) Has(model string, kind Kind, text string) bool {
	k, ok := vectorKey(model, kind, text)
	if !ok {
		return false
	}
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.entries[k] != nil
}

// Models returns the sorted distinct model IDs present in the cache whose ID
// starts with prefix (empty prefix matches all models).
func (c *VectorCache) Models(prefix string) []string {
	c.mu.RLock()
	defer c.mu.RUnlock()
	seen := map[string]struct{}{}
	for k := range c.entries {
		m, _, ok := strings.Cut(k, "|")
		if !ok || m == "" {
			continue
		}
		if prefix != "" && !strings.HasPrefix(m, prefix) {
			continue
		}
		seen[m] = struct{}{}
	}
	if len(seen) == 0 {
		return nil
	}
	out := make([]string, 0, len(seen))
	for m := range seen {
		out = append(out, m)
	}
	sort.Strings(out)
	return out
}

// Put stores v (normalized) for text in memory; Save writes it. A vector that
// is the wrong shape, non-finite or zero is refused, never stored.
func (c *VectorCache) Put(model string, kind Kind, text string, v []float32) error {
	k, ok := vectorKey(model, kind, text)
	if !ok {
		return fmt.Errorf("%w: no model identity to key a vector by", ErrCache)
	}
	u, ok := validRow(v, 0)
	if !ok || len(u) > maxVectorDim {
		return fmt.Errorf("%w: refusing to cache an unusable vector", ErrEmbed)
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if old := c.entries[k]; old != nil && equalVec(old.vec, u) {
		return nil
	}
	c.entries[k] = &vecEntry{vec: u, seq: c.nextSeq}
	c.nextSeq++
	if c.mutated == nil {
		c.mutated = map[string]struct{}{}
	}
	c.mutated[k] = struct{}{}
	c.dirty = true
	return nil
}

func equalVec(a, b []float32) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// Len is the number of cached vectors.
func (c *VectorCache) Len() int {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return len(c.entries)
}

// Save acquires semantic-vectors.lock, replays any unseen journal tail from
// other processes, appends locally mutated entries to semantic-vectors.journal
// in O(K) time, and compacts into semantic-vectors.json when the journal
// crosses its size, record-count, or byte-cap thresholds. It writes nothing
// when nothing changed since the last Save.
func (c *VectorCache) Save() error {
	return c.SaveContext(context.Background())
}

// SaveContext is Save whose wait for semantic-vectors.lock also ends with ctx
// (it returns ctx's error then, and what it holds stays unsaved in memory for
// a later Save).
func (c *VectorCache) SaveContext(ctx context.Context) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.dirty {
		return nil
	}
	unlock, err := lockVectorCache(ctx, filepath.Dir(c.path), vectorLockWait)
	if err != nil {
		return err
	}
	defer unlock()

	muts := c.snapshotMutatedLocked()
	if len(muts) == 0 {
		c.mutated = nil
		c.dirty = false
		return nil
	}

	st, serr := os.Lstat(c.path)
	if errors.Is(serr, os.ErrNotExist) {
		// No baseline snapshot on disk yet: write initial snapshot + empty journal.
		merged := make(map[string]*vecEntry, len(muts))
		return c.compactLocked(merged, 0, c.snapshotGen, muts)
	}
	if serr != nil {
		return fmt.Errorf("%w: %v", ErrCache, serr)
	}

	var (
		entries        map[string]*vecEntry
		nextSeq        uint64
		snapInfo       os.FileInfo
		snapBytes      int64
		snapGen        uint64
		jRes           journalReplayResult
		curJournalRecs int
		reloaded       bool
	)

	if sameFileState(c.snapInfo, st) {
		// Fast path: baseline snapshot on disk is unchanged. Replay only unseen
		// journal tail records from other processes.
		entries = c.entries
		nextSeq = c.nextSeq
		snapInfo = c.snapInfo
		snapBytes = c.snapBytes
		snapGen = c.snapshotGen

		startOff := int64(vecJournalHdrSize)
		incremental := false
		if c.journalGen == snapGen && c.journalOffset >= vecJournalHdrSize {
			if jst, jerr := os.Lstat(c.journalPath); jerr == nil && jst.Size() >= c.journalOffset && sameFileInode(c.journalInfo, jst) {
				startOff = c.journalOffset
				incremental = true
			}
		}
		jRes, err = replayJournalFile(c.journalPath, snapGen, startOff, entries, c.mutated, nextSeq)
		if err != nil {
			return err
		}
		if jRes.matched {
			nextSeq = jRes.nextSeq
			c.nextSeq = nextSeq
			c.journalInfo = jRes.info
			c.journalGen = jRes.gen
			c.journalOffset = jRes.validEnd
			if incremental {
				c.journalRecords += jRes.records
			} else {
				c.journalRecords = jRes.records
			}
			curJournalRecs = c.journalRecords
		}
	} else {
		// Snapshot was compacted or replaced by another process: reload it and
		// replay its matching journal into a fresh map.
		reloaded = true
		snap, err := loadVectorSnapshot(c.path)
		if err != nil {
			return err
		}
		entries = snap.entries
		nextSeq = snap.nextSeq
		snapInfo = snap.info
		snapBytes = snap.bytes
		snapGen = snap.gen

		jRes, err = replayJournalFile(c.journalPath, snapGen, vecJournalHdrSize, entries, c.mutated, nextSeq)
		if err != nil {
			return err
		}
		if jRes.matched {
			nextSeq = jRes.nextSeq
			curJournalRecs = jRes.records
		}
	}

	// If the journal exists with a mismatched generation or torn header, compact
	// to restore a clean snapshot + journal pair.
	canAppend := !jRes.exists || jRes.matched
	var baseOffset int64 = vecJournalHdrSize
	if jRes.matched {
		baseOffset = jRes.validEnd
	}

	if canAppend {
		// Encode local mutations with monotonic seq values.
		assignSeq := nextSeq
		batch := make([]byte, 0, len(muts)*512)
		assigned := make([]uint64, len(muts))
		for i, m := range muts {
			assigned[i] = assignSeq
			batch, err = encodeJournalRecord(batch, m.key, assignSeq, m.vec)
			if err != nil {
				return err
			}
			assignSeq++
		}
		newJournalSize := baseOffset + int64(len(batch))
		newJournalRecs := curJournalRecs + len(muts)
		// Account for base64 (~4/3) + JSON framing expansion when checking MaxCacheBytes.
		withinCaps := newJournalSize <= vectorJournalMaxBytes &&
			newJournalRecs <= vectorJournalMaxRecords &&
			snapBytes+newJournalSize*3/2 <= MaxCacheBytes

		if withinCaps {
			newJInfo, err := c.appendJournalLocked(snapGen, baseOffset, jRes.tornTail, batch)
			if err != nil {
				return err
			}
			for i, m := range muts {
				entries[m.key] = &vecEntry{vec: m.vec, seq: assigned[i]}
			}
			evictVectorEntries(entries, c.max)
			if reloaded {
				c.entries = entries
				c.snapInfo = snapInfo
				c.snapBytes = snapBytes
				c.snapshotGen = snapGen
			}
			c.nextSeq = assignSeq
			c.journalInfo = newJInfo
			c.journalGen = snapGen
			c.journalOffset = newJournalSize
			c.journalRecords = newJournalRecs
			c.mutated = nil
			c.dirty = false
			return nil
		}
	}

	// Compaction path: merge all live entries, enforce entry & byte caps, write
	// fresh semantic-vectors.json and replace semantic-vectors.journal with an
	// empty header carrying the incremented generation.
	curGen := snapGen
	if jRes.gen > curGen {
		curGen = jRes.gen
	}
	return c.compactLocked(entries, nextSeq, curGen, muts)
}

func (c *VectorCache) appendJournalLocked(snapGen uint64, validOffset int64, tornTail bool, batch []byte) (os.FileInfo, error) {
	f, created, err := atomicfile.OpenAppend(c.journalPath, os.O_APPEND)
	if err != nil {
		return nil, fmt.Errorf("%w: open journal: %v", ErrCache, err)
	}
	defer f.Close()

	if created {
		hdr := encodeJournalHeader(snapGen)
		out := make([]byte, 0, len(hdr)+len(batch))
		out = append(out, hdr...)
		out = append(out, batch...)
		if _, err := f.Write(out); err != nil {
			return nil, fmt.Errorf("%w: write journal: %v", ErrCache, err)
		}
		if err := atomicfile.Sync(f); err != nil {
			return nil, fmt.Errorf("%w: sync journal: %v", ErrCache, err)
		}
		if err := atomicfile.SyncNew(c.journalPath); err != nil {
			return nil, fmt.Errorf("%w: %v", ErrCache, err)
		}
	} else {
		if tornTail {
			if err := atomicfile.Truncate(f, validOffset); err != nil {
				return nil, fmt.Errorf("%w: truncate torn journal tail: %v", ErrCache, err)
			}
		}
		if _, err := f.Write(batch); err != nil {
			return nil, fmt.Errorf("%w: append journal: %v", ErrCache, err)
		}
		if err := atomicfile.Sync(f); err != nil {
			return nil, fmt.Errorf("%w: sync journal: %v", ErrCache, err)
		}
	}
	st, err := f.Stat()
	if err != nil {
		return nil, fmt.Errorf("%w: stat journal: %v", ErrCache, err)
	}
	return st, nil
}

func (c *VectorCache) compactLocked(merged map[string]*vecEntry, nextSeq, curGen uint64, muts []pendingMut) error {
	for _, m := range muts {
		merged[m.key] = &vecEntry{vec: m.vec, seq: nextSeq}
		nextSeq++
	}
	evictVectorEntries(merged, c.max)
	newGen := nextGeneration(curGen)
	for {
		vf := vectorFile{
			Version:    VectorCacheVersion,
			NextSeq:    nextSeq,
			Generation: newGen,
			Entries:    make(map[string]vecWire, len(merged)),
		}
		for k, e := range merged {
			vf.Entries[k] = vecWire{V: encodeVec(e.vec), S: e.seq}
		}
		raw, err := json.Marshal(vf)
		if err != nil {
			return fmt.Errorf("%w: %v", ErrCache, err)
		}
		if len(raw) <= MaxCacheBytes {
			if err := atomicfile.Write(c.path, raw); err != nil {
				return fmt.Errorf("%w: %v", ErrCache, err)
			}
			if err := atomicfile.Write(c.journalPath, encodeJournalHeader(newGen)); err != nil {
				return fmt.Errorf("%w: %v", ErrCache, err)
			}
			snapInfo, _ := os.Lstat(c.path)
			jInfo, _ := os.Lstat(c.journalPath)
			c.entries = merged
			c.nextSeq = nextSeq
			c.snapInfo = snapInfo
			c.snapBytes = int64(len(raw))
			c.snapshotGen = newGen
			c.journalInfo = jInfo
			c.journalGen = newGen
			c.journalOffset = vecJournalHdrSize
			c.journalRecords = 0
			c.mutated = nil
			c.dirty = false
			return nil
		}
		if len(merged) == 0 {
			return fmt.Errorf("%w: vector cache cannot fit in %d bytes", ErrCache, MaxCacheBytes)
		}
		evictVectorEntries(merged, len(merged)/2)
	}
}

// evictVectorEntries drops the oldest entries until at most max remain.
func evictVectorEntries(entries map[string]*vecEntry, max int) {
	drop := len(entries) - max
	if drop <= 0 {
		return
	}
	if drop <= 64 {
		// Fast path for incremental saves: find the drop smallest (seq, key)
		// entries without allocating an O(N) keys slice or sorting all N keys.
		type victim struct {
			key string
			seq uint64
		}
		victims := make([]victim, 0, drop)
		var maxIdx int
		less := func(a, b victim) bool {
			if a.seq != b.seq {
				return a.seq < b.seq
			}
			return a.key < b.key
		}
		for k, e := range entries {
			v := victim{key: k, seq: e.seq}
			if len(victims) < drop {
				victims = append(victims, v)
				if len(victims) == 1 || less(victims[maxIdx], v) {
					maxIdx = len(victims) - 1
				}
				continue
			}
			if less(v, victims[maxIdx]) {
				victims[maxIdx] = v
				maxIdx = 0
				for i := 1; i < len(victims); i++ {
					if less(victims[maxIdx], victims[i]) {
						maxIdx = i
					}
				}
			}
		}
		for _, v := range victims {
			delete(entries, v.key)
		}
		return
	}
	keys := make([]string, 0, len(entries))
	for k := range entries {
		keys = append(keys, k)
	}
	sort.Slice(keys, func(i, j int) bool {
		a, b := entries[keys[i]], entries[keys[j]]
		if a.seq != b.seq {
			return a.seq < b.seq
		}
		return keys[i] < keys[j]
	})
	for _, k := range keys[:drop] {
		delete(entries, k)
	}
}

// ResetVectorCache removes both the snapshot and delta journal files under dir
// so OpenVectorCache starts empty. A cache holds nothing its model cannot
// recompute, so a caller that got ErrCache from OpenVectorCache may reset and
// reopen, and say it did (the way the score cache is rebuilt).
func ResetVectorCache(dir string) error {
	for _, name := range []string{vectorsFileName, vectorsJournalFileName} {
		if err := os.Remove(filepath.Join(dir, name)); err != nil && !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("%w: %v", ErrCache, err)
		}
	}
	return nil
}
