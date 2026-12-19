package eval

import (
	"fmt"
	"math"
	"slices"
)

// ComputeSpread calculates minimum, maximum, range, and population standard deviation
// for a non-empty slice of rates, rounded to four decimal places.
func ComputeSpread(values []float64) MetricSpread {
	if len(values) == 0 {
		return MetricSpread{}
	}
	minVal, maxVal := values[0], values[0]
	sum := 0.0
	for _, v := range values {
		if v < minVal {
			minVal = v
		}
		if v > maxVal {
			maxVal = v
		}
		sum += v
	}
	mean := sum / float64(len(values))
	var sqDiff float64
	for _, v := range values {
		d := v - mean
		sqDiff += d * d
	}
	stdDev := math.Sqrt(sqDiff / float64(len(values)))
	return MetricSpread{
		Min:    round4(minVal),
		Max:    round4(maxVal),
		Range:  round4(maxVal - minVal),
		StdDev: round4(stdDev),
	}
}

// AggregateRuns combines scorecards from repeated evaluation runs into one unified Scorecard
// annotated with per-portal and aggregate recall spread statistics. If any individual run
// failed a gate, those failures are preserved. When checkSpread is true, any portal or
// aggregate stage whose recall range exceeds maxRecallSpread fails the gate.
func AggregateRuns(runs []Scorecard, maxRecallSpread float64, checkSpread bool) (Scorecard, error) {
	if len(runs) == 0 {
		return Scorecard{}, fmt.Errorf("eval: cannot aggregate zero runs")
	}
	if len(runs) == 1 {
		return runs[0], nil
	}

	out := runs[len(runs)-1]
	out.Runs = len(runs)
	out.Portals = slices.Clone(out.Portals)

	type stageSeries struct {
		det []float64
		emb []float64
		rew []float64
	}
	byPortal := make(map[string]*stageSeries, len(out.Portals))
	var aggSeries stageSeries

	var gateFailures []string
	for runIdx, r := range runs {
		aggSeries.det = append(aggSeries.det, r.Aggregate.Deterministic.Recall)
		aggSeries.emb = append(aggSeries.emb, r.Aggregate.Embedding.Recall)
		aggSeries.rew = append(aggSeries.rew, r.Aggregate.Rework.Recall)
		for _, p := range r.Portals {
			s, ok := byPortal[p.Portal]
			if !ok {
				s = &stageSeries{}
				byPortal[p.Portal] = s
			}
			s.det = append(s.det, p.Deterministic.Recall)
			s.emb = append(s.emb, p.Embedding.Recall)
			s.rew = append(s.rew, p.Rework.Recall)
		}
		for _, f := range r.Gate.Failures {
			gateFailures = append(gateFailures, fmt.Sprintf("run %d: %s", runIdx+1, f))
		}
	}

	const eps = 1e-9
	maxObserved := 0.0
	recordSpread := func(scope, stage string, values []float64) *MetricSpread {
		sp := ComputeSpread(values)
		if sp.Range > maxObserved {
			maxObserved = sp.Range
		}
		if checkSpread && sp.Range > maxRecallSpread+eps {
			gateFailures = append(gateFailures, fmt.Sprintf(
				"recall spread %s stage=%s range=%.4f (min=%.4f max=%.4f stddev=%.4f) > max_recall_spread=%.4f",
				scope, stage, sp.Range, sp.Min, sp.Max, sp.StdDev, maxRecallSpread,
			))
		}
		return &sp
	}

	for i := range out.Portals {
		p := &out.Portals[i]
		s := byPortal[p.Portal]
		scope := "portal=" + p.Portal
		p.Deterministic.RecallSpread = recordSpread(scope, StageDeterministic, s.det)
		p.Embedding.RecallSpread = recordSpread(scope, StageEmbedding, s.emb)
		p.Rework.RecallSpread = recordSpread(scope, StageRework, s.rew)
	}

	out.Aggregate.Deterministic.RecallSpread = recordSpread("aggregate", StageDeterministic, aggSeries.det)
	out.Aggregate.Embedding.RecallSpread = recordSpread("aggregate", StageEmbedding, aggSeries.emb)
	out.Aggregate.Rework.RecallSpread = recordSpread("aggregate", StageRework, aggSeries.rew)
	out.MaxRecallSpread = round4(maxObserved)

	out.Gate = GateResult{
		Passed:   len(gateFailures) == 0,
		Failures: gateFailures,
	}
	return out, nil
}
