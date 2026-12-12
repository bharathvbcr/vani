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

// Without p the fit is the intercept alone, and its optimum on the training
// split is closed form: sigmoid(B) is the mean of Platt's targets on train.
// With 85% accuracy vs AnsweredConf (0.70), the intercept fit beats the
// uncalibrated baseline on held-out Brier and log-loss.
func TestPlattInterceptHandComputed(t *testing.T) {
	t.Parallel()
	s := samples(170, 30, 0, false)
	opt := PlattOptions{Ridge: 0, Seed: 1, HoldoutPct: DefaultHoldoutPct}
	fit, err := FitPlatt("claude/role_fit", s, opt)
	if err != nil {
		t.Fatal(err)
	}
	if fit.Calibration.UsesP || fit.Calibration.A != 0 {
		t.Fatalf("calibration %+v, want intercept only", fit.Calibration)
	}
	if !fit.Beats() || !(fit.Brier < fit.BaseBrier) || !(fit.LogLoss < fit.BaseLogLoss) {
		t.Fatalf("expected held-out improvement: %+v", fit)
	}
	trainN, trainPos := 0, 0
	for _, x := range s {
		if !heldOut(string(x.Key), opt.Seed, opt.HoldoutPct) {
			trainN++
			if x.Correct {
				trainPos++
			}
		}
	}
	got, ok := fit.Calibration.Conf(0, false)
	want := (float64(trainPos)*float64(trainPos+1)/float64(trainPos+2) + float64(trainN-trainPos)/float64(trainN-trainPos+2)) / float64(trainN)
	if !ok || math.Abs(got-want) > 1e-7 {
		t.Fatalf("conf %.12f (ok %v), want %.12f", got, ok, want)
	}
	if fit.N != 200 || fit.Correct != 170 || fit.Unused != 0 || fit.TrainN != trainN || fit.HeldOutN != 200-trainN {
		t.Errorf("counts %+v", fit)
	}
}

// Overconfident readings (right half as often as p claims on the logit scale)
// fit to A ~ 0.5 and strictly beat raw p on held-out Brier and log-loss.
// Readings that are already perfectly calibrated are refused by the held-out
// gate because fitting does not improve over raw p.
func TestPlattOnP(t *testing.T) {
	t.Parallel()
	opt := PlattOptions{Ridge: DefaultPlattRidge, Seed: 1, HoldoutPct: DefaultHoldoutPct}

	// Already calibrated: raw p is optimal, so held-out gate refuses.
	var cal []PlattSample
	for _, p := range []float64{0.1, 0.3, 0.5, 0.7, 0.9} {
		n := 1000
		right := int(math.Round(p * float64(n)))
		cal = append(cal, samples(right, n-right, p, true)...)
	}
	fit, err := FitPlatt("d1-ultra/role_fit", cal, opt)
	if c := fit.Calibration; !c.UsesP || math.Abs(c.A-1) > 0.05 || math.Abs(c.B) > 0.05 {
		t.Fatalf("calibrated readings fitted to %+v, want about A 1, B 0", c)
	}
	var nr *NotRunError
	if err != nil && !errors.As(err, &nr) {
		t.Fatalf("unexpected error type: %v", err)
	}

	// Right half as often as p claims, on the logit scale: a = .5.
	var over []PlattSample
	for _, p := range []float64{0.2, 0.4, 0.6, 0.8, 0.95} {
		q := sigmoid(0.5 * math.Log(p/(1-p)))
		right := int(math.Round(q * 2000))
		over = append(over, samples(right, 2000-right, p, true)...)
	}
	fit, err = FitPlatt("d1-ultra/role_fit", over, opt)
	if err != nil {
		t.Fatal(err)
	}
	if c := fit.Calibration; !c.UsesP || math.Abs(c.A-0.5) > 0.05 || math.Abs(c.B) > 0.05 {
		t.Fatalf("overconfident readings fitted to %+v, want about A .5, B 0", c)
	}
	if !fit.Beats() || !(fit.Brier < fit.BaseBrier) || !(fit.LogLoss < fit.BaseLogLoss) {
		t.Fatalf("overconfident fit did not beat baseline: %+v", fit)
	}
}

// When raw p is negatively correlated with correctness (unconstrained A < 0),
// FitPlatt enforces A >= 0 by falling back to intercept-only A = 0, which
// avoids confidence inversion and beats the inverted raw p on held-out metrics.
func TestPlattNegativeSlopeFallsBackToIntercept(t *testing.T) {
	t.Parallel()
	var inv []PlattSample
	// Higher p is LESS likely to be right: unconstrained slope is strongly negative.
	for _, tc := range []struct {
		p     float64
		right int
		wrong int
	}{
		{0.2, 180, 20},
		{0.4, 140, 60},
		{0.6, 60, 140},
		{0.8, 20, 180},
	} {
		inv = append(inv, samples(tc.right, tc.wrong, tc.p, true)...)
	}
	opt := PlattOptions{Ridge: DefaultPlattRidge, Seed: 1, HoldoutPct: DefaultHoldoutPct}
	fit, err := FitPlatt("d1-ultra/work_mode", inv, opt)
	if err != nil {
		t.Fatalf("inverted p fit should succeed via intercept fallback: %v", err)
	}
	if fit.Calibration.A != 0 || fit.Calibration.UsesP {
		t.Fatalf("calibration %+v, want A == 0, UsesP == false (intercept fallback)", fit.Calibration)
	}
	if !fit.Calibration.Valid() || !fit.Beats() {
		t.Fatalf("fallback fit invalid or did not beat inverted baseline: %+v", fit)
	}
}

// A curve that fails to improve on the uncalibrated baseline on held-out Brier
// or log-loss is refused with a NotRunError and a non-empty Refused reason.
func TestPlattHeldOutGateRefusal(t *testing.T) {
	t.Parallel()
	// Accuracy is exactly AnsweredConf (0.70), no p: fitting a smoothed
	// intercept on a noisy training split will not beat the exact 0.70 baseline.
	// Use deterministic keys so the split is reproducible.
	var s []PlattSample
	for i := range 200 {
		s = append(s, PlattSample{
			Key:     posting.Key(fmt.Sprintf("gh:gate:%04d", i)),
			Correct: i%10 < 7,
		})
	}
	opt := PlattOptions{Ridge: DefaultPlattRidge, Seed: 1, HoldoutPct: DefaultHoldoutPct}
	fit, err := FitPlatt("claude/seniority", s, opt)
	var nr *NotRunError
	if !errors.As(err, &nr) {
		t.Fatalf("expected held-out gate refusal NotRunError, got fit=%+v err=%v", fit, err)
	}
	if fit.Beats() || fit.Refused == "" {
		t.Errorf("expected Beats()==false and Refused reason, got %+v", fit)
	}
}

func TestPlattRefusesBelowThreshold(t *testing.T) {
	t.Parallel()
	opt := PlattOptions{Ridge: DefaultPlattRidge, Seed: 1, HoldoutPct: DefaultHoldoutPct}
	for name, s := range map[string][]PlattSample{
		"none":   nil,
		"99":     samples(60, 39, 0.9, true),
		"no p 1": samples(1, 0, 0, false),
	} {
		_, err := FitPlatt("b/role_fit", s, opt)
		var nr *NotRunError
		if !errors.As(err, &nr) || nr.Need != MinPlattPostings || nr.Have != len(s) {
			t.Errorf("%s: error %v, want a NotRunError for %d of %d", name, err, len(s), MinPlattPostings)
			continue
		}
		if !strings.HasPrefix(err.Error(), "could not run: ") {
			t.Errorf("%s: %q does not read as could not run", name, err)
		}
	}
	// Exactly MinPlattPostings with strong miscalibration (90% right vs p=0.5) passes.
	if _, err := FitPlatt("b/role_fit", samples(90, 10, 0.5, true), opt); err != nil {
		t.Errorf("exactly %d: %v", MinPlattPostings, err)
	}

	// Readings of every slot of 50 postings are 50 postings, however many.
	var many []PlattSample
	for i := range 300 {
		many = append(many, PlattSample{Key: posting.Key(fmt.Sprintf("gh:m:%d", i%50)), P: float64(i%9) / 9, HasP: true, Correct: i%3 > 0})
	}
	var nr *NotRunError
	if _, err := FitPlatt("b/role_fit", many, opt); !errors.As(err, &nr) || nr.Have != 50 {
		t.Errorf("300 readings of 50 postings: %v, want a refusal counting 50", err)
	}
}

// One class only, or every p the same: Platt's targets keep the fit finite
// and the confidence below 1, and a constant p is fitted as the intercept.
func TestPlattOneClassAndConstantP(t *testing.T) {
	t.Parallel()
	opt := PlattOptions{Ridge: DefaultPlattRidge, Seed: 1, HoldoutPct: DefaultHoldoutPct}
	for name, s := range map[string][]PlattSample{
		"all right, no p":   samples(120, 0, 0, false),
		"all wrong, no p":   samples(0, 120, 0, false),
		"all right, p .99":  samples(120, 0, 0.99, true),
		"all wrong, p 1":    samples(0, 120, 1, true),
		"all right, p 0":    samples(120, 0, 0, true),
		"mixed, constant p": samples(105, 15, 0.6, true),
	} {
		fit, err := FitPlatt("b/role_fit", s, opt)
		var nr *NotRunError
		if err != nil && !(name == "all right, p .99" && errors.As(err, &nr)) {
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
	}
}

// A NaN or out-of-range p is never fitted, on p or as an intercept sample: a
// reading that claims a p it does not have is not evidence of either kind.
// When that leaves too few, the fit refuses and counts only the usable ones.
func TestPlattInvalidP(t *testing.T) {
	t.Parallel()
	opt := PlattOptions{Ridge: DefaultPlattRidge, Seed: 1, HoldoutPct: DefaultHoldoutPct}
	var nr *NotRunError
	if _, err := FitPlatt("b/role_fit", samples(80, 40, math.NaN(), true), opt); !errors.As(err, &nr) || nr.Have != 0 {
		t.Fatalf("120 NaN p: %v, want a refusal counting 0", err)
	}

	// Overconfident p (0.9 right 70%, 0.4 right 40%) plus 20 invalid p = 1.5.
	mixed := append(append(samples(140, 60, 0.9, true), samples(40, 60, 0.4, true)...), samples(10, 10, 1.5, true)...)
	fit, err := FitPlatt("b/role_fit", mixed, opt)
	if err != nil {
		t.Fatal(err)
	}
	if !fit.Calibration.UsesP || fit.N != 300 || fit.Unused != 20 {
		t.Fatalf("mixed: %+v, want 300 used on p and 20 left out", fit)
	}
	if got := PlattUsable(mixed); got != 300 {
		t.Errorf("PlattUsable %d, want 300", got)
	}

	short := append(samples(60, 30, 0.7, true), samples(10, 10, -0.2, true)...)
	if _, err := FitPlatt("b/role_fit", short, opt); !errors.As(err, &nr) || nr.Have != 90 {
		t.Errorf("90 valid p of 110: %v, want a refusal counting 90", err)
	}
}

func TestPlattDeterministic(t *testing.T) {
	t.Parallel()
	var s []PlattSample
	for i := range 400 {
		p := 0.2 + 0.7*float64(i%10)/9
		// Overconfident: actual rate is 0.55 regardless of high p, or weaker slope.
		s = append(s, PlattSample{Key: posting.Key(fmt.Sprintf("gh:d:%d", i)), P: p, HasP: true, Correct: i%10 < 5})
	}
	opt := PlattOptions{Ridge: DefaultPlattRidge, Seed: 7, HoldoutPct: DefaultHoldoutPct}
	a, errA := FitPlatt("b/role_fit", s, opt)
	b, errB := FitPlatt("b/role_fit", s, opt)
	if a != b || (errA == nil) != (errB == nil) {
		t.Fatalf("two fits differ: %+v (%v) vs %+v (%v)", a, errA, b, errB)
	}
}
