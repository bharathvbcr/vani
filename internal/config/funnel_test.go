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

func TestStage1ScreenDefaultsAndValidation(t *testing.T) {
	var s Stage1Screen
	if s.EffectiveMode() != ScreenModeShadow {
		t.Fatalf("default mode = %q, want %q", s.EffectiveMode(), ScreenModeShadow)
	}
	if s.Tier1A() != DefaultScreenTier1AFloor ||
		s.Tier1AConservative() != DefaultScreenTier1AConservativeFloor ||
		s.Tier1B() != DefaultScreenTier1BFloor ||
		s.Holdout() != DefaultScreenHoldoutRate ||
		s.Seed() != DefaultScreenHoldoutSeed {
		t.Fatalf("unexpected defaults: %+v", s)
	}
	neg, over, nan, zero, high, low := -0.1, 1.5, math.NaN(), 0.0, 0.3, 0.1
	for _, tc := range []struct {
		name string
		s    Stage1Screen
		want string
	}{
		{"bad mode", Stage1Screen{Mode: "strict"}, "funnel.screen.mode"},
		{"neg tier1a", Stage1Screen{Tier1AFloor: &neg}, "tier1a_floor"},
		{"over tier1a", Stage1Screen{Tier1AFloor: &over}, "tier1a_floor"},
		{"nan tier1a", Stage1Screen{Tier1AFloor: &nan}, "tier1a_floor"},
		{"neg conservative", Stage1Screen{Tier1AConservativeFloor: &neg}, "tier1a_conservative_floor"},
		{"conservative above tier1a", Stage1Screen{Tier1AFloor: &low, Tier1AConservativeFloor: &high}, "must not exceed"},
		{"over tier1b", Stage1Screen{Tier1BFloor: &over}, "tier1b_floor"},
		{"nan holdout", Stage1Screen{HoldoutRate: &nan}, "holdout_rate"},
		{"over holdout", Stage1Screen{HoldoutRate: &over}, "holdout_rate"},
	} {
		var got []string
		tc.s.validate(func(format string, a ...any) { got = append(got, format) })
		if len(got) == 0 || !strings.Contains(strings.Join(got, "; "), tc.want) {
			t.Errorf("%s: got %v, want %q", tc.name, got, tc.want)
		}
	}
	// Explicit zero floors and holdout rate are valid.
	valid := Stage1Screen{
		Mode:                    ScreenModeEnforce,
		Tier1AFloor:             &zero,
		Tier1AConservativeFloor: &zero,
		Tier1BFloor:             &zero,
		HoldoutRate:             &zero,
	}
	var errs []string
	valid.validate(func(format string, a ...any) { errs = append(errs, format) })
	if len(errs) != 0 {
		t.Fatalf("explicit zero screen config failed validation: %v", errs)
	}
}
