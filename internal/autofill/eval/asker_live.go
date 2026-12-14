package eval

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"time"

	"github.com/bharathvbcr/Manvi/manvi/llm"
	"github.com/bharathvbcr/Vani/internal/agentcli"
	"github.com/bharathvbcr/Vani/internal/autofill"
	"github.com/bharathvbcr/Vani/internal/config"
	"github.com/bharathvbcr/Vani/internal/decide/llmbackend"
)

// LivePortalAsker builds a PortalAsker backed by a configured CLI provider (claude-code or antigravity)
// for scheduled or manual live benchmark runs. Never used in PR CI.
func LivePortalAsker(provider, model string, timeout time.Duration) (PortalAsker, error) {
	if provider == "" {
		provider = os.Getenv("VANI_EVAL_PROVIDER")
	}
	if provider == "" {
		provider = config.AutofillClaudeCode
	}
	if timeout <= 0 {
		timeout = 120 * time.Second
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return nil, fmt.Errorf("eval: resolve home dir: %w", err)
	}
	switch provider {
	case config.AutofillClaudeCode, config.AutofillAntigravity:
		cli, err := agentcli.New(agentcli.Options{
			Kind:    provider,
			Home:    home,
			Model:   model,
			Timeout: timeout,
		})
		if err != nil {
			return nil, fmt.Errorf("eval: init %s provider: %w", provider, err)
		}
		ask := func(ctx context.Context, system, user string, schema json.RawMessage) (string, error) {
			callCtx, cancel := context.WithTimeout(ctx, timeout)
			defer cancel()
			callCtx = agentcli.WithJSONSchema(callCtx, schema)
			req := llm.Request{
				Model:     model,
				System:    system,
				Messages:  []llm.Message{{Role: llm.RoleUser, Content: []llm.ContentBlock{llm.TextBlock{Text: user}}}},
				MaxTokens: 16000,
			}
			r, err := llmbackend.TurnReply(callCtx, cli, req)
			if err != nil {
				return "", err
			}
			return r.Text, nil
		}
		return func(_ string) (autofill.Asker, error) { return ask, nil }, nil
	default:
		return nil, fmt.Errorf("eval: unsupported live provider %q (supported: %s, %s)", provider, config.AutofillClaudeCode, config.AutofillAntigravity)
	}
}
