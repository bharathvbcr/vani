package suggest

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/bharathvbcr/Vani/internal/decide/fieldtriage"
	"github.com/bharathvbcr/Vani/internal/draft"
	"github.com/bharathvbcr/Vani/internal/kbsync"
	"github.com/bharathvbcr/Vani/internal/track"
	"github.com/bharathvbcr/decide"
)

func TestTriagePinsPersonalAndPersonalShapeWithoutCallingDecider(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, track.WordsFile), []byte("Zephyrnet\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	words, err := track.LoadWords(dir)
	if err != nil {
		t.Fatal(err)
	}
	owner := words.OwnerOnly()
	san := draft.NewSanitizer(func(s string) bool { return len(owner.Found(s)) > 0 }, []string{"Zebra Quuxington"})

	fields := []fieldtriage.Field{
		factField("f1", "Email address"),
		factField("f2", "Phone number"),
		factField("f3", "GitHub URL"),
		factField("f4", "LinkedIn profile"),
		factField("f5", "Full name"),
		factField("f6", "Street address"),
		factField("f7", "Contact ada@example.test"),
		factField("f8", "Call +1 555-010-0199"),
		factField("f9", "Visit https://ada.example.test"),
		choiceField("c1", "Select one", "ada@example.test", "Other"),
		choiceField("c2", "Select one", "+1 (555) 010-0199", "Other"),
		choiceField("c3", "Select one", "https://ada.example.test", "Other"),
		factField("s1", "Tell us about Zephyrnet"),
		choiceField("s2", "Preferred option", "Zebra Quuxington", "Other"),
	}
	dr := &fakeDrafter{}
	an := answersFrom()
	out, err := Engine{D: failDecider{t}, Drafter: dr, Answerer: an, Sanitizer: san}.Run(context.Background(), Request{Job: job, Fields: fields})
	if err != nil {
		t.Fatal(err)
	}
	for i, s := range out {
		if s.Status != Manual || s.Draft != "" || s.Choice != "" || s.AnswerKind != "" {
			t.Errorf("field %s (%q): got %+v, want Manual with no draft/choice", fields[i].ID, fields[i].Label, s)
		}
	}
	if dr.calls.Load() != 0 {
		t.Errorf("drafter called %d times, want 0", dr.calls.Load())
	}
	if len(an.seen) != 0 {
		t.Errorf("answerer called %d times, want 0", len(an.seen))
	}
}

func TestRunBlocksPersonalAndScrubsPostingEndToEnd(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, track.WordsFile), []byte("Zephyrnet\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	words, err := track.LoadWords(dir)
	if err != nil {
		t.Fatal(err)
	}
	owner := words.OwnerOnly()
	san := draft.NewSanitizer(func(s string) bool { return len(owner.Found(s)) > 0 }, []string{"Zebra Quuxington"})

	r := kbsync.Resolved{Blocks: []kbsync.Block{{
		ID: "a", Title: "Backend Engineer", Org: "Example Labs", Start: "2020-02",
		Bullets: []kbsync.BlockBullet{{RkbID: "a1", Canonical: "Shipped Python services for 4 years"}},
	}}}
	el := kbsync.Eligibility{Bullets: map[string]bool{"a1": true}, EntryBullets: map[string][]string{"a": {"a1"}}}
	kb := draft.FromResolved(r, el)

	p := &recProvider{text: `{"q1":{"answer":"4 years","evidence":["e1"]},"q2":{"choice":"Yes","evidence":["e1"]}}`}
	drafter, err := draft.New(p, draft.Config{Model: "m", TargetSummary: "Backend roles", Sanitizer: san, Timeout: 2 * time.Second}, kb)
	if err != nil {
		t.Fatal(err)
	}

	d := &fakeDecider{byLabel: map[string]decide.SlotReading{
		"How many years have you shipped Python services?": answered(fieldtriage.Fact),
		"Have you shipped Python services?":                answered(fieldtriage.Fact),
	}}
	advJob := draft.Job{
		Company: "Modal",
		Title:   "Backend Engineer",
		Description: strings.Join([]string{
			"Build Python services for serverless workloads at Modal.",
			"Company page: https://modal.com/careers",
			"Signed in: zebra.quuxington@example.test",
			"Support: +1 555-010-0199",
			"Owner token: Zephyrnet",
			"Header: Zebra Quuxington",
			strings.Repeat("x", draft.MaxPostingRunes+1),
		}, "\n"),
	}
	fields := []fieldtriage.Field{
		factField("ok1", "How many years have you shipped Python services?"),
		choiceField("ok2", "Have you shipped Python services?", "Yes", "No"),
		factField("p1", "Email address"),
		factField("p2", "GitHub URL"),
		factField("p3", "Contact zebra.quuxington@example.test"),
		choiceField("p4", "Select one", "+1 555-010-0199", "Other"),
		factField("p5", "Notes about Zephyrnet"),
	}
	out, err := Engine{D: d, Drafter: drafter, Answerer: drafter, Sanitizer: san}.Run(context.Background(), Request{Job: advJob, Fields: fields})
	if err != nil {
		t.Fatal(err)
	}
	if len(p.reqs) != 1 {
		t.Fatalf("got %d LLM turns, want 1", len(p.reqs))
	}
	sent := p.sent()
	for _, leak := range []string{"zebra.quuxington@example.test", "555-010-0199", "Zephyrnet", "Zebra Quuxington", "GitHub URL", "Email address", strings.Repeat("x", 100)} {
		if strings.Contains(sent, leak) {
			t.Errorf("LLM payload contains leaked %q", leak)
		}
	}
	for _, keep := range []string{"Build Python services", "https://modal.com/careers"} {
		if !strings.Contains(sent, keep) {
			t.Errorf("LLM payload missing %q", keep)
		}
	}
	for _, asked := range d.asked {
		for _, leak := range []string{"Email", "GitHub", "zebra.quuxington", "555-010-0199", "Zephyrnet"} {
			if strings.Contains(asked, leak) {
				t.Errorf("decision model saw pinned label %q", asked)
			}
		}
	}
	for _, s := range out {
		if strings.HasPrefix(s.ID, "p") && s.Status != Manual {
			t.Errorf("pinned %s: status %s, want Manual", s.ID, s.Status)
		}
		if strings.HasPrefix(s.ID, "ok") && s.Status != Drafted {
			t.Errorf("clean %s: status %s (%s), want Drafted", s.ID, s.Status, s.Reason)
		}
	}
}
