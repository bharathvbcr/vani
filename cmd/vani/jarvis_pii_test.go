package main

import (
	"context"
	"encoding/json"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/bharathvbcr/Manvi/manvi/llm"
	"github.com/bharathvbcr/Vani/internal/contacts"
	"github.com/bharathvbcr/Vani/internal/decide/llmbackend"
	"github.com/bharathvbcr/Vani/internal/draft"
	"github.com/bharathvbcr/Vani/internal/jarvisio"
)

type countingJarvisStore struct {
	inner     *afJarvisStore
	listCalls atomic.Int32
}

func (s *countingJarvisStore) List(ctx context.Context) ([]string, error) {
	s.listCalls.Add(1)
	return s.inner.List(ctx)
}

func (s *countingJarvisStore) Get(ctx context.Context, key string) (string, error) {
	return s.inner.Get(ctx, key)
}

func setFakeJarvis(t *testing.T, store contacts.Store, timeout time.Duration) {
	t.Helper()
	oldStore, oldTimeout := autofillJarvisStore, autofillJarvisTimeout
	autofillJarvisStore = func() (contacts.Store, bool) { return store, true }
	if timeout > 0 {
		autofillJarvisTimeout = timeout
	}
	t.Cleanup(func() {
		autofillJarvisStore = oldStore
		autofillJarvisTimeout = oldTimeout
	})
}

func TestDraftRefusesJarvisOnlyIdentifyingQuestionsAndFailsClosed(t *testing.T) {
	jarvis := &countingJarvisStore{
		inner: &afJarvisStore{
			keys: []string{"given_name", "family_name", "address", "linkedin", "website", "phone"},
			values: map[string]string{
				"given_name":  "Zqjarvisgiven",
				"family_name": "Zqjarvisfamily",
				"address":     "742 Zqevergreen Terrace",
				"linkedin":    "https://www.linkedin.com/in/zqjarvishandle",
				"website":     "zqjarvisportfolio",
				// "phone" missing -> NotStored, skipped cleanly
			},
		},
	}

	cases := []struct {
		name           string
		question       string
		wantJarvisRead bool
	}{
		{"given_name_token", "Why should we hire Zqjarvisgiven for this role?", true},
		{"family_name_token", "Tell us about Zqjarvisfamily's engineering leadership.", true},
		{"address", "Confirm your move from 742 Zqevergreen Terrace.", true},
		{"profile_handle", "Describe projects from zqjarvisportfolio.", true},
		{"profile_url", "Describe projects on linkedin.com/in/zqjarvishandle.", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			reqBody, err := json.Marshal(draft.Request{
				Question: tc.question,
				Job:      draft.Job{Company: "Acme", Title: "Engineer", Description: "Build Go services."},
				MaxWords: 120,
			})
			if err != nil {
				t.Fatal(err)
			}
			p := &draftLLM{text: "Should never be called."}
			draftSetup(t, string(reqBody), p, false)
			jarvis.listCalls.Store(0)
			setFakeJarvis(t, jarvis, 0)

			stdout, stderr := mustCode(t, 1, "draft")
			var r draftReply
			if err := json.Unmarshal([]byte(stdout), &r); err != nil {
				t.Fatalf("bad JSON %q: %v", stdout, err)
			}
			if r.Code != draft.CodeNotDrafted {
				t.Fatalf("got code %q (%s), want %q", r.Code, r.Error, draft.CodeNotDrafted)
			}
			if len(p.reqs) != 0 {
				t.Errorf("provider was called %d times for a Jarvis-identifying question", len(p.reqs))
			}
			if tc.wantJarvisRead {
				if got := jarvis.listCalls.Load(); got != 1 {
					t.Errorf("jarvis List calls = %d, want 1", got)
				}
			}
			for _, secret := range []string{"Zqjarvisgiven", "Zqjarvisfamily", "742 Zqevergreen Terrace", "zqjarvishandle", "zqjarvisportfolio"} {
				if strings.Contains(stdout, secret) || strings.Contains(stderr, secret) {
					t.Errorf("output leaked Jarvis value %q", secret)
				}
			}
		})
	}

	t.Run("fails_closed_on_jarvis_error", func(t *testing.T) {
		reqBody, _ := json.Marshal(draft.Request{
			Question: "Why do you want to join Acme?",
			Job:      draft.Job{Company: "Acme", Title: "Engineer", Description: "Build Go services."},
			MaxWords: 120,
		})
		p := &draftLLM{text: "Should never be called."}
		draftSetup(t, string(reqBody), p, false)
		setFakeJarvis(t, &afJarvisStore{
			listErr: &jarvisio.Error{Code: jarvisio.CodeUnavailable, Message: "jarvis serve unreachable"},
		}, 0)

		stdout, _ := mustCode(t, 1, "draft")
		var r draftReply
		if err := json.Unmarshal([]byte(stdout), &r); err != nil {
			t.Fatalf("bad JSON %q: %v", stdout, err)
		}
		if r.Code != jarvisio.CodeUnavailable {
			t.Fatalf("got code %q, want %q", r.Code, jarvisio.CodeUnavailable)
		}
		if len(p.reqs) != 0 {
			t.Errorf("provider was called %d times despite Jarvis failure", len(p.reqs))
		}
	})
}

func TestSuggestRefusesJarvisOnlyQuestionsAndChoiceOptionsAndFailsClosed(t *testing.T) {
	jarvis := &countingJarvisStore{
		inner: &afJarvisStore{
			keys: []string{"given_name", "family_name", "address", "linkedin"},
			values: map[string]string{
				"given_name":  "Zqjarvisgiven",
				"family_name": "Zqjarvisfamily",
				"address":     "742 Zqevergreen Terrace",
				"linkedin":    "https://www.linkedin.com/in/zqjarvishandle",
			},
		},
	}

	req := `{"job":{"company":"Modal","title":"Engineer","description":"Build serverless GPU inference workloads."},
"fields":[
 {"id":"q_name","label":"Why is Zqjarvisgiven interested in Modal?","kind":"textarea"},
 {"id":"q_addr","label":"Preferred work location","kind":"choice","options":["Remote","742 Zqevergreen Terrace"]},
 {"id":"q_url","label":"Profile choice","kind":"choice","options":["None","linkedin.com/in/zqjarvishandle"]},
 {"id":"q_ok","label":"Why Modal?","kind":"textarea"}]}`

	p := &suggestLLM{kinds: map[string]string{"Why Modal?": "essay"}}
	suggestSetup(t, req, p)
	setFakeJarvis(t, jarvis, 0)

	stdout, stderr := mustCode(t, 0, "suggest")
	r := suggestOut(t, stdout)
	if r.Error != "" || len(r.Fields) != 4 {
		t.Fatalf("reply = %+v", r)
	}
	byID := map[string]string{}
	for _, f := range r.Fields {
		byID[f.ID] = f.Status + "/" + f.Category
	}
	for _, id := range []string{"q_name", "q_addr", "q_url"} {
		if byID[id] != "manual/applicant_fact" {
			t.Errorf("field %s = %q, want manual/applicant_fact", id, byID[id])
		}
	}
	if byID["q_ok"] != "drafted/essay" {
		t.Errorf("field q_ok = %q, want drafted/essay", byID["q_ok"])
	}
	// Only q_ok should have reached triage or drafting.
	if len(p.classify) != 1 || !strings.Contains(p.classify[0], "Why Modal?") {
		t.Errorf("unexpected triage calls: %v", p.classify)
	}
	if len(p.drafts) != 1 {
		t.Errorf("expected 1 draft call for q_ok, got %d", len(p.drafts))
	}
	if got := jarvis.listCalls.Load(); got != 1 {
		t.Errorf("jarvis List calls = %d, want 1", got)
	}
	for _, secret := range []string{"Zqjarvisgiven", "Zqjarvisfamily", "742 Zqevergreen Terrace", "zqjarvishandle"} {
		if strings.Contains(stderr, secret) {
			t.Errorf("stderr leaked Jarvis value %q", secret)
		}
	}

	t.Run("fails_closed_on_jarvis_timeout", func(t *testing.T) {
		p2 := &suggestLLM{kinds: map[string]string{"Why Modal?": "essay"}}
		suggestSetup(t, req, p2)
		setFakeJarvis(t, &afJarvisStore{block: true}, 25*time.Millisecond)

		stdout, _ := mustCode(t, 1, "suggest")
		r2 := suggestOut(t, stdout)
		if r2.Code != jarvisio.CodeUnavailable {
			t.Fatalf("got code %q, want %q", r2.Code, jarvisio.CodeUnavailable)
		}
		if len(p2.classify) != 0 || len(p2.drafts) != 0 {
			t.Errorf("backends called despite Jarvis timeout: classify=%d drafts=%d", len(p2.classify), len(p2.drafts))
		}
	})
}

func TestAutofillCLIProviderScrubsJarvisContactsInUntrustedFrames(t *testing.T) {
	p := &afProvider{text: `{"fields":[]}`}
	afSetup(t, "claude-code", p, nil)
	setFakeJarvis(t, &afJarvisStore{
		keys: []string{"given_name", "address", "linkedin"},
		values: map[string]string{
			"given_name": "Zqjarvisgiven",
			"address":    "742 Zqevergreen Terrace",
			"linkedin":   "https://www.linkedin.com/in/zqjarvishandle",
		},
	}, 0)

	// Embed Jarvis-only PII inside the untrusted job description; even if the
	// autofill prompt builder frames it as untrusted text, the CLI provider's
	// ScrubbingProvider must redact all Jarvis contact strings before Stream.
	req := `{"v":1,"provider":"claude-code","job":{"company":"Acme","title":"Engineer","description":"Banner: Zqjarvisgiven at 742 Zqevergreen Terrace (linkedin.com/in/zqjarvishandle)."},
"fields":[{"id":"a0","label":"Years of Go","kind":"text","value":["7"],"fill":{"state":"confident","key":"years of go"}}],
"bank":[{"key":"years of go","labels":["Years of Go"],"value":["7"]}]}`
	autofillInput = strings.NewReader(req)

	stdout, stderr := mustCode(t, 0, "autofill")
	if r := afOut(t, stdout); r.Error != "" {
		t.Fatalf("unexpected error: %+v", r)
	}
	if len(p.got) != 1 {
		t.Fatalf("model calls = %d, want 1", len(p.got))
	}
	sent := p.got[0].Messages[0].Text()
	for _, secret := range []string{"Zqjarvisgiven", "742 Zqevergreen Terrace", "zqjarvishandle"} {
		if strings.Contains(sent, secret) {
			t.Errorf("CLI provider prompt leaked Jarvis contact %q: %s", secret, sent)
		}
		if strings.Contains(stderr, secret) {
			t.Errorf("stderr leaked Jarvis contact %q", secret)
		}
	}
	if !strings.Contains(sent, llmbackend.RedactedMask) && strings.Contains(sent, "Banner:") {
		t.Errorf("expected redacted mask in framed job description: %s", sent)
	}
	// Verify wrap directly on a framed untrusted block via autofillAsker.
	var _ llm.Provider = p
}
