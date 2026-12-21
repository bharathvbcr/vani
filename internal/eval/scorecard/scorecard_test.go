package scorecard_test

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/bharathvbcr/Vani/internal/eval/scorecard"
)

func sampleScorecard(suite string, p5, brier, leaks float64) scorecard.Scorecard {
	sc := scorecard.Scorecard{
		SuiteName: suite,
		Wire: scorecard.WireStats{
			ListenAddr:         "127.0.0.1:41234",
			DoerRequests:       12,
			OpenRouterRequests: 8,
			ManviLLMRequests:   4,
			ExternalRequests:   0,
		},
		Stages: []scorecard.StageResult{
			{
				Name: "calibration_relevance",
				Metrics: []scorecard.MetricResult{
					scorecard.NewFloorMetric("calibration_relevance", "base_precision_at_5", p5, 0.80, ""),
					scorecard.NewCeilingMetric("calibration_relevance", "role_fit_brier", brier, 0.20, ""),
				},
			},
			{
				Name: "digest_assembly",
				Metrics: []scorecard.MetricResult{
					scorecard.NewCeilingMetric("digest_assembly", "stale_board_leak_count", leaks, 0.0, ""),
				},
			},
		},
	}
	sc.Finalize()
	return sc
}

func TestExportFromEnvNoOpWhenUnset(t *testing.T) {
	t.Setenv(scorecard.EnvJSONOut, "")
	t.Setenv(scorecard.EnvMarkdownOut, "")

	sc := sampleScorecard("offline_eval", 1.0, 0.0984, 0)
	res, err := scorecard.ExportFromEnv(sc)
	if err != nil {
		t.Fatalf("ExportFromEnv unset err = %v, want nil", err)
	}
	if res.JSONPath != "" || res.MarkdownPath != "" {
		t.Fatalf("ExportFromEnv unset wrote %+v, want empty paths", res)
	}
}

func TestExportToExplicitFilesAndDirectory(t *testing.T) {
	dir := t.TempDir()
	sc := sampleScorecard("vani-offline-eval-golden-v1", 1.0, 0.0984, 0)

	// Explicit file paths.
	jsonFile := filepath.Join(dir, "nested", "out.json")
	mdFile := filepath.Join(dir, "nested", "out.md")
	t.Setenv(scorecard.EnvJSONOut, jsonFile)
	t.Setenv(scorecard.EnvMarkdownOut, mdFile)

	res, err := scorecard.ExportFromEnv(sc)
	if err != nil {
		t.Fatalf("ExportFromEnv explicit files: %v", err)
	}
	if res.JSONPath != jsonFile || res.MarkdownPath != mdFile {
		t.Fatalf("ExportFromEnv paths = %+v, want (%s, %s)", res, jsonFile, mdFile)
	}
	loaded, err := scorecard.LoadFile(jsonFile)
	if err != nil {
		t.Fatalf("LoadFile(%s): %v", jsonFile, err)
	}
	if loaded.SuiteName != sc.SuiteName || loaded.TotalMetrics != 3 {
		t.Fatalf("loaded scorecard = %+v, want suite %s with 3 metrics", loaded, sc.SuiteName)
	}
	mdBytes, err := os.ReadFile(mdFile)
	if err != nil {
		t.Fatalf("ReadFile(%s): %v", mdFile, err)
	}
	if !strings.Contains(string(mdBytes), "base_precision_at_5") {
		t.Errorf("exported Markdown missing metric name:\n%s", mdBytes)
	}

	// Directory mode writes <dir>/<suite>.json and <dir>/<suite>.md.
	outDir := filepath.Join(dir, "bundle")
	res2, err := scorecard.Export(sc, outDir, outDir)
	if err != nil {
		t.Fatalf("Export directory mode: %v", err)
	}
	wantJSON := filepath.Join(outDir, "vani-offline-eval-golden-v1.json")
	wantMD := filepath.Join(outDir, "vani-offline-eval-golden-v1.md")
	if res2.JSONPath != wantJSON || res2.MarkdownPath != wantMD {
		t.Fatalf("Export dir paths = %+v, want (%s, %s)", res2, wantJSON, wantMD)
	}
	bundle, err := scorecard.LoadPath(outDir)
	if err != nil {
		t.Fatalf("LoadPath(%s): %v", outDir, err)
	}
	if len(bundle) != 1 {
		t.Fatalf("LoadPath len = %d, want 1", len(bundle))
	}
}

func TestCompareScorecardsPassesOnIdenticalOrImproved(t *testing.T) {
	base := sampleScorecard("offline_eval", 0.90, 0.10, 0)
	head := sampleScorecard("offline_eval", 0.95, 0.08, 0)

	diff, err := scorecard.CompareScorecards(base, head, scorecard.DefaultDiffTolerances())
	if err != nil {
		t.Fatalf("CompareScorecards: %v", err)
	}
	if !diff.Passed {
		t.Fatalf("expected improved head to pass, got regressions: %v", diff.Regressions)
	}
	foundImproved := 0
	for _, r := range diff.Rows {
		if r.Status == scorecard.StatusImproved {
			foundImproved++
		}
	}
	if foundImproved != 2 {
		t.Fatalf("expected 2 IMPROVED rows (p5 and brier), got %d: %+v", foundImproved, diff.Rows)
	}
}

func TestCompareScorecardsFailsOnSilentRegressionWithinStaticFloors(t *testing.T) {
	// Both base and head pass static floors (p5 >= 0.80, brier <= 0.20),
	// yet head dropped precision by 15 points and nearly doubled Brier error.
	base := sampleScorecard("offline_eval", 1.00, 0.0984, 0)
	head := sampleScorecard("offline_eval", 0.85, 0.1850, 0)
	if !head.Passed {
		t.Fatalf("precondition failed: head should still pass static floors")
	}

	diff, err := scorecard.CompareScorecards(base, head, scorecard.DefaultDiffTolerances())
	if err != nil {
		t.Fatalf("CompareScorecards: %v", err)
	}
	if diff.Passed {
		t.Fatal("CompareScorecards passed on silent precision drop and Brier regression; want FAIL")
	}
	if len(diff.Regressions) < 2 {
		t.Fatalf("expected at least 2 regressions, got %v", diff.Regressions)
	}

	rep, err := scorecard.CompareBundles(
		map[string]scorecard.Scorecard{base.SuiteName: base},
		map[string]scorecard.Scorecard{head.SuiteName: head},
		scorecard.DefaultDiffTolerances(),
	)
	if err != nil {
		t.Fatalf("CompareBundles: %v", err)
	}
	if rep.Passed {
		t.Fatal("CompareBundles passed on regressed head; want FAIL")
	}
	md := rep.Markdown("abc1234", "def5678")
	for _, want := range []string{"FAIL", "REGRESSED", "base_precision_at_5", "role_fit_brier", "abc1234", "def5678"} {
		if !strings.Contains(md, want) {
			t.Errorf("diff Markdown missing %q:\n%s", want, md)
		}
	}
}

func TestCompareScorecardsHandlesNewAndRemovedMetricsGracefully(t *testing.T) {
	base := sampleScorecard("offline_eval", 1.00, 0.0984, 0)
	head := sampleScorecard("offline_eval", 1.00, 0.0984, 0)
	head.Stages[0].Metrics = append(head.Stages[0].Metrics,
		scorecard.NewFloorMetric("calibration_relevance", "new_metric_ndcg_5", 0.92, 0.80, "added in PR"),
	)
	// Remove one metric from stage 1 to verify REMOVED handling.
	head.Stages[1].Metrics = nil
	head.Finalize()

	diff, err := scorecard.CompareScorecards(base, head, scorecard.DefaultDiffTolerances())
	if err != nil {
		t.Fatalf("CompareScorecards with NEW/REMOVED metric returned error: %v", err)
	}
	if !diff.Passed {
		t.Fatalf("CompareScorecards with passing NEW metric failed: %v", diff.Regressions)
	}
	foundNew, foundRemoved := false, false
	for _, r := range diff.Rows {
		if r.Name == "new_metric_ndcg_5" {
			foundNew = true
			if r.Status != scorecard.StatusNew || r.HasBase || !r.HasHead {
				t.Errorf("new metric row = %+v, want Status=NEW HasBase=false HasHead=true", r)
			}
		}
		if r.Name == "stale_board_leak_count" {
			foundRemoved = true
			if r.Status != scorecard.StatusRemoved || !r.HasBase || r.HasHead {
				t.Errorf("removed metric row = %+v, want Status=REMOVED HasBase=true HasHead=false", r)
			}
		}
	}
	if !foundNew {
		t.Fatalf("NEW metric missing from diff rows: %+v", diff.Rows)
	}
	if !foundRemoved {
		t.Fatalf("REMOVED metric missing from diff rows: %+v", diff.Rows)
	}
}

func TestCompareScorecardsRejectsSchemaMismatch(t *testing.T) {
	base := sampleScorecard("offline_eval", 1.00, 0.0984, 0)
	head := sampleScorecard("offline_eval", 1.00, 0.0984, 0)
	head.SchemaVersion = 99

	if _, err := scorecard.CompareScorecards(base, head, scorecard.DefaultDiffTolerances()); !errors.Is(err, scorecard.ErrSchemaMismatch) {
		t.Fatalf("CompareScorecards err = %v, want ErrSchemaMismatch", err)
	}

	dir := t.TempDir()
	badFile := filepath.Join(dir, "bad.json")
	if err := os.WriteFile(badFile, []byte(`{"schema_version": 0, "suite_name": "x"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := scorecard.LoadFile(badFile); !errors.Is(err, scorecard.ErrSchemaMismatch) {
		t.Fatalf("LoadFile schema=0 err = %v, want ErrSchemaMismatch", err)
	}

	malformedFile := filepath.Join(dir, "malformed.json")
	if err := os.WriteFile(malformedFile, []byte(`{not-json`), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := scorecard.LoadFile(malformedFile); err == nil {
		t.Fatal("LoadFile accepted malformed JSON; want error")
	}
}

func TestCompareScorecardsFailsOnExternalWireRequests(t *testing.T) {
	base := sampleScorecard("offline_eval", 1.00, 0.0984, 0)
	head := sampleScorecard("offline_eval", 1.00, 0.0984, 0)
	head.Wire.ExternalRequests = 1

	diff, err := scorecard.CompareScorecards(base, head, scorecard.DefaultDiffTolerances())
	if err != nil {
		t.Fatalf("CompareScorecards: %v", err)
	}
	if diff.Passed {
		t.Fatal("CompareScorecards passed with Wire.ExternalRequests=1; want FAIL")
	}
}

func TestRenderSingleCommitMarkdown(t *testing.T) {
	head := map[string]scorecard.Scorecard{
		"offline_eval": sampleScorecard("offline_eval", 1.00, 0.0984, 0),
	}
	md := scorecard.RenderSingleCommitMarkdown(head, "main@abc1234", "No base scorecard available")
	for _, want := range []string{"PASS", "main@abc1234", "No base scorecard available", "base_precision_at_5", "role_fit_brier"} {
		if !strings.Contains(md, want) {
			t.Errorf("single-commit Markdown missing %q:\n%s", want, md)
		}
	}
}
