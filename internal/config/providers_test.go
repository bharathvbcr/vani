package config

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
)

func TestOpenAICompatAndOpenRouterCrossProviderModels(t *testing.T) {
	// Custom openai_compat provider routing claude-* and gemini-* without prefix errors.
	c := liveShape(t)
	c.Providers = map[string]ProviderConfig{
		"gateway": {
			Type:                  ProviderTypeOpenAICompat,
			Label:                 "My Gateway",
			BaseURL:               "https://gateway.example.com/v1",
			KeyEnvs:               []string{"GATEWAY_API_KEY"},
			KeychainService:       "gateway-api-key",
			InputNanoUSDPerToken:  1200,
			OutputNanoUSDPerToken: 6000,
		},
	}
	c.AllowedHosts = append(c.AllowedHosts, "gateway.example.com")
	c.LLM = LLM{
		Provider:    "gateway",
		Model:       "claude-sonnet-4",
		TriageModel: "gemini-2.5-flash",
	}
	if err := c.Validate(); err != nil {
		t.Fatalf("custom openai_compat failed validation: %v", err)
	}
	in, out, err := c.LLMPrices()
	if err != nil || in != 1200 || out != 6000 {
		t.Fatalf("LLMPrices = (%d, %d, %v), want (1200, 6000, nil)", in, out, err)
	}

	// Built-in openrouter provider also routes cross-provider model IDs.
	c2 := liveShape(t)
	if err := c2.ApplyModelSelection(ModelSelection{
		LLMProvider: "openrouter",
		Model:       "claude-opus-4",
		TriageModel: "gemini-2.5-flash",
	}); err != nil {
		t.Fatalf("openrouter selection failed: %v", err)
	}
	if err := c2.Validate(); err != nil {
		t.Fatalf("openrouter validation failed: %v", err)
	}
}

func TestGeminiCustomBaseURLEnforcesAllowedHosts(t *testing.T) {
	c := liveShape(t)
	c.Providers = map[string]ProviderConfig{
		"gemini": {
			Type:    ProviderTypeGemini,
			BaseURL: "https://gemini-proxy.example.com/v1beta",
		},
	}
	c.LLM = LLM{
		Provider: "gemini",
		Model:    "gemini-4-hydrogen",
	}
	if !slices.Contains(c.RequiredHosts(), "gemini-proxy.example.com") {
		t.Fatalf("RequiredHosts = %v, want gemini-proxy.example.com", c.RequiredHosts())
	}
	if err := c.Validate(); err == nil || !strings.Contains(err.Error(), "allowed_hosts is missing: gemini-proxy.example.com") {
		t.Fatalf("expected missing allowed_hosts error, got %v", err)
	}
	c.AllowedHosts = append(c.AllowedHosts, "gemini-proxy.example.com")
	if err := c.Validate(); err != nil {
		t.Fatalf("expected valid config after allowing host, got %v", err)
	}
}

func TestGeminiSwitchSucceedsWithEscalationAndDropCandidateShadow(t *testing.T) {
	// Scenario 1: decide.escalate.enabled = true
	c := liveShape(t)
	c.Decide.Shadow = ""
	c.Decide.Escalate = &Escalate{Enabled: true}
	if err := c.ApplyModelSelection(ModelSelection{
		LLMProvider: "gemini",
		Model:       "gemini-4-hydrogen",
	}); err != nil {
		t.Fatalf("ApplyModelSelection with escalate: %v", err)
	}
	if c.LLM.TriageModel == "" || c.LLM.TriageModel == c.LLM.Model {
		t.Fatalf("expected distinct triage model, got model=%q triage=%q", c.LLM.Model, c.LLM.TriageModel)
	}
	if err := c.Validate(); err != nil {
		t.Fatalf("Validate with escalate failed: %v", err)
	}

	// Scenario 2: decide.shadow = "llm" with shadow_mode = "drop_candidates"
	c2 := liveShape(t)
	c2.Decide.Shadow = "llm"
	c2.Decide.ShadowMode = ShadowModeDropCandidates
	if err := c2.ApplyModelSelection(ModelSelection{
		LLMProvider: "gemini",
		Model:       "gemini-4-hydrogen",
	}); err != nil {
		t.Fatalf("ApplyModelSelection with drop_candidates shadow: %v", err)
	}
	if c2.LLM.TriageModel == "" || c2.LLM.TriageModel == c2.LLM.Model {
		t.Fatalf("expected distinct triage model for shadow, got model=%q triage=%q", c2.LLM.Model, c2.LLM.TriageModel)
	}
	if err := c2.Validate(); err != nil {
		t.Fatalf("Validate with drop_candidates shadow failed: %v", err)
	}
}

func TestApplyModelSelectionAcceptsArbitraryValidModelIDsAndRejectsBadOnes(t *testing.T) {
	c := liveShape(t)
	if err := c.ApplyModelSelection(ModelSelection{
		LLMProvider:   "openrouter",
		Model:         "meta-llama/llama-4-maverick:free",
		TriageModel:   "qwen/qwen3-32b",
		InputNanoUSD:  500,
		OutputNanoUSD: 1500,
	}); err != nil {
		t.Fatalf("arbitrary valid model IDs rejected: %v", err)
	}
	if c.LLM.Model != "meta-llama/llama-4-maverick:free" || c.LLM.TriageModel != "qwen/qwen3-32b" ||
		c.LLM.InputNanoUSDPerToken != 500 || c.LLM.OutputNanoUSDPerToken != 1500 {
		t.Fatalf("unexpected llm state: %+v", c.LLM)
	}
	if err := c.Validate(); err != nil {
		t.Fatalf("Validate failed: %v", err)
	}

	for _, bad := range []string{"", "bad model", "bad\tmodel", "bad\nmodel", strings.Repeat("x", MaxModelName+1)} {
		c2 := liveShape(t)
		if err := c2.ApplyModelSelection(ModelSelection{LLMProvider: "openrouter", Model: bad}); err == nil {
			t.Errorf("bad model %q was accepted", bad)
		}
		if bad != "" {
			if err := c2.ApplyModelSelection(ModelSelection{LLMProvider: "openrouter", Model: "ok-model", TriageModel: bad}); err == nil {
				t.Errorf("bad triage model %q was accepted", bad)
			}
		}
	}
}

func TestAdversarialProviderConfigsRejected(t *testing.T) {
	cases := []struct {
		name    string
		mutate  func(*Config)
		wantErr string
	}{
		{
			name: "unknown provider type",
			mutate: func(c *Config) {
				c.Providers = map[string]ProviderConfig{
					"custom": {Type: "grpc_magic", BaseURL: "https://example.com/v1"},
				}
			},
			wantErr: `providers.custom.type "grpc_magic"`,
		},
		{
			name: "missing base_url on custom openai_compat",
			mutate: func(c *Config) {
				c.Providers = map[string]ProviderConfig{
					"custom": {Type: ProviderTypeOpenAICompat},
				}
			},
			wantErr: "providers.custom.base_url is required",
		},
		{
			name: "non-HTTPS remote base_url",
			mutate: func(c *Config) {
				c.Providers = map[string]ProviderConfig{
					"custom": {Type: ProviderTypeOpenAICompat, BaseURL: "http://remote.example.com/v1"},
				}
			},
			wantErr: "must use https",
		},
		{
			name: "credentials in base_url",
			mutate: func(c *Config) {
				c.Providers = map[string]ProviderConfig{
					"custom": {Type: ProviderTypeOpenAICompat, BaseURL: "https://user:secret@remote.example.com/v1"},
				}
			},
			wantErr: "must not carry credentials",
		},
		{
			name: "missing allowed_hosts for custom openai_compat",
			mutate: func(c *Config) {
				c.Providers = map[string]ProviderConfig{
					"custom": {
						Type:                  ProviderTypeOpenAICompat,
						BaseURL:               "https://unlisted.example.com/v1",
						InputNanoUSDPerToken:  1000,
						OutputNanoUSDPerToken: 2000,
					},
				}
				c.LLM = LLM{Provider: "custom", Model: "model-a"}
			},
			wantErr: "allowed_hosts is missing: unlisted.example.com",
		},
		{
			name: "missing pricing on custom model",
			mutate: func(c *Config) {
				c.Providers = map[string]ProviderConfig{
					"custom": {
						Type:    ProviderTypeOpenAICompat,
						BaseURL: "https://priced.example.com/v1",
					},
				}
				c.AllowedHosts = append(c.AllowedHosts, "priced.example.com")
				c.LLM = LLM{Provider: "custom", Model: "unpriced-model"}
			},
			wantErr: "needs input_nano_usd_per_token and output_nano_usd_per_token",
		},
		{
			name: "anthropic-api-key forbidden as keychain_service",
			mutate: func(c *Config) {
				c.Providers = map[string]ProviderConfig{
					"custom": {
						Type:            ProviderTypeOpenAICompat,
						BaseURL:         "https://gw.example.com/v1",
						KeychainService: "anthropic-api-key",
					},
				}
			},
			wantErr: "anthropic-api-key is reserved",
		},
		{
			name: "decisions provider cannot be used as llm.provider",
			mutate: func(c *Config) {
				c.LLM = LLM{Provider: "subq", Model: "subq-snap-1.2", InputNanoUSDPerToken: 100, OutputNanoUSDPerToken: 100}
			},
			wantErr: `cannot serve language-model requests`,
		},
		{
			name: "invalid env var name",
			mutate: func(c *Config) {
				c.Providers = map[string]ProviderConfig{
					"custom": {
						Type:    ProviderTypeOpenAICompat,
						BaseURL: "https://gw.example.com/v1",
						KeyEnvs: []string{"BAD ENV NAME"},
					},
				}
			},
			wantErr: "not a valid environment variable name",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			c := liveShape(t)
			tc.mutate(&c)
			err := c.Validate()
			if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("Validate() = %v, want substring %q", err, tc.wantErr)
			}
		})
	}
}

func TestLoopbackBaseURLAllowedForTests(t *testing.T) {
	c := liveShape(t)
	c.Providers = map[string]ProviderConfig{
		"localgw": {
			Type:                  ProviderTypeOpenAICompat,
			BaseURL:               "http://127.0.0.1:11434/v1",
			InputNanoUSDPerToken:  100,
			OutputNanoUSDPerToken: 200,
		},
	}
	c.LLM = LLM{Provider: "localgw", Model: "qwen3:8b"}
	if err := c.Validate(); err != nil {
		t.Fatalf("loopback base_url rejected: %v", err)
	}
}

func TestLegacyConfigOmitsProvidersAndStrictDecodeStillEnforced(t *testing.T) {
	c, err := Parse([]byte(renamedConfig))
	if err != nil {
		t.Fatalf("legacy Parse failed: %v", err)
	}
	if err := c.Validate(); err != nil {
		t.Fatalf("legacy Validate failed: %v", err)
	}
	if c.Providers != nil {
		t.Fatalf("expected nil Providers on legacy config, got %+v", c.Providers)
	}
	raw, err := json.Marshal(c)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), `"providers"`) {
		t.Fatalf("legacy config unexpectedly marshaled providers key: %s", raw)
	}

	// Unknown field inside providers.<id> must fail strict decoding.
	badJSON := `{"version":1,"providers":{"gw":{"type":"openai_compat","base_url":"https://gw.example.com/v1","api_key":"secret"}}}`
	if _, err := Parse([]byte(badJSON)); err == nil || !strings.Contains(err.Error(), "unknown field") {
		t.Fatalf("expected strictDecode error on unknown api_key field, got %v", err)
	}
}

// TestAProviderCannotTakeABuiltinsKey: a provider the owner adds never reads the variable or the
// Keychain item that holds a built-in provider's key, by name or by accident.
func TestAProviderCannotTakeABuiltinsKey(t *testing.T) {
	for name, tc := range map[string]struct {
		id string
		p  ProviderConfig
	}{
		"Claude's variable":     {"gw", ProviderConfig{KeyEnvs: []string{"GW_API_KEY", "ANTHROPIC_API_KEY"}}},
		"OpenRouter's variable": {"gw", ProviderConfig{KeyEnvs: []string{"OPENROUTER_API_KEY"}}},
		"Gemini's second":       {"google", ProviderConfig{KeychainService: "google-api-key"}},
		"SubQ's item":           {"gw", ProviderConfig{KeychainService: KeychainSubQ}},
		"the configured one":    {"gw", ProviderConfig{KeyEnvs: []string{"MY_OR_KEY"}}},
	} {
		c := Default()
		c.Decide.OpenRouterKeyEnv = "MY_OR_KEY"
		tc.p.BaseURL = "https://gw.example.com/v1"
		if err := c.UpsertProvider(tc.id, tc.p); err == nil {
			t.Errorf("%s: saved", name)
		}
		if _, saved := c.Providers[tc.id]; saved || slices.Contains(c.AllowedHosts, "gw.example.com") {
			t.Errorf("%s: a refused provider changed the config", name)
		}
	}
	c := Default()
	if err := c.UpsertProvider("gw", ProviderConfig{BaseURL: "https://gw.example.com/v1", KeychainService: "gw-api-key"}); err != nil {
		t.Errorf("its own names: %v", err)
	}
	if err := c.UpsertProvider("openrouter", ProviderConfig{KeyEnvs: []string{"OPENROUTER_API_KEY"}}); err != nil {
		t.Errorf("a built-in's own override: %v", err)
	}
}
