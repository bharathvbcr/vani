package pipeline

import (
	"encoding/json"
	"fmt"
	"math"
	"os"
	"slices"
	"strings"

	"github.com/bharathvbcr/Vani/internal/eval/scorecard"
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
	Pairs             int     `json:"pairs"`
	TP                int     `json:"tp"`
	FP                int     `json:"fp"`
	TN                int     `json:"tn"`
	FN                int     `json:"fn"`
	Precision         float64 `json:"precision"`
	Recall            float64 `json:"recall"`
	F1                float64 `json:"f1"`
	FalseMergeRate    float64 `json:"false_merge_rate"`
	SurvivorAccuracy  float64 `json:"survivor_accuracy"`
	LifecycleAccuracy float64 `json:"lifecycle_accuracy"`

	survivorChecked  int
	survivorCorrect  int
	lifecycleChecked int
	lifecycleCorrect int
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
	m.SurvivorAccuracy = 1.0
	if m.survivorChecked > 0 {
		m.SurvivorAccuracy = roundMetric(float64(m.survivorCorrect) / float64(m.survivorChecked))
	}
	m.LifecycleAccuracy = 1.0
	if m.lifecycleChecked > 0 {
		m.LifecycleAccuracy = roundMetric(float64(m.lifecycleCorrect) / float64(m.lifecycleChecked))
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

// DedupStageMetrics holds stage-checkpointed pairwise cluster and survivor
// metrics (such as the ingest-only Reconcile checkpoint before
// RepairWrongWayFolds and AnnotateNearDuplicates run).
type DedupStageMetrics struct {
	Postings         int                             `json:"postings"`
	Overall          DedupCategoryMetrics            `json:"overall"`
	Categories       map[string]DedupCategoryMetrics `json:"categories"`
	SurvivorAccuracy float64                         `json:"survivor_accuracy"`
}

// DedupEvalMetrics is the structured metrics payload emitted as
// `DEDUP_EVAL_METRICS <json>` by the replay harness.
type DedupEvalMetrics struct {
	Schema            string                          `json:"schema"`
	ArchiveVersion    string                          `json:"archive_version"`
	Days              int                             `json:"days"`
	Postings          int                             `json:"postings"`
	Overall           DedupCategoryMetrics            `json:"overall"`
	Categories        map[string]DedupCategoryMetrics `json:"categories"`
	SurvivorAccuracy  float64                         `json:"survivor_accuracy"`
	LifecycleAccuracy float64                         `json:"lifecycle_accuracy"`
	Ingest            *DedupStageMetrics              `json:"ingest,omitempty"`
	DupMethods        map[string]int                  `json:"dup_methods"`
	WidenedGates      map[string]int                  `json:"widened_gates"`
	PolicyCounts      DedupPolicyCounts               `json:"policy_counts"`
}

// DedupEvalTolerances bounds allowed metric regressions against baseline.
type DedupEvalTolerances struct {
	PrecisionDrop          float64 `json:"precision_drop"`
	RecallDrop             float64 `json:"recall_drop"`
	F1Drop                 float64 `json:"f1_drop"`
	FalseMergeRateIncrease float64 `json:"false_merge_rate_increase"`
	SurvivorAccuracyDrop   float64 `json:"survivor_accuracy_drop"`
	LifecycleAccuracyDrop  float64 `json:"lifecycle_accuracy_drop"`
}

// DedupEvalBaseline is the committed versioned baseline file.
type DedupEvalBaseline struct {
	Schema     string              `json:"schema"`
	Tolerances DedupEvalTolerances `json:"tolerances"`
	Metrics    DedupEvalMetrics    `json:"metrics"`
}

// DedupMetricRow is one row in the baseline diff table.
type DedupMetricRow struct {
	Scope                 string   `json:"scope"`
	BasePrecision         float64  `json:"base_precision"`
	CurrPrecision         float64  `json:"curr_precision"`
	DeltaPrecision        float64  `json:"delta_precision"`
	BaseRecall            float64  `json:"base_recall"`
	CurrRecall            float64  `json:"curr_recall"`
	DeltaRecall           float64  `json:"delta_recall"`
	BaseF1                float64  `json:"base_f1"`
	CurrF1                float64  `json:"curr_f1"`
	DeltaF1               float64  `json:"delta_f1"`
	BaseFalseMerge        float64  `json:"base_false_merge_rate"`
	CurrFalseMerge        float64  `json:"curr_false_merge_rate"`
	DeltaFalseMerge       float64  `json:"delta_false_merge_rate"`
	BaseSurvivorAccuracy  float64  `json:"base_survivor_accuracy"`
	CurrSurvivorAccuracy  float64  `json:"curr_survivor_accuracy"`
	DeltaSurvivorAccuracy float64  `json:"delta_survivor_accuracy"`
	BaseLifecycleAccuracy float64  `json:"base_lifecycle_accuracy"`
	CurrLifecycleAccuracy float64  `json:"curr_lifecycle_accuracy"`
	DeltaLifecycleAcc     float64  `json:"delta_lifecycle_accuracy"`
	Regressed             bool     `json:"regressed"`
	RegressionReasons     []string `json:"regression_reasons,omitempty"`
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
			Scope:                 scope,
			BasePrecision:         base.Precision,
			CurrPrecision:         curr.Precision,
			DeltaPrecision:        roundMetric(curr.Precision - base.Precision),
			BaseRecall:            base.Recall,
			CurrRecall:            curr.Recall,
			DeltaRecall:           roundMetric(curr.Recall - base.Recall),
			BaseF1:                base.F1,
			CurrF1:                curr.F1,
			DeltaF1:               roundMetric(curr.F1 - base.F1),
			BaseFalseMerge:        base.FalseMergeRate,
			CurrFalseMerge:        curr.FalseMergeRate,
			DeltaFalseMerge:       roundMetric(curr.FalseMergeRate - base.FalseMergeRate),
			BaseSurvivorAccuracy:  base.SurvivorAccuracy,
			CurrSurvivorAccuracy:  curr.SurvivorAccuracy,
			DeltaSurvivorAccuracy: roundMetric(curr.SurvivorAccuracy - base.SurvivorAccuracy),
			BaseLifecycleAccuracy: base.LifecycleAccuracy,
			CurrLifecycleAccuracy: curr.LifecycleAccuracy,
			DeltaLifecycleAcc:     roundMetric(curr.LifecycleAccuracy - base.LifecycleAccuracy),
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
		if base.SurvivorAccuracy-curr.SurvivorAccuracy > tol.SurvivorAccuracyDrop+eps {
			msg := fmt.Sprintf("%s survivor_accuracy dropped %.4f (%.4f -> %.4f, tol %.4f)", scope, base.SurvivorAccuracy-curr.SurvivorAccuracy, base.SurvivorAccuracy, curr.SurvivorAccuracy, tol.SurvivorAccuracyDrop)
			row.Regressed = true
			row.RegressionReasons = append(row.RegressionReasons, msg)
			diff.Regressions = append(diff.Regressions, msg)
		}
		if base.LifecycleAccuracy-curr.LifecycleAccuracy > tol.LifecycleAccuracyDrop+eps {
			msg := fmt.Sprintf("%s lifecycle_accuracy dropped %.4f (%.4f -> %.4f, tol %.4f)", scope, base.LifecycleAccuracy-curr.LifecycleAccuracy, base.LifecycleAccuracy, curr.LifecycleAccuracy, tol.LifecycleAccuracyDrop)
			row.Regressed = true
			row.RegressionReasons = append(row.RegressionReasons, msg)
			diff.Regressions = append(diff.Regressions, msg)
		}
		if row.Regressed {
			diff.Passed = false
		}
		return row
	}

	baseOverall := baseline.Metrics.Overall
	if baseOverall.SurvivorAccuracy == 0 && baseline.Metrics.SurvivorAccuracy > 0 {
		baseOverall.SurvivorAccuracy = baseline.Metrics.SurvivorAccuracy
	}
	if baseOverall.LifecycleAccuracy == 0 && baseline.Metrics.LifecycleAccuracy > 0 {
		baseOverall.LifecycleAccuracy = baseline.Metrics.LifecycleAccuracy
	}
	currOverall := current.Overall
	if currOverall.SurvivorAccuracy == 0 && current.SurvivorAccuracy > 0 {
		currOverall.SurvivorAccuracy = current.SurvivorAccuracy
	}
	if currOverall.LifecycleAccuracy == 0 && current.LifecycleAccuracy > 0 {
		currOverall.LifecycleAccuracy = current.LifecycleAccuracy
	}
	diff.Rows = append(diff.Rows, checkRow("overall", baseOverall, currOverall))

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
				Scope:                 c,
				BasePrecision:         baseCM.Precision,
				BaseRecall:            baseCM.Recall,
				BaseF1:                baseCM.F1,
				BaseFalseMerge:        baseCM.FalseMergeRate,
				BaseSurvivorAccuracy:  baseCM.SurvivorAccuracy,
				BaseLifecycleAccuracy: baseCM.LifecycleAccuracy,
				DeltaPrecision:        -baseCM.Precision,
				DeltaRecall:           -baseCM.Recall,
				DeltaF1:               -baseCM.F1,
				DeltaFalseMerge:       -baseCM.FalseMergeRate,
				DeltaSurvivorAccuracy: -baseCM.SurvivorAccuracy,
				DeltaLifecycleAcc:     -baseCM.LifecycleAccuracy,
				Regressed:             true,
				RegressionReasons:     []string{msg},
			})
			continue
		}
		if !inBase {
			// New category added: report its metrics with 0 baseline, never a regression.
			diff.Rows = append(diff.Rows, DedupMetricRow{
				Scope:                 c + " (new)",
				CurrPrecision:         currCM.Precision,
				DeltaPrecision:        currCM.Precision,
				CurrRecall:            currCM.Recall,
				DeltaRecall:           currCM.Recall,
				CurrF1:                currCM.F1,
				DeltaF1:               currCM.F1,
				CurrFalseMerge:        currCM.FalseMergeRate,
				DeltaFalseMerge:       currCM.FalseMergeRate,
				CurrSurvivorAccuracy:  currCM.SurvivorAccuracy,
				DeltaSurvivorAccuracy: currCM.SurvivorAccuracy,
				CurrLifecycleAccuracy: currCM.LifecycleAccuracy,
				DeltaLifecycleAcc:     currCM.LifecycleAccuracy,
			})
			continue
		}
		diff.Rows = append(diff.Rows, checkRow(c, baseCM, currCM))
	}

	compareStage := func(prefix string, baseStage, currStage *DedupStageMetrics) {
		switch {
		case baseStage == nil && currStage == nil:
			return
		case baseStage != nil && currStage == nil:
			msg := fmt.Sprintf("%s stage metrics missing from current metrics", prefix)
			diff.Passed = false
			diff.Regressions = append(diff.Regressions, msg)
			baseOv := baseStage.Overall
			if baseOv.SurvivorAccuracy == 0 && baseStage.SurvivorAccuracy > 0 {
				baseOv.SurvivorAccuracy = baseStage.SurvivorAccuracy
			}
			diff.Rows = append(diff.Rows, DedupMetricRow{
				Scope:                 prefix + ":overall",
				BasePrecision:         baseOv.Precision,
				BaseRecall:            baseOv.Recall,
				BaseF1:                baseOv.F1,
				BaseFalseMerge:        baseOv.FalseMergeRate,
				BaseSurvivorAccuracy:  baseOv.SurvivorAccuracy,
				BaseLifecycleAccuracy: baseOv.LifecycleAccuracy,
				DeltaPrecision:        -baseOv.Precision,
				DeltaRecall:           -baseOv.Recall,
				DeltaF1:               -baseOv.F1,
				DeltaFalseMerge:       -baseOv.FalseMergeRate,
				DeltaSurvivorAccuracy: -baseOv.SurvivorAccuracy,
				DeltaLifecycleAcc:     -baseOv.LifecycleAccuracy,
				Regressed:             true,
				RegressionReasons:     []string{msg},
			})
			return
		case baseStage == nil && currStage != nil:
			currOv := currStage.Overall
			if currOv.SurvivorAccuracy == 0 && currStage.SurvivorAccuracy > 0 {
				currOv.SurvivorAccuracy = currStage.SurvivorAccuracy
			}
			diff.Rows = append(diff.Rows, DedupMetricRow{
				Scope:                 prefix + ":overall (new)",
				CurrPrecision:         currOv.Precision,
				DeltaPrecision:        currOv.Precision,
				CurrRecall:            currOv.Recall,
				DeltaRecall:           currOv.Recall,
				CurrF1:                currOv.F1,
				DeltaF1:               currOv.F1,
				CurrFalseMerge:        currOv.FalseMergeRate,
				DeltaFalseMerge:       currOv.FalseMergeRate,
				CurrSurvivorAccuracy:  currOv.SurvivorAccuracy,
				DeltaSurvivorAccuracy: currOv.SurvivorAccuracy,
				CurrLifecycleAccuracy: currOv.LifecycleAccuracy,
				DeltaLifecycleAcc:     currOv.LifecycleAccuracy,
			})
			newCats := make([]string, 0, len(currStage.Categories))
			for c := range currStage.Categories {
				newCats = append(newCats, c)
			}
			slices.Sort(newCats)
			for _, c := range newCats {
				currCM := currStage.Categories[c]
				diff.Rows = append(diff.Rows, DedupMetricRow{
					Scope:                 prefix + ":" + c + " (new)",
					CurrPrecision:         currCM.Precision,
					DeltaPrecision:        currCM.Precision,
					CurrRecall:            currCM.Recall,
					DeltaRecall:           currCM.Recall,
					CurrF1:                currCM.F1,
					DeltaF1:               currCM.F1,
					CurrFalseMerge:        currCM.FalseMergeRate,
					DeltaFalseMerge:       currCM.FalseMergeRate,
					CurrSurvivorAccuracy:  currCM.SurvivorAccuracy,
					DeltaSurvivorAccuracy: currCM.SurvivorAccuracy,
					CurrLifecycleAccuracy: currCM.LifecycleAccuracy,
					DeltaLifecycleAcc:     currCM.LifecycleAccuracy,
				})
			}
			return
		}

		baseOv := baseStage.Overall
		if baseOv.SurvivorAccuracy == 0 && baseStage.SurvivorAccuracy > 0 {
			baseOv.SurvivorAccuracy = baseStage.SurvivorAccuracy
		}
		currOv := currStage.Overall
		if currOv.SurvivorAccuracy == 0 && currStage.SurvivorAccuracy > 0 {
			currOv.SurvivorAccuracy = currStage.SurvivorAccuracy
		}
		diff.Rows = append(diff.Rows, checkRow(prefix+":overall", baseOv, currOv))
		// Perfect rates over fewer labels pass every rate check: the scored
		// cohort must not shrink. An intended corpus change refreshes the
		// baseline (docs/TESTING.md).
		if currStage.Postings < baseStage.Postings || currOv.TP+currOv.FN < baseOv.TP+baseOv.FN {
			msg := fmt.Sprintf("%s cohort shrank: %d postings and %d true-merge pairs, baseline %d and %d",
				prefix, currStage.Postings, currOv.TP+currOv.FN, baseStage.Postings, baseOv.TP+baseOv.FN)
			diff.Passed = false
			diff.Regressions = append(diff.Regressions, msg)
		}

		stageCatSet := map[string]bool{}
		for c := range baseStage.Categories {
			stageCatSet[c] = true
		}
		for c := range currStage.Categories {
			stageCatSet[c] = true
		}
		stageCats := make([]string, 0, len(stageCatSet))
		for c := range stageCatSet {
			stageCats = append(stageCats, c)
		}
		slices.Sort(stageCats)

		for _, c := range stageCats {
			baseCM, inBase := baseStage.Categories[c]
			currCM, inCurr := currStage.Categories[c]
			scope := prefix + ":" + c
			if inBase && !inCurr {
				msg := fmt.Sprintf("%s category %s missing from current metrics", prefix, c)
				diff.Passed = false
				diff.Regressions = append(diff.Regressions, msg)
				diff.Rows = append(diff.Rows, DedupMetricRow{
					Scope:                 scope,
					BasePrecision:         baseCM.Precision,
					BaseRecall:            baseCM.Recall,
					BaseF1:                baseCM.F1,
					BaseFalseMerge:        baseCM.FalseMergeRate,
					BaseSurvivorAccuracy:  baseCM.SurvivorAccuracy,
					BaseLifecycleAccuracy: baseCM.LifecycleAccuracy,
					DeltaPrecision:        -baseCM.Precision,
					DeltaRecall:           -baseCM.Recall,
					DeltaF1:               -baseCM.F1,
					DeltaFalseMerge:       -baseCM.FalseMergeRate,
					DeltaSurvivorAccuracy: -baseCM.SurvivorAccuracy,
					DeltaLifecycleAcc:     -baseCM.LifecycleAccuracy,
					Regressed:             true,
					RegressionReasons:     []string{msg},
				})
				continue
			}
			if !inBase {
				diff.Rows = append(diff.Rows, DedupMetricRow{
					Scope:                 scope + " (new)",
					CurrPrecision:         currCM.Precision,
					DeltaPrecision:        currCM.Precision,
					CurrRecall:            currCM.Recall,
					DeltaRecall:           currCM.Recall,
					CurrF1:                currCM.F1,
					DeltaF1:               currCM.F1,
					CurrFalseMerge:        currCM.FalseMergeRate,
					DeltaFalseMerge:       currCM.FalseMergeRate,
					CurrSurvivorAccuracy:  currCM.SurvivorAccuracy,
					DeltaSurvivorAccuracy: currCM.SurvivorAccuracy,
					CurrLifecycleAccuracy: currCM.LifecycleAccuracy,
					DeltaLifecycleAcc:     currCM.LifecycleAccuracy,
				})
				continue
			}
			diff.Rows = append(diff.Rows, checkRow(scope, baseCM, currCM))
		}
	}

	compareStage("ingest", baseline.Metrics.Ingest, current.Ingest)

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
	fmt.Fprintf(&b, "- **Archive**: `%s` (%d days, %d postings)\n",
		diff.Current.ArchiveVersion, diff.Current.Days, diff.Current.Postings)
	fmt.Fprintf(&b, "- **Overall**: Precision `%.4f` (%s), Recall `%.4f` (%s), F1 `%.4f` (%s), False-Merge Rate `%.4f` (%s), Survivor Accuracy `%.4f` (%s), Lifecycle Accuracy `%.4f` (%s)\n",
		diff.Current.Overall.Precision, fmtDelta(diff.Current.Overall.Precision-diff.Baseline.Overall.Precision),
		diff.Current.Overall.Recall, fmtDelta(diff.Current.Overall.Recall-diff.Baseline.Overall.Recall),
		diff.Current.Overall.F1, fmtDelta(diff.Current.Overall.F1-diff.Baseline.Overall.F1),
		diff.Current.Overall.FalseMergeRate, fmtDelta(diff.Current.Overall.FalseMergeRate-diff.Baseline.Overall.FalseMergeRate),
		diff.Current.SurvivorAccuracy, fmtDelta(diff.Current.SurvivorAccuracy-diff.Baseline.SurvivorAccuracy),
		diff.Current.LifecycleAccuracy, fmtDelta(diff.Current.LifecycleAccuracy-diff.Baseline.LifecycleAccuracy),
	)
	if diff.Current.Ingest != nil {
		var baseIngest DedupStageMetrics
		if diff.Baseline.Ingest != nil {
			baseIngest = *diff.Baseline.Ingest
		}
		fmt.Fprintf(&b, "- **Ingest (`Reconcile`)**: (%d postings) Precision `%.4f` (%s), Recall `%.4f` (%s), F1 `%.4f` (%s), False-Merge Rate `%.4f` (%s), Survivor Accuracy `%.4f` (%s)\n",
			diff.Current.Ingest.Postings,
			diff.Current.Ingest.Overall.Precision, fmtDelta(diff.Current.Ingest.Overall.Precision-baseIngest.Overall.Precision),
			diff.Current.Ingest.Overall.Recall, fmtDelta(diff.Current.Ingest.Overall.Recall-baseIngest.Overall.Recall),
			diff.Current.Ingest.Overall.F1, fmtDelta(diff.Current.Ingest.Overall.F1-baseIngest.Overall.F1),
			diff.Current.Ingest.Overall.FalseMergeRate, fmtDelta(diff.Current.Ingest.Overall.FalseMergeRate-baseIngest.Overall.FalseMergeRate),
			diff.Current.Ingest.SurvivorAccuracy, fmtDelta(diff.Current.Ingest.SurvivorAccuracy-baseIngest.SurvivorAccuracy),
		)
	}
	b.WriteString("\n")

	b.WriteString("| Scope | Precision (Δ) | Recall (Δ) | F1 (Δ) | False-Merge Rate (Δ) | Survivor Acc (Δ) | Lifecycle Acc (Δ) | Status |\n")
	b.WriteString("|---|---:|---:|---:|---:|---:|---:|---|\n")
	for _, r := range diff.Rows {
		rowStatus := "OK"
		if r.Regressed {
			rowStatus = "REGRESSED"
		}
		fmt.Fprintf(&b, "| `%s` | %.4f (%s) | %.4f (%s) | %.4f (%s) | %.4f (%s) | %.4f (%s) | %.4f (%s) | %s |\n",
			r.Scope,
			r.CurrPrecision, fmtDelta(r.DeltaPrecision),
			r.CurrRecall, fmtDelta(r.DeltaRecall),
			r.CurrF1, fmtDelta(r.DeltaF1),
			r.CurrFalseMerge, fmtDelta(r.DeltaFalseMerge),
			r.CurrSurvivorAccuracy, fmtDelta(r.DeltaSurvivorAccuracy),
			r.CurrLifecycleAccuracy, fmtDelta(r.DeltaLifecycleAcc),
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

// buildDedupScorecard converts dedup replay evaluation metrics into the shared
// scorecard.Scorecard schema for CI export and base-versus-head diffing.
func buildDedupScorecard(baseline DedupEvalBaseline, current DedupEvalMetrics) scorecard.Scorecard {
	tol := baseline.Tolerances
	baseOverall := baseline.Metrics.Overall

	stages := []scorecard.StageResult{
		{
			Name: "overall",
			Metrics: []scorecard.MetricResult{
				scorecard.NewFloorMetric("overall", "precision", current.Overall.Precision, baseOverall.Precision-tol.PrecisionDrop, ""),
				scorecard.NewFloorMetric("overall", "recall", current.Overall.Recall, baseOverall.Recall-tol.RecallDrop, ""),
				scorecard.NewFloorMetric("overall", "f1", current.Overall.F1, baseOverall.F1-tol.F1Drop, ""),
				scorecard.NewCeilingMetric("overall", "false_merge_rate", current.Overall.FalseMergeRate, baseOverall.FalseMergeRate+tol.FalseMergeRateIncrease, ""),
				scorecard.NewFloorMetric("overall", "survivor_accuracy", current.SurvivorAccuracy, baseline.Metrics.SurvivorAccuracy-tol.SurvivorAccuracyDrop, ""),
				scorecard.NewFloorMetric("overall", "lifecycle_accuracy", current.LifecycleAccuracy, baseline.Metrics.LifecycleAccuracy-tol.LifecycleAccuracyDrop, ""),
			},
		},
	}

	if current.Ingest != nil {
		var baseIngest DedupStageMetrics
		if baseline.Metrics.Ingest != nil {
			baseIngest = *baseline.Metrics.Ingest
		}
		stages = append(stages, scorecard.StageResult{
			Name: "ingest",
			Metrics: []scorecard.MetricResult{
				scorecard.NewFloorMetric("ingest", "precision", current.Ingest.Overall.Precision, baseIngest.Overall.Precision-tol.PrecisionDrop, ""),
				scorecard.NewFloorMetric("ingest", "recall", current.Ingest.Overall.Recall, baseIngest.Overall.Recall-tol.RecallDrop, ""),
				scorecard.NewFloorMetric("ingest", "f1", current.Ingest.Overall.F1, baseIngest.Overall.F1-tol.F1Drop, ""),
				scorecard.NewCeilingMetric("ingest", "false_merge_rate", current.Ingest.Overall.FalseMergeRate, baseIngest.Overall.FalseMergeRate+tol.FalseMergeRateIncrease, ""),
				scorecard.NewFloorMetric("ingest", "survivor_accuracy", current.Ingest.SurvivorAccuracy, baseIngest.SurvivorAccuracy-tol.SurvivorAccuracyDrop, ""),
			},
		})
	}

	if len(current.Categories) > 0 {
		worstF1 := math.Inf(1)
		worstF1Cat := ""
		maxFM := -1.0
		maxFMCat := ""
		worstSurv := math.Inf(1)
		worstSurvCat := ""
		worstLife := math.Inf(1)
		worstLifeCat := ""

		cats := make([]string, 0, len(current.Categories))
		for c := range current.Categories {
			cats = append(cats, c)
		}
		slices.Sort(cats)
		for _, c := range cats {
			cm := current.Categories[c]
			if cm.F1 < worstF1 {
				worstF1 = cm.F1
				worstF1Cat = c
			}
			if cm.FalseMergeRate > maxFM {
				maxFM = cm.FalseMergeRate
				maxFMCat = c
			}
			if cm.SurvivorAccuracy < worstSurv {
				worstSurv = cm.SurvivorAccuracy
				worstSurvCat = c
			}
			if cm.LifecycleAccuracy < worstLife {
				worstLife = cm.LifecycleAccuracy
				worstLifeCat = c
			}
		}
		stages = append(stages, scorecard.StageResult{
			Name: "categories",
			Metrics: []scorecard.MetricResult{
				scorecard.NewFloorMetric("categories", "worst_category_f1", worstF1, 1.0-tol.F1Drop, worstF1Cat),
				scorecard.NewCeilingMetric("categories", "max_category_false_merge_rate", maxFM, tol.FalseMergeRateIncrease, maxFMCat),
				scorecard.NewFloorMetric("categories", "worst_category_survivor_accuracy", worstSurv, 1.0-tol.SurvivorAccuracyDrop, worstSurvCat),
				scorecard.NewFloorMetric("categories", "worst_category_lifecycle_accuracy", worstLife, 1.0-tol.LifecycleAccuracyDrop, worstLifeCat),
			},
		})
	}

	sc := scorecard.Scorecard{
		SuiteName: "dedup_replay",
		Stages:    stages,
	}
	sc.Finalize()
	return sc
}
