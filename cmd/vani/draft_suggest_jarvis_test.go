package main

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/bharathvbcr/Manvi/manvi/llm"
	"github.com/bharathvbcr/Vani/internal/config"
	"github.com/bharathvbcr/Vani/internal/contacts"
	"github.com/bharathvbcr/Vani/internal/jarvisio"
)

func clearTargetSummaryAndWords(t *testing.T) {
	t.Helper()
	cfgPath := os.Getenv("VANI_CONFIG")
	cfg, err := config.Load(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	cfg.TargetSummary = ""
	if err := config.Save(cfgPath, cfg); err != nil {
		t.Fatal(err)
	}
	_ = os.Remove(testWordsPath(t))
}

func TestDraftAndSuggestJarvisContainmentWithoutIdentifyingWordsFile(t *testing.T) {
	// Ensure identifying-words.txt does NOT exist so scrubbing can only come from Jarvis contacts.
	p := &draftLLM{text: "I want to build distributed inference systems at Modal."}
	draftSetup(t, `{"question":"Why Modal?","job":{"company":"Modal for Zqjarvisgiven","title":"Engineer (zqjarvishandle)","description":"Build distributed inference systems.\nSigned in as Zqjarvisgiven Zqjarvisfamily.\nLocation: Zqportland, Zqcanada.\nGitHub: zqjarvishandle.\nEmail: zqjarvis@example.invalid.\nDocs: https://modal.example/blog."}}`, p, false)
	clearTargetSummaryAndWords(t)

	oldStore := autofillJarvisStore
	autofillJarvisStore = func() (contacts.Store, bool) {
		return &afJarvisStore{
			keys: []string{"given_name", "family_name", "email", "phone", "github", "city", "country"},
			values: map[string]string{
				"given_name":  "Zqjarvisgiven",
				"family_name": "Zqjarvisfamily",
				"email":       "zqjarvis@example.invalid",
				"github":      "zqjarvishandle",
				"city":        "Zqportland",
				"country":     "Zqcanada",
				// "phone" is intentionally missing -> jarvisio.NotStored, must be skipped cleanly.
			},
		}, true
	}
	t.Cleanup(func() { autofillJarvisStore = oldStore })

	// 1. vani draft scrubs Jarvis contact values (including city and country) from job posting while keeping company URLs.
	stdout, stderr := mustCode(t, 0, "draft")
	if !strings.Contains(stdout, "distributed inference") {
		t.Fatalf("draft stdout = %q", stdout)
	}
	if len(p.reqs) != 1 {
		t.Fatalf("got %d draft calls, want 1", len(p.reqs))
	}
	sent := p.reqs[0].Messages[0].Text()
	for _, leak := range []string{"Zqjarvisgiven", "Zqjarvisfamily", "zqjarvishandle", "zqjarvis@example.invalid", "Zqportland", "Zqcanada"} {
		if strings.Contains(sent, leak) {
			t.Errorf("vani draft prompt leaked Jarvis value %q:\n%s", leak, sent)
		}
		if strings.Contains(stderr, leak) {
			t.Errorf("vani draft stderr leaked Jarvis value %q:\n%s", leak, stderr)
		}
	}
	if !strings.Contains(sent, "https://modal.example/blog") {
		t.Errorf("vani draft stripped ordinary company URL:\n%s", sent)
	}

	// 2. vani draft refuses a question containing a Jarvis-only name, handle, city, or country with 0 LLM calls.
	for _, q := range []string{
		"Why Modal, Zqjarvisgiven?",
		"Will you relocate from Zqportland?",
		"Are you authorized in Zqcanada?",
	} {
		p2 := &draftLLM{text: "should not be called"}
		draftInput = strings.NewReader(`{"question":"` + q + `","job":{"company":"Modal","title":"Engineer","description":"Build distributed inference systems."}}`)
		draftProvider = func(_ context.Context, _ *wired) (llm.Provider, error) { return p2, nil }
		stdout, _ = mustCode(t, 1, "draft")
		if !strings.Contains(stdout, `"not_drafted"`) || len(p2.reqs) != 0 {
			t.Fatalf("identifying draft question %q: stdout=%q reqs=%d", q, stdout, len(p2.reqs))
		}
	}

	// 3. vani suggest pins questions and choice options containing Jarvis-only values (including city and country) as manual
	//    without calling the decision model or drafter, and scrubs posting lines.
	sp := &suggestLLM{kinds: map[string]string{"Why Modal?": "essay", "Years of Go": "applicant_fact"}}
	suggestReq := `{"job":{"company":"Modal for Zqjarvisgiven","title":"Engineer (zqjarvishandle)","description":"Build distributed inference systems.\nApplicant: Zqjarvisfamily\nBased in Zqportland, Zqcanada.\nDocs: https://modal.example/docs"},
"fields":[
 {"id":"q1","label":"Why Modal?","kind":"textarea"},
 {"id":"q2","label":"Why Modal, Zqjarvisgiven?","kind":"textarea"},
 {"id":"q3","label":"Select profile","kind":"choice","options":["Primary (zqjarvishandle)","Other"]},
 {"id":"q4","label":"Can you commute from Zqportland?","kind":"textarea"},
 {"id":"q5","label":"Preferred country","kind":"choice","options":["Zqcanada","Other"]},
 {"id":"q6","label":"Have you shipped Go services?","kind":"choice","options":["Yes","No"]}]}`
	suggestInput = strings.NewReader(suggestReq)
	draftProvider = func(_ context.Context, _ *wired) (llm.Provider, error) { return sp, nil }
	stdout, stderr = mustCode(t, 0, "suggest")
	r := suggestOut(t, stdout)
	if r.Error != "" || len(r.Fields) != 6 {
		t.Fatalf("suggest reply = %+v", r)
	}
	for _, idx := range []int{1, 2, 3, 4} {
		if r.Fields[idx].Status != "manual" {
			t.Errorf("Jarvis-identifying field %d not manual: %+v", idx, r.Fields[idx])
		}
	}
	allSuggest := strings.Join(append(append([]string{}, sp.classify...), sp.drafts...), "\n")
	for _, leak := range []string{"Zqjarvisgiven", "Zqjarvisfamily", "zqjarvishandle", "zqjarvis@example.invalid", "Zqportland", "Zqcanada"} {
		if strings.Contains(allSuggest, leak) {
			t.Errorf("vani suggest leaked Jarvis value %q:\n%s", leak, allSuggest)
		}
		if strings.Contains(stderr, leak) {
			t.Errorf("vani suggest stderr leaked Jarvis value %q:\n%s", leak, stderr)
		}
	}
	if !strings.Contains(allSuggest, "https://modal.example/docs") {
		t.Errorf("vani suggest stripped ordinary company URL:\n%s", allSuggest)
	}
}

func TestDraftAndSuggestFailClosedWhenJarvisUnavailable(t *testing.T) {
	cases := []struct {
		name    string
		store   *afJarvisStore
		timeout time.Duration
	}{
		{
			name:  "list error",
			store: &afJarvisStore{listErr: &jarvisio.Error{Code: jarvisio.CodeJarvis, Message: "inputs read failed: bank executable is missing"}},
		},
		{
			name: "get error",
			store: &afJarvisStore{
				keys:   []string{"given_name"},
				getErr: map[string]error{"given_name": &jarvisio.Error{Code: jarvisio.CodeUnavailable, Message: "jarvis serve did not answer"}},
			},
		},
		{
			name:    "timeout",
			store:   &afJarvisStore{block: true},
			timeout: 50 * time.Millisecond,
		},
	}

	for _, tc := range cases {
		t.Run("draft/"+tc.name, func(t *testing.T) {
			p := &draftLLM{text: "should never run"}
			draftSetup(t, goodDraftReq, p, false)
			clearTargetSummaryAndWords(t)
			oldStore, oldTimeout := autofillJarvisStore, autofillJarvisTimeout
			autofillJarvisStore = func() (contacts.Store, bool) { return tc.store, true }
			if tc.timeout > 0 {
				autofillJarvisTimeout = tc.timeout
			}
			t.Cleanup(func() {
				autofillJarvisStore = oldStore
				autofillJarvisTimeout = oldTimeout
			})

			stdout, _ := mustCode(t, 1, "draft")
			r := draftOut(t, stdout)
			if r.Code != jarvisio.CodeUnavailable || r.Error == "" {
				t.Fatalf("draft reply = %+v, want code %q", r, jarvisio.CodeUnavailable)
			}
			if len(p.reqs) != 0 {
				t.Fatalf("draft called LLM %d times despite Jarvis failure", len(p.reqs))
			}
		})

		t.Run("suggest/"+tc.name, func(t *testing.T) {
			sp := &suggestLLM{kinds: map[string]string{"Why Modal?": "essay"}}
			suggestSetup(t, `{"job":{"company":"Modal","title":"Engineer","description":"Build distributed inference systems."},"fields":[{"id":"q1","label":"Why Modal?","kind":"textarea"}]}`, sp)
			clearTargetSummaryAndWords(t)
			oldStore, oldTimeout := autofillJarvisStore, autofillJarvisTimeout
			autofillJarvisStore = func() (contacts.Store, bool) { return tc.store, true }
			if tc.timeout > 0 {
				autofillJarvisTimeout = tc.timeout
			}
			t.Cleanup(func() {
				autofillJarvisStore = oldStore
				autofillJarvisTimeout = oldTimeout
			})

			stdout, _ := mustCode(t, 1, "suggest")
			r := suggestOut(t, stdout)
			if r.Code != jarvisio.CodeUnavailable || r.Error == "" {
				t.Fatalf("suggest reply = %+v, want code %q", r, jarvisio.CodeUnavailable)
			}
			if len(sp.classify) != 0 || len(sp.drafts) != 0 {
				t.Fatalf("suggest called LLM (%d classify, %d draft) despite Jarvis failure", len(sp.classify), len(sp.drafts))
			}
		})
	}
}

func TestDraftAndSuggestWorkWithoutJarvisOrIdentifyingWords(t *testing.T) {
	t.Setenv("VANI_JARVIS_BINARY", "")
	t.Setenv("VANI_JARVIS_ROOT", "")
	t.Setenv("VANI_JARVIS_BANK", "")

	p := &draftLLM{text: "I want to cut latency at Modal."}
	draftSetup(t, goodDraftReq, p, false)
	clearTargetSummaryAndWords(t)
	stdout, _ := mustCode(t, 0, "draft")
	if !strings.Contains(stdout, "cut latency") {
		t.Fatalf("draft stdout = %q", stdout)
	}

	sp := &suggestLLM{kinds: map[string]string{"Why Modal?": "essay"}}
	suggestSetup(t, `{"job":{"company":"Modal","title":"Engineer","description":"Build the fastest serverless GPU platform for distributed inference workloads."},"fields":[{"id":"q1","label":"Why Modal?","kind":"textarea"}]}`, sp)
	clearTargetSummaryAndWords(t)
	stdout, _ = mustCode(t, 0, "suggest")
	r := suggestOut(t, stdout)
	if r.Error != "" || len(r.Fields) != 1 || r.Fields[0].Status != "drafted" {
		t.Fatalf("suggest reply = %+v", r)
	}
}
