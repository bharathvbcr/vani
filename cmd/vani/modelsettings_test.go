package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/bharathvbcr/Manvi/manvi/llm"
	"github.com/bharathvbcr/Vani/internal/config"
	"github.com/bharathvbcr/Vani/internal/decide/llmbackend"
	"github.com/bharathvbcr/decide/jev"
)

// These tests hold the promise of Settings > Models: a model or a provider the
// binary was never told about works from the config alone, with no rebuild.

// unseenClaude is a well-formed id no build of vani or Manvi lists.
const unseenClaude = "claude-opus-99-1"

// fakeMessagesAPI answers the Messages API with one text reply and records the
// model each request named.
func fakeMessagesAPI(t *testing.T, model *atomic.Value) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Model string `json:"model"`
		}
		_ = json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&req)
		model.Store(req.Model)
		w.Header().Set("Content-Type", "text/event-stream")
		for _, ev := range []struct{ name, data string }{
			{"message_start", fmt.Sprintf(`{"type":"message_start","message":{"id":"msg_1","type":"message","role":"assistant","model":%q,"content":[],"usage":{"input_tokens":5,"output_tokens":1}}}`, req.Model)},
			{"content_block_start", `{"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}`},
			{"content_block_delta", `{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"hello"}}`},
			{"content_block_stop", `{"type":"content_block_stop","index":0}`},
			{"message_delta", `{"type":"message_delta","delta":{"stop_reason":"end_turn"},"usage":{"output_tokens":2}}`},
			{"message_stop", `{"type":"message_stop"}`},
		} {
			_, _ = fmt.Fprintf(w, "event: %s\ndata: %s\n\n", ev.name, ev.data)
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

func drain(s llm.Stream) error {
	defer func() { _ = s.Close() }()
	for {
		if _, err := s.Next(); errors.Is(err, io.EOF) {
			return nil
		} else if err != nil {
			return err
		}
	}
}

// askOnce sends one shaped turn, the way every llm workflow does.
func askOnce(t *testing.T, p llm.Provider, model string) error {
	t.Helper()
	req := llm.Request{Model: model, MaxTokens: 64,
		Messages: []llm.Message{{Role: llm.RoleUser, Content: []llm.ContentBlock{llm.TextBlock{Text: "hi"}}}}}
	llmbackend.Shape(p, &req)
	s, err := p.Stream(context.Background(), req)
	if err != nil {
		return err
	}
	return drain(s)
}

func TestUnseenClaudeModelReachesTheProvider(t *testing.T) {
	clearKeys(t)
	t.Setenv("ANTHROPIC_API_KEY", "test-not-a-real-key")
	var got atomic.Value
	srv := fakeMessagesAPI(t, &got)

	cfg := defaultWithLLM()
	cfg.Decide.OpenRouterModel = ""
	cfg.Providers = map[string]config.ProviderConfig{"anthropic": {BaseURL: srv.URL}}
	if err := cfg.ApplyModelSelection(config.ModelSelection{LLMProvider: "anthropic", Model: unseenClaude, InputNanoUSD: 4000, OutputNanoUSD: 20000}); err != nil {
		t.Fatalf("select: %v", err)
	}
	w := &wired{cfg: cfg, stateDir: t.TempDir(), warn: &bytes.Buffer{}}
	p, err := w.provider(context.Background())
	if err != nil {
		t.Fatalf("provider: %v", err)
	}
	if _, ok := p.Capability(unseenClaude); !ok {
		t.Error("Capability refuses the configured model, so drafts, doctor and explain refuse it")
	}
	if err := askOnce(t, p, unseenClaude); err != nil {
		t.Fatalf("ask: %v", err)
	}
	if got.Load() != unseenClaude {
		t.Errorf("the provider was asked for %v", got.Load())
	}
}

// TestARunningDaemonTakesAnUnseenModel: a model saved while vani runs is asked from the next run
// on, by the process that is already running.
func TestARunningDaemonTakesAnUnseenModel(t *testing.T) {
	clearKeys(t)
	t.Setenv("ANTHROPIC_API_KEY", "test-not-a-real-key")
	var got atomic.Value
	srv := fakeMessagesAPI(t, &got)
	cfg := defaultWithLLM()
	cfg.Decide.OpenRouterModel = ""
	cfg.Providers = map[string]config.ProviderConfig{"anthropic": {BaseURL: srv.URL}}
	if err := cfg.ApplyModelSelection(config.ModelSelection{LLMProvider: "anthropic", Model: "claude-opus-5-5"}); err != nil {
		t.Fatalf("start: %v", err)
	}
	w := &wired{cfg: cfg, stateDir: t.TempDir(), warn: &bytes.Buffer{}}
	if _, err := w.sharedProvider(context.Background()); err != nil {
		t.Fatalf("before: %v", err)
	}
	const later = "claude-opus-98-7"
	if err := cfg.ApplyModelSelection(config.ModelSelection{LLMProvider: "anthropic", Model: later}); err != nil {
		t.Fatalf("select: %v", err)
	}
	w.reload(cfg)
	p, err := w.sharedProvider(context.Background())
	if err != nil {
		t.Fatalf("after: %v", err)
	}
	if err := askOnce(t, p, later); err != nil {
		t.Fatalf("ask: %v", err)
	}
	if got.Load() != later {
		t.Errorf("the provider was asked for %v", got.Load())
	}
}

func TestCustomDecisionsProviderAnswersTriage(t *testing.T) {
	clearKeys(t)
	t.Setenv("MY_DECISIONS_KEY", "test-not-a-real-key")
	cfg := config.Default()
	cfg.AllowedHosts = append(cfg.AllowedHosts, "decisions.example.com")
	cfg.Providers = map[string]config.ProviderConfig{"mydecide": {
		Type: config.ProviderTypeDecisions, BaseURL: "https://decisions.example.com/v1/decide",
		KeyEnvs: []string{"MY_DECISIONS_KEY"}, DefaultModel: "my-decider-1", InputNanoUSDPerToken: 100}}
	if err := cfg.ApplyModelSelection(config.ModelSelection{DecisionProvider: "mydecide"}); err != nil {
		t.Fatalf("select: %v", err)
	}
	if err := cfg.Validate(); err != nil {
		t.Fatalf("validate: %v", err)
	}
	w := &wired{cfg: cfg, stateDir: t.TempDir(), warn: &bytes.Buffer{}}
	jc, err := w.decisionJev(jev.Config{}, "")
	if err != nil {
		t.Fatalf("decisionJev: %v", err)
	}
	if jc.Model != "my-decider-1" || jc.Endpoint != "https://decisions.example.com/v1/decide" || jc.Key == "" || jc.InputUSDPerMTok != 0.1 {
		t.Errorf("model=%q endpoint=%q key set=%v price=%v", jc.Model, jc.Endpoint, jc.Key != "", jc.InputUSDPerMTok)
	}
}

func TestWorkflowTakesAnyModelIDAndCustomProvider(t *testing.T) {
	cfg := defaultWithLLM()
	cfg.AllowedHosts = append(cfg.AllowedHosts, "gw.example.com")
	cfg.Providers = map[string]config.ProviderConfig{"my-gw": {Type: config.ProviderTypeOpenAICompat,
		BaseURL: "https://gw.example.com/v1", InputNanoUSDPerToken: 1000, OutputNanoUSDPerToken: 2000}}
	for _, ws := range []config.WorkflowSelection{
		{Workflow: config.WorkflowDraft, Provider: "openrouter", Model: "openai/gpt-99"},
		{Workflow: config.WorkflowDraft, Provider: "my-gw", Model: "claude-sonnet-4"},
		{Workflow: config.WorkflowFieldTriage, Provider: "my-gw", Model: "anything"},
		{Workflow: config.WorkflowAutofillReview, Provider: "my-gw", Model: "anything"},
	} {
		c := cfg
		if err := c.ApplyModelSelection(config.ModelSelection{Workflows: []config.WorkflowSelection{ws}}); err != nil {
			t.Errorf("%s on %s/%s: %v", ws.Workflow, ws.Provider, ws.Model, err)
			continue
		}
		if err := c.Validate(); err != nil {
			t.Errorf("%s on %s/%s validates: %v", ws.Workflow, ws.Provider, ws.Model, err)
		}
		if got := c.ResolveWorkflow(ws.Workflow); got.Provider != ws.Provider || got.Model != ws.Model {
			t.Errorf("%s resolves to %s/%s, want %s/%s", ws.Workflow, got.Provider, got.Model, ws.Provider, ws.Model)
		}
	}
}

func TestEditingAProviderKeepsWhatTheEditDoesNotName(t *testing.T) {
	cfgPath, _ := setup(t)
	initWithLLM(t, cfgPath)
	if err := config.Update(cfgPath, func(c *config.Config) error {
		return c.UpsertProvider("my-gw", config.ProviderConfig{Type: config.ProviderTypeOpenAICompat, BaseURL: "https://gw.example.com/v1",
			DefaultModel: "m1", Models: []config.LLMModelChoice{{ID: "m1", InputNanoUSD: 10, OutputNanoUSD: 20}}, InputNanoUSDPerToken: 1, OutputNanoUSDPerToken: 2})
	}); err != nil {
		t.Fatal(err)
	}
	mustCode(t, 0, "config", "models", "--add-provider", "my-gw", "--provider-label", "Renamed")
	cfg, err := config.Load(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	p := cfg.Providers["my-gw"]
	if p.Label != "Renamed" || p.DefaultModel != "m1" || len(p.Models) != 1 || p.BaseURL == "" || p.InputNanoUSDPerToken != 1 {
		t.Errorf("after a label edit: %+v", p)
	}
}

func TestCustomProviderReadinessNamesItsKey(t *testing.T) {
	cfg := defaultWithLLM()
	cfg.Providers = map[string]config.ProviderConfig{"my-gw": {Type: config.ProviderTypeOpenAICompat,
		BaseURL: "https://gw.example.com/v1", KeyEnvs: []string{"MY_GW_KEY"}, KeychainService: "my-gw-api-key", InputNanoUSDPerToken: 1, OutputNanoUSDPerToken: 1}}
	cfg.LLM = config.LLM{Provider: "my-gw", Model: "m"}
	r := checkLLMReadiness(context.Background(), cfg, func(n string) string {
		if n == "MY_GW_KEY" {
			return "x"
		}
		return ""
	}, func(context.Context, string) (bool, error) { return false, nil })
	if !r.Ready || strings.Contains(r.Detail, "unknown") {
		t.Errorf("readiness = %+v", r)
	}
}
