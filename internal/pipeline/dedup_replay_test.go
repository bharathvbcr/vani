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

func TestCompareDedupBaselineGatesSurvivorAccuracy(t *testing.T) {
	base := DedupEvalBaseline{
		Schema: DedupEvalBaselineSchema,
		Tolerances: DedupEvalTolerances{
			PrecisionDrop:          0.0,
			RecallDrop:             0.0,
			F1Drop:                 0.0,
			FalseMergeRateIncrease: 0.0,
			SurvivorAccuracyDrop:   0.01,
		},
		Metrics: DedupEvalMetrics{
			Schema:           DedupEvalMetricsSchema,
			ArchiveVersion:   DedupReplayArchiveVersion,
			Days:             5,
			Postings:         50,
			SurvivorAccuracy: 1.0,
			Overall: DedupCategoryMetrics{
				Pairs: 100, TP: 20, FP: 0, TN: 80, FN: 0,
				Precision: 1.0, Recall: 1.0, F1: 1.0, FalseMergeRate: 0.0, SurvivorAccuracy: 1.0,
			},
			Categories: map[string]DedupCategoryMetrics{
				"agency_repost": {Pairs: 10, TP: 3, FP: 0, TN: 7, FN: 0, Precision: 1.0, Recall: 1.0, F1: 1.0, FalseMergeRate: 0.0, SurvivorAccuracy: 1.0},
				"cut_title":     {Pairs: 10, TP: 2, FP: 0, TN: 8, FN: 0, Precision: 1.0, Recall: 1.0, F1: 1.0, FalseMergeRate: 0.0, SurvivorAccuracy: 1.0},
			},
		},
	}

	// Dropping overall SurvivorAccuracy past tolerance fails even when undirected
	// precision, recall, F1, and false-merge rate stay perfect (1.0 / 0.0).
	overallDrop := base.Metrics
	overallDrop.SurvivorAccuracy = 0.96
	overallDrop.Overall.SurvivorAccuracy = 0.96
	diff := CompareDedupBaseline(base, overallDrop)
	if diff.Passed {
		t.Fatalf("expected overall survivor_accuracy drop to fail diff, got %+v", diff)
	}
	diff.SurvivorMismatches = []DedupSurvivorMismatch{{
		Key:              "gh:acme:emp1",
		ExpectedSurvivor: "gh:acme:emp1",
		ActualRoot:       "dc:dice:copy1",
		Category:         "agency_repost",
	}}
	md := FormatDedupDiffMarkdown(diff)
	if !strings.Contains(md, "FAIL") || !strings.Contains(md, "survivor_accuracy dropped") || !strings.Contains(md, "Survivor Acc") {
		t.Errorf("expected survivor_accuracy regression in markdown:\n%s", md)
	}
	if !strings.Contains(md, "gh:acme:emp1") || !strings.Contains(md, "dc:dice:copy1") || !strings.Contains(md, "Survivor Mismatches") {
		t.Errorf("expected survivor mismatch details in markdown:\n%s", md)
	}

	// Dropping per-category SurvivorAccuracy past tolerance also fails even when
	// overall precision/recall/F1 stay at 1.0.
	catDrop := base.Metrics
	catDrop.Categories = map[string]DedupCategoryMetrics{
		"agency_repost": {Pairs: 10, TP: 3, FP: 0, TN: 7, FN: 0, Precision: 1.0, Recall: 1.0, F1: 1.0, FalseMergeRate: 0.0, SurvivorAccuracy: 0.75},
		"cut_title":     base.Metrics.Categories["cut_title"],
	}
	catDiff := CompareDedupBaseline(base, catDrop)
	if catDiff.Passed {
		t.Fatalf("expected per-category survivor_accuracy drop to fail diff, got %+v", catDiff)
	}
	if !strings.Contains(strings.Join(catDiff.Regressions, "\n"), "agency_repost survivor_accuracy dropped") {
		t.Errorf("expected agency_repost survivor_accuracy regression, got %v", catDiff.Regressions)
	}
}

func TestCompareDedupBaselineGatesAllPolicyCounts(t *testing.T) {
	base := DedupEvalBaseline{
		Schema: DedupEvalBaselineSchema,
		Metrics: DedupEvalMetrics{
			Schema:           DedupEvalMetricsSchema,
			ArchiveVersion:   DedupReplayArchiveVersion,
			Days:             5,
			Postings:         50,
			SurvivorAccuracy: 1.0,
			Overall:          DedupCategoryMetrics{Precision: 1.0, Recall: 1.0, F1: 1.0, SurvivorAccuracy: 1.0},
			PolicyCounts: DedupPolicyCounts{
				WrongWayRepaired:         1,
				DigestedBoardDuplicates:  3,
				DigestedBoardCarriedOver: 1,
				DigestedBoardKept:        2,
				DigestedBoardWaiting:     2,
				ExactRoleRescued:         1,
				ExcerptFolds:             1,
			},
		},
	}

	cases := []struct {
		name   string
		mutate func(*DedupPolicyCounts, int)
		setTol func(*DedupPolicyCounts, int)
	}{
		{"wrong_way_repaired", func(p *DedupPolicyCounts, d int) { p.WrongWayRepaired += d }, func(p *DedupPolicyCounts, v int) { p.WrongWayRepaired = v }},
		{"digested_board_duplicates", func(p *DedupPolicyCounts, d int) { p.DigestedBoardDuplicates += d }, func(p *DedupPolicyCounts, v int) { p.DigestedBoardDuplicates = v }},
		{"digested_board_carried_over", func(p *DedupPolicyCounts, d int) { p.DigestedBoardCarriedOver += d }, func(p *DedupPolicyCounts, v int) { p.DigestedBoardCarriedOver = v }},
		{"digested_board_kept", func(p *DedupPolicyCounts, d int) { p.DigestedBoardKept += d }, func(p *DedupPolicyCounts, v int) { p.DigestedBoardKept = v }},
		{"digested_board_waiting", func(p *DedupPolicyCounts, d int) { p.DigestedBoardWaiting += d }, func(p *DedupPolicyCounts, v int) { p.DigestedBoardWaiting = v }},
		{"exact_role_rescued", func(p *DedupPolicyCounts, d int) { p.ExactRoleRescued += d }, func(p *DedupPolicyCounts, v int) { p.ExactRoleRescued = v }},
		{"excerpt_folds", func(p *DedupPolicyCounts, d int) { p.ExcerptFolds += d }, func(p *DedupPolicyCounts, v int) { p.ExcerptFolds = v }},
	}

	for _, tc := range cases {
		for _, delta := range []int{+1, -1} {
			curr := base.Metrics
			tc.mutate(&curr.PolicyCounts, delta)
			diff := CompareDedupBaseline(base, curr)
			if diff.Passed {
				t.Errorf("%s (delta=%+d): expected policy drift to fail diff", tc.name, delta)
			}
			md := FormatDedupDiffMarkdown(diff)
			if !strings.Contains(md, "`"+tc.name+"`") || !strings.Contains(md, "REGRESSED") {
				t.Errorf("%s (delta=%+d): expected regressed counter in markdown:\n%s", tc.name, delta, md)
			}
			if !strings.Contains(strings.Join(diff.Regressions, "\n"), "policy_counts."+tc.name) {
				t.Errorf("%s (delta=%+d): expected counter in regressions, got %v", tc.name, delta, diff.Regressions)
			}
		}

		// Drift within tolerance passes.
		withTol := base
		tc.setTol(&withTol.Tolerances.PolicyCountsDrift, 1)
		curr := base.Metrics
		tc.mutate(&curr.PolicyCounts, +1)
		okDiff := CompareDedupBaseline(withTol, curr)
		if !okDiff.Passed {
			t.Errorf("%s: drift within tol=1 should pass, got regressions %v", tc.name, okDiff.Regressions)
		}
	}
}

func TestCompareDedupBaselineGatesSemanticMetrics(t *testing.T) {
	base := DedupEvalBaseline{
		Schema: DedupEvalBaselineSchema,
		Metrics: DedupEvalMetrics{
			Schema:           DedupEvalMetricsSchema,
			ArchiveVersion:   DedupReplayArchiveVersion,
			Days:             5,
			Postings:         50,
			SurvivorAccuracy: 1.0,
			Overall:          DedupCategoryMetrics{Precision: 1.0, Recall: 1.0, F1: 1.0, SurvivorAccuracy: 1.0},
			Semantic: DedupSemanticMetrics{
				SimilarityConfigured: true,
				Pairs:                5,
				TP:                   3,
				TN:                   2,
				CandidatePrecision:   1.0,
				CandidateRecall:      1.0,
				VetoChecked:          3,
				VetoCorrect:          3,
				VetoAccuracy:         1.0,
				FalseDemotions:       0,
				NonDemotionCompliant: true,
			},
		},
	}

	if okDiff := CompareDedupBaseline(base, base.Metrics); !okDiff.Passed {
		t.Fatalf("identical semantic metrics should pass: %+v", okDiff)
	}

	for _, tc := range []struct {
		name    string
		mutate  func(*DedupSemanticMetrics)
		wantMsg string
	}{
		{"precision_drop", func(s *DedupSemanticMetrics) { s.CandidatePrecision = 0.75 }, "candidate_precision dropped"},
		{"recall_drop", func(s *DedupSemanticMetrics) { s.CandidateRecall = 0.6667 }, "candidate_recall dropped"},
		{"veto_drop", func(s *DedupSemanticMetrics) { s.VetoAccuracy = 0.6667 }, "veto_accuracy dropped"},
		{"false_demotion", func(s *DedupSemanticMetrics) { s.FalseDemotions = 1; s.NonDemotionCompliant = false }, "Rule 7 violation"},
		{"similarity_error", func(s *DedupSemanticMetrics) { s.SimilarityErrors = 1 }, "similarity_errors=1"},
	} {
		curr := base.Metrics
		tc.mutate(&curr.Semantic)
		diff := CompareDedupBaseline(base, curr)
		if diff.Passed {
			t.Errorf("%s: expected semantic regression to fail diff", tc.name)
		}
		if !strings.Contains(strings.Join(diff.Regressions, "\n"), tc.wantMsg) {
			t.Errorf("%s: expected %q in regressions, got %v", tc.name, tc.wantMsg, diff.Regressions)
		}
		md := FormatDedupDiffMarkdown(diff)
		if !strings.Contains(md, "### Semantic Evaluation") || !strings.Contains(md, "REGRESSED") {
			t.Errorf("%s: expected semantic section with REGRESSED in markdown:\n%s", tc.name, md)
		}
	}
}

// Rule 7 compliance: wiring deterministic semantic similarity and cached vector
// lookups into ReplayDedupArchive must never change any posting's Duplicate
// status compared to a lexical-only replay of the same archive.
func TestReplayDedupArchiveSemanticNeverDemotes(t *testing.T) {
	archive, err := LoadDedupReplayArchive(filepath.Join("testdata", "dedup_replay", "archive.json"))
	if err != nil {
		t.Fatal(err)
	}
	lexRes, err := replayDedupArchive(context.Background(), archive, 30*time.Second, false)
	if err != nil {
		t.Fatalf("lexical replay: %v", err)
	}
	semRes, err := replayDedupArchive(context.Background(), archive, 30*time.Second, true)
	if err != nil {
		t.Fatalf("semantic replay: %v", err)
	}
	if !semRes.Metrics.Semantic.SimilarityConfigured {
		t.Fatal("expected semantic replay to configure Similarity")
	}
	if semRes.Metrics.Semantic.FalseDemotions != 0 || !semRes.Metrics.Semantic.NonDemotionCompliant {
		t.Fatalf("Rule 7 violation: false_demotions=%d", semRes.Metrics.Semantic.FalseDemotions)
	}
	if lexRes.Metrics.Overall != semRes.Metrics.Overall {
		t.Fatalf("semantic replay altered cluster outcomes: lexical=%+v semantic=%+v", lexRes.Metrics.Overall, semRes.Metrics.Overall)
	}
	if lexRes.Metrics.PolicyCounts != semRes.Metrics.PolicyCounts {
		t.Fatalf("semantic replay altered policy counts: lexical=%+v semantic=%+v", lexRes.Metrics.PolicyCounts, semRes.Metrics.PolicyCounts)
	}
}
