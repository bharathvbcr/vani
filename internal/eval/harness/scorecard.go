package harness

import "github.com/bharathvbcr/Vani/internal/eval/scorecard"

// ScorecardSchemaVersion is the version of the emitted JSON scorecard.
const ScorecardSchemaVersion = scorecard.ScorecardSchemaVersion

// MetricOp indicates whether a metric must be >= a floor or <= a ceiling.
type MetricOp = scorecard.MetricOp

const (
	OpAtLeast = scorecard.OpAtLeast
	OpAtMost  = scorecard.OpAtMost
)

// MetricResult is one evaluated metric with its threshold, signed delta, and
// pass status.
type MetricResult = scorecard.MetricResult

// NewFloorMetric constructs a >= floor MetricResult.
func NewFloorMetric(stage, name string, value, floor float64, detail string) MetricResult {
	return scorecard.NewFloorMetric(stage, name, value, floor, detail)
}

// NewCeilingMetric constructs a <= ceiling MetricResult.
func NewCeilingMetric(stage, name string, value, ceiling float64, detail string) MetricResult {
	return scorecard.NewCeilingMetric(stage, name, value, ceiling, detail)
}

// StageResult summarizes one stage of the offline evaluation harness.
type StageResult = scorecard.StageResult

// WireStats records mock HTTP transport telemetry proving that requests went
// through egress.Doer to loopback only with zero live network calls.
type WireStats = scorecard.WireStats

// SensitivityResult summarizes one built-in negative sensitivity check.
type SensitivityResult = scorecard.SensitivityResult

// Scorecard is the versioned deterministic output of one harness run.
type Scorecard = scorecard.Scorecard
