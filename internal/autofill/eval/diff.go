package eval

import (
	"cmp"
	"slices"
)

// StageDelta records metric changes for one stage between a baseline and current scorecard.
type StageDelta struct {
	PrecisionDelta     float64 `json:"precision_delta"`
	RecallDelta        float64 `json:"recall_delta"`
	F1Delta            float64 `json:"f1_delta"`
	WrongDelta         int     `json:"wrong_delta"`
	HeldOutRecallDelta float64 `json:"held_out_recall_delta"`
	MissingDelta       int     `json:"missing_delta"`
	RejectionRateDelta float64 `json:"rejection_rate_delta,omitempty"`
}

// PortalDelta records per-stage deltas for a single ATS portal.
type PortalDelta struct {
	Portal        string     `json:"portal"`
	Status        string     `json:"status"` // "compared", "added", or "removed"
	Deterministic StageDelta `json:"deterministic"`
	Embedding     StageDelta `json:"embedding"`
	Rework        StageDelta `json:"rework"`
}

// AggregateDelta records rolled-up per-stage deltas across all portals.
type AggregateDelta struct {
	Deterministic StageDelta `json:"deterministic"`
	Embedding     StageDelta `json:"embedding"`
	Rework        StageDelta `json:"rework"`
}

// ScorecardDiff summarizes per-portal and aggregate deltas against a baseline scorecard.
type ScorecardDiff struct {
	BaselineMode string         `json:"baseline_mode"`
	CurrentMode  string         `json:"current_mode"`
	Portals      []PortalDelta  `json:"portals"`
	Aggregate    AggregateDelta `json:"aggregate"`
}

func diffStage(base, cur StageMetrics) StageDelta {
	return StageDelta{
		PrecisionDelta:     round4(cur.Precision - base.Precision),
		RecallDelta:        round4(cur.Recall - base.Recall),
		F1Delta:            round4(cur.F1 - base.F1),
		WrongDelta:         cur.Wrong - base.Wrong,
		HeldOutRecallDelta: round4(cur.HeldOutRecall - base.HeldOutRecall),
		MissingDelta:       cur.MissingFields - base.MissingFields,
		RejectionRateDelta: round4(cur.ProposalRejectionRate - base.ProposalRejectionRate),
	}
}

// DiffScorecards computes per-portal and aggregate deltas from baseline to current.
func DiffScorecards(baseline, current Scorecard) ScorecardDiff {
	baseByPortal := make(map[string]PortalScorecard, len(baseline.Portals))
	for _, p := range baseline.Portals {
		baseByPortal[p.Portal] = p
	}
	curByPortal := make(map[string]PortalScorecard, len(current.Portals))
	for _, p := range current.Portals {
		curByPortal[p.Portal] = p
	}

	portalNames := make([]string, 0, len(baseByPortal)+len(curByPortal))
	seen := make(map[string]struct{}, len(baseByPortal)+len(curByPortal))
	for name := range baseByPortal {
		seen[name] = struct{}{}
		portalNames = append(portalNames, name)
	}
	for name := range curByPortal {
		if _, ok := seen[name]; !ok {
			portalNames = append(portalNames, name)
		}
	}
	slices.SortFunc(portalNames, cmp.Compare)

	deltas := make([]PortalDelta, 0, len(portalNames))
	for _, name := range portalNames {
		b, hasBase := baseByPortal[name]
		c, hasCur := curByPortal[name]
		switch {
		case hasBase && hasCur:
			deltas = append(deltas, PortalDelta{
				Portal:        name,
				Status:        "compared",
				Deterministic: diffStage(b.Deterministic, c.Deterministic),
				Embedding:     diffStage(b.Embedding, c.Embedding),
				Rework:        diffStage(b.Rework, c.Rework),
			})
		case hasCur:
			deltas = append(deltas, PortalDelta{
				Portal:        name,
				Status:        "added",
				Deterministic: diffStage(StageMetrics{}, c.Deterministic),
				Embedding:     diffStage(StageMetrics{}, c.Embedding),
				Rework:        diffStage(StageMetrics{}, c.Rework),
			})
		default:
			deltas = append(deltas, PortalDelta{
				Portal:        name,
				Status:        "removed",
				Deterministic: diffStage(b.Deterministic, StageMetrics{}),
				Embedding:     diffStage(b.Embedding, StageMetrics{}),
				Rework:        diffStage(b.Rework, StageMetrics{}),
			})
		}
	}

	return ScorecardDiff{
		BaselineMode: baseline.Mode,
		CurrentMode:  current.Mode,
		Portals:      deltas,
		Aggregate: AggregateDelta{
			Deterministic: diffStage(baseline.Aggregate.Deterministic, current.Aggregate.Deterministic),
			Embedding:     diffStage(baseline.Aggregate.Embedding, current.Aggregate.Embedding),
			Rework:        diffStage(baseline.Aggregate.Rework, current.Aggregate.Rework),
		},
	}
}
