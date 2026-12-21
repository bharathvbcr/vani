package main

import (
	"context"
	"os"
	"strings"

	"github.com/bharathvbcr/Vani/internal/config"
)

// modelsReply is the one JSON object `vani config models` writes: what the
// config chooses now and every choice the Mac app's switch may offer, so the
// app never keeps its own copy of the provider tables. It names Keychain
// items and variables, never a key.
type modelsReply struct {
	Decision  decisionModels                   `json:"decision"`
	LLM       llmModels                        `json:"llm"`
	Autofill  *aiComponentReadiness            `json:"autofill,omitempty"`
	Providers map[string]config.ProviderConfig `json:"providers,omitempty"`
	failure
}

type decisionModels struct {
	Provider  string                `json:"provider"`
	Model     string                `json:"model"`
	Choices   []decisionChoice      `json:"choices"`
	Readiness *aiComponentReadiness `json:"readiness,omitempty"`
}

type decisionChoice struct {
	ID              string   `json:"id"`
	Label           string   `json:"label"`
	Model           string   `json:"model"`
	Host            string   `json:"host"`
	KeychainService string   `json:"keychain_service"`
	KeyEnvs         []string `json:"key_envs"`
}

type llmModels struct {
	Provider      string                     `json:"provider"`
	Model         string                     `json:"model"`
	TriageModel   string                     `json:"triage_model"`
	InputNanoUSD  int64                      `json:"input_nano_usd_per_token,omitempty"`
	OutputNanoUSD int64                      `json:"output_nano_usd_per_token,omitempty"`
	Choices       []config.LLMProviderChoice `json:"choices"`
	Readiness     *aiComponentReadiness      `json:"readiness,omitempty"`
}

// cmdConfigModels prints the model switch's state, or with --set /
// --add-provider / --remove-provider applies changes in one locked, validated
// write: a refused change leaves the file unchanged. It is how the Mac app's
// Settings switches models and manages custom providers. Keys never pass
// through here: the app keeps them in the login Keychain.
func (e *env) cmdConfigModels(args []string) error {
	fs := e.newFlags("config models")
	set := fs.Bool("set", false, "apply the selection below and save the config")
	decision := fs.String("decision", "", "decision model provider: openrouter, subq, gemini or a custom decisions provider")
	llmProvider := fs.String("llm", "", "llm provider id (with --model)")
	model := fs.String("model", "", "the llm model for drafts and the rest (llm.model)")
	triage := fs.String("triage-model", "", "the llm model for triage (llm.triage_model); empty means --model or a distinct triage preset when escalation is enabled")
	inputPrice := fs.Int64("input-price", 0, "conservative input price in nano-USD per token (for custom models or providers)")
	outputPrice := fs.Int64("output-price", 0, "conservative output price in nano-USD per token (for custom models or providers)")
	addProvider := fs.String("add-provider", "", "add or update a provider entry under providers.<id>")
	removeProvider := fs.String("remove-provider", "", "remove a provider entry from providers.<id>")
	providerType := fs.String("provider-type", "", "provider type for --add-provider (default openai_compat)")
	providerLabel := fs.String("provider-label", "", "display label for --add-provider")
	baseURL := fs.String("base-url", "", "API root URL for --add-provider")
	keyEnv := fs.String("key-env", "", "comma-separated key environment variable names for --add-provider")
	keychainSvc := fs.String("keychain-service", "", "login Keychain service name (<slug>-api-key) for --add-provider")
	defaultModel := fs.String("default-model", "", "default model id for --add-provider")
	if err := parse(fs, args); err != nil {
		return err
	}
	if *addProvider != "" && *removeProvider != "" {
		return usagef("config models: --add-provider and --remove-provider are exclusive")
	}
	hasProviderFlags := *providerType != "" || *providerLabel != "" || *baseURL != "" || *keyEnv != "" || *keychainSvc != "" || *defaultModel != ""
	if hasProviderFlags && *addProvider == "" {
		return usagef("config models: --provider-type, --provider-label, --base-url, --key-env, --keychain-service and --default-model need --add-provider")
	}
	if !*set && (*decision != "" || *llmProvider != "" || *model != "" || *triage != "") {
		return usagef("config models: --decision, --llm, --model and --triage-model need --set")
	}
	if !*set && *addProvider == "" && (*inputPrice != 0 || *outputPrice != 0) {
		return usagef("config models: --input-price and --output-price need --set or --add-provider")
	}
	if *addProvider != "" || *removeProvider != "" || *set {
		err := e.updateConfig(func(c *config.Config) error {
			if *removeProvider != "" {
				if err := c.RemoveProvider(*removeProvider); err != nil {
					return err
				}
			}
			if *addProvider != "" {
				var envs []string
				for _, part := range strings.Split(*keyEnv, ",") {
					if v := strings.TrimSpace(part); v != "" {
						envs = append(envs, v)
					}
				}
				pc := config.ProviderConfig{
					Type:                  *providerType,
					Label:                 *providerLabel,
					BaseURL:               *baseURL,
					KeyEnvs:               envs,
					KeychainService:       *keychainSvc,
					DefaultModel:          *defaultModel,
					InputNanoUSDPerToken:  *inputPrice,
					OutputNanoUSDPerToken: *outputPrice,
				}
				if err := c.UpsertProvider(*addProvider, pc); err != nil {
					return err
				}
			}
			if *set {
				sel := config.ModelSelection{
					DecisionProvider: *decision,
					LLMProvider:      *llmProvider,
					Model:            *model,
					TriageModel:      *triage,
					InputNanoUSD:     *inputPrice,
					OutputNanoUSD:    *outputPrice,
				}
				if err := c.ApplyModelSelection(sel); err != nil {
					return err
				}
			}
			return nil
		})
		if err != nil {
			return e.reply(true, &modelsReply{}, err, nil)
		}
	}
	cfg, err := e.loadConfigUnchecked()
	if err != nil {
		return e.reply(true, &modelsReply{}, err, nil)
	}
	return e.reply(true, modelsOf(cfg), nil, nil)
}

func modelsOf(cfg config.Config) *modelsReply {
	ai := checkAIReadiness(context.Background(), cfg, os.Getenv, keychainExists)
	r := &modelsReply{
		Decision: decisionModels{
			Provider:  cfg.Decide.ProviderID(),
			Model:     cfg.DecisionModel(),
			Readiness: &ai.Decision,
		},
		LLM: llmModels{
			Provider:      cfg.LLM.Provider,
			Model:         cfg.LLM.Model,
			TriageModel:   cfg.LLM.EffectiveTriageModel(),
			InputNanoUSD:  cfg.LLM.InputNanoUSDPerToken,
			OutputNanoUSD: cfg.LLM.OutputNanoUSDPerToken,
			Choices:       cfg.LLMProviders(),
			Readiness:     &ai.LLM,
		},
		Autofill:  &ai.Autofill,
		Providers: cfg.EffectiveProviders(),
	}
	for _, p := range cfg.DecisionProviders() {
		m := p.DefaultModel
		switch p.ID {
		case config.DecisionOpenRouter:
			if cfg.Decide.OpenRouterModel != "" {
				m = cfg.Decide.OpenRouterModel
			}
		case config.DecisionSubQ:
			if cfg.Decide.SubQModel != "" {
				m = cfg.Decide.SubQModel
			}
		case config.DecisionGemini:
			if cfg.Decide.GeminiModel != "" {
				m = cfg.Decide.GeminiModel
			}
		}
		envs := p.KeyEnvs
		if p.ID == config.DecisionOpenRouter && len(envs) == 0 && cfg.Decide.OpenRouterKeyEnv != "" {
			envs = []string{cfg.Decide.OpenRouterKeyEnv}
		}
		r.Decision.Choices = append(r.Decision.Choices, decisionChoice{ID: p.ID, Label: p.Label, Model: m, Host: p.Host,
			KeychainService: p.KeychainService, KeyEnvs: envs})
	}
	return r
}
