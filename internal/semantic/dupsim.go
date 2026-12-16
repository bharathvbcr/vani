package semantic

import (
	"context"
	"errors"
	"fmt"
	"math"
)

// The near-duplicate stage's second opinion. pipeline.NearDupOptions.Similarity
// is func(ctx, titleA, descA, titleB, descB string) (cos float64, ok bool, err error).
// NewSimilarity adapts an Embedder to it using descriptions alone;
// NewTitledSimilarity embeds each posting's title and description via DupText,
// matching CachedDupVectorLookup. See docs/SIMILARITY.md for how cmd/vani wires it.

const (
	// MaxDupTextBytes is how much of a description is embedded. The first
	// kilobyte carries the role; the rest is benefits boilerplate.
	MaxDupTextBytes = 1024
	// MaxDupTitleBytes is how much of a title is embedded.
	MaxDupTitleBytes = 256
)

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
// alone (ignoring the title arguments). See NewTitledSimilarity.
func NewSimilarity(e Embedder, c *VectorCache) func(ctx context.Context, titleA, descA, titleB, descB string) (float64, bool, error) {
	titled := NewTitledSimilarity(e, c)
	return func(ctx context.Context, _, descA, _, descB string) (float64, bool, error) {
		return titled(ctx, "", descA, "", descB)
	}
}

// NewTitledSimilarity adapts e to the stage's Similarity option: the cosine of
// two postings' DupText(title, description) under KindSimilarity. Vectors are
// read from and added to c (nil for none); the caller saves c once after the
// stage, because a save per pair would rewrite the whole file per pair.
//
// ok is false, with no error, when either description is blank, or when the
// two postings differ but reduce to the same embedded text (the same clipped
// title and the same first MaxDupTextBytes): the cosine of a text with itself
// says nothing about two postings, so there is no reading rather than 1.000. A
// failure is returned as the error and the stage counts it
// (NearDupReport.SimilarityErrors); this never turns one into a cosine of 0.
// The stage gives its similarity a budget of its own (a share of the stage's
// deadline) and bounds every call by it through ctx; a pair the budget does not
// reach gets no reading (NearDupReport.SimilaritySkipped). This is only
// practical with the model already loaded and the vectors mostly cached.
func NewTitledSimilarity(e Embedder, c *VectorCache) func(ctx context.Context, titleA, descA, titleB, descB string) (float64, bool, error) {
	return func(ctx context.Context, titleA, descA, titleB, descB string) (float64, bool, error) {
		if e == nil {
			return 0, false, fmt.Errorf("%w: no embedder", ErrUnavailable)
		}
		if isBlank(descA) || isBlank(descB) {
			return 0, false, nil
		}
		ta, tb := DupText(titleA, descA), DupText(titleB, descB)
		texts := []string{ta, tb}
		if ta == tb {
			if descA != descB || (!isBlank(titleA) || !isBlank(titleB)) && titleA != titleB {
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

// CachedDupVector returns a defensive copy of the cached KindSimilarity unit
// vector for a posting's DupText(title, description) without calling an
// embedder. It returns nil, false on a cache miss, a blank description, or a
// nil cache/empty model id.
func CachedDupVector(c *VectorCache, model, title, description string) ([]float32, bool) {
	if c == nil || model == "" || isBlank(description) {
		return nil, false
	}
	return c.Get(model, KindSimilarity, DupText(title, description))
}

// CachedDupVectorReadOnly returns the cached KindSimilarity unit vector for a
// posting's DupText(title, description) without copying or calling an embedder.
// Callers must not mutate the returned slice.
func CachedDupVectorReadOnly(c *VectorCache, model, title, description string) ([]float32, bool) {
	if c == nil || model == "" || isBlank(description) {
		return nil, false
	}
	return c.GetReadOnly(model, KindSimilarity, DupText(title, description))
}

// NewCachedDupVectorLookup returns a cache-only read-only vector lookup keyed
// to e's model id and c, or nil when e or c is nil or e has no model id.
// Callers must not mutate the returned slice.
func NewCachedDupVectorLookup(e Embedder, c *VectorCache) func(title, description string) ([]float32, bool) {
	if e == nil || c == nil {
		return nil
	}
	model := e.Model()
	if model == "" {
		return nil
	}
	return func(title, description string) ([]float32, bool) {
		return CachedDupVectorReadOnly(c, model, title, description)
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
