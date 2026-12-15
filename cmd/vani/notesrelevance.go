package main

import (
	"sync"

	"github.com/bharathvbcr/Vani/internal/config"
	"github.com/bharathvbcr/Vani/internal/jobinsight"
	"github.com/bharathvbcr/Vani/internal/ledger"
	"github.com/bharathvbcr/Vani/internal/pipeline"
	"github.com/bharathvbcr/decide"
)

// buildFunnel assembles the runner's funnel hooks. scoring is whether DevPrism
// is on. relevance is the notes gate's reader (notesRelevance). The gate is on
// either way: relevance leans on triage's role_fit when there is no coverage.
func buildFunnel(cfg config.Config, scoring bool, notes *decide.DailyCap, relevance func(ledger.Record) (float64, pipeline.RelevanceKind)) pipeline.Funnel {
	g := &pipeline.NotesGate{MinRelevance: cfg.Funnel.NotesFloor(), RelevanceState: relevance, SpendKey: openRouterSpendKey}
	if notes != nil {
		g.Spend = notes
	}
	return pipeline.Funnel{
		FailOpen:            &pipeline.FailOpen{},
		Cache:               pipeline.NewReadCache(),
		ModelID:             triageModelID(cfg),
		MinDescriptionRunes: cfg.Funnel.DescriptionMin(),
		ScoreFirst:          scoring && !cfg.Funnel.ScoreAfterTriage,
		Notes:               g,
	}
}

// buildNotesInsight is newInsightFor; tests may replace it to simulate a
// transient ranking-context failure.
var buildNotesInsight = newInsightFor

// notesRelevance reads a record's age-free relevance: jobinsight.Result.Relevance
// from the same ranking context the Jobs views build (newInsightFor), the number
// the app shows and --min-relevance filters on. DevPrism coverage 0 is one input
// to it, never "unknown". It distinguishes two non-known cases:
//   - pipeline.RelevanceUnavailable when the ranking context could not be built
//     (transient failure; the gate defers the note for retry).
//   - pipeline.RelevanceUnknown when the context built cleanly but the record
//     has no known relevance part (Result.RelevanceKnown <= 0; the gate explains
//     the posting without a paid note rather than stranding it in Scored).
//
// The context is built once, from the ledger as it stands when the first record
// is asked about.
func notesRelevance(cfg config.Config, stateDir string, all func() []ledger.Record, warnf func(string, ...any)) func(ledger.Record) (float64, pipeline.RelevanceKind) {
	var (
		once sync.Once
		in   *insight
	)
	return func(r ledger.Record) (float64, pipeline.RelevanceKind) {
		once.Do(func() {
			var err error
			m := readMarkEntriesForRanking(stateDir, warnf)
			in, err = buildNotesInsight(cfg, nil, stateDir, jobinsight.DefaultScoreHalfLifeDays, ledger.Snapshot{Records: all()}, m)
			if err != nil {
				if warnf != nil {
					warnf("notes relevance unavailable, notes deferred: %v", err)
				}
				in = nil
			}
		})
		if in == nil {
			return 0, pipeline.RelevanceUnavailable
		}
		res := in.rc.OrderOf(r)
		if res.RelevanceKnown <= 0 {
			return res.Relevance, pipeline.RelevanceUnknown
		}
		return res.Relevance, pipeline.RelevanceKnown
	}
}
