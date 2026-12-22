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
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/bharathvbcr/Manvi/manvi/llm"
	"github.com/bharathvbcr/Manvi/manvi/llm/budget"
	"github.com/bharathvbcr/Vani/internal/config"
)

func TestOpenAICompatProviderRoutesThroughEgressAndBudget(t *testing.T) {
	clearKeys(t)
	t.Setenv("CUSTOM_GW_KEY", "test-gw-token-not-real")

	var gotAuth atomic.Value
	var gotModel atomic.Value
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuth.Store(r.Header.Get("Authorization"))
		var req struct {
			Model string `json:"model"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		gotModel.Store(req.Model)
		w.Header().Set("Content-Type", "text/event-stream")
		flusher, _ := w.(http.Flusher)
		chunk1 := `{"id":"chatcmpl-1","object":"chat.completion.chunk","choices":[{"index":0,"delta":{"role":"assistant","content":"hello"},"finish_reason":null}]}`
		chunk2 := `{"id":"chatcmpl-1","object":"chat.completion.chunk","choices":[{"index":0,"delta":{},"finish_reason":"stop"}],"usage":{"prompt_tokens":10,"completion_tokens":5}}`
		_, _ = fmt.Fprintf(w, "data: %s\n\ndata: %s\n\ndata: [DONE]\n\n", chunk1, chunk2)
		if flusher != nil {
			flusher.Flush()
		}
	}))
	defer srv.Close()

	cfg := defaultWithLLM()
	cfg.Decide.OpenRouterModel = ""
	cfg.Providers = map[string]config.ProviderConfig{
		"customgw": {
			Type:                  config.ProviderTypeOpenAICompat,
			Label:                 "Custom GW",
			BaseURL:               srv.URL + "/v1",
			KeyEnvs:               []string{"CUSTOM_GW_KEY"},
			KeychainService:       "custom-gw-api-key",
			InputNanoUSDPerToken:  1000,
			OutputNanoUSDPerToken: 2000,
		},
	}
	cfg.LLM = config.LLM{
		Provider: "customgw",
		Model:    "claude-sonnet-4",
	}
	if err := cfg.Validate(); err != nil {
		t.Fatalf("Validate: %v", err)
	}

	w := &wired{cfg: cfg, stateDir: t.TempDir(), warn: &bytes.Buffer{}}
	prov, err := w.provider(context.Background())
	if err != nil {
		t.Fatalf("provider: %v", err)
	}
	if _, ok := prov.(*budget.Provider); !ok {
		t.Fatalf("provider is %T, want *budget.Provider", prov)
	}

	stream, err := prov.Stream(context.Background(), llm.Request{
		Model: "claude-sonnet-4",
		Messages: []llm.Message{
			{Role: llm.RoleUser, Content: []llm.ContentBlock{llm.TextBlock{Text: "hi"}}},
		},
		MaxTokens: 64,
	})
	if err != nil {
		t.Fatalf("Stream: %v", err)
	}
	defer stream.Close()
	for {
		_, err := stream.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			t.Fatalf("stream.Next: %v", err)
		}
	}
	if gotAuth.Load() != "Bearer test-gw-token-not-real" {
		t.Errorf("Authorization = %v", gotAuth.Load())
	}
	if gotModel.Load() != "claude-sonnet-4" {
		t.Errorf("Model = %v", gotModel.Load())
	}
}

func TestOpenAICompatProviderEnforcesAllowedHostsAndNoKeychain(t *testing.T) {
	clearKeys(t)
	t.Setenv(noKeychainEnv, "1")

	// Missing allowed_hosts entry must be refused at wiring time.
	cfg := defaultWithLLM()
	cfg.Decide.OpenRouterModel = ""
	cfg.Providers = map[string]config.ProviderConfig{
		"remote": {
			Type:                  config.ProviderTypeOpenAICompat,
			BaseURL:               "https://disallowed.example.com/v1",
			KeyEnvs:               []string{"REMOTE_KEY"},
			KeychainService:       "remote-api-key",
			InputNanoUSDPerToken:  1000,
			OutputNanoUSDPerToken: 2000,
		},
	}
	cfg.LLM = config.LLM{Provider: "remote", Model: "gpt-4o"}
	w := &wired{cfg: cfg, stateDir: t.TempDir(), warn: &bytes.Buffer{}}
	if _, err := w.provider(context.Background()); err == nil || !strings.Contains(err.Error(), "allowed_hosts") {
		t.Fatalf("expected allowed_hosts refusal, got %v", err)
	}

	// Once allowed_hosts includes it, VANI_NO_KEYCHAIN=1 stops Keychain reads.
	cfg.AllowedHosts = append(cfg.AllowedHosts, "disallowed.example.com")
	var asked []string
	old := keychainRead
	keychainRead = func(_ context.Context, s string) (string, error) {
		asked = append(asked, s)
		return "should-not-read", nil
	}
	t.Cleanup(func() { keychainRead = old })

	w = &wired{cfg: cfg, stateDir: t.TempDir(), warn: &bytes.Buffer{}}
	if _, err := w.provider(context.Background()); err == nil || !strings.Contains(err.Error(), noKeychainEnv) || len(asked) != 0 {
		t.Fatalf("expected VANI_NO_KEYCHAIN refusal, got err=%v asked=%v", err, asked)
	}
}

func TestGeminiCustomBaseURLEnforcedInProviderWire(t *testing.T) {
	clearKeys(t)
	t.Setenv("GEMINI_API_KEY", "test-gemini-key")

	cfg := defaultWithLLM()
	cfg.Decide.OpenRouterModel = ""
	cfg.Providers = map[string]config.ProviderConfig{
		"gemini": {
			Type:    config.ProviderTypeGemini,
			BaseURL: "https://gemini-gw.example.com/v1beta",
		},
	}
	cfg.LLM = config.LLM{Provider: "gemini", Model: "gemini-4-hydrogen"}

	w := &wired{cfg: cfg, stateDir: t.TempDir(), warn: &bytes.Buffer{}}
	if _, err := w.provider(context.Background()); err == nil || !strings.Contains(err.Error(), "allowed_hosts") {
		t.Fatalf("expected allowed_hosts refusal for custom gemini base_url, got %v", err)
	}

	cfg.AllowedHosts = append(cfg.AllowedHosts, "gemini-gw.example.com")
	w = &wired{cfg: cfg, stateDir: t.TempDir(), warn: &bytes.Buffer{}}
	if _, err := w.provider(context.Background()); err != nil {
		t.Fatalf("provider with allowed custom gemini base_url failed: %v", err)
	}
}

func TestOpenAICompatProviderTimeoutBoundsSlowServer(t *testing.T) {
	clearKeys(t)
	stop := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-r.Context().Done():
		case <-stop:
		}
	}))
	defer func() {
		close(stop)
		srv.Close()
	}()

	oldTimeout := llmHTTPTimeout
	llmHTTPTimeout = 100 * time.Millisecond
	t.Cleanup(func() { llmHTTPTimeout = oldTimeout })

	cfg := defaultWithLLM()
	cfg.Decide.OpenRouterModel = ""
	cfg.Providers = map[string]config.ProviderConfig{
		"slow": {
			Type:                  config.ProviderTypeOpenAICompat,
			BaseURL:               srv.URL + "/v1",
			InputNanoUSDPerToken:  1000,
			OutputNanoUSDPerToken: 2000,
		},
	}
	cfg.LLM = config.LLM{Provider: "slow", Model: "slow-model"}

	w := &wired{cfg: cfg, stateDir: t.TempDir(), warn: &bytes.Buffer{}}
	prov, err := w.provider(context.Background())
	if err != nil {
		t.Fatalf("provider: %v", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel()
	_, err = prov.Stream(ctx, llm.Request{
		Model: "slow-model",
		Messages: []llm.Message{
			{Role: llm.RoleUser, Content: []llm.ContentBlock{llm.TextBlock{Text: "hi"}}},
		},
		MaxTokens: 32,
	})
	if err == nil {
		t.Fatal("expected timeout error from slow server")
	}
}

func TestConfigModelsAddRemoveCustomProviderAndGeminiEscalationCLI(t *testing.T) {
	cfgPath, _ := setup(t)
	initWithLLM(t, cfgPath)

	// Start from Anthropic with Opus+Sonnet and escalation enabled, then switch
	// to Google AI Studio via CLI without specifying --triage-model.
	if err := config.Update(cfgPath, func(c *config.Config) error {
		c.LLM = config.LLM{
			Provider:              "anthropic",
			Model:                 "claude-opus-5-5",
			TriageModel:           "claude-sonnet-5-5",
			InputNanoUSDPerToken:  4000,
			OutputNanoUSDPerToken: 20000,
		}
		c.Decide.Shadow = ""
		c.Decide.Escalate = &config.Escalate{Enabled: true}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	o, _ := mustCode(t, 0, "config", "models", "--set", "--llm", "gemini", "--model", "gemini-4-hydrogen")
	r := modelsOut(t, o)
	if r.LLM.Provider != "gemini" || r.LLM.Model != "gemini-4-hydrogen" || r.LLM.TriageModel != "gemini-3.8-flash" {
		t.Fatalf("gemini escalation switch = %+v", r.LLM)
	}

	// Add a custom openai_compat provider and select arbitrary model IDs.
	o, _ = mustCode(t, 0, "config", "models",
		"--add-provider", "my-gw",
		"--provider-label", "My GW",
		"--base-url", "https://gw.example.com/v1",
		"--key-env", "MY_GW_KEY",
		"--keychain-service", "my-gw-api-key",
		"--input-price", "1200",
		"--output-price", "4800",
		"--set", "--llm", "my-gw", "--model", "claude-sonnet-4", "--triage-model", "gemini-2.5-flash")
	r = modelsOut(t, o)
	if r.LLM.Provider != "my-gw" || r.LLM.Model != "claude-sonnet-4" || r.LLM.TriageModel != "gemini-2.5-flash" {
		t.Fatalf("custom provider switch = %+v", r.LLM)
	}

	// Reject invalid model ID without mutating config.
	before, _ := os.ReadFile(cfgPath)
	o, _ = mustCode(t, exitRuntime, "config", "models", "--set", "--llm", "my-gw", "--model", "has space")
	if r := modelsOut(t, o); r.Error == "" {
		t.Fatalf("expected error for whitespace model ID, got %+v", r)
	}
	if after, _ := os.ReadFile(cfgPath); !bytes.Equal(before, after) {
		t.Error("invalid model ID mutated config")
	}

	// Switch away and remove custom provider.
	mustCode(t, 0, "config", "models", "--set", "--llm", "gemini", "--model", "gemini-4-hydrogen")
	o, _ = mustCode(t, 0, "config", "models", "--remove-provider", "my-gw")
	r = modelsOut(t, o)
	if _, exists := r.Providers["my-gw"]; exists {
		t.Fatalf("expected my-gw to be removed, still in %+v", r.Providers)
	}
}
