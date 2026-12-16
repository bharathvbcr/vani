package pipeline

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/bharathvbcr/Vani/internal/posting"
	"github.com/bharathvbcr/Vani/internal/sources"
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

func TestDedupReplayArchiveValidatesBoardListings(t *testing.T) {
	now := time.Date(2026, 3, 1, 12, 0, 0, 0, time.UTC)
	validListing := ReplayBoardListing{
		Board: sources.Board{ATS: posting.Greenhouse, Token: "acme", Company: "Acme"},
		Postings: []ReplayPosting{{
			Key: "gh:acme:1", ATS: posting.Greenhouse, Company: "Acme", Title: "Engineer", Location: "Remote",
		}},
	}
	if err := (&DedupReplayArchive{
		Version: DedupReplayArchiveVersion,
		Days: []ReplayDay{{
			Day: 1, Now: now,
			BoardListings: []ReplayBoardListing{validListing, {
				Board: sources.Board{ATS: posting.Greenhouse},
			}},
		}},
		GroundTruth: []ReplayClusterLabel{{Key: "gh:acme:1", ClusterID: "c1", Category: "ingest_url"}},
	}).Validate(); err == nil || !strings.Contains(err.Error(), "missing board ats or token") {
		t.Fatalf("board_listing with empty token: err = %v, want the missing-token error", err)
	}
	if err := (&DedupReplayArchive{
		Version: DedupReplayArchiveVersion,
		Days: []ReplayDay{{
			Day: 1, Now: now,
			BoardListings: []ReplayBoardListing{{
				Board:    sources.Board{ATS: posting.Greenhouse, Token: "acme", Company: "Acme"},
				Postings: []ReplayPosting{validListing.Postings[0], {ATS: posting.Greenhouse, Company: "Acme", Title: "Engineer"}},
			}},
		}},
		GroundTruth: []ReplayClusterLabel{{Key: "gh:acme:1", ClusterID: "c1", Category: "ingest_url"}},
	}).Validate(); err == nil || !strings.Contains(err.Error(), "has empty key") {
		t.Fatalf("board_listing posting with empty key: err = %v, want the empty-key error", err)
	}
	if err := (&DedupReplayArchive{
		Version: DedupReplayArchiveVersion,
		Days:    []ReplayDay{{Day: 1, Now: now, BoardListings: []ReplayBoardListing{validListing}}},
		GroundTruth: []ReplayClusterLabel{{
			Key: "gh:acme:1", ClusterID: "c1", IngestSurvivorKey: "gh:acme:1", Category: "ingest_url",
		}},
	}).Validate(); err == nil {
		t.Fatal("expected error for ingest_survivor_key without ingest_cluster_id")
	}
}

func TestReplayDedupArchiveIngestCheckpointDoesNotCreditPostIngestFolds(t *testing.T) {
	t1 := time.Date(2026, 3, 1, 9, 0, 0, 0, time.UTC)
	t2 := time.Date(2026, 3, 2, 9, 0, 0, 0, time.UTC)
	desc := words("postonlyfold", 100)

	// Two postings with identical descriptions (so AnnotateNearDuplicates folds
	// them on Day 1) but no shared URL or requisition ID (so Reconcile never
	// folds them on Day 1 or Day 2). Labeling them as an expected ingest fold
	// must fail at the ingest checkpoint even though the final stage folds them
	// and Day 2 re-lists both boards.
	arch := &DedupReplayArchive{
		Version: DedupReplayArchiveVersion,
		Days: []ReplayDay{
			{
				Day: 1,
				Now: t1.Add(time.Hour),
				BoardListings: []ReplayBoardListing{
					{
						At:    t1,
						Board: sources.Board{ATS: posting.Greenhouse, Token: "iso1", Company: "IsoCo"},
						Postings: []ReplayPosting{{
							Key: "gh:iso1:1", ATS: posting.Greenhouse, Company: "IsoCo",
							Title: "Systems Engineer", Location: "Remote", Remote: true,
							Description: desc,
						}},
					},
					{
						At:    t1.Add(time.Minute),
						Board: sources.Board{ATS: posting.Lever, Token: "iso1", Company: "IsoCo"},
						Postings: []ReplayPosting{{
							Key: "lv:iso1:2", ATS: posting.Lever, Company: "IsoCo",
							Title: "Systems Engineer", Location: "Remote", Remote: true,
							Description: desc,
						}},
					},
				},
			},
			{
				Day: 2,
				Now: t2.Add(time.Hour),
				BoardListings: []ReplayBoardListing{
					{
						At:    t2,
						Board: sources.Board{ATS: posting.Greenhouse, Token: "iso1", Company: "IsoCo"},
						Postings: []ReplayPosting{{
							Key: "gh:iso1:1", ATS: posting.Greenhouse, Company: "IsoCo",
							Title: "Systems Engineer", Location: "Remote", Remote: true,
							Description: desc,
						}},
					},
					{
						At:    t2.Add(time.Minute),
						Board: sources.Board{ATS: posting.Lever, Token: "iso1", Company: "IsoCo"},
						Postings: []ReplayPosting{{
							Key: "lv:iso1:2", ATS: posting.Lever, Company: "IsoCo",
							Title: "Systems Engineer", Location: "Remote", Remote: true,
							Description: desc,
						}},
					},
				},
			},
		},
		GroundTruth: []ReplayClusterLabel{
			{
				Key: "gh:iso1:1", ClusterID: "c-iso", SurvivorKey: "gh:iso1:1",
				IngestClusterID: "c-iso", IngestSurvivorKey: "gh:iso1:1", Category: "ingest_url",
			},
			{
				Key: "lv:iso1:2", ClusterID: "c-iso", SurvivorKey: "gh:iso1:1",
				IngestClusterID: "c-iso", IngestSurvivorKey: "gh:iso1:1", Category: "ingest_url",
			},
		},
	}

	res, err := ReplayDedupArchive(context.Background(), arch, 10*time.Second)
	if err != nil {
		t.Fatalf("ReplayDedupArchive: %v", err)
	}
	if res.Metrics.Overall.Recall != 1.0 || res.Metrics.Overall.TP != 1 {
		t.Fatalf("expected final stage to fold pair (TP=1, Recall=1.0), got %+v", res.Metrics.Overall)
	}
	if res.Metrics.Ingest == nil {
		t.Fatal("expected ingest stage metrics to be populated")
	}
	if res.Metrics.Ingest.Overall.TP != 0 || res.Metrics.Ingest.Overall.FN != 1 || res.Metrics.Ingest.Overall.Recall != 0.0 {
		t.Fatalf("post-ingest fold must never count as ingest TP: got ingest=%+v", res.Metrics.Ingest.Overall)
	}
	if len(res.IngestMismatches) != 1 || res.IngestMismatches[0].Kind != "fn" {
		t.Fatalf("expected 1 ingest FN mismatch, got %+v", res.IngestMismatches)
	}
	if len(res.IngestSurvivorMismatches) != 1 {
		t.Fatalf("expected 1 ingest survivor mismatch, got %+v", res.IngestSurvivorMismatches)
	}
}

func TestReplayDedupArchiveReconcilePartialPreservesAbsentPostings(t *testing.T) {
	t1 := time.Date(2026, 3, 1, 9, 0, 0, 0, time.UTC)
	t2 := time.Date(2026, 3, 2, 9, 0, 0, 0, time.UTC)
	t3 := time.Date(2026, 3, 3, 9, 0, 0, 0, time.UTC)
	b := sources.Board{ATS: posting.Greenhouse, Token: "partco", Company: "PartCo"}

	arch := &DedupReplayArchive{
		Version: DedupReplayArchiveVersion,
		Days: []ReplayDay{
			{
				Day: 1, Now: t1.Add(time.Hour),
				BoardListings: []ReplayBoardListing{{
					At: t1, Board: b, Partial: true,
					Postings: []ReplayPosting{{
						Key: "gh:partco:1", ATS: posting.Greenhouse, Company: "PartCo",
						Title: "Role A", Location: "Remote", Description: words("parta", 90),
					}},
				}},
			},
			{
				Day: 2, Now: t2.Add(time.Hour),
				BoardListings: []ReplayBoardListing{{
					At: t2, Board: b, Partial: true,
					Postings: []ReplayPosting{{
						Key: "gh:partco:2", ATS: posting.Greenhouse, Company: "PartCo",
						Title: "Role B", Location: "Remote", Description: words("partb", 90),
					}},
				}},
			},
			{
				Day: 3, Now: t3.Add(time.Hour),
				BoardListings: []ReplayBoardListing{{
					At: t3, Board: b, Partial: true,
					Postings: []ReplayPosting{{
						Key: "gh:partco:2", ATS: posting.Greenhouse, Company: "PartCo",
						Title: "Role B", Location: "Remote", Description: words("partb", 90),
					}},
				}},
			},
		},
		GroundTruth: []ReplayClusterLabel{
			{
				Key: "gh:partco:1", ClusterID: "c1", SurvivorKey: "gh:partco:1",
				IngestClusterID: "c1", IngestSurvivorKey: "gh:partco:1",
				Category: "ingest_url", ExpectedStatus: posting.Live,
			},
			{
				Key: "gh:partco:2", ClusterID: "c2", SurvivorKey: "gh:partco:2",
				IngestClusterID: "c2", IngestSurvivorKey: "gh:partco:2",
				Category: "ingest_url", ExpectedStatus: posting.Live,
			},
		},
	}

	res, err := ReplayDedupArchive(context.Background(), arch, 10*time.Second)
	if err != nil {
		t.Fatalf("ReplayDedupArchive: %v", err)
	}
	if res.Metrics.LifecycleAccuracy != 1.0 || len(res.LifecycleMismatches) != 0 {
		t.Fatalf("partial listings should not age absent postings to dead: mismatches=%+v", res.LifecycleMismatches)
	}
}

func TestCompareDedupBaselineGatesIngestStageRegressions(t *testing.T) {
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
			Days:              3,
			Postings:          4,
			SurvivorAccuracy:  1.0,
			LifecycleAccuracy: 1.0,
			Overall: DedupCategoryMetrics{
				Pairs: 6, TP: 2, FP: 0, TN: 4, FN: 0,
				Precision: 1.0, Recall: 1.0, F1: 1.0, FalseMergeRate: 0.0,
				SurvivorAccuracy: 1.0, LifecycleAccuracy: 1.0,
			},
			Categories: map[string]DedupCategoryMetrics{
				"ingest_url": {
					Pairs: 6, TP: 2, FP: 0, TN: 4, FN: 0,
					Precision: 1.0, Recall: 1.0, F1: 1.0, FalseMergeRate: 0.0,
					SurvivorAccuracy: 1.0, LifecycleAccuracy: 1.0,
				},
			},
			Ingest: &DedupStageMetrics{
				Postings:         4,
				SurvivorAccuracy: 1.0,
				Overall: DedupCategoryMetrics{
					Pairs: 6, TP: 2, FP: 0, TN: 4, FN: 0,
					Precision: 1.0, Recall: 1.0, F1: 1.0, FalseMergeRate: 0.0,
					SurvivorAccuracy: 1.0, LifecycleAccuracy: 1.0,
				},
				Categories: map[string]DedupCategoryMetrics{
					"ingest_url": {
						Pairs: 6, TP: 2, FP: 0, TN: 4, FN: 0,
						Precision: 1.0, Recall: 1.0, F1: 1.0, FalseMergeRate: 0.0,
						SurvivorAccuracy: 1.0, LifecycleAccuracy: 1.0,
					},
				},
			},
		},
	}

	// Identical ingest + final metrics pass and render ingest rows.
	okDiff := CompareDedupBaseline(base, base.Metrics)
	if !okDiff.Passed {
		t.Fatalf("identical metrics should pass: %+v", okDiff)
	}
	md := FormatDedupDiffMarkdown(okDiff)
	if !strings.Contains(md, "Ingest (`Reconcile`)") || !strings.Contains(md, "`ingest:overall`") || !strings.Contains(md, "`ingest:ingest_url`") {
		t.Errorf("expected ingest summary and rows in markdown:\n%s", md)
	}

	// Missed ingest fold fails even when final-stage metrics stay 1.0.
	regressed := base.Metrics
	regressed.Ingest = &DedupStageMetrics{
		Postings:         4,
		SurvivorAccuracy: 0.75,
		Overall: DedupCategoryMetrics{
			Pairs: 6, TP: 1, FP: 0, TN: 4, FN: 1,
			Precision: 1.0, Recall: 0.5, F1: 0.6667, FalseMergeRate: 0.0,
			SurvivorAccuracy: 0.75, LifecycleAccuracy: 1.0,
		},
		Categories: map[string]DedupCategoryMetrics{
			"ingest_url": {
				Pairs: 6, TP: 1, FP: 0, TN: 4, FN: 1,
				Precision: 1.0, Recall: 0.5, F1: 0.6667, FalseMergeRate: 0.0,
				SurvivorAccuracy: 0.75, LifecycleAccuracy: 1.0,
			},
		},
	}
	failDiff := CompareDedupBaseline(base, regressed)
	if failDiff.Passed || len(failDiff.Regressions) == 0 {
		t.Fatalf("expected ingest recall/survivor regression to fail CompareDedupBaseline: %+v", failDiff)
	}

	// A shrunk ingest cohort with perfect rates fails: the rates alone would
	// not notice that labels (and the folds they test) left the scoring.
	shrunk := base.Metrics
	shrunk.Ingest = &DedupStageMetrics{
		Postings:         3,
		SurvivorAccuracy: 1.0,
		Overall: DedupCategoryMetrics{
			Pairs: 3, TP: 1, FP: 0, TN: 2, FN: 0,
			Precision: 1.0, Recall: 1.0, F1: 1.0, FalseMergeRate: 0.0,
			SurvivorAccuracy: 1.0, LifecycleAccuracy: 1.0,
		},
		Categories: map[string]DedupCategoryMetrics{
			"ingest_url": {
				Pairs: 3, TP: 1, FP: 0, TN: 2, FN: 0,
				Precision: 1.0, Recall: 1.0, F1: 1.0, FalseMergeRate: 0.0,
				SurvivorAccuracy: 1.0, LifecycleAccuracy: 1.0,
			},
		},
	}
	if d := CompareDedupBaseline(base, shrunk); d.Passed {
		t.Fatalf("expected a shrunk ingest cohort (4 -> 3 postings, 2 -> 1 true-merge pairs) to fail: %+v", d)
	}

	// Missing ingest stage entirely fails.
	missingIngest := base.Metrics
	missingIngest.Ingest = nil
	missDiff := CompareDedupBaseline(base, missingIngest)
	if missDiff.Passed {
		t.Fatal("expected missing ingest metrics to fail CompareDedupBaseline")
	}
}

// solarisFoldArchive is a gh posting and its Dice repost whose apply URL names
// the same Greenhouse job, so Reconcile folds the repost at ingest on day 1.
func solarisFoldArchive(labels []ReplayClusterLabel, extraDays ...ReplayDay) *DedupReplayArchive {
	t1 := time.Date(2026, 3, 1, 9, 0, 0, 0, time.UTC)
	desc := words("solfold", 100)
	days := []ReplayDay{{
		Day: 1, Now: t1.Add(time.Hour),
		BoardListings: []ReplayBoardListing{
			{At: t1, Board: sources.Board{ATS: posting.Greenhouse, Token: "sol", Company: "Sol"},
				Postings: []ReplayPosting{{Key: "gh:sol:1", ATS: posting.Greenhouse, Company: "Sol", Title: "Storage Engineer",
					Location: "Seattle, WA", URL: "https://boards.greenhouse.io/sol/jobs/4410001", Description: desc}}},
			{At: t1.Add(time.Minute), Board: sources.Board{ATS: posting.Dice, Token: "dice-t", Company: "Dice"},
				Postings: []ReplayPosting{{Key: "dc:dice-t:2", ATS: posting.Dice, Company: "Sol", Title: "Storage Engineer",
					Location: "Seattle, WA", ApplyURL: "https://boards.greenhouse.io/sol/jobs/4410001/apply?utm_source=dice", Description: desc}}},
		},
	}}
	return &DedupReplayArchive{Version: DedupReplayArchiveVersion, Days: append(days, extraDays...), GroundTruth: labels}
}

// A day-2 seed that reopens the folded repost (Live) invalidates its day-1
// ingest link: with no reconciliation to fold it again, the pair is separate
// at the ingest checkpoint.
func TestReplayDedupArchiveSeedReopeningInvalidatesIngestLink(t *testing.T) {
	ctx := context.Background()
	folded := []ReplayClusterLabel{
		{Key: "gh:sol:1", ClusterID: "c", IngestClusterID: "i", Category: "ingest_url"},
		{Key: "dc:dice-t:2", ClusterID: "c", IngestClusterID: "i", Category: "ingest_url"},
	}
	res, err := ReplayDedupArchive(ctx, solarisFoldArchive(folded), 10*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	if res.Metrics.Ingest == nil || res.Metrics.Ingest.Overall.TP != 1 {
		t.Fatalf("precondition: day 1 must fold the repost at ingest, got %+v", res.Metrics.Ingest)
	}

	t2 := time.Date(2026, 3, 2, 9, 0, 0, 0, time.UTC)
	reopen := ReplayDay{Day: 2, Now: t2.Add(time.Hour), Events: []ReplayEvent{{At: t2, Key: "dc:dice-t:2", Status: posting.Live}}}
	separate := []ReplayClusterLabel{
		{Key: "gh:sol:1", ClusterID: "c1", IngestClusterID: "i1", Category: "ingest_url"},
		{Key: "dc:dice-t:2", ClusterID: "c2", IngestClusterID: "i2", Category: "ingest_url"},
	}
	res, err = ReplayDedupArchive(ctx, solarisFoldArchive(separate, reopen), 10*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	if got := res.Metrics.Ingest.Overall; got.FP != 0 || got.TN != 1 {
		t.Fatalf("reopened repost still merged at ingest: %+v (mismatches %+v)", got, res.IngestMismatches)
	}
}

// Two correctly merged postings labelled in different categories are not a
// false merge in either category.
func TestReplayDedupArchiveCrossCategoryCorrectMergeIsNotFP(t *testing.T) {
	labels := []ReplayClusterLabel{
		{Key: "gh:sol:1", ClusterID: "c", IngestClusterID: "i", Category: "ingest_url"},
		{Key: "dc:dice-t:2", ClusterID: "c", IngestClusterID: "i", Category: "ingest_apply_url"},
	}
	res, err := ReplayDedupArchive(context.Background(), solarisFoldArchive(labels), 10*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	if res.Metrics.Overall.TP != 1 || res.Metrics.Ingest.Overall.TP != 1 {
		t.Fatalf("precondition: pair must merge in both stages: final %+v ingest %+v", res.Metrics.Overall, res.Metrics.Ingest.Overall)
	}
	for _, cat := range []string{"ingest_url", "ingest_apply_url"} {
		if fp := res.Metrics.Categories[cat].FP; fp != 0 {
			t.Errorf("final category %s FP = %d, want 0", cat, fp)
		}
		if fp := res.Metrics.Ingest.Categories[cat].FP; fp != 0 {
			t.Errorf("ingest category %s FP = %d, want 0", cat, fp)
		}
	}
}

// A listing Reconcile skips as invalid (a key no adapter could write, or one
// outside the board's prefix) fails the replay instead of scoring as its own
// survivor.
func TestReplayDedupArchiveFailsOnInvalidListedPosting(t *testing.T) {
	t1 := time.Date(2026, 3, 1, 9, 0, 0, 0, time.UTC)
	for name, key := range map[string]posting.Key{"no ats": "not-a-posting-key", "wrong board": "gh:other:1"} {
		arch := &DedupReplayArchive{
			Version: DedupReplayArchiveVersion,
			Days: []ReplayDay{{Day: 1, Now: t1.Add(time.Hour), BoardListings: []ReplayBoardListing{{
				At: t1, Board: sources.Board{ATS: posting.Greenhouse, Token: "sol", Company: "Sol"},
				Postings: []ReplayPosting{{Key: key, ATS: posting.Greenhouse, Company: "Sol", Title: "Engineer", Description: words("inv", 50)}},
			}}}},
			GroundTruth: []ReplayClusterLabel{{Key: key, ClusterID: "c", SurvivorKey: key, IngestClusterID: "i", IngestSurvivorKey: key, Category: "ingest_url"}},
		}
		_, err := ReplayDedupArchive(context.Background(), arch, 10*time.Second)
		if err == nil || !strings.Contains(err.Error(), "day 1") || !strings.Contains(err.Error(), "invalid") {
			t.Errorf("%s: err = %v, want a day-1 invalid-posting error", name, err)
		}
	}
}

// Ingest pair mismatches are counted exactly but stored only up to a bound.
func TestReplayDedupArchiveBoundsStoredIngestMismatches(t *testing.T) {
	t1 := time.Date(2026, 3, 1, 9, 0, 0, 0, time.UTC)
	const n = 30 // 435 pairs, all ingest FN
	day := ReplayDay{Day: 1, Now: t1.Add(time.Hour)}
	var labels []ReplayClusterLabel
	for i := range n {
		k := posting.Key(fmt.Sprintf("gh:seed:%d", i))
		day.Events = append(day.Events, ReplayEvent{At: t1, Key: k, Status: posting.Live, Posting: &ReplayPosting{
			ATS: posting.Greenhouse, Company: fmt.Sprintf("Co%d", i), Title: fmt.Sprintf("Role %d", i), Description: words(fmt.Sprintf("seed%d", i), 40)}})
		labels = append(labels, ReplayClusterLabel{Key: k, ClusterID: fmt.Sprintf("c%d", i), IngestClusterID: "one", Category: "ingest_url"})
	}
	arch := &DedupReplayArchive{Version: DedupReplayArchiveVersion, Days: []ReplayDay{day}, GroundTruth: labels}
	res, err := ReplayDedupArchive(context.Background(), arch, 10*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	if got := res.Metrics.Ingest.Overall.FN; got != n*(n-1)/2 {
		t.Fatalf("ingest FN = %d, want %d", got, n*(n-1)/2)
	}
	if len(res.IngestMismatches) > maxStoredPairMismatches {
		t.Fatalf("stored %d ingest mismatches, want at most %d", len(res.IngestMismatches), maxStoredPairMismatches)
	}
	if got := len(res.IngestMismatches) + res.IngestMismatchesOmitted; got != n*(n-1)/2 {
		t.Fatalf("stored %d + omitted %d = %d, want %d", len(res.IngestMismatches), res.IngestMismatchesOmitted, got, n*(n-1)/2)
	}
}
