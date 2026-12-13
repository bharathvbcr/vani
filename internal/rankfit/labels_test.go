package rankfit

import (
	"testing"

	"github.com/bharathvbcr/Vani/internal/eval"
	"github.com/bharathvbcr/Vani/internal/ledger"
	"github.com/bharathvbcr/Vani/internal/posting"
)

func rec(key string, ann map[string]string) ledger.Record {
	return ledger.Record{Key: posting.Key(key), Annotations: ann}
}

func TestPlattSamples(t *testing.T) {
	t.Parallel()
	recs := []ledger.Record{
		rec("gh:a:1", map[string]string{
			"triage.role_fit": "strong_fit", "triage.role_fit.reading": "answered", "triage.role_fit.backend": "d1-ultra", "triage.role_fit.p": "0.8000",
			"triage.work_mode": "remote", "triage.work_mode.reading": "answered", "triage.work_mode.backend": "claude",
		}),
		rec("gh:a:2", map[string]string{
			"triage.role_fit": "adjacent", "triage.role_fit.reading": "answered", "triage.role_fit.backend": "d1-ultra", "triage.role_fit.p": "NaN",
			"triage.work_mode": "remote", "triage.work_mode.reading": "unsure", "triage.work_mode.backend": "claude",
		}),
		rec("gh:a:3", map[string]string{"triage.role_fit": "strong_fit", "triage.role_fit.reading": "answered"}), // no backend
	}
	labels := map[posting.Key]eval.Entry{
		"gh:a:1":    {Labels: map[string]string{"role_fit": "strong_fit", "work_mode": "onsite"}},
		"gh:a:2":    {Labels: map[string]string{"role_fit": "partial_fit", "work_mode": "remote"}},
		"gh:a:3":    {Labels: map[string]string{"role_fit": "strong_fit"}},
		"gh:a:gone": {Labels: map[string]string{"role_fit": "strong_fit"}},
		"gh:a:skip": {Labels: map[string]string{"role_fit": eval.Skip}},
	}
	got := PlattSamples(recs, labels)
	if got.Missing != 2 {
		t.Errorf("missing %d, want 2 (gone, skip)", got.Missing)
	}
	if got.Inherited != 0 {
		t.Errorf("inherited %d, want 0", got.Inherited)
	}
	d1 := got.ByBackend["d1-ultra"]
	if len(d1) != 2 || !d1[0].Correct || !d1[0].HasP || d1[0].P != 0.8 || d1[0].Slot != "role_fit" || d1[1].Correct {
		t.Errorf("d1-ultra samples %+v", d1)
	}
	// "NaN" parses as a float; FitPlatt treats it as no valid p.
	if cl := got.ByBackend["claude"]; len(cl) != 1 || cl[0].Correct || cl[0].HasP || cl[0].Slot != "work_mode" {
		t.Errorf("claude samples %+v (the unsure reading is not one)", cl)
	}
	if len(got.ByBackend) != 2 {
		t.Errorf("backends %v", got.ByBackend)
	}
	if len(got.BySlot["d1-ultra"]["role_fit"]) != 2 || len(got.BySlot["claude"]["work_mode"]) != 1 {
		t.Errorf("bySlot %+v", got.BySlot)
	}
}

func TestPlattSamplesExcludesInheritedAndPartitionsSlots(t *testing.T) {
	t.Parallel()
	recs := []ledger.Record{
		rec("gh:a:1", map[string]string{
			"triage.role_fit": "strong_fit", "triage.role_fit.reading": "answered", "triage.role_fit.backend": "d1-ultra", "triage.role_fit.p": "0.9",
			"triage.sponsorship": "ok", "triage.sponsorship.reading": "answered", "triage.sponsorship.backend": "d1-ultra", "triage.sponsorship.p": "0.8",
		}),
		rec("gh:a:2", map[string]string{
			ledger.AnnTriageInheritedFrom: "gh:a:1",
			"triage.role_fit":             "strong_fit", "triage.role_fit.reading": "answered", "triage.role_fit.backend": "d1-ultra", "triage.role_fit.p": "0.9",
			"triage.sponsorship": "ok", "triage.sponsorship.reading": "answered", "triage.sponsorship.backend": "d1-ultra", "triage.sponsorship.p": "0.8",
		}),
		rec("gh:a:3", map[string]string{
			ledger.AnnTriageInheritedFrom: "gh:a:1",
			"triage.work_mode":            "remote", "triage.work_mode.reading": "answered", "triage.work_mode.backend": "d1-ultra", "triage.work_mode.p": "0.7",
		}),
	}
	labels := map[posting.Key]eval.Entry{
		"gh:a:1": {Labels: map[string]string{"role_fit": "strong_fit", "sponsorship": "ok"}},
		"gh:a:2": {Labels: map[string]string{"role_fit": "strong_fit", "sponsorship": "ok"}},
		"gh:a:3": {Labels: map[string]string{"work_mode": "remote"}},
	}
	got := PlattSamples(recs, labels)
	if got.Inherited != 2 {
		t.Fatalf("inherited %d, want 2", got.Inherited)
	}
	if got.Missing != 0 {
		t.Fatalf("missing %d, want 0", got.Missing)
	}
	if len(got.ByBackend["d1-ultra"]) != 2 {
		t.Fatalf("pooled samples %d, want 2 (inherited excluded)", len(got.ByBackend["d1-ultra"]))
	}
	if len(got.BySlot["d1-ultra"]["role_fit"]) != 1 || len(got.BySlot["d1-ultra"]["sponsorship"]) != 1 || len(got.BySlot["d1-ultra"]["work_mode"]) != 0 {
		t.Fatalf("slot partition %+v", got.BySlot["d1-ultra"])
	}
}

func TestPlattSamplesIncludesDomainFit(t *testing.T) {
	t.Parallel()
	recs := []ledger.Record{
		rec("gh:a:1", map[string]string{
			"triage.domain_fit": "strong_fit", "triage.domain_fit.reading": "answered", "triage.domain_fit.backend": "d1-ultra", "triage.domain_fit.p": "0.85",
		}),
		rec("gh:a:2", map[string]string{
			"triage.domain_fit": "adjacent", "triage.domain_fit.reading": "answered", "triage.domain_fit.backend": "d1-ultra", "triage.domain_fit.p": "0.65",
		}),
		rec("gh:a:3", map[string]string{
			"triage.domain_fit": "strong_fit", "triage.domain_fit.reading": "unsure", "triage.domain_fit.backend": "d1-ultra", "triage.domain_fit.p": "0.55",
		}),
	}
	labels := map[posting.Key]eval.Entry{
		"gh:a:1": {Labels: map[string]string{"domain_fit": "strong_fit"}},
		"gh:a:2": {Labels: map[string]string{"domain_fit": "mismatch_domain"}},
		"gh:a:3": {Labels: map[string]string{"domain_fit": "strong_fit"}},
	}
	got := PlattSamples(recs, labels)
	df := got.BySlot["d1-ultra"]["domain_fit"]
	if len(df) != 2 {
		t.Fatalf("domain_fit samples = %+v, want 2", df)
	}
	if !df[0].Correct || !df[0].HasP || df[0].P != 0.85 || df[0].Slot != "domain_fit" {
		t.Errorf("df[0] = %+v", df[0])
	}
	if df[1].Correct || !df[1].HasP || df[1].P != 0.65 || df[1].Slot != "domain_fit" {
		t.Errorf("df[1] = %+v", df[1])
	}
	if len(got.ByBackend["d1-ultra"]) != 2 {
		t.Errorf("ByBackend[d1-ultra] = %+v, want 2", got.ByBackend["d1-ultra"])
	}
}
