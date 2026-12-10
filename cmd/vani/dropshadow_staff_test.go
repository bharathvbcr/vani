package main

import (
	"context"
	"testing"

	"github.com/bharathvbcr/Vani/internal/decide/jdtriage"
	"github.com/bharathvbcr/Vani/internal/pipeline"
	"github.com/bharathvbcr/Vani/internal/posting"
	"github.com/bharathvbcr/decide"
)

func TestDropShadowerRespectsBelowStaffDescriptionGuard(t *testing.T) {
	staffPol := pipeline.DropPolicy{
		OpenRouter: "d1-ultra",
		Rules: []pipeline.DropRule{
			{Slot: "seniority", Values: []string{"staff_plus"}, MinOpenRouterProb: 0.9},
		},
	}

	staffAns := func(q decide.Question) decide.Answer {
		a := primaryFor(q, nil)
		for _, s := range q.Slots {
			if s.Name == "seniority" {
				rd := jevReading(s, 0.96)
				rd.Value = "staff_plus"
				a.Slots[s.Name] = rd
			}
		}
		return a
	}

	// Description asking for 4+ years: seniority is not a drop candidate, so shadow is not called.
	sf := &dropShadowFake{}
	qLow := jdtriage.Question(posting.Posting{
		Key:         "gh:acme:1",
		Title:       "Member of Technical Staff",
		Location:    "Remote",
		Description: "4+ years of distributed systems experience.",
	})
	ds := newDropShadower(&primaryStub{ans: staffAns(qLow)}, decide.NewRouter(sf), sf.Name(), sf.Serves, staffPol, 1)
	if _, err := ds.Decide(context.Background(), qLow); err != nil {
		t.Fatal(err)
	}
	if sf.calls.Load() != 0 {
		t.Fatalf("shadow called %d times for below-staff description, want 0", sf.calls.Load())
	}

	// Description asking for 10+ years (even with a target summary mentioning 3 years):
	// seniority IS a drop candidate, so shadow IS called.
	sf2 := &dropShadowFake{}
	ctxBytes, _ := jdtriage.Render("Staff Engineer", "Remote", "10+ years of architecture experience.", "Early career (3 years)")
	qHigh := jdtriage.Question(posting.Posting{Key: "gh:acme:2"})
	qHigh.Context = ctxBytes
	ds2 := newDropShadower(&primaryStub{ans: staffAns(qHigh)}, decide.NewRouter(sf2), sf2.Name(), sf2.Serves, staffPol, 1)
	if _, err := ds2.Decide(context.Background(), qHigh); err != nil {
		t.Fatal(err)
	}
	if sf2.calls.Load() != 1 {
		t.Fatalf("shadow called %d times for 10+ year description, want 1", sf2.calls.Load())
	}
}
