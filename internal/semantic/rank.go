package semantic

import (
	"context"
	"errors"
	"fmt"
	"math"
	"time"
)

// Ranker scores short texts against a query by embedding cosine. It is the one
// retrieval seam the decision helpers (internal/decide/fielddecide and
// skillpick) re-rank with: they hand it a query and the wordings of what they
// already hold, and it hands back one cosine per wording, in order. It holds no
// text: only the VectorCache file (vectors keyed by a hash of the text) is ever
// written, and only for the documents, never the query.
//
// What may be ranked is the caller's rule, not this type's. Like Profile, the
// callers pass only wordings the owner's rules allow an Embedder to see:
// eligible stack terms and answer-bank key or label wordings, never a saved
// value, a contact or identity field, an organisation, a date or a location.
//
// A Ranker opens its embedder and cache on the first Rank, never at
// construction, so one that is never asked reads and writes nothing. It is safe
// for concurrent use: one Rank embeds at a time, and a Rank waiting for its turn
// returns its context's error when that context ends first. That turn includes
// an Embed a timed-out Rank left running (callEmbed does not wait for it): the
// next Rank and Close wait for it to return, so no second Embed runs beside it
// and the model is never closed under it.
type Ranker struct {
	open func(ctx context.Context) (Embedder, func() error, error)
	dir  string
	qk   Kind
	dk   Kind

	// gate holds the embedder and cache for one caller at a time. It is a
	// channel, not a mutex, so a caller waiting for it still sees its own
	// context end. A Rank whose context ended may have left an Embed running;
	// the gate is then let go only when that Embed returns (release).
	gate chan struct{}
	// closeWait bounds how long Close waits for the gate.
	closeWait time.Duration
	// e is tracked so an Embed callEmbed abandoned stays counted until it
	// returns.
	e          *TrackedEmbedder
	closeFn    func() error
	cache      *VectorCache
	cacheTried bool
}

// NewRanker ranks with e. dir is the folder of the vector cache ("" for none);
// query and doc are the prompt kinds the query and the documents are embedded
// with. A nil e ranks nothing: every Rank is ErrUnavailable.
func NewRanker(e Embedder, dir string, query, doc Kind) *Ranker {
	return newRanker(func(context.Context) (Embedder, func() error, error) {
		if e == nil {
			return nil, nil, fmt.Errorf("%w: no embedder", ErrUnavailable)
		}
		return e, nil, nil
	}, dir, query, doc)
}

// NewTesslRanker ranks with the EmbeddingGemma 2 embedder, loaded on the first
// Rank. In a build without -tags tessl every Rank is ErrUnavailable. Pass
// KindQuery and KindDocument: on synthetic upstream rows they ordered field
// answers and skills at least as well as KindSimilarity for both, and clearly
// better for skills (internal/decide/skillpick recall_real_test.go).
func NewTesslRanker(c TesslConfig, dir string, query, doc Kind) *Ranker {
	return newRanker(func(ctx context.Context) (Embedder, func() error, error) {
		t, err := OpenTessl(ctx, c)
		if err != nil {
			return nil, nil, err
		}
		return t, t.Close, nil
	}, dir, query, doc)
}

func newRanker(open func(context.Context) (Embedder, func() error, error), dir string, query, doc Kind) *Ranker {
	return &Ranker{open: open, dir: dir, qk: query, dk: doc, gate: make(chan struct{}, 1), closeWait: SimilarDeadline}
}

// Close releases the embedder if Rank opened one. A Ranker that was never asked
// closes nothing, and a second Close closes nothing again. Close waits for a
// running Rank and for an Embed a timed-out Rank left running, at most
// SimilarDeadline. Past that it closes nothing and returns an error: the model
// stays open, never closed under a running Embed, and a later Close can close
// it.
func (r *Ranker) Close() error {
	timer := time.NewTimer(r.closeWait)
	defer timer.Stop()
	select {
	case r.gate <- struct{}{}:
	case <-timer.C:
		return fmt.Errorf("semantic: ranker: an embedding still ran after %v; the model was not closed", r.closeWait)
	}
	defer func() { <-r.gate }()
	f := r.closeFn
	r.e, r.closeFn = nil, nil
	if f == nil {
		return nil
	}
	return f()
}

// ensure opens the embedder (a failed open is tried again next time) and, once,
// the vector cache. A cache that cannot be opened is no cache: scores do not
// depend on it.
func (r *Ranker) ensure(ctx context.Context) error {
	if r.e == nil {
		e, closeFn, err := r.open(ctx)
		if err != nil {
			if errors.Is(err, ErrUnavailable) {
				return err
			}
			return fmt.Errorf("%w: ranker: %w", ErrUnavailable, err)
		}
		if e == nil {
			return fmt.Errorf("%w: no embedder", ErrUnavailable)
		}
		// The Ranker's own tracker, never TrackEmbedder's reuse: a tracker
		// shared with other users would count their calls too, and the gate
		// (release) must wait only for this Ranker's abandoned Embed. An
		// inner tracker still counts the call from when it enters.
		r.e, r.closeFn = &TrackedEmbedder{Embedder: e}, closeFn
	}
	if !r.cacheTried {
		r.cacheTried = true
		if r.dir != "" {
			if c, err := OpenVectorCache(r.dir, 0); err == nil {
				r.cache = c
			}
		}
	}
	return nil
}

// release lets the gate go at the end of a Rank that held it. callEmbed
// returns before its Embed does only when ctx has ended; then the gate is let
// go by the tracker's drain callback once that Embed returns, so the caller is
// not held past ctx and the next Rank or Close still waits its turn. The next
// pin is made under the gate, so the drain that lets the gate go is the one
// this Rank's abandoned Embed ends. One Ranker has at most one such callback
// pending: no other Rank runs until it has run.
func (r *Ranker) release(ctx context.Context) {
	t := r.e
	if t == nil || ctx.Err() == nil {
		<-r.gate
		return
	}
	t.AfterDrain(func() { <-r.gate })
}

// Rank returns one cosine per doc, in docs' order: the query is embedded with
// the query kind and each distinct non-blank doc with the document kind (a
// blank doc scores -1 and is never embedded). A text over MaxSimilarTextBytes
// is cut (ClipSimilarText) and the cut text is what is embedded. It fails
// closed: an embedder that is unavailable, a deadline, a wrong row count, a NaN
// or a wrong width returns no scores and an error, never zeros. A blank query
// or more than MaxSimilarTexts docs is ErrBounds. The error may echo what an
// embedder reported; callers read it by type, not by text.
func (r *Ranker) Rank(ctx context.Context, query string, docs []string) ([]float64, error) {
	if len(docs) == 0 {
		return []float64{}, nil
	}
	query, _ = ClipSimilarText(query)
	switch {
	case isBlank(query):
		return nil, fmt.Errorf("%w: blank query", ErrBounds)
	case len(docs) > MaxSimilarTexts:
		return nil, fmt.Errorf("%w: %d docs, at most %d", ErrBounds, len(docs), MaxSimilarTexts)
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if dl, ok := ctx.Deadline(); !ok || time.Until(dl) > SimilarDeadline {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, SimilarDeadline)
		defer cancel()
	}
	select {
	case r.gate <- struct{}{}:
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	defer r.release(ctx)
	if err := r.ensure(ctx); err != nil {
		return nil, err
	}

	slot := make([]int, len(docs))
	var distinct []string
	at := map[string]int{}
	for i, d := range docs {
		if d, _ = ClipSimilarText(d); isBlank(d) {
			slot[i] = -1
			continue
		}
		j, ok := at[d]
		if !ok {
			j = len(distinct)
			at[d] = j
			distinct = append(distinct, d)
		}
		slot[i] = j
	}
	out := make([]float64, len(docs))
	if len(distinct) == 0 {
		for i := range out {
			out[i] = -1
		}
		return out, nil
	}
	var rep Report
	rows, err := embedDistinct(ctx, r.e, r.cache, distinct, r.dk, &rep)
	if r.cache != nil {
		_ = r.cache.Save() // a cache that cannot be saved only costs a re-embed
	}
	if err != nil {
		return nil, err
	}
	qrows, err := callEmbed(ctx, r.e, []string{query}, r.qk)
	if err != nil {
		return nil, err
	}
	q, ok := validRow(qrows[0], len(rows[0]))
	if !ok {
		return nil, fmt.Errorf("%w: the query row is the wrong width, non-finite or zero", ErrEmbed)
	}
	for i, s := range slot {
		if s < 0 {
			out[i] = -1
			continue
		}
		out[i] = math.Max(-1, math.Min(1, dot(q, rows[s])))
	}
	return out, nil
}
