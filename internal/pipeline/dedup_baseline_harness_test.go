package pipeline

import (
	"encoding/json"
	"fmt"
	"math"
	"os"
	"slices"
	"strings"
)

const (
	// DedupEvalMetricsSchema identifies the structured DEDUP_EVAL_METRICS payload.
	DedupEvalMetricsSchema = "dedup-eval-metrics.v1"
	// DedupEvalBaselineSchema identifies the versioned baseline JSON file.
	DedupEvalBaselineSchema = "dedup-eval-baseline.v1"
)

// DedupCategoryMetrics holds pairwise cluster-level confusion counts and rates
// for either the overall replay or a single evaluation category.
type DedupCategoryMetrics struct {
	Pairs          int     `json:"pairs"`
	TP             int     `json:"tp"`
	FP             int     `json:"fp"`
	TN             int     `json:"tn"`
	FN             int     `json:"fn"`
	Precision      float64 `json:"precision"`
	Recall         float64 `json:"recall"`
	F1             float64 `json:"f1"`
	FalseMergeRate float64 `json:"false_merge_rate"`
}

func (m *DedupCategoryMetrics) finalize() {
	if m.TP+m.FP > 0 {
		m.Precision = roundMetric(float64(m.TP) / float64(m.TP+m.FP))
	} else if m.FN == 0 {
		m.Precision = 1.0
	}
	if m.TP+m.FN > 0 {
		m.Recall = roundMetric(float64(m.TP) / float64(m.TP+m.FN))
	} else if m.FP == 0 {
		m.Recall = 1.0
	}
	if m.Precision+m.Recall > 0 {
		m.F1 = roundMetric(2 * m.Precision * m.Recall / (m.Precision + m.Recall))
	}
	if m.FP+m.TN > 0 {
		m.FalseMergeRate = roundMetric(float64(m.FP) / float64(m.FP+m.TN))
	}
}

func roundMetric(v float64) float64 {
	return math.Round(v*10000) / 10000
}

// DedupPolicyCounts tracks multi-day lifecycle and policy counters accumulated
// across replay days.
type DedupPolicyCounts struct {
	WrongWayRepaired         int `json:"wrong_way_repaired"`
	DigestedBoardDuplicates  int `json:"digested_board_duplicates"`
	DigestedBoardCarriedOver int `json:"digested_board_carried_over"`
	DigestedBoardKept        int `json:"digested_board_kept"`
	DigestedBoardWaiting     int `json:"digested_board_waiting"`
	ExactRoleRescued         int `json:"exact_role_rescued"`
	ExcerptFolds             int `json:"excerpt_folds"`
}

// DedupEvalMetrics is the structured metrics payload emitted as
// `DEDUP_EVAL_METRICS <json>` by the replay harness.
type DedupEvalMetrics struct {
	Schema           string                          `json:"schema"`
	ArchiveVersion   string                          `json:"archive_version"`
	Days             int                             `json:"days"`
	Postings         int                             `json:"postings"`
	Overall          DedupCategoryMetrics            `json:"overall"`
	Categories       map[string]DedupCategoryMetrics `json:"categories"`
	SurvivorAccuracy float64                         `json:"survivor_accuracy"`
	DupMethods       map[string]int                  `json:"dup_methods"`
	WidenedGates     map[string]int                  `json:"widened_gates"`
	PolicyCounts     DedupPolicyCounts               `json:"policy_counts"`
}

// DedupEvalTolerances bounds allowed metric regressions against baseline.
type DedupEvalTolerances struct {
	PrecisionDrop          float64 `json:"precision_drop"`
	RecallDrop             float64 `json:"recall_drop"`
	F1Drop                 float64 `json:"f1_drop"`
	FalseMergeRateIncrease float64 `json:"false_merge_rate_increase"`
}

// DedupEvalBaseline is the committed versioned baseline file.
type DedupEvalBaseline struct {
	Schema     string              `json:"schema"`
	Tolerances DedupEvalTolerances `json:"tolerances"`
	Metrics    DedupEvalMetrics    `json:"metrics"`
}

// DedupMetricRow is one row in the baseline diff table.
type DedupMetricRow struct {
	Scope             string   `json:"scope"`
	BasePrecision     float64  `json:"base_precision"`
	CurrPrecision     float64  `json:"curr_precision"`
	DeltaPrecision    float64  `json:"delta_precision"`
	BaseRecall        float64  `json:"base_recall"`
	CurrRecall        float64  `json:"curr_recall"`
	DeltaRecall       float64  `json:"delta_recall"`
	BaseF1            float64  `json:"base_f1"`
	CurrF1            float64  `json:"curr_f1"`
	DeltaF1           float64  `json:"delta_f1"`
	BaseFalseMerge    float64  `json:"base_false_merge_rate"`
	CurrFalseMerge    float64  `json:"curr_false_merge_rate"`
	DeltaFalseMerge   float64  `json:"delta_false_merge_rate"`
	Regressed         bool     `json:"regressed"`
	RegressionReasons []string `json:"regression_reasons,omitempty"`
}

// DedupBaselineDiff summarizes all metric deltas and any regressions.
type DedupBaselineDiff struct {
	Passed      bool             `json:"passed"`
	Rows        []DedupMetricRow `json:"rows"`
	Regressions []string         `json:"regressions,omitempty"`
	Current     DedupEvalMetrics `json:"current"`
	Baseline    DedupEvalMetrics `json:"baseline"`
}

// LoadDedupEvalBaseline reads and validates a committed baseline JSON file.
func LoadDedupEvalBaseline(path string) (DedupEvalBaseline, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return DedupEvalBaseline{}, fmt.Errorf("dedup baseline: read %s: %w", path, err)
	}
	var b DedupEvalBaseline
	if err := json.Unmarshal(raw, &b); err != nil {
		return DedupEvalBaseline{}, fmt.Errorf("dedup baseline: decode %s: %w", path, err)
	}
	if b.Schema != DedupEvalBaselineSchema {
		return DedupEvalBaseline{}, fmt.Errorf("dedup baseline: unsupported schema %q (want %q)", b.Schema, DedupEvalBaselineSchema)
	}
	return b, nil
}

// CompareDedupBaseline compares current replay metrics against baseline and
// reports exact deltas plus any regression exceeding baseline.Tolerances.
func CompareDedupBaseline(baseline DedupEvalBaseline, current DedupEvalMetrics) DedupBaselineDiff {
	const eps = 1e-9
	tol := baseline.Tolerances
	diff := DedupBaselineDiff{
		Passed:   true,
		Current:  current,
		Baseline: baseline.Metrics,
	}

	checkRow := func(scope string, base, curr DedupCategoryMetrics) DedupMetricRow {
		row := DedupMetricRow{
			Scope:           scope,
			BasePrecision:   base.Precision,
			CurrPrecision:   curr.Precision,
			DeltaPrecision:  roundMetric(curr.Precision - base.Precision),
			BaseRecall:      base.Recall,
			CurrRecall:      curr.Recall,
			DeltaRecall:     roundMetric(curr.Recall - base.Recall),
			BaseF1:          base.F1,
			CurrF1:          curr.F1,
			DeltaF1:         roundMetric(curr.F1 - base.F1),
			BaseFalseMerge:  base.FalseMergeRate,
			CurrFalseMerge:  curr.FalseMergeRate,
			DeltaFalseMerge: roundMetric(curr.FalseMergeRate - base.FalseMergeRate),
		}
		if base.Precision-curr.Precision > tol.PrecisionDrop+eps {
			msg := fmt.Sprintf("%s precision dropped %.4f (%.4f -> %.4f, tol %.4f)", scope, base.Precision-curr.Precision, base.Precision, curr.Precision, tol.PrecisionDrop)
			row.Regressed = true
			row.RegressionReasons = append(row.RegressionReasons, msg)
			diff.Regressions = append(diff.Regressions, msg)
		}
		if base.Recall-curr.Recall > tol.RecallDrop+eps {
			msg := fmt.Sprintf("%s recall dropped %.4f (%.4f -> %.4f, tol %.4f)", scope, base.Recall-curr.Recall, base.Recall, curr.Recall, tol.RecallDrop)
			row.Regressed = true
			row.RegressionReasons = append(row.RegressionReasons, msg)
			diff.Regressions = append(diff.Regressions, msg)
		}
		if base.F1-curr.F1 > tol.F1Drop+eps {
			msg := fmt.Sprintf("%s F1 dropped %.4f (%.4f -> %.4f, tol %.4f)", scope, base.F1-curr.F1, base.F1, curr.F1, tol.F1Drop)
			row.Regressed = true
			row.RegressionReasons = append(row.RegressionReasons, msg)
			diff.Regressions = append(diff.Regressions, msg)
		}
		if curr.FalseMergeRate-base.FalseMergeRate > tol.FalseMergeRateIncrease+eps {
			msg := fmt.Sprintf("%s false_merge_rate increased %.4f (%.4f -> %.4f, tol %.4f)", scope, curr.FalseMergeRate-base.FalseMergeRate, base.FalseMergeRate, curr.FalseMergeRate, tol.FalseMergeRateIncrease)
			row.Regressed = true
			row.RegressionReasons = append(row.RegressionReasons, msg)
			diff.Regressions = append(diff.Regressions, msg)
		}
		if row.Regressed {
			diff.Passed = false
		}
		return row
	}

	diff.Rows = append(diff.Rows, checkRow("overall", baseline.Metrics.Overall, current.Overall))

	catSet := map[string]bool{}
	for c := range baseline.Metrics.Categories {
		catSet[c] = true
	}
	for c := range current.Categories {
		catSet[c] = true
	}
	cats := make([]string, 0, len(catSet))
	for c := range catSet {
		cats = append(cats, c)
	}
	slices.Sort(cats)

	for _, c := range cats {
		baseCM, inBase := baseline.Metrics.Categories[c]
		currCM, inCurr := current.Categories[c]
		if inBase && !inCurr {
			msg := fmt.Sprintf("category %s missing from current metrics", c)
			diff.Passed = false
			diff.Regressions = append(diff.Regressions, msg)
			diff.Rows = append(diff.Rows, DedupMetricRow{
				Scope:             c,
				BasePrecision:     baseCM.Precision,
				BaseRecall:        baseCM.Recall,
				BaseF1:            baseCM.F1,
				BaseFalseMerge:    baseCM.FalseMergeRate,
				DeltaPrecision:    -baseCM.Precision,
				DeltaRecall:       -baseCM.Recall,
				DeltaF1:           -baseCM.F1,
				DeltaFalseMerge:   -baseCM.FalseMergeRate,
				Regressed:         true,
				RegressionReasons: []string{msg},
			})
			continue
		}
		if !inBase {
			// New category added: report its metrics with 0 baseline, never a regression.
			diff.Rows = append(diff.Rows, DedupMetricRow{
				Scope:           c + " (new)",
				CurrPrecision:   currCM.Precision,
				DeltaPrecision:  currCM.Precision,
				CurrRecall:      currCM.Recall,
				DeltaRecall:     currCM.Recall,
				CurrF1:          currCM.F1,
				DeltaF1:         currCM.F1,
				CurrFalseMerge:  currCM.FalseMergeRate,
				DeltaFalseMerge: currCM.FalseMergeRate,
			})
			continue
		}
		diff.Rows = append(diff.Rows, checkRow(c, baseCM, currCM))
	}

	return diff
}

func fmtDelta(d float64) string {
	if math.Abs(d) < 1e-9 {
		return "0.0000"
	}
	return fmt.Sprintf("%+.4f", d)
}

// FormatDedupDiffMarkdown renders a Markdown summary table of current metrics
// and baseline deltas suitable for $GITHUB_STEP_SUMMARY.
func FormatDedupDiffMarkdown(diff DedupBaselineDiff) string {
	var b strings.Builder
	status := "PASS"
	if !diff.Passed {
		status = "FAIL (regression detected)"
	}
	fmt.Fprintf(&b, "## Deduplication Ledger Replay Evaluation — %s\n\n", status)
	fmt.Fprintf(&b, "- **Archive**: `%s` (%d days, %d postings, survivor accuracy `%.4f`)\n",
		diff.Current.ArchiveVersion, diff.Current.Days, diff.Current.Postings, diff.Current.SurvivorAccuracy)
	fmt.Fprintf(&b, "- **Overall**: Precision `%.4f` (%s), Recall `%.4f` (%s), F1 `%.4f` (%s), False-Merge Rate `%.4f` (%s)\n\n",
		diff.Current.Overall.Precision, fmtDelta(diff.Current.Overall.Precision-diff.Baseline.Overall.Precision),
		diff.Current.Overall.Recall, fmtDelta(diff.Current.Overall.Recall-diff.Baseline.Overall.Recall),
		diff.Current.Overall.F1, fmtDelta(diff.Current.Overall.F1-diff.Baseline.Overall.F1),
		diff.Current.Overall.FalseMergeRate, fmtDelta(diff.Current.Overall.FalseMergeRate-diff.Baseline.Overall.FalseMergeRate),
	)

	b.WriteString("| Scope | Precision (Δ) | Recall (Δ) | F1 (Δ) | False-Merge Rate (Δ) | Status |\n")
	b.WriteString("|---|---:|---:|---:|---:|---|\n")
	for _, r := range diff.Rows {
		rowStatus := "OK"
		if r.Regressed {
			rowStatus = "REGRESSED"
		}
		fmt.Fprintf(&b, "| `%s` | %.4f (%s) | %.4f (%s) | %.4f (%s) | %.4f (%s) | %s |\n",
			r.Scope,
			r.CurrPrecision, fmtDelta(r.DeltaPrecision),
			r.CurrRecall, fmtDelta(r.DeltaRecall),
			r.CurrF1, fmtDelta(r.DeltaF1),
			r.CurrFalseMerge, fmtDelta(r.DeltaFalseMerge),
			rowStatus,
		)
	}

	if len(diff.Current.DupMethods) > 0 || len(diff.Current.WidenedGates) > 0 {
		b.WriteString("\n### Gate & Method Breakdown\n\n")
		if len(diff.Current.DupMethods) > 0 {
			keys := make([]string, 0, len(diff.Current.DupMethods))
			for k := range diff.Current.DupMethods {
				keys = append(keys, k)
			}
			slices.Sort(keys)
			parts := make([]string, 0, len(keys))
			for _, k := range keys {
				parts = append(parts, fmt.Sprintf("`%s`: %d", k, diff.Current.DupMethods[k]))
			}
			fmt.Fprintf(&b, "- **Dup methods**: %s\n", strings.Join(parts, ", "))
		}
		if len(diff.Current.WidenedGates) > 0 {
			keys := make([]string, 0, len(diff.Current.WidenedGates))
			for k := range diff.Current.WidenedGates {
				keys = append(keys, k)
			}
			slices.Sort(keys)
			parts := make([]string, 0, len(keys))
			for _, k := range keys {
				parts = append(parts, fmt.Sprintf("`%s`: %d", k, diff.Current.WidenedGates[k]))
			}
			fmt.Fprintf(&b, "- **Widened gates**: %s\n", strings.Join(parts, ", "))
		}
		pc := diff.Current.PolicyCounts
		fmt.Fprintf(&b, "- **Lifecycle / policy**: wrong_way_repaired=%d, digested_board_dups=%d, carried_over=%d, kept=%d, waiting=%d, exact_role_rescued=%d, excerpt_folds=%d\n",
			pc.WrongWayRepaired, pc.DigestedBoardDuplicates, pc.DigestedBoardCarriedOver,
			pc.DigestedBoardKept, pc.DigestedBoardWaiting, pc.ExactRoleRescued, pc.ExcerptFolds)
	}

	if len(diff.Regressions) > 0 {
		b.WriteString("\n### Regressions\n\n")
		for _, msg := range diff.Regressions {
			fmt.Fprintf(&b, "- %s\n", msg)
		}
	}
	return b.String()
}
