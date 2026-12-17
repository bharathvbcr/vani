package pipeline

import (
	"math"
	"testing"

	"github.com/bharathvbcr/Vani/internal/jobinsight"
	"github.com/bharathvbcr/Vani/internal/ledger"
	"github.com/bharathvbcr/Vani/internal/posting"
	"github.com/bharathvbcr/decide"
)

func TestDropPolicyUsesSharedCalibrationResolver(t *testing.T) {
	// Platt curve that pulls an overconfident raw 0.95 down to 0.70 (below 0.85),
	// and a second curve that lifts raw 0.70 up to 0.92 (above 0.85).
	weights := jobinsight.DefaultWeights()
	weights.Calibration = map[string]jobinsight.Calibration{
		"d1-ultra": {B: math.Log(0.70 / 0.30)}, // fallback: 0.70
	}
	weights.SlotCalibration = map[jobinsight.CalibrationKey]jobinsight.Calibration{
		{Backend: "d1-ultra", Slot: "seniority"}: {B: math.Log(0.92 / 0.08)}, // slot override: 0.92
		{Backend: "lappi", Slot: "work_mode"}:    {B: math.Log(0.60 / 0.40)}, // pulls lappi below 0.80
	}

	policy := DropPolicy{
		OpenRouter:  "d1-ultra",
		Calibration: weights.CalibrationResolver(),
		Rules: []DropRule{
			{Slot: "work_mode", Values: []string{"onsite"}, MinOpenRouterProb: 0.85, MinLappiScore: 0.80},
			{Slot: "seniority", Values: []string{"staff_plus"}, MinOpenRouterProb: 0.85},
		},
	}

	// 1. OpenRouter work_mode raw p=0.95 falls back to calibrated 0.70 < 0.85 -> kept (Triaged).
	ansOverconfident := decide.Answer{
		Backend: "d1-ultra",
		Slots: map[string]decide.SlotReading{
			"work_mode": {Reading: decide.Answered, Value: "onsite", Jev: &decide.JevCalib{Probability: 0.95}},
			"seniority": {Reading: decide.Answered, Value: "senior", Jev: &decide.JevCalib{Probability: 0.90}},
		},
	}
	if st, _ := policy.Evaluate(ansOverconfident); st != posting.Triaged {
		t.Fatalf("overconfident work_mode calibrated to 0.70 < 0.85: status = %s, want Triaged", st)
	}
	// Rule 7: Evaluate must never mutate the Answer's raw probability.
	if ansOverconfident.Slots["work_mode"].Jev.Probability != 0.95 {
		t.Fatalf("Evaluate mutated Jev.Probability to %v", ansOverconfident.Slots["work_mode"].Jev.Probability)
	}

	// 2. OpenRouter seniority raw p=0.70 is lifted by slot curve to 0.92 >= 0.85 -> Dropped.
	ansLifted := decide.Answer{
		Backend: "d1-ultra",
		Slots: map[string]decide.SlotReading{
			"work_mode": {Reading: decide.Answered, Value: "remote", Jev: &decide.JevCalib{Probability: 0.95}},
			"seniority": {Reading: decide.Answered, Value: "staff_plus", Jev: &decide.JevCalib{Probability: 0.70}},
		},
	}
	if st, _ := policy.Evaluate(ansLifted); st != posting.Dropped {
		t.Fatalf("seniority calibrated to 0.92 >= 0.85: status = %s, want Dropped", st)
	}

	// 3. Lappi work_mode raw score=0.95 is pulled by slot curve to 0.60 < 0.80 -> Triaged.
	ansLappi := decide.Answer{
		Backend: "lappi",
		Slots: map[string]decide.SlotReading{
			"work_mode": {Reading: decide.Answered, Value: "onsite", Lappi: &decide.LappiCalib{Score: 0.95}},
			"seniority": {Reading: decide.Answered, Value: "senior", Lappi: &decide.LappiCalib{Score: 0.90}},
		},
	}
	if st, _ := policy.Evaluate(ansLappi); st != posting.Triaged {
		t.Fatalf("lappi work_mode calibrated to 0.60 < 0.80: status = %s, want Triaged", st)
	}

	// 4. Rule 7: missing or outaged ruled slot is never dropped.
	ansMissing := decide.Answer{
		Backend: "d1-ultra",
		Slots: map[string]decide.SlotReading{
			"work_mode": {Reading: decide.Unavailable, Detail: "timeout"},
		},
	}
	if st, _ := policy.Evaluate(ansMissing); st != posting.Unsure {
		t.Fatalf("missing/outaged slots: status = %s, want Unsure", st)
	}
}

func TestTriageAnnotationsRoundTripLappiCheckpointVersion(t *testing.T) {
	ans := decide.Answer{
		Backend:           "lappi",
		CheckpointVersion: "ckpt-2026-12-16",
		Slots: map[string]decide.SlotReading{
			"work_mode": {
				Reading: decide.Answered,
				Value:   "remote",
				Lappi: &decide.LappiCalib{
					Score:             0.91,
					ConformalSet:      []string{"remote"},
					CheckpointVersion: "ckpt-2026-12-16",
				},
			},
		},
	}
	ann := triageAnnotations(ans)
	if got := ann[ledger.AnnTriageLappiVersion]; got != "ckpt-2026-12-16" {
		t.Fatalf("AnnTriageLappiVersion = %q, want ckpt-2026-12-16", got)
	}
	if got := ann[ledger.AnnTriagePrefix+"work_mode"+ledger.AnnTriageSuffixLappiVersion]; got != "ckpt-2026-12-16" {
		t.Fatalf("slot lappi_version = %q, want ckpt-2026-12-16", got)
	}
	rebuilt := answerFromAnnotations(ann)
	if rebuilt.CheckpointVersion != "ckpt-2026-12-16" {
		t.Fatalf("rebuilt Answer.CheckpointVersion = %q, want ckpt-2026-12-16", rebuilt.CheckpointVersion)
	}
	if wm := rebuilt.Slots["work_mode"]; wm.Lappi == nil || wm.Lappi.CheckpointVersion != "ckpt-2026-12-16" {
		t.Fatalf("rebuilt work_mode LappiCalib = %+v, want CheckpointVersion ckpt-2026-12-16", wm.Lappi)
	}
}
