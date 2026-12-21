package harness

import (
	"encoding/json"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

// OfflineEvalBaselineSchema identifies the committed offline harness baseline JSON schema.
const OfflineEvalBaselineSchema = "offline-eval-baseline.v1"

const baselineFloatEps = 1e-9

// OfflineEvalTolerances controls how much regression against the committed
// baseline is permitted before the delta gate fails. Zero values enforce
// zero-regression against the baseline.
type OfflineEvalTolerances struct {
	DefaultFloorDrop       float64            `json:"default_floor_drop"`
	DefaultCeilingIncrease float64            `json:"default_ceiling_increase"`
	BrierIncrease          float64            `json:"brier_increase"`
	PrecisionDrop          float64            `json:"precision_drop"`
	NDCGDrop               float64            `json:"ndcg_drop"`
	SlotAccuracyDrop       float64            `json:"slot_accuracy_drop"`
	ByMetric               map[string]float64 `json:"by_metric,omitempty"`
}

// For returns the configured regression tolerance for metric m.
func (t OfflineEvalTolerances) For(m MetricResult) float64 {
	key := MetricKey(m.Stage, m.Name)
	if v, ok := t.ByMetric[key]; ok {
		return v
	}
	if v, ok := t.ByMetric[m.Name]; ok {
		return v
	}
	switch {
	case strings.HasPrefix(m.Name, "slot_accuracy_"):
		return t.SlotAccuracyDrop
	case strings.HasSuffix(m.Name, "_brier"):
		return t.BrierIncrease
	case strings.Contains(m.Name, "precision_at_"):
		return t.PrecisionDrop
	case strings.Contains(m.Name, "ndcg_at_"):
		return t.NDCGDrop
	case m.Op == OpAtMost:
		return t.DefaultCeilingIncrease
	default:
		return t.DefaultFloorDrop
	}
}

// BaselineMetric is one committed metric snapshot inside OfflineEvalBaseline.
type BaselineMetric struct {
	Stage string   `json:"stage"`
	Name  string   `json:"name"`
	Op    MetricOp `json:"op"`
	Value float64  `json:"value"`
}

// OfflineEvalBaseline is the committed baseline snapshot for the 4-stage offline harness.
type OfflineEvalBaseline struct {
	Schema     string                    `json:"schema"`
	SuiteName  string                    `json:"suite_name"`
	Tolerances OfflineEvalTolerances     `json:"tolerances"`
	Metrics    map[string]BaselineMetric `json:"metrics"`
}

// BaselineDiffRow records the comparison of a single metric against both its
// static threshold and its committed baseline.
type BaselineDiffRow struct {
	Stage           string   `json:"stage"`
	Name            string   `json:"name"`
	Op              MetricOp `json:"op"`
	Value           float64  `json:"value"`
	Threshold       float64  `json:"threshold"`
	Baseline        float64  `json:"baseline"`
	Delta           float64  `json:"delta"`
	Tolerance       float64  `json:"tolerance"`
	ThresholdPassed bool     `json:"threshold_passed"`
	BaselinePassed  bool     `json:"baseline_passed"`
	New             bool     `json:"new,omitempty"`
	Missing         bool     `json:"missing,omitempty"`
	Reason          string   `json:"reason,omitempty"`
}

// BaselineDiff summarizes comparing a Scorecard against a committed OfflineEvalBaseline.
type BaselineDiff struct {
	Schema      string            `json:"schema"`
	SuiteName   string            `json:"suite_name"`
	Passed      bool              `json:"passed"`
	Rows        []BaselineDiffRow `json:"rows"`
	Regressions []string          `json:"regressions,omitempty"`
}

// MetricKey returns the canonical map key "<stage>.<name>" for a metric.
func MetricKey(stage, name string) string {
	return stage + "." + name
}

// BaselineFromScorecard builds an OfflineEvalBaseline snapshot from sc.
func BaselineFromScorecard(sc Scorecard, tol OfflineEvalTolerances) OfflineEvalBaseline {
	metrics := make(map[string]BaselineMetric, sc.TotalMetrics)
	for _, st := range sc.Stages {
		for _, m := range st.Metrics {
			metrics[MetricKey(st.Name, m.Name)] = BaselineMetric{
				Stage: st.Name,
				Name:  m.Name,
				Op:    m.Op,
				Value: m.Value,
			}
		}
	}
	return OfflineEvalBaseline{
		Schema:     OfflineEvalBaselineSchema,
		SuiteName:  sc.SuiteName,
		Tolerances: tol,
		Metrics:    metrics,
	}
}

// LoadBaseline reads and validates a committed OfflineEvalBaseline JSON file.
func LoadBaseline(path string) (OfflineEvalBaseline, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return OfflineEvalBaseline{}, err
	}
	var b OfflineEvalBaseline
	if err := json.Unmarshal(raw, &b); err != nil {
		return OfflineEvalBaseline{}, fmt.Errorf("parse baseline %s: %w", path, err)
	}
	if b.Schema != OfflineEvalBaselineSchema {
		return OfflineEvalBaseline{}, fmt.Errorf("baseline %s schema = %q, want %q", path, b.Schema, OfflineEvalBaselineSchema)
	}
	if len(b.Metrics) == 0 {
		return OfflineEvalBaseline{}, fmt.Errorf("baseline %s has no metrics", path)
	}
	return b, nil
}

// SaveBaseline writes a deterministic indented baseline JSON file from sc,
// preserving existing tolerances when path already holds a valid baseline.
func SaveBaseline(path string, sc Scorecard) (OfflineEvalBaseline, error) {
	var tol OfflineEvalTolerances
	if existing, err := LoadBaseline(path); err == nil {
		tol = existing.Tolerances
	}
	updated := BaselineFromScorecard(sc, tol)
	var buf strings.Builder
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	if err := enc.Encode(updated); err != nil {
		return OfflineEvalBaseline{}, err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return OfflineEvalBaseline{}, err
	}
	if err := os.WriteFile(path, []byte(buf.String()), 0o644); err != nil {
		return OfflineEvalBaseline{}, err
	}
	return updated, nil
}

// CompareBaseline checks every metric in sc against the committed baseline and
// configured tolerances. Static threshold checks remain on Scorecard.Passed;
// BaselineDiff.Passed reflects baseline delta compliance.
func CompareBaseline(base OfflineEvalBaseline, sc Scorecard) BaselineDiff {
	diff := BaselineDiff{
		Schema:    base.Schema,
		SuiteName: sc.SuiteName,
		Passed:    true,
	}
	seen := make(map[string]bool, len(base.Metrics))

	for _, st := range sc.Stages {
		for _, m := range st.Metrics {
			key := MetricKey(st.Name, m.Name)
			seen[key] = true
			bm, inBase := base.Metrics[key]
			tol := base.Tolerances.For(m)
			if !inBase {
				diff.Rows = append(diff.Rows, BaselineDiffRow{
					Stage:           st.Name,
					Name:            m.Name,
					Op:              m.Op,
					Value:           m.Value,
					Threshold:       m.Threshold,
					Tolerance:       tol,
					ThresholdPassed: m.Passed,
					BaselinePassed:  true,
					New:             true,
				})
				continue
			}

			delta := m.Value - bm.Value
			row := BaselineDiffRow{
				Stage:           st.Name,
				Name:            m.Name,
				Op:              m.Op,
				Value:           m.Value,
				Threshold:       m.Threshold,
				Baseline:        bm.Value,
				Delta:           delta,
				Tolerance:       tol,
				ThresholdPassed: m.Passed,
				BaselinePassed:  true,
			}

			switch m.Op {
			case OpAtMost:
				if m.Value > bm.Value+tol+baselineFloatEps {
					row.BaselinePassed = false
					row.Reason = fmt.Sprintf("%s increased from %.4f to %.4f (delta %+.4f, max increase %.4f)",
						key, bm.Value, m.Value, delta, tol)
					diff.Passed = false
					diff.Regressions = append(diff.Regressions, row.Reason)
				}
			default:
				if m.Value < bm.Value-tol-baselineFloatEps {
					row.BaselinePassed = false
					row.Reason = fmt.Sprintf("%s dropped from %.4f to %.4f (delta %+.4f, max drop %.4f)",
						key, bm.Value, m.Value, delta, tol)
					diff.Passed = false
					diff.Regressions = append(diff.Regressions, row.Reason)
				}
			}

			diff.Rows = append(diff.Rows, row)
		}
	}

	var missingKeys []string
	for k := range base.Metrics {
		if !seen[k] {
			missingKeys = append(missingKeys, k)
		}
	}
	slices.Sort(missingKeys)
	for _, k := range missingKeys {
		bm := base.Metrics[k]
		reason := fmt.Sprintf("%s missing from current scorecard (baseline %.4f)", k, bm.Value)
		diff.Passed = false
		diff.Regressions = append(diff.Regressions, reason)
		diff.Rows = append(diff.Rows, BaselineDiffRow{
			Stage:           bm.Stage,
			Name:            bm.Name,
			Op:              bm.Op,
			Baseline:        bm.Value,
			Delta:           -bm.Value,
			ThresholdPassed: false,
			BaselinePassed:  false,
			Missing:         true,
			Reason:          reason,
		})
	}

	return diff
}

func fmtBaselineDelta(d float64) string {
	if math.Abs(d) < baselineFloatEps {
		return "0.0000"
	}
	return fmt.Sprintf("%+.4f", d)
}

// FormatMarkdownWithBaseline renders a PR- and $GITHUB_STEP_SUMMARY-friendly
// Markdown table combining static floor checks with baseline delta checks.
func FormatMarkdownWithBaseline(sc Scorecard, diff BaselineDiff) string {
	var b strings.Builder
	overallPassed := sc.Passed && diff.Passed
	status := "PASS"
	if !overallPassed {
		status = "FAIL"
	}
	staticStatus := "PASS"
	if !sc.Passed {
		staticStatus = "FAIL"
	}
	baselineStatus := "PASS"
	if !diff.Passed {
		baselineStatus = "FAIL (regression detected)"
	}

	fmt.Fprintf(&b, "## Vani 4-Stage Offline Eval Harness — %s\n\n", status)
	fmt.Fprintf(&b, "- **Suite**: `%s` (schema v%d)\n", sc.SuiteName, sc.SchemaVersion)
	fmt.Fprintf(&b, "- **Static floors**: %s (%d passed / %d total, %d failed)\n",
		staticStatus, sc.TotalMetrics-sc.FailedMetrics, sc.TotalMetrics, sc.FailedMetrics)
	fmt.Fprintf(&b, "- **Baseline delta gate**: %s (%d regressions)\n", baselineStatus, len(diff.Regressions))
	fmt.Fprintf(&b, "- **Mock HTTP transport**: loopback `%s` via `egress.Doer` (%d total requests: %d OpenRouter Decisions, %d Manvi LLM SSE, %d external)\n\n",
		sc.Wire.ListenAddr, sc.Wire.DoerRequests, sc.Wire.OpenRouterRequests, sc.Wire.ManviLLMRequests, sc.Wire.ExternalRequests)

	b.WriteString("| Stage | Metric | Value | Threshold | Baseline (Δ) | Status |\n")
	b.WriteString("|---|---|---:|---:|---:|---|\n")
	for _, r := range diff.Rows {
		rowStatus := "PASS"
		switch {
		case r.Missing:
			rowStatus = "**MISSING**"
		case !r.ThresholdPassed && !r.BaselinePassed:
			rowStatus = "**FAIL (floor+baseline)**"
		case !r.ThresholdPassed:
			rowStatus = "**FAIL (floor)**"
		case !r.BaselinePassed:
			rowStatus = "**REGRESSED**"
		case r.New:
			rowStatus = "PASS (new)"
		}

		baseCell := fmt.Sprintf("%.4f (%s)", r.Baseline, fmtBaselineDelta(r.Delta))
		if r.New {
			baseCell = "new"
		} else if r.Missing {
			baseCell = fmt.Sprintf("%.4f (missing)", r.Baseline)
		}

		valCell := fmt.Sprintf("%.4f", r.Value)
		threshCell := fmt.Sprintf("%s %.4f", r.Op, r.Threshold)
		if r.Missing {
			valCell = "—"
			threshCell = "—"
		}

		fmt.Fprintf(&b, "| `%s` | `%s` | %s | %s | %s | %s |\n",
			r.Stage, r.Name, valCell, threshCell, baseCell, rowStatus)
	}

	if breached := sc.Breached(); len(breached) > 0 {
		b.WriteString("\n### Breached Static Gates\n\n")
		for _, m := range breached {
			fmt.Fprintf(&b, "- `%s.%s`: got **%.4f**, want **%s %.4f** (delta `%+.4f`)",
				m.Stage, m.Name, m.Value, m.Op, m.Threshold, m.Delta)
			if m.Detail != "" {
				fmt.Fprintf(&b, " — %s", m.Detail)
			}
			b.WriteByte('\n')
		}
	}

	if len(diff.Regressions) > 0 {
		b.WriteString("\n### Baseline Regressions\n\n")
		for _, r := range diff.Regressions {
			fmt.Fprintf(&b, "- %s\n", r)
		}
	}

	return b.String()
}
