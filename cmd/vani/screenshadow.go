package main

import (
	"context"
	"fmt"
	"strings"

	"github.com/bharathvbcr/Vani/internal/config"
	"github.com/bharathvbcr/Vani/internal/pipeline"
	"github.com/bharathvbcr/Vani/internal/semantic"
)

// lazyTier1BLookup wraps semantic.Lookups so Tier 1B always reads the freshest
// score cache (including scores written by warmBeforeAdvance after the Runner
// was constructed) without ever invoking an embedding model or network call.
type lazyTier1BLookup struct {
	lookups     *semantic.Lookups
	prof        semantic.Profile
	cacheDir    string
	modelPrefix string
}

func (l *lazyTier1BLookup) Lookup(key string, textHash string) (semantic.Match, bool) {
	if l == nil || l.lookups == nil || l.cacheDir == "" || len(l.prof.Chunks) == 0 {
		return semantic.Match{}, false
	}
	m, err := l.lookups.Open(l.prof, l.cacheDir, l.modelPrefix)
	if err != nil || m == nil {
		return semantic.Match{}, false
	}
	return m.Lookup(key, textHash)
}

// buildStage1Gate constructs the deterministic Stage 1 hybrid tiered screening
// gate from cfg and stateDir. It performs zero LLM inference and zero network
// calls.
//
// When funnel.screen.mode is "off", it returns nil. When mode is unset and
// neither kb.bank nor target_summary is configured, it returns nil so bare
// default configs without a profile do not emit spurious fail-open warnings.
// Otherwise it defaults to shadow mode until calibration confirms recall safety.
func buildStage1Gate(ctx context.Context, cfg config.Config, stateDir string, warnf func(string, ...any)) *pipeline.Stage1Gate {
	sc := cfg.Funnel.Screen
	mode := pipeline.ScreenMode(sc.EffectiveMode())
	if mode == pipeline.ScreenOff {
		return nil
	}
	if sc.Mode == "" && strings.TrimSpace(cfg.KB.Bank) == "" && strings.TrimSpace(cfg.TargetSummary) == "" {
		return nil
	}

	var (
		prof    semantic.Profile
		hasProf bool
	)
	if strings.TrimSpace(cfg.KB.Bank) != "" {
		p, err := semanticProfile(ctx, cfg)
		if err != nil {
			if warnf != nil {
				warnf("stage1 screen: profile unavailable (%v); tier1a will fail open", err)
			}
		} else {
			prof, hasProf = p, true
		}
	} else if strings.TrimSpace(cfg.TargetSummary) != "" {
		prof = semantic.Profile{
			Target: cfg.TargetSummary,
			Chunks: []semantic.Chunk{{Label: "target", Text: cfg.TargetSummary, Weight: 1}},
		}
		hasProf = true
	}

	var tier1A pipeline.Tier1AScorer
	if hasProf {
		s, err := pipeline.NewBM25Tier1AScorer(prof)
		if err != nil {
			if warnf != nil {
				warnf("stage1 screen: tier1a scorer unavailable (%v); failing open", err)
			}
		} else {
			tier1A = s
		}
	}

	var tier1B pipeline.Tier1BLookup
	if semantic.TesslBuilt && hasProf && cfg.SemanticOn() && stateDir != "" {
		tier1B = &lazyTier1BLookup{
			lookups:     &semantic.Lookups{},
			prof:        prof,
			cacheDir:    semanticDir(stateDir),
			modelPrefix: semanticModelPrefix(cfg),
		}
	}

	var titleInclude func(string) bool
	if len(cfg.TitleSignals.Include) > 0 {
		ts := cfg.TitleSignals
		titleInclude = func(title string) bool {
			return ts.Rank(title) > 0
		}
	}

	return &pipeline.Stage1Gate{
		Mode:                    mode,
		Tier1A:                  tier1A,
		Tier1B:                  tier1B,
		Tier1AFloor:             sc.Tier1A(),
		Tier1AConservativeFloor: sc.Tier1AConservative(),
		Tier1BFloor:             sc.Tier1B(),
		HoldoutRate:             sc.Holdout(),
		HoldoutSeed:             sc.Seed(),
		TitleInclude:            titleInclude,
	}
}

// screenShadowNote formats a concise, zero-PII calibration summary for Stage 1
// screening, modeled on dropShadowNote in cmd/vani/dropshadow.go. Returns ""
// when no Stage 1 gate ran or evaluated zero postings.
func screenShadowNote(r *pipeline.Runner) string {
	if r == nil || r.Screen == nil {
		return ""
	}
	cal := r.Screen.Calibration()
	if cal.Evaluated == 0 {
		return ""
	}
	parts := []string{
		fmt.Sprintf("stage1 screen (%s): evaluated %d", r.Screen.EffectiveMode(), cal.Evaluated),
	}
	if cal.ScreenedOut > 0 {
		parts = append(parts, fmt.Sprintf("screened_out=%d", cal.ScreenedOut))
	}
	if cal.Rescued1B > 0 {
		parts = append(parts, fmt.Sprintf("rescued_1b=%d (triaged=%d)", cal.Rescued1B, cal.Rescued1BTriaged))
	}
	if cal.Holdouts > 0 {
		parts = append(parts, fmt.Sprintf("holdouts=%d", cal.Holdouts))
	}
	if p, ok := cal.Precision(); ok {
		parts = append(parts, fmt.Sprintf("precision=%.1f%%", p*100))
	}
	if rec, ok := cal.Recall(); ok {
		parts = append(parts, fmt.Sprintf("recall=%.1f%%", rec*100))
	}
	if kr, ok := cal.KeepRecall(); ok {
		parts = append(parts, fmt.Sprintf("keep_recall=%.1f%%", kr*100))
	}
	if cal.FailOpen > 0 {
		parts = append(parts, fmt.Sprintf("fail_open=%d", cal.FailOpen))
	}
	return strings.Join(parts, ", ")
}
