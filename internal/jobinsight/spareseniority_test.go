package jobinsight

import (
	"math"
	"testing"
	"time"

	"github.com/bharathvbcr/Vani/internal/ledger"
	"github.com/bharathvbcr/Vani/internal/posting"
)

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

func TestSpareSeniorityMismatchSkipsRoleFitDropPenalty(t *testing.T) {
	now := time.Date(2026, 12, 14, 0, 0, 0, 0, time.UTC)
	makeRec := func(roleFit, seniority, workMode string) ledger.Record {
		ann := map[string]string{
			ledger.AnnCoverage:         "75",
			"triage.role_fit":          roleFit,
			"triage.role_fit.reading":  "answered",
			"triage.role_fit.p":        "0.95",
			"triage.seniority":         seniority,
			"triage.seniority.reading": "answered",
			"triage.seniority.p":       "0.90",
		}
		if workMode != "" {
			ann["triage.work_mode"] = workMode
			ann["triage.work_mode.reading"] = "answered"
			ann["triage.work_mode.p"] = "0.80"
		}
		return ledger.Record{
			Key:         "gh:acme:1",
			Status:      posting.Scored,
			FirstSeen:   now.Add(-24 * time.Hour),
			Posting:     posting.Posting{Key: "gh:acme:1", Company: "Acme", Title: "Senior Software Engineer"},
			Annotations: ann,
		}
	}

	roleFitDrop := []DropRule{
		{Slot: "role_fit", Values: []string{"mismatch_domain", "mismatch_seniority"}},
	}

	for _, neutralize := range []bool{false, true} {
		wBase := DefaultWeights()
		wSpare := DefaultWeights()
		wSpare.SpareSeniorityMismatch = []string{"mid", "senior"}
		wSpare.NeutralizeSparedFit = neutralize

		// Spared mismatch_seniority must not be penalized by the role_fit DropRule.
		rSen := makeRec("mismatch_seniority", "senior", "")
		rcBase := NewRankContext([]ledger.Record{rSen}, nil, now)
		rcBase.DropRules = roleFitDrop
		rcBase.Weights = &wBase

		rcSpare := NewRankContext([]ledger.Record{rSen}, nil, now)
		rcSpare.DropRules = roleFitDrop
		rcSpare.Weights = &wSpare

		resBase := rcBase.ScoreOf(rSen)
		resSpare := rcSpare.ScoreOf(rSen)
		if resSpare.Gate != 1.0 {
			t.Fatalf("neutralize=%v: spared mismatch_seniority with role_fit DropRule got Gate=%v, want 1.0", neutralize, resSpare.Gate)
		}
		if !(resSpare.Score > resBase.Score && resSpare.Relevance > resBase.Relevance) {
			t.Fatalf("neutralize=%v: spared posting did not outrank baseline: base=%+v spare=%+v", neutralize, resBase, resSpare)
		}

		// Non-spared mismatch_domain is still gated once by Mismatch (not double-penalized).
		rDom := makeRec("mismatch_domain", "senior", "")
		resDom := rcSpare.ScoreOf(rDom)
		wantDomGate := 1 - wSpare.Mismatch*0.95
		if math.Abs(resDom.Gate-wantDomGate) > 1e-9 {
			t.Fatalf("neutralize=%v: mismatch_domain Gate=%v, want %v", neutralize, resDom.Gate, wantDomGate)
		}

		// Non-role_fit drop rules (seniority, work_mode) still apply to Gate on spared postings.
		rWork := makeRec("mismatch_seniority", "senior", "onsite")
		rcMulti := NewRankContext([]ledger.Record{rWork}, nil, now)
		rcMulti.DropRules = []DropRule{
			{Slot: "role_fit", Values: []string{"mismatch_domain", "mismatch_seniority"}},
			{Slot: "seniority", Values: []string{"senior"}},
			{Slot: "work_mode", Values: []string{"onsite"}},
		}
		rcMulti.Weights = &wSpare
		resMulti := rcMulti.ScoreOf(rWork)
		wantMultiGate := (1 - wSpare.PenaltyStrength*0.90) * (1 - wSpare.PenaltyStrength*0.80)
		if math.Abs(resMulti.Gate-wantMultiGate) > 1e-9 {
			t.Fatalf("neutralize=%v: non-role_fit drop rules on spared posting got Gate=%v, want %v", neutralize, resMulti.Gate, wantMultiGate)
		}
	}
}

func TestSpareSeniorityMismatchAppliesBelowStaffToSeniorityInput(t *testing.T) {
	now := time.Date(2026, 12, 14, 0, 0, 0, 0, time.UTC)
	makeStaffRec := func(evicted bool) ledger.Record {
		return ledger.Record{
			Key:         "gh:acme:staff",
			Status:      posting.Scored,
			BodyEvicted: evicted,
			FirstSeen:   now.Add(-24 * time.Hour),
			Posting: posting.Posting{
				Key:         "gh:acme:staff",
				Company:     "Acme",
				Title:       "Staff Software Engineer",
				Description: "Requires 5+ years of experience building distributed systems.",
			},
			Annotations: map[string]string{
				ledger.AnnCoverage:         "80",
				"triage.role_fit":          "mismatch_seniority",
				"triage.role_fit.reading":  "answered",
				"triage.role_fit.p":        "0.95",
				"triage.seniority":         "staff_plus",
				"triage.seniority.reading": "answered",
				"triage.seniority.p":       "0.90",
			},
		}
	}

	wSpare := DefaultWeights()
	wSpare.SpareSeniorityMismatch = []string{"senior"}

	rLoaded := makeStaffRec(false)
	rc := NewRankContext([]ledger.Record{rLoaded}, nil, now)
	rc.DropRules = []DropRule{
		{Slot: "role_fit", Values: []string{"mismatch_domain", "mismatch_seniority"}},
	}
	rc.Weights = &wSpare

	in := InputsFor(rLoaded, rc)
	if in.Seniority.Value != "senior" {
		t.Fatalf("InputsFor Seniority.Value = %q, want %q", in.Seniority.Value, "senior")
	}
	res := rc.ScoreOf(rLoaded)
	if res.Gate != 1.0 {
		t.Fatalf("staff_plus posting with 5 years experience was not spared: Gate=%v, want 1.0", res.Gate)
	}

	// When BodyEvicted is set and BelowStaff is nil, belowStaff returns false
	// so Seniority keeps its stored staff_plus value and is not spared.
	rEvicted := makeStaffRec(true)
	inEvicted := InputsFor(rEvicted, rc)
	if inEvicted.Seniority.Value != "staff_plus" {
		t.Fatalf("evicted InputsFor Seniority.Value = %q, want %q", inEvicted.Seniority.Value, "staff_plus")
	}
	resEvicted := rc.ScoreOf(rEvicted)
	wantEvictedGate := 1 - wSpare.Mismatch*0.95
	if math.Abs(resEvicted.Gate-wantEvictedGate) > 1e-9 {
		t.Fatalf("evicted staff_plus posting Gate=%v, want %v", resEvicted.Gate, wantEvictedGate)
	}
}
