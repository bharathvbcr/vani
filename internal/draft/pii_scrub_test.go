package draft

import (
	"context"
	"strings"
	"testing"
)

func TestUserMessageScrubsContactTokensAndPreservesCompanyURLs(t *testing.T) {
	p := &seqProvider{replies: []reply{{text: "At Example Labs I shipped Python services for the billing pipeline, which aligns with Acme's distributed systems work."}}}
	d := answerDrafter(t, p, answerKB())
	req := Request{
		Question: "Describe a backend system you shipped.",
		Job: Job{
			Company: "Acme ada@example.com",
			Title:   "Backend Engineer 415-555-0199",
			Description: strings.Join([]string{
				"Build reliable Python and Go services for enterprise billing.",
				"Email applicant: ada@example.com",
				"Phone: 415-555-0199",
				"Read our engineering blog at https://acme.example/engineering.",
			}, "\n"),
		},
	}
	if _, err := d.Draft(context.Background(), req); err != nil {
		t.Fatalf("Draft: %v", err)
	}
	if len(p.reqs) != 1 {
		t.Fatalf("got %d llm requests, want 1", len(p.reqs))
	}
	sent := p.reqs[0].Messages[0].Text()
	for _, leak := range []string{"ada@example.com", "415-555-0199"} {
		if strings.Contains(sent, leak) {
			t.Errorf("recorded llm.Request leaked %q:\n%s", leak, sent)
		}
	}
	if !strings.Contains(sent, "https://acme.example/engineering") {
		t.Errorf("expected company URL to be preserved in prompt:\n%s", sent)
	}
	if !strings.Contains(sent, "Build reliable Python and Go services") {
		t.Errorf("expected safe posting line to be preserved in prompt:\n%s", sent)
	}
}

func TestAnswerMessageScrubsContactTokensAndOptions(t *testing.T) {
	p := answerReply(okReply)
	d := answerDrafter(t, p, answerKB())
	req := AnswerRequest{
		Job: Job{
			Company: "Modal ada@example.com",
			Title:   "Backend Engineer 415-555-0199",
			Description: strings.Join([]string{
				"Build Python services for customers.",
				"Applicant email: ada@example.com",
				"Applicant phone: +1 (415) 555-0199",
				"Company site: https://modal.example/careers",
			}, "\n"),
		},
		Questions: []Question{
			{Label: "How many years have you shipped Python services?"},
			{
				Label:   "Have you shipped Python services?",
				Options: []string{"Yes", "No", "ada@example.com", "415-555-0199", "https://linkedin.com/in/ada"},
			},
		},
	}
	if _, err := d.Answer(context.Background(), req); err != nil {
		t.Fatalf("Answer: %v", err)
	}
	if len(p.reqs) != 1 {
		t.Fatalf("got %d llm requests, want 1", len(p.reqs))
	}
	sent := p.reqs[0].Messages[0].Text()
	for _, leak := range []string{"ada@example.com", "415-555-0199", "https://linkedin.com/in/ada"} {
		if strings.Contains(sent, leak) {
			t.Errorf("recorded llm.Request leaked %q:\n%s", leak, sent)
		}
	}
	if !strings.Contains(sent, `options: ["Yes","No"]`) {
		t.Errorf("expected safe options to survive:\n%s", sent)
	}
	if !strings.Contains(sent, "https://modal.example/careers") {
		t.Errorf("expected company URL in posting to survive:\n%s", sent)
	}
}
