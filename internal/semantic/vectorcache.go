package semantic

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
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
// It lives in one file under dir (the stateDir/semantic folder). Put changes
// memory only; Save acquires semantic-vectors.lock, reloads on-disk entries,
// merges only locally mutated keys, evicts the oldest vectors past the entry
// cap and past MaxCacheBytes, and writes the file atomically. A file that
// cannot be read, is too big, has another version or holds a malformed vector
// is an ErrCache error at open: nothing is guessed from it.
type VectorCache struct {
	mu      sync.RWMutex
	path    string
	max     int
	nextSeq uint64
	entries map[string]*vecEntry
	mutated map[string]struct{} // keys added or updated locally since the last Save
	dirty   bool
}

type vecEntry struct {
	vec []float32
	seq uint64 // write order; the smallest is evicted first
}

type vectorFile struct {
	Version int                `json:"version"`
	NextSeq uint64             `json:"next_seq"`
	Entries map[string]vecWire `json:"entries"`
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
	entries, nextSeq, _, err := loadVectorEntries(path)
	if err != nil {
		return nil, err
	}
	return &VectorCache{path: path, max: maxEntries, nextSeq: nextSeq, entries: entries}, nil
}

func loadVectorEntries(path string) (map[string]*vecEntry, uint64, bool, error) {
	entries := map[string]*vecEntry{}
	var vf vectorFile
	missing, err := readCache(path, &vf)
	if err != nil {
		return nil, 0, false, err
	}
	if missing {
		return entries, 0, true, nil
	}
	if vf.Version != VectorCacheVersion {
		return nil, 0, false, fmt.Errorf("%w: %s has version %d, want %d", ErrCache, path, vf.Version, VectorCacheVersion)
	}
	var nextSeq uint64
	for k, w := range vf.Entries {
		if !validVectorKey(k) {
			return nil, 0, false, fmt.Errorf("%w: %s holds a malformed key", ErrCache, path)
		}
		v, err := decodeAnyVec(w.V)
		if err != nil {
			return nil, 0, false, fmt.Errorf("%w: %s vector %q: %v", ErrCache, path, k, err)
		}
		entries[k] = &vecEntry{vec: v, seq: w.S}
		if w.S >= nextSeq {
			nextSeq = w.S + 1
		}
	}
	if vf.NextSeq > nextSeq {
		nextSeq = vf.NextSeq
	}
	return entries, nextSeq, false, nil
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
	return decodeVec(s, len(b)/4)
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

// Save acquires semantic-vectors.lock, reloads the current on-disk cache,
// merges only locally mutated entries while advancing nextSeq, evicts the
// oldest vectors past the entry cap and MaxCacheBytes, and writes the file
// atomically. It writes nothing when nothing changed since the last Save.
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

	merged, nextSeq, _, err := loadVectorEntries(c.path)
	if err != nil {
		return err
	}
	if len(c.mutated) > 0 {
		mutKeys := make([]string, 0, len(c.mutated))
		for k := range c.mutated {
			if c.entries[k] != nil {
				mutKeys = append(mutKeys, k)
			}
		}
		sort.Slice(mutKeys, func(i, j int) bool {
			a, b := c.entries[mutKeys[i]], c.entries[mutKeys[j]]
			if a.seq != b.seq {
				return a.seq < b.seq
			}
			return mutKeys[i] < mutKeys[j]
		})
		for _, k := range mutKeys {
			e := c.entries[k]
			merged[k] = &vecEntry{vec: e.vec, seq: nextSeq}
			nextSeq++
		}
	}
	evictVectorEntries(merged, c.max)
	for {
		vf := vectorFile{Version: VectorCacheVersion, NextSeq: nextSeq, Entries: make(map[string]vecWire, len(merged))}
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
			c.entries = merged
			c.nextSeq = nextSeq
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
	if len(entries) <= max {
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
	for _, k := range keys[:len(keys)-max] {
		delete(entries, k)
	}
}

// ResetVectorCache removes the cache file under dir so OpenVectorCache starts
// empty. A cache holds nothing its model cannot recompute, so a caller that got
// ErrCache from OpenVectorCache may reset and reopen, and say it did (the way
// the score cache is rebuilt).
func ResetVectorCache(dir string) error {
	if err := os.Remove(filepath.Join(dir, vectorsFileName)); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("%w: %v", ErrCache, err)
	}
	return nil
}
