package dedupeval

import (
	"fmt"
	"strings"
)

// RenderMarkdown formats a Scorecard into a concise Markdown summary suitable
// for stdout and $GITHUB_STEP_SUMMARY.
func RenderMarkdown(sc Scorecard) string {
	var b strings.Builder
	fmt.Fprintf(&b, "## Vani Deduplication Evaluation Scorecard (mode: `%s`, duration: `%dms`)\n\n", sc.Mode, sc.DurationMS)

	hasDiff := sc.BaselineDiff != nil
	if hasDiff {
		b.WriteString("| Stratum | Pairs | TP / FP / TN / FN | Precision | Recall | F1 | False Merge | Wrong-Way | Ann Err | ΔF1 | Status |\n")
		b.WriteString("| --- | ---: | :---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | :---: |\n")
	} else {
		b.WriteString("| Stratum | Pairs | TP / FP / TN / FN | Precision | Recall | F1 | False Merge | Wrong-Way | Ann Err | Status |\n")
		b.WriteString("| --- | ---: | :---: | ---: | ---: | ---: | ---: | ---: | ---: | :---: |\n")
	}

	for _, s := range sc.Strata {
		m := s.Metrics
		status := "PASS"
		if !s.Passed {
			status = "FAIL"
		}
		if hasDiff {
			d := sc.BaselineDiff.Strata[s.Stratum]
			fmt.Fprintf(&b, "| `%s` | %d | %d / %d / %d / %d | %.3f | %.3f | %.3f | %.3f | %d | %d | %+.3f | %s |\n",
				s.Stratum, m.Pairs, m.TP, m.FP, m.TN, m.FN,
				m.Precision, m.Recall, m.F1, m.FalseMergeRate,
				m.WrongWayFolds, m.AnnotationMismatches, d.F1, status)
		} else {
			fmt.Fprintf(&b, "| `%s` | %d | %d / %d / %d / %d | %.3f | %.3f | %.3f | %.3f | %d | %d | %s |\n",
				s.Stratum, m.Pairs, m.TP, m.FP, m.TN, m.FN,
				m.Precision, m.Recall, m.F1, m.FalseMergeRate,
				m.WrongWayFolds, m.AnnotationMismatches, status)
		}
	}

	o := sc.Overall
	overallStatus := "PASS"
	if !sc.Gate.Passed {
		overallStatus = "FAIL"
	}
	if hasDiff {
		d := sc.BaselineDiff.Overall
		fmt.Fprintf(&b, "| **Overall** | **%d** | **%d / %d / %d / %d** | **%.3f** | **%.3f** | **%.3f** | **%.3f** | **%d** | **%d** | **%+.3f** | **%s** |\n\n",
			o.Pairs, o.TP, o.FP, o.TN, o.FN,
			o.Precision, o.Recall, o.F1, o.FalseMergeRate,
			o.WrongWayFolds, o.AnnotationMismatches, d.F1, overallStatus)
	} else {
		fmt.Fprintf(&b, "| **Overall** | **%d** | **%d / %d / %d / %d** | **%.3f** | **%.3f** | **%.3f** | **%.3f** | **%d** | **%d** | **%s** |\n\n",
			o.Pairs, o.TP, o.FP, o.TN, o.FN,
			o.Precision, o.Recall, o.F1, o.FalseMergeRate,
			o.WrongWayFolds, o.AnnotationMismatches, overallStatus)
	}

	if hasDiff {
		d := sc.BaselineDiff.Overall
		fmt.Fprintf(&b, "**Baseline:** `%s` (ΔP: `%+.3f`, ΔR: `%+.3f`, ΔF1: `%+.3f`, ΔFalseMerge: `%+.3f`, ΔWrongWay: `%+d`, ΔAnnErr: `%+d`)\n\n",
			sc.BaselineDiff.BaselinePath, d.Precision, d.Recall, d.F1, d.FalseMergeRate, d.WrongWayFolds, d.AnnotationMismatches)
	}

	if sc.Gate.Passed {
		b.WriteString("**Gate:** PASS\n")
	} else {
		fmt.Fprintf(&b, "**Gate:** FAIL (%d failure(s))\n", len(sc.Gate.Failures))
		for _, f := range sc.Gate.Failures {
			fmt.Fprintf(&b, "- %s\n", f)
		}
	}

	var failedCases []CaseResult
	for _, c := range sc.Cases {
		if !c.Passed {
			failedCases = append(failedCases, c)
		}
	}
	if len(failedCases) > 0 {
		b.WriteString("\n### Failed Cases\n\n")
		for _, c := range failedCases {
			fmt.Fprintf(&b, "- `%s` (`%s`): %s\n", c.ID, c.Stratum, strings.Join(c.Failures, "; "))
		}
	}
	return b.String()
}
