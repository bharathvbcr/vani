package rankfit

import (
	"fmt"
	"math"
	"testing"

	"github.com/bharathvbcr/Vani/internal/eval"
	"github.com/bharathvbcr/Vani/internal/jobinsight"
	"github.com/bharathvbcr/Vani/internal/posting"
)

// TestDrawPoolInvariantToLedgerChurn verifies that sampled items carrying
// DrawPool keep identical post-stratified item weights and held-out accuracy
// even when current ledger pool counts (Options.PoolCounts) shift dramatically
// between audit draw and rankfit, while historical items without DrawPool
// continue falling back to Options.PoolCounts.
func TestDrawPoolInvariantToLedgerChurn(t *testing.T) {
	t.Parallel()
	scored := stratumWorld("sc", 61, 200, scoredShares)
	dropped := stratumWorld("dr", 62, 120, droppedShares)
	var items []Item
	for _, it := range scored {
		it.Source = "decile:5"
		it.PSelect = 0.05
		it.DrawPool = 5000
		items = append(items, it)
	}
	for _, it := range dropped {
		it.Source = "dropped:title:role_fit"
		it.PSelect = 0.2
		it.DrawPool = 1000
		items = append(items, it)
	}
	idx := make([]int, len(items))
	for i := range idx {
		idx[i] = i
	}
	poolsBefore := map[string]int{eval.CellKept: 5000, "dropped:title:role_fit": 1000}
	poolsAfterChurn := map[string]int{eval.CellKept: 200, "dropped:title:role_fit": 90000}
	poolsZeroed := map[string]int{eval.CellKept: 0, "dropped:title:role_fit": 0}

	wBefore, skBefore := computeItemWeights(items, idx, poolsBefore, DefaultMarkWeight, DefaultPassedWeight)
	wAfter, skAfter := computeItemWeights(items, idx, poolsAfterChurn, DefaultMarkWeight, DefaultPassedWeight)
	wZeroed, skZeroed := computeItemWeights(items, idx, poolsZeroed, DefaultMarkWeight, DefaultPassedWeight)
	if skBefore != 0 || skAfter != 0 || skZeroed != 0 {
		t.Fatalf("unexpected ZeroPoolSkipped: before=%d after=%d zeroed=%d", skBefore, skAfter, skZeroed)
	}
	for i := range items {
		if wBefore[i] != wAfter[i] || wBefore[i] != wZeroed[i] {
			t.Fatalf("item %d weight drifted under ledger churn: before=%v after=%v zeroed=%v", i, wBefore[i], wAfter[i], wZeroed[i])
		}
	}

	base := jobinsight.DefaultWeights()
	resBefore, err := Fit(items, base, Options{Seed: 1, PoolCounts: poolsBefore})
	if err != nil {
		t.Fatal(err)
	}
	resAfter, err := Fit(items, base, Options{Seed: 1, PoolCounts: poolsAfterChurn})
	if err != nil {
		t.Fatal(err)
	}
	if resBefore.FitAccuracy != resAfter.FitAccuracy || resBefore.HandAccuracy != resAfter.HandAccuracy ||
		resBefore.TrainNEff != resAfter.TrainNEff || resBefore.HeldOutNEff != resAfter.HeldOutNEff ||
		resBefore.GainLo != resAfter.GainLo || resBefore.GainHi != resAfter.GainHi {
		t.Fatalf("Fit drifted under ledger churn: before=%+v after=%+v", resBefore, resAfter)
	}

	// Historical items without DrawPool still fall back to Options.PoolCounts.
	hist := make([]Item, len(items))
	copy(hist, items)
	for i := range hist {
		hist[i].DrawPool = 0
	}
	whBefore, _ := computeItemWeights(hist, idx, poolsBefore, DefaultMarkWeight, DefaultPassedWeight)
	whAfter, _ := computeItemWeights(hist, idx, poolsAfterChurn, DefaultMarkWeight, DefaultPassedWeight)
	if whBefore[0] == whAfter[0] {
		t.Fatalf("historical items without DrawPool should respond to Options.PoolCounts fallback")
	}
}

// TestStrataBootstrapIntervalsPopulatedForAllStrata verifies that every
// non-empty held-out stratum (scored, dropped, mixed, unstratified) receives a
// finite 95% item-level bootstrap interval and that scored's interval matches
// FitResult.ScoredGainLo / ScoredGainHi.
func TestStrataBootstrapIntervalsPopulatedForAllStrata(t *testing.T) {
	t.Parallel()
	scored := stratumWorld("sc", 31, 400, scoredShares)
	dropped := stratumWorld("dr", 32, 300, droppedShares)
	unstrat := stratumWorld("un", 33, 200, scoredShares)
	var all []Item
	for _, it := range scored {
		it.Source, it.PSelect = "decile:5", 0.1
		all = append(all, it)
	}
	for _, it := range dropped {
		it.Source, it.PSelect = "dropped:title:role_fit", 0.5
		all = append(all, it)
	}
	for _, it := range unstrat {
		it.Source, it.PSelect = "", 0
		all = append(all, it)
	}

	base := jobinsight.DefaultWeights()
	res1, err := Fit(all, base, Options{Seed: 3})
	if err != nil {
		t.Fatal(err)
	}
	res2, err := Fit(all, base, Options{Seed: 3})
	if err != nil {
		t.Fatal(err)
	}
	byName := map[string]StratumAccuracy{}
	for _, s := range res1.Strata {
		byName[s.Stratum] = s
	}
	for _, name := range []string{StratumScored, StratumDropped, pairMixed, pairUnstratified} {
		s, ok := byName[name]
		if !ok || s.Pairs == 0 {
			t.Fatalf("missing stratum %q in %+v", name, res1.Strata)
		}
		if s.Items < 2 {
			t.Errorf("stratum %q: Items=%d, want >= 2", name, s.Items)
		}
		if math.IsNaN(s.GainLo) || math.IsInf(s.GainLo, 0) || math.IsNaN(s.GainHi) || math.IsInf(s.GainHi, 0) {
			t.Errorf("stratum %q: non-finite gain interval [%v, %v]", name, s.GainLo, s.GainHi)
		}
		if s.GainLo > s.GainHi {
			t.Errorf("stratum %q: GainLo %v > GainHi %v", name, s.GainLo, s.GainHi)
		}
		pointGain := s.FitAccuracy - s.HandAccuracy
		if !(s.GainLo <= pointGain+1e-9 && pointGain <= s.GainHi+1e-9) {
			t.Errorf("stratum %q: point gain %.4f outside CI [%.4f, %.4f]", name, pointGain, s.GainLo, s.GainHi)
		}
		// Deterministic across runs.
		s2, _ := res2.Stratum(name)
		if s != s2 {
			t.Errorf("stratum %q not deterministic: %+v vs %+v", name, s, s2)
		}
	}
	sc := byName[StratumScored]
	if sc.GainLo != res1.ScoredGainLo || sc.GainHi != res1.ScoredGainHi || sc.Items != res1.ScoredItems {
		t.Errorf("scored stratum (%+v) inconsistent with FitResult (lo=%v hi=%v items=%d)",
			sc, res1.ScoredGainLo, res1.ScoredGainHi, res1.ScoredItems)
	}
}

// TestPlattSplitIsolatesUsesP verifies that usesP is determined strictly from
// the training split: test postings carrying valid P must not flip usesP from
// false to true when training postings have no P (or fewer than half).
func TestPlattSplitIsolatesUsesP(t *testing.T) {
	t.Parallel()
	const seed = 7
	const holdout = 30
	// Construct 200 distinct postings:
	// - Training postings: 40% have valid varied P (<= 50%, so train alone has usesP=false),
	//   60% have no P.
	// - Held-out test postings: 100% have valid varied P.
	// Across all 200 postings combined, valid P share is ~58% > 50%, which
	// leaked usesP=true when plattData ran before splitting.
	var samples []PlattSample
	trainIdx := 0
	for i := range 200 {
		k := posting.Key(fmt.Sprintf("gh:leak:%03d", i))
		isTest := heldOut(string(k), seed, holdout)
		if isTest {
			p := 0.2
			if i%2 == 0 {
				p = 0.9
			}
			samples = append(samples, PlattSample{Key: k, Slot: "role_fit", P: p, HasP: true, Correct: i%2 == 0})
		} else {
			hasP := trainIdx%5 < 2 // 40% of train postings have P
			trainIdx++
			p := 0.0
			if hasP {
				p = 0.2
				if i%2 == 0 {
					p = 0.9
				}
			}
			samples = append(samples, PlattSample{Key: k, Slot: "role_fit", P: p, HasP: hasP, Correct: i%2 == 0})
		}
	}
	fit, err := FitPlattWithOptions("leak-check", samples, PlattOptions{
		Ridge:      DefaultPlattRidge,
		Seed:       seed,
		HoldoutPct: holdout,
	})
	if err != nil {
		t.Fatal(err)
	}
	if fit.TrainPostings != trainIdx {
		t.Fatalf("usesP leaked from test split: TrainPostings=%d, want %d", fit.TrainPostings, trainIdx)
	}
	// Because fullCal sees >50% valid P while trainCal has usesP=false,
	// fullCal drifts on UsesP and must be flagged and fall back to trainCal.
	if !fit.RefitDrifted || fit.Calibration.UsesP {
		t.Fatalf("expected RefitDrifted=true and fallback to UsesP=false, got %+v", fit)
	}

	fb, _, err := FitPlattFallback("leak-check-fb", samples, PlattOptions{
		Ridge:      DefaultPlattRidge,
		Seed:       seed,
		HoldoutPct: holdout,
	})
	if err != nil {
		t.Fatal(err)
	}
	if fb.TrainPostings != trainIdx {
		t.Fatalf("FitPlattFallback usesP leaked: TrainPostings=%d, want %d", fb.TrainPostings, trainIdx)
	}
}

// TestPlattRejectsNoisySmallSampleDelta verifies that a synthetic curve with a
// tiny positive held-out Brier and log-loss delta whose 95% posting-level
// bootstrap CI crosses 0 is rejected by FitPlattWithOptions and FitPlattFallback.
func TestPlattRejectsNoisySmallSampleDelta(t *testing.T) {
	t.Parallel()
	// Raw p = 0.88, true accuracy = 0.80 over 120 postings (~35 held out):
	// point held-out Brier and log-loss are both slightly lower than baseline,
	// so bare scalar checks would accept it, but the 95% posting-level
	// bootstrap CI crosses 0 and must reject it.
	var samples []PlattSample
	for i := range 120 {
		k := posting.Key(fmt.Sprintf("gh:noise:%03d", i))
		samples = append(samples, PlattSample{
			Key:     k,
			Slot:    "role_fit",
			P:       0.88,
			HasP:    true,
			Correct: i%5 != 0, // 80% accuracy vs 88% raw p
		})
	}
	fit, err := FitPlattWithOptions("noise-backend", samples, PlattOptions{
		Ridge:      DefaultPlattRidge,
		Seed:       1,
		HoldoutPct: 30,
	})
	if err != nil {
		t.Fatal(err)
	}
	if fit.HeldOut.Resamples != BootstrapResamples {
		t.Fatalf("expected Resamples=%d, got %d", BootstrapResamples, fit.HeldOut.Resamples)
	}
	if !(fit.HeldOut.HeldOutBrier < fit.HeldOut.BaselineBrier && fit.HeldOut.HeldOutLogLoss < fit.HeldOut.BaselineLogLoss) {
		t.Fatalf("test setup expected positive point delta to exercise bootstrap gate: %+v", fit.HeldOut)
	}
	if fit.HeldOut.BrierGainLo > 0 && fit.HeldOut.LogLossGainLo > 0 {
		t.Fatalf("test setup expected bootstrap CI crossing 0: %+v", fit.HeldOut)
	}
	if fit.Beats() {
		t.Fatalf("noisy small-delta calibration should be rejected by bootstrap gate: %+v", fit.HeldOut)
	}
	if fit.NoGainReason() == "" {
		t.Error("expected non-empty NoGainReason")
	}

	fb, _, err := FitPlattFallback("noise-backend", samples, PlattOptions{
		Ridge:      DefaultPlattRidge,
		Seed:       1,
		HoldoutPct: 30,
	})
	if err != nil {
		t.Fatal(err)
	}
	if fb.Beats() {
		t.Fatalf("noisy fallback should be rejected by bootstrap gate: %+v", fb.HeldOut)
	}
}

// TestPlattRefitDriftBlocked verifies that when test postings shift the
// full-data refit far from trainCal, fitPlattCore blocks the drifted fullCal,
// flags RefitDrifted, and falls back to trainCal.
func TestPlattRefitDriftBlocked(t *testing.T) {
	t.Parallel()
	const seed = 11
	const holdout = 30
	// Training postings: p=0.95 with 90% accuracy.
	// Held-out test postings: p=0.95 with 5% accuracy (wildly shifted distribution).
	// fullCal shifts B down by > 1.0 from trainCal.
	var samples []PlattSample
	for i := range 160 {
		k := posting.Key(fmt.Sprintf("gh:drift:%03d", i))
		isTest := heldOut(string(k), seed, holdout)
		correct := i%10 != 0 // 90% on train
		if isTest {
			correct = i%20 == 0 // 5% on test
		}
		samples = append(samples, PlattSample{
			Key:     k,
			Slot:    "role_fit",
			P:       0.95,
			HasP:    true,
			Correct: correct,
		})
	}
	var trainOnly []PlattSample
	for _, s := range samples {
		if !heldOut(string(s.Key), seed, holdout) {
			trainOnly = append(trainOnly, s)
		}
	}
	trainCal, err := fitPlattCalibration("expected-train", trainOnly, DefaultPlattRidge)
	if err != nil {
		t.Fatal(err)
	}

	fit, err := FitPlattWithOptions("drift-backend", samples, PlattOptions{
		Ridge:      DefaultPlattRidge,
		Seed:       seed,
		HoldoutPct: holdout,
	})
	if err != nil {
		t.Fatal(err)
	}
	if !fit.RefitDrifted {
		t.Fatalf("expected RefitDrifted=true for drifted fullCal")
	}
	if math.Abs(fit.Calibration.B-trainCal.B) > 1e-9 || math.Abs(fit.Calibration.A-trainCal.A) > 1e-9 || fit.Calibration.UsesP != trainCal.UsesP {
		t.Fatalf("drifted fullCal was not blocked: got %+v, want fallback to trainCal %+v", fit.Calibration, trainCal)
	}
}
