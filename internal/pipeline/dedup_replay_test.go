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

func TestCompareDedupBaselineFailsOnWrongWayFoldWithPerfectPairwiseMetrics(t *testing.T) {
	base := DedupEvalBaseline{
		Schema: DedupEvalBaselineSchema,
		Tolerances: DedupEvalTolerances{
			PrecisionDrop:          0.0,
			RecallDrop:             0.0,
			F1Drop:                 0.0,
			FalseMergeRateIncrease: 0.0,
			SurvivorAccuracyDrop:   0.0,
			LifecycleAccuracyDrop:  0.0,
		},
		Metrics: DedupEvalMetrics{
			Schema:            DedupEvalMetricsSchema,
			ArchiveVersion:    DedupReplayArchiveVersion,
			Days:              2,
			Postings:          4,
			SurvivorAccuracy:  1.0,
			LifecycleAccuracy: 1.0,
			Overall: DedupCategoryMetrics{
				Pairs: 6, TP: 2, FP: 0, TN: 4, FN: 0,
				Precision: 1.0, Recall: 1.0, F1: 1.0, FalseMergeRate: 0.0,
				SurvivorAccuracy: 1.0, LifecycleAccuracy: 1.0,
			},
			Categories: map[string]DedupCategoryMetrics{
				"exact_identity": {
					Pairs: 6, TP: 2, FP: 0, TN: 4, FN: 0,
					Precision: 1.0, Recall: 1.0, F1: 1.0, FalseMergeRate: 0.0,
					SurvivorAccuracy: 1.0, LifecycleAccuracy: 1.0,
				},
			},
		},
	}

	// Simulate a wrong-way fold: undirected pairs are identical (P=1, R=1, F1=1, FMR=0),
	// but the job-board posting survived instead of the employer posting, dropping SurvivorAccuracy.
	wrongWay := base.Metrics
	wrongWay.SurvivorAccuracy = 0.5
	wrongWay.Overall.SurvivorAccuracy = 0.5
	wrongWay.Categories = map[string]DedupCategoryMetrics{
		"exact_identity": {
			Pairs: 6, TP: 2, FP: 0, TN: 4, FN: 0,
			Precision: 1.0, Recall: 1.0, F1: 1.0, FalseMergeRate: 0.0,
			SurvivorAccuracy: 0.5, LifecycleAccuracy: 1.0,
		},
	}

	diff := CompareDedupBaseline(base, wrongWay)
	if diff.Passed {
		t.Fatalf("wrong-way fold must fail CompareDedupBaseline even when pairwise P/R/F1 are 1.0: %+v", diff)
	}
	if len(diff.Regressions) < 2 {
		t.Fatalf("expected both overall and category survivor_accuracy regressions, got %v", diff.Regressions)
	}
	md := FormatDedupDiffMarkdown(diff)
	if !strings.Contains(md, "survivor_accuracy") || !strings.Contains(md, "REGRESSED") {
		t.Errorf("markdown diff should report survivor_accuracy regression:\n%s", md)
	}
}

func TestReplayDedupArchiveFailsWhenSwappedLifecycleOutcomesKeepPolicyTotalsEqual(t *testing.T) {
	t1 := time.Date(2026, 2, 1, 9, 0, 0, 0, time.UTC)
	t2 := time.Date(2026, 2, 2, 9, 0, 0, 0, time.UTC)
	descA := words("swaplifecyclea", 90)
	descB := words("swaplifecycleb", 90)

	makeArchive := func(expectA, expectB string) *DedupReplayArchive {
		return &DedupReplayArchive{
			Version: DedupReplayArchiveVersion,
			Days: []ReplayDay{
				{
					Day: 1,
					Now: t1.Add(time.Hour),
					Events: []ReplayEvent{
						{
							At: t1, Key: "dc:dice:swap-a", Status: "digested",
							WorkedOn: true, CarryOver: true,
							Posting: &ReplayPosting{
								ATS: "dc", Company: "SwapCoA", Title: "Data Engineer",
								Location: "Austin, TX", Description: descA,
							},
						},
						{
							At: t1.Add(time.Minute), Key: "dc:dice:swap-b", Status: "digested",
							WorkedOn: true, CarryOver: false,
							Posting: &ReplayPosting{
								ATS: "dc", Company: "SwapCoB", Title: "Security Engineer",
								Location: "Austin, TX", Description: descB,
							},
						},
					},
				},
				{
					Day: 2,
					Now: t2.Add(time.Hour),
					Events: []ReplayEvent{
						{
							At: t2, Key: "gh:swapcoa:emp-a", Status: "digested",
							Posting: &ReplayPosting{
								ATS: "gh", Company: "SwapCoA", Title: "Data Engineer",
								Location: "Austin, TX", Description: descA,
							},
						},
						{
							At: t2.Add(time.Minute), Key: "gh:swapcob:emp-b", Status: "digested",
							Posting: &ReplayPosting{
								ATS: "gh", Company: "SwapCoB", Title: "Security Engineer",
								Location: "Austin, TX", Description: descB,
							},
						},
					},
				},
			},
			GroundTruth: []ReplayClusterLabel{
				{Key: "gh:swapcoa:emp-a", ClusterID: "ca", SurvivorKey: "gh:swapcoa:emp-a", Category: "lifecycle_policy"},
				{Key: "dc:dice:swap-a", ClusterID: "ca", SurvivorKey: "gh:swapcoa:emp-a", Category: "lifecycle_policy", ExpectedLifecycle: expectA},
				{Key: "gh:swapcob:emp-b", ClusterID: "cb-emp", SurvivorKey: "gh:swapcob:emp-b", Category: "lifecycle_policy"},
				{Key: "dc:dice:swap-b", ClusterID: "cb-board", SurvivorKey: "dc:dice:swap-b", Category: "lifecycle_policy", ExpectedLifecycle: expectB},
			},
		}
	}

	okRes, err := ReplayDedupArchive(context.Background(), makeArchive("carried_over", "kept"), 10*time.Second)
	if err != nil {
		t.Fatalf("replay ok archive: %v", err)
	}
	if okRes.Metrics.LifecycleAccuracy != 1.0 || len(okRes.LifecycleMismatches) != 0 {
		t.Fatalf("expected clean lifecycle match, got acc=%.4f mismatches=%+v", okRes.Metrics.LifecycleAccuracy, okRes.LifecycleMismatches)
	}

	// Swap expected lifecycle outcomes between the two postings while aggregate
	// PolicyCounts (carried_over=1, kept=1) remain completely unchanged.
	swappedRes, err := ReplayDedupArchive(context.Background(), makeArchive("kept", "carried_over"), 10*time.Second)
	if err != nil {
		t.Fatalf("replay swapped archive: %v", err)
	}
	if swappedRes.Metrics.PolicyCounts != okRes.Metrics.PolicyCounts {
		t.Fatalf("aggregate PolicyCounts changed unexpectedly: got %+v, want %+v", swappedRes.Metrics.PolicyCounts, okRes.Metrics.PolicyCounts)
	}
	if swappedRes.Metrics.LifecycleAccuracy != 0.0 {
		t.Fatalf("expected LifecycleAccuracy=0.0 on swapped outcomes, got %.4f", swappedRes.Metrics.LifecycleAccuracy)
	}
	if len(swappedRes.LifecycleMismatches) != 2 {
		t.Fatalf("expected 2 lifecycle mismatches, got %+v", swappedRes.LifecycleMismatches)
	}

	base := DedupEvalBaseline{
		Schema: DedupEvalBaselineSchema,
		Tolerances: DedupEvalTolerances{
			SurvivorAccuracyDrop:  0.0,
			LifecycleAccuracyDrop: 0.0,
		},
		Metrics: okRes.Metrics,
	}
	diff := CompareDedupBaseline(base, swappedRes.Metrics)
	if diff.Passed {
		t.Fatalf("swapped lifecycle outcomes must fail CompareDedupBaseline even when aggregate PolicyCounts match: %+v", diff)
	}
}
