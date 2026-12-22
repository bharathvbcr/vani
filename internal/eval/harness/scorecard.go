package harness

import (
	"encoding/json"
	"fmt"
	"strings"

	"github.com/bharathvbcr/Vani/internal/eval"
)

// ScorecardSchemaVersion is the version of the emitted JSON scorecard.
const ScorecardSchemaVersion = 2

// MetricOp indicates whether a metric must be >= a floor or <= a ceiling.
type MetricOp string

const (
	OpAtLeast MetricOp = ">="
	OpAtMost  MetricOp = "<="
)

// MetricResult is one evaluated metric with its threshold, signed delta, and
// pass status. Delta is always signed so that >= 0 means passing margin and
// < 0 means breach magnitude:
//   - for ">=": Value - Threshold
//   - for "<=": Threshold - Value
type MetricResult struct {
	Stage     string   `json:"stage"`
	Name      string   `json:"name"`
	Value     float64  `json:"value"`
	CILo      *float64 `json:"ci_lo,omitempty"`
	CIHi      *float64 `json:"ci_hi,omitempty"`
	SampleN   int      `json:"sample_n,omitempty"`
	CIMethod  string   `json:"ci_method,omitempty"`
	Threshold float64  `json:"threshold"`
	Op        MetricOp `json:"op"`
	Delta     float64  `json:"delta"`
	Passed    bool     `json:"passed"`
	Detail    string   `json:"detail,omitempty"`
}

// WithCI attaches an informational 95% confidence interval to m without
// changing scalar Value-vs-Threshold pass/fail gating.
func (m MetricResult) WithCI(lo, hi float64, sampleN int, method string) MetricResult {
	loCopy, hiCopy := lo, hi
	m.CILo = &loCopy
	m.CIHi = &hiCopy
	m.SampleN = sampleN
	m.CIMethod = method
	return m
}

// WithWilsonCI attaches a 95% Wilson score interval for k successes in n trials.
func (m MetricResult) WithWilsonCI(k, n int) MetricResult {
	lo, hi, ok := eval.Wilson(k, n)
	if !ok {
		return m
	}
	return m.WithCI(lo, hi, n, "wilson")
}

// NewFloorMetric constructs a >= floor MetricResult.
func NewFloorMetric(stage, name string, value, floor float64, detail string) MetricResult {
	return MetricResult{
		Stage:     stage,
		Name:      name,
		Value:     value,
		Threshold: floor,
		Op:        OpAtLeast,
		Delta:     value - floor,
		Passed:    value >= floor,
		Detail:    detail,
	}
}

// NewCeilingMetric constructs a <= ceiling MetricResult.
func NewCeilingMetric(stage, name string, value, ceiling float64, detail string) MetricResult {
	return MetricResult{
		Stage:     stage,
		Name:      name,
		Value:     value,
		Threshold: ceiling,
		Op:        OpAtMost,
		Delta:     ceiling - value,
		Passed:    value <= ceiling,
		Detail:    detail,
	}
}

// StageResult summarizes one stage of the offline evaluation harness.
type StageResult struct {
	Name    string         `json:"name"`
	Passed  bool           `json:"passed"`
	Metrics []MetricResult `json:"metrics"`
	Notes   []string       `json:"notes,omitempty"`
}

// WireStats records mock HTTP transport telemetry proving that requests went
// through egress.Doer to loopback only with zero live network calls.
type WireStats struct {
	ListenAddr         string `json:"listen_addr"`
	DoerRequests       int64  `json:"doer_requests"`
	OpenRouterRequests int64  `json:"openrouter_requests"`
	ManviLLMRequests   int64  `json:"manvi_llm_requests"`
	ExternalRequests   int64  `json:"external_requests"`
}

// SensitivityResult summarizes one built-in negative sensitivity check.
type SensitivityResult struct {
	Name            string   `json:"name"`
	Passed          bool     `json:"passed"`
	ExpectedBreach  string   `json:"expected_breach"`
	BreachedMetrics []string `json:"breached_metrics,omitempty"`
	Rule7Preserved  bool     `json:"rule7_preserved"`
	Detail          string   `json:"detail,omitempty"`
}

// Scorecard is the versioned deterministic output of one harness run.
type Scorecard struct {
	SchemaVersion int                 `json:"schema_version"`
	SuiteName     string              `json:"suite_name"`
	Passed        bool                `json:"passed"`
	TotalMetrics  int                 `json:"total_metrics"`
	FailedMetrics int                 `json:"failed_metrics"`
	Wire          WireStats           `json:"wire"`
	Stages        []StageResult       `json:"stages"`
	Sensitivity   []SensitivityResult `json:"sensitivity,omitempty"`
	Baseline      *BaselineDiff       `json:"baseline,omitempty"`
}

// Finalize computes aggregate counts and overall pass status deterministically.
func (sc *Scorecard) Finalize() {
	sc.SchemaVersion = ScorecardSchemaVersion
	sc.TotalMetrics = 0
	sc.FailedMetrics = 0
	allPassed := true
	for i := range sc.Stages {
		stagePassed := true
		for _, m := range sc.Stages[i].Metrics {
			sc.TotalMetrics++
			if !m.Passed {
				sc.FailedMetrics++
				stagePassed = false
				allPassed = false
			}
		}
		sc.Stages[i].Passed = stagePassed
	}
	for _, s := range sc.Sensitivity {
		if !s.Passed {
			allPassed = false
		}
	}
	sc.Passed = allPassed
}

// Breached returns all failing metrics in deterministic stage/metric order.
func (sc Scorecard) Breached() []MetricResult {
	var out []MetricResult
	for _, st := range sc.Stages {
		for _, m := range st.Metrics {
			if !m.Passed {
				out = append(out, m)
			}
		}
	}
	return out
}

// JSON renders the scorecard as deterministic indented JSON.
func (sc Scorecard) JSON() ([]byte, error) {
	b, err := json.MarshalIndent(sc, "", "  ")
	if err != nil {
		return nil, err
	}
	return append(b, '\n'), nil
}

// Markdown renders the scorecard as a human- and PR-friendly Markdown report.
func (sc Scorecard) Markdown() string {
	var b strings.Builder
	status := "PASS"
	if !sc.Passed {
		status = "FAIL"
	}
	fmt.Fprintf(&b, "# Vani Offline Eval Gate Scorecard (%s)\n\n", status)
	fmt.Fprintf(&b, "- **Suite**: `%s` (schema v%d)\n", sc.SuiteName, sc.SchemaVersion)
	fmt.Fprintf(&b, "- **Metrics**: %d passed / %d total (%d failed)\n", sc.TotalMetrics-sc.FailedMetrics, sc.TotalMetrics, sc.FailedMetrics)
	fmt.Fprintf(&b, "- **Mock HTTP Transport**: loopback `%s` via `egress.Doer` (%d total requests: %d OpenRouter Decisions, %d Manvi LLM SSE, %d external)\n\n",
		sc.Wire.ListenAddr, sc.Wire.DoerRequests, sc.Wire.OpenRouterRequests, sc.Wire.ManviLLMRequests, sc.Wire.ExternalRequests)

	b.WriteString("| Stage | Metric | Value | 95% CI | SampleN | Threshold | Delta | Status |\n")
	b.WriteString("|---|---|---:|---|---:|---:|---:|---|\n")
	for _, st := range sc.Stages {
		for _, m := range st.Metrics {
			stLabel := "PASS"
			if !m.Passed {
				stLabel = "FAIL"
			}
			ciStr := "—"
			if m.CILo != nil && m.CIHi != nil {
				ciStr = fmt.Sprintf("[%.4f, %.4f]", *m.CILo, *m.CIHi)
			}
			nStr := "—"
			if m.SampleN > 0 {
				nStr = fmt.Sprintf("%d", m.SampleN)
			}
			fmt.Fprintf(&b, "| `%s` | `%s` | %.4f | %s | %s | %s %.4f | %+.4f | **%s** |\n",
				st.Name, m.Name, m.Value, ciStr, nStr, m.Op, m.Threshold, m.Delta, stLabel)
		}
	}

	if breached := sc.Breached(); len(breached) > 0 {
		b.WriteString("\n## Breached Gates\n\n")
		for _, m := range breached {
			fmt.Fprintf(&b, "- `%s.%s`: got **%.4f**, want **%s %.4f** (delta `%+.4f`)",
				m.Stage, m.Name, m.Value, m.Op, m.Threshold, m.Delta)
			if m.Detail != "" {
				fmt.Fprintf(&b, " — %s", m.Detail)
			}
			b.WriteByte('\n')
		}
	}

	if len(sc.Sensitivity) > 0 {
		b.WriteString("\n## Negative Sensitivity Checks\n\n")
		b.WriteString("| Check | Expected Breach | Rule 7 Preserved | Status | Detail |\n")
		b.WriteString("|---|---|---|---|---|\n")
		for _, s := range sc.Sensitivity {
			stLabel := "PASS"
			if !s.Passed {
				stLabel = "FAIL"
			}
			r7 := "yes"
			if !s.Rule7Preserved {
				r7 = "no"
			}
			fmt.Fprintf(&b, "| `%s` | `%s` | %s | **%s** | %s |\n",
				s.Name, s.ExpectedBreach, r7, stLabel, s.Detail)
		}
	}

	return b.String()
}
