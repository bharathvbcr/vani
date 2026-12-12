package rkbresume

import (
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
