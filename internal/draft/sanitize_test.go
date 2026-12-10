package draft

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/bharathvbcr/Vani/internal/decide/fieldtriage"
)

func TestNeverDraftedAndPinnedBlockPersonalAndPersonalShape(t *testing.T) {
	refusedQuestions := []string{
		"Email address",
		"Phone number",
		"Email_Address",
		"first-name",
		"GitHub URL",
		"LinkedIn profile",
		"Street address",
		"Full name",
		"Describe a time a teammate didn't agree with your email address",
		"Reach me at ada@example.test",
		"Call +1 555-010-0199",
		"Call 555-0199",
		"Visit https://ada.example.test/cv",
		"Invalid utf8 \xff question",
		strings.Repeat("a", fieldtriage.MaxLabelRunes+1),
	}
	for _, q := range refusedQuestions {
		if c := NeverDrafted(q); c == "" {
			t.Errorf("NeverDrafted(%q) = \"\", want pinned category", clip(q, 60))
		}
	}

	allowedQuestions := []string{
		"Why do you want to work on inference at Modal?",
		"Describe a time a teammate didn't agree with your approach.",
		"What technical challenge are you most proud of solving?",
	}
	for _, q := range allowedQuestions {
		if c := NeverDrafted(q); c != "" {
			t.Errorf("NeverDrafted(%q) = %q, want \"\"", q, c)
		}
	}

	// Motivation question naming a platform company (e.g. GitLab) is allowed in
	// Request.Validate when stripping the company leaves no personal wording,
	// whereas a contact question at the same company is still refused.
	if c := neverDraftedForRequest("Why GitLab?", "GitLab"); c != "" {
		t.Errorf("neverDraftedForRequest(Why GitLab?, GitLab) = %q, want \"\"", c)
	}
	if c := neverDraftedForRequest("GitLab URL", "GitLab"); c == "" {
		t.Errorf("neverDraftedForRequest(GitLab URL, GitLab) = \"\", want pinned")
	}
	if c := neverDraftedForRequest("Why GitLab? Enter your email", "GitLab"); c == "" {
		t.Errorf("neverDraftedForRequest(Why GitLab? Enter your email, GitLab) = \"\", want pinned")
	}

	// Pinned blocks personal labels, contact-shaped labels, and contact-shaped options.
	pinnedCases := []struct {
		name    string
		label   string
		options []string
	}{
		{"personal label", "Email address", nil},
		{"github url", "GitHub URL", nil},
		{"contact-shaped label", "Confirm ada@example.test", nil},
		{"email option", "Select one", []string{"ada@example.test", "Other"}},
		{"phone option", "Select one", []string{"+1 (555) 010-0199", "Other"}},
		{"url option", "Select one", []string{"https://ada.example.test", "Other"}},
		{"invalid utf8 option", "Select one", []string{"Yes", "Bad\xffOpt"}},
	}
	for _, tc := range pinnedCases {
		if c := Pinned(tc.label, tc.options); c == "" {
			t.Errorf("%s: Pinned(%q, %v) = \"\", want pinned", tc.name, tc.label, tc.options)
		}
	}
	if c := Pinned("Have you shipped Python services?", []string{"Yes", "No"}); c != "" {
		t.Errorf("clean choice pinned as %q", c)
	}
}

func TestSanitizerDropsLeakingPostingLinesAndBlanksCompanyTitle(t *testing.T) {
	dir := t.TempDir()
	bankPath := filepath.Join(dir, "bank.json")
	bankDoc := map[string]any{
		"headers": map[string]any{
			"default": map[string]any{
				"name":     "Zebra Quuxington",
				"headline": "Inference Engineer",
				"contact":  []string{"zebra.header@example.test", "Quuxville"},
			},
		},
	}
	raw, err := json.Marshal(bankDoc)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(bankPath, raw, 0o600); err != nil {
		t.Fatal(err)
	}

	headers := BankHeaderStrings(bankPath)
	for _, h := range headers {
		if h == "Inference Engineer" {
			t.Fatalf("BankHeaderStrings included generic headline %q", h)
		}
	}
	san := NewSanitizer(func(s string) bool {
		return strings.Contains(strings.ToLower(s), "zephyrnet")
	}, headers)

	// Email straddling the 1000-rune window boundary (positions 995..1015).
	straddleLine := strings.Repeat("a", sanitizeWindow-5) + "ada@example.test" + strings.Repeat("b", 20)
	oversizedLine := strings.Repeat("x", MaxPostingRunes+1)

	desc := strings.Join([]string{
		"Own LLM inference latency at Modal.",
		"Learn more at https://modal.com/careers and www.modal.com.",
		"Logged in as ada.lovelace@example.test",
		"Call +1 (555) 010-0199 for support",
		"Previous project: Zephyrnet",
		"Welcome back, Zebra Quuxington",
		"City: Quuxville",
		straddleLine,
		oversizedLine,
		"Invalid UTF-8 line \xff should be dropped",
		"Build reliable Inference Engineer tooling.",
	}, "\n")

	got := san.SanitizeJob(Job{
		Company:     "Modal",
		Title:       "Inference Engineer",
		Description: desc,
	})
	if got.Company != "Modal" || got.Title != "Inference Engineer" {
		t.Errorf("clean company/title modified: %+v", got)
	}
	for _, want := range []string{
		"Own LLM inference latency at Modal.",
		"https://modal.com/careers",
		"www.modal.com",
		"Build reliable Inference Engineer tooling.",
	} {
		if !strings.Contains(got.Description, want) {
			t.Errorf("sanitized description dropped %q:\n%s", want, got.Description)
		}
	}
	for _, leak := range []string{
		"ada.lovelace@example.test",
		"555",
		"Zephyrnet",
		"Zebra Quuxington",
		"Quuxville",
		"ada@example.test",
		strings.Repeat("x", 100),
		"\xff",
	} {
		if strings.Contains(got.Description, leak) {
			t.Errorf("sanitized description still contains %q", leak)
		}
	}

	// Leaking company and title are blanked.
	leakingJob := san.SanitizeJob(Job{
		Company: "Contact ada@example.test",
		Title:   "Engineer for Zebra Quuxington",
	})
	if leakingJob.Company != "" || leakingJob.Title != "" {
		t.Errorf("leaking company/title not blanked: %+v", leakingJob)
	}
}

func TestDraftRefusesPersonalAndScrubsAdversarialPostingBeforeLLM(t *testing.T) {
	san := NewSanitizer(func(s string) bool {
		return strings.Contains(strings.ToLower(s), "zephyrnet")
	}, []string{"Zebra Quuxington"})

	for _, q := range []string{
		"What is your email address?",
		"GitHub URL",
		"Reach me at ada@example.test",
		"Tell us about Zephyrnet",
		"Why did Zebra Quuxington apply?",
	} {
		p := &provider{text: "should not be called"}
		d, err := New(p, Config{Model: "m", Sanitizer: san, Timeout: 2 * time.Second}, kb())
		if err != nil {
			t.Fatal(err)
		}
		_, err = d.Draft(context.Background(), Request{
			Question: q,
			Job:      Job{Company: "Modal", Title: "Inference Engineer", Description: "Own LLM inference latency."},
		})
		var de *Error
		if !errors.As(err, &de) || de.Code != CodeNotDrafted {
			t.Errorf("%q: err = %v, want CodeNotDrafted", q, err)
		}
		if len(p.reqs) != 0 {
			t.Errorf("%q: reached provider (%d turns)", q, len(p.reqs))
		}
	}

	// Clean question with adversarial posting: leaking lines dropped, clean lines and company URL kept.
	p := &provider{text: "I want to build inference tooling at Modal."}
	d, err := New(p, Config{Model: "m", Sanitizer: san, Timeout: 2 * time.Second}, kb())
	if err != nil {
		t.Fatal(err)
	}
	desc := strings.Join([]string{
		"Own LLM inference latency at Modal.",
		"Careers: https://modal.com/careers",
		"Signed in: ada@example.test",
		"Phone: +1 555-010-0199",
		"Owner term: Zephyrnet",
		"Header: Zebra Quuxington",
		strings.Repeat("z", MaxPostingRunes+10),
	}, "\n")
	if _, err := d.Draft(context.Background(), Request{
		Question: "Why Modal?",
		Job:      Job{Company: "Modal", Title: "Inference Engineer", Description: desc},
	}); err != nil {
		t.Fatal(err)
	}
	if len(p.reqs) != 1 {
		t.Fatalf("got %d provider turns, want 1", len(p.reqs))
	}
	sent := p.reqs[0].Messages[0].Text()
	for _, leak := range []string{"ada@example.test", "555-010-0199", "Zephyrnet", "Zebra Quuxington", strings.Repeat("z", 100)} {
		if strings.Contains(sent, leak) {
			t.Errorf("LLM prompt contains leaked %q", leak)
		}
	}
	for _, keep := range []string{"Own LLM inference latency at Modal.", "https://modal.com/careers"} {
		if !strings.Contains(sent, keep) {
			t.Errorf("LLM prompt missing %q", keep)
		}
	}
}

func TestAnswerRefusesPersonalAndScrubsAdversarialPostingBeforeLLM(t *testing.T) {
	san := NewSanitizer(func(s string) bool {
		return strings.Contains(strings.ToLower(s), "zephyrnet")
	}, []string{"Zebra Quuxington"})

	refused := []Question{
		{Label: "Email address"},
		{Label: "Phone number"},
		{Label: "GitHub URL"},
		{Label: "Confirm ada@example.test"},
		{Label: "Select one", Options: []string{"ada@example.test", "None"}},
		{Label: "Select one", Options: []string{"+1 555-010-0199", "None"}},
		{Label: "Select one", Options: []string{"https://ada.example.test", "None"}},
		{Label: "Years at Zephyrnet?"},
		{Label: "Select one", Options: []string{"Zebra Quuxington", "Other"}},
	}
	for _, q := range refused {
		p := answerReply(okReply)
		d, err := New(p, Config{Model: "m", Sanitizer: san, Timeout: 2 * time.Second}, answerKB())
		if err != nil {
			t.Fatal(err)
		}
		_, err = d.Answer(context.Background(), AnswerRequest{Job: answerJob, Questions: []Question{q}})
		var de *Error
		if !errors.As(err, &de) || de.Code != CodeNotDrafted {
			t.Errorf("%+v: err = %v, want CodeNotDrafted", q, err)
		}
		if len(p.reqs) != 0 {
			t.Errorf("%+v: reached provider (%d turns)", q, len(p.reqs))
		}
	}

	// Clean questions with adversarial posting and leaking company/title.
	p := answerReply(okReply)
	d, err := New(p, Config{Model: "m", Sanitizer: san, Timeout: 2 * time.Second}, answerKB())
	if err != nil {
		t.Fatal(err)
	}
	req := twoQ()
	req.Job = Job{
		Company: "Contact ada@example.test",
		Title:   "Engineer (Zebra Quuxington)",
		Description: strings.Join([]string{
			"Build Python services for customers.",
			"See https://modal.com/jobs for details.",
			"Logged in as ada@example.test",
			"Call 555-0199",
			"Owner: Zephyrnet",
			strings.Repeat("q", MaxPostingRunes+5),
		}, "\n"),
	}
	if _, err := d.Answer(context.Background(), req); err != nil {
		t.Fatal(err)
	}
	if len(p.reqs) != 1 {
		t.Fatalf("got %d turns, want 1", len(p.reqs))
	}
	sent := p.reqs[0].Messages[0].Text()
	for _, leak := range []string{"ada@example.test", "555-0199", "Zephyrnet", "Zebra Quuxington", strings.Repeat("q", 100)} {
		if strings.Contains(sent, leak) {
			t.Errorf("batched LLM prompt contains leaked %q", leak)
		}
	}
	for _, keep := range []string{"Build Python services for customers.", "https://modal.com/jobs"} {
		if !strings.Contains(sent, keep) {
			t.Errorf("batched LLM prompt missing %q", keep)
		}
	}
}
