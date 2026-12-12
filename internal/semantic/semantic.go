// Package semantic scores how well a job posting matches the owner's resume
// knowledge base with text embeddings, so synonyms and context match where a
// keyword list misses them ("k8s" against "Kubernetes").
//
// The embedding engine is behind the Embedder interface; Tessl's EmbeddingGemma
// 2 binding (embedgemma2.Model.EmbedTexts(ctx, texts, prompt, truncateDim))
// is adapted to it elsewhere. Kind mirrors that binding's prompt names.
//
// Data flow, and what each rule guards:
//
//   - A Profile holds chunks of the bank: role titles, skill terms and bullet
//     text only (profile.go). Org names, dates, locations and every contact
//     field never reach an Embedder.
//   - ChunkPosting cuts a posting into bounded chunks (text.go). Posting text
//     is untrusted: it is only embedded, never executed or followed.
//   - Matcher.Warm embeds and scores postings and caches the result; the
//     interactive Matcher.Lookup is cache-only and never calls the Embedder.
//   - No model, a failing model or a malformed answer yields an "unavailable" or
//     "failed" report, never a score of 0.
package semantic

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"hash"
	"math"
	"strconv"
	"sync"
	"time"
)

// Kind names the embedding prompt, with the strings Tessl's EmbedTexts takes.
type Kind string

const (
	// KindQuery embeds text as a search query. Posting chunks use it.
	KindQuery Kind = "query"
	// KindDocument embeds text as a document. Profile chunks use it.
	KindDocument Kind = "document"
	// KindSimilarity embeds text for symmetric pair similarity (the
	// snapshot's "STS" prompt): near-duplicate postings, matching labels. An
	// embedder whose model has no such prompt answers ErrUnavailable.
	KindSimilarity Kind = "STS"
)

// Embedder turns texts into embedding rows. Implementations return one row per
// text, each of the same width; rows are expected to be L2-normalized but the
// matcher re-normalizes and rejects NaN, infinite and zero rows. Model is the
// identity used in cache keys: it must change when the model or its output
// width changes.
type Embedder interface {
	Embed(ctx context.Context, texts []string, kind Kind) ([][]float32, error)
	Model() string
}

// Errors. All are matchable with errors.Is.
var (
	// ErrUnavailable is what an Embedder returns when no model can run. The
	// matcher reports it as Unavailable and never scores around it.
	ErrUnavailable = errors.New("semantic: embedding model unavailable")
	// ErrEmpty means the profile has nothing embeddable.
	ErrEmpty = errors.New("semantic: profile has no embeddable content")
	// ErrCache wraps every cache-file problem.
	ErrCache = errors.New("semantic: cache")
	// ErrEmbed means an Embedder answered with something unusable (wrong row
	// count or width, NaN, a zero vector, a panic).
	ErrEmbed = errors.New("semantic: embedder returned an unusable result")
	// ErrCalibration means the floor and ceiling anchors are too close for the
	// mapping to mean anything.
	ErrCalibration = errors.New("semantic: calibration anchors are degenerate")
)

// Bounds. All are ceilings, not targets.
const (
	// Version is the scoring version, folded into Profile.Hash. Bump it when the
	// anchors, the calibration or the scoring change, so cached scores and the
	// profile's floor and ceiling are recomputed. A bump costs seconds: the
	// profile and anchors are embedded again and every posting is rescored from
	// the chunk-vector log. 4: the ceiling anchor is the target cut into
	// sentences like a posting, not its first 512 bytes as one chunk. 5: the
	// ceiling anchor averages its best third of sentences (anchorDepth), as a
	// posting averages its best third of chunks, not all of them.
	Version = 5

	// ChunkVersion is how postings are cut and embedded, and is the only version
	// the chunk-vector log is keyed on (its header). Bump it only when
	// ChunkPosting, the chunk text or the way chunks are embedded changes: the
	// log is then replaced and every posting embedded again, which for the
	// owner's ledger is hours of model time. A scoring change bumps Version
	// instead.
	ChunkVersion = 3

	// MaxBatch is the most texts one Embed call takes.
	MaxBatch = 32
	// MaxProfileChunks and MaxProfileChunkBytes bound a Profile.
	MaxProfileChunks     = 512
	MaxProfileChunkBytes = 1024
	// MaxPostingChunks and MaxPostingChunkBytes bound ChunkPosting.
	MaxPostingChunks     = 24
	MaxPostingChunkBytes = 512
	// MaxDescriptionBytes is how much of a description is read.
	MaxDescriptionBytes = 256 << 10
	// MaxWarmDocs caps the postings one Warm call scores.
	MaxWarmDocs = 5000
	// DefaultMaxEntries caps cached postings. Past it, those outside the live set
	// (Matcher.SetVectorPriority) are evicted first, then the lowest ranked, then
	// the oldest. It sits above the browsable postings the owner's boards hold
	// (about 29,000 on 2026-11-12; at 20,000 the warmers re-scored the overflow
	// forever) and below what MaxCacheBytes holds: an entry encodes to ~620 bytes
	// on the owner's state (12.3 MB for 20,000 entries on 2026-11-13) but to about
	// 3 KB at worst (three 120-rune snippets that all JSON-escape), and 80,000 of
	// those are about 256 MiB.
	DefaultMaxEntries = 80000
	// MaxCacheBytes caps a cache file, on read and on write (the score cache, the
	// profile cache and the vector cache each).
	MaxCacheBytes = 256 << 20

	topChunks    = 8   // m: chunk maxima averaged into the raw score
	evidenceN    = 3   // evidence items kept
	snippetRunes = 120 // posting snippet length in evidence
	titleWeight  = 2.0
	minSpread    = 0.02 // smallest ceiling-floor gap calibration accepts
	maxConsecBad = 3    // consecutive failed Embed calls before Warm stops
	// nearDupCos is the cosine at or above which two posting chunks count as
	// one in the top-m mean; minDistinctChunks is the fewest distinct chunks
	// a match needs before it is more than thin.
	nearDupCos        = 0.92
	minDistinctChunks = 2
)

// Doc is a posting to score. Key is the caller's identity for it (posting.Key).
type Doc struct {
	Key         string
	Title       string
	Description string
}

// Evidence is one reason for a score: a posting chunk and the profile chunk it
// matched best.
type Evidence struct {
	Snippet string  `json:"snippet"` // posting chunk, at most 120 runes
	Label   string  `json:"label"`   // profile chunk label: a role title or "skills"
	Cosine  float64 `json:"cosine"`
}

// Match is the cached verdict for one posting.
type Match struct {
	Score    float64 // calibrated, 0 to 1
	Raw      float64 // aggregate cosine before calibration
	Evidence []Evidence
	Model    string
	// Thin is true when the posting gave fewer than minDistinctChunks
	// distinct chunks (a title alone, text the chunker cannot split): the
	// score rests on too little to rank by, and callers treat it as unknown.
	Thin bool
}

// DupPoolReport holds per-pool counts for a pool-aware duplicate-vector warm
// (WarmDupPools). Scored + Cached + Failed + Skipped covers the distinct
// postings attributed to that pool.
type DupPoolReport struct {
	Scored  int `json:"scored"`
	Cached  int `json:"cached"`
	Failed  int `json:"failed"`
	Skipped int `json:"skipped"`
}

// Report says what a Warm call did. Scored + Cached + Rescored + Failed +
// Skipped covers the distinct postings it was given.
type Report struct {
	Scored      int    // postings embedded and scored now
	Cached      int    // postings that already had a current score
	Rescored    int    // postings scored now from stored chunk vectors, with no embedding (max does not limit them)
	Failed      int    // postings that could not be scored
	Skipped     int    // postings not attempted: over max, or the run stopped first
	Unavailable bool   // the embedding model was unavailable
	Canceled    bool   // the context ended before the run did
	Err         string // first problem, empty when none

	// Pool-aware duplicate-vector warm counts (WarmDupPools). Nil for regular
	// semantic matching warms and single-slice WarmDupVectors calls.
	EmployerPool *DupPoolReport
	BoardPool    *DupPoolReport

	// The chunk-vector log (vectors.go). None of these changes how a posting is
	// counted above: a posting whose vectors could not be used is embedded.
	VectorsStale     int           // stored vectors skipped: the posting now chunks into a different count
	VectorsCorrupt   int           // records that failed their checksum or shape, read or shed by a compaction
	VectorsTornBytes int64         // bytes of an incomplete tail cut off (a crash or interrupted append)
	VectorsDamage    *VectorDamage // where the log was cut back and what it cost; nil when nothing was lost
	VectorsRebuilt   bool          // the log was corrupt or the wrong width and was removed; vectors are re-embedded as max allows
	VectorsAppended  int           // postings whose vectors were stored this call
	VectorsRefused   int           // postings whose vectors could not be stored (bound reached, or ranked below everything it would evict; write failed)
	VectorsEvicted   int           // postings dropped by a compaction (outside the live set, then lowest priority, then oldest)
	VectorsCompacted bool          // the log was compacted
	VectorsCount     int           // postings with stored vectors when the call ended
	VectorsBytes     int64         // log size when the call ended
	VectorsErr       string        // first problem with the log, empty when none; scoring went on without it

	// The score cache (cache.go). A live eviction means the cache is smaller
	// than the live set: that posting will be scored again by a later warm.
	ScoresEvicted     int // scored postings dropped to stay within DefaultMaxEntries and MaxCacheBytes
	ScoresEvictedLive int // of those, postings in the live set (SetVectorPriority)
}

// TextHash identifies a posting's scored text: the first 16 bytes of sha256
// over "<len(title)>:<title>\x00<len(description)>:<description>", in hex. The
// hash keys every stored vector and score, so these bytes must never change
// (texthash_test.go holds it to the first implementation).
//
// The Jobs views hash every listed posting on every list, so the text is fed
// to the hash through one bounded, pooled buffer rather than copied whole first
// (fmt.Fprintf grew a buffer the size of the description per call).
func TextHash(title, description string) string {
	h := sha256.New()
	bp := textHashBufs.Get().(*[]byte)
	defer textHashBufs.Put(bp)
	buf := append(strconv.AppendInt((*bp)[:0], int64(len(title)), 10), ':')
	h.Write(buf)
	hashString(h, buf, title)
	buf = append(strconv.AppendInt(append(buf[:0], 0), int64(len(description)), 10), ':')
	h.Write(buf)
	hashString(h, buf, description)
	return hex.EncodeToString(h.Sum(nil)[:16])
}

// textHashChunk bounds the bytes TextHash copies at a time.
const textHashChunk = 4 << 10

// textHashBufs reuses TextHash's chunk buffers: the hash consumes each chunk
// before Write returns, so a buffer is free again when TextHash ends.
var textHashBufs = sync.Pool{New: func() any {
	b := make([]byte, 0, textHashChunk)
	return &b
}}

// hashString writes s to h through buf's capacity, a chunk at a time.
func hashString(h hash.Hash, buf []byte, s string) {
	buf = buf[:cap(buf)]
	for len(s) > 0 {
		n := copy(buf, s)
		h.Write(buf[:n])
		s = s[n:]
	}
}

// dot is the cosine of two vectors of equal width that validRow normalized.
func dot(a, b []float32) float64 {
	var s float64
	for i := range a {
		s += float64(a[i]) * float64(b[i])
	}
	return s
}

// validRow returns a unit-length copy of v, or false when v has the wrong
// width (dim 0 accepts any width above 0), a NaN or infinite value, or no
// length.
func validRow(v []float32, dim int) ([]float32, bool) {
	if len(v) == 0 || (dim > 0 && len(v) != dim) {
		return nil, false
	}
	var sq float64
	for _, x := range v {
		f := float64(x)
		if math.IsNaN(f) || math.IsInf(f, 0) {
			return nil, false
		}
		sq += f * f
	}
	n := math.Sqrt(sq)
	if n == 0 || math.IsInf(n, 0) || math.IsNaN(n) {
		return nil, false
	}
	out := make([]float32, len(v))
	for i, x := range v {
		out[i] = float32(float64(x) / n)
	}
	return out, true
}

// TrackedEmbedder wraps an Embedder so a closer can wait until Embed calls
// that have started have returned. callEmbed pins one hold before its
// goroutine and still returns on ctx.Done without waiting; Embed keeps that
// hold until the inner Embed returns. The holds are a count under mu: when it
// leaves zero a drain channel is made, and when it returns to zero that
// channel is closed and the callbacks AfterDrain registered are started. So
// Wait and AfterDrain never park a goroutine, the count may rise again at any
// time (a later drain gets a new channel), and no lock is held while a
// callback or another tracker is called.
//
// A closer seals the tracker before it closes the model (SealIfIdle, or
// SealAtDrain to seal at the instant the count next reaches zero). A sealed
// tracker takes no new hold: pin reserves nothing and Embed returns an error
// wrapping ErrUnavailable without calling the inner Embed, so no call can
// enter a model that is being closed. Sealing is for good.
type TrackedEmbedder struct {
	Embedder
	mu         sync.Mutex
	pins       int           // reservations not yet inside Embed
	holds      int           // pins plus Embed calls inside; zero is drained
	drained    chan struct{} // non-nil while holds > 0; closed when it returns to zero
	after      []func()      // run when holds next returns to zero
	sealed     bool          // no new hold is taken
	sealAtZero bool          // seal when holds next returns to zero
}

// errSealed is what Embed returns on a sealed tracker.
var errSealed = fmt.Errorf("%w: embedder is closed", ErrUnavailable)

// TrackEmbedder returns a tracker around e. A tracker is returned as itself.
func TrackEmbedder(e Embedder) *TrackedEmbedder {
	if e == nil {
		return nil
	}
	if t, ok := e.(*TrackedEmbedder); ok {
		return t
	}
	return &TrackedEmbedder{Embedder: e}
}

// hold adds one to the count; mu is held.
func (t *TrackedEmbedder) hold() {
	if t.holds == 0 {
		t.drained = make(chan struct{})
	}
	t.holds++
}

// drop takes one from the count; mu is held. At zero it closes the drain
// channel, seals the tracker if SealAtDrain asked for it, and hands back the
// callbacks to start once mu is released.
func (t *TrackedEmbedder) drop() []func() {
	if t.holds == 0 {
		panic("semantic: TrackedEmbedder released more holds than it took")
	}
	t.holds--
	if t.holds > 0 {
		return nil
	}
	close(t.drained)
	t.drained = nil
	if t.sealAtZero {
		t.sealed, t.sealAtZero = true, false
	}
	fs := t.after
	t.after = nil
	return fs
}

// startAll starts each callback in its own goroutine.
func startAll(fs []func()) {
	for _, f := range fs {
		go f()
	}
}

// pin reserves one hold before callEmbed's goroutine enters Embed. When t
// wraps another tracker the reservation is made there too: the call that
// enters t.Embed then enters the inner Embed with its own pin to consume, so
// it never takes a pin another user of the inner tracker made. Neither lock
// is held while the other tracker is called. A sealed tracker reserves
// nothing, and gives back the inner reservation it made on the way (a sealed
// inner tracker made none).
func (t *TrackedEmbedder) pin() {
	in, _ := t.Embedder.(*TrackedEmbedder)
	if in != nil {
		in.pin()
	}
	t.mu.Lock()
	if t.sealed {
		t.mu.Unlock()
		if in != nil {
			in.unpin()
		}
		return
	}
	t.pins++
	t.hold()
	t.mu.Unlock()
}

// unpin drops a pin whose goroutine ended without Embed, on t and on the
// tracker t wraps, if any. With no pin left it does nothing.
func (t *TrackedEmbedder) unpin() {
	t.mu.Lock()
	if t.pins == 0 {
		t.mu.Unlock()
		return
	}
	t.pins--
	fs := t.drop()
	t.mu.Unlock()
	startAll(fs)
	if in, ok := t.Embedder.(*TrackedEmbedder); ok {
		in.unpin()
	}
}

// begin turns a pin into Embed's hold, or adds one when Embed was not pinned.
// On a sealed tracker it takes nothing and reports false (a sealed tracker has
// no pin left: it sealed with none held and reserves none after).
func (t *TrackedEmbedder) begin() bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.pins > 0 {
		t.pins--
		return true
	}
	if t.sealed {
		return false
	}
	t.hold()
	return true
}

// end drops Embed's hold.
func (t *TrackedEmbedder) end() {
	t.mu.Lock()
	fs := t.drop()
	t.mu.Unlock()
	startAll(fs)
}

// Embed keeps its hold until the inner Embed returns, or panics. On a sealed
// tracker it returns an error wrapping ErrUnavailable and calls nothing.
func (t *TrackedEmbedder) Embed(ctx context.Context, texts []string, kind Kind) ([][]float32, error) {
	if !t.begin() {
		return nil, errSealed
	}
	defer t.end()
	return t.Embedder.Embed(ctx, texts, kind)
}

// Wait reports whether every pinned or in-flight Embed has returned within d.
// With none it answers true at once; with a bound of zero or less and one
// still held it answers false at once. Otherwise it waits for the drain or
// the bound, whichever comes first, and starts no goroutine. The bound is the
// caller's; Wait does not call Close.
func (t *TrackedEmbedder) Wait(d time.Duration) bool {
	t.mu.Lock()
	ch := t.drained
	t.mu.Unlock()
	if ch == nil {
		return true
	}
	if d <= 0 {
		return false
	}
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ch:
		return true
	case <-timer.C:
		select {
		case <-ch:
			return true
		default:
			return false
		}
	}
}

// AfterDrain runs f exactly once, in a new goroutine, when the count of
// pinned and in-flight Embed calls next reaches zero: at once if it is zero
// now. Nothing waits meanwhile; f is kept in a list until that drain. It does
// not seal: a call that starts after the drain is not waited for and may run
// beside f (the Ranker lets its gate go this way, rank.go release). A closer
// uses SealAtDrain instead.
func (t *TrackedEmbedder) AfterDrain(f func()) {
	t.mu.Lock()
	if t.holds == 0 {
		t.mu.Unlock()
		go f()
		return
	}
	t.after = append(t.after, f)
	t.mu.Unlock()
}

// SealIfIdle seals t if nothing is pinned or inside Embed, in one step under
// its lock, and reports whether t is sealed: true if it sealed now or was
// sealed before, false (and nothing changed) if a call is held. After true no
// Embed can start on t, so the model under it may be closed.
func (t *TrackedEmbedder) SealIfIdle() bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.sealed {
		return true
	}
	if t.holds > 0 {
		return false
	}
	t.sealed = true
	return true
}

// SealAtDrain seals t at the instant the count of pinned and in-flight Embed
// calls next reaches zero (at once if it is zero now, or if t is sealed) and
// then runs f exactly once in a new goroutine, so f may close the model: no
// Embed starts between the drain and f. Calls that start before that drain
// are let in and waited for. Nothing waits meanwhile.
func (t *TrackedEmbedder) SealAtDrain(f func()) {
	t.mu.Lock()
	if t.sealed || t.holds == 0 {
		t.sealed = true
		t.mu.Unlock()
		go f()
		return
	}
	t.sealAtZero = true
	t.after = append(t.after, f)
	t.mu.Unlock()
}

// callEmbed calls e.Embed once and checks the row count. The call runs in its
// own goroutine so an Embedder that ignores ctx cannot hold the caller past
// ctx; its late answer is dropped. A TrackedEmbedder stays pinned until that
// Embed returns, so a closer can wait without callEmbed waiting.
func callEmbed(ctx context.Context, e Embedder, texts []string, kind Kind) ([][]float32, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	type result struct {
		rows [][]float32
		err  error
	}
	ch := make(chan result, 1)
	tracked, _ := e.(*TrackedEmbedder)
	if tracked != nil {
		tracked.pin()
	}
	go func() {
		entered := false
		defer func() {
			if tracked != nil && !entered {
				tracked.unpin()
			}
		}()
		defer func() {
			if r := recover(); r != nil {
				ch <- result{err: fmt.Errorf("%w: embedder panicked: %v", ErrEmbed, r)}
			}
		}()
		entered = true
		rows, err := e.Embed(ctx, texts, kind)
		ch <- result{rows: rows, err: err}
	}()
	select {
	case r := <-ch:
		if r.err != nil {
			return nil, r.err
		}
		if len(r.rows) != len(texts) {
			return nil, fmt.Errorf("%w: %d rows for %d texts", ErrEmbed, len(r.rows), len(texts))
		}
		return r.rows, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

// embedStrict embeds texts in batches of MaxBatch and returns normalized rows.
// Any unusable row fails the whole call: it is used for the profile and the
// anchors, where a missing vector would skew every later score. dim 0 takes
// the width of the first row.
func embedStrict(ctx context.Context, e Embedder, texts []string, kind Kind, dim int) ([][]float32, int, error) {
	out := make([][]float32, 0, len(texts))
	for i := 0; i < len(texts); i += MaxBatch {
		j := min(i+MaxBatch, len(texts))
		rows, err := callEmbed(ctx, e, texts[i:j], kind)
		if err != nil {
			return nil, 0, err
		}
		for k, r := range rows {
			v, ok := validRow(r, dim)
			if !ok {
				return nil, 0, fmt.Errorf("%w: row %d is the wrong width, non-finite or zero", ErrEmbed, i+k)
			}
			if dim == 0 {
				dim = len(v)
			}
			out = append(out, v)
		}
	}
	return out, dim, nil
}
