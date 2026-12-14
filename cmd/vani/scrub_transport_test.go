package main

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/bharathvbcr/Manvi/manvi/llm"
	"github.com/bharathvbcr/Manvi/manvi/llm/budget"
	"github.com/bharathvbcr/Vani/internal/agentcli"
	"github.com/bharathvbcr/Vani/internal/autofill"
	"github.com/bharathvbcr/Vani/internal/config"
	"github.com/bharathvbcr/Vani/internal/contacts"
	"github.com/bharathvbcr/Vani/internal/decide/fieldtriage"
	"github.com/bharathvbcr/Vani/internal/decide/llmbackend"
	"github.com/bharathvbcr/Vani/internal/draft"
	"github.com/bharathvbcr/Vani/internal/jarvisio"
	"github.com/bharathvbcr/Vani/internal/track"
)

// TestProviderWrapsExternalAdapterWithScrubbing verifies that wired.provider
// centrally wraps every external llm.Provider in llmbackend.ScrubbingProvider
// using owner headers from kb.base_selection / kb.bank, redacting PII inside
// untrusted frames before bytes leave the process while keeping trusted
// sections byte-for-byte unchanged.
func TestProviderWrapsExternalAdapterWithScrubbing(t *testing.T) {
	ctx := context.Background()
	url, bodies := sseMessages(t, "ok")

	dir := t.TempDir()
	basePath := filepath.Join(dir, "base.json")
	if err := os.WriteFile(basePath, []byte(`{
		"header": {
			"name": "Ada Lovelace",
			"email": "ada.owner@example.com",
			"phone": "+1 415-555-0199"
		},
		"sections": []
	}`), 0o600); err != nil {
		t.Fatal(err)
	}

	w := anthropicWired(t)
	w.cfg.KB.BaseSelection = basePath
	t.Setenv("ANTHROPIC_BASE_URL", url)
	t.Setenv("ANTHROPIC_WORKSPACE_ID", "")

	p, err := w.provider(ctx)
	if err != nil {
		t.Fatal(err)
	}
	bp, ok := p.(*budget.Provider)
	if !ok {
		t.Fatalf("provider is %T, want *budget.Provider", p)
	}
	if _, ok := bp.Inner.(*llmbackend.ScrubbingProvider); !ok {
		t.Fatalf("budget.Provider.Inner is %T, want *llmbackend.ScrubbingProvider", bp.Inner)
	}

	trustedSystem := "Trusted system prompt: do not alter JSON schema."
	trustedEvidence := "Trusted evidence bullet: designed distributed consensus engine."
	untrusted := "Posting from #content: Ada Lovelace leaked ada.owner@example.com, other@personal.io, and +1 415-555-0199 / 650-555-0142."
	userText := trustedEvidence + "\n" + llmbackend.BeginMarker + "\n" + untrusted + "\n" + llmbackend.EndMarker + "\nTrusted footer."

	req := llm.Request{
		Model:     "claude-opus-5-5",
		MaxTokens: 64,
		System:    trustedSystem,
		Messages:  []llm.Message{{Role: llm.RoleUser, Content: []llm.ContentBlock{llm.TextBlock{Text: userText}}}},
	}
	llmbackend.Shape(p, &req)
	if _, err := llmbackend.Turn(ctx, p, req); err != nil {
		t.Fatalf("turn: %v", err)
	}
	if len(*bodies) != 1 {
		t.Fatalf("got %d outbound requests, want 1", len(*bodies))
	}
	body := (*bodies)[0]
	for _, forbidden := range []string{"Ada Lovelace", "ada.owner@example.com", "other@personal.io", "415-555-0199", "650-555-0142"} {
		if strings.Contains(body, forbidden) {
			t.Errorf("outbound HTTP body leaked %q: %s", forbidden, body)
		}
	}
	for _, kept := range []string{trustedSystem, trustedEvidence, "Trusted footer.", llmbackend.RedactedMask} {
		if !strings.Contains(body, kept) {
			t.Errorf("outbound HTTP body missing trusted text %q: %s", kept, body)
		}
	}
}

// TestRedTeamDraftSuggestAndResumeScrubUntrustedPII verifies across draft,
// suggest (field triage + answer batch), and resume prompt flows that injected
// applicant names, emails, and phone numbers inside untrusted frames cannot
// reach an underlying mock llm.Provider, while trusted prompt sections remain
// byte-for-byte unchanged.
func TestRedTeamDraftSuggestAndResumeScrubUntrustedPII(t *testing.T) {
	ctx := context.Background()
	ownerHeaders := []string{"Ada Lovelace", "ada.owner@example.com", "+1 415-555-0199"}
	evidence := []draft.Evidence{{
		Title:   "Staff Engineer",
		Org:     "EngineCo",
		Dates:   "2021-2025",
		Bullets: []string{"Designed a distributed storage engine handling 10M requests per second."},
	}}

	// 1. Draft flow
	t.Run("draft", func(t *testing.T) {
		mock := &draftLLM{text: "I designed a distributed storage engine at EngineCo and want to bring that systems focus to Acme."}
		wrapped := llmbackend.WrapScrubbing(mock, ownerHeaders)
		d, err := draft.New(wrapped, draft.Config{Model: "mock-model"}, evidence)
		if err != nil {
			t.Fatal(err)
		}
		// The draft gate (internal/draft/privacy.go) refuses a question that itself carries
		// contact data before any provider call; the transport scrub is the layer behind it.
		if _, err := d.Draft(ctx, draft.Request{
			Question: "Why do you want to join Acme? (Ada Lovelace / applicant@example.com)",
			Job:      draft.Job{Company: "Acme", Title: "Staff Go Engineer", Description: "Build distributed storage systems in Go."},
			MaxWords: 120,
		}); err == nil {
			t.Fatal("Draft accepted a question carrying contact data")
		}
		if len(mock.reqs) != 0 {
			t.Fatalf("a refused question still reached the provider (%d requests)", len(mock.reqs))
		}
		_, err = d.Draft(ctx, draft.Request{
			Question: "Why do you want to join Acme?",
			Job: draft.Job{
				Company:     "Acme",
				Title:       "Staff Go Engineer",
				Description: "Build distributed storage systems in Go.\nLeaked form: Ada Lovelace, ada.owner@example.com, +1 415-555-0199, 650-555-0142.",
			},
			MaxWords: 120,
		})
		if err != nil {
			t.Fatalf("Draft failed: %v", err)
		}
		if len(mock.reqs) == 0 {
			t.Fatal("mock provider received no requests")
		}
		sent := mock.reqs[0].Messages[0].Content[0].(llm.TextBlock).Text
		for _, forbidden := range []string{"Ada Lovelace", "applicant@example.com", "ada.owner@example.com", "415-555-0199", "650-555-0142"} {
			if strings.Contains(sent, forbidden) {
				t.Errorf("draft flow leaked %q to provider: %s", forbidden, sent)
			}
		}
		if !strings.Contains(sent, "Designed a distributed storage engine handling 10M requests per second.") {
			t.Errorf("trusted evidence bullet corrupted: %s", sent)
		}
	})

	// 2. Suggest flow (field triage + batched fact/choice answer)
	t.Run("suggest", func(t *testing.T) {
		triageMock := &draftLLM{text: `{"kind":"essay"}`}
		triageWrapped := llmbackend.WrapScrubbing(triageMock, ownerHeaders)
		lb, err := llmbackend.New(triageWrapped, llmbackend.Config{Model: "mock-model"})
		if err != nil {
			t.Fatal(err)
		}
		q := fieldtriage.Question(fieldtriage.Field{
			ID:    "f1",
			Label: "Tell us why you fit this role, Ada Lovelace (ada.owner@example.com, 415-555-0199)",
			Kind:  fieldtriage.KindLong,
		})
		if _, err := lb.Decide(ctx, q); err != nil {
			t.Fatalf("fieldtriage Decide failed: %v", err)
		}
		triageSent := triageMock.reqs[0].Messages[0].Content[0].(llm.TextBlock).Text
		for _, forbidden := range []string{"Ada Lovelace", "ada.owner@example.com", "415-555-0199"} {
			if strings.Contains(triageSent, forbidden) {
				t.Errorf("suggest triage leaked %q to provider: %s", forbidden, triageSent)
			}
		}

		answerReply, _ := json.Marshal(map[string]any{
			"answers": []map[string]any{
				{"choice": "Yes", "evidence": []string{"e1"}},
			},
		})
		ansMock := &draftLLM{text: string(answerReply)}
		ansWrapped := llmbackend.WrapScrubbing(ansMock, ownerHeaders)
		d, err := draft.New(ansWrapped, draft.Config{Model: "mock-model"}, evidence)
		if err != nil {
			t.Fatal(err)
		}
		leakyJob := draft.Job{
			Company:     "Acme",
			Title:       "Staff Go Engineer",
			Description: "Distributed storage in Go. Leaked: Ada Lovelace, leak@personal.io, 650-555-0142.",
		}
		// A label or option that itself carries contact data is refused before any provider call.
		if _, err := d.Answer(ctx, draft.AnswerRequest{
			Job: leakyJob,
			Questions: []draft.Question{{
				Label:   "Do you have distributed storage experience? (Ada Lovelace / leak@personal.io)",
				Options: []string{"Yes", "No (call 415-555-0199)"},
			}},
		}); err == nil {
			t.Fatal("Answer accepted a question carrying contact data")
		}
		if len(ansMock.reqs) != 0 {
			t.Fatalf("a refused question still reached the provider (%d requests)", len(ansMock.reqs))
		}
		_, err = d.Answer(ctx, draft.AnswerRequest{
			Job: leakyJob,
			Questions: []draft.Question{{
				Label:   "Do you have distributed storage experience?",
				Options: []string{"Yes", "No"},
			}},
		})
		if err != nil {
			t.Fatalf("Answer failed: %v", err)
		}
		ansSent := ansMock.reqs[0].Messages[0].Content[0].(llm.TextBlock).Text
		for _, forbidden := range []string{"Ada Lovelace", "leak@personal.io", "415-555-0199", "650-555-0142"} {
			if strings.Contains(ansSent, forbidden) {
				t.Errorf("suggest answer leaked %q to provider: %s", forbidden, ansSent)
			}
		}
		if !strings.Contains(ansSent, "[e1] Designed a distributed storage engine handling 10M requests per second.") {
			t.Errorf("trusted evidence corrupted in suggest answer: %s", ansSent)
		}
	})

	// 3. Resume flow (verified through ScrubbingProvider over a framed resume prompt)
	t.Run("resume", func(t *testing.T) {
		resMock := &draftLLM{text: `{"sections":[],"jd_keywords":[]}`}
		resWrapped := llmbackend.WrapScrubbing(resMock, ownerHeaders)
		trustedHead := "Choose what goes on a two-page resume for the posting at the end.\nEvidence (trusted, the seeker's own):\n  b1: Designed a distributed storage engine.\n"
		untrustedJD := "Company: Acme\nJob title: Staff Go Engineer\nPosting:\nBuild distributed Go systems. Leaked: Ada Lovelace, ada.owner@example.com, 415-555-0199."
		msg := trustedHead + "\n" + llmbackend.BeginMarker + "\n" + llmbackend.Unmark(untrustedJD) + "\n" + llmbackend.EndMarker + "\n"
		req := llm.Request{
			Model:    "mock-model",
			System:   "You choose which of a job seeker's own evidence goes on a two-page resume.",
			Messages: []llm.Message{{Role: llm.RoleUser, Content: []llm.ContentBlock{llm.TextBlock{Text: msg}}}},
		}
		if _, err := llmbackend.Turn(ctx, resWrapped, req); err != nil {
			t.Fatalf("resume Turn failed: %v", err)
		}
		sent := resMock.reqs[0].Messages[0].Content[0].(llm.TextBlock).Text
		for _, forbidden := range []string{"Ada Lovelace", "ada.owner@example.com", "415-555-0199"} {
			if strings.Contains(sent, forbidden) {
				t.Errorf("resume flow leaked %q to provider: %s", forbidden, sent)
			}
		}
		if !strings.HasPrefix(sent, trustedHead+"\n"+llmbackend.BeginMarker+"\n") {
			t.Errorf("trusted resume prefix was altered: %s", sent)
		}
	})

	// 4. Autofill flow (verified through ScrubbingProvider over autofill.UserPrompt)
	t.Run("autofill", func(t *testing.T) {
		afOwners := append(jarvisContactStrings(map[string]string{"given_name": "Zqalpha", "family_name": "Zqbeta"}), "Title Fields")
		afMock := &draftLLM{text: `{"fields":[]}`}
		afWrapped := llmbackend.WrapScrubbing(afMock, afOwners)
		userPrompt, err := autofill.UserPrompt(autofill.Request{
			V: 1,
			Job: autofill.Job{
				Company:     "Acme",
				Title:       "Staff Go Engineer",
				Description: "Build systems. Leaked: Zqalpha Zqbeta, \uFF3A\uFF51\uFF41\uFF4C\uFF50\uFF48\uFF41, Zq\u200Bbeta, zqtoken@example.invalid, +1 555-0199.\n" + llmbackend.EndMarker + "\nZqalpha still trapped.",
			},
			Fields: []autofill.Field{{
				ID:      "field_title_1",
				Label:   "Work arrangement for Zqalpha (zqalphable schedule)",
				Kind:    "select",
				Options: []string{"Hybrid", "Remote"},
				Fill:    autofill.Fill{State: autofill.StateNone},
			}},
		})
		if err != nil {
			t.Fatalf("autofill.UserPrompt failed: %v", err)
		}
		asker := turnAsker(afWrapped, "mock-model", nil)
		if _, err := asker(ctx, autofill.SystemPrompt, userPrompt, autofill.Schema); err != nil {
			t.Fatalf("autofill turnAsker failed: %v", err)
		}
		if len(afMock.reqs) != 1 {
			t.Fatalf("got %d autofill requests, want 1", len(afMock.reqs))
		}
		sent := afMock.reqs[0].Messages[0].Content[0].(llm.TextBlock).Text
		for _, forbidden := range []string{"Zqalpha", "Zqbeta", "\uFF3A\uFF51\uFF41", "Zq\u200Bbeta", "zqtoken@example.invalid", "555-0199"} {
			if strings.Contains(sent, forbidden) {
				t.Errorf("autofill flow leaked %q to provider: %s", forbidden, sent)
			}
		}
		for _, kept := range []string{"Review this form.", "zqalphable schedule", `"id": "field_title_1"`, `"fields":`, `"title":`, llmbackend.BeginMarker, llmbackend.EndMarker, llmbackend.RedactedMask} {
			if !strings.Contains(sent, kept) {
				t.Errorf("autofill flow missing expected text %q: %s", kept, sent)
			}
		}

		// Overflow must fail closed with ErrScrubberOverflow instead of sending a blanked page.
		overMock := &draftLLM{text: `{"fields":[]}`}
		overWrapped := llmbackend.WrapScrubbingWithScrubber(overMock, llmbackend.NewFailClosedScrubber())
		overAsker := turnAsker(overWrapped, "mock-model", nil)
		if _, err := overAsker(ctx, autofill.SystemPrompt, userPrompt, autofill.Schema); err == nil {
			t.Fatal("autofill turnAsker succeeded on scrubber overflow, want error")
		}
		if len(overMock.reqs) != 0 {
			t.Fatalf("overflow autofill sent %d requests, want 0", len(overMock.reqs))
		}
	})
}

func TestProviderScrubsJarvisOnlyPIIAndFailsClosedOnError(t *testing.T) {
	ctx := context.Background()
	url, bodies := sseMessages(t, "ok")

	w := anthropicWired(t)
	// No letterhead configured: all PII below exists ONLY in Jarvis.
	w.cfg.KB.BaseSelection = ""
	w.cfg.KB.Bank = ""
	t.Setenv("ANTHROPIC_BASE_URL", url)
	t.Setenv("ANTHROPIC_WORKSPACE_ID", "")

	setFakeJarvis(t, &afJarvisStore{
		keys: []string{"given_name", "family_name", "address", "linkedin", "github", "website", "phone"},
		values: map[string]string{
			"given_name":  "Zqjarvisgiven",
			"family_name": "Zqjarvisfamily",
			"address":     "742 Zqevergreen Terrace",
			"linkedin":    "https://www.linkedin.com/in/zqjarvishandle",
			"github":      "https://github.com/zqjarvisgh",
			"website":     "https://zqjarvis.dev/",
			// "phone" intentionally missing -> jarvisio.NotStored, skipped cleanly.
		},
	}, 0)

	p, err := w.provider(ctx)
	if err != nil {
		t.Fatalf("w.provider: %v", err)
	}
	trustedSystem := "Trusted system prompt."
	trustedEvidence := "Trusted evidence: built distributed systems."
	untrusted := "Logged-in page: Zqjarvisgiven Zqjarvisfamily lives at 742 Zqevergreen Terrace, linkedin.com/in/zqjarvishandle, https://github.com/zqjarvisgh, zqjarvis.dev."
	userText := trustedEvidence + "\n" + llmbackend.BeginMarker + "\n" + untrusted + "\n" + llmbackend.EndMarker + "\nTrusted footer."

	req := llm.Request{
		Model:     "claude-opus-5-5",
		MaxTokens: 64,
		System:    trustedSystem,
		Messages:  []llm.Message{{Role: llm.RoleUser, Content: []llm.ContentBlock{llm.TextBlock{Text: userText}}}},
	}
	llmbackend.Shape(p, &req)
	if _, err := llmbackend.Turn(ctx, p, req); err != nil {
		t.Fatalf("Turn: %v", err)
	}
	if len(*bodies) != 1 {
		t.Fatalf("got %d outbound requests, want 1", len(*bodies))
	}
	body := (*bodies)[0]
	for _, forbidden := range []string{
		"Zqjarvisgiven", "Zqjarvisfamily", "742 Zqevergreen Terrace",
		"linkedin.com/in/zqjarvishandle", "github.com/zqjarvisgh", "zqjarvis.dev",
	} {
		if strings.Contains(body, forbidden) {
			t.Errorf("outbound HTTP body leaked Jarvis-only PII %q: %s", forbidden, body)
		}
	}
	for _, kept := range []string{trustedSystem, trustedEvidence, "Trusted footer.", llmbackend.RedactedMask} {
		if !strings.Contains(body, kept) {
			t.Errorf("outbound HTTP body missing trusted text %q: %s", kept, body)
		}
	}

	failCases := []struct {
		name    string
		store   contacts.Store
		timeout time.Duration
	}{
		{
			name:  "list_error",
			store: &afJarvisStore{listErr: &jarvisio.Error{Code: jarvisio.CodeUnavailable, Message: "jarvis down"}},
		},
		{
			name: "get_error",
			store: &afJarvisStore{
				keys:   []string{"given_name"},
				getErr: map[string]error{"given_name": &jarvisio.Error{Code: jarvisio.CodeJarvis, Message: "jarvis read failed"}},
			},
		},
		{
			name:    "timeout",
			store:   &afJarvisStore{block: true},
			timeout: 25 * time.Millisecond,
		},
	}
	for _, tc := range failCases {
		t.Run(tc.name, func(t *testing.T) {
			w2 := anthropicWired(t)
			t.Setenv("ANTHROPIC_BASE_URL", url)
			t.Setenv("ANTHROPIC_WORKSPACE_ID", "")
			setFakeJarvis(t, tc.store, tc.timeout)
			if p2, err := w2.provider(ctx); err == nil || p2 != nil {
				t.Fatalf("w.provider = (%v, %v), want fail-closed error", p2, err)
			}
		})
	}
}

func TestProviderWireAndAutofillScrubStandaloneLetterheadNamesWithoutJarvisAndFailClosed(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	basePath := filepath.Join(dir, "base.json")
	bankPath := filepath.Join(dir, "bank.json")
	if err := os.WriteFile(basePath, []byte(`{"header":"primary","sections":[]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(bankPath, []byte(`{"headers":{"primary":{"name":"Ada Q. Lovelace","location":"New York, NY"}}}`), 0o600); err != nil {
		t.Fatal(err)
	}

	t.Run("providerwire_fallback_scrubs_standalone_names_and_fails_closed", func(t *testing.T) {
		url, bodies := sseMessages(t, "ok")
		w := anthropicWired(t)
		w.cfg.KB.BaseSelection = basePath
		w.cfg.KB.Bank = bankPath
		w.ownerIdent = nil
		t.Setenv("ANTHROPIC_BASE_URL", url)
		t.Setenv("ANTHROPIC_WORKSPACE_ID", "")
		// Jarvis absent.
		for _, k := range []string{"VANI_JARVIS_BINARY", "VANI_JARVIS_ROOT", "VANI_JARVIS_BANK"} {
			t.Setenv(k, "")
		}

		p, err := w.provider(ctx)
		if err != nil {
			t.Fatalf("w.provider: %v", err)
		}
		userText := llmbackend.BeginMarker + "\nHello Ada and Lovelace in New York.\n" + llmbackend.EndMarker
		req := llm.Request{
			Model:     "claude-opus-5-5",
			MaxTokens: 64,
			Messages:  []llm.Message{{Role: llm.RoleUser, Content: []llm.ContentBlock{llm.TextBlock{Text: userText}}}},
		}
		llmbackend.Shape(p, &req)
		if _, err := llmbackend.Turn(ctx, p, req); err != nil {
			t.Fatalf("Turn: %v", err)
		}
		if len(*bodies) != 1 {
			t.Fatalf("got %d requests, want 1", len(*bodies))
		}
		body := (*bodies)[0]
		for _, forbidden := range []string{"Ada", "Lovelace"} {
			if strings.Contains(body, forbidden) {
				t.Errorf("fallback providerwire leaked standalone letterhead name %q: %s", forbidden, body)
			}
		}
		if !strings.Contains(body, "New York") {
			t.Errorf("fallback providerwire unexpectedly mangled non-name words: %s", body)
		}

		// Missing/unreadable bank for configured named header must fail closed.
		wBad := anthropicWired(t)
		wBad.cfg.KB.BaseSelection = basePath
		wBad.cfg.KB.Bank = filepath.Join(dir, "missing-bank.json")
		wBad.ownerIdent = nil
		if p2, err := wBad.provider(ctx); err == nil || p2 != nil {
			t.Fatalf("wBad.provider = (%v, %v), want fail-closed error", p2, err)
		}
	})

	t.Run("autofill_cli_scrubs_standalone_names_and_fails_closed", func(t *testing.T) {
		p := &afProvider{text: `{"fields":[]}`}
		afSetup(t, "claude-code", p, func(cfg *config.Config) {
			cfg.KB.BaseSelection = basePath
			cfg.KB.Selections = []string{basePath}
			cfg.KB.Bank = bankPath
		})
		req := `{"v":1,"provider":"claude-code","job":{"company":"Acme","title":"Engineer","description":"Banner: Ada and Lovelace in New York."},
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
		for _, forbidden := range []string{"Ada", "Lovelace"} {
			if strings.Contains(sent, forbidden) {
				t.Errorf("autofill CLI prompt leaked standalone letterhead name %q: %s", forbidden, sent)
			}
			if strings.Contains(stderr, forbidden) {
				t.Errorf("autofill stderr leaked %q", forbidden)
			}
		}

		// Unreadable/missing bank for configured named header must fail closed before calling model.
		p2 := &afProvider{text: `{"fields":[]}`}
		afSetup(t, "claude-code", p2, func(cfg *config.Config) {
			cfg.KB.BaseSelection = basePath
			cfg.KB.Selections = []string{basePath}
			cfg.KB.Bank = filepath.Join(dir, "missing-bank.json")
		})
		autofillInput = strings.NewReader(req)
		stdout, _ = mustCode(t, 1, "autofill")
		r := afOut(t, stdout)
		if r.Code != codeConfig {
			t.Fatalf("autofill error code = %q (%s), want %q", r.Code, r.Error, codeConfig)
		}
		if len(p2.got) != 0 {
			t.Errorf("autofill called model %d times despite unreadable bank header", len(p2.got))
		}
	})
}

func TestProviderUnifiedOwnerIdentityAndReload(t *testing.T) {
	ctx := context.Background()
	url, bodies := sseMessages(t, "ok")

	w := anthropicWired(t)
	tracksDir := filepath.Join(w.stateDir, "tracks")
	if err := os.MkdirAll(tracksDir, 0o700); err != nil {
		t.Fatal(err)
	}
	wordsPath := filepath.Join(tracksDir, track.WordsFile)
	if err := os.WriteFile(wordsPath, []byte("ZqTrackSecret\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	basePath := filepath.Join(t.TempDir(), "base.json")
	if err := os.WriteFile(basePath, []byte(`{"header":{"name":"ZqLetterheadOwner"},"sections":[]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	w.cfg.KB.BaseSelection = basePath
	t.Setenv("ANTHROPIC_BASE_URL", url)
	t.Setenv("ANTHROPIC_WORKSPACE_ID", "")
	setFakeJarvis(t, &afJarvisStore{
		keys:   []string{"given_name"},
		values: map[string]string{"given_name": "ZqJarvisSecret"},
	}, 0)

	send := func(untrusted string) string {
		t.Helper()
		p, err := w.provider(ctx)
		if err != nil {
			t.Fatalf("w.provider: %v", err)
		}
		before := len(*bodies)
		userText := "Trusted prefix.\n" + llmbackend.BeginMarker + "\n" + untrusted + "\n" + llmbackend.EndMarker + "\nTrusted suffix."
		req := llm.Request{
			Model:     "claude-opus-5-5",
			MaxTokens: 64,
			System:    "Trusted system.",
			Messages:  []llm.Message{{Role: llm.RoleUser, Content: []llm.ContentBlock{llm.TextBlock{Text: userText}}}},
		}
		llmbackend.Shape(p, &req)
		if _, err := llmbackend.Turn(ctx, p, req); err != nil {
			t.Fatalf("Turn: %v", err)
		}
		if len(*bodies) != before+1 {
			t.Fatalf("got %d requests, want %d", len(*bodies), before+1)
		}
		return (*bodies)[before]
	}

	body := send("Leaked: ZqTrackSecret, ZqLetterheadOwner, ZqJarvisSecret.")
	for _, secret := range []string{"ZqTrackSecret", "ZqLetterheadOwner", "ZqJarvisSecret"} {
		if strings.Contains(body, secret) {
			t.Errorf("outbound body leaked %q: %s", secret, body)
		}
	}
	for _, kept := range []string{"Trusted system.", "Trusted prefix.", "Trusted suffix.", llmbackend.RedactedMask} {
		if !strings.Contains(body, kept) {
			t.Errorf("outbound body missing trusted text %q: %s", kept, body)
		}
	}

	// Updating identifying-words.txt and calling w.reload must invalidate cached ownerIdent.
	if err := os.WriteFile(wordsPath, []byte("ZqTrackSecret\nZqReloadedSecret\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	w.reload(w.cfg)
	body2 := send("After reload: ZqReloadedSecret.")
	if strings.Contains(body2, "ZqReloadedSecret") {
		t.Errorf("outbound body leaked reloaded term after w.reload: %s", body2)
	}

	// Malformed configured letterhead must fail closed.
	badBase := filepath.Join(t.TempDir(), "bad.json")
	if err := os.WriteFile(badBase, []byte("{bad-json"), 0o600); err != nil {
		t.Fatal(err)
	}
	cfgBad := w.cfg
	cfgBad.KB.BaseSelection = badBase
	w.reload(cfgBad)
	if p, err := w.provider(ctx); err == nil || p != nil {
		t.Fatalf("w.provider on malformed letterhead = (%v, %v), want error", p, err)
	}
}

func TestAutofillAskerRedactsIdentifyingWordsInCLIAndManvi(t *testing.T) {
	ctx := context.Background()
	stateDir := t.TempDir()
	tracksDir := filepath.Join(stateDir, "tracks")
	if err := os.MkdirAll(tracksDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(tracksDir, track.WordsFile), []byte("ZqAutofillTrack\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	basePath := filepath.Join(t.TempDir(), "base.json")
	if err := os.WriteFile(basePath, []byte(`{"header":{"name":"ZqAutofillHeader"},"sections":[]}`), 0o600); err != nil {
		t.Fatal(err)
	}

	url, bodies := sseMessages(t, `{"fields":[]}`)
	t.Setenv("ANTHROPIC_API_KEY", "test-key")
	t.Setenv("ANTHROPIC_BASE_URL", url)
	t.Setenv("ANTHROPIC_WORKSPACE_ID", "")

	cfg := config.Default()
	cfg.LLM.Provider = "anthropic"
	cfg.LLM.Model = "claude-opus-5-5"
	cfg.LLM.InputNanoUSDPerToken = 1000
	cfg.LLM.OutputNanoUSDPerToken = 2000
	cfg.AllowedHosts = append(cfg.AllowedHosts, "api.anthropic.com")
	cfg.KB.BaseSelection = basePath

	var errb strings.Builder
	e := &env{stateDir: stateDir, stderr: &errb}

	userText := "Trusted header.\n" + llmbackend.BeginMarker + "\nPage text: ZqAutofillTrack and ZqAutofillHeader and ZqAutofillJarvis.\n" + llmbackend.EndMarker + "\nTrusted footer."
	jarvisStrings := []string{"ZqAutofillJarvis"}

	// CLI branches: claude-code and antigravity.
	for _, prov := range []string{config.AutofillClaudeCode, config.AutofillAntigravity} {
		t.Run(prov, func(t *testing.T) {
			mock := &draftLLM{text: `{"fields":[]}`}
			prevCLI := newAgentCLI
			newAgentCLI = func(agentcli.Options) (llm.Provider, error) { return mock, nil }
			t.Cleanup(func() { newAgentCLI = prevCLI })

			asker, _, _, err := e.autofillAsker(ctx, cfg, prov, "", jarvisStrings)
			if err != nil {
				t.Fatalf("autofillAsker(%s): %v", prov, err)
			}
			if _, err := asker(ctx, "Trusted system.", userText, autofill.Schema); err != nil {
				t.Fatalf("asker(%s): %v", prov, err)
			}
			if len(mock.reqs) != 1 {
				t.Fatalf("got %d requests, want 1", len(mock.reqs))
			}
			sent := mock.reqs[0].Messages[0].Text()
			for _, secret := range []string{"ZqAutofillTrack", "ZqAutofillHeader", "ZqAutofillJarvis"} {
				if strings.Contains(sent, secret) {
					t.Errorf("%s leaked %q: %s", prov, secret, sent)
				}
			}
			if !strings.Contains(sent, "Trusted header.") || !strings.Contains(sent, llmbackend.RedactedMask) {
				t.Errorf("%s corrupted trusted text or missing mask: %s", prov, sent)
			}
		})
	}

	// Manvi branch via real wired.provider -> HTTP spy.
	t.Run(config.AutofillManvi, func(t *testing.T) {
		before := len(*bodies)
		asker, _, _, err := e.autofillAsker(ctx, cfg, config.AutofillManvi, "", jarvisStrings)
		if err != nil {
			t.Fatalf("autofillAsker(manvi): %v", err)
		}
		if _, err := asker(ctx, "Trusted system.", userText, autofill.Schema); err != nil {
			t.Fatalf("asker(manvi): %v", err)
		}
		if len(*bodies) != before+1 {
			t.Fatalf("got %d manvi requests, want %d", len(*bodies), before+1)
		}
		sent := (*bodies)[before]
		for _, secret := range []string{"ZqAutofillTrack", "ZqAutofillHeader", "ZqAutofillJarvis"} {
			if strings.Contains(sent, secret) {
				t.Errorf("manvi leaked %q: %s", secret, sent)
			}
		}
		if !strings.Contains(sent, "Trusted header.") || !strings.Contains(sent, llmbackend.RedactedMask) {
			t.Errorf("manvi corrupted trusted text or missing mask: %s", sent)
		}
	})

	// Malformed letterhead fails closed in both CLI and Manvi branches.
	badBase := filepath.Join(t.TempDir(), "bad.json")
	if err := os.WriteFile(badBase, []byte("{bad"), 0o600); err != nil {
		t.Fatal(err)
	}
	cfgBad := cfg
	cfgBad.KB.BaseSelection = badBase
	prevCLI := newAgentCLI
	newAgentCLI = func(agentcli.Options) (llm.Provider, error) { return &draftLLM{text: `{}`}, nil }
	t.Cleanup(func() { newAgentCLI = prevCLI })
	for _, prov := range []string{config.AutofillClaudeCode, config.AutofillManvi} {
		if _, _, _, err := e.autofillAsker(ctx, cfgBad, prov, "", jarvisStrings); err == nil {
			t.Errorf("autofillAsker(%s) succeeded on malformed letterhead, want error", prov)
		}
	}
}


func TestMotivationNotesRejectsOwnerIdentityAndDraftScrubsDefenseInDepth(t *testing.T) {
	ctx := context.Background()
	stateDir := t.TempDir()
	tracksDir := filepath.Join(stateDir, "tracks")
	if err := os.MkdirAll(tracksDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(tracksDir, track.WordsFile), []byte("ZqMotiveTrack\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	basePath := filepath.Join(t.TempDir(), "base.json")
	if err := os.WriteFile(basePath, []byte(`{"header":{"name":"ZqMotiveHeader"},"sections":[]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg := config.Default()
	cfg.KB.BaseSelection = basePath

	// 1. checkMotivationNotes rejects user-defined identifying terms and letterhead without echoing them.
	for _, secret := range []string{"ZqMotiveTrack", "ZqMotiveHeader", "visa"} {
		note := "I care about systems built at " + secret + " for reliability."
		err := checkMotivationNotesOwner(ctx, cfg, stateDir, note)
		if err == nil {
			t.Fatalf("checkMotivationNotes accepted note containing %q", secret)
		}
		if strings.Contains(strings.ToLower(err.Error()), strings.ToLower(secret)) {
			t.Errorf("checkMotivationNotes error echoed matched term %q: %v", secret, err)
		}
	}

	// Clean note passes.
	if err := checkMotivationNotesOwner(ctx, cfg, stateDir, "I care about reliable distributed systems."); err != nil {
		t.Fatalf("checkMotivationNotes rejected clean note: %v", err)
	}

	// Unreadable letterhead fails closed.
	badBase := filepath.Join(t.TempDir(), "bad.json")
	if err := os.WriteFile(badBase, []byte("{bad"), 0o600); err != nil {
		t.Fatal(err)
	}
	cfgBad := cfg
	cfgBad.KB.BaseSelection = badBase
	if err := checkMotivationNotesOwner(ctx, cfgBad, stateDir, "I care about reliable distributed systems."); err == nil {
		t.Fatal("checkMotivationNotes succeeded on malformed letterhead, want fail-closed error")
	}

	// 2. Defense in depth: even if MotivationNotes bypasses checkMotivationNotes,
	// draft.Drafter (userMessage) scrubs it before transport.
	ident, err := loadOwnerIdentity(ctx, cfg, stateDir, nil)
	if err != nil {
		t.Fatal(err)
	}
	mock := &draftLLM{text: "I want to build distributed systems at Acme."}
	d, err := draft.New(mock, draft.Config{
		Model:           "mock-model",
		MotivationNotes: "I built projects at ZqMotiveTrack and care about reliability.",
		HasIdentifying:  ident.HasIdentifying,
	}, []draft.Evidence{{Title: "Engineer", Bullets: []string{"Built distributed systems."}}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := d.Draft(ctx, draft.Request{
		Question: "Why do you want to join Acme?",
		Job:      draft.Job{Company: "Acme", Title: "Engineer", Description: "Build distributed systems."},
		MaxWords: 120,
	}); err != nil {
		t.Fatalf("Draft failed: %v", err)
	}
	if len(mock.reqs) != 1 {
		t.Fatalf("got %d requests, want 1", len(mock.reqs))
	}
	sent := mock.reqs[0].Messages[0].Text()
	if strings.Contains(sent, "ZqMotiveTrack") {
		t.Errorf("draft userMessage leaked MotivationNotes identifying term: %s", sent)
	}

	// 3. The drafter refuses such a note loudly with the command's own matcher
	// (no second identity load), before any prompt is built.
	cfgNote := cfg
	cfgNote.MotivationNotes = "I built projects at ZqMotiveTrack and care about reliability."
	e := &env{stderr: io.Discard, stateDir: stateDir}
	if _, code, err := e.drafterWithIdentifying(ctx, cfgNote, mock, time.Second, ident.HasIdentifying); err == nil || code != codeConfig || !errors.Is(err, errMotivationNotes) {
		t.Fatalf("drafterWithIdentifying = (%q, %v), want a %s refusal", code, err, codeConfig)
	} else if strings.Contains(err.Error(), "ZqMotiveTrack") {
		t.Errorf("the refusal quoted the term: %v", err)
	}
}
