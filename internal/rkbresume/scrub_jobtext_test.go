package rkbresume

import (
	"context"
	"errors"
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

func TestBuildExtraOwnerStringsRedactsJarvisOnlyContacts(t *testing.T) {
	// 1. Outbound prompt framing (b.frameScrub) must redact ExtraOwnerStrings.
	f := newFixture(t)
	f.cfg.ExtraOwnerStrings = []string{"Zqjarvisgiven", "Zqjarvisfamily", "zqjarvishandle"}
	f.provider.replies = []string{validReply()}
	_, err := Build(context.Background(), f.cfg, Request{
		Company:     "Example AI for Zqjarvisgiven",
		Title:       "Inference Engineer (zqjarvishandle)",
		Description: testJD + "\nPrepared for Zqjarvisfamily.",
	})
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	if len(f.provider.reqs) == 0 {
		t.Fatal("expected at least one model request")
	}
	prompt := f.provider.reqs[0].Messages[0].Text()
	for _, forbidden := range []string{"Zqjarvisgiven", "Zqjarvisfamily", "zqjarvishandle"} {
		if strings.Contains(strings.ToLower(prompt), strings.ToLower(forbidden)) {
			t.Errorf("resume prompt leaked ExtraOwnerStrings value %q:\n%s", forbidden, prompt)
		}
	}

	// 2. rkb stderr/error scrubbing (b.scrub) must also redact ExtraOwnerStrings.
	f2 := newFixture(t)
	f2.cfg.ExtraOwnerStrings = []string{"Zqjarvisgiven", "zqjarvishandle"}
	f2.rkb.runErr = map[string]error{"claims-used": errors.New("rkb failed for Zqjarvisgiven (zqjarvishandle)")}
	_, err = Build(context.Background(), f2.cfg, Request{
		Company:     "Example AI",
		Title:       "Inference Engineer",
		Description: testJD,
	})
	if err == nil {
		t.Fatal("expected error from failing rkb")
	}
	for _, forbidden := range []string{"Zqjarvisgiven", "zqjarvishandle"} {
		if strings.Contains(strings.ToLower(err.Error()), strings.ToLower(forbidden)) {
			t.Errorf("rkb error leaked ExtraOwnerStrings value %q: %v", forbidden, err)
		}
	}
}

