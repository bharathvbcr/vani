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
			"triage.seniority": "mid", "triage.seniority.reading": "answered", "triage.seniority.backend": "d1-ultra", "triage.seniority.p": "0.7500",
			"triage.sponsorship": "clear", "triage.sponsorship.reading": "answered", "triage.sponsorship.backend": "d1-ultra", "triage.sponsorship.p": "0.9000",
		}),
		rec("gh:a:2", map[string]string{
			"triage.role_fit": "adjacent", "triage.role_fit.reading": "answered", "triage.role_fit.backend": "d1-ultra", "triage.role_fit.p": "NaN",
			"triage.work_mode": "remote", "triage.work_mode.reading": "unsure", "triage.work_mode.backend": "claude",
		}),
		rec("gh:a:3", map[string]string{"triage.role_fit": "strong_fit", "triage.role_fit.reading": "answered"}), // no backend
		rec("gh:a:inh", map[string]string{
			ledger.AnnTriageInheritedFrom: "gh:a:1",
			"triage.role_fit":             "strong_fit", "triage.role_fit.reading": "answered", "triage.role_fit.backend": "d1-ultra", "triage.role_fit.p": "0.8000",
			"triage.work_mode": "remote", "triage.work_mode.reading": "answered", "triage.work_mode.backend": "claude",
		}),
	}
	labels := map[posting.Key]eval.Entry{
		"gh:a:1":    {Labels: map[string]string{"role_fit": "strong_fit", "work_mode": "onsite", "seniority": "mid", "sponsorship": "clear"}},
		"gh:a:2":    {Labels: map[string]string{"role_fit": "partial_fit", "work_mode": "remote"}},
		"gh:a:3":    {Labels: map[string]string{"role_fit": "strong_fit"}},
		"gh:a:inh":  {Labels: map[string]string{"role_fit": "strong_fit", "work_mode": "remote"}},
		"gh:a:gone": {Labels: map[string]string{"role_fit": "strong_fit"}},
		"gh:a:skip": {Labels: map[string]string{"role_fit": eval.Skip}},
	}
	got, missing, inherited := PlattSamples(recs, labels)
	if missing != 2 {
		t.Errorf("missing %d, want 2 (gone, skip)", missing)
	}
	if inherited != 1 {
		t.Errorf("inherited %d, want 1 (gh:a:inh)", inherited)
	}
	d1Fit := got["d1-ultra"]["role_fit"]
	if len(d1Fit) != 2 || !d1Fit[0].Correct || !d1Fit[0].HasP || d1Fit[0].P != 0.8 || d1Fit[1].Correct {
		t.Errorf("d1-ultra/role_fit samples %+v", d1Fit)
	}
	if d1Sen := got["d1-ultra"]["seniority"]; len(d1Sen) != 1 || !d1Sen[0].Correct || d1Sen[0].P != 0.75 {
		t.Errorf("d1-ultra/seniority samples %+v", d1Sen)
	}
	if d1Spon := got["d1-ultra"]["sponsorship"]; len(d1Spon) != 1 || !d1Spon[0].Correct || d1Spon[0].P != 0.9 {
		t.Errorf("d1-ultra/sponsorship samples %+v", d1Spon)
	}
	// "NaN" parses as a float; FitPlatt treats it as no valid p.
	// gh:a:inh must contribute zero samples to claude/work_mode or d1-ultra/role_fit.
	if cl := got["claude"]["work_mode"]; len(cl) != 1 || cl[0].Correct || cl[0].HasP {
		t.Errorf("claude/work_mode samples %+v (the unsure and inherited readings are excluded)", cl)
	}
	if len(got) != 2 {
		t.Errorf("backends %v", got)
	}
}
