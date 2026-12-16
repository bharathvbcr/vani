package eval

import (
	"encoding/json"
	"fmt"
	"os"
)

// StageDelta records the before/after metric deltas for one pipeline stage against a baseline scorecard.
type StageDelta struct {
	RecallDelta        float64 `json:"recall_delta"`
	PrecisionDelta     float64 `json:"precision_delta"`
	WrongDelta         int     `json:"wrong_delta"`
	HeldOutRecallDelta float64 `json:"held_out_recall_delta,omitempty"`
}

// PortalDelta records per-stage baseline deltas for one portal.
type PortalDelta struct {
	Portal        string     `json:"portal"`
	InBaseline    bool       `json:"in_baseline"`
	Deterministic StageDelta `json:"deterministic"`
	Embedding     StageDelta `json:"embedding"`
	Rework        StageDelta `json:"rework"`
}

// AggregateDelta records cross-portal baseline deltas across all three stages.
type AggregateDelta struct {
	Deterministic StageDelta `json:"deterministic"`
	Embedding     StageDelta `json:"embedding"`
	Rework        StageDelta `json:"rework"`
}

// BaselineDiff holds per-portal and aggregate deltas plus any threshold regressions.
type BaselineDiff struct {
	Portals     map[string]PortalDelta `json:"portals"`
	Aggregate   AggregateDelta         `json:"aggregate"`
	Regressions []string               `json:"regressions,omitempty"`
}

// LoadBaseline reads and validates a baseline Scorecard JSON file.
// It fails clearly on unreadable, malformed, or structurally invalid baseline files.
func LoadBaseline(path string) (Scorecard, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return Scorecard{}, fmt.Errorf("baseline: read %s: %w", path, err)
	}
	var sc Scorecard
	if err := json.Unmarshal(raw, &sc); err != nil {
		return Scorecard{}, fmt.Errorf("baseline: parse %s: %w", path, err)
	}
	if sc.Version != 1 {
		return Scorecard{}, fmt.Errorf("baseline: %s has unsupported version %d (want 1)", path, sc.Version)
	}
	if len(sc.Portals) == 0 {
		return Scorecard{}, fmt.Errorf("baseline: %s lists no portals", path)
	}
	return sc, nil
}

func stageDelta(curr, base StageMetrics) StageDelta {
	return StageDelta{
		RecallDelta:        round4(curr.Recall - base.Recall),
		PrecisionDelta:     round4(curr.Precision - base.Precision),
		WrongDelta:         curr.Wrong - base.Wrong,
		HeldOutRecallDelta: round4(curr.HeldOutRecall - base.HeldOutRecall),
	}
}

func checkStageRegression(scope, stage string, curr, base StageMetrics, maxRecallDrop float64) []string {
	var regs []string
	const eps = 1e-9
	if drop := base.Recall - curr.Recall; drop > maxRecallDrop+eps {
		regs = append(regs, fmt.Sprintf(
			"baseline regression %s stage=%s recall=%.4f vs baseline=%.4f (delta=%+.4f, max_recall_drop=%.4f)",
			scope, stage, curr.Recall, base.Recall, round4(curr.Recall-base.Recall), maxRecallDrop,
		))
	}
	if curr.Wrong > base.Wrong {
		regs = append(regs, fmt.Sprintf(
			"baseline regression %s stage=%s wrong_fills=%d vs baseline=%d (delta=%+d)",
			scope, stage, curr.Wrong, base.Wrong, curr.Wrong-base.Wrong,
		))
	}
	return regs
}

// CompareBaseline computes per-portal and aggregate deltas between current and baseline
// scorecards across all three stages and reports regressions exceeding maxRecallDrop or
// increasing wrong fills.
func CompareBaseline(current, baseline Scorecard, maxRecallDrop float64) BaselineDiff {
	baseByPortal := make(map[string]PortalScorecard, len(baseline.Portals))
	for _, p := range baseline.Portals {
		baseByPortal[p.Portal] = p
	}

	diff := BaselineDiff{
		Portals: make(map[string]PortalDelta, len(current.Portals)),
		Aggregate: AggregateDelta{
			Deterministic: stageDelta(current.Aggregate.Deterministic, baseline.Aggregate.Deterministic),
			Embedding:     stageDelta(current.Aggregate.Embedding, baseline.Aggregate.Embedding),
			Rework:        stageDelta(current.Aggregate.Rework, baseline.Aggregate.Rework),
		},
	}

	for _, p := range current.Portals {
		bp, ok := baseByPortal[p.Portal]
		if !ok {
			diff.Portals[p.Portal] = PortalDelta{Portal: p.Portal, InBaseline: false}
			continue
		}
		pd := PortalDelta{
			Portal:        p.Portal,
			InBaseline:    true,
			Deterministic: stageDelta(p.Deterministic, bp.Deterministic),
			Embedding:     stageDelta(p.Embedding, bp.Embedding),
			Rework:        stageDelta(p.Rework, bp.Rework),
		}
		diff.Portals[p.Portal] = pd
		scope := "portal=" + p.Portal
		diff.Regressions = append(diff.Regressions, checkStageRegression(scope, StageDeterministic, p.Deterministic, bp.Deterministic, maxRecallDrop)...)
		diff.Regressions = append(diff.Regressions, checkStageRegression(scope, StageEmbedding, p.Embedding, bp.Embedding, maxRecallDrop)...)
		diff.Regressions = append(diff.Regressions, checkStageRegression(scope, StageRework, p.Rework, bp.Rework, maxRecallDrop)...)
	}

	// A portal the baseline scored and this run did not is lost coverage: equal aggregate
	// rates would otherwise hide it. A portal new to this run is allowed.
	scored := make(map[string]bool, len(current.Portals))
	for _, p := range current.Portals {
		scored[p.Portal] = true
	}
	for _, bp := range baseline.Portals {
		if !scored[bp.Portal] {
			diff.Regressions = append(diff.Regressions, fmt.Sprintf(
				"baseline regression portal=%s missing from the current run (scored in the baseline)", bp.Portal))
		}
	}

	diff.Regressions = append(diff.Regressions, checkStageRegression("aggregate", StageDeterministic, current.Aggregate.Deterministic, baseline.Aggregate.Deterministic, maxRecallDrop)...)
	diff.Regressions = append(diff.Regressions, checkStageRegression("aggregate", StageEmbedding, current.Aggregate.Embedding, baseline.Aggregate.Embedding, maxRecallDrop)...)
	diff.Regressions = append(diff.Regressions, checkStageRegression("aggregate", StageRework, current.Aggregate.Rework, baseline.Aggregate.Rework, maxRecallDrop)...)

	return diff
}
