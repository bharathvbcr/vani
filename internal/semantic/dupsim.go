package semantic

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"math"
	"sync"
)

// The near-duplicate stage's second opinion. pipeline.NearDupOptions.Similarity
// is func(ctx, a, b string) (cos float64, ok bool, err error) and is handed the
// two postings' descriptions only. NewSimilarity adapts an Embedder to it as it
// stands; NewTitledSimilarity also embeds each posting's title, found through a
// TitleIndex the caller fills from the same records the stage reads. See
// docs/SIMILARITY.md for how to construct either in cmd/vani/wire.go.

const (
	// MaxDupTextBytes is how much of a description is embedded. The first
	// kilobyte carries the role; the rest is benefits boilerplate.
	MaxDupTextBytes = 1024
	// MaxDupTitleBytes is how much of a title is embedded.
	MaxDupTitleBytes = 256
	// MaxTitleIndex bounds a TitleIndex: past it Add keeps what it has and
	// reports false (Full says so), and the later postings are embedded
	// without a title.
	MaxTitleIndex = 100000

	// DefaultDupBoardShare, MinDupBoardShare, and MaxDupBoardShare bound the
	// percentage of uncached duplicate-vector warm-up slots reserved for
	// digested job-board postings in WarmDupPools.
	DefaultDupBoardShare = 50
	MinDupBoardShare     = 10
	MaxDupBoardShare     = 90
)

// TitleIndex maps a description to the title of the posting that carries it, so
// an adapter handed only descriptions can still embed titles. The key is a hash
// of the whole description: two roles behind the same company introduction
// share their first MaxDupTextBytes, the part that is embedded, and must not
// share a title. A description that two postings reach with different titles
// is ambiguous and yields no title, for either of them: an absent title is a
// weaker reading, never a wrong one. It is safe for concurrent use.
type TitleIndex struct {
	mu  sync.Mutex
	max int
	t   map[[sha256.Size]byte]string
	// amb holds keys seen with two titles.
	amb map[[sha256.Size]byte]bool
	// full is set once an Add was refused because the index was at max.
	full bool
}

// NewTitleIndex returns an empty index bounded by MaxTitleIndex.
func NewTitleIndex() *TitleIndex { return NewBoundedTitleIndex(MaxTitleIndex) }

// NewBoundedTitleIndex returns an empty index that holds at most max
// descriptions (max < 1 is MaxTitleIndex).
func NewBoundedTitleIndex(max int) *TitleIndex {
	if max < 1 {
		max = MaxTitleIndex
	}
	return &TitleIndex{max: max, t: map[[sha256.Size]byte]string{}, amb: map[[sha256.Size]byte]bool{}}
}

// Full reports whether an Add was refused because the index was at its bound,
// so a posting went without a title. A refusal of a blank input does not count.
func (x *TitleIndex) Full() bool {
	x.mu.Lock()
	defer x.mu.Unlock()
	return x.full
}

// Add records title for description. It reports false when the index is full
// or the title or description is blank (nothing recorded).
func (x *TitleIndex) Add(title, description string) bool {
	title, _ = clipBytes(title, MaxDupTitleBytes)
	if isBlank(description) || isBlank(title) {
		return false
	}
	key := sha256.Sum256([]byte(description))
	x.mu.Lock()
	defer x.mu.Unlock()
	if old, ok := x.t[key]; ok {
		if old != title {
			x.amb[key] = true
		}
		return true
	}
	if len(x.t) >= x.max {
		x.full = true
		return false
	}
	x.t[key] = title
	return true
}

// Title is the title recorded for description, or "" when there is none or it
// is ambiguous.
func (x *TitleIndex) Title(description string) string {
	if x == nil {
		return ""
	}
	key := sha256.Sum256([]byte(description))
	x.mu.Lock()
	defer x.mu.Unlock()
	if x.amb[key] {
		return ""
	}
	return x.t[key]
}

// DupText is what is embedded for a posting: its title, a line break, then the
// first MaxDupTextBytes of its description, each cut at a rune boundary. With
// no title it is the description's first kilobyte alone.
func DupText(title, description string) string {
	d, _ := clipBytes(description, MaxDupTextBytes)
	t, _ := clipBytes(title, MaxDupTitleBytes)
	if isBlank(t) {
		return d
	}
	return t + "\n" + d
}

// NewSimilarity adapts e to the stage's Similarity option with descriptions
// alone. See NewTitledSimilarity.
func NewSimilarity(e Embedder, c *VectorCache) func(ctx context.Context, a, b string) (float64, bool, error) {
	return NewTitledSimilarity(e, c, nil)
}

// NewTitledSimilarity adapts e to the stage's Similarity option: the cosine of
// two postings' DupText under KindSimilarity, the title taken from titles (nil
// for none). Vectors are read from and added to c (nil for none); the caller
// saves c once after the stage, because a save per pair would rewrite the whole
// file per pair.
//
// ok is false, with no error, when either description is blank, or when the
// two descriptions differ but reduce to the same embedded text (the same title
// and the same first MaxDupTextBytes): the cosine of a text with itself says
// nothing about two postings, so there is no reading rather than 1.000. A failure is returned as the error and the stage counts it
// (NearDupReport.SimilarityErrors); this never turns one into a cosine of 0.
// The stage gives its similarity a budget of its own (a share of the stage's
// deadline) and bounds every call by it through ctx; a pair the budget does not
// reach gets no reading (NearDupReport.SimilaritySkipped). This is only
// practical with the model already loaded and the vectors mostly cached.
func NewTitledSimilarity(e Embedder, c *VectorCache, titles *TitleIndex) func(ctx context.Context, a, b string) (float64, bool, error) {
	return func(ctx context.Context, a, b string) (float64, bool, error) {
		if e == nil {
			return 0, false, fmt.Errorf("%w: no embedder", ErrUnavailable)
		}
		if isBlank(a) || isBlank(b) {
			return 0, false, nil
		}
		ta, tb := DupText(titles.Title(a), a), DupText(titles.Title(b), b)
		texts := []string{ta, tb}
		if ta == tb {
			if a != b {
				return 0, false, nil
			}
			texts = texts[:1]
		}
		var rep Report
		rows, err := embedDistinct(ctx, e, c, texts, KindSimilarity, &rep)
		if err != nil {
			return 0, false, err
		}
		cos := 1.0
		if len(rows) == 2 {
			cos = math.Max(-1, math.Min(1, dot(rows[0], rows[1])))
		}
		if math.IsNaN(cos) {
			return 0, false, errors.New("semantic: similarity is not a number")
		}
		return cos, true, nil
	}
}

// CachedDupVector returns the cached KindSimilarity unit vector for a posting's
// DupText(title, description) without calling an embedder. It returns nil, false
// on a cache miss, a blank description, or a nil cache/empty model id.
func CachedDupVector(c *VectorCache, model, title, description string) ([]float32, bool) {
	if c == nil || model == "" || isBlank(description) {
		return nil, false
	}
	return c.Get(model, KindSimilarity, DupText(title, description))
}

// NewCachedDupVectorLookup returns a cache-only vector lookup keyed to e's
// model id and c, or nil when e or c is nil or e has no model id.
func NewCachedDupVectorLookup(e Embedder, c *VectorCache) func(title, description string) ([]float32, bool) {
	if e == nil || c == nil {
		return nil
	}
	model := e.Model()
	if model == "" {
		return nil
	}
	return func(title, description string) ([]float32, bool) {
		return CachedDupVector(c, model, title, description)
	}
}

// WarmDupVectors pre-populates c (semantic-vectors.json) with KindSimilarity
// vectors of DupText(d.Title, d.Description) for up to max uncached docs
// (capped at MaxWarmDocs; max <= 0 defaults to MaxWarmDocs). Cached and blank
// docs do not count against max. Finished batches are saved before returning so
// an interrupted warm resumes from where it stopped.
func WarmDupVectors(ctx context.Context, e Embedder, c *VectorCache, docs []Doc, max int) (Report, error) {
	return WarmDupVectorsWith(ctx, e, c, docs, max, WarmOptions{})
}

// WarmDupVectorsWith is WarmDupVectors with options. With opt.DeferSave a warm
// that ends cleanly leaves its new vectors in c's memory instead of saving c:
// a Save reloads and rewrites the whole file, so a caller warming many small
// chunks in a row (the idle warm) saves c on its own interval and once more
// before it lets go of c. A warm that ends with an error still saves what it
// embedded, as WarmDupVectors does, but within ctx: its wait for the vector
// lock ends with ctx (a canceled warm saves only when the lock is free), so the
// caller's own budget bounds it, and what could not be saved stays in c's
// memory for the caller's next Save.
func WarmDupVectorsWith(ctx context.Context, e Embedder, c *VectorCache, docs []Doc, max int, opt WarmOptions) (Report, error) {
	var rep Report
	if e == nil {
		rep.Unavailable = true
		rep.Err = "no embedder"
		return rep, fmt.Errorf("%w: no embedder", ErrUnavailable)
	}
	if c == nil {
		return rep, fmt.Errorf("%w: no vector cache", ErrCache)
	}
	model := e.Model()
	if model == "" {
		rep.Err = "embedder has no model identity"
		return rep, fmt.Errorf("%w: embedder has no model identity", ErrEmbed)
	}
	if max <= 0 || max > MaxWarmDocs {
		max = MaxWarmDocs
	}
	var toEmbed []string
	seen := map[string]bool{}
	for _, d := range docs {
		if isBlank(d.Description) {
			rep.Skipped++
			continue
		}
		text := DupText(d.Title, d.Description)
		if seen[text] {
			continue
		}
		seen[text] = true
		if _, ok := c.Get(model, KindSimilarity, text); ok {
			rep.Cached++
			continue
		}
		if len(toEmbed) >= max {
			rep.Skipped++
			continue
		}
		toEmbed = append(toEmbed, text)
	}
	var err error
	if len(toEmbed) > 0 {
		_, err = embedDistinct(ctx, e, c, toEmbed, KindSimilarity, &rep)
	}
	if opt.DeferSave && err == nil {
		return rep, nil
	}
	save := c.Save
	if opt.DeferSave {
		save = func() error { return c.SaveContext(ctx) }
	}
	if serr := save(); serr != nil && rep.Err == "" {
		rep.Err = serr.Error()
		if err == nil {
			err = serr
		}
	}
	return rep, err
}

// WarmDupPools pre-populates c (semantic-vectors.json) with KindSimilarity
// vectors of DupText(d.Title, d.Description) for open employer postings and
// digested job-board postings, reserving boardShare percent of the uncached
// embedding budget (default DefaultDupBoardShare; clamped to
// MinDupBoardShare..MaxDupBoardShare) for digested board postings. Cached and
// blank docs do not count against either quota, duplicate DupText keys across
// both pools are embedded once, and unused uncached quota from either pool
// spills over to the other pool so the combined batch uses up to max slots.
func WarmDupPools(ctx context.Context, e Embedder, c *VectorCache, employer, board []Doc, max, boardShare int) (Report, error) {
	return WarmDupPoolsWith(ctx, e, c, employer, board, max, boardShare, WarmOptions{})
}

// WarmDupPoolsWith is WarmDupPools with options (see WarmDupVectorsWith for
// opt.DeferSave semantics).
func WarmDupPoolsWith(ctx context.Context, e Embedder, c *VectorCache, employer, board []Doc, max, boardShare int, opt WarmOptions) (Report, error) {
	var rep Report
	if e == nil {
		rep.Unavailable = true
		rep.Err = "no embedder"
		return rep, fmt.Errorf("%w: no embedder", ErrUnavailable)
	}
	if c == nil {
		return rep, fmt.Errorf("%w: no vector cache", ErrCache)
	}
	model := e.Model()
	if model == "" {
		rep.Err = "embedder has no model identity"
		return rep, fmt.Errorf("%w: embedder has no model identity", ErrEmbed)
	}
	if max <= 0 || max > MaxWarmDocs {
		max = MaxWarmDocs
	}
	if boardShare <= 0 {
		boardShare = DefaultDupBoardShare
	} else if boardShare < MinDupBoardShare {
		boardShare = MinDupBoardShare
	} else if boardShare > MaxDupBoardShare {
		boardShare = MaxDupBoardShare
	}

	boardQuota := (max*boardShare + 50) / 100
	employerQuota := max - boardQuota

	var boardPool, empPool DupPoolReport
	seenCached := map[string]bool{}
	scanPool := func(docs []Doc, pool *DupPoolReport) []string {
		var uncached []string
		seen := make(map[string]bool, len(docs))
		for _, d := range docs {
			if isBlank(d.Description) {
				pool.Skipped++
				rep.Skipped++
				continue
			}
			text := DupText(d.Title, d.Description)
			if seen[text] {
				continue
			}
			seen[text] = true
			if _, ok := c.Get(model, KindSimilarity, text); ok {
				if !seenCached[text] {
					seenCached[text] = true
					pool.Cached++
					rep.Cached++
				}
				continue
			}
			uncached = append(uncached, text)
		}
		return uncached
	}

	boardUncached := scanPool(board, &boardPool)
	empUncached := scanPool(employer, &empPool)

	selected := make(map[string]bool, min(max, len(boardUncached)+len(empUncached)))
	take := func(src []string, pos *int, limit int, dst *[]string) {
		for *pos < len(src) && len(*dst) < limit {
			text := src[*pos]
			*pos++
			if selected[text] {
				continue
			}
			selected[text] = true
			*dst = append(*dst, text)
		}
	}

	var boardSelected, empSelected []string
	boardPos, empPos := 0, 0
	// Pass 1: fill each pool's reserved uncached quota.
	take(boardUncached, &boardPos, boardQuota, &boardSelected)
	take(empUncached, &empPos, employerQuota, &empSelected)

	// Pass 2: spill unused uncached capacity from either pool to the other.
	if rem := max - (len(boardSelected) + len(empSelected)); rem > 0 {
		take(boardUncached, &boardPos, len(boardSelected)+rem, &boardSelected)
	}
	if rem := max - (len(boardSelected) + len(empSelected)); rem > 0 {
		take(empUncached, &empPos, len(empSelected)+rem, &empSelected)
	}

	// Count remaining uncached distinct texts once across pools as skipped.
	seenSkipped := map[string]bool{}
	countSkipped := func(src []string, pos int, pool *DupPoolReport) {
		for ; pos < len(src); pos++ {
			text := src[pos]
			if selected[text] || seenSkipped[text] {
				continue
			}
			seenSkipped[text] = true
			pool.Skipped++
			rep.Skipped++
		}
	}
	countSkipped(boardUncached, boardPos, &boardPool)
	countSkipped(empUncached, empPos, &empPool)

	// Interleave selected texts so an interrupted warm makes progress on both pools.
	totalSelected := len(boardSelected) + len(empSelected)
	toEmbed := make([]string, 0, totalSelected)
	isBoard := make([]bool, 0, totalSelected)
	for i := 0; i < len(boardSelected) || i < len(empSelected); i++ {
		if i < len(boardSelected) {
			toEmbed = append(toEmbed, boardSelected[i])
			isBoard = append(isBoard, true)
		}
		if i < len(empSelected) {
			toEmbed = append(toEmbed, empSelected[i])
			isBoard = append(isBoard, false)
		}
	}

	var err error
	if len(toEmbed) > 0 {
		_, err = embedDistinct(ctx, e, c, toEmbed, KindSimilarity, &rep)
		for i := 0; i < rep.Scored && i < len(isBoard); i++ {
			if isBoard[i] {
				boardPool.Scored++
			} else {
				empPool.Scored++
			}
		}
		failStart := len(isBoard) - rep.Failed
		if failStart < 0 {
			failStart = 0
		}
		for i := failStart; i < len(isBoard); i++ {
			if isBoard[i] {
				boardPool.Failed++
			} else {
				empPool.Failed++
			}
		}
	}

	rep.EmployerPool = &empPool
	rep.BoardPool = &boardPool

	if opt.DeferSave && err == nil {
		return rep, nil
	}
	save := c.Save
	if opt.DeferSave {
		save = func() error { return c.SaveContext(ctx) }
	}
	if serr := save(); serr != nil && rep.Err == "" {
		rep.Err = serr.Error()
		if err == nil {
			err = serr
		}
	}
	return rep, err
}
