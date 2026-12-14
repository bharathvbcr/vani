package rankfit

import (
	"fmt"
	"math"
	"strings"
	"testing"

	"github.com/bharathvbcr/Vani/internal/eval"
	"github.com/bharathvbcr/Vani/internal/feedback"
	"github.com/bharathvbcr/Vani/internal/jobinsight"
	"github.com/bharathvbcr/Vani/internal/marks"
	"github.com/bharathvbcr/Vani/internal/posting"
)

// Two audit batches from the same stratum (deciles grouped under eval.CellKept)
// drawn in different weeks with very different PSelect values (0.0017 vs 0.00019)
// must receive identical post-stratified item weights.
func TestPostStratifiedEqualWeightsAcrossDifferentPSelectBatches(t *testing.T) {
	t.Parallel()
	items := make([]Item, 0, 120)
	for i := range 50 {
		items = append(items, Item{
			Key: fmt.Sprintf("gh:w1:%03d", i), Judged: true, Signal: SignalJudged,
			Source: fmt.Sprintf("decile:%d", (i%10)+1), PSelect: 0.0017,
		})
	}
	for i := range 50 {
		items = append(items, Item{
			Key: fmt.Sprintf("gh:w2:%03d", i), Judged: true, Signal: SignalJudged,
			Source: fmt.Sprintf("decile:%d", (i%10)+1), PSelect: 0.00019,
		})
	}
	for i := range 20 {
		items = append(items, Item{
			Key: fmt.Sprintf("gh:dr:%03d", i), Judged: true, Signal: SignalJudged,
			Source: "dropped:title:role_fit", PSelect: 0.05,
		})
	}
	idx := make([]int, len(items))
	for i := range idx {
		idx[i] = i
	}
	pools := map[string]int{
		eval.CellKept:            10000,
		"dropped:title:role_fit": 2000,
	}
	for name, pc := range map[string]map[string]int{"explicit pools": pools, "nil pools": nil} {
		w, skipped := computeItemWeights(items, idx, pc, DefaultMarkWeight, DefaultPassedWeight)
		if skipped != 0 {
			t.Fatalf("%s: skipped %d, want 0", name, skipped)
		}
		// All 100 kept items across both PSelect batches must have identical weight.
		wantKept := w[0]
		for i := range 100 {
			if w[i] != wantKept {
				t.Fatalf("%s: item %d (p=%g) weight %v != batch1 weight %v", name, i, items[i].PSelect, w[i], wantKept)
			}
		}
		// Mean across all 120 sampled items must be 1.0.
		var sum float64
		for _, v := range w {
			sum += v
		}
		if mean := sum / float64(len(items)); math.Abs(mean-1.0) > 1e-12 {
			t.Errorf("%s: mean weight %.15f, want 1.0", name, mean)
		}
		if pc != nil {
			// Pool ratio is 10000/100 = 100 for kept, 2000/20 = 100 for dropped -> ratio 1:1.
			if math.Abs(w[0]-w[100]) > 1e-12 {
				t.Errorf("%s: kept weight %v != dropped weight %v (expected 1:1)", name, w[0], w[100])
			}
		}
	}
}

// Mixing sampled audit labels (with tiny draw-time PSelect) with saved and
// hidden marks produces measurable share movement when MarkWeight > 0, and
// passed impressions respect PassedWeight.
func TestMarksProduceMeasurableShareMovementAlongsideAuditJudgments(t *testing.T) {
	t.Parallel()
	base := jobinsight.DefaultWeights()
	handShares := SharesOf(base).Array()

	// Audit judgments follow hand weights (neutral signal) with tiny PSelect
	// that under raw 1/PSelect would have drowned out marks by millions to one.
	audit := stratumWorld("au", 71, 240, handShares)
	for i := range audit {
		audit[i].Judged = true
		audit[i].Signal = SignalJudged
		if i%2 == 0 {
			audit[i].Source, audit[i].PSelect = "decile:5", 0.00019
		} else {
			audit[i].Source, audit[i].PSelect = "dropped:title:role_fit", 0.01
		}
	}

	// Saved and hidden marks strongly favor coverage over fit.
	markShares := [NumParts]float64{0.05, 0.70, 0.05, 0.03, 0.07, 0.05, 0.05}
	markItems := stratumWorld("mk", 72, 400, markShares)
	for i := range markItems {
		markItems[i].Judged = false
		markItems[i].Signal = SignalMark
		if markItems[i].Grade == GradeMaybe {
			markItems[i].Grade = GradeYes
		}
	}

	pools := map[string]int{
		eval.CellKept:            8000,
		"dropped:title:role_fit": 2000,
	}
	auditOnly, err := Fit(audit, base, Options{Seed: 1, PoolCounts: pools})
	if err != nil {
		t.Fatal(err)
	}
	combined := append(append([]Item(nil), audit...), markItems...)
	withMarks, err := Fit(combined, base, Options{Seed: 1, PoolCounts: pools, MarkWeight: 1.0})
	if err != nil {
		t.Fatal(err)
	}
	covAuditOnly := share(auditOnly.Shares, PartCoverage)
	covWithMarks := share(withMarks.Shares, PartCoverage)
	t.Logf("coverage share: audit-only %.4f, with marks %.4f (hand %.4f)", covAuditOnly, covWithMarks, share(auditOnly.Hand, PartCoverage))
	if !(covWithMarks > covAuditOnly+0.05) {
		t.Errorf("marks did not produce measurable coverage share movement: audit-only %.4f, with marks %.4f", covAuditOnly, covWithMarks)
	}
	// Held-out set must stay strictly on judged items.
	if withMarks.HeldOutItems != auditOnly.HeldOutItems || withMarks.HeldOutPairs != auditOnly.HeldOutPairs {
		t.Errorf("marks entered held-out evaluation: %d/%d vs %d/%d",
			withMarks.HeldOutItems, withMarks.HeldOutPairs, auditOnly.HeldOutItems, auditOnly.HeldOutPairs)
	}
	// Verify Kish n_eff is populated and bounded.
	if !(withMarks.TrainNEff > 1 && withMarks.TrainNEff <= float64(withMarks.TrainItems)+1e-9) {
		t.Errorf("TrainNEff %v out of bounds (TrainItems %d)", withMarks.TrainNEff, withMarks.TrainItems)
	}
	if !(withMarks.HeldOutNEff > 1 && withMarks.HeldOutNEff <= float64(withMarks.HeldOutItems)+1e-9) {
		t.Errorf("HeldOutNEff %v out of bounds (HeldOutItems %d)", withMarks.HeldOutNEff, withMarks.HeldOutItems)
	}

	// Verify PassedWeight scales SignalPassed items differently from MarkWeight.
	passedItems := stratumWorld("ps", 73, 100, markShares)
	for i := range passedItems {
		passedItems[i].Judged = false
		passedItems[i].Signal = SignalPassed
		passedItems[i].Grade = GradeNo
	}
	all := append(append([]Item(nil), audit...), passedItems...)
	allIdx := make([]int, len(all))
	for i := range allIdx {
		allIdx[i] = i
	}
	w, _ := computeItemWeights(all, allIdx, pools, 2.0, 0.25)
	if w[len(audit)] != 0.25 {
		t.Errorf("passed item weight %v, want 0.25", w[len(audit)])
	}
}

// Shrinking PSelect on a subset of held-out items must not change FitAccuracy,
// HandAccuracy, or GainLo when stratum pool counts are unchanged.
func TestEvaluateHeldOutInvariantToPSelectShrink(t *testing.T) {
	t.Parallel()
	base := jobinsight.DefaultWeights()
	scored := stratumWorld("sc", 81, 200, scoredShares)
	dropped := stratumWorld("dr", 82, 200, droppedShares)
	for i := range scored {
		scored[i].Judged = true
		scored[i].Signal = SignalJudged
		scored[i].Source, scored[i].PSelect = fmt.Sprintf("decile:%d", (i%10)+1), 0.0017
	}
	for i := range dropped {
		dropped[i].Judged = true
		dropped[i].Signal = SignalJudged
		dropped[i].Source, dropped[i].PSelect = "dropped:title:role_fit", 0.05
	}
	itemsA := append(append([]Item(nil), scored...), dropped...)
	itemsB := append([]Item(nil), itemsA...)
	// Shrink PSelect by ~10x on half of the scored items and half of the dropped items.
	for i := range itemsB {
		if i%2 == 0 {
			itemsB[i].PSelect *= 0.1
		}
	}
	pools := map[string]int{
		eval.CellKept:            12000,
		"dropped:title:role_fit": 3000,
	}

	// Check directly via evaluateHeldOut.
	var by grades
	idx := make([]int, len(itemsA))
	for i, it := range itemsA {
		by[it.Grade] = append(by[it.Grade], i)
		idx[i] = i
	}
	testPairs := by.sample(math.MaxInt, 0)
	b := blendOf(base)
	hand := SharesOf(base).Array()
	fitted := scoredShares

	wA, _ := computeItemWeights(itemsA, idx, pools, 1, 1)
	wB, _ := computeItemWeights(itemsB, idx, pools, 1, 1)
	evA, err := evaluateHeldOut(itemsA, idx, testPairs, wA, b, fitted, hand, 42)
	if err != nil {
		t.Fatal(err)
	}
	evB, err := evaluateHeldOut(itemsB, idx, testPairs, wB, b, fitted, hand, 42)
	if err != nil {
		t.Fatal(err)
	}
	if evA.fit != evB.fit || evA.hand != evB.hand || evA.gainLo != evB.gainLo || evA.gainHi != evB.gainHi {
		t.Fatalf("evaluateHeldOut changed when PSelect shrank: A=%+v vs B=%+v", evA, evB)
	}

	// Also check end-to-end Fit.
	resA, err := Fit(itemsA, base, Options{Seed: 7, PoolCounts: pools})
	if err != nil {
		t.Fatal(err)
	}
	resB, err := Fit(itemsB, base, Options{Seed: 7, PoolCounts: pools})
	if err != nil {
		t.Fatal(err)
	}
	if resA.FitAccuracy != resB.FitAccuracy || resA.HandAccuracy != resB.HandAccuracy || resA.GainLo != resB.GainLo || resA.HeldOutNEff != resB.HeldOutNEff {
		t.Fatalf("Fit changed when PSelect shrank:\nA=%+v\nB=%+v", resA, resB)
	}
}

// Adversarial tests: missing pool counts, zero-count strata, negative/NaN/Inf
// MarkWeight and PassedWeight, single-stratum datasets, and non-finite guards.
func TestPostStratifiedAdversarialCases(t *testing.T) {
	t.Parallel()
	base := jobinsight.DefaultWeights()

	makeSampled := func() []Item {
		items := world(91, 300, 300)
		for i := range items {
			items[i].Signal = SignalJudged
			if i%2 == 0 {
				items[i].Source, items[i].PSelect = "decile:5", 0.01
			} else {
				items[i].Source, items[i].PSelect = "dropped:title:role_fit", 0.1
			}
		}
		return items
	}

	// 1. Negative, NaN, and Inf MarkWeight / PassedWeight are rejected.
	for name, opt := range map[string]Options{
		"negative MarkWeight":   {Seed: 1, MarkWeight: -0.5},
		"NaN MarkWeight":        {Seed: 1, MarkWeight: math.NaN()},
		"+Inf MarkWeight":       {Seed: 1, MarkWeight: math.Inf(1)},
		"-Inf MarkWeight":       {Seed: 1, MarkWeight: math.Inf(-1)},
		"negative PassedWeight": {Seed: 1, PassedWeight: -1},
		"NaN PassedWeight":      {Seed: 1, PassedWeight: math.NaN()},
		"+Inf PassedWeight":     {Seed: 1, PassedWeight: math.Inf(1)},
		"negative PoolCount":    {Seed: 1, PoolCounts: map[string]int{eval.CellKept: -10}},
	} {
		if _, err := Fit(makeSampled(), base, opt); err == nil {
			t.Errorf("%s: accepted, want error", name)
		}
	}

	// 2. Missing (nil) PoolCounts falls back cleanly to unit weights per stratum.
	resNil, err := Fit(makeSampled(), base, Options{Seed: 1, PoolCounts: nil})
	if err != nil {
		t.Fatalf("nil PoolCounts: %v", err)
	}
	if !resultFinite(resNil) || resNil.ZeroPoolSkipped != 0 {
		t.Errorf("nil PoolCounts: non-finite or unexpected skipped: %+v", resNil)
	}

	// 3. Partial zero-count stratum: zero-pool items are excluded and counted in ZeroPoolSkipped.
	partialPools := map[string]int{
		eval.CellKept:            5000,
		"dropped:title:role_fit": 0,
	}
	resZero, err := Fit(makeSampled(), base, Options{Seed: 1, PoolCounts: partialPools})
	if err != nil {
		t.Fatalf("partial zero-pool stratum: %v", err)
	}
	if !resultFinite(resZero) {
		t.Fatalf("partial zero-pool stratum: non-finite %+v", resZero)
	}
	if resZero.ZeroPoolSkipped != 150 {
		t.Errorf("ZeroPoolSkipped = %d, want 150", resZero.ZeroPoolSkipped)
	}
	// Only scored pairs should remain in held-out evaluation.
	if resZero.ScoredPairs != resZero.HeldOutPairs || resZero.HeldOutPairs == 0 {
		t.Errorf("expected only scored held-out pairs when dropped pool is 0: scored=%d total=%d", resZero.ScoredPairs, resZero.HeldOutPairs)
	}

	// 4. All-zero / empty non-nil PoolCounts refuses explicitly without NaN/Inf.
	if _, err := Fit(makeSampled(), base, Options{Seed: 1, PoolCounts: map[string]int{}}); err == nil {
		t.Error("empty non-nil PoolCounts was accepted")
	}

	// 5. Single-stratum dataset: every item gets weight 1.0 and n_eff == n.
	single := world(92, 240, 240)
	for i := range single {
		single[i].Source, single[i].PSelect = "decile:3", 0.002
	}
	resSingle, err := Fit(single, base, Options{Seed: 1, PoolCounts: map[string]int{eval.CellKept: 9000}})
	if err != nil {
		t.Fatalf("single stratum: %v", err)
	}
	if math.Abs(resSingle.TrainNEff-float64(resSingle.TrainItems)) > 1e-9 {
		t.Errorf("single stratum TrainNEff = %v, want %d", resSingle.TrainNEff, resSingle.TrainItems)
	}
	if math.Abs(resSingle.HeldOutNEff-float64(resSingle.HeldOutItems)) > 1e-9 {
		t.Errorf("single stratum HeldOutNEff = %v, want %d", resSingle.HeldOutNEff, resSingle.HeldOutItems)
	}

	// 6. Non-finite weight guard in newModel (overflowing MarkWeight).
	withMarks := makeSampled()
	for i := range 20 {
		withMarks[i].Judged = false
		withMarks[i].Source, withMarks[i].PSelect = "", 0
		withMarks[i].Signal = SignalMark
	}
	if _, err := Fit(withMarks, base, Options{Seed: 1, MarkWeight: 1e200}); err == nil {
		t.Error("overflowing MarkWeight 1e200 was accepted")
	}

	// 7. Non-finite weight guards in evaluateHeldOut (NaN, -1, +Inf).
	b := blendOf(base)
	hand := SharesOf(base).Array()
	small := world(93, 20, 20)
	sidx := make([]int, len(small))
	for i := range sidx {
		sidx[i] = i
	}
	pairs := []pair{{win: 0, lose: 1}}
	for name, badW := range map[string]float64{"NaN": math.NaN(), "negative": -1, "+Inf": math.Inf(1)} {
		ws := make([]float64, len(small))
		for i := range ws {
			ws[i] = 1
		}
		ws[0] = badW
		if _, err := evaluateHeldOut(small, sidx, pairs, ws, b, hand, hand, 1); err == nil {
			t.Errorf("evaluateHeldOut accepted %s weight", name)
		}
	}

	// 8. Unknown SignalKind rejected by Item.check.
	badSig := makeSampled()
	badSig[0].Signal = "bogus"
	if _, err := Fit(badSig, base, Options{Seed: 1}); err == nil || !strings.Contains(err.Error(), "signal") {
		t.Errorf("unknown signal accepted: %v", err)
	}
}

// Targets tags judgments, marks, and passed impressions with distinct SignalKind values.
func TestTargetsSetsSignalKind(t *testing.T) {
	t.Parallel()
	labels := map[posting.Key]eval.Entry{
		"gh:s:1": {Labels: map[string]string{eval.WouldApply: "yes"}, Source: "decile:2", PSelect: 0.1},
	}
	m := map[posting.Key]marks.Entry{
		"gh:s:2": {Mark: marks.Saved},
		"gh:s:3": {Mark: marks.Applied},
		"gh:s:4": {Mark: marks.Hidden},
	}
	shown := []feedback.Impression{
		{Key: "gh:s:5", Surface: feedback.SurfaceDigest},
	}
	got, _, err := Targets(labels, shown, m)
	if err != nil {
		t.Fatal(err)
	}
	want := map[posting.Key]SignalKind{
		"gh:s:1": SignalJudged,
		"gh:s:2": SignalMark,
		"gh:s:3": SignalMark,
		"gh:s:4": SignalMark,
		"gh:s:5": SignalPassed,
	}
	for k, ws := range want {
		if got[k].Signal != ws {
			t.Errorf("%s: Signal = %q, want %q", k, got[k].Signal, ws)
		}
	}
}

// Items with Cell overriding a legacy Source merge into the target cell's
// cellCount, receive positive post-stratified weights, preserve Item.Source
// and StratumOf, and leave ZeroPoolSkipped at zero.
func TestItemCellOverridePostStratifiesIntoCanonicalCell(t *testing.T) {
	t.Parallel()
	base := jobinsight.DefaultWeights()
	items := world(94, 300, 300)
	for i := range items {
		items[i].Judged = true
		items[i].Signal = SignalJudged
		switch i % 3 {
		case 0:
			items[i].Source, items[i].PSelect = "decile:5", 0.01
		case 1:
			// Current exclusion drop label (no override needed).
			items[i].Source, items[i].PSelect = "dropped:exclude:company", 0.05
		case 2:
			// Legacy exclusion drop label canonicalized via Cell override.
			items[i].Source, items[i].PSelect = "dropped:model:other", 0.05
			items[i].Cell = "dropped:exclude:company"
		}
	}

	// Verify computeItemWeights merges canonical + legacy items into one cell.
	idx := make([]int, len(items))
	for i := range idx {
		idx[i] = i
	}
	pools := map[string]int{
		eval.CellKept:             4000,
		"dropped:exclude:company": 2000,
	}
	w, skipped := computeItemWeights(items, idx, pools, DefaultMarkWeight, DefaultPassedWeight)
	if skipped != 0 {
		t.Fatalf("computeItemWeights skipped = %d, want 0", skipped)
	}
	// Item 1 (native dropped:exclude:company) and Item 2 (legacy dropped:model:other
	// with Cell="dropped:exclude:company") must receive identical positive weights.
	if !(w[1] > 0) || math.Abs(w[1]-w[2]) > 1e-12 {
		t.Errorf("canonical and legacy weights differ or non-positive: w[1]=%v w[2]=%v", w[1], w[2])
	}
	// Original Source and StratumOf must be preserved.
	if items[2].Source != "dropped:model:other" || items[2].stratum() != StratumDropped {
		t.Errorf("legacy item provenance changed: Source=%q stratum=%q", items[2].Source, items[2].stratum())
	}

	// End-to-end Fit with PoolCounts containing only current cell names.
	res, err := Fit(items, base, Options{Seed: 1, PoolCounts: pools})
	if err != nil {
		t.Fatalf("Fit: %v", err)
	}
	if res.ZeroPoolSkipped != 0 {
		t.Errorf("ZeroPoolSkipped = %d, want 0", res.ZeroPoolSkipped)
	}
	if res.HeldOutPairs <= res.ScoredPairs {
		t.Errorf("expected dropped-stratum pairs in HeldOutPairs: total=%d scored=%d", res.HeldOutPairs, res.ScoredPairs)
	}
	if !(res.TrainNEff > 1 && res.HeldOutNEff > 1) {
		t.Errorf("unexpected n_eff: train=%v held=%v", res.TrainNEff, res.HeldOutNEff)
	}

	// ItemFrom and ItemFromScores must propagate Target.Cell.
	in := jobinsight.Inputs{RoleFit: jobinsight.Slot{Value: "strong_fit", Answered: true, HasP: true, P: 0.8}, Coverage: 70, HasCoverage: true, AgeKnown: true, AgeDays: 3}
	scored := jobinsight.ScoreWith(in, base)
	tgt := Target{Grade: GradeYes, Judged: true, Signal: SignalJudged, Source: "dropped:model:other", PSelect: 0.05, Cell: "dropped:exclude:company"}
	fromRes, err := ItemFrom("gh:t:1", scored, tgt)
	if err != nil {
		t.Fatalf("ItemFrom: %v", err)
	}
	if fromRes.Cell != tgt.Cell || fromRes.cell() != tgt.Cell || fromRes.Source != tgt.Source {
		t.Errorf("ItemFrom cell=%q/%q source=%q, want cell=%q source=%q", fromRes.Cell, fromRes.cell(), fromRes.Source, tgt.Cell, tgt.Source)
	}
	fromScores, err := ItemFromScores("gh:t:2", feedback.ScoresOf(scored), base, tgt)
	if err != nil {
		t.Fatalf("ItemFromScores: %v", err)
	}
	if fromScores.Cell != tgt.Cell || fromScores.cell() != tgt.Cell || fromScores.Source != tgt.Source {
		t.Errorf("ItemFromScores cell=%q/%q source=%q, want cell=%q source=%q", fromScores.Cell, fromScores.cell(), fromScores.Source, tgt.Cell, tgt.Source)
	}

	// Item.check rejects Cell on unsampled items and blank Cell overrides.
	for name, bad := range map[string]Item{
		"empty source":  {Key: "gh:bad:1", Grade: GradeNo, Gate: 1, Fresh: 1, Source: "", Cell: "dropped:exclude:company"},
		"manual source": {Key: "gh:bad:2", Grade: GradeNo, Gate: 1, Fresh: 1, Source: eval.SourceManual, Cell: "dropped:exclude:company"},
		"blank cell":    {Key: "gh:bad:3", Grade: GradeNo, Gate: 1, Fresh: 1, Source: "dropped:model:other", PSelect: 0.1, Cell: "   "},
	} {
		if err := bad.check(); err == nil {
			t.Errorf("%s: Item.check accepted invalid Cell %+v", name, bad)
		}
	}
}
