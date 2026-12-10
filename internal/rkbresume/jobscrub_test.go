package rkbresume

import (
	"context"
	"strings"
	"testing"
)

func TestJobTextDropsContactLinesAndBlanksContactFields(t *testing.T) {
	const (
		leakEmail  = "applicant.leak@example.invalid"
		leakPhone  = "+1 555 010 0199"
		companyURL = "https://acme.example/careers"
	)
	got := jobText(Request{
		Company: leakEmail,
		Title:   leakPhone,
		Description: strings.Join([]string{
			"Build Go services at scale.",
			"Visit " + companyURL,
			"Logged-in email: " + leakEmail,
			"Logged-in phone: " + leakPhone,
			"Distributed systems and Postgres.",
		}, "\n"),
	})
	for _, forbidden := range []string{leakEmail, leakPhone, "Company:", "Job title:"} {
		if strings.Contains(got, forbidden) {
			t.Errorf("jobText leaked %q:\n%s", forbidden, got)
		}
	}
	for _, keep := range []string{companyURL, "Build Go services at scale.", "Distributed systems and Postgres."} {
		if !strings.Contains(got, keep) {
			t.Errorf("jobText dropped %q:\n%s", keep, got)
		}
	}
}

func TestSelectionPromptScrubsOwnerHeaderAndContactLinesFromJobText(t *testing.T) {
	const (
		leakEmail  = "extra.leak@example.invalid"
		leakPhone  = "(555) 010-0199"
		companyURL = "https://acme.example/jobs"
	)
	f := newFixture(t)
	f.provider.replies = []string{validReply()}
	req := Request{
		Company: "Acme",
		Title:   "Systems Engineer",
		Description: strings.Join([]string{
			testJD,
			"Company site: " + companyURL,
			"Logged in as " + ownerName + " (" + ownerContact + ")",
			"Fallback email: " + leakEmail,
			"Fallback phone: " + leakPhone,
		}, "\n"),
	}

	res, err := Build(context.Background(), f.cfg, req)
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	if len(res.PDF) == 0 || res.Pages != 2 {
		t.Fatalf("result = %+v", res)
	}
	if res.Source != SourceTailored {
		t.Fatalf("Source = %q, want %q (reason: %s)", res.Source, SourceTailored, res.Reason)
	}
	if len(f.provider.reqs) != 1 {
		t.Fatalf("got %d provider turns, want 1", len(f.provider.reqs))
	}
	sent := f.provider.reqs[0].Messages[0].Text()
	for _, forbidden := range []string{ownerName, ownerContact, leakEmail, leakPhone} {
		if strings.Contains(sent, forbidden) {
			t.Errorf("selection prompt leaked %q:\n%s", forbidden, sent)
		}
	}
	if !strings.Contains(sent, companyURL) {
		t.Errorf("selection prompt dropped company URL %q:\n%s", companyURL, sent)
	}
}
