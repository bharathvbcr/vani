package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/bharathvbcr/Vani/internal/eval/scorecard"
)

func writeSuite(t *testing.T, dir, suite string, p5, brier float64) {
	t.Helper()
	sc := scorecard.Scorecard{
		SuiteName: suite,
		Stages: []scorecard.StageResult{
			{
				Name: "calibration_relevance",
				Metrics: []scorecard.MetricResult{
					scorecard.NewFloorMetric("calibration_relevance", "base_precision_at_5", p5, 0.80, ""),
					scorecard.NewCeilingMetric("calibration_relevance", "role_fit_brier", brier, 0.20, ""),
				},
			},
		},
	}
	sc.Finalize()
	if _, err := scorecard.Export(sc, dir, ""); err != nil {
		t.Fatalf("Export(%s): %v", suite, err)
	}
}

func TestEvalDiffCLIPassesOnCleanAndFailsOnRegression(t *testing.T) {
	tmp := t.TempDir()
	baseDir := filepath.Join(tmp, "base")
	cleanHeadDir := filepath.Join(tmp, "head-clean")
	badHeadDir := filepath.Join(tmp, "head-bad")

	writeSuite(t, baseDir, "offline_eval", 1.00, 0.0984)
	writeSuite(t, cleanHeadDir, "offline_eval", 1.00, 0.0984)
	writeSuite(t, badHeadDir, "offline_eval", 0.85, 0.1800)

	var out, errBuf bytes.Buffer
	mdPath := filepath.Join(tmp, "summary.md")
	jsonPath := filepath.Join(tmp, "diff.json")
	rc := run([]string{"--base", baseDir, "--head", cleanHeadDir, "--base-ref", "base123", "--head-ref", "head456", "--md-out", mdPath, "--json-out", jsonPath}, &out, &errBuf)
	if rc != 0 {
		t.Fatalf("clean run exited %d (stderr=%s)", rc, errBuf.String())
	}
	mdBytes, err := os.ReadFile(mdPath)
	if err != nil {
		t.Fatalf("read summary.md: %v", err)
	}
	if !strings.Contains(string(mdBytes), "PASS") {
		t.Errorf("clean summary missing PASS:\n%s", mdBytes)
	}

	out.Reset()
	errBuf.Reset()
	badMD := filepath.Join(tmp, "bad-summary.md")
	rc = run([]string{"--base", baseDir, "--head", badHeadDir, "--base-ref", "base123", "--head-ref", "head456", "--md-out", badMD}, &out, &errBuf)
	if rc == 0 {
		t.Fatal("regressed head exited 0; want non-zero")
	}
	if !strings.Contains(errBuf.String(), "base_precision_at_5") || !strings.Contains(errBuf.String(), "role_fit_brier") {
		t.Errorf("stderr missing regressed metrics: %s", errBuf.String())
	}
	badMDBytes, err := os.ReadFile(badMD)
	if err != nil {
		t.Fatalf("read bad-summary.md: %v", err)
	}
	if !strings.Contains(string(badMDBytes), "**REGRESSED**") {
		t.Errorf("bad summary missing **REGRESSED**:\n%s", badMDBytes)
	}
}

func TestEvalDiffCLISingleCommitFallbackWhenBaseEmpty(t *testing.T) {
	tmp := t.TempDir()
	emptyBase := filepath.Join(tmp, "empty-base")
	if err := os.MkdirAll(emptyBase, 0o755); err != nil {
		t.Fatal(err)
	}
	headDir := filepath.Join(tmp, "head")
	writeSuite(t, headDir, "offline_eval", 1.00, 0.0984)

	var out, errBuf bytes.Buffer
	rc := run([]string{"--base", emptyBase, "--head", headDir, "--head-ref", "head999"}, &out, &errBuf)
	if rc != 0 {
		t.Fatalf("empty-base fallback exited %d (stderr=%s)", rc, errBuf.String())
	}
	if !strings.Contains(out.String(), "Base commit did not export scorecards") {
		t.Errorf("fallback output missing explanation note:\n%s", out.String())
	}
}
