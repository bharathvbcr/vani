package main

import (
	"math"
	"sync"

	"github.com/bharathvbcr/Vani/internal/config"
	"github.com/bharathvbcr/Vani/internal/ledger"
	"github.com/bharathvbcr/Vani/internal/pipeline"
	"github.com/bharathvbcr/Vani/internal/posting"
	"github.com/bharathvbcr/Vani/internal/semantic"
)

// tesslBuilt mirrors semantic.TesslBuilt so unit tests on non-tessl builds can
// exercise both enabled and unavailable local-embedding paths.
var tesslBuilt = semantic.TesslBuilt

// buildSemanticGate constructs the opt-in Stage 1 semantic screening gate for
// a run. Returns nil when cfg.Funnel.SemanticGate.Enabled is false.
func buildSemanticGate(cfg config.Config, stateDir string) *pipeline.SemanticGate {
	return buildSemanticGateWith(cfg, stateDir, nil)
}

func buildSemanticGateWith(cfg config.Config, stateDir string, profile profileFunc) *pipeline.SemanticGate {
	g := cfg.Funnel.SemanticGate
	if !g.Enabled {
		return nil
	}
	var bypassTitle func(string) bool
	if len(cfg.TitleSignals.Include) > 0 {
		ts := cfg.TitleSignals
		bypassTitle = func(title string) bool { return ts.Rank(title) > 0 }
	}
	return &pipeline.SemanticGate{
		Enabled:     true,
		Floor:       g.ScoreFloor(),
		HoldoutPct:  g.HoldoutPercent(),
		Shadow:      g.Shadow,
		Lookup:      semanticGateLookup(cfg, stateDir, profile),
		BypassTitle: bypassTitle,
	}
}

// semanticGateLookup returns a lazy, cache-only semantic.Match reader for the
// Stage 1 screening gate. Opening happens once on first lookup (after
// warmBeforeAdvance has populated the score cache) and never loads an embedder.
// Any unavailability, unreadable cache, or GenericTarget profile is returned
// as an explicit pipeline fail-open cause.
func semanticGateLookup(cfg config.Config, stateDir string, profile profileFunc) func(ledger.Record) (semantic.Match, bool, string) {
	var (
		once      sync.Once
		m         *semantic.Matcher
		failCause string
	)
	return func(rec ledger.Record) (semantic.Match, bool, string) {
		once.Do(func() {
			m, failCause = openSemanticGateMatcher(cfg, stateDir, profile)
		})
		if failCause != "" {
			return semantic.Match{}, false, failCause
		}
		if m == nil {
			return semantic.Match{}, false, pipeline.CauseSemanticUnavailable
		}
		mt, ok := semanticScore(m, rec)
		return mt, ok, ""
	}
}

func openSemanticGateMatcher(cfg config.Config, stateDir string, profile profileFunc) (*semantic.Matcher, string) {
	if !tesslBuilt || !cfg.SemanticOn() {
		return nil, pipeline.CauseSemanticUnavailable
	}
	if profile == nil {
		profile = onceProfile(cfg)
	}
	prof, err := profile()
	if err != nil {
		return nil, pipeline.CauseSemanticUnavailable
	}
	if prof.GenericTarget {
		return nil, pipeline.CauseSemanticGenericTarget
	}
	m, err := semantic.OpenLookupFor(prof, semanticDir(stateDir), semanticModelPrefix(cfg))
	if err != nil {
		return nil, pipeline.CauseSemanticCacheUnreadable
	}
	return m, ""
}

// semanticStarveExclude returns the promoteStarved exclusion predicate for a
// run when Stage 1 semantic screening enforcement is active (Enabled && !Shadow).
// Postings below the calibrated floor (non-thin, not protected, not matched by
// positive user title signals) are excluded from the 25% starvation slice;
// unscreened, thin, protected, title-matched, or above-floor postings — and
// any fail-open condition — still receive starvation protection.
func semanticStarveExclude(cfg config.Config, stateDir string, protect func(posting.Key) bool) func(ledger.Record) bool {
	return semanticStarveExcludeWith(cfg, stateDir, protect, nil)
}

func semanticStarveExcludeWith(cfg config.Config, stateDir string, protect func(posting.Key) bool, profile profileFunc) func(ledger.Record) bool {
	g := cfg.Funnel.SemanticGate
	if !g.Enabled || g.Shadow {
		return nil
	}
	floor := g.ScoreFloor()
	if math.IsNaN(floor) || math.IsInf(floor, 0) {
		return nil
	}
	m, failCause := openSemanticGateMatcher(cfg, stateDir, profile)
	if failCause != "" || m == nil {
		return nil
	}
	ts := cfg.TitleSignals
	hasInclude := len(ts.Include) > 0
	return func(r ledger.Record) bool {
		if protect != nil && protect(r.Key) {
			return false
		}
		if hasInclude && ts.Rank(r.Posting.Title) > 0 {
			return false
		}
		mt, ok := semanticScore(m, r)
		if !ok || mt.Thin || math.IsNaN(mt.Score) || math.IsInf(mt.Score, 0) {
			return false
		}
		return mt.Score < floor
	}
}
