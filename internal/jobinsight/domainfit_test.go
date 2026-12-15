package jobinsight

import (
	"math"
	"testing"
	"time"

	"github.com/bharathvbcr/Vani/internal/decide/jdtriage"
	"github.com/bharathvbcr/Vani/internal/ledger"
	"github.com/bharathvbcr/Vani/internal/posting"
)

func TestUseDomainFitDisabledPreservesBitForBitParity(t *testing.T) {
	w := DefaultWeights()
	if w.UseDomainFit {
		t.Fatal("DefaultWeights().UseDomainFit must be false by default")
	}
	base := Inputs{
		RoleFit:     Slot{Value: "mismatch_seniority", Answered: true, P: 0.92, HasP: true, Backend: "d1-ultra"},
		Seniority:   Slot{Value: "senior", Answered: true, P: 0.90, HasP: true},
		Coverage:    75,
		HasCoverage: true,
		AgeKnown:    true,
		AgeDays:     2,
		Penalties:   []Penalty{{Name: "seniority", Slot: Slot{Value: "senior", Answered: true, P: 0.90, HasP: true}}},
	}
	withDF := base
	withDF.DomainFit = Slot{Value: "strong_fit", Answered: true, P: 0.95, HasP: true, Backend: "d1-ultra"}

	gotBase := ScoreWith(base, w)
	gotWithDF := ScoreWith(withDF, w)
	if math.Float64bits(gotBase.Score) != math.Float64bits(gotWithDF.Score) ||
		math.Float64bits(gotBase.Relevance) != math.Float64bits(gotWithDF.Relevance) ||
		math.Float64bits(gotBase.Match) != math.Float64bits(gotWithDF.Match) ||
		math.Float64bits(gotBase.Gate) != math.Float64bits(gotWithDF.Gate) {
		t.Fatalf("UseDomainFit=false did not preserve bit-for-bit parity:\nbase=%+v\nwithDF=%+v", gotBase, gotWithDF)
	}
}

func TestUseDomainFitScoresDomainAndLeavesLevelToSeniorityPenalties(t *testing.T) {
	w := DefaultWeights()
	w.UseDomainFit = true

	// Senior role whose work matches TargetSummary: v2 role_fit says mismatch_seniority,
	// while domain_fit says strong_fit.
	in := Inputs{
		RoleFit:     Slot{Value: "mismatch_seniority", Answered: true, P: 0.95, HasP: true},
		DomainFit:   Slot{Value: "strong_fit", Answered: true, P: 0.90, HasP: true},
		Seniority:   Slot{Value: "senior", Answered: true, P: 0.90, HasP: true},
		Coverage:    70,
		HasCoverage: true,
		AgeKnown:    true,
		AgeDays:     1,
	}
	rOff := ScoreWith(in, DefaultWeights())
	rOn := ScoreWith(in, w)
	if !(rOn.Gate == 1.0 && rOff.Gate < 1.0) {
		t.Fatalf("expected domain_fit strong_fit to avoid mismatch_seniority gate: off.Gate=%v on.Gate=%v", rOff.Gate, rOn.Gate)
	}
	if !(rOn.Score > rOff.Score && rOn.Relevance > rOff.Relevance) {
		t.Fatalf("expected domain_fit strong_fit to outrank mismatch_seniority: off=%+v on=%+v", rOff, rOn)
	}

	// Adding an explicit seniority penalty applies cleanly to gate (once, not doubled).
	inWithSenPen := in
	inWithSenPen.Penalties = []Penalty{{Name: "seniority", Slot: Slot{Value: "senior", Answered: true, P: 0.50, HasP: true}}}
	rPen := ScoreWith(inWithSenPen, w)
	wantGate := 1 - w.PenaltyStrength*0.50
	if math.Abs(rPen.Gate-wantGate) > 1e-9 {
		t.Fatalf("seniority penalty gate = %v, want %v", rPen.Gate, wantGate)
	}

	// domain_fit mismatch_domain gates via Mismatch and leaves additive fit conf = 0.
	inMis := in
	inMis.DomainFit = Slot{Value: "mismatch_domain", Answered: true, P: 0.90, HasP: true}
	rMis := ScoreWith(inMis, w)
	wantMisGate := 1 - w.Mismatch*0.90
	if math.Abs(rMis.Gate-wantMisGate) > 1e-9 {
		t.Fatalf("mismatch_domain gate = %v, want %v", rMis.Gate, wantMisGate)
	}
	if rMis.Factors[0].Name != "fit" || rMis.Factors[0].Conf != 0 {
		t.Fatalf("mismatch_domain fit factor should have conf=0 (gated once): %+v", rMis.Factors[0])
	}

	// Ordering across the 4 domain_fit options: strong_fit > partial_fit > adjacent > mismatch_domain.
	opts := []string{"strong_fit", "partial_fit", "adjacent", "mismatch_domain"}
	var prev float64 = 101
	for _, opt := range opts {
		cur := in
		cur.DomainFit.Value = opt
		res := ScoreWith(cur, w)
		if !(res.Relevance < prev) {
			t.Errorf("expected monotonic relevance decrease at %s: prev=%v cur=%v", opt, prev, res.Relevance)
		}
		prev = res.Relevance
	}
}

func TestUseDomainFitAdversarialFallbacks(t *testing.T) {
	wOff := DefaultWeights()
	wOn := DefaultWeights()
	wOn.UseDomainFit = true

	base := Inputs{
		RoleFit:     Slot{Value: "partial_fit", Answered: true, P: 0.85, HasP: true},
		Coverage:    60,
		HasCoverage: true,
		AgeKnown:    true,
		AgeDays:     3,
	}
	want := ScoreWith(base, wOff)

	cases := []struct {
		name string
		df   Slot
	}{
		{"missing domain_fit", Slot{}},
		{"partial outage unavailable", Slot{Value: "strong_fit", Answered: false, P: 0.95, HasP: true}},
		{"malformed mismatch_seniority", Slot{Value: "mismatch_seniority", Answered: true, P: 0.95, HasP: true}},
		{"malformed unknown value", Slot{Value: "totally_bogus", Answered: true, P: 0.95, HasP: true}},
		{"malformed empty value", Slot{Value: "", Answered: true, P: 0.95, HasP: true}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			in := base
			in.DomainFit = tc.df
			got := ScoreWith(in, wOn)
			if math.Float64bits(got.Score) != math.Float64bits(want.Score) ||
				math.Float64bits(got.Gate) != math.Float64bits(want.Gate) {
				t.Errorf("%s: expected fallback to role_fit:\ngot =%+v\nwant=%+v", tc.name, got, want)
			}
		})
	}
}

func TestInputsForReadsDomainFitAndManualOverride(t *testing.T) {
	now := time.Date(2026, 12, 11, 0, 0, 0, 0, time.UTC)
	r := ledger.Record{
		Key:       "gh:acme:1",
		Status:    posting.Scored,
		FirstSeen: now,
		Annotations: map[string]string{
			"triage.role_fit":           "mismatch_seniority",
			"triage.role_fit.reading":   "answered",
			"triage.role_fit.p":         "0.91",
			"triage.domain_fit":         "strong_fit",
			"triage.domain_fit.reading": "answered",
			"triage.domain_fit.p":       "0.88",
			"triage.domain_fit.backend": "d1.3-ultra",
			"triage.seniority":          "senior",
			"triage.seniority.reading":  "answered",
			"triage.seniority.p":        "0.92",
		},
	}
	rc := NewRankContext([]ledger.Record{r}, nil, now)
	in := InputsFor(r, rc)
	if !in.DomainFit.Answered || in.DomainFit.Value != "strong_fit" || !in.DomainFit.HasP || in.DomainFit.P != 0.88 {
		t.Fatalf("InputsFor DomainFit = %+v", in.DomainFit)
	}

	// Manual reading overrides domain_fit when valid, ignores malformed values.
	rc.Manual = func(_ ledger.Record, slot string) (string, bool) {
		if slot == jdtriage.SlotDomainFit {
			return "partial_fit", true
		}
		return "", false
	}
	inMan := InputsFor(r, rc)
	if inMan.DomainFit.Backend != BackendManual || inMan.DomainFit.Value != "partial_fit" {
		t.Fatalf("manual DomainFit = %+v", inMan.DomainFit)
	}
	w := DefaultWeights()
	w.UseDomainFit = true
	b := BlendOf(inMan, w)
	if bk, rd := b.FitReading(); bk != BackendManual || rd != "partial_fit" {
		t.Fatalf("FitReading = (%q, %q), want (%q, %q)", bk, rd, BackendManual, "partial_fit")
	}

	// Malformed manual value for domain_fit (e.g. mismatch_seniority) is rejected.
	rc.Manual = func(_ ledger.Record, slot string) (string, bool) {
		if slot == jdtriage.SlotDomainFit {
			return "mismatch_seniority", true
		}
		return "", false
	}
	inBadMan := InputsFor(r, rc)
	if inBadMan.DomainFit.Backend == BackendManual {
		t.Fatalf("malformed manual domain_fit should not be accepted: %+v", inBadMan.DomainFit)
	}
}

func TestWeightsCalibratedAppliesCalibrationToDomainFit(t *testing.T) {
	slotCal := Calibration{A: 0.5, B: -0.8}
	backendCal := Calibration{A: 0.3, B: -1.2}
	dfSlot := Slot{Value: "strong_fit", Answered: true, P: 0.90, HasP: true, Backend: "d1.3-ultra"}

	// SlotCalibration takes precedence over backend Calibration for domain_fit.
	wBoth := DefaultWeights()
	wBoth.UseDomainFit = true
	wBoth.Calibration = map[string]Calibration{"d1.3-ultra": backendCal}
	wBoth.SlotCalibration = map[CalibrationKey]Calibration{
		{Backend: "d1.3-ultra", Slot: jdtriage.SlotDomainFit}: slotCal,
	}
	gotSlot, ok := wBoth.calibrated(jdtriage.SlotDomainFit, dfSlot)
	wantSlot, _ := slotCal.Conf(dfSlot.P, dfSlot.HasP)
	if !ok || math.Abs(gotSlot-wantSlot) > 1e-12 {
		t.Fatalf("SlotCalibration domain_fit = (%v, %v), want (%v, true)", gotSlot, ok, wantSlot)
	}

	// Backend-level Calibration applies as fallback when SlotCalibration lacks domain_fit.
	wFallback := DefaultWeights()
	wFallback.UseDomainFit = true
	wFallback.Calibration = map[string]Calibration{"d1.3-ultra": backendCal}
	gotFB, ok := wFallback.calibrated(jdtriage.SlotDomainFit, dfSlot)
	wantFB, _ := backendCal.Conf(dfSlot.P, dfSlot.HasP)
	if !ok || math.Abs(gotFB-wantFB) > 1e-12 {
		t.Fatalf("backend Calibration fallback domain_fit = (%v, %v), want (%v, true)", gotFB, ok, wantFB)
	}

	// Non-triage slots (kb_match, unknown) still never read triage Calibration.
	if c, ok := wFallback.calibrated("kb_match", dfSlot); ok || c != 0 {
		t.Fatalf("kb_match must not read triage Calibration: got (%v, %v)", c, ok)
	}

	// BlendOf applies calibrated domain_fit confidence when UseDomainFit is true.
	in := Inputs{
		RoleFit:     Slot{Value: "mismatch_seniority", Answered: true, P: 0.95, HasP: true, Backend: "d1.3-ultra"},
		DomainFit:   dfSlot,
		Coverage:    70,
		HasCoverage: true,
		AgeKnown:    true,
		AgeDays:     1,
	}
	uncal := DefaultWeights()
	uncal.UseDomainFit = true
	rUncal := ScoreWith(in, uncal)
	rSlotCal := ScoreWith(in, wBoth)
	if math.Abs(rSlotCal.Factors[0].Conf-wantSlot) > 1e-12 {
		t.Fatalf("BlendOf fit factor conf = %v, want calibrated %v", rSlotCal.Factors[0].Conf, wantSlot)
	}
	if rSlotCal.Factors[0].Conf == rUncal.Factors[0].Conf {
		t.Fatalf("calibrated domain_fit conf (%v) must differ from raw p (%v)", rSlotCal.Factors[0].Conf, rUncal.Factors[0].Conf)
	}

	// With UseDomainFit false, SlotCalibration for domain_fit does not affect scoring.
	wOffNoCal := DefaultWeights()
	wOffWithDFCal := DefaultWeights()
	wOffWithDFCal.SlotCalibration = wBoth.SlotCalibration
	rA := ScoreWith(in, wOffNoCal)
	rB := ScoreWith(in, wOffWithDFCal)
	if math.Float64bits(rA.Score) != math.Float64bits(rB.Score) || math.Float64bits(rA.Match) != math.Float64bits(rB.Match) {
		t.Fatalf("UseDomainFit=false must ignore domain_fit SlotCalibration: %+v vs %+v", rA, rB)
	}
}

func TestUseDomainFitSkipsRoleFitDropPenalty(t *testing.T) {
	now := time.Date(2026, 12, 14, 0, 0, 0, 0, time.UTC)
	makeRec := func(roleFit, domainFit, domainReading, workMode string) ledger.Record {
		ann := map[string]string{
			ledger.AnnCoverage:         "75",
			"triage.role_fit":          roleFit,
			"triage.role_fit.reading":  "answered",
			"triage.role_fit.p":        "0.95",
			"triage.seniority":         "senior",
			"triage.seniority.reading": "answered",
			"triage.seniority.p":       "0.90",
		}
		if domainReading != "" {
			ann["triage.domain_fit"] = domainFit
			ann["triage.domain_fit.reading"] = domainReading
			ann["triage.domain_fit.p"] = "0.90"
		}
		if workMode != "" {
			ann["triage.work_mode"] = workMode
			ann["triage.work_mode.reading"] = "answered"
			ann["triage.work_mode.p"] = "0.80"
		}
		return ledger.Record{
			Key:         "gh:acme:df",
			Status:      posting.Scored,
			FirstSeen:   now.Add(-24 * time.Hour),
			Posting:     posting.Posting{Key: "gh:acme:df", Company: "Acme", Title: "Senior Software Engineer"},
			Annotations: ann,
		}
	}

	wOn := DefaultWeights()
	wOn.UseDomainFit = true

	roleFitDrop := []DropRule{
		{Slot: "role_fit", Values: []string{"mismatch_domain", "mismatch_seniority"}},
	}

	// Non-mismatch domain_fit skips role_fit drop penalties (both mismatch_seniority and mismatch_domain).
	for _, rf := range []string{"mismatch_seniority", "mismatch_domain"} {
		r := makeRec(rf, "strong_fit", "answered", "")
		rc := NewRankContext([]ledger.Record{r}, nil, now)
		rc.DropRules = roleFitDrop
		rc.Weights = &wOn
		res := rc.ScoreOf(r)
		if res.Gate != 1.0 {
			t.Fatalf("UseDomainFit with strong_fit and role_fit=%s got Gate=%v, want 1.0", rf, res.Gate)
		}
	}

	// domain_fit=mismatch_domain with role_fit=mismatch_seniority applies only the domain_fit Mismatch gate.
	rMis := makeRec("mismatch_seniority", "mismatch_domain", "answered", "")
	rcMis := NewRankContext([]ledger.Record{rMis}, nil, now)
	rcMis.DropRules = roleFitDrop
	rcMis.Weights = &wOn
	resMis := rcMis.ScoreOf(rMis)
	wantMisGate := 1 - wOn.Mismatch*0.90
	if math.Abs(resMis.Gate-wantMisGate) > 1e-9 {
		t.Fatalf("UseDomainFit mismatch_domain with role_fit=mismatch_seniority got Gate=%v, want %v", resMis.Gate, wantMisGate)
	}

	// Non-role_fit drop rules (seniority, work_mode) still apply to Gate under UseDomainFit.
	rNonFit := makeRec("mismatch_seniority", "strong_fit", "answered", "onsite")
	rcNonFit := NewRankContext([]ledger.Record{rNonFit}, nil, now)
	rcNonFit.DropRules = []DropRule{
		{Slot: "role_fit", Values: []string{"mismatch_domain", "mismatch_seniority"}},
		{Slot: "seniority", Values: []string{"senior"}},
		{Slot: "work_mode", Values: []string{"onsite"}},
	}
	rcNonFit.Weights = &wOn
	resNonFit := rcNonFit.ScoreOf(rNonFit)
	wantNonFitGate := (1 - wOn.PenaltyStrength*0.90) * (1 - wOn.PenaltyStrength*0.80)
	if math.Abs(resNonFit.Gate-wantNonFitGate) > 1e-9 {
		t.Fatalf("UseDomainFit with seniority+work_mode drop rules got Gate=%v, want %v", resNonFit.Gate, wantNonFitGate)
	}

	// When domain_fit is missing, unanswered, or malformed, usingDomainFit is false and role_fit penalties apply.
	fallbackCases := []struct {
		name   string
		dfVal  string
		dfRead string
	}{
		{"missing", "", ""},
		{"unanswered", "strong_fit", "unavailable"},
		{"malformed", "totally_bogus", "answered"},
	}
	for _, tc := range fallbackCases {
		t.Run(tc.name, func(t *testing.T) {
			r := makeRec("mismatch_seniority", tc.dfVal, tc.dfRead, "")
			rc := NewRankContext([]ledger.Record{r}, nil, now)
			rc.DropRules = roleFitDrop
			rc.Weights = &wOn
			res := rc.ScoreOf(r)
			wantGate := 1 - wOn.Mismatch*0.95
			if math.Abs(res.Gate-wantGate) > 1e-9 {
				t.Fatalf("%s: fallback to role_fit got Gate=%v, want %v", tc.name, res.Gate, wantGate)
			}
		})
	}
}
