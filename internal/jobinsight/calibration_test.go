package jobinsight

import (
	"math"
	"testing"
	"time"

	"github.com/bharathvbcr/Vani/internal/ledger"
	"github.com/bharathvbcr/Vani/internal/posting"
)

func fitConf(t *testing.T, w Weights, s Slot) float64 {
	t.Helper()
	return w.conf(roleFitName, s)
}

// A (backend, slot)'s calibration replaces AnsweredConf (no p) and the raw p
// (on p); a pair it does not name, an invalid calibration (including negative
// slope A < 0), or a p fit read without p keeps the hand rule.
func TestCalibrationReplacesConfidence(t *testing.T) {
	w := DefaultWeights()
	w.Calibration = map[CalibrationKey]Calibration{
		{Backend: "claude", Slot: "role_fit"}:   {B: math.Log(0.9 / 0.1)},          // intercept: .9
		{Backend: "d1-ultra", Slot: "role_fit"}: {A: 0.5, B: 0, UsesP: true},       // halves the logit
		{Backend: "runaway", Slot: "role_fit"}:  {A: 1, B: math.NaN()},             // never used
		{Backend: "too big", Slot: "role_fit"}:  {A: MaxCalibrationCoef + 1, B: 0}, // never used
		{Backend: "neg", Slot: "role_fit"}:      {A: -0.5, B: 0, UsesP: true},      // negative slope: never used
	}
	near := func(name string, got, want float64) {
		t.Helper()
		if math.Abs(got-want) > 1e-12 {
			t.Errorf("%s: conf %.15f, want %.15f", name, got, want)
		}
	}
	near("claude, answered, no p", fitConf(t, w, Slot{Value: "strong_fit", Answered: true, Backend: "claude"}), 0.9)
	near("claude, with p: intercept still", fitConf(t, w, Slot{Value: "strong_fit", Answered: true, HasP: true, P: 0.2, Backend: "claude"}), 0.9)
	// logit(.8) = ln 4; half of it is ln 2, so sigmoid gives 2/3.
	near("d1-ultra p .8", fitConf(t, w, Slot{Value: "strong_fit", Answered: true, HasP: true, P: 0.8, Backend: "d1-ultra"}), 2.0/3)
	near("d1-ultra without p: hand rule", fitConf(t, w, Slot{Value: "strong_fit", Answered: true, Backend: "d1-ultra"}), w.AnsweredConf)
	near("uncalibrated backend: raw p", fitConf(t, w, Slot{Value: "strong_fit", Answered: true, HasP: true, P: 0.44, Backend: "lappi"}), 0.44)
	near("runaway calibration: raw p", fitConf(t, w, Slot{Value: "strong_fit", Answered: true, HasP: true, P: 0.44, Backend: "runaway"}), 0.44)
	near("oversized calibration: hand rule", fitConf(t, w, Slot{Value: "strong_fit", Answered: true, Backend: "too big"}), w.AnsweredConf)
	near("negative slope calibration: raw p", fitConf(t, w, Slot{Value: "strong_fit", Answered: true, HasP: true, P: 0.44, Backend: "neg"}), 0.44)
	near("no backend recorded", fitConf(t, w, Slot{Value: "strong_fit", Answered: true}), w.AnsweredConf)
	near("not answered", fitConf(t, w, Slot{Value: "strong_fit", Backend: "claude"}), 0)
	// p of exactly 0 and 1 stay finite.
	for _, p := range []float64{0, 1} {
		if c := fitConf(t, w, Slot{Value: "strong_fit", Answered: true, HasP: true, P: p, Backend: "d1-ultra"}); !(c > 0 && c < 1) {
			t.Errorf("p %v: conf %v", p, c)
		}
	}
	// Disagreement still lowers a calibrated reading.
	near("claude disagreed", fitConf(t, w, Slot{Value: "strong_fit", Answered: true, Backend: "claude", Disagree: true, ShadowBackend: "local"}), 0.9*w.DisagreeConf)

	// Through Score: the calibrated backend's strong fit outranks the same
	// reading under the 0.70 rule.
	in := Inputs{RoleFit: Slot{Value: "strong_fit", Answered: true, Backend: "claude"}, AgeKnown: true}
	if hand, cal := Score(in), ScoreWith(in, w); !(cal.Match > hand.Match) {
		t.Errorf("calibrated match %v not above hand %v", cal.Match, hand.Match)
	}
}

// Calibration.Valid rejects negative slope A < 0, ensuring higher raw p never
// produces lower calibrated confidence.
func TestCalibrationRejectsNegativeSlope(t *testing.T) {
	for _, c := range []Calibration{
		{A: -0.001, B: 0, UsesP: true},
		{A: -1.5, B: 0.2, UsesP: true},
		{A: -0.1, B: 0, UsesP: false},
	} {
		if c.Valid() {
			t.Errorf("%+v: Valid() = true, want false", c)
		}
		if _, ok := c.Conf(0.8, true); ok {
			t.Errorf("%+v: Conf() returned ok = true, want false", c)
		}
	}
	// A == 0 is valid (intercept-only fallback).
	if c := (Calibration{A: 0, B: 0.5, UsesP: false}); !c.Valid() {
		t.Errorf("%+v: Valid() = false, want true", c)
	}
}

// BlendOf resolves calibration by (backend, slot): each triage slot uses only
// its own curve, uncalibrated slots fall back to the hand rule, and KBMatch
// never inherits any triage slot's curve.
func TestBlendOfPerSlotCalibrationAndKBMatchIsolation(t *testing.T) {
	w := DefaultWeights()
	w.Calibration = map[CalibrationKey]Calibration{
		{Backend: "d1-ultra", Slot: "role_fit"}:  {B: math.Log(0.9 / 0.1)}, // 0.9
		{Backend: "d1-ultra", Slot: "work_mode"}: {B: math.Log(0.2 / 0.8)}, // 0.2
		{Backend: "d1-ultra", Slot: ""}:          {B: math.Log(0.1 / 0.9)}, // empty slot must never apply
	}
	in := Inputs{
		RoleFit: Slot{Value: "strong_fit", Answered: true, HasP: true, P: 0.6, Backend: "d1-ultra"},
		KBMatch: Slot{Value: "core", Answered: true, HasP: true, P: 0.6, Backend: "d1-ultra"},
		Penalties: []Penalty{
			{Name: "work_mode", Slot: Slot{Value: "onsite", Answered: true, HasP: true, P: 0.6, Backend: "d1-ultra"}},
			{Name: "seniority", Slot: Slot{Value: "staff", Answered: true, HasP: true, P: 0.6, Backend: "d1-ultra"}},
		},
		AgeKnown: true,
	}
	res := ScoreWith(in, w)
	var fitC, kbC float64
	for _, f := range res.Factors {
		switch f.Name {
		case "fit":
			fitC = f.Conf
		case "kb_match":
			kbC = f.Conf
		}
	}
	if math.Abs(fitC-0.9) > 1e-12 {
		t.Errorf("role_fit conf = %.12f, want 0.9 (role_fit curve)", fitC)
	}
	// KBMatch must keep raw p (0.6), never inheriting role_fit (0.9) or empty-slot (0.1).
	if math.Abs(kbC-0.6) > 1e-12 {
		t.Errorf("kb_match conf = %.12f, want 0.6 (uncalibrated raw p)", kbC)
	}
	// Gate: work_mode penalty uses 0.2 curve, seniority (uncalibrated) uses raw p 0.6.
	wantGate := (1 - w.PenaltyStrength*0.2) * (1 - w.PenaltyStrength*0.6)
	if math.Abs(res.Gate-wantGate) > 1e-12 {
		t.Errorf("gate = %.12f, want %.12f (work_mode calibrated 0.2, seniority raw 0.6)", res.Gate, wantGate)
	}
}

func TestSlotOfReadsTheBackend(t *testing.T) {
	s := SlotOf(map[string]string{
		"triage.role_fit": "adjacent", "triage.role_fit.reading": "answered", "triage.role_fit.backend": " d1-ultra ",
	}, "role_fit")
	if s.Backend != "d1-ultra" {
		t.Errorf("backend %q", s.Backend)
	}
}

// ScoreOf ranks by the context's weights, and by the hand weights without.
func TestScoreOfUsesContextWeights(t *testing.T) {
	now := time.Date(2026, 10, 20, 0, 0, 0, 0, time.UTC)
	r := ledger.Record{Key: "gh:a:1", FirstSeen: now, Posting: posting.Posting{Key: "gh:a:1", Company: "A", PostedAt: now},
		Annotations: map[string]string{ledger.AnnCoverage: "90", "triage.role_fit": "mismatch_domain", "triage.role_fit.reading": "answered"}}
	c := NewRankContext([]ledger.Record{r}, nil, now)
	if got, want := c.ScoreOf(r), Score(InputsFor(r, c)); got.Score != want.Score {
		t.Fatalf("no weights: %v, want the hand %v", got.Score, want.Score)
	}
	w := DefaultWeights()
	w.Fit, w.Coverage = 0.01, 1
	c.Weights = &w
	if got, hand := c.ScoreOf(r), Score(InputsFor(r, c)); !(got.Score > hand.Score) {
		t.Errorf("coverage-led weights scored a high-coverage mismatch %v, hand %v", got.Score, hand.Score)
	}
}
