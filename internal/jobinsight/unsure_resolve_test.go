package jobinsight

import (
	"testing"
	"time"

	"github.com/bharathvbcr/Vani/internal/decide/jdtriage"
	"github.com/bharathvbcr/Vani/internal/ledger"
	"github.com/bharathvbcr/Vani/internal/posting"
)

func fullManualSlots() map[string]string {
	slots := make(map[string]string, len(jdtriage.Slots))
	for _, s := range jdtriage.Slots {
		slots[s.Name] = s.Options[0].Value
	}
	return slots
}

func TestRankContextIsUnsureAndUnsureGate(t *testing.T) {
	now := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	baseAnn := map[string]string{
		ledger.AnnRank:                    "70",
		ledger.AnnCoverage:                "70",
		ledger.AnnTriagePrefix + "unsure": `slot "sponsorship" abstained`,
		"triage.role_fit":                 "strong_fit",
		"triage.role_fit.reading":         "answered",
		"triage.role_fit.p":               "0.95",
		"triage.work_mode":                "remote",
		"triage.work_mode.reading":        "answered",
		"triage.work_mode.p":              "0.95",
		"triage.seniority":                "mid",
		"triage.seniority.reading":        "answered",
		"triage.seniority.p":              "0.95",
		"triage.sponsorship.reading":      "abstained",
	}
	r := ledger.Record{
		Key:         "gh:acme:1",
		Status:      posting.Unsure,
		FirstSeen:   now.Add(-24 * time.Hour),
		Posting:     posting.Posting{Key: "gh:acme:1", Company: "Acme", Title: "Systems Engineer", PostedAt: now.Add(-24 * time.Hour)},
		Annotations: baseAnn,
	}

	// Raw ledger check stays true regardless of RankContext.
	if !IsUnsure(r) {
		t.Fatal("package-level IsUnsure should be true")
	}

	// Without manual or escalation, RankContext.IsUnsure is true and UnsureGate applies.
	cPlain := NewRankContext([]ledger.Record{r}, nil, now)
	if !cPlain.IsUnsure(r) {
		t.Fatal("plain RankContext.IsUnsure should be true")
	}
	resPlain := cPlain.ScoreOf(r)

	// With a current 4-slot manual reading, RankContext.IsUnsure is false and UnsureGate is lifted.
	manSlots := fullManualSlots()
	manSlots["role_fit"] = "strong_fit"
	cManual := NewRankContext([]ledger.Record{r}, nil, now)
	cManual.Manual = func(_ ledger.Record, slot string) (string, bool) {
		v, ok := manSlots[slot]
		return v, ok
	}
	if cManual.IsUnsure(r) {
		t.Fatal("current 4-slot manual reading should clear RankContext.IsUnsure")
	}
	if !IsUnsure(r) {
		t.Fatal("raw package-level IsUnsure must remain true")
	}
	resManual := cManual.ScoreOf(r)
	if resManual.Gate <= resPlain.Gate {
		t.Errorf("resolved posting gate %v should exceed unsure gate %v", resManual.Gate, resPlain.Gate)
	}
	if resManual.Score <= resPlain.Score {
		t.Errorf("resolved posting score %v should exceed unsure score %v", resManual.Score, resPlain.Score)
	}

	// A stale manual reading (Manual returns false) does not clear IsUnsure.
	cStale := NewRankContext([]ledger.Record{r}, nil, now)
	cStale.Manual = func(_ ledger.Record, _ string) (string, bool) { return "", false }
	if !cStale.IsUnsure(r) {
		t.Fatal("stale manual reading must not clear RankContext.IsUnsure")
	}

	// A partial manual reading (missing the abstained slot) does not clear IsUnsure.
	cPartialMan := NewRankContext([]ledger.Record{r}, nil, now)
	cPartialMan.Manual = func(_ ledger.Record, slot string) (string, bool) {
		if slot == "sponsorship" {
			return "", false
		}
		return manSlots[slot], true
	}
	if !cPartialMan.IsUnsure(r) {
		t.Fatal("partial manual reading must not clear RankContext.IsUnsure")
	}

	// Empty annotations on an unsure posting stay unsure.
	empty := ledger.Record{Key: "gh:acme:empty", Status: posting.Unsure}
	if !cPlain.IsUnsure(empty) {
		t.Fatal("empty annotations must stay unsure")
	}

	// Non-unsure record always returns false.
	sure := ledger.Record{Key: "gh:acme:sure", Status: posting.Explained}
	if cPlain.IsUnsure(sure) {
		t.Fatal("non-unsure record must return false")
	}
}

func TestRankContextIsUnsureEscalationCases(t *testing.T) {
	now := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	mkRec := func(shadowVal, secondShadowVal string) ledger.Record {
		ann := map[string]string{
			ledger.AnnRank:                    "70",
			ledger.AnnTriagePrefix + "unsure": "low confidence",
			"triage.role_fit":                 "strong_fit",
			"triage.role_fit.reading":         "answered",
			"triage.role_fit.p":               "0.40",
			"triage.work_mode":                "remote",
			"triage.work_mode.reading":        "answered",
			"triage.work_mode.p":              "0.40",
			"triage.sponsorship":              "sponsors_visa",
			"triage.sponsorship.reading":      "answered",
			"triage.sponsorship.p":            "0.95",
			"triage.seniority":                "mid",
			"triage.seniority.reading":        "answered",
			"triage.seniority.p":              "0.95",
		}
		if shadowVal != "" {
			pre := ledger.AnnTriagePrefix + "role_fit"
			ann[pre+ledger.AnnTriageSuffixShadow] = shadowVal
			ann[pre+ledger.AnnTriageSuffixShadowBackend] = ShadowEscalate
			ann[pre+ledger.AnnTriageSuffixShadowReading] = "answered"
		}
		if secondShadowVal != "" {
			pre := ledger.AnnTriagePrefix + "work_mode"
			ann[pre+ledger.AnnTriageSuffixShadow] = secondShadowVal
			ann[pre+ledger.AnnTriageSuffixShadowBackend] = ShadowEscalate
			ann[pre+ledger.AnnTriageSuffixShadowReading] = "answered"
		}
		return ledger.Record{Key: "gh:acme:esc", Status: posting.Unsure, Annotations: ann}
	}

	c := NewRankContext(nil, nil, now)
	c.EscalateBelowP = 0.60

	// All low-p slots resolved by valid listed escalation values -> clears IsUnsure.
	if c.IsUnsure(mkRec("partial_fit", "hybrid")) {
		t.Error("fully escalated posting should clear RankContext.IsUnsure")
	}

	// Partial escalation (work_mode still below p without escalation) -> stays unsure.
	if !c.IsUnsure(mkRec("partial_fit", "")) {
		t.Error("partial escalation must not clear RankContext.IsUnsure")
	}

	// Unlisted escalation value -> falls back to primary and must not clear IsUnsure.
	if !c.IsUnsure(mkRec("partial_fit", "moon_base")) {
		t.Error("unlisted escalation value must not clear RankContext.IsUnsure")
	}

	// Escalation disabled (EscalateBelowP == 0) -> raw unsure stays unsure even if all 4 primaries answered.
	cOff := NewRankContext(nil, nil, now)
	if !cOff.IsUnsure(mkRec("partial_fit", "hybrid")) {
		t.Error("with EscalateBelowP=0, unsure record must stay unsure")
	}
}

func TestRankContextIsUnsureDomainFit(t *testing.T) {
	now := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	mkRec := func(dfReading, dfVal, dfP, dfShadowReading, dfShadowVal string) ledger.Record {
		ann := map[string]string{
			ledger.AnnRank:                    "70",
			ledger.AnnTriagePrefix + "unsure": "low confidence",
			"triage.role_fit":                 "strong_fit",
			"triage.role_fit.reading":         "answered",
			"triage.role_fit.p":               "0.40",
			"triage.role_fit.shadow":          "strong_fit",
			"triage.role_fit.shadow_backend":  ShadowEscalate,
			"triage.role_fit.shadow_reading":  "answered",
			"triage.work_mode":                "remote",
			"triage.work_mode.reading":        "answered",
			"triage.work_mode.p":              "0.95",
			"triage.sponsorship":              "sponsors_visa",
			"triage.sponsorship.reading":      "answered",
			"triage.sponsorship.p":            "0.95",
			"triage.seniority":                "mid",
			"triage.seniority.reading":        "answered",
			"triage.seniority.p":              "0.95",
		}
		if dfReading != "" {
			ann["triage.domain_fit.reading"] = dfReading
		}
		if dfVal != "" {
			ann["triage.domain_fit"] = dfVal
		}
		if dfP != "" {
			ann["triage.domain_fit.p"] = dfP
		}
		if dfShadowReading != "" {
			ann["triage.domain_fit.shadow_reading"] = dfShadowReading
			ann["triage.domain_fit.shadow_backend"] = ShadowEscalate
			if dfShadowVal != "" {
				ann["triage.domain_fit.shadow"] = dfShadowVal
			}
		}
		return ledger.Record{Key: "gh:acme:df", Status: posting.Unsure, Annotations: ann}
	}

	wOn := DefaultWeights()
	wOn.UseDomainFit = true
	cOn := NewRankContext(nil, nil, now)
	cOn.Weights = &wOn
	cOn.EscalateBelowP = 0.60

	wOff := DefaultWeights()
	wOff.UseDomainFit = false
	cOff := NewRankContext(nil, nil, now)
	cOff.Weights = &wOff
	cOff.EscalateBelowP = 0.60

	// Low-p unescalated domain_fit: UseDomainFit=true stays unsure; UseDomainFit=false resolves.
	lowDF := mkRec("answered", "strong_fit", "0.30", "", "")
	if !cOn.IsUnsure(lowDF) {
		t.Error("UseDomainFit=true: low-p unescalated domain_fit must stay unsure")
	}
	if cOff.IsUnsure(lowDF) {
		t.Error("UseDomainFit=false: must ignore domain_fit and clear IsUnsure")
	}

	// Abstained domain_fit: UseDomainFit=true stays unsure; UseDomainFit=false resolves.
	abstainedDF := mkRec("abstained", "", "", "", "")
	if !cOn.IsUnsure(abstainedDF) {
		t.Error("UseDomainFit=true: abstained domain_fit must stay unsure")
	}
	if cOff.IsUnsure(abstainedDF) {
		t.Error("UseDomainFit=false: must ignore abstained domain_fit")
	}

	// Escalation abstention on domain_fit neutralizes it -> stays unsure when UseDomainFit=true.
	escAbstained := mkRec("answered", "strong_fit", "0.30", "abstained", "")
	if !cOn.IsUnsure(escAbstained) {
		t.Error("UseDomainFit=true: escalation abstention on domain_fit must stay unsure")
	}

	// Escalation answered with valid domain_fit -> resolves IsUnsure when UseDomainFit=true.
	escAnswered := mkRec("answered", "strong_fit", "0.30", "answered", "partial_fit")
	if cOn.IsUnsure(escAnswered) {
		t.Error("UseDomainFit=true: valid escalated domain_fit must clear IsUnsure")
	}

	// 5-slot manual reading with valid domain_fit resolves IsUnsure when UseDomainFit=true.
	manSlots := fullManualSlots()
	manSlots[jdtriage.SlotDomainFit] = "strong_fit"
	cMan := cOn
	cMan.Manual = func(_ ledger.Record, slot string) (string, bool) {
		v, ok := manSlots[slot]
		return v, ok
	}
	if cMan.IsUnsure(abstainedDF) {
		t.Error("UseDomainFit=true: 5-slot manual reading must clear IsUnsure")
	}
}

// A posting never asked domain_fit (triaged before the slot was attached, or
// with decide.domain_fit off) is ranked on role_fit under UseDomainFit, and no
// escalation can answer a slot it was never asked: its missing domain_fit
// must not hold it unsure once its four triage slots are resolved.
func TestRankContextIsUnsureDomainFitNeverAsked(t *testing.T) {
	now := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	ann := map[string]string{
		ledger.AnnRank:                    "70",
		ledger.AnnTriagePrefix + "unsure": "low confidence",
		"triage.role_fit":                 "strong_fit",
		"triage.role_fit.reading":         "answered",
		"triage.role_fit.p":               "0.40",
		"triage.role_fit.shadow":          "strong_fit",
		"triage.role_fit.shadow_backend":  ShadowEscalate,
		"triage.role_fit.shadow_reading":  "answered",
		"triage.work_mode":                "remote",
		"triage.work_mode.reading":        "answered",
		"triage.work_mode.p":              "0.95",
		"triage.sponsorship":              "sponsors_visa",
		"triage.sponsorship.reading":      "answered",
		"triage.sponsorship.p":            "0.95",
		"triage.seniority":                "mid",
		"triage.seniority.reading":        "answered",
		"triage.seniority.p":              "0.95",
	}
	legacy := ledger.Record{Key: "gh:acme:legacy", Status: posting.Unsure, Annotations: ann}

	w := DefaultWeights()
	w.UseDomainFit = true
	c := NewRankContext(nil, nil, now)
	c.Weights = &w
	c.EscalateBelowP = 0.60
	if c.IsUnsure(legacy) {
		t.Fatal("UseDomainFit=true: a posting never asked domain_fit must resolve on its four slots")
	}

	// Asked but blank (a reading key with no value) still holds it unsure.
	asked := legacy
	asked.Annotations = map[string]string{}
	for k, v := range ann {
		asked.Annotations[k] = v
	}
	asked.Annotations["triage.domain_fit.reading"] = "unavailable"
	if !c.IsUnsure(asked) {
		t.Fatal("UseDomainFit=true: an asked, unanswered domain_fit must stay unsure")
	}
}
