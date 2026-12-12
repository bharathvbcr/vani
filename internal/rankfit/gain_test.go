package rankfit

import (
	"errors"
	"math"
	"strings"
	"testing"

	"github.com/bharathvbcr/Vani/internal/eval"
	"github.com/bharathvbcr/Vani/internal/jobinsight"
	"github.com/bharathvbcr/Vani/internal/posting"
)

// A planted gain: the result carries the held-out n and an interval that
// brackets the point gain and clears 0.
func TestPlantedGainCarriesNAndInterval(t *testing.T) {
	t.Parallel()
	res, err := Fit(world(1, 1200, 400), jobinsight.DefaultWeights(), Options{Seed: 1})
	if err != nil {
		t.Fatal(err)
	}
	gain := res.FitAccuracy - res.HandAccuracy
	t.Logf("n=%d gain %.4f interval [%.4f, %.4f] over %d resamples", res.HeldOutPairs, gain, res.GainLo, res.GainHi, res.Resamples)
	if !res.Beats() {
		t.Fatalf("a clear planted gain is not a win: %s", res.NoGainReason())
	}
	if res.HeldOutPairs < MinHeldOutPairs || res.Resamples != BootstrapResamples {
		t.Errorf("n %d, resamples %d", res.HeldOutPairs, res.Resamples)
	}
	if !(res.GainLo > 0) || !(res.GainLo <= gain && gain <= res.GainHi) {
		t.Errorf("interval [%.4f, %.4f] does not clear 0 and hold the gain %.4f", res.GainLo, res.GainHi, gain)
	}
}

// The gate's own boundaries, on a hand-built result.
func TestBeatsBoundaries(t *testing.T) {
	t.Parallel()
	ok := FitResult{HeldOutPairs: MinHeldOutPairs, GainLo: 0.001, GainHi: 0.05, Resamples: BootstrapResamples}
	if !ok.Beats() || ok.NoGainReason() != "" {
		t.Fatalf("baseline should win: %s", ok.NoGainReason())
	}
	for name, mutate := range map[string]func(*FitResult){
		"n one short":         func(r *FitResult) { r.HeldOutPairs = MinHeldOutPairs - 1 },
		"lower end exactly 0": func(r *FitResult) { r.GainLo = 0 },
		"lower end negative":  func(r *FitResult) { r.GainLo = -0.001 },
		"lower end NaN":       func(r *FitResult) { r.GainLo = math.NaN() },
		"never evaluated":     func(r *FitResult) { r.Resamples = 0 },
		"scored one short": func(r *FitResult) {
			r.Stratified, r.ScoredPairs = true, MinScoredStratumPairs-1
		},
	} {
		r := ok
		mutate(&r)
		if r.Beats() || r.NoGainReason() == "" {
			t.Errorf("%s: still beats", name)
		}
	}

	stratOK := FitResult{
		HeldOutPairs: 120, // below MinHeldOutPairs, allowed because stratified gates on scored stratum
		GainLo:       -0.02,
		GainHi:       0.04, // pooled interval spans 0, allowed because scored clears 0
		Resamples:    BootstrapResamples,
		Stratified:   true,
		ScoredPairs:  MinScoredStratumPairs,
		Strata: []StratumAccuracy{
			{Stratum: StratumScored, Pairs: MinScoredStratumPairs, FitAccuracy: 0.65, HandAccuracy: 0.60, GainLo: 0.001, GainHi: 0.05},
			{Stratum: StratumMixed, Pairs: MinDiagnosticStratumPairs, FitAccuracy: 0.56, HandAccuracy: 0.60, GainLo: -0.08, GainHi: 0.01},
			{Stratum: StratumDropped, Pairs: MinDiagnosticStratumPairs, FitAccuracy: 0.55, HandAccuracy: 0.60, GainLo: -0.09, GainHi: 0.01},
		},
	}
	if !stratOK.Beats() {
		t.Fatalf("stratified baseline at floor should win: %s", stratOK.NoGainReason())
	}
	for name, tc := range map[string]struct {
		mutate   func(*FitResult)
		wantPart string
	}{
		"missing scored stratum": {
			func(r *FitResult) { r.Strata = []StratumAccuracy{r.Strata[1], r.Strata[2]} },
			"scored-stratum",
		},
		"scored stratum pairs short": {
			func(r *FitResult) { r.Strata[0].Pairs = MinScoredStratumPairs - 1 },
			"scored-stratum",
		},
		"scored GainLo exactly 0": {
			func(r *FitResult) { r.Strata[0].GainLo = 0 },
			"scored-stratum",
		},
		"scored GainLo negative": {
			func(r *FitResult) { r.Strata[0].GainLo = -0.001 },
			"scored-stratum",
		},
		"scored GainLo NaN": {
			func(r *FitResult) { r.Strata[0].GainLo = math.NaN() },
			"scored-stratum",
		},
		"duplicate stratum": {
			func(r *FitResult) { r.Strata = append(r.Strata, r.Strata[0]) },
			"duplicate",
		},
		"mixed diagnostic regression": {
			func(r *FitResult) { r.Strata[1].FitAccuracy = r.Strata[1].HandAccuracy - MaxDiagnosticStratumDrop - 0.001 },
			StratumMixed,
		},
		"dropped diagnostic regression": {
			func(r *FitResult) { r.Strata[2].FitAccuracy = r.Strata[2].HandAccuracy - MaxDiagnosticStratumDrop - 0.001 },
			StratumDropped,
		},
		"mixed diagnostic NaN": {
			func(r *FitResult) { r.Strata[1].FitAccuracy = math.NaN() },
			StratumMixed,
		},
	} {
		r := stratOK
		r.Strata = append([]StratumAccuracy(nil), stratOK.Strata...)
		tc.mutate(&r)
		reason := r.NoGainReason()
		if r.Beats() || !strings.Contains(reason, tc.wantPart) {
			t.Errorf("%s: beats=%v reason=%q, want failure containing %q", name, r.Beats(), reason, tc.wantPart)
		}
	}

	// Diagnostic strata below MinDiagnosticStratumPairs do not block a genuine scored gain.
	smallDiag := stratOK
	smallDiag.Strata = append([]StratumAccuracy(nil), stratOK.Strata...)
	smallDiag.Strata[1].Pairs = MinDiagnosticStratumPairs - 1
	smallDiag.Strata[1].FitAccuracy = 0.20
	smallDiag.Strata[2].Pairs = MinDiagnosticStratumPairs - 1
	smallDiag.Strata[2].FitAccuracy = 0.20
	if !smallDiag.Beats() {
		t.Errorf("small diagnostic strata blocked scored gain: %s", smallDiag.NoGainReason())
	}

	if (FitResult{}).Beats() {
		t.Error("the zero FitResult beats")
	}
}

// Per-stratum bootstrap intervals are populated, finite, ordered, and deterministic.
func TestStratumBootstrapIntervalsArePopulatedAndDeterministic(t *testing.T) {
	t.Parallel()
	scored := stratumWorld("sc", 31, 3000, scoredShares)
	dropped := stratumWorld("dr", 32, 3000, droppedShares)
	sample := sampleStrata(7, scored, dropped, 0.1, 1.0)
	a, err := Fit(sample, jobinsight.DefaultWeights(), Options{Seed: 3})
	if err != nil {
		t.Fatal(err)
	}
	b, err := Fit(sample, jobinsight.DefaultWeights(), Options{Seed: 3})
	if err != nil {
		t.Fatal(err)
	}
	if len(a.Strata) != len(b.Strata) || len(a.Strata) < 3 {
		t.Fatalf("strata len %d vs %d", len(a.Strata), len(b.Strata))
	}
	for i := range a.Strata {
		sa, sb := a.Strata[i], b.Strata[i]
		if sa != sb {
			t.Fatalf("stratum %s not deterministic: %+v vs %+v", sa.Stratum, sa, sb)
		}
		if !finiteAll(sa.GainLo, sa.GainHi) || !(sa.GainLo <= sa.GainHi) {
			t.Errorf("stratum %s invalid interval [%v, %v]", sa.Stratum, sa.GainLo, sa.GainHi)
		}
		gain := sa.FitAccuracy - sa.HandAccuracy
		if !(sa.GainLo <= gain+1e-9 && gain <= sa.GainHi+1e-9) {
			t.Errorf("stratum %s interval [%.4f, %.4f] does not hold point gain %.4f", sa.Stratum, sa.GainLo, sa.GainHi, gain)
		}
	}
}

// Stratified primary-gate isolation via evaluateHeldOut:
// 1. Strong dropped gains with a scored regression fail Beats() even when the pooled interval clears 0.
// 2. Genuine scored gains with noisy dropped pairs pulling the pooled interval across 0 still pass Beats()
//    when diagnostic strata remain within MaxDiagnosticStratumDrop.
// 3. Severe dropped regression fails Beats() with a message naming the dropped stratum.
func TestStratifiedGateScoredPrimaryAndDroppedIsolation(t *testing.T) {
	t.Parallel()
	base := jobinsight.DefaultWeights()
	b := blendOf(base)
	hand := SharesOf(base).Array()

	// Build a held-out set where fitted favours Coverage heavily over Fit.
	fitted := hand
	fitted[PartCoverage] = 0.85
	fitted[PartFit] = 0.02

	makeItem := func(key, src string, p float64, grade int, fitVal, covVal float64) Item {
		it := Item{Key: key, Source: src, PSelect: p, Grade: grade, Judged: true, Gate: 0.9, Fresh: 0.9}
		it.Present[PartFit], it.Known[PartFit], it.Conf[PartFit], it.Value[PartFit] = true, true, 1, fitVal
		it.Present[PartCoverage], it.Known[PartCoverage], it.Conf[PartCoverage], it.Value[PartCoverage] = true, true, 1, covVal
		return it
	}

	evalItems := func(items []Item) FitResult {
		t.Helper()
		var by grades
		testItems := make([]int, len(items))
		for i, it := range items {
			by[it.Grade] = append(by[it.Grade], i)
			testItems[i] = i
		}
		test := by.sample(1<<30, 0)
		ev, err := evaluateHeldOut(items, testItems, test, b, fitted, hand, 1)
		if err != nil {
			t.Fatal(err)
		}
		return FitResult{
			FitAccuracy: ev.fit, HandAccuracy: ev.hand,
			HeldOutPairs: ev.pairs, HeldOutItems: ev.items,
			GainLo: ev.gainLo, GainHi: ev.gainHi, Resamples: ev.bootstrapSamples,
			Strata: ev.strata, ScoredPairs: ev.scoredPairs, ScoredItems: ev.scoredItems,
			Stratified: ev.stratified,
		}
	}

	// Case 1: dropped has strong positive gain (coverage predicts grade) and huge HT weight,
	// while scored regresses (fit predicts grade, opposite of coverage).
	// Pooled GainLo > 0, yet stratified Beats() must fail on StratumScored.
	var case1 []Item
	for i := range 20 {
		g := GradeNo
		fitV, covV := 0.2, 0.8
		if i%2 == 0 {
			g = GradeYes
			fitV, covV = 0.8, 0.2 // hand (higher Fit) wins, fitted (higher Coverage) loses
		}
		case1 = append(case1, makeItem("sc:"+string(rune('a'+i)), "decile:5", 1.0, g, fitV, covV))
	}
	for i := range 40 {
		g := GradeNo
		fitV, covV := 0.8, 0.2
		if i%2 == 0 {
			g = GradeYes
			fitV, covV = 0.2, 0.8 // fitted (higher Coverage) wins strongly
		}
		case1 = append(case1, makeItem("dr:"+string(rune('a'+i)), "dropped:t:role_fit", 0.05, g, fitV, covV))
	}
	r1 := evalItems(case1)
	if !(r1.GainLo > 0) {
		t.Fatalf("case1 setup: expected pooled GainLo > 0, got [%.4f, %.4f]", r1.GainLo, r1.GainHi)
	}
	if r1.Beats() || !strings.Contains(r1.NoGainReason(), "scored-stratum") {
		t.Errorf("case1: scored regression with strong dropped gain beat gate: beats=%v reason=%q strata=%+v", r1.Beats(), r1.NoGainReason(), r1.Strata)
	}

	// Case 2: scored has strong positive gain (coverage predicts grade), while dropped has
	// high-weight neutral/slightly noisy pairs (both fitted and hand tie on dropped) so pooled
	// interval spans 0, yet diagnostic strata do not regress -> must pass Beats().
	var case2 []Item
	for i := range 24 {
		g := GradeNo
		fitV, covV := 0.8, 0.2
		if i%2 == 0 {
			g = GradeYes
			fitV, covV = 0.2, 0.8 // fitted wins on scored
		}
		case2 = append(case2, makeItem("sc:"+string(rune('a'+i)), "decile:5", 1.0, g, fitV, covV))
	}
	// Dropped items: half favour fitted slightly, half favour hand slightly, with tiny PSelect
	// so dropped variance dominates pooled bootstrap and pulls pooled GainLo <= 0 while dropped
	// accuracy stays equal to hand (0 drop <= MaxDiagnosticStratumDrop).
	for i := range 20 {
		g := GradeNo
		if i%2 == 0 {
			g = GradeYes
		}
		var fitV, covV float64
		if i < 10 {
			if g == GradeYes {
				fitV, covV = 0.2, 0.8
			} else {
				fitV, covV = 0.8, 0.2
			}
		} else {
			if g == GradeYes {
				fitV, covV = 0.8, 0.2
			} else {
				fitV, covV = 0.2, 0.8
			}
		}
		case2 = append(case2, makeItem("dr:"+string(rune('a'+i)), "dropped:t:role_fit", 0.01, g, fitV, covV))
	}
	r2 := evalItems(case2)
	if r2.GainLo > 0 {
		t.Fatalf("case2 setup: expected noisy dropped pairs to pull pooled GainLo <= 0, got [%.4f, %.4f]", r2.GainLo, r2.GainHi)
	}
	if !r2.Beats() {
		t.Errorf("case2: genuine scored gain with noisy dropped pairs failed gate: %s (strata=%+v)", r2.NoGainReason(), r2.Strata)
	}

	// Case 3: scored gains strongly, but dropped regresses severely -> fails naming "dropped".
	var case3 []Item
	for i := range 24 {
		g := GradeNo
		fitV, covV := 0.8, 0.2
		if i%2 == 0 {
			g = GradeYes
			fitV, covV = 0.2, 0.8
		}
		case3 = append(case3, makeItem("sc:"+string(rune('a'+i)), "decile:5", 0.5, g, fitV, covV))
	}
	for i := range 24 {
		g := GradeNo
		fitV, covV := 0.2, 0.8
		if i%2 == 0 {
			g = GradeYes
			fitV, covV = 0.8, 0.2 // severe regression on dropped
		}
		case3 = append(case3, makeItem("dr:"+string(rune('a'+i)), "dropped:t:role_fit", 0.5, g, fitV, covV))
	}
	r3 := evalItems(case3)
	if r3.Beats() || !strings.Contains(r3.NoGainReason(), StratumDropped) {
		t.Errorf("case3: severe dropped regression did not fail naming dropped: beats=%v reason=%q strata=%+v", r3.Beats(), r3.NoGainReason(), r3.Strata)
	}
}

// The strata the audit draws (scored deciles, dropped classes) are reported
// apart, and a held-out set with no scored pair cannot win, however well the
// dropped pairs go.
func TestHeldOutAccuracyIsReportedPerStratum(t *testing.T) {
	t.Parallel()
	scored := stratumWorld("sc", 31, 3000, scoredShares)
	dropped := stratumWorld("dr", 32, 3000, droppedShares)
	sample := sampleStrata(7, scored, dropped, 0.1, 1.0)
	res, err := Fit(sample, jobinsight.DefaultWeights(), Options{Seed: 1})
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]StratumAccuracy{}
	total := 0
	for _, s := range res.Strata {
		got[s.Stratum] = s
		total += s.Pairs
	}
	for _, name := range []string{StratumScored, StratumDropped, "mixed"} {
		if got[name].Pairs == 0 {
			t.Errorf("no %s pairs in %+v", name, res.Strata)
		}
	}
	if total != res.HeldOutPairs || !res.Stratified || res.ScoredPairs != got[StratumScored].Pairs {
		t.Errorf("strata hold %d pairs, scored %d; result %d pairs, scored %d, stratified %v", total, got[StratumScored].Pairs, res.HeldOutPairs, res.ScoredPairs, res.Stratified)
	}

	onlyDropped := stratumWorld("d1", 41, 1500, droppedShares)
	for i := range onlyDropped {
		onlyDropped[i].Source, onlyDropped[i].PSelect = "dropped:title:role_fit", 0.5
	}
	one, err := Fit(onlyDropped, jobinsight.DefaultWeights(), Options{Seed: 1})
	if err != nil {
		t.Fatal(err)
	}
	if one.ScoredPairs != 0 || len(one.Strata) != 1 || one.Strata[0].Stratum != StratumDropped {
		t.Fatalf("single stratum: %+v", one.Strata)
	}
	if one.Beats() || !strings.Contains(one.NoGainReason(), "scored-stratum") {
		t.Errorf("a held-out set of dropped postings alone won: %s", one.NoGainReason())
	}
}

// PSelect is validated where it enters: Targets and Fit refuse NaN, 0,
// negative, infinite and above 1, and take 1 and a tiny positive value.
func TestPSelectIsValidatedAtTheBoundary(t *testing.T) {
	t.Parallel()
	bad := map[string]float64{"NaN": math.NaN(), "zero": 0, "negative": -0.1, "above one": 1.0000001, "+Inf": math.Inf(1), "-Inf": math.Inf(-1)}
	for name, p := range bad {
		labels := map[posting.Key]eval.Entry{"gh:a:x": {Labels: map[string]string{eval.WouldApply: "yes"}, Source: "decile:3", PSelect: p}}
		if _, _, err := Targets(labels, nil, nil); err == nil || !strings.Contains(err.Error(), "p_select") {
			t.Errorf("Targets accepted %s: %v", name, err)
		}
		w := world(10, 400, 200)
		w[3].Source, w[3].PSelect = "decile:3", p
		if _, err := Fit(w, jobinsight.DefaultWeights(), Options{Seed: 1}); err == nil || errors.As(err, new(*NotRunError)) {
			t.Errorf("Fit accepted %s: %v", name, err)
		}
	}
	for name, p := range map[string]float64{"one": 1, "tiny": 1e-9, "half": 0.5} {
		labels := map[posting.Key]eval.Entry{"gh:a:x": {Labels: map[string]string{eval.WouldApply: "yes"}, Source: "dropped:t:role_fit", PSelect: p}}
		got, _, err := Targets(labels, nil, nil)
		if err != nil || got["gh:a:x"].PSelect != p || got["gh:a:x"].Source != "dropped:t:role_fit" {
			t.Errorf("Targets refused or lost %s: %+v, %v", name, got, err)
		}
		w := world(10, 400, 200)
		w[3].Source, w[3].PSelect = "decile:3", p
		if _, err := Fit(w, jobinsight.DefaultWeights(), Options{Seed: 1}); err != nil {
			t.Errorf("Fit refused %s: %v", name, err)
		}
	}
	// A manual label and a mark carry no probability, and weigh 1.
	labels := map[posting.Key]eval.Entry{"gh:a:m": {Labels: map[string]string{eval.WouldApply: "no"}, Source: eval.SourceManual}}
	if got, _, err := Targets(labels, nil, nil); err != nil || got["gh:a:m"].PSelect != 0 {
		t.Errorf("manual label: %+v, %v", got, err)
	}
	w := world(10, 400, 200)
	w[3].PSelect = 0.5 // a probability with no stratum
	if _, err := Fit(w, jobinsight.DefaultWeights(), Options{Seed: 1}); err == nil {
		t.Error("a p_select without a sampling stratum was accepted")
	}
	if it := (&Item{Source: "decile:1", PSelect: 0.25}); it.weight() != 4 {
		t.Errorf("weight %v, want 4", it.weight())
	}
	if it := (&Item{}); it.weight() != 1 {
		t.Errorf("unsampled weight %v, want 1", it.weight())
	}
}

// Adversarial held-out sets: all ties, nothing, and too many pairs.
func TestHeldOutAdversarialInputs(t *testing.T) {
	t.Parallel()
	base := jobinsight.DefaultWeights()

	// Every posting scores the same: both share sets tie every pair, the gain
	// is exactly 0, and it cannot win.
	tied := world(20, 600, 300)
	for i := range tied {
		tied[i].Value, tied[i].Known, tied[i].Present, tied[i].Conf = [NumParts]float64{}, [NumParts]bool{}, [NumParts]bool{}, [NumParts]float64{}
		tied[i].Gate, tied[i].Fresh = 1, 1
		for k := range NumParts {
			tied[i].Value[k], tied[i].Present[k] = 0.5, k != PartKBMatch
		}
	}
	res, err := Fit(tied, base, Options{Seed: 1})
	if err != nil {
		t.Fatal(err)
	}
	if res.Beats() || res.FitAccuracy != 0.5 || res.HandAccuracy != 0.5 || res.GainLo != 0 || res.GainHi != 0 {
		t.Errorf("all ties: fitted %.4f hand %.4f interval [%v, %v] beats %v", res.FitAccuracy, res.HandAccuracy, res.GainLo, res.GainHi, res.Beats())
	}

	// No held-out pairs at all.
	if ev, err := evaluateHeldOut(nil, nil, nil, blendOf(base), [NumParts]float64{}, [NumParts]float64{}, 1); err != nil || ev.pairs != 0 || ev.bootstrapSamples != 0 {
		t.Errorf("empty held-out set: %+v", ev)
	}

	// Beyond MaxHeldOutPairs the fit refuses rather than score or resample a
	// sampled subset.
	big := world(21, 4000, 4000)
	if _, err := Fit(big, base, Options{Seed: 1, HoldoutPct: 90}); err == nil || !strings.Contains(err.Error(), "held-out pairs") {
		t.Errorf("oversized held-out set: %v", err)
	}
}

// The interval is a function of the seed: the same call twice agrees.
func TestGainIntervalIsDeterministic(t *testing.T) {
	t.Parallel()
	items := world(3, 600, 200)
	a, err := Fit(items, jobinsight.DefaultWeights(), Options{Seed: 9})
	if err != nil {
		t.Fatal(err)
	}
	b, _ := Fit(items, jobinsight.DefaultWeights(), Options{Seed: 9})
	if a.GainLo != b.GainLo || a.GainHi != b.GainHi {
		t.Fatalf("same seed, different interval: [%v, %v] vs [%v, %v]", a.GainLo, a.GainHi, b.GainLo, b.GainHi)
	}
	if !(a.GainLo < a.GainHi) {
		t.Errorf("degenerate interval [%v, %v]", a.GainLo, a.GainHi)
	}
}
