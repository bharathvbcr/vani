package rkbresume

import (
	"context"
	"strings"
	"testing"
)

func TestPromptScrubsOwnerHeaderAndContactTokensAndKeepsKeywordsAligned(t *testing.T) {
	f := newFixture(t)
	req := Request{
		Company: "Acme " + ownerName,
		Title:   "Staff Engineer " + ownerContact,
		Description: strings.Join([]string{
			testJD,
			"Welcome back, " + ownerName + "!",
			"Direct email: recruiter@acme.example",
			"Call 415-555-0199 for questions.",
			"Learn more at https://acme.example/engineering.",
		}, "\n"),
	}
	f.provider.replies = []string{validReply()}
	res, err := Build(context.Background(), f.cfg, req)
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	if res.Source != SourceTailored {
		t.Fatalf("Source = %q, want %q (reason: %s)", res.Source, SourceTailored, res.Reason)
	}
	if len(f.provider.reqs) != 1 {
		t.Fatalf("got %d model requests, want 1", len(f.provider.reqs))
	}
	sent := f.provider.reqs[0].Messages[0].Text()
	for _, leak := range []string{ownerName, ownerContact, "recruiter@acme.example", "415-555-0199"} {
		if strings.Contains(sent, leak) {
			t.Errorf("recorded prompt leaked %q:\n%s", leak, sent)
		}
	}
	if !strings.Contains(sent, "https://acme.example/engineering") {
		t.Errorf("expected company URL to survive in prompt:\n%s", sent)
	}
	if !strings.Contains(sent, "Company: Acme "+headerMask) {
		t.Errorf("expected owner header value in Company to be masked:\n%s", sent)
	}
}

func TestKeywordVerificationMatchesScrubbedPosting(t *testing.T) {
	b := &builder{scrub: newScrubber([]string{ownerName, ownerContact})}
	req := Request{
		Company: "Acme",
		Title:   "Platform Engineer",
		Description: strings.Join([]string{
			"Build distributed Go services with Kubernetes and PostgreSQL.",
			"Recruiter contact: secretkeyword@acme.example",
			"Owner note: " + ownerName,
		}, "\n"),
	}
	kw := b.keywordText(req)
	if strings.Contains(kw, "secretkeyword") || strings.Contains(kw, ownerName) {
		t.Fatalf("keywordText leaked scrubbed content: %q", kw)
	}
	if _, err := checkKeywords([]string{"Go", "Kubernetes", "PostgreSQL"}, kw); err != nil {
		t.Fatalf("checkKeywords refused valid keywords from surviving lines: %v", err)
	}
	if _, err := checkKeywords([]string{"secretkeyword"}, kw); err == nil {
		t.Fatalf("checkKeywords accepted keyword from a dropped contact line")
	}
}
