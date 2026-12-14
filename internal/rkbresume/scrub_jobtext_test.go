package rkbresume

import (
	"context"
	"errors"
	"fmt"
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

func TestBuilderLoadFailsClosedOnMalformedBankHeaderAndOverflow(t *testing.T) {
	t.Run("malformed_bank_headers_fails_closed_before_rkb", func(t *testing.T) {
		fx := newFixture(t)
		editJSON(t, fx.base, func(m map[string]any) { m["header"] = "default" })
		editJSON(t, fx.bank, func(m map[string]any) { m["headers"] = "corrupted" })

		_, err := fx.build()
		wantCode(t, err, CodeKB)
		if len(fx.rkb.calls) != 0 {
			t.Errorf("rkb invoked %d times despite malformed bank header", len(fx.rkb.calls))
		}
		if len(fx.provider.reqs) != 0 {
			t.Errorf("provider invoked %d times despite malformed bank header", len(fx.provider.reqs))
		}
	})

	t.Run("scrubber_overflow_fails_closed_before_rkb", func(t *testing.T) {
		fx := newFixture(t)
		extra := make([]string, 2005)
		for i := range extra {
			extra[i] = fmt.Sprintf("zqoverflowterm%04d", i)
		}
		fx.cfg.ExtraOwnerStrings = extra

		_, err := fx.build()
		wantCode(t, err, CodeConfig)
		if len(fx.rkb.calls) != 0 {
			t.Errorf("rkb invoked %d times despite scrubber overflow", len(fx.rkb.calls))
		}
		if len(fx.provider.reqs) != 0 {
			t.Errorf("provider invoked %d times despite scrubber overflow", len(fx.provider.reqs))
		}
	})
}

func TestRKBAndRedraftScrubStandaloneLetterheadNamesUnicodeAndContacts(t *testing.T) {
	t.Run("claims_runner_error_and_stderr", func(t *testing.T) {
		fx := newFixture(t)
		editJSON(t, fx.base, func(m map[string]any) { m["header"] = "default" })
		fx.rkb.runErr = map[string]error{
			"claims-plain": errors.New("failed for Zed, Ówner, other@personal.io and +1 415-555-0199"),
		}
		_, err := fx.build()
		if err == nil {
			t.Fatal("expected error")
		}
		for _, forbidden := range []string{"Zed", "Ówner", "Owner", "other@personal.io", "415-555-0199"} {
			if strings.Contains(err.Error(), forbidden) {
				t.Errorf("claims error leaked %q: %v", forbidden, err)
			}
		}
		if !strings.Contains(err.Error(), llmbackend.RedactedMask) {
			t.Errorf("expected %q in scrubbed error: %v", llmbackend.RedactedMask, err)
		}
	})

	t.Run("rkb_lint_and_fit_advice_and_ids", func(t *testing.T) {
		fx := newFixture(t)
		editJSON(t, fx.base, func(m map[string]any) { m["header"] = "default" })
		fx.rkb.fit = func(string) fitSpec {
			return fitSpec{
				status:  2,
				advice:  "OVERFLOW for Zéd and Owner (reach backup@example.com or 650-555-0142)",
				pages:   3,
				pdf:     testPDF,
				orphans: []string{"Zed-orphan", "owner@example.com"},
			}
		}
		fx.provider.replies = []string{validReply(), validReply()}
		_, err := fx.build()
		if err == nil {
			t.Fatal("expected fit failure")
		}
		all := err.Error()
		for _, r := range fx.provider.reqs {
			all += "\n" + userText(r)
		}
		for _, forbidden := range []string{"Zéd", "Zed", "Owner", "backup@example.com", "650-555-0142", "owner@example.com"} {
			if strings.Contains(all, forbidden) {
				t.Errorf("fit error/retry leaked %q: %s", forbidden, all)
			}
		}
		if !strings.Contains(all, llmbackend.RedactedMask) {
			t.Errorf("expected %q in fit error/retry: %s", llmbackend.RedactedMask, all)
		}
	})

	t.Run("redraft_instruction", func(t *testing.T) {
		fx := newFixture(t)
		editJSON(t, fx.base, func(m map[string]any) { m["header"] = "default" })
		editJSON(t, fx.bank, func(m map[string]any) {
			m["headers"] = map[string]any{
				"default": map[string]any{"name": "Zed Q. Kestrel", "contact": []string{ownerContact}},
			}
		})
		fx.cfg.Tailor = Tailor{
			Instruction: "highlight Zéd and Kestrel in the summary",
		}
		fx.provider.replies = []string{validReply()}
		res := mustBuild(t, fx)
		prompt := lastPrompt(t, fx)
		for _, forbidden := range []string{"Zéd", "Zed", "Kestrel"} {
			if strings.Contains(res.Instruction, forbidden) || strings.Contains(prompt, forbidden) {
				t.Errorf("redraft instruction/prompt leaked %q: instr=%q", forbidden, res.Instruction)
			}
		}
		if !strings.Contains(res.Instruction, llmbackend.RedactedMask) {
			t.Errorf("expected %q in cleaned instruction: %q", llmbackend.RedactedMask, res.Instruction)
		}

		// cleanInstruction also scrubs contact shapes via llmbackend.Scrubber.
		b := &builder{out: ownerScrub{words: llmbackend.NewScrubber([]string{"Zed", "Kestrel"})}}
		cleaned := b.cleanInstruction("reach Zéd at backup@example.com or +1 415-555-0199")
		for _, forbidden := range []string{"Zéd", "backup@example.com", "415-555-0199"} {
			if strings.Contains(cleaned, forbidden) {
				t.Errorf("cleanInstruction leaked %q: %q", forbidden, cleaned)
			}
		}
	})
}
