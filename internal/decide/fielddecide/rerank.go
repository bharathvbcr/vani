package fielddecide

import (
	"context"
	"errors"
	"math"
	"time"

	"github.com/bharathvbcr/Vani/internal/semantic"
)

// Ranker scores texts against a query by embedding cosine, one score per text
// in order, failing closed (no scores and an error) when it cannot. It is what
// a re-rank is given; internal/semantic.Ranker is the implementation. It is
// handed wordings only: answer-bank key and label wordings and eligible skill
// terms, never a saved value.
type Ranker interface {
	Rank(ctx context.Context, query string, docs []string) ([]float64, error)
}

// Closed tokens for Proposal.Rank (and skillpick's): which order a candidate
// list came in when an embedding re-rank was asked for. "" means no re-rank was
// asked for (off, or nothing to rank).
const (
	// RankEmbedding: the embedding re-rank ordered the list.
	RankEmbedding = "embedding"
	// RankUnavailable: the embedder could not run; the word-overlap list was used.
	RankUnavailable = "embed_unavailable"
	// RankFailed: the embedder ran badly or out of time; the word-overlap list was used.
	RankFailed = "embed_failed"
)

// rerankTimeout bounds one re-rank, a first model load included. Past it the
// word-overlap list is used.
const rerankTimeout = 20 * time.Second

// Rerank is the optional embedding re-rank of a candidate list, behind
// decide.embed_rerank. A nil Rerank is a disabled one: it ranks nothing, opens
// nothing and writes nothing. It is shared by the field-input asker and the
// skills picker so the two cannot drift.
type Rerank struct{ r Ranker }

// NewRerank returns the re-rank, or nil (disabled) when enabled is false or r is
// nil. enabled is decide.embed_rerank.
func NewRerank(enabled bool, r Ranker) *Rerank {
	if !enabled || r == nil {
		return nil
	}
	return &Rerank{r: r}
}

// Scores ranks docs against query. It returns the scores and an empty token, or
// no scores and RankUnavailable or RankFailed. A nil Rerank returns neither.
// The error is read by type and never surfaced: it can echo what was embedded.
func (rr *Rerank) Scores(ctx context.Context, query string, docs []string) ([]float64, string) {
	if rr == nil {
		return nil, ""
	}
	ctx, cancel := context.WithTimeout(ctx, rerankTimeout)
	defer cancel()
	scores, err := rr.r.Rank(ctx, query, docs)
	switch {
	case errors.Is(err, semantic.ErrUnavailable):
		return nil, RankUnavailable
	case err != nil || len(scores) != len(docs):
		return nil, RankFailed
	}
	for _, s := range scores {
		if math.IsNaN(s) || math.IsInf(s, 0) {
			return nil, RankFailed
		}
	}
	return scores, ""
}
