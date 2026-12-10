package draft

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/bharathvbcr/Vani/internal/decide/fieldtriage"
)

func errCode(err error) string {
	var de *Error
	if errors.As(err, &de) {
		return de.Code
	}
	return ""
}

func TestNeverDraftedAndPinnedPersonalGuards(t *testing.T) {
	blockedQuestions := []string{
		"Email address",
		"Phone number",
		"Full Name",
		"Home address",
		"GitHub URL",
		"LinkedIn profile",
		"Contact ops@acme.example",
		"Call 415-555-0199",
		"See https://portfolio.example.com",
		"Why GitLab? Email jane@example.org",
		"Why do you want to share your phone number?",
		"bad\xffutf8",
		strings.Repeat("a", fieldtriage.MaxLabelRunes+1),
	}
	for _, q := range blockedQuestions {
		if c := NeverDrafted(q); c == "" {
			t.Errorf("NeverDrafted(%q) = empty, want blocked", q)
		}
	}

	allowedQuestions := []string{
		"Why Anthropic?",
		"Why GitLab?",
		"Why do you want to work at GitHub?",
		"Describe a distributed system you built.",
		"How many years of Go experience do you have?",
	}
	for _, q := range allowedQuestions {
		if c := NeverDrafted(q); c != "" {
			t.Errorf("NeverDrafted(%q) = %q, want empty", q, c)
		}
	}

	if c := Pinned("Email", nil); c != fieldtriage.Fact {
		t.Errorf("Pinned(Email) = %q, want %q", c, fieldtriage.Fact)
	}
	if c := Pinned("Preferred channel", []string{"Yes", "jane@example.org"}); c != fieldtriage.Fact {
		t.Errorf("Pinned(email option) = %q, want %q", c, fieldtriage.Fact)
	}
	if c := Pinned("Preferred channel", []string{"Yes", "https://example.org/me"}); c != fieldtriage.Fact {
		t.Errorf("Pinned(url option) = %q, want %q", c, fieldtriage.Fact)
	}
	if c := Pinned("Preferred channel", []string{"Yes", "415-555-0199"}); c != fieldtriage.Fact {
		t.Errorf("Pinned(phone option) = %q, want %q", c, fieldtriage.Fact)
	}
	if c := Pinned("How many years of Go?", []string{"0-2", "3-5", "5+"}); c != "" {
		t.Errorf("Pinned(work history choice) = %q, want empty", c)
	}
}

func TestRequestValidateRejectsNonUTF8AndPersonal(t *testing.T) {
	r := Request{Question: "Why \xff Acme?", Job: Job{Description: "Build systems."}}
	if err := r.Validate(); errCode(err) != CodeBadRequest {
		t.Errorf("non-UTF-8 question: code = %q, want %q", errCode(err), CodeBadRequest)
	}

	r2 := Request{Question: "What is your phone number?", Job: Job{Description: "Build systems."}}
	if err := r2.Validate(); errCode(err) != CodeNotDrafted {
		t.Errorf("personal question: code = %q, want %q", errCode(err), CodeNotDrafted)
	}
}

func TestDrafterScrubsPostingAndBlocksIdentifyingData(t *testing.T) {
	const owner = "Jordan Rivera"
	hasIdent := func(s string) bool {
		return strings.Contains(strings.ToLower(s), strings.ToLower(owner))
	}

	p := &provider{text: "I want to build distributed storage engines at Acme."}
	d, err := New(p, Config{
		Model:          "m",
		Timeout:        2 * time.Second,
		HasIdentifying: hasIdent,
	}, []Evidence{{Title: "Engineer", Org: "Example", Bullets: []string{"Built distributed storage engines in Go"}}})
	if err != nil {
		t.Fatal(err)
	}

	// 1. Identifying question is rejected before any provider call.
	_, err = d.Draft(context.Background(), Request{
		Question: "Why Acme, Jordan Rivera?",
		Job:      Job{Company: "Acme", Title: "Engineer", Description: "Build distributed storage engines."},
	})
	if errCode(err) != CodeNotDrafted || len(p.reqs) != 0 {
		t.Fatalf("identifying question: code=%q reqs=%d, want %q and 0", errCode(err), len(p.reqs), CodeNotDrafted)
	}

	// 2. Posting lines with owner name, email, or phone are scrubbed; ordinary company URLs survive.
	dirtyDesc := strings.Join([]string{
		"About Acme",
		"Acme builds distributed storage engines for cloud workloads.",
		"Signed in as Jordan Rivera.",
		"Questions? Email recruiting@acme.example or call 415-555-0199.",
		"Read our engineering blog at https://acme.example/engineering.",
	}, "\n")
	_, err = d.Draft(context.Background(), Request{
		Question: "Why Acme?",
		Job:      Job{Company: "Acme", Title: "Engineer", Description: dirtyDesc},
	})
	if err != nil {
		t.Fatalf("Draft failed: %v", err)
	}
	if len(p.reqs) != 1 {
		t.Fatalf("got %d provider calls, want 1", len(p.reqs))
	}
	prompt := p.reqs[0].Messages[0].Text()
	for _, leak := range []string{"Jordan Rivera", "recruiting@acme.example", "415-555-0199"} {
		if strings.Contains(prompt, leak) {
			t.Errorf("draft prompt leaked %q:\n%s", leak, prompt)
		}
	}
	if !strings.Contains(prompt, "https://acme.example/engineering") {
		t.Errorf("ordinary company URL was stripped from draft prompt:\n%s", prompt)
	}

	// 3. Long (>20k rune) posting line with an email near the end is caught by windowed ContactShape.
	longLeak := strings.Repeat("a ", 12_000) + "reach ops@acme.example"
	if !leaksPostingLine(longLeak, hasIdent) {
		t.Error("windowedContactShape missed email past 20,000 runes")
	}
	longClean := strings.Repeat("a ", 12_000) + "https://acme.example/docs"
	if leaksPostingLine(longClean, hasIdent) {
		t.Error("windowedContactShape wrongly flagged clean long line with company URL")
	}
	if !leaksPostingLine("bad\xffutf8", hasIdent) {
		t.Error("leaksPostingLine did not fail closed on invalid UTF-8")
	}
}

func TestAnswerScrubsPostingAndBlocksIdentifyingQuestionsAndOptions(t *testing.T) {
	const owner = "Jordan Rivera"
	hasIdent := func(s string) bool {
		return strings.Contains(strings.ToLower(s), strings.ToLower(owner))
	}

	p := &provider{text: `{"q1":{"answer":"4 years","evidence":["e1"]}}`}
	d, err := New(p, Config{
		Model:          "m",
		Timeout:        2 * time.Second,
		HasIdentifying: hasIdent,
	}, []Evidence{{Title: "Engineer", Org: "Example", Bullets: []string{"Shipped Go services for 4 years"}}})
	if err != nil {
		t.Fatal(err)
	}

	// Identifying label is refused with 0 turns.
	_, err = d.Answer(context.Background(), AnswerRequest{
		Job:       Job{Company: "Acme", Title: "Engineer", Description: "Build Go services."},
		Questions: []Question{{Label: "Years of Go for Jordan Rivera?"}},
	})
	if errCode(err) != CodeNotDrafted || len(p.reqs) != 0 {
		t.Fatalf("identifying answer label: code=%q reqs=%d", errCode(err), len(p.reqs))
	}

	// Identifying option is refused with 0 turns.
	_, err = d.Answer(context.Background(), AnswerRequest{
		Job:       Job{Company: "Acme", Title: "Engineer", Description: "Build Go services."},
		Questions: []Question{{Label: "Have you shipped Go?", Options: []string{"Yes", "Jordan Rivera"}}},
	})
	if errCode(err) != CodeNotDrafted || len(p.reqs) != 0 {
		t.Fatalf("identifying answer option: code=%q reqs=%d", errCode(err), len(p.reqs))
	}

	// Clean work-history question succeeds and scrubs leaking posting lines while keeping company URLs.
	res, err := d.Answer(context.Background(), AnswerRequest{
		Job: Job{
			Company: "Acme",
			Title:   "Engineer",
			Description: strings.Join([]string{
				"Build Go services at Acme.",
				"Logged in: Jordan Rivera (jordan@example.org)",
				"Call 415-555-0199",
				"Docs: https://acme.example/careers",
			}, "\n"),
		},
		Questions: []Question{{Label: "How many years of Go experience?"}},
	})
	if err != nil {
		t.Fatalf("Answer failed: %v", err)
	}
	if len(res.Answers) != 1 || res.Answers[0].Text != "4 years" {
		t.Fatalf("answers = %+v", res.Answers)
	}
	prompt := p.reqs[0].Messages[0].Text()
	for _, leak := range []string{"Jordan Rivera", "jordan@example.org", "415-555-0199"} {
		if strings.Contains(prompt, leak) {
			t.Errorf("answer prompt leaked %q:\n%s", leak, prompt)
		}
	}
	if !strings.Contains(prompt, "https://acme.example/careers") {
		t.Errorf("ordinary company URL was stripped from answer prompt:\n%s", prompt)
	}
}
