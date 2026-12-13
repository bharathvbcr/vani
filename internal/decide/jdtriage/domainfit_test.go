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

func TestCalibratableSlotHelpers(t *testing.T) {
	if len(Slots) != 4 {
		t.Fatalf("jdtriage.Slots length = %d, want 4 (fixture.json must stay unchanged)", len(Slots))
	}
	spec := DomainFitSlotSpec()
	if spec.Name != SlotDomainFit || len(spec.Options) != len(DomainFitOptions) {
		t.Fatalf("DomainFitSlotSpec = %+v", spec)
	}
	// Mutating returned spec must not mutate package-level DomainFitOptions.
	spec.Options[0].Value = "mutated"
	if DomainFitOptions[0].Value == "mutated" {
		t.Fatal("DomainFitSlotSpec aliased DomainFitOptions")
	}

	all := AllTriageSlots()
	if len(all) != len(Slots)+1 {
		t.Fatalf("len(AllTriageSlots()) = %d, want %d", len(all), len(Slots)+1)
	}
	if all[len(all)-1].Name != SlotDomainFit {
		t.Fatalf("last slot in AllTriageSlots() = %q, want %q", all[len(all)-1].Name, SlotDomainFit)
	}
	for _, sl := range all {
		if !IsCalibratableSlot(sl.Name) {
			t.Errorf("IsCalibratableSlot(%q) = false, want true", sl.Name)
		}
	}
	for _, bad := range []string{"", "kb_match", "category", "would_apply", "unknown"} {
		if IsCalibratableSlot(bad) {
			t.Errorf("IsCalibratableSlot(%q) = true, want false", bad)
		}
	}
}
