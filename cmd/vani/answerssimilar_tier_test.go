package main

import (
	"context"
	"reflect"
	"strings"
	"testing"

	"github.com/bharathvbcr/Vani/internal/semantic"
)

// tierTexts are synthetic wordings that exercise every branch of the tier pass:
// identical texts, a one-word substitution, contrast words, a blank text, and
// marks the normalizer strips.
var tierTexts = []string{"First name", "Last name", "LinkedIn profile URL", "LinkedIn URL", "", "Years of experience", "Years of experience with Python", "LinkedIn profile URL", "Current employer", "Previous employer", "Are you legally authorized to work (required)", "Are you legally authorized to work *", "Home phone", "Work phone", "Mobile phone", "Cell phone", "Mailing address", "Mailing Address"}

// The tiers the command returned for tierTexts before the veto was prepared once
// per text (captured from that code; cosines are left out because float rounding
// differs by architecture).
func TestAnswersSimilarTiersAreUnchanged(t *testing.T) {
	similarSetup(t)
	min := 0.5
	r, out, _ := askSimilar(t, reqJSON(t, tierTexts, &min), 0)
	if !r.Available {
		t.Fatal(out)
	}
	type tp struct {
		A, B int
		Tier string
	}
	var got []tp
	for _, p := range r.Pairs {
		got = append(got, tp{p.A, p.B, p.Tier})
	}
	want := []tp{
		{2, 7, "likely"},
		{16, 17, "likely"},
		{2, 3, "possible"},
		{3, 7, "possible"},
		{10, 11, "possible"},
		{5, 6, "possible"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("pairs %v, want %v", got, want)
	}
}

// No pair reaching min_cos is still a successful reply with an empty list.
func TestAnswersSimilarWithNoPairsIsAvailableAndEmpty(t *testing.T) {
	similarSetup(t)
	min := 0.99
	r, out, _ := askSimilar(t, reqJSON(t, []string{"Years of experience", "Mailing address"}, &min), 0)
	if !r.Available || r.Reason != "" || len(r.Pairs) != 0 || !strings.Contains(out, `"pairs":[]`) {
		t.Fatalf("%s", out)
	}
}

// A deadline that passes while the pairs are being tiered gives the same
// unavailable reply the embedding stage gives, never a partial list.
func TestAnswersSimilarOutOfTimeInTheTierPassIsUnavailable(t *testing.T) {
	similarSetup(t)
	old := similarTiers
	t.Cleanup(func() { similarTiers = old })
	similarTiers = func(ctx context.Context, texts []string, pairs []semantic.Pair) ([]string, error) {
		<-ctx.Done() // the run's own deadline (--timeout 1s) passes here
		return semantic.TierPairs(ctx, texts, pairs)
	}
	min := 0.5
	r, out, _ := askSimilar(t, reqJSON(t, tierTexts, &min), 0, "--timeout", "1s")
	if r.Available || len(r.Pairs) != 0 || !strings.Contains(r.Reason, "the similarity pass ran out of time (1s)") {
		t.Fatalf("want unavailable with the ran-out-of-time reason, got %s", out)
	}
}
