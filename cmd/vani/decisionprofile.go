package main

import (
	"github.com/bharathvbcr/Vani/internal/config"
	"github.com/bharathvbcr/Vani/internal/decide/jdtriage"
	"github.com/bharathvbcr/Vani/internal/jobcategory"
	"github.com/bharathvbcr/Vani/internal/jobinsight"
	"github.com/bharathvbcr/decide"
)

// DecisionProfile owns the unified triage question shape — additive ExtraSlots,
// option Descriptions, per-slot Instructions, Triager construction, and
// Answer-to-jobinsight.Inputs mapping — so primary triage, local shadow
// backends, `vani bench`, and what-if triage cannot drift apart.
type DecisionProfile struct {
	decide config.Decide
}

// NewDecisionProfile builds a DecisionProfile for d.
func NewDecisionProfile(d config.Decide) DecisionProfile {
	return DecisionProfile{decide: d}
}

// ExtraSlots returns the additive slots appended to triage questions via
// jdtriage.Triager.ExtraSlots: always category, plus domain_fit when enabled.
func (p DecisionProfile) ExtraSlots() []decide.Slot {
	slots := []decide.Slot{jobcategory.DecideSlot()}
	if p.decide.DomainFit {
		slots = append(slots, jdtriage.DomainFitSlot())
	}
	return slots
}

// Descriptions returns the slot -> option -> description map for decision-model
// backends: unified triage + category, plus domain_fit when enabled.
func (p DecisionProfile) Descriptions() map[string]map[string]string {
	desc := jobcategory.UnifiedDescriptions()
	if p.decide.DomainFit {
		desc[jdtriage.SlotDomainFit] = jdtriage.DomainFitDescriptions()
	}
	return desc
}

// PerSlotInstructions returns the slot -> question prompt map for every slot
// in the unified triage question (fixture families + category, plus domain_fit
// when enabled).
func (p DecisionProfile) PerSlotInstructions() map[string]string {
	instr := jobcategory.UnifiedInstructions()
	if p.decide.DomainFit {
		instr[jdtriage.SlotDomainFit] = jdtriage.DomainFitPrompt
	}
	return instr
}

// Instructions returns the per-slot question map for cloud decision backends:
// nil for OpenRouter (whose Liquid model was validated on the combined prompt
// so its requests stay byte-identical), and PerSlotInstructions() for SubQ and
// Gemini.
func (p DecisionProfile) Instructions() map[string]string {
	if p.decide.ProviderID() == config.DecisionOpenRouter {
		return nil
	}
	return p.PerSlotInstructions()
}

// LocalInstructions returns the per-slot question map for a local decision
// model: PerSlotInstructions() when questions == "per_slot", else nil (the
// combined prompt).
func (p DecisionProfile) LocalInstructions(questions string) map[string]string {
	if questions == "per_slot" {
		return p.PerSlotInstructions()
	}
	return nil
}

// Triager constructs a jdtriage.Triager configured with this profile's
// ExtraSlots.
func (p DecisionProfile) Triager(d decide.Decider, targetSummary string) jdtriage.Triager {
	return jdtriage.Triager{
		D:             d,
		TargetSummary: targetSummary,
		ExtraSlots:    p.ExtraSlots(),
	}
}

// ApplyAnswer maps triage answer slots (role_fit, seniority, and domain_fit)
// onto jobinsight.Inputs without mutating any stored ledger record.
func (p DecisionProfile) ApplyAnswer(in jobinsight.Inputs, ans decide.Answer) jobinsight.Inputs {
	if d, ok := ans.Slots["role_fit"]; ok {
		in.RoleFit = slotFromReading(d, ans.Backend)
	}
	if d, ok := ans.Slots["seniority"]; ok {
		in.Seniority = slotFromReading(d, ans.Backend)
	}
	if d, ok := ans.Slots[jdtriage.SlotDomainFit]; ok {
		in.DomainFit = slotFromReading(d, ans.Backend)
	}
	return in
}
