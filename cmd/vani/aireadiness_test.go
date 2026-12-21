package main

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/bharathvbcr/Vani/internal/config"
	"github.com/bharathvbcr/Vani/internal/vault"
)

func TestCheckAIReadinessKeychainAndEnvStates(t *testing.T) {
	cfg := config.Default()
	cfg.LLM = config.LLM{Provider: "gemini", Model: "gemini-4-hydrogen"}

	// 1. VANI_NO_KEYCHAIN=1 skips Keychain lookup and reports keychain_skipped.
	called := 0
	noKeychainGetenv := func(k string) string {
		if k == noKeychainEnv {
			return "1"
		}
		return ""
	}
	r := checkAIReadiness(context.Background(), cfg, noKeychainGetenv, func(context.Context, string) (bool, error) {
		called++
		return true, nil
	})
	if called != 0 {
		t.Fatalf("keychainExists called %d times under %s=1", called, noKeychainEnv)
	}
	if r.Decision.Ready || r.Decision.Status != aiStatusKeychainSkipped || r.Decision.KeychainService != config.KeychainOpenRouter {
		t.Fatalf("decision under noKeychain = %+v", r.Decision)
	}
	if r.LLM.Ready || r.LLM.Status != aiStatusKeychainSkipped || r.LLM.KeychainService != config.KeychainGemini {
		t.Fatalf("llm under noKeychain = %+v", r.LLM)
	}

	// 2. Environment variable wins even when VANI_NO_KEYCHAIN=1, and secret never appears in detail/hint.
	const secretSentinel = "SECRET-SENTINEL-NEVER-IN-OUTPUT"
	envGetenv := func(k string) string {
		switch k {
		case noKeychainEnv:
			return "1"
		case "OPENROUTER_API_KEY", "GOOGLE_API_KEY":
			return secretSentinel
		}
		return ""
	}
	r = checkAIReadiness(context.Background(), cfg, envGetenv, nil)
	if !r.Decision.Ready || r.Decision.Status != aiStatusReady || r.Decision.Source != keyFromEnvironment {
		t.Fatalf("decision with env = %+v", r.Decision)
	}
	if !r.LLM.Ready || r.LLM.Status != aiStatusReady || r.LLM.Source != keyFromEnvironment {
		t.Fatalf("llm with GOOGLE_API_KEY = %+v", r.LLM)
	}
	raw, _ := json.Marshal(r)
	if strings.Contains(string(raw), secretSentinel) {
		t.Fatalf("readiness JSON leaked secret value: %s", raw)
	}

	// 3. Mock Keychain present, absent, timeout, denied, and off-macOS.
	emptyGetenv := func(string) string { return "" }
	cases := []struct {
		name       string
		ok         bool
		err        error
		wantReady  bool
		wantStatus string
		wantSource string
	}{
		{"present", true, nil, true, aiStatusReady, keyFromKeychain},
		{"absent", false, nil, false, aiStatusKeyMissing, ""},
		{"timeout", false, vault.ErrKeychainTimeout, false, aiStatusKeychainUnavailable, ""},
		{"denied", false, vault.ErrKeychainDenied, false, aiStatusKeychainUnavailable, ""},
		{"off-macos", false, vault.ErrNoKeychain, false, aiStatusKeyMissing, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := checkDecisionReadiness(context.Background(), cfg, emptyGetenv, func(context.Context, string) (bool, error) {
				return tc.ok, tc.err
			})
			if got.Ready != tc.wantReady || got.Status != tc.wantStatus || got.Source != tc.wantSource {
				t.Fatalf("%s: got %+v, want ready=%v status=%s source=%s", tc.name, got, tc.wantReady, tc.wantStatus, tc.wantSource)
			}
		})
	}
}

func TestCheckLLMReadinessAnthropicAndEmpty(t *testing.T) {
	emptyGetenv := func(string) string { return "" }

	// Empty LLM -> not_configured.
	cfg := config.Default()
	r := checkLLMReadiness(context.Background(), cfg, emptyGetenv, nil)
	if r.Configured || r.Ready || r.Status != aiStatusNotConfigured {
		t.Fatalf("empty llm = %+v", r)
	}

	// Anthropic without ANTHROPIC_API_KEY -> key_missing with anthropic-account reminder.
	cfg.LLM = config.LLM{Provider: "anthropic", Model: "claude-sonnet-5-5"}
	r = checkLLMReadiness(context.Background(), cfg, emptyGetenv, func(context.Context, string) (bool, error) {
		t.Fatal("anthropic must not query Vani model Keychain directly")
		return false, nil
	})
	if !r.Configured || r.Ready || r.Status != aiStatusKeyMissing {
		t.Fatalf("anthropic unset = %+v", r)
	}
	if !strings.Contains(r.Detail, anthropicAPIKeyEnv) || !strings.Contains(r.Detail, "anthropic-account") {
		t.Fatalf("anthropic detail = %q, want ANTHROPIC_API_KEY and anthropic-account", r.Detail)
	}

	// Anthropic with ANTHROPIC_API_KEY -> ready.
	r = checkLLMReadiness(context.Background(), cfg, func(k string) string {
		if k == anthropicAPIKeyEnv {
			return "test-anthropic-key"
		}
		return ""
	}, nil)
	if !r.Ready || r.Status != aiStatusReady || r.Source != keyFromEnvironment {
		t.Fatalf("anthropic set = %+v", r)
	}
}

func TestConfigCheckReportsAIReadinessAndNotes(t *testing.T) {
	setup(t)
	clearKeys(t)
	t.Setenv(noKeychainEnv, "1")
	mustCode(t, 0, "init")

	// Exit code remains 0 when optional AI keys are absent, and stderr includes concise note.
	out, stderr := mustCode(t, 0, "config", "check", "--json")
	var rep configCheckReply
	if err := json.Unmarshal([]byte(out), &rep); err != nil {
		t.Fatalf("unmarshal config check: %v\n%s", err, out)
	}
	if rep.AIReadiness == nil {
		t.Fatalf("expected ai_readiness in config check --json: %s", out)
	}
	if rep.AIReadiness.Decision.Status != aiStatusKeychainSkipped || rep.AIReadiness.Decision.Ready {
		t.Fatalf("decision readiness = %+v", rep.AIReadiness.Decision)
	}
	if rep.AIReadiness.LLM.Status != aiStatusNotConfigured {
		t.Fatalf("llm readiness = %+v", rep.AIReadiness.LLM)
	}
	if !strings.Contains(stderr, "vani: note:") || !strings.Contains(stderr, "OPENROUTER_API_KEY") || !strings.Contains(stderr, config.KeychainOpenRouter) {
		t.Fatalf("stderr = %q, want vani: note with OPENROUTER_API_KEY and openrouter-api-key", stderr)
	}
}

func TestConfigModelsReportsReadinessAfterSwitch(t *testing.T) {
	cfgPath, _ := setup(t)
	clearKeys(t)
	t.Setenv(noKeychainEnv, "1")
	initWithLLM(t, cfgPath)

	// Switch to subq + gemini without keys -> both report keychain_skipped.
	o, _ := mustCode(t, 0, "config", "models", "--set", "--decision", "subq", "--llm", "gemini", "--model", "gemini-4-hydrogen")
	r := modelsOut(t, o)
	if r.Decision.Readiness == nil || r.Decision.Readiness.Status != aiStatusKeychainSkipped || r.Decision.Readiness.Ready {
		t.Fatalf("decision readiness = %+v", r.Decision.Readiness)
	}
	if r.LLM.Readiness == nil || r.LLM.Readiness.Status != aiStatusKeychainSkipped || r.LLM.Readiness.Ready {
		t.Fatalf("llm readiness = %+v", r.LLM.Readiness)
	}

	// With env keys set -> both report ready.
	t.Setenv("SUBQ_API_KEY", "test-subq")
	t.Setenv("GEMINI_API_KEY", "test-gemini")
	o, _ = mustCode(t, 0, "config", "models")
	r = modelsOut(t, o)
	if r.Decision.Readiness == nil || !r.Decision.Readiness.Ready || r.Decision.Readiness.Source != keyFromEnvironment {
		t.Fatalf("decision ready = %+v", r.Decision.Readiness)
	}
	if r.LLM.Readiness == nil || !r.LLM.Readiness.Ready || r.LLM.Readiness.Source != keyFromEnvironment {
		t.Fatalf("llm ready = %+v", r.LLM.Readiness)
	}
}

func TestAutofillProbeManviChecksLLMCredentials(t *testing.T) {
	cfgPath, _ := setup(t)
	clearKeys(t)
	t.Setenv(noKeychainEnv, "1")
	initWithLLM(t, cfgPath)

	probeManvi := func() autofillProbeRow {
		t.Helper()
		stdout, _ := mustCode(t, 0, "autofill", "--probe")
		var out struct {
			Providers []autofillProbeRow `json:"providers"`
		}
		if err := json.Unmarshal([]byte(stdout), &out); err != nil {
			t.Fatalf("unmarshal probe: %v\n%s", err, stdout)
		}
		for _, p := range out.Providers {
			if p.Name == config.AutofillManvi {
				return p
			}
		}
		t.Fatalf("manvi row missing in %+v", out.Providers)
		return autofillProbeRow{}
	}

	// Missing credentials under VANI_NO_KEYCHAIN=1 -> available: false with actionable detail.
	row := probeManvi()
	if row.Available || !strings.Contains(row.Detail, "GEMINI_API_KEY") {
		t.Fatalf("manvi missing creds = %+v, want available=false naming GEMINI_API_KEY", row)
	}

	// With env var set -> available: true.
	t.Setenv("GEMINI_API_KEY", "test-gemini")
	row = probeManvi()
	if !row.Available {
		t.Fatalf("manvi with env = %+v, want available=true", row)
	}

	// With env unset and mock Keychain item present (VANI_NO_KEYCHAIN unset) -> available: true.
	t.Setenv("GEMINI_API_KEY", "")
	t.Setenv(noKeychainEnv, "")
	oldExists := keychainExists
	t.Cleanup(func() { keychainExists = oldExists })
	keychainExists = func(_ context.Context, svc string) (bool, error) {
		return svc == config.KeychainGemini, nil
	}
	row = probeManvi()
	if !row.Available {
		t.Fatalf("manvi with keychain = %+v, want available=true", row)
	}

	// Mock Keychain denied -> available: false.
	keychainExists = func(context.Context, string) (bool, error) {
		return false, errors.New("denied")
	}
	row = probeManvi()
	if row.Available {
		t.Fatalf("manvi with denied keychain = %+v, want available=false", row)
	}
}

func TestOnboardProviderFlagsAndAIReadiness(t *testing.T) {
	cfgPath, _ := setup(t)
	clearKeys(t)
	t.Setenv(noKeychainEnv, "1")
	oldTTY := onboardIsTTY
	t.Cleanup(func() { onboardIsTTY = oldTTY })
	onboardIsTTY = func() bool { return false }

	// Raw API key flags must never be accepted.
	mustCode(t, exitUsage, "onboard", "--skip-board", "--skip-fetch", "--api-key", "sk-nope")
	// --llm-model without --llm is a usage error.
	mustCode(t, exitUsage, "onboard", "--skip-board", "--skip-fetch", "--llm-model", "gemini-4-hydrogen")

	// Non-interactive provider selection applies cleanly and reports ai_readiness.
	out, _ := mustCode(t, 0, "onboard",
		"--json",
		"--skip-board",
		"--skip-fetch",
		"--decision", "subq",
		"--llm", "gemini",
		"--llm-model", "gemini-4-hydrogen",
	)
	var rep onboardReply
	if err := json.Unmarshal([]byte(out), &rep); err != nil {
		t.Fatalf("unmarshal onboard: %v\n%s", err, out)
	}
	if rep.DecisionProvider != "subq" || rep.LLMProvider != "gemini" || rep.AIReadiness == nil {
		t.Fatalf("onboard reply = %+v", rep)
	}
	if rep.AIReadiness.Decision.Status != aiStatusKeychainSkipped || rep.AIReadiness.LLM.Status != aiStatusKeychainSkipped {
		t.Fatalf("onboard ai_readiness = %+v", rep.AIReadiness)
	}
	cfg, err := config.Load(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Decide.Provider != "subq" || cfg.LLM.Provider != "gemini" || cfg.LLM.Model != "gemini-4-hydrogen" {
		t.Fatalf("saved config = %+v %+v", cfg.Decide, cfg.LLM)
	}
}

func TestOnboardInteractiveTTYProviderSelection(t *testing.T) {
	cfgPath, _ := setup(t)
	clearKeys(t)
	t.Setenv(noKeychainEnv, "1")
	oldTTY, oldIn := onboardIsTTY, onboardInput
	t.Cleanup(func() { onboardIsTTY, onboardInput = oldTTY, oldIn })
	onboardIsTTY = func() bool { return true }
	// Blank board ATS, blank target_summary, decision=subq, llm=anthropic.
	onboardInput = strings.NewReader("\n\nsubq\nanthropic\n")

	out, _ := mustCode(t, 0, "onboard", "--skip-fetch")
	if !strings.Contains(out, "AI decision:") || !strings.Contains(out, "AI llm:") || !strings.Contains(out, "SUBQ_API_KEY") {
		t.Fatalf("stdout = %q, want Step 4 AI readiness lines", out)
	}
	cfg, err := config.Load(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Decide.Provider != "subq" || cfg.LLM.Provider != "anthropic" || cfg.LLM.Model == "" {
		t.Fatalf("saved config = %+v %+v", cfg.Decide, cfg.LLM)
	}
}
