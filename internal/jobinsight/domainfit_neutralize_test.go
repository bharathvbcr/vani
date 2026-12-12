package jobinsight

import "testing"

// UseDomainFit and NeutralizeSparedFit together (PRs #267 and #268): a posting
// scored on an answered domain_fit is never "spared", so neutralizing has no
// effect on it; one that falls back to role_fit is spared and neutralized as
// before.
func TestNeutralizeSparedFitAppliesOnlyOnRoleFitPath(t *testing.T) {
	in := Inputs{
		RoleFit:   Slot{Value: mismatchSeniority, Answered: true},
		DomainFit: Slot{Value: "strong_fit", Answered: true},
		Seniority: Slot{Value: "mid", Answered: true},
	}
	df := DefaultWeights()
	df.UseDomainFit = true
	both := df
	both.SpareSeniorityMismatch = []string{"mid"}
	both.NeutralizeSparedFit = true
	if a, b := ScoreWith(in, df).Relevance, ScoreWith(in, both).Relevance; a != b {
		t.Fatalf("domain_fit path: relevance %v with neutralize, %v without; want equal", b, a)
	}

	// No domain_fit reading: falls back to role_fit, where sparing and
	// neutralizing apply exactly as with UseDomainFit off.
	fallback := in
	fallback.DomainFit = Slot{}
	plain := DefaultWeights()
	plain.SpareSeniorityMismatch = []string{"mid"}
	plain.NeutralizeSparedFit = true
	if a, b := ScoreWith(fallback, plain).Relevance, ScoreWith(fallback, both).Relevance; a != b {
		t.Fatalf("fallback path: relevance %v with UseDomainFit, %v without; want equal", b, a)
	}
	if a, b := ScoreWith(fallback, both).Relevance, ScoreWith(fallback, df).Relevance; a == b {
		t.Fatalf("fallback path: sparing changed nothing (%v)", a)
	}
}
