package eval

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/bharathvbcr/Vani/internal/ledger"
	"github.com/bharathvbcr/Vani/internal/posting"
)

func mkEvalRecord(key, primaryBackend, primaryVal, shadowBackend, shadowModel, shadowVal, shadowMode string, slots []string) ledger.Record {
	ann := map[string]string{}
	for _, s := range slots {
		pre := ledger.AnnTriagePrefix + s
		ann[pre] = primaryVal
		ann[pre+ledger.AnnTriageSuffixReading] = "answered"
		ann[pre+ledger.AnnTriageSuffixBackend] = primaryBackend
		ann[pre+ledger.AnnTriageSuffixP] = "0.95"
		if shadowBackend != "" {
			ann[pre+ledger.AnnTriageSuffixShadow] = shadowVal
			ann[pre+ledger.AnnTriageSuffixShadowReading] = "answered"
			ann[pre+ledger.AnnTriageSuffixShadowBackend] = shadowBackend
			if shadowModel != "" {
				ann[pre+ledger.AnnTriageSuffixShadowModel] = shadowModel
			}
			if shadowMode != "" {
				ann[pre+ledger.AnnTriageSuffixShadowMode] = shadowMode
			}
		}
	}
	return ledger.Record{Key: posting.Key(key), Status: posting.Triaged, Annotations: ann}
}

func TestBuildReportAndHeldOutExcludeSelectionBiasedAndEngineeringLabels(t *testing.T) {
	allSlots := []string{"role_fit", "sponsorship", "work_mode", "seniority"}
	recs := []ledger.Record{
		mkEvalRecord("u1", "d1-ultra", "strong_fit", "local-d3", "d3-v1", "strong_fit", "sample", allSlots),
		mkEvalRecord("u2", "d1-ultra", "strong_fit", "local-d3", "d3-v1", "strong_fit", "sample", allSlots),
		mkEvalRecord("b1", "d1-ultra", "mismatch_domain", "local-d3", "d3-v1", "strong_fit", "sample", allSlots),
		mkEvalRecord("b2", "d1-ultra", "mismatch_domain", "local-d3", "d3-v1", "strong_fit", "sample", allSlots),
		mkEvalRecord("e1", "d1-ultra", "mismatch_domain", "local-d3", "d3-v1", "strong_fit", "sample", allSlots),
	}
	t0 := time.Date(2026, 4, 1, 10, 0, 0, 0, time.UTC)
	st, err := NewStore(t.TempDir(), t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range []Entry{
		{Key: "u1", LabeledAt: t0, Source: "random", PSelect: 0.5, Labels: map[string]string{"role_fit": "strong_fit", WouldApply: "yes"}},
		{Key: "u2", LabeledAt: t0.Add(time.Minute), Source: "random", PSelect: 0.5, Labels: map[string]string{"role_fit": "strong_fit", WouldApply: "yes"}},
		// Selected-on-reading strata (disagree:* and neighbour:*) must be excluded from unbiased counts.
		{Key: "b1", LabeledAt: t0.Add(2 * time.Minute), Source: "disagree:role_fit", PSelect: 0.5, Labels: map[string]string{"role_fit": "strong_fit", WouldApply: "yes"}},
		{Key: "b2", LabeledAt: t0.Add(3 * time.Minute), Source: "neighbour:u1", PSelect: 0.5, Labels: map[string]string{"role_fit": "strong_fit", WouldApply: "yes"}},
		// Engineering stratum must be excluded from unbiased counts.
		{Key: "e1", LabeledAt: t0.Add(4 * time.Minute), Source: "engineering:audit", PSelect: 0.5, Labels: map[string]string{"role_fit": "strong_fit", WouldApply: "yes"}},
	} {
		if err := st.Put(e); err != nil {
			t.Fatal(err)
		}
	}

	rep := BuildReport(recs, st, Names{OpenRouter: "d1-ultra"})
	if rep.SelectedOnReading != 2 || rep.Engineering != 1 {
		t.Fatalf("excluded counts: selected=%d engineering=%d, want 2 and 1", rep.SelectedOnReading, rep.Engineering)
	}
	if len(rep.Cells) != 1 || rep.Cells[0].Labeled != 2 || rep.Cells[0].Correct != 2 {
		t.Fatalf("Cells should only include the 2 unbiased labels, got %+v", rep.Cells)
	}
	if len(rep.Shadow) != 1 || rep.Shadow[0].Labeled != 2 || rep.Shadow[0].ShadowCorrect != 2 {
		t.Fatalf("Shadow should only include the 2 unbiased labels, got %+v", rep.Shadow)
	}
	if len(rep.Promotions) != 1 || rep.Promotions[0].Asked != 2 || rep.Promotions[0].ShadowCorrect != 2 {
		t.Fatalf("Promotions should only include the 2 unbiased labels, got %+v", rep.Promotions)
	}
	for _, th := range rep.Thresholds {
		for _, row := range th.Rows {
			if row.Labeled != 2 {
				t.Fatalf("Thresholds should only count the 2 unbiased labels: %+v", row)
			}
		}
	}

	_, ho, err := BuildHeldOut(recs, st, Names{OpenRouter: "d1-ultra"}, Split{Name: "test", Salt: "test", Size: 1})
	if err != nil {
		t.Fatal(err)
	}
	if ho.SelectedOnReading != 2 || ho.Engineering != 1 {
		t.Fatalf("HeldOut excluded counts: selected=%d engineering=%d, want 2 and 1", ho.SelectedOnReading, ho.Engineering)
	}
	if ho.Ranked != 2 || len(ho.HeldOut) != 1 || ho.Fit != 1 {
		t.Fatalf("HeldOut split should only rank 2 unbiased labels, got ranked=%d held=%d fit=%d", ho.Ranked, len(ho.HeldOut), ho.Fit)
	}
}

func TestBuildReportStratifiesConditionedShadowsAndKeysByModel(t *testing.T) {
	allSlots := []string{"role_fit", "sponsorship", "work_mode", "seniority"}
	// 1. Uniform shadow from two different models under the same backend name "llm".
	uA := mkEvalRecord("uA", "d1-ultra", "strong_fit", "llm", "claude-haiku-4-5", "strong_fit", "sample", allSlots)
	uB := mkEvalRecord("uB", "d1-ultra", "strong_fit", "llm", "gemini-2.5-flash", "mismatch_domain", "sample", allSlots)
	// 2. Legacy untagged uniform "llm" shadow without shadow_model.
	uLegacy := mkEvalRecord("uLeg", "d1-ultra", "strong_fit", "llm", "", "strong_fit", "", allSlots)
	// 3. Escalate shadow (explicitly backend="escalate").
	esc := mkEvalRecord("esc1", "d1-ultra", "strong_fit", "escalate", "claude-opus-4-5", "strong_fit", "escalate", []string{"role_fit"})
	// 4. Explicit drop_candidates shadow.
	dcExplicit := mkEvalRecord("dc1", "d1-ultra", "mismatch_domain", "local-d3", "d3-v1", "strong_fit", "drop_candidates", []string{"role_fit"})
	// 5. Legacy untagged partial-slot drop_candidates shadow (only role_fit shadowed on a drop candidate).
	dcLegacy := mkEvalRecord("dc2", "d1-ultra", "mismatch_domain", "local-d3", "d3-v1", "strong_fit", "", []string{"role_fit"})
	// Add primary annotations for the other slots on dcLegacy so it is recognizable as a partial-slot shadow.
	for _, s := range allSlots[1:] {
		pre := ledger.AnnTriagePrefix + s
		dcLegacy.Annotations[pre] = "strong_fit"
		dcLegacy.Annotations[pre+ledger.AnnTriageSuffixReading] = "answered"
		dcLegacy.Annotations[pre+ledger.AnnTriageSuffixBackend] = "d1-ultra"
	}

	recs := []ledger.Record{uA, uB, uLegacy, esc, dcExplicit, dcLegacy}
	labels := map[posting.Key]Entry{
		"uA":   {Source: "random", Labels: map[string]string{"role_fit": "strong_fit"}},
		"uB":   {Source: "random", Labels: map[string]string{"role_fit": "strong_fit"}},
		"uLeg": {Source: "random", Labels: map[string]string{"role_fit": "strong_fit"}},
		"esc1": {Source: "random", Labels: map[string]string{"role_fit": "strong_fit"}},
		"dc1":  {Source: "random", Labels: map[string]string{"role_fit": "mismatch_domain"}},
		"dc2":  {Source: "random", Labels: map[string]string{"role_fit": "mismatch_domain"}},
	}

	names := Names{
		OpenRouter: "d1-ultra",
		LLMModel:   "current-live-model-should-not-stamp-legacy",
		DropRules:  []DropRuleSpec{{Slot: "role_fit", Values: []string{"mismatch_domain"}, MinP: 0.9}},
	}
	rep := buildReport(recs, labels, 0, nil, names)

	// Uniform Shadow/Promotions must contain ONLY uA, uB, uLegacy — 3 distinct (backend, model) rows.
	if len(rep.Shadow) != 3 {
		t.Fatalf("uniform Shadow = %+v, want 3 distinct (backend, model) rows", rep.Shadow)
	}
	if len(rep.Promotions) != 3 {
		t.Fatalf("uniform Promotions = %+v, want 3 distinct (backend, model) rows", rep.Promotions)
	}
	seenModels := map[string]bool{}
	for _, r := range rep.Shadow {
		if r.Shadow == "escalate" || r.Shadow == "local-d3" {
			t.Fatalf("conditioned shadow leaked into uniform Shadow: %+v", r)
		}
		seenModels[r.ShadowModel] = true
	}
	for _, want := range []string{"claude-haiku-4-5", "gemini-2.5-flash", ""} {
		if !seenModels[want] {
			t.Fatalf("missing shadow_model %q in uniform Shadow: %+v", want, rep.Shadow)
		}
	}

	// Escalate must be in EscalateShadow / EscalatePromotions.
	if len(rep.EscalateShadow) != 1 || rep.EscalateShadow[0].Shadow != "escalate" || rep.EscalateShadow[0].ShadowModel != "claude-opus-4-5" {
		t.Fatalf("EscalateShadow = %+v", rep.EscalateShadow)
	}
	if len(rep.EscalatePromotions) != 1 {
		t.Fatalf("EscalatePromotions = %+v", rep.EscalatePromotions)
	}

	// Both explicit and legacy drop_candidates must be in DropCandidateShadow / DropCandidatePromotions.
	if len(rep.DropCandidateShadow) != 1 || rep.DropCandidateShadow[0].Labeled != 2 || rep.DropCandidateShadow[0].Shadow != "local-d3" {
		t.Fatalf("DropCandidateShadow = %+v, want 1 row with Labeled=2", rep.DropCandidateShadow)
	}
	if len(rep.DropCandidatePromotions) != 1 || rep.DropCandidatePromotions[0].Asked != 2 {
		t.Fatalf("DropCandidatePromotions = %+v, want 1 row with Asked=2", rep.DropCandidatePromotions)
	}

	md := rep.Markdown()
	for _, want := range []string{
		"## Conditioned shadow: escalate (low-p subset)",
		"## Conditioned shadow: drop_candidates",
		"llm (claude-haiku-4-5)",
		"llm (gemini-2.5-flash)",
		"llm (" + LegacyUnattributedShadow + ")",
	} {
		if !strings.Contains(md, want) {
			t.Errorf("Report.Markdown missing %q:\n%s", want, md)
		}
	}
	if strings.Contains(md, "current-live-model-should-not-stamp-legacy") {
		t.Errorf("Report.Markdown stamped legacy llm row with current Names.LLMModel:\n%s", md)
	}
}

func TestDropAgreementKeysByShadowModelAndNeverStampsLegacyLLM(t *testing.T) {
	r1 := cand("a", "mismatch_domain", "0.95", "llm", "answered", "strong_fit")
	r1.Annotations[ledger.AnnTriagePrefix+"role_fit"+ledger.AnnTriageSuffixShadowModel] = "claude-haiku-4-5"

	r2 := cand("b", "mismatch_domain", "0.95", "llm", "answered", "mismatch_domain")
	r2.Annotations[ledger.AnnTriagePrefix+"role_fit"+ledger.AnnTriageSuffixShadowModel] = "gemini-2.5-flash"

	rLegacy := cand("c", "mismatch_domain", "0.95", "llm", "answered", "mismatch_domain")
	// Intentionally no shadow_model on rLegacy.

	names := Names{OpenRouter: "d1-ultra", LLMModel: "current-config-model"}
	rep := BuildDropAgreement(nil, []ledger.Record{r1, r2, rLegacy}, agreeRules, names)
	if len(rep.Rows) != 3 {
		t.Fatalf("expected 3 distinct rows by (backend, model), got %+v", rep.Rows)
	}
	md := rep.Markdown()
	for _, want := range []string{
		"llm (claude-haiku-4-5)",
		"llm (gemini-2.5-flash)",
		fmt.Sprintf("llm (%s)", LegacyUnattributedShadow),
	} {
		if !strings.Contains(md, want) {
			t.Errorf("DropAgreement.Markdown missing %q:\n%s", want, md)
		}
	}
	if strings.Contains(md, "current-config-model") {
		t.Errorf("DropAgreement.Markdown stamped legacy row with current LLMModel:\n%s", md)
	}
}
