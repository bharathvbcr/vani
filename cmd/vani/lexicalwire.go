package main

import (
	"context"
	"errors"

	"github.com/bharathvbcr/Vani/internal/config"
	"github.com/bharathvbcr/Vani/internal/ledger"
	"github.com/bharathvbcr/Vani/internal/pipeline"
	"github.com/bharathvbcr/Vani/internal/posting"
	"github.com/bharathvbcr/Vani/internal/semantic"
)

// buildLexicalGate assembles the pure-Go Stage 1 BM25/TF-IDF screening gate
// from cfg and the configured knowledge-base profile.
//
//   - When funnel.lexical_min_score is explicitly 0, returns nil (disabled).
//   - When no knowledge base is configured, returns nil so runs without rkb
//     proceed unchanged.
//   - When the knowledge base yields an empty or uncalibratable profile,
//     returns a fail-open LexicalGate so FailOpenCounts records it.
func buildLexicalGate(ctx context.Context, cfg config.Config, warnf func(string, ...any)) *pipeline.LexicalGate {
	floor := cfg.Funnel.LexicalFloor()
	if floor <= 0 {
		return nil
	}
	incl := lexicalIncludeMatch(cfg)
	holdout := cfg.Funnel.LexicalHoldout()

	kbCtx, cancel := context.WithTimeout(ctx, eligibleKBTimeout)
	defer cancel()
	p, err := semanticProfile(kbCtx, cfg)
	if err != nil {
		if errors.Is(err, semantic.ErrEmpty) {
			return &pipeline.LexicalGate{
				ProfileEmpty: true,
				MinScore:     floor,
				HoldoutPct:   holdout,
				IncludeMatch: incl,
			}
		}
		return nil
	}
	sc, err := semantic.NewLexicalScorer(p)
	if err != nil {
		if warnf != nil {
			warnf("lexical screen: scorer unavailable (%v); failing open", err)
		}
		return &pipeline.LexicalGate{
			ProfileEmpty: true,
			MinScore:     floor,
			HoldoutPct:   holdout,
			IncludeMatch: incl,
		}
	}
	return &pipeline.LexicalGate{
		Scorer:       sc,
		MinScore:     floor,
		HoldoutPct:   holdout,
		IncludeMatch: incl,
	}
}

// lexicalIncludeMatch returns a predicate reporting whether a posting matches
// an explicit user title_signals.include rule. Matching postings are never
// screened out by Stage 1 lexical screening.
func lexicalIncludeMatch(cfg config.Config) func(posting.Posting) bool {
	if len(cfg.TitleSignals.Include) == 0 {
		return nil
	}
	signals := cfg.TitleSignals.Clone()
	return func(p posting.Posting) bool {
		return signals.Rank(p.Title) > 0
	}
}

// lexicalStarvationPredicate adapts g into the promoteStarved screening check.
func lexicalStarvationPredicate(g *pipeline.LexicalGate, protect func(posting.Key) bool) func(ledger.Record) bool {
	if g == nil {
		return nil
	}
	return func(r ledger.Record) bool {
		return g.ScreenedForStarvation(r, protect)
	}
}
