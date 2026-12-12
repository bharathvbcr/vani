package main

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/bharathvbcr/Manvi/manvi/llm"
	"github.com/bharathvbcr/Vani/internal/contacts"
	"github.com/bharathvbcr/Vani/internal/decide/llmbackend"
	"github.com/bharathvbcr/Vani/internal/draft"
	"github.com/bharathvbcr/Vani/internal/jarvisio"
	"github.com/bharathvbcr/Vani/internal/suggest"
)

func setFakeJarvisStore(t *testing.T, store contacts.Store, configured bool) {
	t.Helper()
	old := autofillJarvisStore
	autofillJarvisStore = func() (contacts.Store, bool) { return store, configured }
	t.Cleanup(func() { autofillJarvisStore = old })
}

func TestProviderJarvisScrubsOutboundAndFailsClosed(t *testing.T) {
	ctx := context.Background()

	t.Run("redacts_jarvis_only_contacts_and_skips_missing_key", func(t *testing.T) {
		url, bodies := sseMessages(t, "ok")
		w := anthropicWired(t)
		t.Setenv("ANTHROPIC_BASE_URL", url)
		t.Setenv("ANTHROPIC_WORKSPACE_ID", "")
		setFakeJarvisStore(t, &afJarvisStore{
			keys: []string{"given_name", "family_name", "github", "phone"},
			values: map[string]string{
				"given_name":  "Zqjarvisgiven",
				"family_name": "Zqjarvisfamily",
				"github":      "zqjarvishandle",
			},
		}, true)

		p, err := w.provider(ctx)
		if err != nil {
			t.Fatalf("w.provider: %v", err)
		}
		req := llm.Request{
			Model:     "claude-opus-5-5",
			MaxTokens: 64,
			System:    "Trusted system prompt.",
			Messages: []llm.Message{{
				Role: llm.RoleUser,
				Content: []llm.ContentBlock{llm.TextBlock{
					Text: "Trusted.\n" + llmbackend.BeginMarker + "\nLeaked Zqjarvisgiven Zqjarvisfamily (zqjarvishandle).\n" + llmbackend.EndMarker,
				}},
			}},
		}
		llmbackend.Shape(p, &req)
		if _, err := llmbackend.Turn(ctx, p, req); err != nil {
			t.Fatalf("Turn: %v", err)
		}
		if len(*bodies) != 1 {
			t.Fatalf("got %d requests, want 1", len(*bodies))
		}
		body := (*bodies)[0]
		for _, forbidden := range []string{"Zqjarvisgiven", "Zqjarvisfamily", "zqjarvishandle"} {
			if strings.Contains(strings.ToLower(body), strings.ToLower(forbidden)) {
				t.Errorf("outbound HTTP body leaked Jarvis contact %q: %s", forbidden, body)
			}
		}
	})

	t.Run("fails_closed_on_jarvis_error_and_timeout", func(t *testing.T) {
		for _, tc := range []struct {
			name    string
			store   *afJarvisStore
			timeout time.Duration
		}{
			{
				name:  "list_error",
				store: &afJarvisStore{listErr: &jarvisio.Error{Code: jarvisio.CodeJarvis, Message: "jarvis bank failed"}},
			},
			{
				name:    "timeout",
				store:   &afJarvisStore{block: true},
				timeout: 25 * time.Millisecond,
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				url, bodies := sseMessages(t, "ok")
				w := anthropicWired(t)
				t.Setenv("ANTHROPIC_BASE_URL", url)
				t.Setenv("ANTHROPIC_WORKSPACE_ID", "")
				setFakeJarvisStore(t, tc.store, true)
				if tc.timeout > 0 {
					oldTimeout := autofillJarvisTimeout
					autofillJarvisTimeout = tc.timeout
					t.Cleanup(func() { autofillJarvisTimeout = oldTimeout })
				}
				_, err := w.provider(ctx)
				if err == nil || !errors.Is(err, errJarvisUnavailable) {
					t.Fatalf("w.provider err = %v, want errJarvisUnavailable", err)
				}
				if len(*bodies) != 0 {
					t.Errorf("outbound provider was called despite Jarvis failure")
				}
			})
		}
	})

	t.Run("absent_jarvis_succeeds_with_bank_only", func(t *testing.T) {
		url, _ := sseMessages(t, "ok")
		w := anthropicWired(t)
		t.Setenv("ANTHROPIC_BASE_URL", url)
		t.Setenv("ANTHROPIC_WORKSPACE_ID", "")
		t.Setenv("VANI_JARVIS_BINARY", "")
		t.Setenv("VANI_JARVIS_ROOT", "")
		t.Setenv("VANI_JARVIS_BANK", "")
		if _, err := w.provider(ctx); err != nil {
			t.Fatalf("w.provider without Jarvis failed: %v", err)
		}
	})
}

func TestResumeConfigJarvisPopulatesExtraOwnerStringsAndFailsClosed(t *testing.T) {
	t.Run("populates_extra_owner_strings", func(t *testing.T) {
		resumeSetup(t, "", &fakeResumeRKB{pages: 2, pdf: testPDF}, nil)
		setFakeJarvisStore(t, &afJarvisStore{
			keys: []string{"given_name", "github"},
			values: map[string]string{
				"given_name": "Zqjarvisgiven",
				"github":     "zqjarvishandle",
			},
		}, true)
		e := &env{configPath: os.Getenv("VANI_CONFIG"), stateDir: os.Getenv("VANI_STATE_DIR"), stdout: io.Discard, stderr: io.Discard}
		w, err := e.resumeConfig(context.Background(), false)
		if err != nil {
			t.Fatalf("resumeConfig: %v", err)
		}
		for _, want := range []string{"Zqjarvisgiven", "zqjarvishandle"} {
			if !slices.Contains(w.RC.ExtraOwnerStrings, want) {
				t.Errorf("ExtraOwnerStrings = %v, missing %q", w.RC.ExtraOwnerStrings, want)
			}
		}
	})

	t.Run("fails_closed_with_jarvis_unavailable_code", func(t *testing.T) {
		resumeSetup(t, "", &fakeResumeRKB{pages: 2, pdf: testPDF}, nil)
		setFakeJarvisStore(t, &afJarvisStore{
			listErr: &jarvisio.Error{Code: jarvisio.CodeUnavailable, Message: "jarvis serve unreachable"},
		}, true)
		e := &env{configPath: os.Getenv("VANI_CONFIG"), stateDir: os.Getenv("VANI_STATE_DIR"), stdout: io.Discard, stderr: io.Discard}
		_, err := e.resumeConfig(context.Background(), false)
		var ce *codedError
		if err == nil || !errors.As(err, &ce) || ce.code != jarvisio.CodeUnavailable {
			t.Fatalf("err = %v, want codedError %q", err, jarvisio.CodeUnavailable)
		}
	})

	t.Run("absent_jarvis_succeeds", func(t *testing.T) {
		resumeSetup(t, "", &fakeResumeRKB{pages: 2, pdf: testPDF}, nil)
		t.Setenv("VANI_JARVIS_BINARY", "")
		t.Setenv("VANI_JARVIS_ROOT", "")
		t.Setenv("VANI_JARVIS_BANK", "")
		e := &env{configPath: os.Getenv("VANI_CONFIG"), stateDir: os.Getenv("VANI_STATE_DIR"), stdout: io.Discard, stderr: io.Discard}
		w, err := e.resumeConfig(context.Background(), false)
		if err != nil {
			t.Fatalf("resumeConfig without Jarvis: %v", err)
		}
		if len(w.RC.ExtraOwnerStrings) != 0 {
			t.Errorf("ExtraOwnerStrings = %v, want empty", w.RC.ExtraOwnerStrings)
		}
	})
}

func TestDraftJarvisBlocksIdentifyingAndFailsClosed(t *testing.T) {
	t.Run("blocks_jarvis_only_identifying_question", func(t *testing.T) {
		p := &draftLLM{text: "Should never be drafted."}
		req := `{"question":"Why do you want to join Modal, Zqjarvisgiven?","job":{"company":"Modal","title":"Engineer","description":"Build serverless GPU inference."}}`
		draftSetup(t, req, p, false)
		setFakeJarvisStore(t, &afJarvisStore{
			keys:   []string{"given_name"},
			values: map[string]string{"given_name": "Zqjarvisgiven"},
		}, true)

		stdout, stderr := mustCode(t, 1, "draft")
		var r draftReply
		if err := json.Unmarshal([]byte(stdout), &r); err != nil {
			t.Fatalf("unmarshal %q: %v", stdout, err)
		}
		if r.Code != draft.CodeNotDrafted {
			t.Fatalf("reply = %+v, want code %q", r, draft.CodeNotDrafted)
		}
		if len(p.reqs) != 0 {
			t.Errorf("model called %d times for Jarvis-identifying question", len(p.reqs))
		}
		if strings.Contains(stdout, "Zqjarvisgiven") || strings.Contains(stderr, "Zqjarvisgiven") {
			t.Errorf("Jarvis contact value leaked in output/stderr")
		}
	})

	t.Run("fails_closed_when_jarvis_unavailable", func(t *testing.T) {
		p := &draftLLM{text: "Should never be drafted."}
		req := `{"question":"Why Modal?","job":{"company":"Modal","title":"Engineer","description":"Build serverless GPU inference."}}`
		draftSetup(t, req, p, false)
		setFakeJarvisStore(t, &afJarvisStore{
			listErr: &jarvisio.Error{Code: jarvisio.CodeUnavailable, Message: "jarvis down"},
		}, true)

		stdout, _ := mustCode(t, 1, "draft")
		var r draftReply
		if err := json.Unmarshal([]byte(stdout), &r); err != nil {
			t.Fatalf("unmarshal %q: %v", stdout, err)
		}
		if r.Code != jarvisio.CodeUnavailable {
			t.Fatalf("reply = %+v, want code %q", r, jarvisio.CodeUnavailable)
		}
		if len(p.reqs) != 0 {
			t.Errorf("model called %d times despite Jarvis error", len(p.reqs))
		}
	})
}

func TestSuggestJarvisBlocksIdentifyingAndFailsClosed(t *testing.T) {
	t.Run("skips_jarvis_only_identifying_field_and_option", func(t *testing.T) {
		p := &suggestLLM{kinds: map[string]string{"Why Modal?": "essay"}}
		req := `{"job":{"company":"Modal","title":"Engineer","description":"Build serverless GPU inference."},
"fields":[
  {"id":"q1","label":"Why Modal?","kind":"textarea"},
  {"id":"q2","label":"Welcome Zqjarvisgiven, tell us more","kind":"textarea"},
  {"id":"q3","label":"Referral source","kind":"choice","options":["Careers page","zqjarvishandle"]}
]}`
		suggestSetup(t, req, p)
		setFakeJarvisStore(t, &afJarvisStore{
			keys: []string{"given_name", "github"},
			values: map[string]string{
				"given_name": "Zqjarvisgiven",
				"github":     "zqjarvishandle",
			},
		}, true)

		stdout, stderr := mustCode(t, 0, "suggest")
		r := suggestOut(t, stdout)
		if r.Error != "" || len(r.Fields) != 3 {
			t.Fatalf("reply = %+v", r)
		}
		byID := map[string]suggest.Suggestion{}
		for _, f := range r.Fields {
			byID[f.ID] = f
		}
		if byID["q2"].Status != "manual" || byID["q3"].Status != "manual" {
			t.Fatalf("expected q2 and q3 manual as identifying, got q2=%+v q3=%+v", byID["q2"], byID["q3"])
		}
		for _, msg := range append(p.classify, p.drafts...) {
			for _, forbidden := range []string{"Zqjarvisgiven", "zqjarvishandle"} {
				if strings.Contains(strings.ToLower(msg), strings.ToLower(forbidden)) {
					t.Errorf("model prompt leaked Jarvis contact %q: %s", forbidden, msg)
				}
			}
		}
		for _, forbidden := range []string{"Zqjarvisgiven", "zqjarvishandle"} {
			if strings.Contains(stdout, forbidden) || strings.Contains(stderr, forbidden) {
				t.Errorf("Jarvis contact %q leaked in stdout/stderr", forbidden)
			}
		}
	})

	t.Run("fails_closed_when_jarvis_unavailable", func(t *testing.T) {
		p := &suggestLLM{kinds: map[string]string{"Why Modal?": "essay"}}
		suggestSetup(t, goodSuggestReq, p)
		setFakeJarvisStore(t, &afJarvisStore{
			listErr: &jarvisio.Error{Code: jarvisio.CodeUnavailable, Message: "jarvis down"},
		}, true)

		stdout, _ := mustCode(t, 1, "suggest")
		r := suggestOut(t, stdout)
		if r.Code != jarvisio.CodeUnavailable {
			t.Fatalf("reply = %+v, want code %q", r, jarvisio.CodeUnavailable)
		}
		if len(p.classify) != 0 || len(p.drafts) != 0 {
			t.Errorf("model called despite Jarvis failure")
		}
	})
}
