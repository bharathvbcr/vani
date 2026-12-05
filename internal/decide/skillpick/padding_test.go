package skillpick

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/bharathvbcr/Vani/internal/decide/fielddecide"
	"github.com/bharathvbcr/decide"
)

// Whitespace is folded once, before the shortlist reads words: a requirement
// Pick accepts must not lose a word to the shortlist's byte limit because
// leading or repeated whitespace was counted.
func TestPaddedRequirementStillShortlistsItsMatchingSkill(t *testing.T) {
	bank := bankOf(map[string]string{
		"e1": strings.Join(names(10), ", "), "e2": strings.Join(append(names(20)[10:19], "Kubernetes"), ", "),
	})
	el := eligibleOnly("e1", "e2")
	padded := strings.Repeat(" ", maxWordBytes+500) + "Kubernetes"
	if _, ok := requirementText(padded); !ok {
		t.Fatal("test requirement must be one Pick accepts")
	}
	b := &fake{reply: pick(0)}
	r := newAsker(true, b).PickFrom(context.Background(), padded, el, bank)
	if r.Reading != decide.Answered || !slices.Contains(r.Skills, "Kubernetes") || r.Skills[0] != "Kubernetes" {
		t.Fatalf("%+v skills %v", r.Proposal, r.Skills)
	}

	rr := newRecRanker(t.TempDir())
	r = newAsker(true, &fake{reply: pick(0)}).WithRerank(fielddecide.NewRerank(true, rr)).PickFrom(context.Background(), padded, el, bank)
	if r.Reading != decide.Answered || rr.calls != 1 || rr.qs[0] != "Kubernetes" || !slices.Contains(r.Skills, "Kubernetes") {
		t.Fatalf("rerank: %+v ranker %d calls queries %q", r.Proposal, rr.calls, rr.qs)
	}
}

func TestInvalidRequirementKeepsItsTokenThroughPickFrom(t *testing.T) {
	bank := bankOf(map[string]string{"e1": strings.Join(names(20), ", ")})
	el := eligibleOnly("e1")
	b := &fake{reply: pick(0)}
	a := newAsker(true, b)
	for name, r := range map[string]string{
		"blank":    "   \t ",
		"too long": strings.Repeat("x ", MaxRequirementRunes),
		"bad utf8": "needs \xff\xfe",
	} {
		if p := a.PickFrom(context.Background(), r, el, bank); p.Reading != decide.NotAsked || p.Detail != "invalid_requirement" {
			t.Errorf("%s: %+v", name, p.Proposal)
		}
	}
	if b.calls() != 0 {
		t.Fatalf("%d backend calls", b.calls())
	}
}
