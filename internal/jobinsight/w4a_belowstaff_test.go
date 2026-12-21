package jobinsight

import (
	"math"
	"reflect"
	"testing"

	"github.com/bharathvbcr/Vani/internal/ledger"
	"github.com/bharathvbcr/Vani/internal/posting"
)

func w4aStaffRecord(desc string, evicted bool) ledger.Record {
	return ledger.Record{Key: "gh:a:1", Status: posting.Digested, BodyEvicted: evicted,
		Posting:     posting.Posting{Key: "gh:a:1", Company: "Acme", Title: "Staff Engineer", Description: desc},
		Annotations: map[string]string{"triage.seniority": "staff_plus", "triage.seniority.reading": "answered", "triage.seniority.p": "0.9"}}
}

func w4aPenalty(c RankContext, r ledger.Record) string {
	c.DropRules = []DropRule{{Slot: "seniority", Values: []string{"mid", "senior", "staff_plus"}}}
	for _, p := range blendInputsFor(r, c).Penalties {
		return p.Slot.Value
	}
	return ""
}

// The staff-level penalty is the level the posting's years imply when it is
// loaded, the stored staff reading when they are not stated, and never a level
// worked out from the empty text of a record whose body is not loaded.
func TestW4aBelowStaffNeverReadsAnEvictedBody(t *testing.T) {
	c := RankContext{}
	if got := w4aPenalty(c, w4aStaffRecord("Requires 3+ years of experience.", false)); got != "mid" {
		t.Fatalf("loaded text with 3 years: penalty on %q, want mid", got)
	}
	if got := w4aPenalty(c, w4aStaffRecord("Requires 12+ years of experience.", false)); got != "staff_plus" {
		t.Fatalf("loaded text with 12 years: penalty on %q, want staff_plus", got)
	}
	// An evicted record carries no text: the stored reading stands, and the
	// description (even a stale one left on the value) is not read.
	if got := w4aPenalty(c, w4aStaffRecord("Requires 3+ years of experience.", true)); got != "staff_plus" {
		t.Fatalf("evicted record: penalty on %q, want the stored staff_plus", got)
	}
}

// A surface that supplies the level (stored facts) decides it, loaded or not.
func TestW4aBelowStaffHookDecides(t *testing.T) {
	calls := 0
	c := RankContext{BelowStaff: func(ledger.Record) (string, bool) { calls++; return "senior", true }}
	for _, evicted := range []bool{false, true} {
		if got := w4aPenalty(c, w4aStaffRecord("", evicted)); got != "senior" {
			t.Fatalf("evicted=%v: penalty on %q, want senior", evicted, got)
		}
	}
	if calls != 2 {
		t.Fatalf("hook asked %d times, want 2", calls)
	}
	// A reading that is not staff never asks.
	r := w4aStaffRecord("", false)
	r.Annotations["triage.seniority"] = "senior"
	calls = 0
	w4aPenalty(c, r)
	if calls != 0 {
		t.Fatalf("hook asked for a non-staff reading")
	}
}

// Plus-sign company-history boilerplate and About Us novel longevity phrases
// must not trigger the staff_plus penalty in RankContext.ScoreOf.
func TestScoreOfPlusSignLongevityAndAboutUsPreservesScore(t *testing.T) {
	c := RankContext{
		Now:       inT0,
		DropRules: []DropRule{{Slot: "seniority", Values: []string{"staff_plus"}}},
	}
	mkRec := func(desc string) ledger.Record {
		return ledger.Record{
			Key:    "gh:a:1",
			Status: posting.Explained,
			Posting: posting.Posting{
				Key:         "gh:a:1",
				Company:     "Acme",
				Title:       "Staff Software Engineer",
				Description: desc,
			},
			Annotations: map[string]string{
				"triage.seniority":         "staff_plus",
				"triage.seniority.reading": "answered",
				"triage.seniority.p":       "0.90",
				"triage.role_fit":          "strong_fit",
				"triage.role_fit.reading":  "answered",
				"triage.role_fit.p":        "0.90",
			},
		}
	}

	baseline := c.ScoreOf(mkRec("5+ years of Go."))
	penalized := c.ScoreOf(mkRec("12+ years of Go."))
	if !(baseline.Score > penalized.Score*2) {
		t.Fatalf("setup: expected baseline (%v) >> penalized (%v)", baseline.Score, penalized.Score)
	}

	for _, tc := range []struct {
		name, desc string
	}{
		{"flat plus in business", "20+ years in business. 5+ years of Go."},
		{"flat plus serving", "15+ years serving enterprise teams. 5+ years of Go."},
		{"About Us novel phrase", "About Us\n30+ years on the market.\n\nRequirements\n5+ years of Go."},
		{"About Us leadership plus", "About Us\n20+ years of leadership in AI.\n\nRequirements\n5+ years of Go."},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := c.ScoreOf(mkRec(tc.desc))
			if math.Abs(got.Score-baseline.Score) > 1e-9 {
				t.Fatalf("ScoreOf(%q) = %.4f, want %.4f (penalized=%.4f)", tc.desc, got.Score, baseline.Score, penalized.Score)
			}
		})
	}

	// About the Role with 8+ years of leadership keeps the staff_plus reading.
	roleLead := c.ScoreOf(mkRec("About the Role\n8+ years of leadership in engineering teams."))
	if math.Abs(roleLead.Score-penalized.Score) > 1e-9 {
		t.Fatalf("About the Role 8+ leadership score = %.4f, want penalized %.4f", roleLead.Score, penalized.Score)
	}
}

// RankInputs must mirror every optional field of RankContext (everything except
// the 5 base fields built by NewRankContext) and round-trip cleanly via
// Inputs() and ApplyInputs().
func TestRankInputsMatchesRankContextOptionalFields(t *testing.T) {
	baseFields := map[string]bool{
		"Now":          true,
		"FirstCrawl":   true,
		"UndatedBoard": true,
		"Company":      true,
		"Marks":        true,
	}
	rcType := reflect.TypeFor[RankContext]()
	riType := reflect.TypeFor[RankInputs]()
	var wantFields []string
	for i := range rcType.NumField() {
		f := rcType.Field(i)
		if baseFields[f.Name] {
			continue
		}
		wantFields = append(wantFields, f.Name)
		rf, ok := riType.FieldByName(f.Name)
		if !ok {
			t.Errorf("RankInputs missing RankContext field %q", f.Name)
			continue
		}
		if rf.Type != f.Type {
			t.Errorf("RankInputs.%s has type %v, want %v", f.Name, rf.Type, f.Type)
		}
	}
	if riType.NumField() != len(wantFields) {
		t.Fatalf("RankInputs has %d fields, want %d (%v)", riType.NumField(), len(wantFields), wantFields)
	}

	w := DefaultWeights()
	src := RankContext{
		TitleRank:      func(string) int { return 1 },
		Target:         true,
		Hits:           func(ledger.Record) (int, int) { return 1, 2 },
		Semantic:       func(ledger.Record) (float64, bool) { return 0.8, true },
		DropRules:      []DropRule{{Slot: "seniority", Values: []string{"staff_plus"}}},
		HalfLifeDays:   21,
		KBMatch:        func(ledger.Record) (Slot, bool) { return Slot{Answered: true}, true },
		AgeNeutral:     map[string]bool{"acme": true},
		Weights:        &w,
		EscalateBelowP: 0.75,
		Manual:         func(ledger.Record, string) (string, bool) { return "senior", true },
		BelowStaff:     func(ledger.Record) (string, bool) { return "senior", true },
	}
	var dst RankContext
	dst.ApplyInputs(src.Inputs())
	dstVal := reflect.ValueOf(dst)
	for _, name := range wantFields {
		if dstVal.FieldByName(name).IsZero() {
			t.Errorf("ApplyInputs left RankContext.%s zero", name)
		}
	}
}
