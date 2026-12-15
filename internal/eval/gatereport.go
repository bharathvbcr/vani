package eval

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// GateMode identifies whether a GateReport was produced by the offline
// deterministic PR gate or the live-model CI workflow.
const (
	GateModeDeterministic = "deterministic"
	GateModeLive          = "live"
)

// GateClassMetric summarizes precision and false-drop recall for a single
// audit cell (kept or dropped:*).
type GateClassMetric struct {
	Class               string  `json:"class"`
	Pool                int     `json:"pool"`
	Judged              int     `json:"judged"`
	Wanted              int     `json:"wanted"`
	Yes                 int     `json:"yes"`
	NotWanted           int     `json:"not_wanted"`
	Precision           float64 `json:"precision"`
	FalseDropRate       float64 `json:"false_drop_rate"`
	UpperBound95        float64 `json:"upper_bound_95,omitempty"`
	MissedShareObserved float64 `json:"missed_share_observed,omitempty"`
	MissedShareMedian   float64 `json:"missed_share_median,omitempty"`
}

// GateRecallSummary captures overall drop recall and excluded strata counts.
type GateRecallSummary struct {
	Status               string  `json:"status"`
	WantedRecallObserved float64 `json:"wanted_recall_observed"`
	WantedRecallMedian   float64 `json:"wanted_recall_median"`
	WantedRecallLo       float64 `json:"wanted_recall_lo"`
	WantedRecallHi       float64 `json:"wanted_recall_hi"`
	YesRecallObserved    float64 `json:"yes_recall_observed"`
	YesRecallMedian      float64 `json:"yes_recall_median"`
	PrefilterCount       int     `json:"prefilter_count"`
	ClosedOutOfPool      int     `json:"closed_out_of_pool"`
}

// GateSlotVerdict captures accuracy, coverage, statistical bounds, and
// promotion/pass verdict for one triage slot.
type GateSlotVerdict struct {
	Slot              string  `json:"slot"`
	Labeled           int     `json:"labeled"`
	Answered          int     `json:"answered"`
	Correct           int     `json:"correct"`
	Coverage          float64 `json:"coverage"`
	Accuracy          float64 `json:"accuracy"`
	AccuracyLo        float64 `json:"accuracy_lo"`
	AccuracyHi        float64 `json:"accuracy_hi"`
	BaselineAccuracy  float64 `json:"baseline_accuracy,omitempty"`
	AccuracyDelta     float64 `json:"accuracy_delta,omitempty"`
	Verdict           string  `json:"verdict"`
	RegressionBlocked *bool   `json:"regression_blocked,omitempty"`
}

// GateReport is the structured CI evaluation report written as both JSON
// (artifact) and Markdown (GitHub Actions job summary).
type GateReport struct {
	Mode          string            `json:"mode"`
	GeneratedAt   time.Time         `json:"generated_at"`
	Backend       string            `json:"backend"`
	ShadowBackend string            `json:"shadow_backend,omitempty"`
	SpendUSD      float64           `json:"spend_usd,omitempty"`
	BudgetUSD     float64           `json:"budget_usd,omitempty"`
	Overall       GateRecallSummary `json:"overall"`
	Classes       []GateClassMetric `json:"classes"`
	Closed        []StratumRow      `json:"closed,omitempty"`
	Slots         []GateSlotVerdict `json:"slots"`
	DropRecall    DropRecall        `json:"drop_recall"`
	Passed        bool              `json:"passed"`
	Failures      []string          `json:"failures,omitempty"`
}

// BuildGateClasses derives per-class precision and false-drop metrics from dr.
func BuildGateClasses(dr DropRecall) []GateClassMetric {
	byClass := make(map[string]RecallShare, len(dr.ByClass))
	for _, s := range dr.ByClass {
		byClass[s.Cell] = s
	}
	out := make([]GateClassMetric, 0, len(dr.Cells))
	for _, c := range dr.Cells {
		notWanted := c.Judged - c.Wanted.K
		m := GateClassMetric{
			Class:     c.Cell,
			Pool:      c.Pool,
			Judged:    c.Judged,
			Wanted:    c.Wanted.K,
			Yes:       c.Yes.K,
			NotWanted: notWanted,
		}
		if c.Judged > 0 {
			if c.Cell == CellKept {
				m.Precision = float64(c.Wanted.K) / float64(c.Judged)
			} else {
				m.Precision = float64(notWanted) / float64(c.Judged)
				m.FalseDropRate = float64(c.Wanted.K) / float64(c.Judged)
			}
		}
		if strings.HasPrefix(c.Cell, DroppedPrefix) {
			m.UpperBound95 = c.UpperBound
			if sh, ok := byClass[c.Cell]; ok {
				m.MissedShareObserved = sh.Observed
				m.MissedShareMedian = sh.Share
			}
		}
		out = append(out, m)
	}
	return out
}

// BuildGateRecallSummary summarizes overall drop recall from dr.
func BuildGateRecallSummary(dr DropRecall) GateRecallSummary {
	s := GateRecallSummary{
		Status:          dr.Status,
		PrefilterCount:  dr.Prefilter,
		ClosedOutOfPool: dr.OutOfPool,
	}
	if dr.Missed != nil {
		s.WantedRecallObserved = 1 - dr.Missed.Observed
		s.WantedRecallMedian = 1 - dr.Missed.Share
		s.WantedRecallLo = 1 - dr.Missed.Hi
		s.WantedRecallHi = 1 - dr.Missed.Lo
	}
	if dr.MissedYes != nil {
		s.YesRecallObserved = 1 - dr.MissedYes.Observed
		s.YesRecallMedian = 1 - dr.MissedYes.Share
	}
	return s
}

// JSON encodes r as deterministic indented JSON with a trailing newline.
func (r GateReport) JSON() ([]byte, error) {
	b, err := json.MarshalIndent(r, "", "  ")
	if err != nil {
		return nil, fmt.Errorf("eval: encode gate report: %w", err)
	}
	return append(b, '\n'), nil
}

// Markdown renders r as GitHub-flavored Markdown suitable for GITHUB_STEP_SUMMARY.
func (r GateReport) Markdown() string {
	var b strings.Builder
	title := "Deterministic Triage Evaluation Gate"
	if r.Mode == GateModeLive {
		title = "Live-Model Triage Evaluation Report"
	}
	status := "PASS"
	if !r.Passed {
		status = "FAIL"
	}
	fmt.Fprintf(&b, "## %s (%s)\n\n", title, status)
	fmt.Fprintf(&b, "- **Mode:** `%s`\n", r.Mode)
	fmt.Fprintf(&b, "- **Backend:** `%s`", r.Backend)
	if r.ShadowBackend != "" {
		fmt.Fprintf(&b, " (shadow: `%s`)", r.ShadowBackend)
	}
	b.WriteString("\n")
	if r.BudgetUSD > 0 {
		fmt.Fprintf(&b, "- **Spend / Budget:** `$%.4f` / `$%.2f`\n", r.SpendUSD, r.BudgetUSD)
	}
	if r.Overall.Status == RecallEstimated {
		fmt.Fprintf(&b, "- **Wanted Recall:** observed `%.1f%%`, median `%.1f%%` (95%% CI `%.1f%%`–`%.1f%%`)\n",
			100*r.Overall.WantedRecallObserved, 100*r.Overall.WantedRecallMedian,
			100*r.Overall.WantedRecallLo, 100*r.Overall.WantedRecallHi)
		fmt.Fprintf(&b, "- **Yes-Only Recall:** observed `%.1f%%`, median `%.1f%%`\n",
			100*r.Overall.YesRecallObserved, 100*r.Overall.YesRecallMedian)
	} else if r.Overall.Status != "" {
		fmt.Fprintf(&b, "- **Drop Recall Status:** `%s`\n", r.Overall.Status)
	}
	if r.Overall.PrefilterCount > 0 || r.Overall.ClosedOutOfPool > 0 {
		fmt.Fprintf(&b, "- **Excluded Strata:** prefilter=`%d`, closed/out-of-pool=`%d`\n",
			r.Overall.PrefilterCount, r.Overall.ClosedOutOfPool)
	}

	if len(r.Failures) > 0 {
		b.WriteString("\n### Failures\n\n")
		for _, f := range r.Failures {
			fmt.Fprintf(&b, "- %s\n", f)
		}
	}

	if len(r.Slots) > 0 {
		b.WriteString("\n### Per-Slot Verdicts\n\n")
		if r.Mode == GateModeLive {
			b.WriteString("| Slot | Labeled | Answered | Correct | Accuracy (95% Wilson CI) | Baseline | Delta | Verdict |\n")
			b.WriteString("|---|---:|---:|---:|---|---:|---:|---|\n")
			for _, s := range r.Slots {
				fmt.Fprintf(&b, "| `%s` | %d | %d | %d | %.1f%% (%.1f–%.1f%%) | %.1f%% | %+.1f%% | %s |\n",
					s.Slot, s.Labeled, s.Answered, s.Correct,
					100*s.Accuracy, 100*s.AccuracyLo, 100*s.AccuracyHi,
					100*s.BaselineAccuracy, 100*s.AccuracyDelta, s.Verdict)
			}
		} else {
			b.WriteString("| Slot | Labeled | Answered | Correct | Accuracy (95% Wilson CI) | Verdict | Planted Regression Blocked |\n")
			b.WriteString("|---|---:|---:|---:|---|---|---|\n")
			for _, s := range r.Slots {
				blocked := "n/a"
				if s.RegressionBlocked != nil {
					if *s.RegressionBlocked {
						blocked = "yes"
					} else {
						blocked = "no"
					}
				}
				fmt.Fprintf(&b, "| `%s` | %d | %d | %d | %.1f%% (%.1f–%.1f%%) | %s | %s |\n",
					s.Slot, s.Labeled, s.Answered, s.Correct,
					100*s.Accuracy, 100*s.AccuracyLo, 100*s.AccuracyHi,
					s.Verdict, blocked)
			}
		}
	}

	if len(r.Classes) > 0 {
		b.WriteString("\n### Per-Class Precision & Drop Recall\n\n")
		b.WriteString("| Class | Pool | Judged | Wanted | Yes | Precision | False-Drop Rate | 95% Upper Bound |\n")
		b.WriteString("|---|---:|---:|---:|---:|---:|---:|---:|\n")
		for _, c := range r.Classes {
			ub := "—"
			if strings.HasPrefix(c.Class, DroppedPrefix) {
				ub = fmt.Sprintf("%.1f%%", 100*c.UpperBound95)
			}
			fmt.Fprintf(&b, "| `%s` | %d | %d | %d | %d | %.1f%% | %.1f%% | %s |\n",
				c.Class, c.Pool, c.Judged, c.Wanted, c.Yes,
				100*c.Precision, 100*c.FalseDropRate, ub)
		}
	}

	if len(r.Closed) > 0 {
		b.WriteString("\n### Closed Strata\n\n")
		b.WriteString("| Stratum | Judged | Wanted |\n")
		b.WriteString("|---|---:|---:|\n")
		for _, c := range r.Closed {
			fmt.Fprintf(&b, "| `%s` | %d | %d |\n", c.Source, c.N, c.Wanted)
		}
	}

	return b.String()
}

// WriteFiles writes the JSON and/or Markdown report files, creating parent
// directories as needed. An empty path skips writing that format.
func (r GateReport) WriteFiles(jsonPath, mdPath string) error {
	if jsonPath != "" {
		raw, err := r.JSON()
		if err != nil {
			return err
		}
		if err := os.MkdirAll(filepath.Dir(jsonPath), 0o755); err != nil {
			return fmt.Errorf("eval: mkdir report json dir: %w", err)
		}
		if err := os.WriteFile(jsonPath, raw, 0o644); err != nil {
			return fmt.Errorf("eval: write report json: %w", err)
		}
	}
	if mdPath != "" {
		if err := os.MkdirAll(filepath.Dir(mdPath), 0o755); err != nil {
			return fmt.Errorf("eval: mkdir report md dir: %w", err)
		}
		if err := os.WriteFile(mdPath, []byte(r.Markdown()), 0o644); err != nil {
			return fmt.Errorf("eval: write report md: %w", err)
		}
	}
	return nil
}
