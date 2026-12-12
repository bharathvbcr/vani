package rankfit

import (
	"errors"
	"fmt"
	"math"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/bharathvbcr/Vani/internal/posting"
)

// sampleSeq gives every sample samples makes its own posting. Atomic because
// the tests call samples in parallel.
var sampleSeq atomic.Int64

func samples(right, wrong int, p float64, hasP bool) []PlattSample {
	var out []PlattSample
	for i := range right + wrong {
		n := sampleSeq.Add(1)
		out = append(out, PlattSample{Key: posting.Key(fmt.Sprintf("gh:p:%d", n)), P: p, HasP: hasP, Correct: i < right})
	}
	return out
}

// Without p the fit is the intercept alone, and its optimum is closed form:
// sigmoid(B) is the mean of Platt's targets. 75 right and 25 wrong give
// targets 76/77 and 1/27, so conf = (75*76/77 + 25/27) / 100 = .749519...
func TestPlattInterceptHandComputed(t *testing.T) {
	t.Parallel()
	fit, err := FitPlatt("claude", samples(75, 25, 0, false), 0)
	if err != nil {
		t.Fatal(err)
	}
	if fit.Calibration.UsesP || fit.Calibration.A != 0 {
		t.Fatalf("calibration %+v, want intercept only", fit.Calibration)
	}
	got, ok := fit.Calibration.Conf(0, false)
	if want := (75.0*76/77 + 25.0/27) / 100; !ok || math.Abs(got-want) > 1e-9 {
		t.Fatalf("conf %.12f (ok %v), want %.12f", got, ok, want)
	}
	if fit.N != 100 || fit.Correct != 75 || fit.Unused != 0 {
		t.Errorf("counts %+v", fit)
	}
}

// Readings whose p is exactly their accuracy are already calibrated: the fit
// stays at the identity. Readings that are right less often than p says are
// pulled down.
func TestPlattOnP(t *testing.T) {
	t.Parallel()
	var cal []PlattSample
	for _, p := range []float64{0.1, 0.3, 0.5, 0.7, 0.9} {
		n := 1000
		right := int(math.Round(p * float64(n)))
		cal = append(cal, samples(right, n-right, p, true)...)
	}
	fit, err := FitPlatt("d1-ultra", cal, DefaultPlattRidge)
	if err != nil {
		t.Fatal(err)
	}
	if c := fit.Calibration; !c.UsesP || math.Abs(c.A-1) > 0.02 || math.Abs(c.B) > 0.02 {
		t.Fatalf("calibrated readings fitted to %+v, want about A 1, B 0", c)
	}

	// Right half as often as p claims, on the logit scale: a = .5.
	var over []PlattSample
	for _, p := range []float64{0.2, 0.4, 0.6, 0.8, 0.95} {
		q := sigmoid(0.5 * math.Log(p/(1-p)))
		right := int(math.Round(q * 2000))
		over = append(over, samples(right, 2000-right, p, true)...)
	}
	fit, err = FitPlatt("d1-ultra", over, DefaultPlattRidge)
	if err != nil {
		t.Fatal(err)
	}
	if c := fit.Calibration; math.Abs(c.A-0.5) > 0.02 || math.Abs(c.B) > 0.02 {
		t.Fatalf("overconfident readings fitted to %+v, want about A .5, B 0", c)
	}
}

func TestPlattRefusesBelowThreshold(t *testing.T) {
	t.Parallel()
	for name, s := range map[string][]PlattSample{
		"none":   nil,
		"99":     samples(60, 39, 0.9, true),
		"no p 1": samples(1, 0, 0, false),
	} {
		_, err := FitPlatt("b", s, DefaultPlattRidge)
		var nr *NotRunError
		if !errors.As(err, &nr) || nr.Need != MinPlattPostings || nr.Have != len(s) {
			t.Errorf("%s: error %v, want a NotRunError for %d of %d", name, err, len(s), MinPlattPostings)
			continue
		}
		if !strings.HasPrefix(err.Error(), "could not run: ") {
			t.Errorf("%s: %q does not read as could not run", name, err)
		}
	}
	if _, err := FitPlatt("b", samples(70, 30, 0.8, true), DefaultPlattRidge); err != nil {
		t.Errorf("exactly %d: %v", MinPlattPostings, err)
	}

	// Readings of every slot of 50 postings are 50 postings, however many.
	var many []PlattSample
	for i := range 300 {
		many = append(many, PlattSample{Key: posting.Key(fmt.Sprintf("gh:m:%d", i%50)), P: float64(i%9) / 9, HasP: true, Correct: i%3 > 0})
	}
	var nr *NotRunError
	if _, err := FitPlatt("b", many, DefaultPlattRidge); !errors.As(err, &nr) || nr.Have != 50 {
		t.Errorf("300 readings of 50 postings: %v, want a refusal counting 50", err)
	}
}

// One class only, or every p the same: Platt's targets keep the fit finite
// and the confidence below 1, and a constant p is fitted as the intercept.
func TestPlattOneClassAndConstantP(t *testing.T) {
	t.Parallel()
	for name, s := range map[string][]PlattSample{
		"all right, no p":    samples(120, 0, 0, false),
		"all wrong, no p":    samples(0, 120, 0, false),
		"all right, p .99":   samples(120, 0, 0.99, true),
		"all wrong, p 1":     samples(0, 120, 1, true),
		"all right, p 0":     samples(120, 0, 0, true),
		"mixed, constant p ": samples(90, 30, 0.6, true),
	} {
		fit, err := FitPlatt("b", s, DefaultPlattRidge)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		c, ok := fit.Calibration.Conf(s[0].P, s[0].HasP)
		if !ok || !(c > 0 && c < 1) || !fit.Calibration.Valid() {
			t.Fatalf("%s: conf %v ok %v from %+v", name, c, ok, fit.Calibration)
		}
		// A constant p cannot tell a slope from the intercept: the fit must not
		// present a ridge-chosen slope as measured.
		if fit.Calibration.UsesP || fit.Calibration.A != 0 {
			t.Errorf("%s: %+v, want the intercept alone", name, fit.Calibration)
		}
		// The smoothed precision bounds the answer away from 0 and 1.
		pos := 0
		for _, x := range s {
			if x.Correct {
				pos++
			}
		}
		if want := (float64(pos)*float64(pos+1)/float64(pos+2) + float64(len(s)-pos)/float64(len(s)-pos+2)) / float64(len(s)); math.Abs(c-want) > 0.01 {
			t.Errorf("%s: conf %.4f, smoothed precision %.4f", name, c, want)
		}
	}
}

// A NaN or out-of-range p is never fitted, on p or as an intercept sample: a
// reading that claims a p it does not have is not evidence of either kind.
// When that leaves too few, the fit refuses and counts only the usable ones.
func TestPlattInvalidP(t *testing.T) {
	t.Parallel()
	var nr *NotRunError
	if _, err := FitPlatt("b", samples(80, 40, math.NaN(), true), DefaultPlattRidge); !errors.As(err, &nr) || nr.Have != 0 {
		t.Fatalf("120 NaN p: %v, want a refusal counting 0", err)
	}

	mixed := append(append(samples(100, 50, 0.7, true), samples(50, 50, 0.4, true)...), samples(10, 10, 1.5, true)...)
	fit, err := FitPlatt("b", mixed, DefaultPlattRidge)
	if err != nil {
		t.Fatal(err)
	}
	if !fit.Calibration.UsesP || fit.N != 250 || fit.Unused != 20 {
		t.Fatalf("mixed: %+v, want 250 used on p and 20 left out", fit)
	}
	if got := PlattUsable(mixed); got != 250 {
		t.Errorf("PlattUsable %d, want 250", got)
	}

	short := append(samples(60, 30, 0.7, true), samples(10, 10, -0.2, true)...)
	if _, err := FitPlatt("b", short, DefaultPlattRidge); !errors.As(err, &nr) || nr.Have != 90 {
		t.Errorf("90 valid p of 110: %v, want a refusal counting 90", err)
	}
}

func TestPlattDeterministic(t *testing.T) {
	t.Parallel()
	var s []PlattSample
	for i := range 400 {
		s = append(s, PlattSample{Key: posting.Key(fmt.Sprintf("gh:d:%d", i)), P: float64(i%97) / 97, HasP: true, Correct: i%7 < 4})
	}
	a, err := FitPlatt("b", s, DefaultPlattRidge)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := FitPlatt("b", s, DefaultPlattRidge)
	if a != b {
		t.Fatalf("two fits differ: %+v %+v", a, b)
	}
}

func TestPlattEnforcesNonNegativeSlope(t *testing.T) {
	t.Parallel()
	// Inverted data: higher p has LOWER accuracy. Unconstrained Newton would
	// produce A < 0, which must be clamped to A == 0.
	var inv []PlattSample
	for i := range 200 {
		k := posting.Key(fmt.Sprintf("gh:inv:%03d", i))
		if i%2 == 0 {
			inv = append(inv, PlattSample{Key: k, Slot: "role_fit", P: 0.9, HasP: true, Correct: i%10 == 0})
		} else {
			inv = append(inv, PlattSample{Key: k, Slot: "role_fit", P: 0.2, HasP: true, Correct: i%10 != 1})
		}
	}
	fit, err := FitPlattWithOptions("d1-ultra role_fit", inv, PlattOptions{Ridge: DefaultPlattRidge, Seed: 1, HoldoutPct: 30})
	if err != nil {
		t.Fatal(err)
	}
	if fit.Calibration.A < 0 {
		t.Fatalf("slot fit produced negative slope A = %v", fit.Calibration.A)
	}
	if fit.Calibration.A != 0 {
		t.Fatalf("inverted data should clamp to A = 0, got %v", fit.Calibration.A)
	}
	if !fit.Calibration.Valid() {
		t.Fatalf("calibration %+v not valid", fit.Calibration)
	}

	fb, _, err := FitPlattFallback("d1-ultra", inv, PlattOptions{Ridge: DefaultPlattRidge, Seed: 1, HoldoutPct: 30})
	if err != nil {
		t.Fatal(err)
	}
	if fb.Calibration.A < 0 || fb.Calibration.A != 0 {
		t.Fatalf("fallback fit produced A = %v, want 0", fb.Calibration.A)
	}
}

func TestPlattHeldOutGateAcceptsAndRefuses(t *testing.T) {
	t.Parallel()
	// Overconfident backend (claims 0.95, right 60% of the time): calibration
	// must beat baseline on both held-out Brier and log-loss.
	var over []PlattSample
	for i := range 160 {
		over = append(over, PlattSample{
			Key:     posting.Key(fmt.Sprintf("gh:over:%03d", i)),
			Slot:    "role_fit",
			P:       0.95,
			HasP:    true,
			Correct: i%5 < 3,
		})
	}
	fit, err := FitPlattWithOptions("d1-ultra role_fit", over, PlattOptions{Ridge: DefaultPlattRidge, Seed: 1, HoldoutPct: 30})
	if err != nil {
		t.Fatal(err)
	}
	if !fit.Beats() {
		t.Fatalf("overconfident readings should pass held-out gate: %+v (%s)", fit.HeldOut, fit.NoGainReason())
	}
	if !(fit.HeldOut.HeldOutBrier < fit.HeldOut.BaselineBrier && fit.HeldOut.HeldOutLogLoss < fit.HeldOut.BaselineLogLoss) {
		t.Fatalf("metrics %+v did not strictly beat baseline", fit.HeldOut)
	}

	// Already well-calibrated backend (no-p accuracy == AnsweredConf 0.70):
	// calibration adds finite-sample noise and must fail the held-out gate.
	var flat []PlattSample
	for i := range 120 {
		flat = append(flat, PlattSample{
			Key:     posting.Key(fmt.Sprintf("gh:flat:%03d", i)),
			Slot:    "role_fit",
			HasP:    false,
			Correct: i%10 < 7,
		})
	}
	fitFlat, err := FitPlattWithOptions("claude role_fit", flat, PlattOptions{Ridge: DefaultPlattRidge, Seed: 1, HoldoutPct: 30})
	if err != nil {
		t.Fatal(err)
	}
	if fitFlat.Beats() {
		t.Fatalf("already-calibrated readings unexpectedly passed held-out gate: %+v", fitFlat.HeldOut)
	}
	if fitFlat.NoGainReason() == "" {
		t.Error("expected non-empty NoGainReason")
	}
}

func TestPlattFallbackRejectsSlotDegradationAndKeepsPostingSplitTogether(t *testing.T) {
	t.Parallel()
	// Verify all slots of the same posting stay in the same split:
	// 140 postings, each with both role_fit and sponsorship readings.
	// role_fit is wildly overconfident (p=0.95, acc=0.40); sponsorship is
	// well-calibrated (p=0.90, acc=0.95). A pooled fallback shifts toward ~0.67,
	// which improves role_fit but degrades sponsorship — so the fallback MUST
	// be rejected because sponsorship degrades!
	var pooled []PlattSample
	for i := range 140 {
		k := posting.Key(fmt.Sprintf("gh:fb:%03d", i))
		pooled = append(pooled,
			PlattSample{Key: k, Slot: "role_fit", P: 0.95, HasP: true, Correct: i%5 < 2},
			PlattSample{Key: k, Slot: "sponsorship", P: 0.90, HasP: true, Correct: i%20 != 0},
		)
	}
	fb, slotMetrics, err := FitPlattFallback("d1-ultra", pooled, PlattOptions{
		Ridge:       DefaultPlattRidge,
		Seed:        1,
		HoldoutPct:  30,
		SparseSlots: map[string]bool{"sponsorship": true},
	})
	if err != nil {
		t.Fatal(err)
	}
	// Every posting appears in both slots, so held-out posting counts for both
	// slots must equal the overall held-out posting count (no posting split across train/test).
	if slotMetrics["role_fit"].Postings != fb.HeldOut.Postings || slotMetrics["sponsorship"].Postings != fb.HeldOut.Postings {
		t.Fatalf("posting split leaked across slots: overall %d, role_fit %d, sponsorship %d",
			fb.HeldOut.Postings, slotMetrics["role_fit"].Postings, slotMetrics["sponsorship"].Postings)
	}
	if fb.TrainPostings+fb.HeldOut.Postings != 140 {
		t.Fatalf("train (%d) + held-out (%d) postings != 140", fb.TrainPostings, fb.HeldOut.Postings)
	}
	if fb.Beats() {
		t.Fatalf("fallback should be rejected when a slot degrades: %+v, slots %+v", fb, slotMetrics)
	}

	// When both slots are overconfident in the same direction (p=0.95, acc=0.50),
	// the pooled fallback beats baseline overall and across sparse slots without
	// degrading any slot.
	var aligned []PlattSample
	for i := range 140 {
		k := posting.Key(fmt.Sprintf("gh:ok:%03d", i))
		aligned = append(aligned, PlattSample{Key: k, Slot: "role_fit", P: 0.95, HasP: true, Correct: i%2 == 0})
		if i < 60 {
			aligned = append(aligned, PlattSample{Key: k, Slot: "sponsorship", P: 0.95, HasP: true, Correct: i%2 == 0})
		}
	}
	fbOK, okSlots, err := FitPlattFallback("d1-ultra", aligned, PlattOptions{
		Ridge:       DefaultPlattRidge,
		Seed:        1,
		HoldoutPct:  30,
		SparseSlots: map[string]bool{"sponsorship": true},
	})
	if err != nil {
		t.Fatal(err)
	}
	if !fbOK.Beats() {
		t.Fatalf("aligned fallback should pass gate: %+v (%s), slots %+v", fbOK, fbOK.NoGainReason(), okSlots)
	}
}
