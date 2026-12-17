package config

import (
	"math"
	"strings"
	"testing"
)

func TestFunnelDefaultsAndBounds(t *testing.T) {
	var f Funnel
	if f.DescriptionMin() != DefaultMinDescriptionRunes || f.NotesFloor() != DefaultNotesMinRelevance || f.NotesCapUSD() != DefaultNotesDailyUSD {
		t.Fatalf("defaults wrong: %d %v %v", f.DescriptionMin(), f.NotesFloor(), f.NotesCapUSD())
	}
	zero, neg, nan, big, tiny := 0.0, -1.0, math.NaN(), MaxDailyUSD+1, 0.0
	for _, tc := range []struct {
		name string
		f    Funnel
		want string
	}{
		{"negative min description", Funnel{MinDescriptionRunes: -1}, "min_description_runes"},
		{"huge min description", Funnel{MinDescriptionRunes: MaxMinDescriptionRunes + 1}, "min_description_runes"},
		{"negative floor", Funnel{NotesMinRelevance: &neg}, "notes_min_relevance"},
		{"NaN floor", Funnel{NotesMinRelevance: &nan}, "notes_min_relevance"},
		{"zero notes cap", Funnel{NotesDailyUSD: &tiny}, "notes_daily_usd"},
		{"NaN notes cap", Funnel{NotesDailyUSD: &nan}, "notes_daily_usd"},
		{"over max notes cap", Funnel{NotesDailyUSD: &big}, "notes_daily_usd"},
	} {
		var got []string
		tc.f.validate(func(format string, a ...any) { got = append(got, format) })
		if len(got) != 1 || !strings.Contains(got[0], tc.want) {
			t.Errorf("%s: %v", tc.name, got)
		}
	}
	var got []string
	Funnel{NotesMinRelevance: &zero}.validate(func(format string, a ...any) { got = append(got, format) })
	if len(got) != 0 || (Funnel{NotesMinRelevance: &zero}).NotesFloor() != 0 {
		t.Fatalf("an explicit zero floor is valid and kept: %v", got)
	}
}

func TestDefaultConfigValidatesWithFunnel(t *testing.T) {
	c := Default()
	if err := c.Validate(); err != nil {
		t.Fatal(err)
	}
	c.Funnel.MinDescriptionRunes = -5
	if err := c.Validate(); err == nil || !strings.Contains(err.Error(), "funnel.min_description_runes") {
		t.Fatalf("Validate did not reach the funnel: %v", err)
	}
}

func TestSemanticGateDefaultsAndBounds(t *testing.T) {
	var f Funnel
	if f.SemanticGate.Enabled || f.SemanticGate.Shadow {
		t.Fatalf("semantic gate must be opt-in and shadow off by default: %+v", f.SemanticGate)
	}
	if f.SemanticGate.ScoreFloor() != DefaultSemanticGateFloor {
		t.Fatalf("default floor = %v, want %v", f.SemanticGate.ScoreFloor(), DefaultSemanticGateFloor)
	}
	if f.SemanticGate.HoldoutPercent() != DefaultSemanticGateHoldoutPct {
		t.Fatalf("default holdout = %v, want %v", f.SemanticGate.HoldoutPercent(), DefaultSemanticGateHoldoutPct)
	}

	zero, one, hundred := 0.0, 1.0, 100.0
	for _, valid := range []SemanticGate{
		{Enabled: true, Floor: &zero, HoldoutPct: &zero},
		{Enabled: true, Floor: &one, HoldoutPct: &hundred},
	} {
		var errs []string
		Funnel{SemanticGate: valid}.validate(func(format string, a ...any) { errs = append(errs, format) })
		if len(errs) != 0 {
			t.Errorf("valid semantic gate %+v rejected: %v", valid, errs)
		}
	}
	if got := (SemanticGate{Floor: &zero}).ScoreFloor(); got != 0 {
		t.Fatalf("explicit zero floor = %v, want 0", got)
	}
	if got := (SemanticGate{HoldoutPct: &zero}).HoldoutPercent(); got != 0 {
		t.Fatalf("explicit zero holdout = %v, want 0", got)
	}

	neg, overOne, overHundred, nan, inf := -0.01, 1.01, 100.1, math.NaN(), math.Inf(1)
	for _, tc := range []struct {
		name string
		g    SemanticGate
		want string
	}{
		{"negative floor", SemanticGate{Floor: &neg}, "semantic_gate.floor"},
		{"floor above 1", SemanticGate{Floor: &overOne}, "semantic_gate.floor"},
		{"NaN floor", SemanticGate{Floor: &nan}, "semantic_gate.floor"},
		{"Inf floor", SemanticGate{Floor: &inf}, "semantic_gate.floor"},
		{"negative holdout", SemanticGate{HoldoutPct: &neg}, "semantic_gate.holdout_pct"},
		{"holdout above 100", SemanticGate{HoldoutPct: &overHundred}, "semantic_gate.holdout_pct"},
		{"NaN holdout", SemanticGate{HoldoutPct: &nan}, "semantic_gate.holdout_pct"},
		{"Inf holdout", SemanticGate{HoldoutPct: &inf}, "semantic_gate.holdout_pct"},
	} {
		var got []string
		Funnel{SemanticGate: tc.g}.validate(func(format string, a ...any) { got = append(got, format) })
		if len(got) != 1 || !strings.Contains(got[0], tc.want) {
			t.Errorf("%s: got %v, want substring %q", tc.name, got, tc.want)
		}
	}
}
