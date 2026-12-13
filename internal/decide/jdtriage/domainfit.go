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
	// slot independently (SubQ, Gemini, OpenRouter when DomainFit is enabled,
	// and local per_slot). It evaluates only work and domain alignment against
	// TargetSummary and ignores seniority level.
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

// DomainFitSlotSpec returns the SlotSpec for the additive domain_fit slot.
func DomainFitSlotSpec() SlotSpec {
	return SlotSpec{
		Name:    SlotDomainFit,
		Options: slices.Clone(DomainFitOptions),
	}
}

// AllTriageSlots returns the four v2 fixture slots followed by the additive
// domain_fit slot, leaving Slots and fixture.json untouched.
func AllTriageSlots() []SlotSpec {
	out := make([]SlotSpec, 0, len(Slots)+1)
	out = append(out, Slots...)
	out = append(out, DomainFitSlotSpec())
	return out
}

// IsCalibratableSlot reports whether name is one of the four v2 triage slots
// or the additive domain_fit slot.
func IsCalibratableSlot(name string) bool {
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
