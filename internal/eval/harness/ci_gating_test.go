package harness

import (
	"context"
	"slices"
	"testing"
)

// TestPreImplGapsCaughtByHarness verifies that the offline harness catches:
//  1. Prefilter false drops on wanted postings (listing-time exclusions),
//  2. Tail overconfidence (extreme wrong probabilities on a small subset where
//     Brier still passes but log-loss explodes), and
//  3. High-variance / small-sample metrics whose point average passes the
//     threshold but whose 95% confidence bound breaches it.
func TestPreImplGapsCaughtByHarness(t *testing.T) {
	t.Setenv("VANI_NO_KEYCHAIN", "1")
	base := loadReviewSuite(t)

	t.Run("prefilter_false_drop_breaches_drop_recall", func(t *testing.T) {
		mut := cloneSuite(base)
		// Add a listing-time title exclusion that falsely drops wanted
		// "Backend ML Systems Engineer" postings before ledger ingestion.
		mut.Exclude.Titles = append(mut.Exclude.Titles, "backend ml systems")
		sc, err := Run(context.Background(), mut, RunOptions{})
		if err != nil {
			t.Fatalf("Run: %v", err)
		}
		// Before implementing listing prefiltering in Stage 1 + BuildDropRecallWithPrefilter,
		// these wanted postings are still ingested and dropped in the ledger (or never prefiltered).
		// Check that prefilter actually ran (zero OpenRouter requests for dropped postings) AND
		// drop_recall breached.
		if sc.Passed {
			t.Fatalf("expected gate to FAIL on prefilter false drop, but passed (metrics=%d)", sc.TotalMetrics)
		}
		if !slices.Contains(breachedNames(sc), "drop_recall") {
			t.Fatalf("expected drop_recall to breach on prefilter false drop, got breaches=%v", breachedNames(sc))
		}
		if sc.Wire.OpenRouterRequests >= int64(len(mut.TriagePostings)) {
			t.Fatalf("expected prefilter-dropped postings to skip OpenRouter, got %d requests for %d postings",
				sc.Wire.OpenRouterRequests, len(mut.TriagePostings))
		}
	})

	t.Run("tail_overconfidence_breaches_log_loss", func(t *testing.T) {
		mut := cloneSuite(base)
		// Plant extreme tail overconfidence (p=0.9999) on 6 unwanted postings with
		// positive readings: Brier barely moves (~+0.03), but log-loss spikes.
		planted := 0
		for i := range mut.GoldenPostings {
			g := &mut.GoldenPostings[i]
			if g.WouldApply == "no" && (g.RoleFit == "strong_fit" || g.RoleFit == "partial_fit") && g.RoleFitP != nil {
				extreme := 0.9999
				g.RoleFitP = &extreme
				if g.DomainFit == "strong_fit" || g.DomainFit == "partial_fit" {
					g.DomainFitP = &extreme
				}
				planted++
				if planted >= 6 {
					break
				}
			}
		}
		if planted == 0 {
			t.Fatal("failed to plant tail overconfidence on any golden posting")
		}
		sc, err := Run(context.Background(), mut, RunOptions{})
		if err != nil {
			t.Fatalf("Run: %v", err)
		}
		breaches := breachedNames(sc)
		if sc.Passed || !slices.Contains(breaches, "role_fit_log_loss") {
			t.Fatalf("expected role_fit_log_loss breach on tail overconfidence (planted=%d), passed=%v breaches=%v",
				planted, sc.Passed, breaches)
		}
	})

	t.Run("small_sample_point_pass_breaches_ci_bound", func(t *testing.T) {
		mut := cloneSuite(base)
		// Keep only 8 surviving triage postings with role_fit labels where 7/8 = 0.875 >= 0.85
		// (point estimate passes!), while Wilson 95% lower bound is 0.529 < 0.85 (ci_bound fails!).
		keptLabels := 0
		wrongPlanted := false
		for i := range mut.TriagePostings {
			p := &mut.TriagePostings[i]
			if p.TriageLabels == nil {
				continue
			}
			if _, ok := p.TriageLabels["role_fit"]; !ok {
				continue
			}
			if p.ExpectedDrop || p.ExpectedStatus == "unsure" {
				delete(p.TriageLabels, "role_fit")
				continue
			}
			if keptLabels < 8 {
				keptLabels++
				if !wrongPlanted && p.OpenRouterWire != nil && p.OpenRouterWire.Answers != nil {
					// Make 1 of the 8 wrong (partial_fit instead of strong_fit, keeping posting alive).
					if p.TriageLabels["role_fit"] == "strong_fit" {
						p.OpenRouterWire.Answers["role_fit"] = OpenRouterSlotWire{
							Choice:        "partial_fit",
							Probabilities: map[string]float64{"partial_fit": 0.92, "strong_fit": 0.08},
						}
						wrongPlanted = true
					}
				}
			} else {
				delete(p.TriageLabels, "role_fit")
			}
		}
		if keptLabels != 8 || !wrongPlanted {
			t.Fatalf("setup failed: keptLabels=%d wrongPlanted=%v", keptLabels, wrongPlanted)
		}
		sc, err := Run(context.Background(), mut, RunOptions{})
		if err != nil {
			t.Fatalf("Run: %v", err)
		}
		var roleAcc *MetricResult
		for _, st := range sc.Stages {
			for i := range st.Metrics {
				if st.Metrics[i].Name == "slot_accuracy_role_fit" {
					roleAcc = &st.Metrics[i]
				}
			}
		}
		if roleAcc == nil {
			t.Fatal("missing slot_accuracy_role_fit metric")
		}
		if roleAcc.Value < roleAcc.Threshold {
			t.Fatalf("setup error: point value %.4f < threshold %.4f (need point pass + CI breach)", roleAcc.Value, roleAcc.Threshold)
		}
		if roleAcc.Passed {
			t.Fatalf("expected slot_accuracy_role_fit to FAIL on 95%% CI bound despite point value %.4f >= %.4f",
				roleAcc.Value, roleAcc.Threshold)
		}
	})
}
