package pipeline

import (
	"context"
	"encoding/json"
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

// TestNearDupLedgerReplayEval replays the committed multi-day synthetic ledger
// archive through RepairWrongWayFolds and AnnotateNearDuplicates with
// production-equivalent NearDupOptions callbacks, emits structured
// DEDUP_EVAL_METRICS, compares them against the committed baseline JSON, writes
// a Markdown delta summary when VANI_DEDUP_EVAL_SUMMARY is set, and fails on
// any regression beyond tolerance.
func TestNearDupLedgerReplayEval(t *testing.T) {
	archivePath := filepath.Join("testdata", "dedup_replay", "archive.json")
	baselinePath := filepath.Join("testdata", "dedup_replay", "baseline.json")

	archive, err := LoadDedupReplayArchive(archivePath)
	if err != nil {
		t.Fatalf("load replay archive: %v", err)
	}

	res, err := ReplayDedupArchive(ctx, archive, 30*time.Second)
	if err != nil {
		t.Fatalf("replay archive: %v", err)
	}

	raw, err := json.Marshal(res.Metrics)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("DEDUP_EVAL_METRICS %s", raw)

	if os.Getenv("VANI_UPDATE_DEDUP_BASELINE") == "1" {
		updated := DedupEvalBaseline{
			Schema: DedupEvalBaselineSchema,
			Tolerances: DedupEvalTolerances{
				PrecisionDrop:          0.0,
				RecallDrop:             0.0,
				F1Drop:                 0.0,
				FalseMergeRateIncrease: 0.0,
			},
			Metrics: res.Metrics,
		}
		if existing, loadErr := LoadDedupEvalBaseline(baselinePath); loadErr == nil {
			updated.Tolerances = existing.Tolerances
		}
		out, mErr := json.MarshalIndent(updated, "", "  ")
		if mErr != nil {
			t.Fatal(mErr)
		}
		out = append(out, '\n')
		if wErr := os.WriteFile(baselinePath, out, 0o644); wErr != nil {
			t.Fatalf("write baseline %s: %v", baselinePath, wErr)
		}
		t.Logf("updated dedup eval baseline at %s", baselinePath)
	}

	baseline, err := LoadDedupEvalBaseline(baselinePath)
	if err != nil {
		t.Fatalf("load baseline: %v", err)
	}

	diff := CompareDedupBaseline(baseline, res.Metrics)
	md := FormatDedupDiffMarkdown(diff)
	t.Logf("\n%s", md)

	if summaryPath := os.Getenv("VANI_DEDUP_EVAL_SUMMARY"); summaryPath != "" {
		if err := os.MkdirAll(filepath.Dir(summaryPath), 0o755); err != nil {
			t.Fatalf("mkdir summary dir: %v", err)
		}
		if err := os.WriteFile(summaryPath, []byte(md), 0o644); err != nil {
			t.Fatalf("write summary %s: %v", summaryPath, err)
		}
	}

	if !diff.Passed {
		for _, mm := range res.Mismatches {
			t.Logf("mismatch (%s): %s vs %s [category=%s]", mm.Kind, mm.KeyA, mm.KeyB, mm.Category)
		}
		t.Fatalf("dedup replay metrics regressed against %s:\n%v", baselinePath, diff.Regressions)
	}
}
