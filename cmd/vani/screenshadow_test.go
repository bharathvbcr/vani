package main

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/bharathvbcr/Vani/internal/config"
	"github.com/bharathvbcr/Vani/internal/ledger"
	"github.com/bharathvbcr/Vani/internal/pipeline"
	"github.com/bharathvbcr/Vani/internal/posting"
	"github.com/bharathvbcr/Vani/internal/semantic"
)

type staticTier1A struct {
	scores map[posting.Key]float64
}

func (s staticTier1A) Score(p posting.Posting) (pipeline.Tier1AResult, bool) {
	v, ok := s.scores[p.Key]
	return pipeline.Tier1AResult{Score: v}, ok
}

type staticTier1B struct {
	scores map[string]semantic.Match
}

func (s staticTier1B) Lookup(key string, _ string) (semantic.Match, bool) {
	m, ok := s.scores[key]
	return m, ok
}

func TestPromoteStarvedExcludesEnforcedStage1Failures(t *testing.T) {
	pinStarveClock(t)
	build := func() []ledger.Record {
		var recs []ledger.Record
		for i := 0; i < 10; i++ {
			recs = append(recs, freshRec(i))
		}
		// Four starved postings waiting 4..9 days:
		//   old001 (9d): fails BOTH Tier 1A and Tier 1B -> MUST NOT be promoted in enforce mode
		//   old002 (6d): fails Tier 1A, rescued by Tier 1B -> MUST be promoted
		//   old003 (5d): protected posting -> MUST be promoted
		//   old000 (4d): passes Tier 1A -> eligible
		for i, d := range []time.Duration{4 * 24 * time.Hour, 9 * 24 * time.Hour, 6 * 24 * time.Hour, 5 * 24 * time.Hour} {
			r := starvedRec(i, d)
			r.Posting.Description = "Sufficient description text for Stage 1 screening evaluation."
			recs = append(recs, r)
		}
		return recs
	}

	tesslTrue := true
	enforceGate := &pipeline.Stage1Gate{
		Mode:           pipeline.ScreenEnforce,
		TesslAvailable: &tesslTrue,
		Tier1A: staticTier1A{scores: map[posting.Key]float64{
			"gh:acme:old001": 0.02, // below 0.15
			"gh:acme:old002": 0.02, // below 0.15, rescued by 1B
			"gh:acme:old003": 0.01, // protected
			"gh:acme:old000": 0.60, // passes 1A
		}},
		Tier1B: staticTier1B{scores: map[string]semantic.Match{
			"gh:acme:old001": {Score: 0.05}, // below 0.25 -> screened out!
			"gh:acme:old002": {Score: 0.80}, // rescues!
			"gh:acme:old003": {Score: 0.01}, // protected
			"gh:acme:old000": {Score: 0.10},
		}},
		Tier1AFloor: 0.15,
		Tier1BFloor: 0.25,
		HoldoutRate: 0,
	}
	protect := func(k posting.Key) bool { return k == "gh:acme:old003" }

	// Enforce mode: old001 is excluded; the two promoted slots go to old002 (6d, rescued) and old003 (5d, protected).
	recs := build()
	orderAdvance(recs, recs, nil, withSlots(8), withScreenGate(enforceGate, protect))
	got := starveKeys(recs)
	want := []posting.Key{"gh:acme:old002", "gh:acme:old003"}
	if !slices.Equal(got[:2], want) {
		t.Fatalf("enforce mode promoted %v, want %v (old001 must be excluded)", got[:2], want)
	}

	// Shadow mode: zero exclusions; old001 (9d) and old002 (6d) are promoted as before.
	shadowGate := &pipeline.Stage1Gate{
		Mode:           pipeline.ScreenShadow,
		TesslAvailable: &tesslTrue,
		Tier1A:         enforceGate.Tier1A,
		Tier1B:         enforceGate.Tier1B,
		Tier1AFloor:    0.15,
		Tier1BFloor:    0.25,
	}
	recsShadow := build()
	orderAdvance(recsShadow, recsShadow, nil, withSlots(8), withScreenGate(shadowGate, protect))
	gotShadow := starveKeys(recsShadow)
	wantShadow := []posting.Key{"gh:acme:old001", "gh:acme:old002"}
	if !slices.Equal(gotShadow[:2], wantShadow) {
		t.Fatalf("shadow mode promoted %v, want %v", gotShadow[:2], wantShadow)
	}
}

func TestBuildStage1GateAndShadowNote(t *testing.T) {
	ctx := context.Background()

	// Bare default config (no KB, no TargetSummary, unset mode) returns nil.
	cfg := config.Default()
	if g := buildStage1Gate(ctx, cfg, t.TempDir(), nil); g != nil {
		t.Fatalf("expected nil gate for bare default config, got %+v", g)
	}

	// Setting TargetSummary activates default shadow mode with TitleInclude bypass.
	cfg.TargetSummary = "early-career Go backend and distributed systems engineering roles"
	cfg.TitleSignals.Include = []string{"Systems Engineer"}
	g := buildStage1Gate(ctx, cfg, t.TempDir(), nil)
	if g == nil {
		t.Fatal("expected non-nil Stage1Gate when TargetSummary is set")
	}
	if g.EffectiveMode() != pipeline.ScreenShadow {
		t.Errorf("mode = %q, want %q", g.EffectiveMode(), pipeline.ScreenShadow)
	}
	if g.TitleInclude == nil || !g.TitleInclude("Senior Systems Engineer") || g.TitleInclude("Pastry Chef") {
		t.Errorf("TitleInclude bypass not wired from TitleSignals.Include")
	}

	// Explicit "off" disables the gate even with TargetSummary set.
	cfg.Funnel.Screen.Mode = config.ScreenModeOff
	if off := buildStage1Gate(ctx, cfg, t.TempDir(), nil); off != nil {
		t.Fatalf("expected nil gate when mode=off")
	}

	// screenShadowNote formats metrics cleanly and omits PII.
	r := &pipeline.Runner{Funnel: pipeline.Funnel{Screen: g}}
	if note := screenShadowNote(r); note != "" {
		t.Errorf("expected empty note before evaluation, got %q", note)
	}
	dec := g.Evaluate("gh:acme:1", posting.Posting{
		Key:         "gh:acme:1",
		Title:       "Pastry Chef",
		Description: "Prepare croissants, bread dough, and custom cakes in a commercial bakery.",
	}, nil)
	g.RecordOutcome(dec, posting.Dropped)
	note := screenShadowNote(r)
	if !strings.Contains(note, "stage1 screen (shadow): evaluated 1") || !strings.Contains(note, "precision=100.0%") {
		t.Errorf("unexpected screenShadowNote: %q", note)
	}
	if strings.Contains(strings.ToLower(note), "pastry") {
		t.Errorf("posting text leaked into screenShadowNote: %q", note)
	}

	// FailOpen reporting includes Stage 1 causes.
	c := pipeline.FailOpenCounts{ScreenTier1AUnavailable: 1, ScreenTier1BUnavailable: 2}
	if !failOpenUnchecked(c) {
		t.Error("failOpenUnchecked should be true for Stage 1 FailOpen counts")
	}
	if s := failOpenSummary(c); !strings.Contains(s, "screen tier1a unavailable") || !strings.Contains(s, "screen tier1b unavailable") {
		t.Errorf("failOpenSummary missing stage1 causes: %q", s)
	}
}
