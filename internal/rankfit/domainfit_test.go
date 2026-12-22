package rankfit

import (
	"testing"
	"time"

	"github.com/bharathvbcr/Vani/internal/decide/jdtriage"
	"github.com/bharathvbcr/Vani/internal/eval"
	"github.com/bharathvbcr/Vani/internal/jobinsight"
	"github.com/bharathvbcr/Vani/internal/ledger"
	"github.com/bharathvbcr/Vani/internal/posting"
)

func TestFileValidateAcceptsDomainFitSlotCalibration(t *testing.T) {
	f := File{
		V:        FileVersion,
		FittedAt: time.Date(2026, 12, 13, 0, 0, 0, 0, time.UTC),
		SlotCalibration: map[string]map[string]jobinsight.Calibration{
			"d1.3-ultra": {
				jdtriage.SlotDomainFit: {A: 0.75, B: -0.2},
			},
		},
	}
	if err := f.Validate(); err != nil {
		t.Fatalf("Validate rejected domain_fit SlotCalibration: %v", err)
	}
	w := f.Apply(jobinsight.DefaultWeights())
	got, ok := w.SlotCalibration[jobinsight.CalibrationKey{Backend: "d1.3-ultra", Slot: jdtriage.SlotDomainFit}]
	if !ok || got.A != 0.75 || got.B != -0.2 {
		t.Fatalf("Apply did not preserve domain_fit SlotCalibration: %+v", w.SlotCalibration)
	}

	// kb_match is also a valid SlotCalibration key.
	kb := f
	kb.SlotCalibration = map[string]map[string]jobinsight.Calibration{
		"d1.3-ultra": {
			"kb_match": {A: 0.75, B: -0.2},
		},
	}
	if err := kb.Validate(); err != nil {
		t.Fatalf("Validate rejected kb_match SlotCalibration: %v", err)
	}
	wkb := kb.Apply(jobinsight.DefaultWeights())
	if got, ok := wkb.SlotCalibration[jobinsight.CalibrationKey{Backend: "d1.3-ultra", Slot: "kb_match"}]; !ok || got.A != 0.75 || got.B != -0.2 {
		t.Fatalf("Apply did not preserve kb_match SlotCalibration: %+v", wkb.SlotCalibration)
	}

	// Unknown non-calibratable slots must still be rejected.
	bad := f
	bad.SlotCalibration = map[string]map[string]jobinsight.Calibration{
		"d1.3-ultra": {
			"unknown_slot": {A: 0.75, B: -0.2},
		},
	}
	if err := bad.Validate(); err == nil {
		t.Fatal("Validate must reject unknown slot key")
	}
}

func TestPlattSamplesCollectsDomainFit(t *testing.T) {
	recs := []ledger.Record{
		{
			Key: "gh:a:1",
			Annotations: map[string]string{
				"triage.role_fit":           "mismatch_seniority",
				"triage.role_fit.reading":   "answered",
				"triage.role_fit.backend":   "d1.3-ultra",
				"triage.role_fit.p":         "0.92",
				"triage.domain_fit":         "strong_fit",
				"triage.domain_fit.reading": "answered",
				"triage.domain_fit.backend": "d1.3-ultra",
				"triage.domain_fit.p":       "0.88",
			},
		},
		{
			Key: "gh:a:2",
			Annotations: map[string]string{
				"triage.domain_fit":         "mismatch_domain",
				"triage.domain_fit.reading": "answered",
				"triage.domain_fit.backend": "d1.3-ultra",
				"triage.domain_fit.p":       "0.81",
			},
		},
		{
			Key: "gh:a:3",
			Annotations: map[string]string{
				"triage.domain_fit":           "strong_fit",
				"triage.domain_fit.reading":   "answered",
				"triage.domain_fit.backend":   "d1.3-ultra",
				"triage.domain_fit.p":         "0.90",
				ledger.AnnTriageInheritedFrom: "gh:a:1",
			},
		},
	}
	labels := map[posting.Key]eval.Entry{
		"gh:a:1": {Key: "gh:a:1", Labels: map[string]string{"role_fit": "mismatch_seniority", jdtriage.SlotDomainFit: "strong_fit"}},
		"gh:a:2": {Key: "gh:a:2", Labels: map[string]string{jdtriage.SlotDomainFit: "partial_fit"}},
		"gh:a:3": {Key: "gh:a:3", Labels: map[string]string{jdtriage.SlotDomainFit: "strong_fit"}},
	}

	got := PlattSamples(recs, labels, eval.Names{})
	if got.Inherited != 1 {
		t.Fatalf("Inherited = %d, want 1", got.Inherited)
	}
	df := got.BySlot["d1.3-ultra"][jdtriage.SlotDomainFit]
	if len(df) != 2 {
		t.Fatalf("domain_fit samples = %+v, want 2", df)
	}
	if df[0].Key != "gh:a:1" || !df[0].Correct || !df[0].HasP || df[0].P != 0.88 {
		t.Errorf("sample[0] = %+v", df[0])
	}
	if df[1].Key != "gh:a:2" || df[1].Correct || !df[1].HasP || df[1].P != 0.81 {
		t.Errorf("sample[1] = %+v", df[1])
	}
	// ByBackend includes both role_fit (1) and domain_fit (2).
	if len(got.ByBackend["d1.3-ultra"]) != 3 {
		t.Fatalf("ByBackend[d1.3-ultra] = %d, want 3", len(got.ByBackend["d1.3-ultra"]))
	}
}
