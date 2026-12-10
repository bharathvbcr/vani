package draft

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/bharathvbcr/Vani/internal/decide/llmbackend"
)

type stubWords []string

func (w stubWords) FoundOwner(s string) []string {
	low := strings.ToLower(s)
	var hits []string
	for _, term := range w {
		if strings.Contains(low, strings.ToLower(term)) {
			hits = append(hits, term)
		}
	}
	return hits
}

func assertPersonalDataErr(t *testing.T, err error) {
	t.Helper()
	if err == nil {
		t.Fatal("expected personal_data error, got nil")
	}
	var de *Error
	if !errors.As(err, &de) || de.Code != CodePersonalData {
		t.Fatalf("err = %v, want CodePersonalData (%q)", err, CodePersonalData)
	}
}

func TestRequestValidateRejectsPersonalData(t *testing.T) {
	cleanJob := Job{Company: "Modal", Title: "Inference Engineer", Description: "Build low-latency inference systems in Go and Python."}
	cases := []struct {
		name string
		req  Request
	}{
		{
			name: "personal question label (email)",
			req:  Request{Question: "What is your email address?", Job: cleanJob},
		},
		{
			name: "personal question label (phone)",
			req:  Request{Question: "Mobile phone number", Job: cleanJob},
		},
		{
			name: "contact shape embedded in question",
			req:  Request{Question: "Why do you want to work here? Reach alice@example.test", Job: cleanJob},
		},
		{
			name: "email in posting description",
			req:  Request{Question: "Why Modal?", Job: Job{Company: "Modal", Title: "Engineer", Description: "Send questions to recruiter@modal.example."}},
		},
		{
			name: "phone past MaxLabelRunes in posting description",
			req:  Request{Question: "Why Modal?", Job: Job{Company: "Modal", Title: "Engineer", Description: strings.Repeat("Build distributed systems. ", 80) + "Call 415-555-0199."}},
		},
		{
			name: "email in job company",
			req:  Request{Question: "Why this team?", Job: Job{Company: "hr@modal.example", Title: "Engineer", Description: "Build systems."}},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			r := tc.req
			assertPersonalDataErr(t, r.Validate())
		})
	}
}

func TestDrafterRefusesOwnerIdentifyingWordsWithZeroEgress(t *testing.T) {
	p := &provider{text: "Should never be called."}
	d, err := New(p, Config{Model: "m", Words: stubWords{"Ada Lovelace"}}, kb())
	if err != nil {
		t.Fatal(err)
	}
	_, err = d.Draft(context.Background(), Request{
		Question: "Why Modal?",
		Job:      Job{Company: "Modal", Title: "Engineer", Description: "Welcome Ada Lovelace, please complete this application."},
	})
	assertPersonalDataErr(t, err)
	if len(p.reqs) != 0 {
		t.Fatalf("provider called %d times, want 0", len(p.reqs))
	}
}

func TestAnswerRequestValidateRejectsPersonalData(t *testing.T) {
	cleanJob := Job{Company: "Modal", Title: "Backend Engineer", Description: "Build Python services."}
	cases := []struct {
		name string
		req  AnswerRequest
	}{
		{
			name: "personal question label",
			req:  AnswerRequest{Job: cleanJob, Questions: []Question{{Label: "Phone number"}}},
		},
		{
			name: "email in option",
			req:  AnswerRequest{Job: cleanJob, Questions: []Question{{Label: "Preferred channel?", Options: []string{"Portal", "alice@example.test"}}}},
		},
		{
			name: "phone in posting",
			req:  AnswerRequest{Job: Job{Company: "Modal", Title: "Backend Engineer", Description: "Questions? Call +1 415 555 0100."}, Questions: []Question{{Label: "Years of Python?"}}},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			r := tc.req
			assertPersonalDataErr(t, r.Validate())
		})
	}
}

func TestAnswerRefusesOwnerWordsWithZeroEgress(t *testing.T) {
	p := &provider{text: `{"q1":{"none":true}}`}
	d, err := New(p, Config{Model: "m", Words: stubWords{"Ada Lovelace"}}, kb())
	if err != nil {
		t.Fatal(err)
	}
	_, err = d.Answer(context.Background(), AnswerRequest{
		Job:       Job{Company: "Modal", Title: "Engineer", Description: "Build Python services."},
		Questions: []Question{{Label: "Preferred option?", Options: []string{"Option A", "Ada Lovelace"}}},
	})
	assertPersonalDataErr(t, err)
	if len(p.reqs) != 0 {
		t.Fatalf("provider called %d times, want 0", len(p.reqs))
	}

	// Also verify context-level identifying words work when Config.Words is unset.
	d2, err := New(p, Config{Model: "m"}, kb())
	if err != nil {
		t.Fatal(err)
	}
	ctx := llmbackend.WithIdentifyingWords(context.Background(), stubWords{"Ada Lovelace"})
	_, err = d2.Answer(ctx, AnswerRequest{
		Job:       Job{Company: "Modal", Title: "Engineer", Description: "Signed in as Ada Lovelace."},
		Questions: []Question{{Label: "Years of Python?"}},
	})
	assertPersonalDataErr(t, err)
	if len(p.reqs) != 0 {
		t.Fatalf("provider called %d times, want 0", len(p.reqs))
	}
}
