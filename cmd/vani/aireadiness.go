package main

import (
	"context"
	"errors"
	"fmt"
	"os/user"
	"slices"
	"strings"

	"github.com/bharathvbcr/Vani/internal/agentcli"
	"github.com/bharathvbcr/Vani/internal/config"
	"github.com/bharathvbcr/Vani/internal/vault"
)

// Readiness statuses reported by checkAIReadiness.
const (
	aiStatusReady               = "ready"
	aiStatusKeyMissing          = "key_missing"
	aiStatusNotConfigured       = "not_configured"
	aiStatusKeychainSkipped     = "keychain_skipped"
	aiStatusKeychainUnavailable = "keychain_unavailable"
	aiStatusCLIMissing          = "cli_missing"
)

// anthropicAPIKeyEnv is the environment variable Manvi reads for Anthropic when
// not launched through anthropic-account.
const anthropicAPIKeyEnv = "ANTHROPIC_API_KEY"

// keychainExists checks whether a login Keychain item exists using a
// metadata-only lookup (without -w). A variable so tests replace it: no test
// may run the real security(1).
var keychainExists = func(ctx context.Context, service string) (bool, error) {
	u, err := user.Current()
	if err != nil {
		return false, err
	}
	ctx, cancel := context.WithTimeout(ctx, vault.ModelKeyTimeout)
	defer cancel()
	return vault.New().ModelKeyExists(ctx, service, u.Username)
}

// aiComponentReadiness reports non-interactive credential or CLI readiness for
// one AI subsystem (decision model, language model, or autofill). It names
// environment variables and Keychain services only; never a secret value.
type aiComponentReadiness struct {
	Configured      bool     `json:"configured"`
	Ready           bool     `json:"ready"`
	Status          string   `json:"status"`
	Provider        string   `json:"provider,omitempty"`
	Model           string   `json:"model,omitempty"`
	Source          string   `json:"source,omitempty"`
	KeyEnvs         []string `json:"key_envs,omitempty"`
	KeychainService string   `json:"keychain_service,omitempty"`
	Detail          string   `json:"detail,omitempty"`
	Hint            string   `json:"hint,omitempty"`
}

// aiReadiness aggregates readiness across the three AI surfaces configured in
// config.json: decide, llm, and autofill.
type aiReadiness struct {
	Decision aiComponentReadiness `json:"decision"`
	LLM      aiComponentReadiness `json:"llm"`
	Autofill aiComponentReadiness `json:"autofill"`
}

// checkAIReadiness inspects cfg.Decide, cfg.LLM, and cfg.Autofill without
// making network calls or reading secret values.
func checkAIReadiness(
	ctx context.Context,
	cfg config.Config,
	getenv func(string) string,
	exists func(context.Context, string) (bool, error),
) aiReadiness {
	dec := checkDecisionReadiness(ctx, cfg, getenv, exists)
	llmR := checkLLMReadiness(ctx, cfg, getenv, exists)
	af := checkAutofillReadiness(cfg, llmR, getenv)
	return aiReadiness{
		Decision: dec,
		LLM:      llmR,
		Autofill: af,
	}
}

func checkDecisionReadiness(
	ctx context.Context,
	cfg config.Config,
	getenv func(string) string,
	exists func(context.Context, string) (bool, error),
) aiComponentReadiness {
	providerID := cfg.Decide.ProviderID()
	if !cfg.DecisionConfigured() {
		return aiComponentReadiness{
			Configured: false,
			Ready:      false,
			Status:     aiStatusNotConfigured,
			Provider:   providerID,
			Detail:     "no decision model configured",
		}
	}
	model := cfg.DecisionModel()
	envs := slices.Clone(cfg.DecisionKeyEnvs())
	var service string
	if p, ok := cfg.LookupDecisionProvider(cfg.Decide.Provider); ok {
		service = p.KeychainService
	}
	return checkKeyedComponent(ctx, "decision", providerID, model, envs, service, getenv, exists)
}

func checkLLMReadiness(
	ctx context.Context,
	cfg config.Config,
	getenv func(string) string,
	exists func(context.Context, string) (bool, error),
) aiComponentReadiness {
	provider := strings.TrimSpace(cfg.LLM.Provider)
	model := strings.TrimSpace(cfg.LLM.Model)
	if provider == "" || model == "" {
		return aiComponentReadiness{
			Configured: false,
			Ready:      false,
			Status:     aiStatusNotConfigured,
			Provider:   provider,
			Model:      model,
			Detail:     "no llm.provider and llm.model configured (optional; needed for drafts, doctor, and manvi autofill)",
			Hint:       "vani config models --set --llm anthropic --model claude-sonnet-5-6",
		}
	}
	p, ok := cfg.LookupLLMProvider(provider)
	switch {
	case !ok:
		return aiComponentReadiness{
			Configured: true,
			Ready:      false,
			Status:     aiStatusKeyMissing,
			Provider:   provider,
			Model:      model,
			Detail:     fmt.Sprintf("unknown llm provider %q", provider),
		}
	case p.KeychainService == "" && len(p.KeyEnvs) == 0 && p.Type != config.ProviderTypeAnthropic:
		return aiComponentReadiness{
			Configured: true,
			Ready:      true,
			Status:     aiStatusReady,
			Provider:   provider,
			Model:      model,
			Detail:     p.Label + " takes no API key",
		}
	case p.KeychainService != "" || len(p.KeyEnvs) > 0:
		return checkKeyedComponent(ctx, "llm", provider, model, p.KeyEnvs, p.KeychainService, getenv, exists)
	}
	r := aiComponentReadiness{
		Configured: true,
		Provider:   provider,
		Model:      model,
		KeyEnvs:    []string{anthropicAPIKeyEnv},
	}
	if strings.TrimSpace(getenv(anthropicAPIKeyEnv)) != "" {
		r.Ready = true
		r.Status = aiStatusReady
		r.Source = keyFromEnvironment
		r.Detail = anthropicAPIKeyEnv + " is set"
		return r
	}
	r.Status = aiStatusKeyMissing
	r.Detail = fmt.Sprintf("%s is unset; set %s or run through anthropic-account", anthropicAPIKeyEnv, anthropicAPIKeyEnv)
	r.Hint = "export " + anthropicAPIKeyEnv + "=... (or launch through anthropic-account)"
	return r
}

func checkAutofillReadiness(
	cfg config.Config,
	llmR aiComponentReadiness,
	getenv func(string) string,
) aiComponentReadiness {
	provider := cfg.Autofill.EffectiveProvider()
	if provider == config.AutofillManvi {
		r := aiComponentReadiness{
			Configured:      llmR.Configured,
			Ready:           llmR.Ready,
			Status:          llmR.Status,
			Provider:        provider,
			Model:           strings.TrimSpace(cfg.LLM.Model),
			Source:          llmR.Source,
			KeyEnvs:         slices.Clone(llmR.KeyEnvs),
			KeychainService: llmR.KeychainService,
			Detail:          llmR.Detail,
			Hint:            llmR.Hint,
		}
		if !llmR.Configured {
			r.Detail = "no llm.provider and llm.model in the config"
		} else if llmR.Ready {
			r.Detail = "Manvi " + cfg.LLM.Provider + ", metered by the llm daily cap"
		}
		return r
	}
	explicit, model := cfg.Autofill.ClaudePath, cfg.Autofill.EffectiveClaudeModel()
	if provider == config.AutofillAntigravity {
		explicit, model = cfg.Autofill.AntigravityPath, cfg.Autofill.AntigravityModel
	}
	home, _ := autofillHome()
	if _, err := agentcli.Resolve(provider, config.ExpandHome(explicit, home), home, getenv); err != nil {
		return aiComponentReadiness{
			Configured: true,
			Ready:      false,
			Status:     aiStatusCLIMissing,
			Provider:   provider,
			Model:      model,
			Detail:     err.Error(),
		}
	}
	return aiComponentReadiness{
		Configured: true,
		Ready:      true,
		Status:     aiStatusReady,
		Provider:   provider,
		Model:      model,
		Source:     "cli",
		Detail:     "uses your local CLI login",
	}
}

func checkKeyedComponent(
	ctx context.Context,
	role, provider, model string,
	envs []string,
	service string,
	getenv func(string) string,
	exists func(context.Context, string) (bool, error),
) aiComponentReadiness {
	r := aiComponentReadiness{
		Configured:      true,
		Provider:        provider,
		Model:           model,
		KeyEnvs:         envs,
		KeychainService: service,
	}
	for _, name := range envs {
		if strings.TrimSpace(getenv(name)) != "" {
			r.Ready = true
			r.Status = aiStatusReady
			r.Source = keyFromEnvironment
			r.Detail = name + " is set"
			return r
		}
	}
	r.Hint = keySetupHint(envs, service)
	if strings.TrimSpace(getenv(noKeychainEnv)) != "" {
		r.Status = aiStatusKeychainSkipped
		r.Detail = formatMissingKeyDetail(envs, service, noKeychainEnv+" is set so the login Keychain was not checked")
		return r
	}
	if service != "" && exists != nil {
		ok, err := exists(ctx, service)
		switch {
		case err == nil && ok:
			r.Ready = true
			r.Status = aiStatusReady
			r.Source = keyFromKeychain
			r.Detail = fmt.Sprintf("login Keychain item %q exists (not read)", service)
			r.Hint = ""
			return r
		case err == nil && !ok:
			r.Status = aiStatusKeyMissing
			r.Detail = formatMissingKeyDetail(envs, service, fmt.Sprintf("login Keychain item %q not found", service))
			return r
		case errors.Is(err, vault.ErrNoKeychain):
			r.Status = aiStatusKeyMissing
			r.Detail = formatMissingKeyDetail(envs, "", "no macOS Keychain on this platform")
			return r
		default:
			r.Status = aiStatusKeychainUnavailable
			r.Detail = formatMissingKeyDetail(envs, service, fmt.Sprintf("login Keychain item %q could not be checked: %s", service, keychainFailure(err)))
			return r
		}
	}
	r.Status = aiStatusKeyMissing
	r.Detail = formatMissingKeyDetail(envs, service, role+" key is unset")
	return r
}

func formatMissingKeyDetail(envs []string, service, why string) string {
	var parts []string
	if len(envs) > 0 {
		parts = append(parts, strings.Join(envs, " or ")+" is unset")
	}
	if why != "" {
		parts = append(parts, why)
	} else if service != "" {
		parts = append(parts, fmt.Sprintf("login Keychain item %q not found", service))
	}
	return strings.Join(parts, "; ")
}

func keySetupHint(envs []string, service string) string {
	var parts []string
	if len(envs) > 0 {
		parts = append(parts, "export "+envs[0]+"=...")
	}
	if service != "" {
		parts = append(parts, fmt.Sprintf(`security add-generic-password -U -a "$USER" -s %s -w`, service))
	}
	return strings.Join(parts, " or ")
}

// aiReadinessNotes returns concise `vani: note:` messages (without the prefix)
// for configured AI providers whose credentials are missing or unchecked.
func aiReadinessNotes(r aiReadiness) []string {
	var notes []string
	if r.Decision.Configured && !r.Decision.Ready {
		notes = append(notes, formatComponentNote("decision model", r.Decision))
	}
	if r.LLM.Configured && !r.LLM.Ready {
		notes = append(notes, formatComponentNote("language model", r.LLM))
	}
	if r.Autofill.Provider == config.AutofillManvi && !r.Autofill.Ready && !r.LLM.Configured {
		notes = append(notes, fmt.Sprintf("autofill.provider is %q but no llm.provider and llm.model are configured", config.AutofillManvi))
	}
	return notes
}

func formatComponentNote(label string, c aiComponentReadiness) string {
	name := c.Provider
	if c.Model != "" {
		name += " (" + c.Model + ")"
	}
	var b strings.Builder
	fmt.Fprintf(&b, "%s %s: %s", label, name, c.Detail)
	if c.Hint != "" {
		fmt.Fprintf(&b, "; fix: %s", c.Hint)
	}
	return b.String()
}
