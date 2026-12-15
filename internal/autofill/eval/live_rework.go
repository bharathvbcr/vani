package eval

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/bharathvbcr/Manvi/manvi/credentials"
	"github.com/bharathvbcr/Manvi/manvi/llm"
	"github.com/bharathvbcr/Manvi/manvi/llm/anthropic"
	"github.com/bharathvbcr/Manvi/manvi/llm/gemini"
	"github.com/bharathvbcr/Vani/internal/autofill"
	"github.com/bharathvbcr/Vani/internal/decide/llmbackend"
)

const liveReworkMaxTokens = 16000

// LiveReworkConfig configures an opt-in live LLM rework PortalAsker for scheduled/manual
// live evaluation runs. It is never enabled by default or on PR CI.
type LiveReworkConfig struct {
	// Provider names the Manvi LLM provider ("gemini" or "anthropic").
	Provider string
	// Model names the target model ID for the chosen provider.
	Model string
	// Timeout bounds each per-portal rework call (defaults to 60s when <= 0).
	Timeout time.Duration
}

// LiveReworkPortalAsker builds an opt-in PortalAsker backed by a live Manvi LLM provider.
// Outbound requests are wrapped with llmbackend.WrapScrubbingWithScrubber using the synthetic
// persona's PersonalValues so personal data remains isolated from model prompts.
func LiveReworkPortalAsker(cfg LiveReworkConfig, persona PersonaBankFile) (PortalAsker, error) {
	providerName := strings.ToLower(strings.TrimSpace(cfg.Provider))
	model := strings.TrimSpace(cfg.Model)
	if providerName == "" {
		return nil, fmt.Errorf("eval: live rework requires --live-rework-provider (gemini or anthropic)")
	}
	if model == "" {
		return nil, fmt.Errorf("eval: live rework requires --live-rework-model")
	}

	resolver := credentials.NewResolver()
	if _, err := resolver.Resolve(providerName); err != nil {
		return nil, fmt.Errorf("eval: live rework credentials for %q: %w", providerName, err)
	}
	resolve := func() (credentials.Secret, error) { return resolver.Resolve(providerName) }

	var inner llm.Provider
	switch providerName {
	case "gemini":
		inner = gemini.New("", resolve)
	case "anthropic":
		a, err := anthropic.NewForWorkspace(os.Getenv("ANTHROPIC_BASE_URL"), os.Getenv(credentials.AnthropicWorkspaceEnv), resolve)
		if err != nil {
			return nil, fmt.Errorf("eval: live rework anthropic provider: %w", err)
		}
		inner = a
	default:
		return nil, fmt.Errorf("eval: unsupported live rework provider %q (want gemini or anthropic)", providerName)
	}

	scrubber := llmbackend.NewScrubber(persona.PersonalValues)
	p := llmbackend.WrapScrubbingWithScrubber(inner, scrubber)

	callTimeout := cfg.Timeout
	if callTimeout <= 0 {
		callTimeout = 60 * time.Second
	}

	return func(_ string) (autofill.Asker, error) {
		return func(ctx context.Context, system, user string, _ json.RawMessage) (string, error) {
			callCtx, cancel := context.WithTimeout(ctx, callTimeout)
			defer cancel()
			req := llm.Request{
				Model:     model,
				System:    system,
				Messages:  []llm.Message{{Role: llm.RoleUser, Content: []llm.ContentBlock{llm.TextBlock{Text: user}}}},
				MaxTokens: liveReworkMaxTokens,
			}
			llmbackend.Shape(p, &req)
			r, err := llmbackend.TurnReply(callCtx, p, req)
			switch {
			case err != nil:
				return "", err
			case r.Refused():
				return "", fmt.Errorf("eval: live rework provider %s declined review", p.Name())
			case r.Truncated():
				return "", fmt.Errorf("eval: live rework provider %s truncated reply", p.Name())
			}
			return r.Text, nil
		}, nil
	}, nil
}
