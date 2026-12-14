package semantic

import (
	"bytes"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"sort"

	"github.com/bharathvbcr/Vani/internal/atomicfile"
)

// CacheVersion is the cache-file format. Any other version is an error, as in
// kbsync's state file: guessing at an unknown layout would hide a problem.
const CacheVersion = 1

const (
	profileFileName = "semantic-profile.json"
	scoresFileName  = "semantic-scores.json"
)

// profileFile holds the embedded profile and its calibration for one
// (profile hash, model).
type profileFile struct {
	Version     int      `json:"version"`
	ProfileHash string   `json:"profile_hash"`
	Model       string   `json:"model"`
	Dim         int      `json:"dim"`
	Vectors     []string `json:"vectors"` // base64 little-endian float32, one per profile chunk
	Floor       float64  `json:"floor"`
	Ceil        float64  `json:"ceil"`
}

// entry is the cached verdict for one posting key.
type entry struct {
	TextHash string     `json:"text_hash"`
	Raw      float64    `json:"raw"`
	Score    float64    `json:"score"`
	Evidence []Evidence `json:"evidence,omitempty"`
	Thin     bool       `json:"thin,omitempty"` // fewer than minDistinctChunks distinct chunks
	Seq      uint64     `json:"seq"`            // write order; the smallest is evicted first
}

// scoreFile holds scored postings for one (profile hash, model).
type scoreFile struct {
	Version     int               `json:"version"`
	ProfileHash string            `json:"profile_hash"`
	Model       string            `json:"model"`
	NextSeq     uint64            `json:"next_seq"`
	Entries     map[string]*entry `json:"entries"`
}

func encodeVec(v []float32) string {
	b := make([]byte, 4*len(v))
	for i, x := range v {
		binary.LittleEndian.PutUint32(b[4*i:], math.Float32bits(x))
	}
	return base64.StdEncoding.EncodeToString(b)
}

func decodeVec(s string, dim int) ([]float32, error) {
	b, err := base64.StdEncoding.DecodeString(s)
	if err != nil {
		return nil, err
	}
	return decodeVecBytes(b, dim)
}

// decodeVecBytes decodes little-endian float32 bytes of width dim and verifies
// validRow invariants (finite values and non-zero L2 norm) without renormalizing
// or allocating a throwaway normalized slice.
func decodeVecBytes(b []byte, dim int) ([]float32, error) {
	if dim <= 0 || len(b) != 4*dim {
		return nil, fmt.Errorf("vector has %d bytes, want %d", len(b), 4*dim)
	}
	v := make([]float32, dim)
	if err := decodeVecBytesInto(b, v); err != nil {
		return nil, err
	}
	return v, nil
}

// decodeVecBytesInto decodes little-endian float32 bytes into dst (whose length
// must be len(b)/4) and verifies validRow invariants without renormalizing.
func decodeVecBytesInto(b []byte, dst []float32) error {
	dim := len(dst)
	if dim <= 0 || len(b) != 4*dim {
		return fmt.Errorf("vector has %d bytes, want %d", len(b), 4*dim)
	}
	var sq float64
	for i := range dst {
		x := math.Float32frombits(binary.LittleEndian.Uint32(b[4*i:]))
		f := float64(x)
		if math.IsNaN(f) || math.IsInf(f, 0) {
			return errors.New("vector is non-finite or zero")
		}
		sq += f * f
		dst[i] = x
	}
	n := math.Sqrt(sq)
	if n == 0 || math.IsInf(n, 0) || math.IsNaN(n) {
		return errors.New("vector is non-finite or zero")
	}
	return nil
}

func finite(xs ...float64) bool {
	for _, x := range xs {
		if math.IsNaN(x) || math.IsInf(x, 0) {
			return false
		}
	}
	return true
}

// readCache reads a cache file into out. missing is true (and err nil) when
// the file does not exist; an unreadable, oversized or malformed file is an
// ErrCache error.
func readCache(path string, out any) (missing bool, err error) {
	f, err := atomicfile.Open(path)
	if errors.Is(err, os.ErrNotExist) {
		return true, nil
	}
	if err != nil {
		return false, fmt.Errorf("%w: %v", ErrCache, err)
	}
	defer f.Close()
	raw, err := io.ReadAll(io.LimitReader(f, MaxCacheBytes+1))
	if err != nil {
		return false, fmt.Errorf("%w: read: %v", ErrCache, err)
	}
	if len(raw) > MaxCacheBytes {
		return false, fmt.Errorf("%w: %s is larger than %d bytes", ErrCache, path, MaxCacheBytes)
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	if err := dec.Decode(out); err != nil {
		return false, fmt.Errorf("%w: %s: %v", ErrCache, path, err)
	}
	if _, err := dec.Token(); err != io.EOF {
		return false, fmt.Errorf("%w: %s: trailing data", ErrCache, path)
	}
	return false, nil
}

// loadProfile returns the cached profile vectors when the file matches hash
// and model, nil when it is missing or belongs to another profile or model,
// and an error when it is malformed.
func loadProfile(path, hash, model string, nChunks int) (*profileData, error) {
	var pf profileFile
	missing, err := readCache(path, &pf)
	if err != nil || missing {
		return nil, err
	}
	if pf.Version != CacheVersion {
		return nil, fmt.Errorf("%w: %s has version %d, want %d", ErrCache, path, pf.Version, CacheVersion)
	}
	if pf.ProfileHash != hash || pf.Model != model {
		return nil, nil
	}
	if pf.Dim <= 0 || len(pf.Vectors) != nChunks || !finite(pf.Floor, pf.Ceil) || pf.Ceil-pf.Floor < minSpread {
		return nil, fmt.Errorf("%w: %s is inconsistent", ErrCache, path)
	}
	pd := &profileData{dim: pf.Dim, floor: pf.Floor, ceil: pf.Ceil}
	for i, s := range pf.Vectors {
		v, err := decodeVec(s, pf.Dim)
		if err != nil {
			return nil, fmt.Errorf("%w: %s vector %d: %v", ErrCache, path, i, err)
		}
		pd.vecs = append(pd.vecs, v)
	}
	return pd, nil
}

func saveProfile(path, hash, model string, pd *profileData) error {
	pf := profileFile{Version: CacheVersion, ProfileHash: hash, Model: model, Dim: pd.dim, Floor: pd.floor, Ceil: pd.ceil}
	for _, v := range pd.vecs {
		pf.Vectors = append(pf.Vectors, encodeVec(v))
	}
	raw, err := json.Marshal(pf)
	if err != nil {
		return fmt.Errorf("%w: %v", ErrCache, err)
	}
	if len(raw) > MaxCacheBytes {
		return fmt.Errorf("%w: profile cache would exceed %d bytes", ErrCache, MaxCacheBytes)
	}
	if err := atomicfile.Write(path, raw); err != nil {
		return fmt.Errorf("%w: %v", ErrCache, err)
	}
	return nil
}

// loadScores returns the cached scores when the file matches hash and model;
// a file for another profile or model is ignored (it is replaced on the next
// save); a malformed one is an error. An empty model accepts whichever model
// the file records for this hash (the cache-only lookup path, which loads no
// model); the result then carries that model, or "" when nothing is cached.
func loadScores(path, hash, model string) (*scoreFile, error) {
	fresh := &scoreFile{Version: CacheVersion, ProfileHash: hash, Model: model, Entries: map[string]*entry{}}
	var sf scoreFile
	missing, err := readCache(path, &sf)
	if err != nil {
		return nil, err
	}
	if missing {
		return fresh, nil
	}
	if sf.Version != CacheVersion {
		return nil, fmt.Errorf("%w: %s has version %d, want %d", ErrCache, path, sf.Version, CacheVersion)
	}
	if sf.ProfileHash != hash || (model != "" && sf.Model != model) {
		return fresh, nil
	}
	for k, e := range sf.Entries {
		if e == nil || k == "" || e.TextHash == "" || !finite(e.Raw, e.Score) || e.Score < 0 || e.Score > 1 || len(e.Evidence) > evidenceN {
			return nil, fmt.Errorf("%w: %s holds a malformed entry", ErrCache, path)
		}
		for _, ev := range e.Evidence {
			if !finite(ev.Cosine) {
				return nil, fmt.Errorf("%w: %s holds a malformed entry", ErrCache, path)
			}
		}
		if e.Seq >= sf.NextSeq {
			sf.NextSeq = e.Seq + 1
		}
	}
	if sf.Entries == nil {
		sf.Entries = map[string]*entry{}
	}
	return &sf, nil
}

// keepRule is what eviction keeps, the same rule the chunk-vector log follows
// (SetVectorPriority): live ranks the postings still browsable by TextHash (nil
// names no live set, and only age decides); mine holds the TextHashes this Warm
// scored, which count as the highest rank unless live ranks them.
type keepRule struct {
	live map[string]float64
	mine map[string]bool
}

// rank says whether a text is in the live set and how long it is kept.
func (k keepRule) rank(textHash string) (live bool, r float64) {
	if r, ok := k.live[textHash]; ok {
		return true, r
	}
	if k.live != nil && k.mine[textHash] {
		return true, math.Inf(1)
	}
	return false, 0
}

// evict drops entries until at most max remain: those outside the live set
// first, then the lowest rank, then the oldest written. It returns how many it
// dropped and how many of those were live: a live eviction means the cache is
// too small for the live set, and that posting will be scored again.
func (sf *scoreFile) evict(max int, keep keepRule) (evicted, evictedLive int) {
	if max < 0 {
		max = 0
	}
	if len(sf.Entries) <= max {
		return 0, 0
	}
	type cand struct {
		key  string
		e    *entry
		live bool
		rank float64
	}
	cs := make([]cand, 0, len(sf.Entries))
	for k, e := range sf.Entries {
		live, r := keep.rank(e.TextHash)
		cs = append(cs, cand{k, e, live, r})
	}
	sort.Slice(cs, func(i, j int) bool {
		a, b := cs[i], cs[j]
		switch {
		case a.live != b.live:
			return !a.live
		case a.rank != b.rank:
			return a.rank < b.rank
		case a.e.Seq != b.e.Seq:
			return a.e.Seq < b.e.Seq
		}
		return a.key < b.key
	})
	for _, c := range cs[:len(cs)-max] {
		delete(sf.Entries, c.key)
		evicted++
		if c.live {
			evictedLive++
		}
	}
	return evicted, evictedLive
}

// saveScores evicts down to max entries and writes the file, evicting more if
// the encoding would pass maxBytes: in proportion to the excess (with a little
// headroom), so one byte over does not cost half the cache.
func saveScores(path string, sf *scoreFile, max, maxBytes int, keep keepRule) (evicted, evictedLive int, err error) {
	evicted, evictedLive = sf.evict(max, keep)
	for {
		raw, err := json.Marshal(sf)
		if err != nil {
			return evicted, evictedLive, fmt.Errorf("%w: %v", ErrCache, err)
		}
		if len(raw) <= maxBytes {
			if err := atomicfile.Write(path, raw); err != nil {
				return evicted, evictedLive, fmt.Errorf("%w: %v", ErrCache, err)
			}
			return evicted, evictedLive, nil
		}
		n := len(sf.Entries)
		if n == 0 {
			return evicted, evictedLive, fmt.Errorf("%w: scores cache cannot fit in %d bytes", ErrCache, maxBytes)
		}
		target := int(int64(n) * int64(maxBytes) / int64(len(raw)) * 15 / 16)
		e, l := sf.evict(min(target, n-1), keep)
		evicted, evictedLive = evicted+e, evictedLive+l
	}
}
