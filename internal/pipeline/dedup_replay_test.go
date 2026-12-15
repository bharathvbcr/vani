package pipeline

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestDedupReplayArchiveRejectsMalformed(t *testing.T) {
	if err := (&DedupReplayArchive{Version: "wrong"}).Validate(); err == nil {
		t.Fatal("expected version error")
	}
	if err := (*DedupReplayArchive)(nil).Validate(); err == nil {
		t.Fatal("expected nil archive error")
	}
	if err := (&DedupReplayArchive{Version: DedupReplayArchiveVersion}).Validate(); err == nil {
		t.Fatal("expected error for an archive with no days")
	}
	if _, err := LoadDedupReplayArchive(filepath.Join(t.TempDir(), "missing.json")); err == nil {
		t.Fatal("expected missing file error")
	}
	badPath := filepath.Join(t.TempDir(), "bad.json")
	if err := os.WriteFile(badPath, []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadDedupReplayArchive(badPath); err == nil {
		t.Fatal("expected decode error for malformed JSON")
	}
}

// A day the near-duplicate stage's deadline cuts leaves postings undecided:
// the replay must refuse to report metrics for it rather than hand back
// numbers that read as a matcher regression (or, worse, as a pass).
func TestReplayDedupArchiveFailsOnPartialStage(t *testing.T) {
	archive, err := LoadDedupReplayArchive(filepath.Join("testdata", "dedup_replay", "archive.json"))
	if err != nil {
		t.Fatal(err)
	}
	res, err := ReplayDedupArchive(context.Background(), archive, time.Nanosecond)
	if err == nil {
		t.Fatalf("a replay whose stage was cut returned metrics: %+v", res.Metrics.Overall)
	}
	if !strings.Contains(err.Error(), "Partial") {
		t.Fatalf("error does not say the stage was cut: %v", err)
	}
}

func TestCompareDedupBaselineDetectsRegressionsAndFormatsMarkdown(t *testing.T) {
	base := DedupEvalBaseline{
		Schema: DedupEvalBaselineSchema,
		Tolerances: DedupEvalTolerances{
			PrecisionDrop:          0.01,
			RecallDrop:             0.01,
			F1Drop:                 0.01,
			FalseMergeRateIncrease: 0.005,
		},
		Metrics: DedupEvalMetrics{
			Schema:           DedupEvalMetricsSchema,
			ArchiveVersion:   DedupReplayArchiveVersion,
			Days:             5,
			Postings:         50,
			SurvivorAccuracy: 1.0,
			Overall: DedupCategoryMetrics{
				Pairs: 100, TP: 20, FP: 0, TN: 80, FN: 0,
				Precision: 1.0, Recall: 1.0, F1: 1.0, FalseMergeRate: 0.0,
			},
			Categories: map[string]DedupCategoryMetrics{
				"agency_repost": {Pairs: 10, TP: 3, FP: 0, TN: 7, FN: 0, Precision: 1.0, Recall: 1.0, F1: 1.0, FalseMergeRate: 0.0},
				"cut_title":     {Pairs: 10, TP: 2, FP: 0, TN: 8, FN: 0, Precision: 1.0, Recall: 1.0, F1: 1.0, FalseMergeRate: 0.0},
			},
			DupMethods:   map[string]int{"shingle": 5, "board-text-fit": 3},
			WidenedGates: map[string]int{"agency": 3},
		},
	}

	// Identical metrics pass.
	okDiff := CompareDedupBaseline(base, base.Metrics)
	if !okDiff.Passed || len(okDiff.Regressions) != 0 {
		t.Fatalf("identical metrics should pass, got %+v", okDiff)
	}
	md := FormatDedupDiffMarkdown(okDiff)
	if !strings.Contains(md, "PASS") || !strings.Contains(md, "`overall`") || !strings.Contains(md, "`agency_repost`") {
		t.Errorf("unexpected markdown summary:\n%s", md)
	}

	// False merge increase beyond tolerance fails.
	regressed := base.Metrics
	regressed.Overall.FalseMergeRate = 0.02
	regressed.Overall.Precision = 0.95
	regressed.Overall.F1 = 0.9744
	regressed.Categories = map[string]DedupCategoryMetrics{
		"agency_repost": {Pairs: 10, TP: 3, FP: 1, TN: 6, FN: 0, Precision: 0.75, Recall: 1.0, F1: 0.8571, FalseMergeRate: 0.1429},
		"cut_title":     base.Metrics.Categories["cut_title"],
	}
	failDiff := CompareDedupBaseline(base, regressed)
	if failDiff.Passed || len(failDiff.Regressions) == 0 {
		t.Fatalf("expected regression failure, got %+v", failDiff)
	}
	failMD := FormatDedupDiffMarkdown(failDiff)
	if !strings.Contains(failMD, "FAIL") || !strings.Contains(failMD, "REGRESSED") {
		t.Errorf("expected FAIL and REGRESSED in markdown:\n%s", failMD)
	}

	// Missing category fails.
	missingCat := base.Metrics
	missingCat.Categories = map[string]DedupCategoryMetrics{
		"agency_repost": base.Metrics.Categories["agency_repost"],
	}
	missDiff := CompareDedupBaseline(base, missingCat)
	if missDiff.Passed {
		t.Fatal("expected missing category to fail diff")
	}
}
