package rkbresume

import (
	"context"
	"strings"
	"testing"

	"github.com/bharathvbcr/Vani/internal/decide/llmbackend"
)

func TestJobTextAndKeywordTextAlignWithTransportScrubber(t *testing.T) {
	req := Request{
		Company:     "Acme Corp",
		Title:       "Staff Go Engineer",
		Description: "Build distributed Kubernetes services in Go. Contact Ada Lovelace at ada@example.com or +1 415-555-0199.",
	}
	sc := llmbackend.NewScrubber([]string{"Ada Lovelace"})

	jt := scrubJobText(req, sc)
	kt := scrubKeywordText(req, sc)

	for _, forbidden := range []string{"Ada Lovelace", "ada@example.com", "415-555-0199"} {
		if strings.Contains(jt, forbidden) {
			t.Errorf("scrubJobText leaked %q: %q", forbidden, jt)
		}
		if strings.Contains(kt, forbidden) {
			t.Errorf("scrubKeywordText leaked %q: %q", forbidden, kt)
		}
	}
	if _, err := checkKeywords([]string{"Kubernetes", "distributed"}, kt); err != nil {
		t.Errorf("real JD keywords rejected after scrubbing: %v", err)
	}
	if _, err := checkKeywords([]string{"ada@example.com"}, kt); err == nil {
		t.Error("scrubbed email was accepted as a jd_keyword")
	}
	if _, err := checkKeywords([]string{"Ada Lovelace"}, kt); err == nil {
		t.Error("scrubbed owner header name was accepted as a jd_keyword")
	}
	// Default jobText(req) without owner headers must still scrub contact shapes.
	plainJT := jobText(req)
	if strings.Contains(plainJT, "ada@example.com") || strings.Contains(plainJT, "415-555-0199") {
		t.Errorf("jobText(req) leaked contact shape: %q", plainJT)
	}
}

func TestBuildScrubsExtraOwnerStringsInPromptAndRKBOutput(t *testing.T) {
	fx := newFixture(t)
	jarvisName := "Zqjarvisgiven Zqjarvisfamily"
	jarvisAddr := "742 Zqevergreen Terrace"
	jarvisURL := "linkedin.com/in/zqjarvishandle"

	// Make rkb fail lint once with a message echoing Jarvis-only PII so we also
	// verify b.scrub cleans rkb output before retry feedback or error reporting.
	lintCalls := 0
	fx.rkb.lint = func(sel string) (int, string) {
		lintCalls++
		if lintCalls == 1 {
			return 1, "ERROR: echoed " + jarvisName + " at " + jarvisAddr + " (" + jarvisURL + ")\n"
		}
		return 0, ""
	}

	reply := validReply()
	fx.provider.replies = []string{reply, reply}
	fx.cfg.ExtraOwnerStrings = []string{jarvisName, "Zqjarvisgiven", "Zqjarvisfamily", jarvisAddr, jarvisURL}

	req := Request{
		Company:     "Acme Corp",
		Title:       "Staff Go Engineer",
		Description: testJD + "\nLogged-in banner: " + jarvisName + ", " + jarvisAddr + ", https://www." + jarvisURL + ".",
	}
	res, err := Build(context.Background(), fx.cfg, req)
	if err != nil {
		t.Fatalf("Build failed: %v", err)
	}
	if res.Source != SourceTailored {
		t.Fatalf("Source = %q, want %q (reason %q)", res.Source, SourceTailored, res.Reason)
	}
	if len(fx.provider.reqs) < 2 {
		t.Fatalf("expected initial + retry model turns, got %d", len(fx.provider.reqs))
	}
	for i, r := range fx.provider.reqs {
		for _, m := range r.Messages {
			text := m.Text()
			for _, forbidden := range []string{"Zqjarvisgiven", "Zqjarvisfamily", jarvisAddr, jarvisURL} {
				if strings.Contains(text, forbidden) {
					t.Errorf("turn %d message leaked Jarvis ExtraOwnerString %q: %s", i, forbidden, text)
				}
			}
		}
	}
}
