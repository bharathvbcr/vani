package jdtriage

import (
	"context"
	"strings"
	"testing"

	"github.com/bharathvbcr/Vani/internal/posting"
	"github.com/bharathvbcr/decide"
)

func TestDomainFitSlotDefinition(t *testing.T) {
	slot := DomainFitSlot()
	if slot.Name != SlotDomainFit {
		t.Fatalf("slot name = %q, want %q", slot.Name, SlotDomainFit)
	}
	want := []string{"strong_fit", "partial_fit", "adjacent", "mismatch_domain"}
	if strings.Join(slot.Options, ",") != strings.Join(want, ",") {
		t.Fatalf("options = %v, want %v", slot.Options, want)
	}
	if len(slot.Options) > maxOptions {
		t.Fatalf("len(options) = %d exceeds maxOptions (%d)", len(slot.Options), maxOptions)
	}
	desc := DomainFitDescriptions()
	if len(desc) != len(want) {
		t.Fatalf("descriptions count = %d, want %d", len(desc), len(want))
	}
	for _, opt := range want {
		d := strings.TrimSpace(desc[opt])
		if d == "" {
			t.Errorf("option %q has empty description", opt)
		}
		if strings.Contains(strings.ToLower(d), "early-career") {
			t.Errorf("option %q description must not contain an early-career anchor: %q", opt, d)
		}
		if !ValidDomainFit(opt) {
			t.Errorf("ValidDomainFit(%q) = false, want true", opt)
		}
	}
	for _, bad := range []string{"", "mismatch_seniority", "unknown", " strong_fit "} {
		if ValidDomainFit(bad) {
			t.Errorf("ValidDomainFit(%q) = true, want false", bad)
		}
	}
	if strings.TrimSpace(DomainFitPrompt) == "" || strings.Contains(strings.ToLower(DomainFitPrompt), "early-career") {
		t.Errorf("invalid DomainFitPrompt: %q", DomainFitPrompt)
	}
}

func TestTriagerAppendsDomainFitViaExtraSlots(t *testing.T) {
	c := &capture{}
	tr := Triager{
		D:             c,
		TargetSummary: "ML systems / inference engineering",
		ExtraSlots:    []decide.Slot{DomainFitSlot()},
	}
	p := posting.Posting{Key: "gh:acme:df1", Title: "Staff ML Systems Engineer", Description: "Build inference runtimes."}
	if _, err := tr.Triage(context.Background(), p); err != nil {
		t.Fatalf("Triage failed: %v", err)
	}
	if err := decide.ValidateQuestion(c.q); err != nil {
		t.Fatalf("ValidateQuestion failed: %v", err)
	}
	if len(c.q.Slots) != len(Slots)+1 {
		t.Fatalf("slots = %d, want %d", len(c.q.Slots), len(Slots)+1)
	}
	got := c.q.Slots[len(c.q.Slots)-1]
	if got.Name != SlotDomainFit || strings.Join(got.Options, ",") != "strong_fit,partial_fit,adjacent,mismatch_domain" {
		t.Errorf("appended slot = %+v", got)
	}
	if !strings.Contains(string(c.q.Context), "Target roles: ML systems / inference engineering") {
		t.Errorf("context missing TargetSummary: %q", c.q.Context)
	}
	if !strings.Contains(c.q.Prompt, DomainFitPrompt) {
		t.Errorf("Prompt missing DomainFitPrompt when domain_fit is in ExtraSlots: %q", c.q.Prompt)
	}

	// Non-domain_fit ExtraSlots (e.g. category) must keep Prompt byte-identical.
	c2 := &capture{}
	tr2 := Triager{
		D:             c2,
		TargetSummary: "ML systems / inference engineering",
		ExtraSlots:    []decide.Slot{{Name: "category", Options: []string{"ml", "other"}}},
	}
	if _, err := tr2.Triage(context.Background(), p); err != nil {
		t.Fatalf("Triage with category failed: %v", err)
	}
	if c2.q.Prompt != Prompt {
		t.Errorf("Prompt changed for non-domain_fit ExtraSlots: got %q, want %q", c2.q.Prompt, Prompt)
	}
}

func TestTriagerDomainFitWithEmptyTargetSummary(t *testing.T) {
	c := &capture{}
	tr := Triager{
		D:          c,
		ExtraSlots: []decide.Slot{DomainFitSlot()},
	}
	p := posting.Posting{Key: "gh:acme:df2", Title: "Senior Software Engineer", Description: "Distributed storage."}
	if _, err := tr.Triage(context.Background(), p); err != nil {
		t.Fatalf("Triage with empty TargetSummary failed: %v", err)
	}
	if err := decide.ValidateQuestion(c.q); err != nil {
		t.Fatalf("ValidateQuestion with empty TargetSummary failed: %v", err)
	}
	if strings.Contains(string(c.q.Context), "Target roles:") {
		t.Errorf("empty TargetSummary should not render Target roles header: %q", c.q.Context)
	}
	if c.q.Slots[len(c.q.Slots)-1].Name != SlotDomainFit {
		t.Errorf("expected domain_fit slot even with empty TargetSummary, got %+v", c.q.Slots)
	}
}

func TestAllSlotsAndIsTriageSlot(t *testing.T) {
	if len(Slots) != 4 {
		t.Fatalf("len(Slots) = %d, want 4 fixture slots", len(Slots))
	}
	all := AllSlots()
	if len(all) != len(Slots)+1 {
		t.Fatalf("len(AllSlots()) = %d, want %d", len(all), len(Slots)+1)
	}
	for i, sl := range Slots {
		if all[i].Name != sl.Name {
			t.Errorf("AllSlots()[%d].Name = %q, want %q", i, all[i].Name, sl.Name)
		}
		if !IsTriageSlot(sl.Name) {
			t.Errorf("IsTriageSlot(%q) = false, want true", sl.Name)
		}
	}
	last := all[len(all)-1]
	if last.Name != SlotDomainFit {
		t.Fatalf("last AllSlots entry = %q, want %q", last.Name, SlotDomainFit)
	}
	if len(last.Options) != len(DomainFitOptions) {
		t.Fatalf("domain_fit options = %d, want %d", len(last.Options), len(DomainFitOptions))
	}
	if !IsTriageSlot(SlotDomainFit) {
		t.Errorf("IsTriageSlot(%q) = false, want true", SlotDomainFit)
	}
	for _, nonTriage := range []string{"", "kb_match", "category", "would_apply", "unknown"} {
		if IsTriageSlot(nonTriage) {
			t.Errorf("IsTriageSlot(%q) = true, want false", nonTriage)
		}
	}
	// Mutating the returned slice must not affect subsequent AllSlots calls.
	all[len(all)-1].Options[0].Value = "mutated"
	if got := AllSlots()[len(Slots)].Options[0].Value; got != DomainFitOptions[0].Value {
		t.Errorf("AllSlots shared backing options slice: got %q, want %q", got, DomainFitOptions[0].Value)
	}
}
