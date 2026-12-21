package scorecard

import (
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

// ErrSchemaMismatch is returned when a loaded or compared scorecard has an
// unsupported or missing schema version.
var ErrSchemaMismatch = errors.New("scorecard schema version mismatch")

// MetricDiffStatus classifies a metric comparison between base and head.
type MetricDiffStatus string

const (
	StatusOK        MetricDiffStatus = "OK"
	StatusImproved  MetricDiffStatus = "IMPROVED"
	StatusRegressed MetricDiffStatus = "REGRESSED"
	StatusNew       MetricDiffStatus = "NEW"
	StatusRemoved   MetricDiffStatus = "REMOVED"
)

// DiffTolerances configures maximum allowed metric degradation between base and head.
type DiffTolerances struct {
	DefaultTolerance float64
	MetricTolerances map[string]float64
}

// DefaultDiffTolerances returns conservative default regression tolerances.
func DefaultDiffTolerances() DiffTolerances {
	return DiffTolerances{
		DefaultTolerance: 0.005,
	}
}

func (t DiffTolerances) toleranceFor(m MetricResult) float64 {
	if t.MetricTolerances != nil {
		if v, ok := t.MetricTolerances[m.Stage+"."+m.Name]; ok {
			return v
		}
		if v, ok := t.MetricTolerances[m.Name]; ok {
			return v
		}
	}
	// Exact invariants have zero tolerance:
	// - ceiling <= 0 (e.g. expired_count, stale_board_leak_count, false_merge_rate)
	// - floor >= 1.0 (e.g. drop_recall, rule7_unsure_preservation, rank_context_parity_rate)
	if m.Op == OpAtMost && m.Threshold <= 0 {
		return 0
	}
	if m.Op == OpAtLeast && m.Threshold >= 1.0 {
		return 0
	}
	if t.DefaultTolerance < 0 {
		return 0
	}
	return t.DefaultTolerance
}

// MetricDiffRow represents one compared metric between base and head.
type MetricDiffRow struct {
	Suite      string           `json:"suite"`
	Stage      string           `json:"stage"`
	Name       string           `json:"name"`
	Op         MetricOp         `json:"op"`
	HasBase    bool             `json:"has_base"`
	BaseValue  float64          `json:"base_value,omitempty"`
	HasHead    bool             `json:"has_head"`
	HeadValue  float64          `json:"head_value,omitempty"`
	Delta      float64          `json:"delta"`
	Tolerance  float64          `json:"tolerance"`
	Status     MetricDiffStatus `json:"status"`
	HeadPassed bool             `json:"head_passed"`
	Reason     string           `json:"reason,omitempty"`
}

// SuiteDiff summarizes the comparison for one scorecard suite.
type SuiteDiff struct {
	SuiteName   string          `json:"suite_name"`
	Passed      bool            `json:"passed"`
	Rows        []MetricDiffRow `json:"rows"`
	Regressions []string        `json:"regressions,omitempty"`
}

// DiffReport aggregates suite comparisons across one or more scorecards.
type DiffReport struct {
	SchemaVersion int         `json:"schema_version"`
	Passed        bool        `json:"passed"`
	Suites        []SuiteDiff `json:"suites"`
	Regressions   []string    `json:"regressions,omitempty"`
}

// ValidateScorecard checks that sc has a supported schema version and suite name.
func ValidateScorecard(sc Scorecard) error {
	if sc.SchemaVersion != ScorecardSchemaVersion {
		return fmt.Errorf("%w: got %d, want %d (suite %q)", ErrSchemaMismatch, sc.SchemaVersion, ScorecardSchemaVersion, sc.SuiteName)
	}
	if strings.TrimSpace(sc.SuiteName) == "" {
		return fmt.Errorf("%w: empty suite_name", ErrSchemaMismatch)
	}
	return nil
}

// LoadFile loads and validates a single JSON scorecard file.
func LoadFile(path string) (Scorecard, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return Scorecard{}, fmt.Errorf("read scorecard %s: %w", path, err)
	}
	var sc Scorecard
	if err := json.Unmarshal(raw, &sc); err != nil {
		return Scorecard{}, fmt.Errorf("parse scorecard %s: %w", path, err)
	}
	if err := ValidateScorecard(sc); err != nil {
		return Scorecard{}, fmt.Errorf("validate scorecard %s: %w", path, err)
	}
	return sc, nil
}

// LoadPath loads either a single .json file or all .json files in a directory.
func LoadPath(path string) (map[string]Scorecard, error) {
	info, err := os.Stat(path)
	if err != nil {
		return nil, fmt.Errorf("stat %s: %w", path, err)
	}
	out := map[string]Scorecard{}
	if !info.IsDir() {
		sc, err := LoadFile(path)
		if err != nil {
			return nil, err
		}
		out[sc.SuiteName] = sc
		return out, nil
	}
	entries, err := os.ReadDir(path)
	if err != nil {
		return nil, fmt.Errorf("readdir %s: %w", path, err)
	}
	for _, e := range entries {
		if e.IsDir() || !strings.EqualFold(filepath.Ext(e.Name()), ".json") {
			continue
		}
		full := filepath.Join(path, e.Name())
		sc, err := LoadFile(full)
		if err != nil {
			return nil, err
		}
		out[sc.SuiteName] = sc
	}
	return out, nil
}

type metricKey struct {
	stage string
	name  string
}

// CompareScorecards compares a base and head scorecard for one suite.
func CompareScorecards(base, head Scorecard, tol DiffTolerances) (SuiteDiff, error) {
	if err := ValidateScorecard(base); err != nil {
		return SuiteDiff{}, fmt.Errorf("base scorecard: %w", err)
	}
	if err := ValidateScorecard(head); err != nil {
		return SuiteDiff{}, fmt.Errorf("head scorecard: %w", err)
	}

	sd := SuiteDiff{
		SuiteName: head.SuiteName,
		Passed:    true,
	}

	if head.Wire.ExternalRequests != 0 {
		sd.Passed = false
		sd.Regressions = append(sd.Regressions, fmt.Sprintf("%s: Wire.ExternalRequests = %d, want 0", head.SuiteName, head.Wire.ExternalRequests))
	}

	baseIdx := map[metricKey]MetricResult{}
	var baseOrder []metricKey
	for _, st := range base.Stages {
		for _, m := range st.Metrics {
			k := metricKey{stage: st.Name, name: m.Name}
			baseIdx[k] = m
			baseOrder = append(baseOrder, k)
		}
	}

	seenInHead := map[metricKey]bool{}
	const eps = 1e-9

	for _, st := range head.Stages {
		for _, hm := range st.Metrics {
			k := metricKey{stage: st.Name, name: hm.Name}
			seenInHead[k] = true
			mtol := tol.toleranceFor(hm)

			bm, inBase := baseIdx[k]
			if !inBase {
				row := MetricDiffRow{
					Suite:      head.SuiteName,
					Stage:      st.Name,
					Name:       hm.Name,
					Op:         hm.Op,
					HasBase:    false,
					HasHead:    true,
					HeadValue:  hm.Value,
					Tolerance:  mtol,
					Status:     StatusNew,
					HeadPassed: hm.Passed,
				}
				if !hm.Passed {
					row.Status = StatusRegressed
					row.Reason = fmt.Sprintf("new metric failed static gate (got %.4f, want %s %.4f)", hm.Value, hm.Op, hm.Threshold)
					sd.Passed = false
					sd.Regressions = append(sd.Regressions, fmt.Sprintf("%s.%s.%s: %s", head.SuiteName, st.Name, hm.Name, row.Reason))
				}
				sd.Rows = append(sd.Rows, row)
				continue
			}

			delta := hm.Value - bm.Value
			var degradation float64
			switch hm.Op {
			case OpAtMost:
				// Lower is better: head > base is a degradation.
				degradation = hm.Value - bm.Value
			default:
				// Higher is better: head < base is a degradation.
				degradation = bm.Value - hm.Value
			}

			row := MetricDiffRow{
				Suite:      head.SuiteName,
				Stage:      st.Name,
				Name:       hm.Name,
				Op:         hm.Op,
				HasBase:    true,
				BaseValue:  bm.Value,
				HasHead:    true,
				HeadValue:  hm.Value,
				Delta:      delta,
				Tolerance:  mtol,
				Status:     StatusOK,
				HeadPassed: hm.Passed,
			}

			if !hm.Passed {
				row.Status = StatusRegressed
				row.Reason = fmt.Sprintf("failed static gate (got %.4f, want %s %.4f; base %.4f, delta %+.4f)",
					hm.Value, hm.Op, hm.Threshold, bm.Value, delta)
				sd.Passed = false
				sd.Regressions = append(sd.Regressions, fmt.Sprintf("%s.%s.%s: %s", head.SuiteName, st.Name, hm.Name, row.Reason))
			} else if degradation > mtol+eps {
				row.Status = StatusRegressed
				row.Reason = fmt.Sprintf("regressed from %.4f to %.4f (delta %+.4f, allowed degradation <= %.4f)",
					bm.Value, hm.Value, delta, mtol)
				sd.Passed = false
				sd.Regressions = append(sd.Regressions, fmt.Sprintf("%s.%s.%s: %s", head.SuiteName, st.Name, hm.Name, row.Reason))
			} else if degradation < -eps {
				row.Status = StatusImproved
			}

			sd.Rows = append(sd.Rows, row)
		}
	}

	// Surface metrics present in base but absent in head without crashing.
	for _, k := range baseOrder {
		if seenInHead[k] {
			continue
		}
		bm := baseIdx[k]
		sd.Rows = append(sd.Rows, MetricDiffRow{
			Suite:      head.SuiteName,
			Stage:      k.stage,
			Name:       k.name,
			Op:         bm.Op,
			HasBase:    true,
			BaseValue:  bm.Value,
			HasHead:    false,
			Status:     StatusRemoved,
			HeadPassed: true,
		})
	}

	return sd, nil
}

// CompareBundles compares base and head scorecard maps keyed by suite name.
func CompareBundles(base, head map[string]Scorecard, tol DiffTolerances) (DiffReport, error) {
	rep := DiffReport{
		SchemaVersion: ScorecardSchemaVersion,
		Passed:        true,
	}

	suiteNames := make([]string, 0, len(head))
	for name := range head {
		suiteNames = append(suiteNames, name)
	}
	slices.Sort(suiteNames)

	for _, name := range suiteNames {
		hsc := head[name]
		if err := ValidateScorecard(hsc); err != nil {
			return DiffReport{}, fmt.Errorf("head suite %q: %w", name, err)
		}
		bsc, inBase := base[name]
		if !inBase {
			// Entire suite is new relative to base: mark every metric NEW.
			emptyBase := Scorecard{
				SchemaVersion: ScorecardSchemaVersion,
				SuiteName:     hsc.SuiteName,
			}
			sd, err := CompareScorecards(emptyBase, hsc, tol)
			if err != nil {
				return DiffReport{}, err
			}
			if !sd.Passed {
				rep.Passed = false
				rep.Regressions = append(rep.Regressions, sd.Regressions...)
			}
			rep.Suites = append(rep.Suites, sd)
			continue
		}

		sd, err := CompareScorecards(bsc, hsc, tol)
		if err != nil {
			return DiffReport{}, err
		}
		if !sd.Passed {
			rep.Passed = false
			rep.Regressions = append(rep.Regressions, sd.Regressions...)
		}
		rep.Suites = append(rep.Suites, sd)
	}

	return rep, nil
}

// JSON renders DiffReport as indented JSON.
func (r DiffReport) JSON() ([]byte, error) {
	b, err := json.MarshalIndent(r, "", "  ")
	if err != nil {
		return nil, err
	}
	return append(b, '\n'), nil
}

func fmtSignedDelta(d float64) string {
	if math.Abs(d) < 1e-9 {
		return "0.0000"
	}
	return fmt.Sprintf("%+.4f", d)
}

// Markdown renders DiffReport as a unified Markdown diff table suitable for
// $GITHUB_STEP_SUMMARY.
func (r DiffReport) Markdown(baseRef, headRef string) string {
	var b strings.Builder
	status := "PASS"
	if !r.Passed {
		status = "FAIL"
	}
	fmt.Fprintf(&b, "## Vani Offline Eval Scorecard Diff (%s)\n\n", status)
	if baseRef != "" || headRef != "" {
		fmt.Fprintf(&b, "- **Base**: `%s` → **Head**: `%s`\n", baseRef, headRef)
	}

	var total, improved, regressed, added, removed int
	for _, s := range r.Suites {
		for _, row := range s.Rows {
			total++
			switch row.Status {
			case StatusImproved:
				improved++
			case StatusRegressed:
				regressed++
			case StatusNew:
				added++
			case StatusRemoved:
				removed++
			}
		}
	}
	fmt.Fprintf(&b, "- **Metrics**: %d total (%d improved, %d regressed, %d new, %d removed)\n\n",
		total, improved, regressed, added, removed)

	if len(r.Regressions) > 0 {
		b.WriteString("### Regressions\n\n")
		for _, msg := range r.Regressions {
			fmt.Fprintf(&b, "- %s\n", msg)
		}
		b.WriteByte('\n')
	}

	b.WriteString("| Suite | Stage | Metric | Base | Head | Delta | Tolerance | Status |\n")
	b.WriteString("|---|---|---|---:|---:|---:|---:|---|\n")
	for _, s := range r.Suites {
		for _, row := range s.Rows {
			baseStr := "—"
			if row.HasBase {
				baseStr = fmt.Sprintf("%.4f", row.BaseValue)
			}
			headStr := "—"
			if row.HasHead {
				headStr = fmt.Sprintf("%.4f", row.HeadValue)
			}
			deltaStr := "—"
			if row.HasBase && row.HasHead {
				deltaStr = fmtSignedDelta(row.Delta)
			}
			tolStr := "—"
			if row.HasHead {
				tolStr = fmt.Sprintf("<= %.4f", row.Tolerance)
			}
			statusLabel := string(row.Status)
			if row.Status == StatusRegressed {
				statusLabel = "**REGRESSED**"
			}
			fmt.Fprintf(&b, "| `%s` | `%s` | `%s` | %s | %s | %s | %s | %s |\n",
				row.Suite, row.Stage, row.Name, baseStr, headStr, deltaStr, tolStr, statusLabel)
		}
	}

	return b.String()
}

// RenderSingleCommitMarkdown renders one or more scorecards when no base
// scorecard is available (e.g. main pushes, nightly runs, or base commits
// predating scorecard export hooks).
func RenderSingleCommitMarkdown(head map[string]Scorecard, headRef, note string) string {
	var b strings.Builder
	allPassed := true
	suiteNames := make([]string, 0, len(head))
	for name, sc := range head {
		suiteNames = append(suiteNames, name)
		if !sc.Passed || sc.Wire.ExternalRequests != 0 {
			allPassed = false
		}
	}
	slices.Sort(suiteNames)

	status := "PASS"
	if !allPassed {
		status = "FAIL"
	}
	fmt.Fprintf(&b, "## Vani Offline Eval Scorecards (%s)\n\n", status)
	if headRef != "" {
		fmt.Fprintf(&b, "- **Commit**: `%s`\n", headRef)
	}
	if note != "" {
		fmt.Fprintf(&b, "- **Note**: %s\n", note)
	}
	b.WriteByte('\n')

	b.WriteString("| Suite | Stage | Metric | Value | Threshold | Margin | Status |\n")
	b.WriteString("|---|---|---|---:|---:|---:|---|\n")
	for _, name := range suiteNames {
		sc := head[name]
		for _, st := range sc.Stages {
			for _, m := range st.Metrics {
				stLabel := "PASS"
				if !m.Passed {
					stLabel = "**FAIL**"
				}
				fmt.Fprintf(&b, "| `%s` | `%s` | `%s` | %.4f | %s %.4f | %+.4f | %s |\n",
					sc.SuiteName, st.Name, m.Name, m.Value, m.Op, m.Threshold, m.Delta, stLabel)
			}
		}
	}
	return b.String()
}
