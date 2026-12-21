package jdtriage

import (
	"slices"

	"github.com/bharathvbcr/decide"
)

const (
	// SlotDomainFit is the additive, seniority-free triage slot that evaluates
	// work and domain alignment solely against TargetSummary. It is attached via
	// Triager.ExtraSlots so fixture.json and its Lappi v2 sha256 pin remain
	// byte-identical.
	SlotDomainFit = "domain_fit"

	// DomainFitPrompt is the per-slot question for decision APIs that ask each
	// slot independently (SubQ, Gemini, local per_slot). It evaluates only work
	// and domain alignment against TargetSummary and ignores seniority level.
	DomainFitPrompt = "How well does this job posting's work and domain match the target roles stated before the title? Judge only on work and domain alignment, ignoring seniority or years of experience."
)

// DomainFitOptions is the canonical table of seniority-free domain_fit options.
// Keeping it at 4 options stays well within maxOptions (16).
var DomainFitOptions = []Option{
	{
		Value:       "strong_fit",
		Description: "The role's core work and domain closely match the target roles, regardless of seniority level.",
	},
	{
		Value:       "partial_fit",
		Description: "Part of the work and domain matches the target roles, regardless of seniority level, while a significant part does not.",
	},
	{
		Value:       "adjacent",
		Description: "A neighbouring field or function; related domain skills apply regardless of seniority level, but it is not the target work.",
	},
	{
		Value:       "mismatch_domain",
		Description: "The work is in an unrelated domain or function, regardless of seniority level.",
	},
}

// DomainFitOptionValues returns the legal domain_fit option values in canonical order.
func DomainFitOptionValues() []string {
	vals := make([]string, len(DomainFitOptions))
	for i, o := range DomainFitOptions {
		vals[i] = o.Value
	}
	return vals
}

// DomainFitSlot returns the decide.Slot definition for domain_fit, for use with
// Triager.ExtraSlots.
func DomainFitSlot() decide.Slot {
	return decide.Slot{
		Name:    SlotDomainFit,
		Options: DomainFitOptionValues(),
	}
}

// PromptWithExtraSlots returns Prompt augmented with instructions for any
// additive extra slots (currently DomainFitPrompt when SlotDomainFit is
// present). When no extra slot carries an instruction, it returns Prompt
// byte-for-byte so 4-slot prompts stay unchanged.
func PromptWithExtraSlots(extra ...decide.Slot) string {
	for _, s := range extra {
		if s.Name == SlotDomainFit {
			return Prompt + " For " + SlotDomainFit + ": " + DomainFitPrompt
		}
	}
	return Prompt
}

// DomainFitDescriptions returns the option -> description map for domain_fit
// (for jev.Config.Descriptions).
func DomainFitDescriptions() map[string]string {
	m := make(map[string]string, len(DomainFitOptions))
	for _, o := range DomainFitOptions {
		m[o.Value] = o.Description
	}
	return m
}

// ValidDomainFit reports whether v is one of the four canonical domain_fit values.
func ValidDomainFit(v string) bool {
	return slices.Contains(DomainFitOptionValues(), v)
}

// AllSlots returns the four fixture slots from Slots plus the additive
// non-fixture SlotDomainFit with DomainFitOptions. Slots itself stays limited
// to the four fixture slots so Lappi family routing and fixture.json remain
// unchanged.
func AllSlots() []SlotSpec {
	out := make([]SlotSpec, 0, len(Slots)+1)
	out = append(out, Slots...)
	out = append(out, SlotSpec{
		Name:    SlotDomainFit,
		Options: slices.Clone(DomainFitOptions),
	})
	return out
}

// IsTriageSlot reports whether name is a known triage slot, including both the
// four fixture slots in Slots and the additive non-fixture SlotDomainFit.
func IsTriageSlot(name string) bool {
	if name == SlotDomainFit {
		return true
	}
	for _, sl := range Slots {
		if sl.Name == name {
			return true
		}
	}
	return false
}
