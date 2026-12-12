package main

import (
	"time"

	"github.com/bharathvbcr/Vani/internal/config"
	"github.com/bharathvbcr/Vani/internal/jobinsight"
	"github.com/bharathvbcr/Vani/internal/ledger"
	"github.com/bharathvbcr/Vani/internal/marks"
	"github.com/bharathvbcr/Vani/internal/posting"
)

// rankScorer wraps a jobinsight.RankContext built with fitted weights and
// company marks, exposing OrderOf and ScoreOf so every pipeline stage ranks on
// one consistent path.
type rankScorer struct {
	rc jobinsight.RankContext
}

// OrderOf scores r without constructing the factor list (for ordering and
// relevance gating).
func (s rankScorer) OrderOf(r ledger.Record) jobinsight.Result { return s.rc.OrderOf(r) }

// ScoreOf scores r with the full factor list.
func (s rankScorer) ScoreOf(r ledger.Record) jobinsight.Result { return s.rc.ScoreOf(r) }

// readMarksForRank reads company marks from stateDir via marks.Read. On error,
// it fails open with a warning and returns nil maps so ranking proceeds without
// company marks.
func readMarksForRank(stateDir string, warnf func(string, ...any)) (map[posting.Key]marks.Entry, map[posting.Key]marks.Mark) {
	if stateDir == "" {
		return nil, nil
	}
	entries, err := marks.Read(marks.Dir(stateDir))
	if err != nil {
		if warnf != nil {
			warnf("marks unreadable, ranking without company marks: %v", err)
		}
		return nil, nil
	}
	marked := make(map[posting.Key]marks.Mark, len(entries))
	for k, e := range entries {
		marked[k] = e.Mark
	}
	return entries, marked
}

// newInsightRankScorer builds a rankScorer backed by newInsightFor with marks
// loaded from stateDir and fitted weights attached via rankWeights(cfg).
func newInsightRankScorer(cfg config.Config, stateDir string, all []ledger.Record, warnf func(string, ...any)) (rankScorer, error) {
	entries, _ := readMarksForRank(stateDir, warnf)
	in, err := newInsightFor(cfg, nil, stateDir, jobinsight.DefaultScoreHalfLifeDays, ledger.Snapshot{Records: all}, entries)
	if err != nil {
		return rankScorer{}, err
	}
	return rankScorer{rc: in.rc}, nil
}

// newRankScorer builds a rankScorer via newInsightFor (loading marks and fitted
// weights), falling back to a lightweight RankContext with marks and fitted
// weights if newInsightFor cannot be built.
func newRankScorer(cfg config.Config, stateDir string, all []ledger.Record, warnf func(string, ...any)) rankScorer {
	entries, marked := readMarksForRank(stateDir, warnf)
	if in, err := newInsightFor(cfg, nil, stateDir, jobinsight.DefaultScoreHalfLifeDays, ledger.Snapshot{Records: all}, entries); err == nil && in != nil {
		return rankScorer{rc: in.rc}
	}
	rc := jobinsight.NewRankContext(all, marked, now())
	rc.HalfLifeDays = jobinsight.DefaultScoreHalfLifeDays
	rc.AgeNeutral = jobinsight.AgeNeutralSet(cfg.AgeNeutralCompanies)
	rc.DropRules, rc.TitleRank = rankRules(cfg)
	rc.EscalateBelowP = rankEscalateBelowP(cfg)
	w, _, warn := rankWeights(cfg)
	if warn != "" && warnf != nil {
		warnf("%s", warn)
	}
	rc.Weights = w
	return rankScorer{rc: rc}
}

// newAdvanceRankScorer builds the rankScorer used by orderAdvance from set's
// marks, fitted weights, and ranking options.
func newAdvanceRankScorer(all []ledger.Record, set orderSettings, at time.Time) rankScorer {
	rc := jobinsight.NewRankContext(all, set.marks, at)
	rc.Semantic, rc.AgeNeutral = set.semantic, set.ageNeutral
	rc.DropRules, rc.TitleRank = set.rules, set.titleRank
	rc.EscalateBelowP = set.escalateBelowP
	rc.Weights = set.weights
	return rankScorer{rc: rc}
}
