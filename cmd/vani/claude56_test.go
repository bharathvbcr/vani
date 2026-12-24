package main

import (
	"bytes"
	"context"
	"encoding/json/v2"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/bharathvbcr/Manvi/manvi/llm/budget"
	"github.com/bharathvbcr/Vani/internal/config"
)

// Choosing Claude with no models named gives the triage tier Sonnet 5.6, and both
// 5.6 models are asked at low effort: they think at "medium" when none is sent,
// which would spend the token budget of a short triage answer.
func TestClaude56IsAskedAtLowEffort(t *testing.T) {
	clearKeys(t)
	t.Setenv("ANTHROPIC_API_KEY", "test-not-a-real-key")
	type wire struct {
		Model        string   `json:"model"`
		Temperature  *float64 `json:"temperature"`
		OutputConfig struct {
			Effort string `json:"effort"`
		} `json:"output_config"`
	}
	var got []wire
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req wire
		if err := json.UnmarshalRead(r.Body, &req); err != nil {
			t.Errorf("request: %v", err)
		}
		got = append(got, req)
		http.Error(w, `{"type":"error","error":{"type":"invalid_request_error","message":"stop here"}}`, http.StatusBadRequest)
	}))
	t.Cleanup(srv.Close)

	cfg := defaultWithLLM()
	cfg.Decide.OpenRouterModel = ""
	on := true
	cfg.Decide.Escalate = &config.Escalate{Enabled: on}
	cfg.Providers = map[string]config.ProviderConfig{"anthropic": {BaseURL: srv.URL}}
	if err := cfg.ApplyModelSelection(config.ModelSelection{LLMProvider: "anthropic", Model: "claude-opus-5-6"}); err != nil {
		t.Fatalf("select: %v", err)
	}
	if cfg.LLM.TriageModel != "claude-sonnet-5-6" {
		t.Fatalf("triage model %q, want claude-sonnet-5-6", cfg.LLM.TriageModel)
	}
	w := &wired{cfg: cfg, stateDir: t.TempDir(), warn: &bytes.Buffer{}}
	p, err := w.provider(context.Background())
	if err != nil {
		t.Fatalf("provider: %v", err)
	}
	for _, model := range []string{"claude-opus-5-6", "claude-sonnet-5-6"} {
		got = nil
		if err := askOnce(t, p, model); err == nil {
			t.Fatalf("%s: the 400 was swallowed", model)
		}
		if len(got) == 0 {
			t.Fatalf("%s: never sent", model)
		}
		if r := got[0]; r.Model != model || r.OutputConfig.Effort != "low" || r.Temperature != nil {
			t.Errorf("%s was asked as %+v", model, r)
		}
	}
}

// Sonnet 5.6 is metered at its own price beside an Opus llm.model, whether or not
// the linked Manvi prices it, and an id nobody prices still falls back to the
// configured (higher) rates.
func TestClaude56IsMeteredAtItsOwnPrice(t *testing.T) {
	cfg := config.Config{LLM: config.LLM{Provider: "anthropic", Model: "claude-opus-5-6", TriageModel: "claude-sonnet-5-6",
		InputNanoUSDPerToken: 4000, OutputNanoUSDPerToken: 20000}}
	for model, want := range map[string]budget.Rates{
		"claude-opus-5-6":   {Input: 4000, Output: 20000, CacheWrite: 5000, CacheRead: 200},
		"claude-sonnet-5-6": {Input: 2000, Output: 10000, CacheWrite: 2500, CacheRead: 100},
		unseenClaude:        {Input: 4000, Output: 20000, CacheWrite: 5000, CacheRead: 200},
	} {
		p, _, _, err := resolvePrices(cfg, model)
		if err != nil || p.Rates != want {
			t.Errorf("%s: %+v, %v; want %+v", model, p.Rates, err, want)
		}
	}
	if _, ok := claudePresetPrices("gw", "claude-sonnet-5-6"); ok {
		t.Error("another provider's model was priced from Anthropic's presets")
	}
}
