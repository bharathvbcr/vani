package rankfit

import (
	"math"
	"math/rand/v2"
	"testing"
	"time"

	"github.com/bharathvbcr/Vani/internal/eval"
	"github.com/bharathvbcr/Vani/internal/feedback"
	"github.com/bharathvbcr/Vani/internal/jobinsight"
	"github.com/bharathvbcr/Vani/internal/posting"
)

// Acceptance criterion 1: two weekly batches where week 2 has 9x smaller
// PSelect than week 1 receive equal mean item weight (1.0) after within-week
// normalization.
func TestWithinWeekNormalizationEqualizesWeeklyMeanWeight(t *testing.T) {
	t.Parallel()
	w1Time := time.Date(2026, 10, 5, 12, 0, 0, 0, time.UTC)  // 2026-W41
	w2Time := time.Date(2026, 10, 12, 12, 0, 0, 0, time.UTC) // 2026-W42

	var items []Item
	for i := range 20 {
		p := 0.09
		if i%2 == 1 {
			p = 0.18
		}
		items = append(items, Item{
			Key:       keyFor("w1", i),
			Judged:    true,
			Grade:     i % 3,
			Source:    "decile:5",
			PSelect:   p,
			LabeledAt: w1Time.Add(time.Duration(i) * time.Hour),
		})
	}
	for i := range 20 {
		p := 0.01 // 9x smaller than week 1
		if i%2 == 1 {
			p = 0.02
		}
		items = append(items, Item{
			Key:       keyFor("w2", i),
			Judged:    true,
			Grade:     i % 3,
			Source:    "decile:5",
			PSelect:   p,
			LabeledAt: w2Time.Add(time.Duration(i) * time.Hour),
		})
	}

	weights, sum := normalizeWeights(items, DefaultMaxItemWeight, DefaultMarkWeight)
	if sum.Weeks != 2 {
		t.Fatalf("Weeks = %d, want 2", sum.Weeks)
	}
	if sum.ClippedLow != 0 || sum.ClippedHigh != 0 {
		t.Fatalf("unexpected clipping: low=%d high=%d", sum.ClippedLow, sum.ClippedHigh)
	}
	var sumW1, sumW2 float64
	for i := range 20 {
		sumW1 += weights[i]
		sumW2 += weights[20+i]
	}
	meanW1, meanW2 := sumW1/20, sumW2/20
	if math.Abs(meanW1-1.0) > 1e-12 {
		t.Errorf("week 1 mean weight = %.15f, want 1.0", meanW1)
	}
	if math.Abs(meanW2-1.0) > 1e-12 {
		t.Errorf("week 2 mean weight = %.15f, want 1.0", meanW2)
	}
	// Corresponding items across weeks have identical relative PSelect, so they
	// must receive identical normalized weights.
	for i := range 20 {
		if math.Abs(weights[i]-weights[20+i]) > 1e-12 {
			t.Errorf("item %d: week1 weight %.12f != week2 weight %.12f", i, weights[i], weights[20+i])
		}
	}
}

// Acceptance criterion 2: an extreme outlier stratum is capped by
// Options.MaxItemWeight, keeps the week mean at 1.0, and keeps every geometric
// pair weight bounded by MaxItemWeight.
func TestMaxItemWeightCapsOutliersAndBoundsPairWeights(t *testing.T) {
	t.Parallel()
	ts := time.Date(2026, 10, 19, 10, 0, 0, 0, time.UTC)

	for _, capVal := range []float64{DefaultMaxItemWeight, 4.0, 1.0} {
		var items []Item
		for i := range 98 {
			items = append(items, Item{
				Key:       keyFor("norm", i),
				Judged:    true,
				Grade:     i % 3,
				Source:    "dropped:title:role_fit",
				PSelect:   1.0,
				LabeledAt: ts,
			})
		}
		for i := range 2 {
			items = append(items, Item{
				Key:       keyFor("out", i),
				Judged:    true,
				Grade:     GradeYes,
				Source:    "decile:10",
				PSelect:   0.001, // 1000x raw weight
				LabeledAt: ts,
			})
		}

		weights, sum := normalizeWeights(items, capVal, DefaultMarkWeight)
		lo, hi := 1.0/capVal, capVal
		var total float64
		for i, w := range weights {
			if math.IsNaN(w) || math.IsInf(w, 0) {
				t.Fatalf("cap=%v: non-finite weight[%d]=%v", capVal, i, w)
			}
			if w < lo-1e-12 || w > hi+1e-12 {
				t.Errorf("cap=%v: weight[%d]=%.12f outside [%.12f, %.12f]", capVal, i, w, lo, hi)
			}
			total += w
		}
		mean := total / float64(len(weights))
		if math.Abs(mean-1.0) > 1e-9 {
			t.Errorf("cap=%v: mean weight = %.12f, want 1.0", capVal, mean)
		}
		if sum.ClippedHigh < 2 {
			t.Errorf("cap=%v: ClippedHigh = %d, want >= 2", capVal, sum.ClippedHigh)
		}
		// Every geometric pair weight must be bounded by MaxItemWeight.
		for i := range weights {
			for j := i + 1; j < len(weights); j++ {
				pw := math.Sqrt(weights[i] * weights[j])
				if pw > capVal+1e-12 {
					t.Fatalf("cap=%v: pair weight(%d,%d) = %.12f > %v", capVal, i, j, pw, capVal)
				}
			}
		}
	}
}

// Acceptance criterion 3: mixing sampled audit labels (with small PSelect) and
// saved/hidden marks lets marks influence fitted shares instead of being
// silenced by raw 1/PSelect scaling.
func TestMarksInfluenceFittedSharesAlongsideAuditLabels(t *testing.T) {
	t.Parallel()
	base := jobinsight.DefaultWeights()
	ts := time.Date(2026, 11, 2, 12, 0, 0, 0, time.UTC)

	// Audit items follow droppedShares (high Fit, low Coverage) with small
	// PSelect = 0.0005 (raw weight 2000; old w_i*w_j gave 4,000,000 vs 1).
	audit := stratumWorld("au", 71, 300, droppedShares)
	for i := range audit {
		audit[i].Source = "decile:5"
		audit[i].PSelect = 0.0005
		audit[i].LabeledAt = ts
	}

	// Marks (saved = GradeYes, hidden = GradeNo, Judged = false, unsampled)
	// follow scoredShares (low Fit, high Coverage).
	rawMarks := stratumWorld("mk", 72, 600, scoredShares)
	var markItems []Item
	for _, it := range rawMarks {
		if it.Grade == GradeMaybe {
			continue
		}
		it.Judged = false
		it.Source = ""
		it.PSelect = 0
		markItems = append(markItems, it)
	}

	auditOnly, err := Fit(audit, base, Options{Seed: 1})
	if err != nil {
		t.Fatalf("audit-only fit: %v", err)
	}
	mixed := append(append([]Item(nil), audit...), markItems...)
	withMarks, err := Fit(mixed, base, Options{Seed: 1})
	if err != nil {
		t.Fatalf("mixed fit: %v", err)
	}
	withHeavyMarks, err := Fit(mixed, base, Options{Seed: 1, MarkWeight: 3.0})
	if err != nil {
		t.Fatalf("heavy-marks fit: %v", err)
	}

	if withMarks.Weights == nil || withMarks.Weights.EffectiveSampleSize <= 0 {
		t.Fatalf("missing WeightSummary: %+v", withMarks.Weights)
	}
	// Marks strongly prefer Coverage over Fit, so adding them must raise
	// Coverage share and lower Fit share relative to audit-only.
	if !(withMarks.Shares.Coverage > auditOnly.Shares.Coverage+0.05) {
		t.Errorf("marks did not pull Coverage share up: auditOnly=%.4f, withMarks=%.4f",
			auditOnly.Shares.Coverage, withMarks.Shares.Coverage)
	}
	if !(withMarks.Shares.Fit < auditOnly.Shares.Fit-0.05) {
		t.Errorf("marks did not pull Fit share down: auditOnly=%.4f, withMarks=%.4f",
			auditOnly.Shares.Fit, withMarks.Shares.Fit)
	}
	if !(withHeavyMarks.Shares.Coverage > withMarks.Shares.Coverage) {
		t.Errorf("MarkWeight=3.0 did not increase mark influence: default=%.4f, heavy=%.4f",
			withMarks.Shares.Coverage, withHeavyMarks.Shares.Coverage)
	}
}

// Acceptance criterion 4: zero LabeledAt timestamps fall back gracefully to
// global normalization without NaN or infinite weights.
func TestZeroLabeledAtFallsBackToGlobalNormalization(t *testing.T) {
	t.Parallel()
	items := world(81, 400, 200)
	for i := range items {
		if i%2 == 0 {
			items[i].Source, items[i].PSelect = "decile:5", 0.05
		} else {
			items[i].Source, items[i].PSelect = "dropped:title:role_fit", 0.5
		}
		// Leave LabeledAt as zero time.Time{}
	}

	weights, sum := normalizeWeights(items, DefaultMaxItemWeight, DefaultMarkWeight)
	if sum.Weeks != 0 {
		t.Errorf("Weeks = %d, want 0 for zero timestamps", sum.Weeks)
	}
	var total float64
	for i, w := range weights {
		if !finite(w) || !(w > 0) {
			t.Fatalf("non-finite or non-positive weight[%d]=%v", i, w)
		}
		total += w
	}
	if mean := total / float64(len(weights)); math.Abs(mean-1.0) > 1e-12 {
		t.Errorf("global fallback mean weight = %.12f, want 1.0", mean)
	}

	res, err := Fit(items, jobinsight.DefaultWeights(), Options{Seed: 1})
	if err != nil {
		t.Fatalf("Fit with zero LabeledAt failed: %v", err)
	}
	if !resultFinite(res) || res.Weights == nil || !finite(res.Weights.EffectiveSampleSize) || !(res.Weights.EffectiveSampleSize > 0) {
		t.Fatalf("invalid FitResult or WeightSummary: %+v", res)
	}

	// Mixed zero and non-zero LabeledAt: both groups normalize cleanly.
	ts := time.Date(2026, 11, 9, 8, 0, 0, 0, time.UTC)
	for i := 0; i < len(items)/2; i++ {
		items[i].LabeledAt = ts
	}
	mixedW, mixedSum := normalizeWeights(items, DefaultMaxItemWeight, DefaultMarkWeight)
	if mixedSum.Weeks != 1 {
		t.Errorf("mixed Weeks = %d, want 1", mixedSum.Weeks)
	}
	for i, w := range mixedW {
		if !finite(w) || !(w > 0) {
			t.Fatalf("mixed non-finite weight[%d]=%v", i, w)
		}
	}
}

// Guardrail: weight normalization is deterministic and independent of input
// slice ordering.
func TestNormalizeWeightsIsOrderIndependent(t *testing.T) {
	t.Parallel()
	w1 := time.Date(2026, 10, 5, 0, 0, 0, 0, time.UTC)
	w2 := time.Date(2026, 10, 12, 0, 0, 0, 0, time.UTC)

	items := world(91, 200, 100)
	for i := range items {
		switch i % 4 {
		case 0:
			items[i].Source, items[i].PSelect, items[i].LabeledAt = "decile:1", 0.002, w1
		case 1:
			items[i].Source, items[i].PSelect, items[i].LabeledAt = "dropped:title:role_fit", 0.8, w1
		case 2:
			items[i].Source, items[i].PSelect, items[i].LabeledAt = "decile:9", 0.0003, w2
		default:
			items[i].Judged = false
		}
	}

	baseW, baseSum := normalizeWeights(items, 5.0, 0.75)
	baseByKey := make(map[string]float64, len(items))
	for i, it := range items {
		baseByKey[it.Key] = baseW[i]
	}

	rng := rand.New(rand.NewPCG(42, 99))
	for trial := range 5 {
		shuffled := append([]Item(nil), items...)
		rng.Shuffle(len(shuffled), func(i, j int) { shuffled[i], shuffled[j] = shuffled[j], shuffled[i] })
		gotW, gotSum := normalizeWeights(shuffled, 5.0, 0.75)
		if gotSum != baseSum {
			t.Fatalf("trial %d: WeightSummary differs: %+v != %+v", trial, gotSum, baseSum)
		}
		for i, it := range shuffled {
			if math.Float64bits(gotW[i]) != math.Float64bits(baseByKey[it.Key]) {
				t.Fatalf("trial %d key %s: weight %.17g != %.17g", trial, it.Key, gotW[i], baseByKey[it.Key])
			}
		}
	}
}

// Requirement 1: LabeledAt propagates from eval.Entry -> Target -> Item via
// both ItemFrom and ItemFromScores.
func TestLabeledAtPropagatesFromEvalEntryToItem(t *testing.T) {
	t.Parallel()
	ts := time.Date(2026, 10, 14, 15, 30, 0, 0, time.UTC)
	k := posting.Key("gh:acme:42")
	labels := map[posting.Key]eval.Entry{
		k: {
			Key:       k,
			Labels:    map[string]string{eval.WouldApply: "yes"},
			Source:    "decile:8",
			PSelect:   0.1,
			LabeledAt: ts,
		},
	}
	targets, _, err := Targets(labels, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	tgt := targets[k]
	if !tgt.LabeledAt.Equal(ts) {
		t.Fatalf("Target.LabeledAt = %v, want %v", tgt.LabeledAt, ts)
	}
	base := jobinsight.DefaultWeights()
	r := jobinsight.ScoreWith(jobinsight.Inputs{Coverage: 75, HasCoverage: true, AgeKnown: true, AgeDays: 3}, base)
	it1, err := ItemFrom(string(k), r, tgt)
	if err != nil {
		t.Fatal(err)
	}
	if !it1.LabeledAt.Equal(ts) {
		t.Errorf("ItemFrom LabeledAt = %v, want %v", it1.LabeledAt, ts)
	}
	it2, err := ItemFromScores(string(k), feedback.ScoresOf(r), base, tgt)
	if err != nil {
		t.Fatal(err)
	}
	if !it2.LabeledAt.Equal(ts) {
		t.Errorf("ItemFromScores LabeledAt = %v, want %v", it2.LabeledAt, ts)
	}
}

// Invalid MaxItemWeight and MarkWeight options fail closed.
func TestOptionsWeightValidation(t *testing.T) {
	t.Parallel()
	items := world(12, 300, 200)
	base := jobinsight.DefaultWeights()
	for _, bad := range []Options{
		{MaxItemWeight: -1},
		{MaxItemWeight: 0.5},
		{MaxItemWeight: math.NaN()},
		{MaxItemWeight: math.Inf(1)},
		{MaxItemWeight: math.Inf(-1)},
		{MarkWeight: -0.5},
		{MarkWeight: math.NaN()},
		{MarkWeight: math.Inf(1)},
		{MarkWeight: math.Inf(-1)},
	} {
		if _, err := Fit(items, base, bad); err == nil {
			t.Errorf("Options %+v accepted; want error", bad)
		}
	}
}

func keyFor(prefix string, i int) string {
	return prefix + ":" + string(rune('a'+i/26)) + string(rune('a'+i%26))
}
