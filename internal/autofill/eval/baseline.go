package eval

import (
	"fmt"
)

// BaselineDiff summarizes metric shifts between the current Scorecard and a prior baseline Scorecard.
type BaselineDiff struct {
	BaselineMode  string                 `json:"baseline_mode,omitempty"`
	MaxRecallDrop float64                `json:"max_recall_drop"`
	Aggregate     StageDelta             `json:"aggregate"`
	Portals       map[string]PortalDelta `json:"portals,omitempty"`
}

// StageDelta records signed metric deltas (current - baseline) for the aggregate scorecard.
type StageDelta struct {
	DeterministicRecallDelta float64 `json:"deterministic_recall_delta"`
	EmbeddingRecallDelta     float64 `json:"embedding_recall_delta"`
	ReworkRecallDelta        float64 `json:"rework_recall_delta"`
	HeldOutRecallDelta       float64 `json:"held_out_recall_delta"`
	PrecisionDelta           float64 `json:"precision_delta"`
	WrongDelta               int     `json:"wrong_delta"`
	RejectionRateDelta       float64 `json:"rejection_rate_delta"`
}

// PortalDelta records signed recall and wrong-fill deltas for one portal relative to a baseline.
type PortalDelta struct {
	Portal                   string  `json:"portal"`
	IsNew                    bool    `json:"is_new,omitempty"`
	DeterministicRecallDelta float64 `json:"deterministic_recall_delta"`
	EmbeddingRecallDelta     float64 `json:"embedding_recall_delta"`
	ReworkRecallDelta        float64 `json:"rework_recall_delta"`
	HeldOutRecallDelta       float64 `json:"held_out_recall_delta"`
	WrongDelta               int     `json:"wrong_delta"`
}

// LoadScorecard reads and unmarshals a JSON Scorecard artifact from disk.
func LoadScorecard(path string) (Scorecard, error) {
	sc, err := readJSON[Scorecard](path)
	if err != nil {
		return Scorecard{}, fmt.Errorf("eval: read baseline scorecard: %w", err)
	}
	if sc.Version == 0 && len(sc.Portals) == 0 {
		return Scorecard{}, fmt.Errorf("eval: baseline scorecard %s has no portals", path)
	}
	return sc, nil
}

// CompareBaseline computes signed deltas between current and baseline scorecards and returns
// gate failure messages whenever aggregate or per-portal recall (or aggregate precision) drops
// beyond maxRecallDrop.
func CompareBaseline(current, baseline Scorecard, maxRecallDrop float64) (BaselineDiff, []string) {
	const eps = 1e-9

	diff := BaselineDiff{
		BaselineMode:  baseline.Mode,
		MaxRecallDrop: maxRecallDrop,
		Aggregate: StageDelta{
			DeterministicRecallDelta: round4(current.Aggregate.Deterministic.Recall - baseline.Aggregate.Deterministic.Recall),
			EmbeddingRecallDelta:     round4(current.Aggregate.Embedding.Recall - baseline.Aggregate.Embedding.Recall),
			ReworkRecallDelta:        round4(current.Aggregate.Rework.Recall - baseline.Aggregate.Rework.Recall),
			HeldOutRecallDelta:       round4(current.Aggregate.Rework.HeldOutRecall - baseline.Aggregate.Rework.HeldOutRecall),
			PrecisionDelta:           round4(current.Aggregate.Rework.Precision - baseline.Aggregate.Rework.Precision),
			WrongDelta:               current.Aggregate.Rework.Wrong - baseline.Aggregate.Rework.Wrong,
			RejectionRateDelta:       round4(current.Aggregate.Rework.ProposalRejectionRate - baseline.Aggregate.Rework.ProposalRejectionRate),
		},
		Portals: make(map[string]PortalDelta, len(current.Portals)),
	}

	var failures []string
	checkDrop := func(scope, metric string, cur, base float64) {
		if cur+eps < base-maxRecallDrop {
			failures = append(failures, fmt.Sprintf(
				"baseline regression %s %s=%.4f < baseline=%.4f - max_recall_drop=%.4f (delta=%+.4f)",
				scope, metric, cur, base, maxRecallDrop, cur-base,
			))
		}
	}

	checkDrop("aggregate stage=deterministic", "recall", current.Aggregate.Deterministic.Recall, baseline.Aggregate.Deterministic.Recall)
	checkDrop("aggregate stage=embedding", "recall", current.Aggregate.Embedding.Recall, baseline.Aggregate.Embedding.Recall)
	checkDrop("aggregate stage=rework", "recall", current.Aggregate.Rework.Recall, baseline.Aggregate.Rework.Recall)
	checkDrop("aggregate stage=rework", "precision", current.Aggregate.Rework.Precision, baseline.Aggregate.Rework.Precision)

	baseByPortal := make(map[string]PortalScorecard, len(baseline.Portals))
	for _, bp := range baseline.Portals {
		baseByPortal[bp.Portal] = bp
	}
	for _, cp := range current.Portals {
		bp, ok := baseByPortal[cp.Portal]
		if !ok {
			diff.Portals[cp.Portal] = PortalDelta{
				Portal: cp.Portal,
				IsNew:  true,
			}
			continue
		}
		diff.Portals[cp.Portal] = PortalDelta{
			Portal:                   cp.Portal,
			DeterministicRecallDelta: round4(cp.Deterministic.Recall - bp.Deterministic.Recall),
			EmbeddingRecallDelta:     round4(cp.Embedding.Recall - bp.Embedding.Recall),
			ReworkRecallDelta:        round4(cp.Rework.Recall - bp.Rework.Recall),
			HeldOutRecallDelta:       round4(cp.Rework.HeldOutRecall - bp.Rework.HeldOutRecall),
			WrongDelta:               cp.Rework.Wrong - bp.Rework.Wrong,
		}
		checkDrop(fmt.Sprintf("portal=%s stage=deterministic", cp.Portal), "recall", cp.Deterministic.Recall, bp.Deterministic.Recall)
		checkDrop(fmt.Sprintf("portal=%s stage=embedding", cp.Portal), "recall", cp.Embedding.Recall, bp.Embedding.Recall)
		checkDrop(fmt.Sprintf("portal=%s stage=rework", cp.Portal), "recall", cp.Rework.Recall, bp.Rework.Recall)
	}

	return diff, failures
}
