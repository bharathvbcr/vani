package eval

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"sync/atomic"
	"time"

	"github.com/bharathvbcr/Manvi/manvi/credentials"
	"github.com/bharathvbcr/Manvi/manvi/llm"
	"github.com/bharathvbcr/Manvi/manvi/llm/anthropic"
	"github.com/bharathvbcr/Manvi/manvi/llm/gemini"
	"github.com/bharathvbcr/Vani/internal/autofill"
	"github.com/bharathvbcr/Vani/internal/decide/llmbackend"
)

const (
	// DefaultLiveReworkProvider is the default LLM provider for scheduled live Stage 3 runs.
	DefaultLiveReworkProvider = "anthropic"
	// DefaultLiveReworkAnthropicModel is the default Anthropic model for live Stage 3 evals.
	DefaultLiveReworkAnthropicModel = "claude-haiku-4-5-20251001"
	// DefaultLiveReworkGeminiModel is the default Gemini model for live Stage 3 evals.
	DefaultLiveReworkGeminiModel = "gemini-2.5-flash"
	// DefaultLiveReworkMaxRequests caps total live LLM requests per evaluation run.
	DefaultLiveReworkMaxRequests = 40
	// DefaultLiveReworkTimeout bounds each individual live LLM turn.
	DefaultLiveReworkTimeout = 45 * time.Second
	// DefaultLiveReworkMaxTokens bounds each live Stage 3 completion.
	DefaultLiveReworkMaxTokens = 8192
)

// LiveReworkConfig configures a budgeted, PII-guarded live LLM autofill.Asker.
type LiveReworkConfig struct {
	Provider       string
	Model          string
	MaxRequests    int
	RequestTimeout time.Duration
	MaxTokens      int
	Persona        PersonaBankFile
	// CustomProvider optionally overrides provider construction (for tests).
	CustomProvider llm.Provider
}

// DefaultLiveModel returns the default model name for a supported live provider.
func DefaultLiveModel(provider string) string {
	switch strings.ToLower(strings.TrimSpace(provider)) {
	case "gemini":
		return DefaultLiveReworkGeminiModel
	default:
		return DefaultLiveReworkAnthropicModel
	}
}

// LoadPersonaBank reads eval-persona-bank.json from fixturesDir (or path if it points to a file).
func LoadPersonaBank(path string) (PersonaBankFile, error) {
	persona, err := readJSON[PersonaBankFile](path)
	if err != nil {
		return PersonaBankFile{}, fmt.Errorf("eval: read persona bank: %w", err)
	}
	return persona, nil
}

// CheckPromptPersonalValues verifies that no synthetic PII value from persona appears in system or user prompts.
func CheckPromptPersonalValues(system, user string, persona PersonaBankFile) error {
	combined := strings.ToLower(system + "\n" + user)
	for _, pv := range persona.PersonalValues {
		t := strings.TrimSpace(pv)
		if t == "" {
			continue
		}
		if strings.Contains(combined, strings.ToLower(t)) {
			return fmt.Errorf("eval: live rework refused: personal value %q detected in prompt", t)
		}
	}
	return nil
}

// NewLiveReworkAsker constructs a live LLM autofill.Asker backed by Manvi's anthropic or gemini
// provider, enforcing strict request budgets, per-request timeouts, and pre-call PII checks.
func NewLiveReworkAsker(cfg LiveReworkConfig) (autofill.Asker, error) {
	providerName := strings.ToLower(strings.TrimSpace(cfg.Provider))
	if providerName == "" {
		providerName = DefaultLiveReworkProvider
	}
	model := strings.TrimSpace(cfg.Model)
	if model == "" {
		model = DefaultLiveModel(providerName)
	}
	maxReq := cfg.MaxRequests
	if maxReq <= 0 {
		maxReq = DefaultLiveReworkMaxRequests
	}
	reqTimeout := cfg.RequestTimeout
	if reqTimeout <= 0 {
		reqTimeout = DefaultLiveReworkTimeout
	}
	maxTokens := cfg.MaxTokens
	if maxTokens <= 0 {
		maxTokens = DefaultLiveReworkMaxTokens
	}

	p := cfg.CustomProvider
	if p == nil {
		var err error
		p, err = buildLiveProvider(providerName)
		if err != nil {
			return nil, err
		}
	}

	var count atomic.Int64
	return func(ctx context.Context, system, user string, _ json.RawMessage) (string, error) {
		if err := CheckPromptPersonalValues(system, user, cfg.Persona); err != nil {
			return "", err
		}
		n := count.Add(1)
		if int(n) > maxReq {
			return "", fmt.Errorf("eval: live rework request budget exceeded (%d > %d)", n, maxReq)
		}
		turnCtx, cancel := context.WithTimeout(ctx, reqTimeout)
		defer cancel()

		req := llm.Request{
			Model:     model,
			System:    system,
			Messages:  []llm.Message{{Role: llm.RoleUser, Content: []llm.ContentBlock{llm.TextBlock{Text: user}}}},
			MaxTokens: maxTokens,
		}
		llmbackend.Shape(p, &req)
		r, err := llmbackend.TurnReply(turnCtx, p, req)
		switch {
		case err != nil:
			return "", fmt.Errorf("eval: live rework %s: %w", p.Name(), err)
		case r.Refused():
			return "", fmt.Errorf("eval: live rework %s declined to review the form", p.Name())
		case r.Truncated():
			return "", fmt.Errorf("eval: live rework %s reply truncated at token limit", p.Name())
		}
		return r.Text, nil
	}, nil
}

func buildLiveProvider(providerName string) (llm.Provider, error) {
	resolver := credentials.NewResolver()
	resolve := func() (credentials.Secret, error) { return resolver.Resolve(providerName) }
	if _, err := resolver.Resolve(providerName); err != nil {
		return nil, fmt.Errorf("eval: live rework credentials for %q: %w", providerName, err)
	}
	switch providerName {
	case "anthropic":
		a, err := anthropic.NewForWorkspace(os.Getenv("ANTHROPIC_BASE_URL"), os.Getenv(credentials.AnthropicWorkspaceEnv), resolve)
		if err != nil {
			return nil, fmt.Errorf("eval: live rework anthropic: %w", err)
		}
		return a, nil
	case "gemini":
		return gemini.New("", resolve), nil
	default:
		return nil, fmt.Errorf("eval: unsupported live rework provider %q (want anthropic or gemini)", providerName)
	}
}
