package jobinsight

import "testing"

// SpareSeniorityMismatch only loosens: a mismatch_seniority reading at a
// spared level loses its gate and its fit part, so the posting ranks at least
// as high; at any other level, with no seniority reading, or with the list
// empty, nothing changes.
func TestSpareSeniorityMismatchOnlyLoosensAtListedLevels(t *testing.T) {
	base := DefaultWeights()
	spare := base
	spare.SpareSeniorityMismatch = []string{"mid", " senior "}
	slot := func(v string, answered bool) Slot { return Slot{Value: v, Answered: answered, P: 0.95, HasP: true} }
	in := func(roleFit string, sen Slot) Inputs {
		return Inputs{RoleFit: slot(roleFit, true), Seniority: sen, Coverage: 60, HasCoverage: true, AgeKnown: true, AgeDays: 1}
	}
	cases := []struct {
		name    string
		in      Inputs
		changes bool
	}{
		{"senior mismatch is spared", in("mismatch_seniority", slot("senior", true)), true},
		{"mid mismatch is spared", in("mismatch_seniority", slot("mid", true)), true},
		{"staff_plus is not listed", in("mismatch_seniority", slot("staff_plus", true)), false},
		{"manager is not listed", in("mismatch_seniority", slot("manager", true)), false},
		{"an unanswered seniority spares nothing", in("mismatch_seniority", slot("senior", false)), false},
		{"no seniority reading", in("mismatch_seniority", Slot{}), false},
		{"a domain mismatch is never spared", in("mismatch_domain", slot("senior", true)), false},
		{"a fit is untouched", in("strong_fit", slot("senior", true)), false},
	}
	for _, c := range cases {
		b, s := ScoreWith(c.in, base), ScoreWith(c.in, spare)
		if c.changes {
			if !(s.Gate > b.Gate) || s.Score < b.Score || s.Relevance < b.Relevance {
				t.Errorf("%s: gate %v -> %v, score %v -> %v, relevance %v -> %v", c.name, b.Gate, s.Gate, b.Score, s.Score, b.Relevance, s.Relevance)
			}
			continue
		}
		if s.Score != b.Score || s.Gate != b.Gate || s.Relevance != b.Relevance {
			t.Errorf("%s: changed (score %v -> %v)", c.name, b.Score, s.Score)
		}
	}
	// The default spares nothing.
	if len(DefaultWeights().SpareSeniorityMismatch) != 0 {
		t.Error("the default must spare nothing")
	}
	if DefaultWeights().NeutralizeSparedFit {
		t.Error("NeutralizeSparedFit must be off by default")
	}
}

func TestNeutralizeSparedFitRenormalizesAndAvoidsInvertedOrdering(t *testing.T) {
	slot := func(v string) Slot { return Slot{Value: v, Answered: true, P: 0.95, HasP: true} }
	// Spared engineering posting: strong title and coverage, but tagged
	// mismatch_seniority by the early-career rubric.
	eng := Inputs{
		RoleFit: slot("mismatch_seniority"), Seniority: slot("senior"),
		Coverage: 75, HasCoverage: true,
		TitleSignals: true, TitleRank: 3,
		AgeKnown: true, AgeDays: 1,
	}
	// Non-engineering posting: adjacent fit, mediocre coverage, no title match.
	nonEng := Inputs{
		RoleFit: slot("adjacent"), Seniority: slot("mid"),
		Coverage: 65, HasCoverage: true,
		TitleSignals: true, TitleRank: 0,
		AgeKnown: true, AgeDays: 1,
	}
	sparePlain := DefaultWeights()
	sparePlain.SpareSeniorityMismatch = []string{"mid", "senior"}

	spareNeut := sparePlain
	spareNeut.NeutralizeSparedFit = true

	engPlain := ScoreWith(eng, sparePlain)
	engNeut := ScoreWith(eng, spareNeut)
	nonEngPlain := ScoreWith(nonEng, sparePlain)
	nonEngNeut := ScoreWith(nonEng, spareNeut)

	if !(engNeut.Score > engPlain.Score) || !(engNeut.Relevance > engPlain.Relevance) {
		t.Errorf("neutralizing spared fit did not lift engineering posting: plain=(%v,%v) neut=(%v,%v)",
			engPlain.Score, engPlain.Relevance, engNeut.Score, engNeut.Relevance)
	}
	if nonEngNeut.Score != nonEngPlain.Score || nonEngNeut.Relevance != nonEngPlain.Relevance {
		t.Errorf("non-spared posting changed under NeutralizeSparedFit: %v -> %v", nonEngPlain, nonEngNeut)
	}
	if !(engNeut.Relevance > nonEngNeut.Relevance) {
		t.Errorf("spared engineering posting (%v) should outrank non-engineering posting (%v)",
			engNeut.Relevance, nonEngNeut.Relevance)
	}
	// Non-spared mismatch_domain is unaffected by NeutralizeSparedFit.
	dom := eng
	dom.RoleFit = slot("mismatch_domain")
	domNeut, domPlain := ScoreWith(dom, spareNeut), ScoreWith(dom, sparePlain)
	if domNeut.Score != domPlain.Score || domNeut.Relevance != domPlain.Relevance || domNeut.Gate != domPlain.Gate {
		t.Errorf("mismatch_domain was affected by NeutralizeSparedFit: %+v vs %+v", domPlain, domNeut)
	}
	// Adversarial: all non-fit weights zero -> finite fallback to UnknownPrior, no NaN/Inf.
	onlyFit := Weights{Fit: 1, UnknownPrior: 0.4, SpareSeniorityMismatch: []string{"senior"}, NeutralizeSparedFit: true, KnownMatch: true, MatchShrink: 0.3}
	res := ScoreWith(eng, onlyFit)
	if !finite(res.Score) || !finite(res.Relevance) || res.Match != 0.4 {
		t.Errorf("all-zero remaining weights: %+v", res)
	}
}
