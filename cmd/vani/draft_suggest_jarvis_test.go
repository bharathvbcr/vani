package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/bharathvbcr/Vani/internal/contacts"
	"github.com/bharathvbcr/Vani/internal/draft"
	"github.com/bharathvbcr/Vani/internal/jarvisio"
	"github.com/bharathvbcr/Vani/internal/track"
)

func removeIdentifyingWords(t *testing.T) {
	t.Helper()
	p := filepath.Join(os.Getenv("VANI_STATE_DIR"), "track", track.WordsFile)
	if err := os.Remove(p); err != nil && !os.IsNotExist(err) {
		t.Fatalf("remove %s: %v", p, err)
	}
}

func withFakeJarvisStore(t *testing.T, store contacts.Store, timeout time.Duration) {
	t.Helper()
	oldStore, oldTimeout := jarvisContactsStore, jarvisContactsTimeout
	jarvisContactsStore = func() (contacts.Store, bool) { return store, true }
	if timeout > 0 {
		jarvisContactsTimeout = timeout
	}
	t.Cleanup(func() {
		jarvisContactsStore = oldStore
		jarvisContactsTimeout = oldTimeout
	})
}

func jarvisSentinelStore() *afJarvisStore {
	return &afJarvisStore{
		keys: []string{"given_name", "family_name", "github", "phone"},
		values: map[string]string{
			"given_name":  "Zqjarvisgiven",
			"family_name": "Zqjarvisfamily",
			"github":      "zqjarvishandle",
			// "phone" is intentionally absent -> jarvisio.NotStored, must be skipped cleanly.
		},
	}
}

func TestDraftJarvisContainmentWithoutWordsFile(t *testing.T) {
	t.Run("refuses question containing Jarvis name or handle", func(t *testing.T) {
		for _, q := range []string{
			"Welcome back Zqjarvisgiven, why do you want to work here?",
			"Tell us about your project zqjarvishandle.",
		} {
			p := &draftLLM{text: "should not be called"}
			req := `{"question":"` + q + `","job":{"company":"Modal","title":"Engineer","description":"Build serverless GPU inference systems."},"max_words":120}`
			draftSetup(t, req, p, false)
			removeIdentifyingWords(t)
			withFakeJarvisStore(t, jarvisSentinelStore(), 0)

			stdout, stderr := mustCode(t, 1, "draft")
			r := draftOut(t, stdout)
			if r.Code != draft.CodeNotDrafted {
				t.Fatalf("question %q: code = %q, want %q (reply=%+v)", q, r.Code, draft.CodeNotDrafted, r)
			}
			if len(p.reqs) != 0 {
				t.Fatalf("question %q: model called %d times, want 0", q, len(p.reqs))
			}
			for _, secret := range []string{"Zqjarvisgiven", "Zqjarvisfamily", "zqjarvishandle"} {
				if strings.Contains(strings.ToLower(stdout), strings.ToLower(secret)) || strings.Contains(strings.ToLower(stderr), strings.ToLower(secret)) {
					t.Errorf("leaked Jarvis value %q in stdout/stderr", secret)
				}
			}
		}
	})

	t.Run("scrubs Jarvis values from job posting without identifying-words.txt", func(t *testing.T) {
		p := &draftLLM{text: "I want to build serverless GPU inference systems."}
		req := `{"question":"Why do you want to work here?","job":{"company":"Modal for Zqjarvisgiven","title":"Engineer (zqjarvishandle)","description":"Build serverless GPU inference systems.\nPrepared for Zqjarvisfamily.\nContact zqjarvishandle for onboarding.\nLow latency matters."},"max_words":120}`
		draftSetup(t, req, p, false)
		removeIdentifyingWords(t)
		withFakeJarvisStore(t, jarvisSentinelStore(), 0)

		stdout, stderr := mustCode(t, 0, "draft")
		r := draftOut(t, stdout)
		if r.Error != "" {
			t.Fatalf("unexpected error: %+v", r)
		}
		if len(p.reqs) != 1 {
			t.Fatalf("model calls = %d, want 1", len(p.reqs))
		}
		prompt := p.reqs[0].Messages[0].Text()
		for _, secret := range []string{"Zqjarvisgiven", "Zqjarvisfamily", "zqjarvishandle"} {
			if strings.Contains(strings.ToLower(prompt), strings.ToLower(secret)) {
				t.Errorf("prompt leaked Jarvis value %q", secret)
			}
			if strings.Contains(strings.ToLower(stderr), strings.ToLower(secret)) {
				t.Errorf("stderr leaked Jarvis value %q", secret)
			}
		}
		if !strings.Contains(prompt, "Build serverless GPU inference systems.") || !strings.Contains(prompt, "Low latency matters.") {
			t.Errorf("prompt lost clean description lines: %s", prompt)
		}
	})

	t.Run("merges identifying-words.txt with Jarvis contacts", func(t *testing.T) {
		p := &draftLLM{text: "I want to build serverless GPU inference systems at Modal."}
		req := `{"question":"Why do you want to work here?","job":{"company":"Modal","title":"Engineer","description":"Build serverless GPU inference systems.\nLine with ` + kbTestOwnWord + `.\nLine with Zqjarvisfamily.\nClean line."},"max_words":120}`
		draftSetup(t, req, p, false)
		withFakeJarvisStore(t, jarvisSentinelStore(), 0)

		stdout, _ := mustCode(t, 0, "draft")
		if r := draftOut(t, stdout); r.Error != "" {
			t.Fatalf("unexpected error: %+v", r)
		}
		prompt := p.reqs[0].Messages[0].Text()
		for _, secret := range []string{kbTestOwnWord, "Zqjarvisfamily"} {
			if strings.Contains(strings.ToLower(prompt), strings.ToLower(secret)) {
				t.Errorf("prompt leaked %q", secret)
			}
		}
		if !strings.Contains(prompt, "Clean line.") {
			t.Errorf("prompt lost clean line: %s", prompt)
		}
	})
}

func TestDraftJarvisFailsClosedOnErrorsAndTimeout(t *testing.T) {
	cases := []struct {
		name    string
		store   *afJarvisStore
		timeout time.Duration
	}{
		{
			name:  "list_error",
			store: &afJarvisStore{listErr: &jarvisio.Error{Code: jarvisio.CodeJarvis, Message: "inputs read failed"}},
		},
		{
			name: "get_non_missing_error",
			store: &afJarvisStore{
				keys:   []string{"given_name"},
				getErr: map[string]error{"given_name": &jarvisio.Error{Code: jarvisio.CodeUnavailable, Message: "jarvis serve did not answer"}},
			},
		},
		{
			name:    "timeout",
			store:   &afJarvisStore{block: true},
			timeout: 30 * time.Millisecond,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			p := &draftLLM{text: "should not be called"}
			draftSetup(t, goodDraftReq, p, false)
			removeIdentifyingWords(t)
			withFakeJarvisStore(t, tc.store, tc.timeout)

			stdout, _ := mustCode(t, 1, "draft")
			r := draftOut(t, stdout)
			if r.Code != jarvisio.CodeUnavailable || r.Error == "" {
				t.Fatalf("got reply %+v, want code %q", r, jarvisio.CodeUnavailable)
			}
			if len(p.reqs) != 0 {
				t.Errorf("model was called %d times despite Jarvis failure", len(p.reqs))
			}
		})
	}
}

func TestSuggestJarvisContainmentWithoutWordsFile(t *testing.T) {
	req := `{"job":{"company":"Modal for Zqjarvisgiven","title":"Engineer (zqjarvishandle)","description":"Build serverless GPU inference systems.\nPrepared for Zqjarvisfamily.\nLow latency matters."},
"fields":[
 {"id":"q1","label":"Why Modal?","kind":"textarea"},
 {"id":"q2","label":"Welcome Zqjarvisgiven, confirm your role?","kind":"textarea"},
 {"id":"q3","label":"Pick handle","kind":"choice","options":["zqjarvishandle","other"]}
]}`
	p := &suggestLLM{kinds: map[string]string{"Why Modal?": "essay"}}
	suggestSetup(t, req, p)
	removeIdentifyingWords(t)
	withFakeJarvisStore(t, jarvisSentinelStore(), 0)

	stdout, stderr := mustCode(t, 0, "suggest")
	r := suggestOut(t, stdout)
	if r.Error != "" || len(r.Fields) != 3 {
		t.Fatalf("reply = %+v", r)
	}
	if r.Fields[0].Status != "drafted" {
		t.Errorf("q1 = %+v, want drafted", r.Fields[0])
	}
	for _, idx := range []int{1, 2} {
		if r.Fields[idx].Status != "manual" {
			t.Errorf("q%d = %+v, want manual", idx+1, r.Fields[idx])
		}
	}
	if len(p.classify) != 1 || len(p.drafts) != 1 {
		t.Fatalf("classify=%d drafts=%d, want 1 and 1", len(p.classify), len(p.drafts))
	}
	for _, msg := range append(append([]string{}, p.classify...), p.drafts...) {
		for _, secret := range []string{"Zqjarvisgiven", "Zqjarvisfamily", "zqjarvishandle"} {
			if strings.Contains(strings.ToLower(msg), strings.ToLower(secret)) {
				t.Errorf("model prompt leaked Jarvis value %q: %s", secret, msg)
			}
		}
	}
	for _, secret := range []string{"Zqjarvisgiven", "Zqjarvisfamily", "zqjarvishandle"} {
		if strings.Contains(strings.ToLower(stderr), strings.ToLower(secret)) {
			t.Errorf("stderr leaked Jarvis value %q", secret)
		}
	}
}

func TestSuggestJarvisFailsClosedOnErrorsAndTimeout(t *testing.T) {
	cases := []struct {
		name    string
		store   *afJarvisStore
		timeout time.Duration
	}{
		{
			name:  "list_error",
			store: &afJarvisStore{listErr: &jarvisio.Error{Code: jarvisio.CodeJarvis, Message: "inputs read failed"}},
		},
		{
			name: "get_non_missing_error",
			store: &afJarvisStore{
				keys:   []string{"given_name"},
				getErr: map[string]error{"given_name": &jarvisio.Error{Code: jarvisio.CodeUnavailable, Message: "jarvis serve did not answer"}},
			},
		},
		{
			name:    "timeout",
			store:   &afJarvisStore{block: true},
			timeout: 30 * time.Millisecond,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			p := &suggestLLM{kinds: map[string]string{"Why Modal?": "essay"}}
			suggestSetup(t, goodSuggestReq, p)
			removeIdentifyingWords(t)
			withFakeJarvisStore(t, tc.store, tc.timeout)

			stdout, _ := mustCode(t, 1, "suggest")
			r := suggestOut(t, stdout)
			if r.Code != jarvisio.CodeUnavailable || r.Error == "" {
				t.Fatalf("got reply %+v, want code %q", r, jarvisio.CodeUnavailable)
			}
			if len(p.classify) != 0 || len(p.drafts) != 0 {
				t.Errorf("model was called (classify=%d drafts=%d) despite Jarvis failure", len(p.classify), len(p.drafts))
			}
		})
	}
}
