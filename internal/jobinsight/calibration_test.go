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
	return w.conf("role_fit", s)
}

// A backend's calibration replaces AnsweredConf (no p) and the raw p (on p);
// a backend it does not name, an invalid calibration, or a p fit read without
// p keeps the hand rule.
func TestCalibrationReplacesConfidence(t *testing.T) {
	w := DefaultWeights()
	w.Calibration = map[string]Calibration{
		"claude":   {B: math.Log(0.9 / 0.1)},          // intercept: .9
		"d1-ultra": {A: 0.5, B: 0, UsesP: true},       // halves the logit
		"runaway":  {A: 1, B: math.NaN()},             // never used
		"too big":  {A: MaxCalibrationCoef + 1, B: 0}, // never used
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

func TestCalibrationRejectsNegativeSlope(t *testing.T) {
	for name, c := range map[string]Calibration{
		"negative A with p":    {A: -0.5, B: 0.2, UsesP: true},
		"tiny negative A":      {A: -1e-9, B: 0, UsesP: true},
		"negative A intercept": {A: -1, B: 0.5, UsesP: false},
	} {
		if c.Valid() {
			t.Errorf("%s: Valid() = true, want false", name)
		}
		if _, ok := c.Conf(0.8, true); ok {
			t.Errorf("%s: Conf() ok = true, want false", name)
		}
	}
	// A == 0 is valid (intercept-only or flat curve).
	if !(Calibration{A: 0, B: 1.0, UsesP: true}).Valid() {
		t.Error("A == 0 should be valid")
	}
}

func TestCalibrationSlotPrecedenceAndKBMatchIsolation(t *testing.T) {
	w := DefaultWeights()
	w.Calibration = map[string]Calibration{
		"d1-ultra": {B: math.Log(0.6 / 0.4)}, // backend fallback: 0.6
	}
	w.SlotCalibration = map[CalibrationKey]Calibration{
		{Backend: "d1-ultra", Slot: "role_fit"}:    {B: math.Log(0.9 / 0.1)}, // slot curve: 0.9
		{Backend: "d1-ultra", Slot: "sponsorship"}: {B: math.Log(0.8 / 0.2)}, // slot curve: 0.8
	}

	near := func(name string, got, want float64) {
		t.Helper()
		if math.Abs(got-want) > 1e-12 {
			t.Errorf("%s: got %.15f, want %.15f", name, got, want)
		}
	}

	s := Slot{Value: "strong_fit", Answered: true, HasP: true, P: 0.95, Backend: "d1-ultra"}
	// Slot-specific curve overrides backend fallback.
	near("role_fit uses slot curve", w.conf("role_fit", s), 0.9)
	near("sponsorship uses slot curve", w.conf("sponsorship", s), 0.8)
	// Sparse triage slots fall back to backend curve.
	near("work_mode uses backend fallback", w.conf("work_mode", s), 0.6)
	near("seniority uses backend fallback", w.conf("seniority", s), 0.6)
	// Non-triage slots (including kb_match and unknown names) never use triage fallback.
	near("kb_match bypasses triage fallback", w.conf("kb_match", s), 0.95)
	near("unknown slot bypasses triage fallback", w.conf("other_slot", s), 0.95)
	near("empty slot bypasses triage fallback", w.conf("", s), 0.95)

	// Verify through BlendOf: RoleFit gets slot curve (0.9), work_mode penalty gets
	// backend fallback (0.6), sponsorship penalty gets slot curve (0.8), and KBMatch
	// uses its own uncalibrated P (0.95) even though its backend is d1-ultra.
	in := Inputs{
		RoleFit: Slot{Value: "strong_fit", Answered: true, HasP: true, P: 0.5, Backend: "d1-ultra"},
		KBMatch: Slot{Value: "core", Answered: true, HasP: true, P: 0.95, Backend: "d1-ultra"},
		Penalties: []Penalty{
			{Name: "work_mode", Slot: Slot{Value: "onsite", Answered: true, HasP: true, P: 0.5, Backend: "d1-ultra"}},
			{Name: "sponsorship", Slot: Slot{Value: "no_sponsorship", Answered: true, HasP: true, P: 0.5, Backend: "d1-ultra"}},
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
	near("BlendOf RoleFit conf", fitC, 0.9)
	near("BlendOf KBMatch conf (uncalibrated)", kbC, 0.95)
	wantGate := (1 - w.PenaltyStrength*0.6) * (1 - w.PenaltyStrength*0.8)
	near("BlendOf Penalties gate", res.Gate, wantGate)
}

func TestCalibrationResolverKBMatchAndAllowlist(t *testing.T) {
	w := DefaultWeights()
	w.Calibration = map[string]Calibration{
		"d1-ultra": {B: math.Log(0.6 / 0.4)}, // backend fallback: 0.6
	}
	w.SlotCalibration = map[CalibrationKey]Calibration{
		{Backend: "d1-ultra", Slot: "role_fit"}:   {A: 0.5, B: 0, UsesP: true},
		{Backend: "d1-ultra", Slot: "domain_fit"}: {B: math.Log(0.85 / 0.15)},
		{Backend: "d1-ultra", Slot: SlotKBMatch}:  {B: math.Log(0.75 / 0.25)},
		// Even if a non-allowlisted slot is injected directly into the map,
		// CalibrationResolver must refuse it.
		{Backend: "d1-ultra", Slot: "category"}: {B: math.Log(0.99 / 0.01)},
	}
	r := w.CalibrationResolver()

	near := func(name string, got, want float64) {
		t.Helper()
		if math.Abs(got-want) > 1e-12 {
			t.Errorf("%s: got %.15f, want %.15f", name, got, want)
		}
	}

	// Slot-specific curve for kb_match works through CalibrationResolver and Weights.
	if c, ok := r.Resolve("d1-ultra", SlotKBMatch, 0.95, true); !ok {
		t.Fatal("Resolve(kb_match) = false, want true")
	} else {
		near("Resolve kb_match", c, 0.75)
	}
	kbSlot := Slot{Value: "core", Answered: true, HasP: true, P: 0.95, Backend: "d1-ultra"}
	near("Weights.conf kb_match uses explicit slot curve", w.conf(SlotKBMatch, kbSlot), 0.75)

	// kb_match still never reads backend-level fallback when no kb_match slot curve exists.
	rNoKB := NewCalibrationResolver(w.Calibration, map[CalibrationKey]Calibration{
		{Backend: "d1-ultra", Slot: "role_fit"}: {B: math.Log(0.9 / 0.1)},
	})
	if c, ok := rNoKB.Resolve("d1-ultra", SlotKBMatch, 0.95, true); ok || c != 0 {
		t.Fatalf("kb_match must not read backend fallback: got (%v, %v)", c, ok)
	}
	// Triage slots fall back to backend-level calibration.
	if c, ok := rNoKB.Resolve("d1-ultra", "work_mode", 0.95, true); !ok {
		t.Fatal("Resolve(work_mode) fallback = false, want true")
	} else {
		near("Resolve work_mode fallback", c, 0.6)
	}
	// domain_fit resolves via slot curve.
	if c, ok := r.Resolve("d1-ultra", "domain_fit", 0.5, true); !ok {
		t.Fatal("Resolve(domain_fit) = false, want true")
	} else {
		near("Resolve domain_fit", c, 0.85)
	}
	// Non-allowlisted slots and empty backend are rejected.
	for _, tc := range []struct{ backend, slot string }{
		{"d1-ultra", "category"},
		{"d1-ultra", "unknown_slot"},
		{"d1-ultra", ""},
		{"", "role_fit"},
	} {
		if c, ok := r.Resolve(tc.backend, tc.slot, 0.9, true); ok || c != 0 {
			t.Errorf("Resolve(%q, %q) = (%v, %v), want (0, false)", tc.backend, tc.slot, c, ok)
		}
	}
}
