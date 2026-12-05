package skillpick

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/bharathvbcr/Vani/internal/decide/fielddecide"
	"github.com/bharathvbcr/decide"
)

// ordinarySkills are stack terms with dots, digits and symbols that must never
// read as a contact shape.
var ordinarySkills = []string{"Go", "PyTorch", "Node.js", "C++", "ASP.NET", "gRPC", "CI/CD", "3D", "S3", "k8s", "OAuth 2.0", "HTML5"}

// A requirement or a skill with a contact shape (email, web address, phone)
// reads not_asked personal_field without a backend call, as in fielddecide.
func TestContactShapedTextIsNotAskedWithoutACall(t *testing.T) {
	b := &fake{reply: pick(0)}
	a := newAsker(true, b)
	for name, c := range map[string]struct {
		req    string
		skills []string
	}{
		"requirement email":  {"Send your CV to a@example.test and know Go", []string{"Go", "Rust"}},
		"requirement www":    {"See www.example.test for the role: Go", []string{"Go", "Rust"}},
		"requirement https":  {"Apply at https://example.test/jobs with Go", []string{"Go", "Rust"}},
		"requirement phone":  {"Call +1 555 0100 about Go", []string{"Go", "Rust"}},
		"requirement local":  {"Call 555-0100 about Go", []string{"Go", "Rust"}},
		"skill email":        {req, []string{"Go", "a@example.test"}},
		"skill web address":  {req, []string{"Go", "www.example.test"}},
		"skill phone":        {req, []string{"Go", "+1 555 0100"}},
		"skill unreadable":   {req, []string{"Go", "bad\xffutf"}},
		"skill over the cap": {req, []string{"Go", strings.Repeat("x", 1001)}},
	} {
		if p := a.Pick(context.Background(), c.req, c.skills); p.Reading != decide.NotAsked || p.Detail != "personal_field" || p.Index != -1 || p.Options != 0 {
			t.Errorf("%s: %+v, want not_asked personal_field", name, p)
		}
	}
	if b.calls() != 0 {
		t.Fatalf("%d backend calls", b.calls())
	}
}

func TestOrdinarySkillsAreAskedAndKept(t *testing.T) {
	b := &fake{reply: pick(0)}
	a := newAsker(true, b)
	for _, s := range ordinarySkills {
		if p := a.Pick(context.Background(), req, []string{s, "Zed"}); p.Reading != decide.Answered {
			t.Errorf("%q: %+v, want asked", s, p)
		}
	}
	bank := bankOf(map[string]string{
		"e1": strings.Join(ordinarySkills, ", ") + ", a@example.test, www.example.test, +1 555 0100",
	})
	if got := EligibleSkills(eligibleOnly("e1"), bank); !slices.Equal(got, ordinarySkills) {
		t.Fatalf("eligible skills = %v, want %v", got, ordinarySkills)
	}
}

// The requirement reaches the embedding ranker only after the contact-shape
// check, so a shaped requirement is never embedded.
func TestContactShapedRequirementIsNeverRanked(t *testing.T) {
	bank := bankOf(map[string]string{
		"e1": strings.Join(names(10), ", "), "e2": strings.Join(names(20)[10:], ", "),
	})
	el := eligibleOnly("e1", "e2")
	for name, r := range map[string]string{
		"email": "Production experience running k8s, mail a@example.test",
		"url":   "Production experience running k8s, see www.example.test",
		"phone": "Production experience running k8s, call +1 555 0100",
	} {
		b := &fake{reply: pick(0)}
		rr := newRecRanker(t.TempDir())
		res := newAsker(true, b).WithRerank(fielddecide.NewRerank(true, rr)).PickFrom(context.Background(), r, el, bank)
		if res.Reading != decide.NotAsked || res.Detail != "personal_field" {
			t.Errorf("%s: %+v", name, res.Proposal)
		}
		if rr.calls != 0 || b.calls() != 0 {
			t.Errorf("%s: ranker %d calls, backend %d calls", name, rr.calls, b.calls())
		}
	}
}
