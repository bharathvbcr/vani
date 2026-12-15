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
	Pairs            int     `json:"pairs"`
	TP               int     `json:"tp"`
	FP               int     `json:"fp"`
	TN               int     `json:"tn"`
	FN               int     `json:"fn"`
	Precision        float64 `json:"precision"`
	Recall           float64 `json:"recall"`
	F1               float64 `json:"f1"`
	FalseMergeRate   float64 `json:"false_merge_rate"`
	SurvivorAccuracy float64 `json:"survivor_accuracy"`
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

// DedupSemanticMetrics tracks deterministic offline semantic candidate
// annotation, contrast veto accuracy, and Rule 7 non-demotion compliance.
type DedupSemanticMetrics struct {
	SimilarityConfigured       bool    `json:"similarity_configured"`
	SimilarityErrors           int     `json:"similarity_errors"`
	DigestedSemanticCandidates int     `json:"digested_semantic_candidates"`
	DigestedVetoed             int     `json:"digested_vetoed"`
	Pairs                      int     `json:"pairs"`
	TP                         int     `json:"tp"`
	FP                         int     `json:"fp"`
	TN                         int     `json:"tn"`
	FN                         int     `json:"fn"`
	CandidatePrecision         float64 `json:"candidate_precision"`
	CandidateRecall            float64 `json:"candidate_recall"`
	VetoChecked                int     `json:"veto_checked"`
	VetoCorrect                int     `json:"veto_correct"`
	VetoAccuracy               float64 `json:"veto_accuracy"`
	FalseDemotions             int     `json:"false_demotions"`
	NonDemotionCompliant       bool    `json:"non_demotion_compliant"`
}

func (m *DedupSemanticMetrics) finalize() {
	if m.TP+m.FP > 0 {
		m.CandidatePrecision = roundMetric(float64(m.TP) / float64(m.TP+m.FP))
	} else if m.FN == 0 {
		m.CandidatePrecision = 1.0
	}
	if m.TP+m.FN > 0 {
		m.CandidateRecall = roundMetric(float64(m.TP) / float64(m.TP+m.FN))
	} else if m.FP == 0 {
		m.CandidateRecall = 1.0
	}
	if m.VetoChecked > 0 {
		m.VetoAccuracy = roundMetric(float64(m.VetoCorrect) / float64(m.VetoChecked))
	} else {
		m.VetoAccuracy = 1.0
	}
	m.NonDemotionCompliant = m.FalseDemotions == 0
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
	Semantic         DedupSemanticMetrics            `json:"semantic"`
}

// DedupEvalTolerances bounds allowed metric regressions against baseline.
type DedupEvalTolerances struct {
	PrecisionDrop            float64           `json:"precision_drop"`
	RecallDrop               float64           `json:"recall_drop"`
	F1Drop                   float64           `json:"f1_drop"`
	FalseMergeRateIncrease   float64           `json:"false_merge_rate_increase"`
	SurvivorAccuracyDrop     float64           `json:"survivor_accuracy_drop"`
	PolicyCountsDrift        DedupPolicyCounts `json:"policy_counts_drift"`
	SemanticPrecisionDrop    float64           `json:"semantic_precision_drop"`
	SemanticRecallDrop       float64           `json:"semantic_recall_drop"`
	SemanticVetoAccuracyDrop float64           `json:"semantic_veto_accuracy_drop"`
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
	Regressed             bool     `json:"regressed"`
	RegressionReasons     []string `json:"regression_reasons,omitempty"`
}

// DedupPolicyDiff records the baseline comparison for one PolicyCounts counter.
type DedupPolicyDiff struct {
	Name      string `json:"name"`
	Baseline  int    `json:"baseline"`
	Current   int    `json:"current"`
	Delta     int    `json:"delta"`
	Tolerance int    `json:"tolerance"`
	Regressed bool   `json:"regressed"`
	Reason    string `json:"reason,omitempty"`
}

// DedupSemanticDiff summarizes baseline deltas and regression status for
// deterministic semantic evaluation metrics.
type DedupSemanticDiff struct {
	Active              bool     `json:"active"`
	BasePrecision       float64  `json:"base_candidate_precision"`
	CurrPrecision       float64  `json:"curr_candidate_precision"`
	DeltaPrecision      float64  `json:"delta_candidate_precision"`
	BaseRecall          float64  `json:"base_candidate_recall"`
	CurrRecall          float64  `json:"curr_candidate_recall"`
	DeltaRecall         float64  `json:"delta_candidate_recall"`
	BaseVetoAccuracy    float64  `json:"base_veto_accuracy"`
	CurrVetoAccuracy    float64  `json:"curr_veto_accuracy"`
	DeltaVetoAccuracy   float64  `json:"delta_veto_accuracy"`
	BaseFalseDemotions  int      `json:"base_false_demotions"`
	CurrFalseDemotions  int      `json:"curr_false_demotions"`
	DeltaFalseDemotions int      `json:"delta_false_demotions"`
	Regressed           bool     `json:"regressed"`
	RegressionReasons   []string `json:"regression_reasons,omitempty"`
}

// DedupBaselineDiff summarizes all metric deltas and any regressions.
type DedupBaselineDiff struct {
	Passed             bool                    `json:"passed"`
	Rows               []DedupMetricRow        `json:"rows"`
	PolicyDiffs        []DedupPolicyDiff       `json:"policy_diffs"`
	Semantic           DedupSemanticDiff       `json:"semantic"`
	SurvivorMismatches []DedupSurvivorMismatch `json:"survivor_mismatches,omitempty"`
	Regressions        []string                `json:"regressions,omitempty"`
	Current            DedupEvalMetrics        `json:"current"`
	Baseline           DedupEvalMetrics        `json:"baseline"`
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

	checkRow := func(scope string, base, curr DedupCategoryMetrics, baseSurv, currSurv float64) DedupMetricRow {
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
			BaseSurvivorAccuracy:  baseSurv,
			CurrSurvivorAccuracy:  currSurv,
			DeltaSurvivorAccuracy: roundMetric(currSurv - baseSurv),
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
		if baseSurv-currSurv > tol.SurvivorAccuracyDrop+eps {
			msg := fmt.Sprintf("%s survivor_accuracy dropped %.4f (%.4f -> %.4f, tol %.4f)", scope, baseSurv-currSurv, baseSurv, currSurv, tol.SurvivorAccuracyDrop)
			row.Regressed = true
			row.RegressionReasons = append(row.RegressionReasons, msg)
			diff.Regressions = append(diff.Regressions, msg)
		}
		if row.Regressed {
			diff.Passed = false
		}
		return row
	}

	diff.Rows = append(diff.Rows, checkRow("overall", baseline.Metrics.Overall, current.Overall, baseline.Metrics.SurvivorAccuracy, current.SurvivorAccuracy))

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
				DeltaPrecision:        -baseCM.Precision,
				DeltaRecall:           -baseCM.Recall,
				DeltaF1:               -baseCM.F1,
				DeltaFalseMerge:       -baseCM.FalseMergeRate,
				DeltaSurvivorAccuracy: -baseCM.SurvivorAccuracy,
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
			})
			continue
		}
		diff.Rows = append(diff.Rows, checkRow(c, baseCM, currCM, baseCM.SurvivorAccuracy, currCM.SurvivorAccuracy))
	}

	// Gate all seven PolicyCounts fields against their allowed drift.
	basePC := baseline.Metrics.PolicyCounts
	currPC := current.PolicyCounts
	driftTol := tol.PolicyCountsDrift
	policySpecs := []struct {
		name string
		base int
		curr int
		tol  int
	}{
		{"wrong_way_repaired", basePC.WrongWayRepaired, currPC.WrongWayRepaired, driftTol.WrongWayRepaired},
		{"digested_board_duplicates", basePC.DigestedBoardDuplicates, currPC.DigestedBoardDuplicates, driftTol.DigestedBoardDuplicates},
		{"digested_board_carried_over", basePC.DigestedBoardCarriedOver, currPC.DigestedBoardCarriedOver, driftTol.DigestedBoardCarriedOver},
		{"digested_board_kept", basePC.DigestedBoardKept, currPC.DigestedBoardKept, driftTol.DigestedBoardKept},
		{"digested_board_waiting", basePC.DigestedBoardWaiting, currPC.DigestedBoardWaiting, driftTol.DigestedBoardWaiting},
		{"exact_role_rescued", basePC.ExactRoleRescued, currPC.ExactRoleRescued, driftTol.ExactRoleRescued},
		{"excerpt_folds", basePC.ExcerptFolds, currPC.ExcerptFolds, driftTol.ExcerptFolds},
	}
	for _, ps := range policySpecs {
		delta := ps.curr - ps.base
		absDelta := delta
		if absDelta < 0 {
			absDelta = -absDelta
		}
		pd := DedupPolicyDiff{
			Name:      ps.name,
			Baseline:  ps.base,
			Current:   ps.curr,
			Delta:     delta,
			Tolerance: ps.tol,
		}
		if absDelta > ps.tol {
			pd.Regressed = true
			pd.Reason = fmt.Sprintf("policy_counts.%s drifted %s (%d -> %d, tol %d)", ps.name, fmtIntDelta(delta), ps.base, ps.curr, ps.tol)
			diff.Passed = false
			diff.Regressions = append(diff.Regressions, pd.Reason)
		}
		diff.PolicyDiffs = append(diff.PolicyDiffs, pd)
	}

	// Gate deterministic semantic metrics and Rule 7 non-demotion compliance.
	baseSem := baseline.Metrics.Semantic
	currSem := current.Semantic
	semActive := baseSem.Pairs > 0 || currSem.Pairs > 0 || currSem.FalseDemotions > 0 || currSem.SimilarityConfigured || currSem.SimilarityErrors > 0
	semDiff := DedupSemanticDiff{
		Active:              semActive,
		BasePrecision:       baseSem.CandidatePrecision,
		CurrPrecision:       currSem.CandidatePrecision,
		DeltaPrecision:      roundMetric(currSem.CandidatePrecision - baseSem.CandidatePrecision),
		BaseRecall:          baseSem.CandidateRecall,
		CurrRecall:          currSem.CandidateRecall,
		DeltaRecall:         roundMetric(currSem.CandidateRecall - baseSem.CandidateRecall),
		BaseVetoAccuracy:    baseSem.VetoAccuracy,
		CurrVetoAccuracy:    currSem.VetoAccuracy,
		DeltaVetoAccuracy:   roundMetric(currSem.VetoAccuracy - baseSem.VetoAccuracy),
		BaseFalseDemotions:  baseSem.FalseDemotions,
		CurrFalseDemotions:  currSem.FalseDemotions,
		DeltaFalseDemotions: currSem.FalseDemotions - baseSem.FalseDemotions,
	}
	if currSem.FalseDemotions > 0 {
		msg := fmt.Sprintf("semantic false_demotions=%d (must be 0; Rule 7 violation)", currSem.FalseDemotions)
		semDiff.Regressed = true
		semDiff.RegressionReasons = append(semDiff.RegressionReasons, msg)
		diff.Regressions = append(diff.Regressions, msg)
	}
	if currSem.SimilarityErrors > 0 {
		msg := fmt.Sprintf("semantic similarity_errors=%d (must be 0)", currSem.SimilarityErrors)
		semDiff.Regressed = true
		semDiff.RegressionReasons = append(semDiff.RegressionReasons, msg)
		diff.Regressions = append(diff.Regressions, msg)
	}
	if baseSem.Pairs > 0 {
		if currSem.Pairs == 0 {
			msg := "semantic evaluation pairs missing from current metrics"
			semDiff.Regressed = true
			semDiff.RegressionReasons = append(semDiff.RegressionReasons, msg)
			diff.Regressions = append(diff.Regressions, msg)
		} else {
			if baseSem.CandidatePrecision-currSem.CandidatePrecision > tol.SemanticPrecisionDrop+eps {
				msg := fmt.Sprintf("semantic candidate_precision dropped %.4f (%.4f -> %.4f, tol %.4f)", baseSem.CandidatePrecision-currSem.CandidatePrecision, baseSem.CandidatePrecision, currSem.CandidatePrecision, tol.SemanticPrecisionDrop)
				semDiff.Regressed = true
				semDiff.RegressionReasons = append(semDiff.RegressionReasons, msg)
				diff.Regressions = append(diff.Regressions, msg)
			}
			if baseSem.CandidateRecall-currSem.CandidateRecall > tol.SemanticRecallDrop+eps {
				msg := fmt.Sprintf("semantic candidate_recall dropped %.4f (%.4f -> %.4f, tol %.4f)", baseSem.CandidateRecall-currSem.CandidateRecall, baseSem.CandidateRecall, currSem.CandidateRecall, tol.SemanticRecallDrop)
				semDiff.Regressed = true
				semDiff.RegressionReasons = append(semDiff.RegressionReasons, msg)
				diff.Regressions = append(diff.Regressions, msg)
			}
			if baseSem.VetoAccuracy-currSem.VetoAccuracy > tol.SemanticVetoAccuracyDrop+eps {
				msg := fmt.Sprintf("semantic veto_accuracy dropped %.4f (%.4f -> %.4f, tol %.4f)", baseSem.VetoAccuracy-currSem.VetoAccuracy, baseSem.VetoAccuracy, currSem.VetoAccuracy, tol.SemanticVetoAccuracyDrop)
				semDiff.Regressed = true
				semDiff.RegressionReasons = append(semDiff.RegressionReasons, msg)
				diff.Regressions = append(diff.Regressions, msg)
			}
		}
	}
	if semDiff.Regressed {
		diff.Passed = false
	}
	diff.Semantic = semDiff

	return diff
}

func fmtDelta(d float64) string {
	if math.Abs(d) < 1e-9 {
		return "0.0000"
	}
	return fmt.Sprintf("%+.4f", d)
}

func fmtIntDelta(d int) string {
	if d == 0 {
		return "0"
	}
	return fmt.Sprintf("%+d", d)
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
	fmt.Fprintf(&b, "- **Overall**: Precision `%.4f` (%s), Recall `%.4f` (%s), F1 `%.4f` (%s), False-Merge Rate `%.4f` (%s), Survivor Accuracy `%.4f` (%s)\n\n",
		diff.Current.Overall.Precision, fmtDelta(diff.Current.Overall.Precision-diff.Baseline.Overall.Precision),
		diff.Current.Overall.Recall, fmtDelta(diff.Current.Overall.Recall-diff.Baseline.Overall.Recall),
		diff.Current.Overall.F1, fmtDelta(diff.Current.Overall.F1-diff.Baseline.Overall.F1),
		diff.Current.Overall.FalseMergeRate, fmtDelta(diff.Current.Overall.FalseMergeRate-diff.Baseline.Overall.FalseMergeRate),
		diff.Current.SurvivorAccuracy, fmtDelta(diff.Current.SurvivorAccuracy-diff.Baseline.SurvivorAccuracy),
	)

	b.WriteString("| Scope | Precision (Δ) | Recall (Δ) | F1 (Δ) | False-Merge Rate (Δ) | Survivor Acc (Δ) | Status |\n")
	b.WriteString("|---|---:|---:|---:|---:|---:|---|\n")
	for _, r := range diff.Rows {
		rowStatus := "OK"
		if r.Regressed {
			rowStatus = "REGRESSED"
		}
		fmt.Fprintf(&b, "| `%s` | %.4f (%s) | %.4f (%s) | %.4f (%s) | %.4f (%s) | %.4f (%s) | %s |\n",
			r.Scope,
			r.CurrPrecision, fmtDelta(r.DeltaPrecision),
			r.CurrRecall, fmtDelta(r.DeltaRecall),
			r.CurrF1, fmtDelta(r.DeltaF1),
			r.CurrFalseMerge, fmtDelta(r.DeltaFalseMerge),
			r.CurrSurvivorAccuracy, fmtDelta(r.DeltaSurvivorAccuracy),
			rowStatus,
		)
	}

	if len(diff.PolicyDiffs) > 0 {
		b.WriteString("\n### Policy Counts\n\n")
		b.WriteString("| Counter | Baseline | Current | Δ | Tol | Status |\n")
		b.WriteString("|---|---:|---:|---:|---:|---|\n")
		for _, pd := range diff.PolicyDiffs {
			pdStatus := "OK"
			if pd.Regressed {
				pdStatus = "REGRESSED"
			}
			fmt.Fprintf(&b, "| `%s` | %d | %d | %s | ±%d | %s |\n",
				pd.Name, pd.Baseline, pd.Current, fmtIntDelta(pd.Delta), pd.Tolerance, pdStatus)
		}
	}

	if diff.Semantic.Active {
		semStatus := "OK"
		if diff.Semantic.Regressed {
			semStatus = "REGRESSED"
		}
		b.WriteString("\n### Semantic Evaluation\n\n")
		b.WriteString("| Metric | Baseline | Current | Δ | Status |\n")
		b.WriteString("|---|---:|---:|---:|---|\n")
		fmt.Fprintf(&b, "| `candidate_precision` | %.4f | %.4f | %s | %s |\n",
			diff.Semantic.BasePrecision, diff.Semantic.CurrPrecision, fmtDelta(diff.Semantic.DeltaPrecision), semStatus)
		fmt.Fprintf(&b, "| `candidate_recall` | %.4f | %.4f | %s | %s |\n",
			diff.Semantic.BaseRecall, diff.Semantic.CurrRecall, fmtDelta(diff.Semantic.DeltaRecall), semStatus)
		fmt.Fprintf(&b, "| `veto_accuracy` | %.4f | %.4f | %s | %s |\n",
			diff.Semantic.BaseVetoAccuracy, diff.Semantic.CurrVetoAccuracy, fmtDelta(diff.Semantic.DeltaVetoAccuracy), semStatus)
		nonDemoteStatus := "OK"
		if diff.Semantic.CurrFalseDemotions > 0 {
			nonDemoteStatus = "REGRESSED"
		}
		fmt.Fprintf(&b, "| `false_demotions` (Rule 7) | %d | %d | %s | %s |\n",
			diff.Semantic.BaseFalseDemotions, diff.Semantic.CurrFalseDemotions, fmtIntDelta(diff.Semantic.DeltaFalseDemotions), nonDemoteStatus)
		fmt.Fprintf(&b, "\n- **Semantic runtime**: configured=%t, errors=%d, digested_semantic_candidates=%d, digested_vetoed=%d\n",
			diff.Current.Semantic.SimilarityConfigured, diff.Current.Semantic.SimilarityErrors,
			diff.Current.Semantic.DigestedSemanticCandidates, diff.Current.Semantic.DigestedVetoed)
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
	}

	if len(diff.SurvivorMismatches) > 0 {
		b.WriteString("\n### Survivor Mismatches\n\n")
		b.WriteString("| Posting Key | Expected Survivor | Actual Root | Category |\n")
		b.WriteString("|---|---|---|---|\n")
		for _, sm := range diff.SurvivorMismatches {
			fmt.Fprintf(&b, "| `%s` | `%s` | `%s` | `%s` |\n",
				sm.Key, sm.ExpectedSurvivor, sm.ActualRoot, sm.Category)
		}
	}

	if len(diff.Regressions) > 0 {
		b.WriteString("\n### Regressions\n\n")
		for _, msg := range diff.Regressions {
			fmt.Fprintf(&b, "- %s\n", msg)
		}
	}
	return b.String()
}
