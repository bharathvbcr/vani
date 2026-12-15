package eval

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestGateReportJSONMarkdownAndWriteFiles(t *testing.T) {
	blocked := true
	dr := DropRecall{
		Status:    RecallEstimated,
		Prefilter: 3,
		OutOfPool: 4,
		Missed:    &RecallShare{Cell: "all drops", Share: 0.08, Lo: 0.02, Hi: 0.16, Observed: 0.05},
		MissedYes: &RecallShare{Cell: "all drops", Share: 0.04, Lo: 0.01, Hi: 0.10, Observed: 0.02},
		Cells: []RecallCell{
			{Cell: CellKept, Pool: 10, Judged: 10, Known: true, Wanted: RecallRate{K: 8}, Yes: RecallRate{K: 6}},
			{Cell: "dropped:exclude:title", Pool: 5, Judged: 5, Known: true, Wanted: RecallRate{K: 1}, Yes: RecallRate{K: 1}, UpperBound: 0.65},
		},
		ByClass: []RecallShare{
			{Cell: "dropped:exclude:title", Share: 0.08, Observed: 0.05},
		},
	}

	lo, hi, _ := Wilson(28, 30)
	rep := GateReport{
		Mode:          GateModeDeterministic,
		GeneratedAt:   time.Date(2026, 11, 1, 12, 0, 0, 0, time.UTC),
		Backend:       "d1-3-ultra",
		ShadowBackend: "local-lappi-v2",
		Overall:       BuildGateRecallSummary(dr),
		Classes:       BuildGateClasses(dr),
		Closed: []StratumRow{
			{Source: "closed:dead", Count: Count{N: 2, Wanted: 1}},
			{Source: "closed:duplicate:shingle", Count: Count{N: 2, Wanted: 1}},
		},
		Slots: []GateSlotVerdict{
			{
				Slot:              "domain_fit",
				Labeled:           30,
				Answered:          30,
				Correct:           28,
				Coverage:          1.0,
				Accuracy:          28.0 / 30.0,
				AccuracyLo:        lo,
				AccuracyHi:        hi,
				Verdict:           "promotable",
				RegressionBlocked: &blocked,
			},
		},
		DropRecall: dr,
		Passed:     true,
	}

	dir := t.TempDir()
	jsonPath := filepath.Join(dir, "sub", "report.json")
	mdPath := filepath.Join(dir, "sub", "report.md")
	if err := rep.WriteFiles(jsonPath, mdPath); err != nil {
		t.Fatalf("WriteFiles: %v", err)
	}

	rawJSON, err := os.ReadFile(jsonPath)
	if err != nil {
		t.Fatalf("read json: %v", err)
	}
	var decoded GateReport
	if err := json.Unmarshal(rawJSON, &decoded); err != nil {
		t.Fatalf("unmarshal json: %v", err)
	}
	if decoded.Mode != GateModeDeterministic || !decoded.Passed || len(decoded.Classes) != 2 || len(decoded.Slots) != 1 {
		t.Fatalf("decoded report mismatch: %+v", decoded)
	}
	if decoded.Classes[0].Precision != 0.8 || decoded.Classes[1].Precision != 0.8 || decoded.Classes[1].FalseDropRate != 0.2 {
		t.Errorf("unexpected class precision/false-drop metrics: %+v", decoded.Classes)
	}

	rawMD, err := os.ReadFile(mdPath)
	if err != nil {
		t.Fatalf("read md: %v", err)
	}
	md := string(rawMD)
	for _, want := range []string{
		"Deterministic Triage Evaluation Gate (PASS)",
		"`domain_fit`",
		"`dropped:exclude:title`",
		"`closed:dead`",
		"`closed:duplicate:shingle`",
		"prefilter=`3`",
	} {
		if !strings.Contains(md, want) {
			t.Errorf("markdown missing %q:\n%s", want, md)
		}
	}
}
