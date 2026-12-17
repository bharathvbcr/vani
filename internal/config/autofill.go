package config

import (
	"fmt"
	"path/filepath"
	"regexp"
	"strings"
)

// The providers `vani autofill` may ask.
const (
	// AutofillClaudeCode runs Claude Code headless (`claude -p`) on the
	// owner's own Claude login.
	AutofillClaudeCode = "claude-code"
	// AutofillAntigravity runs the Antigravity CLI headless (`agy -p`) on the
	// owner's own Antigravity login.
	AutofillAntigravity = "antigravity"
	// AutofillManvi asks the configured Manvi provider (llm.provider and
	// llm.model), metered by the llm daily cap like `vani draft`.
	AutofillManvi = "manvi"
	// Explicit Manvi LLM providers for autofill review.
	AutofillAnthropic = "anthropic"
	AutofillGemini    = "gemini"
	// Dedicated decision-model providers for autofill review (fielddecide).
	// Literal strings match DecisionOpenRouter, DecisionSubQ, and DecisionGeminiAlias
	// so static privacy-drift checks can map every Autofill* constant directly.
	AutofillOpenRouter     = "openrouter"
	AutofillSubQ           = "subq"
	AutofillGeminiDecision = "gemini-decision"

	// DefaultAutofillProvider is the provider an empty autofill.provider means.
	DefaultAutofillProvider = AutofillClaudeCode
	// DefaultAutofillClaudeModel is the Claude Code model an empty
	// autofill.claude_model means: quick enough for a form, careful enough to
	// tell two questions apart.
	DefaultAutofillClaudeModel = "claude-sonnet-5-5"
	// MaxAutofillTimeoutSeconds bounds autofill.timeout_seconds. vani autofill adds 30 s for its own work, and the
	// Mac app stops the job at 200 s (JobKind.autofill), so a longer CLI call would only end in the app's worse error.
	MaxAutofillTimeoutSeconds = 165
	// DefaultAutofillTimeoutSeconds is what an empty autofill.timeout_seconds means.
	DefaultAutofillTimeoutSeconds = 150
)

// AutofillProviders lists every provider `vani autofill` accepts, in display order.
func AutofillProviders() []string {
	return []string{
		AutofillClaudeCode,
		AutofillAntigravity,
		AutofillManvi,
		AutofillAnthropic,
		AutofillGemini,
		AutofillSubQ,
		AutofillOpenRouter,
		AutofillGeminiDecision,
	}
}

// Autofill configures `vani autofill`, the model pass that reviews and
// completes what Fill wrote on an application form. The extension may name a
// provider per request; these settings say how each one is started.
type Autofill struct {
	// Provider is the provider a request that names none uses; empty means
	// DefaultAutofillProvider.
	Provider string `json:"provider,omitempty"`
	// ClaudeModel is the Claude Code model; empty means DefaultAutofillClaudeModel.
	ClaudeModel string `json:"claude_model,omitempty"`
	// AntigravityModel is the Antigravity model (`agy models` lists them);
	// empty leaves it to agy.
	AntigravityModel string `json:"antigravity_model,omitempty"`
	// ClaudePath and AntigravityPath are the CLIs' absolute paths (or "~/…");
	// empty finds them in the usual install places.
	ClaudePath      string `json:"claude_path,omitempty"`
	AntigravityPath string `json:"antigravity_path,omitempty"`
	// ClaudeConfigDir is the CLAUDE_CONFIG_DIR whose login Claude Code uses
	// (absolute or "~/…"); empty means the CLI's default folder.
	ClaudeConfigDir string `json:"claude_config_dir,omitempty"`
	// TimeoutSeconds bounds one CLI call; zero means DefaultAutofillTimeoutSeconds.
	TimeoutSeconds int `json:"timeout_seconds,omitempty"`
}

// EffectiveProvider is Provider with empty read as the default.
func (a Autofill) EffectiveProvider() string {
	if a.Provider == "" {
		return DefaultAutofillProvider
	}
	return a.Provider
}

// EffectiveTimeoutSeconds is TimeoutSeconds with zero read as the default.
func (a Autofill) EffectiveTimeoutSeconds() int {
	if a.TimeoutSeconds == 0 {
		return DefaultAutofillTimeoutSeconds
	}
	return a.TimeoutSeconds
}

// EffectiveClaudeModel is ClaudeModel with empty read as the default.
func (a Autofill) EffectiveClaudeModel() string {
	if a.ClaudeModel == "" {
		return DefaultAutofillClaudeModel
	}
	return a.ClaudeModel
}

// ExpandHome turns a leading "~/" into home; any other path is returned as is.
func ExpandHome(p, home string) string {
	if strings.HasPrefix(p, "~/") && home != "" {
		return filepath.Join(home, p[2:])
	}
	return p
}

var autofillModelRE = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._:/-]{0,127}$`)

// validateAutofill reports each problem in a through add.
func validateAutofill(a Autofill, add func(string, ...any)) {
	switch a.Provider {
	case "", AutofillClaudeCode, AutofillAntigravity, AutofillManvi,
		AutofillAnthropic, AutofillGemini,
		AutofillOpenRouter, AutofillSubQ, AutofillGeminiDecision:
	default:
		add("autofill.provider %q must be one of %v", a.Provider, AutofillProviders())
	}
	for _, m := range []struct{ key, v string }{{"autofill.claude_model", a.ClaudeModel}, {"autofill.antigravity_model", a.AntigravityModel}} {
		if m.v != "" && !autofillModelRE.MatchString(m.v) {
			add("%s %q is not a model id", m.key, m.v)
		}
	}
	for _, p := range []struct{ key, v string }{{"autofill.claude_path", a.ClaudePath}, {"autofill.antigravity_path", a.AntigravityPath}, {"autofill.claude_config_dir", a.ClaudeConfigDir}} {
		if p.v != "" && !filepath.IsAbs(p.v) && !strings.HasPrefix(p.v, "~/") {
			add("%s %q must be an absolute path or start with ~/", p.key, p.v)
		}
	}
	if a.TimeoutSeconds < 0 || a.TimeoutSeconds > MaxAutofillTimeoutSeconds {
		add("autofill.timeout_seconds %d must be within 0..%d (0 means %d)", a.TimeoutSeconds, MaxAutofillTimeoutSeconds, DefaultAutofillTimeoutSeconds)
	}
}

// AutofillProviderLabel is a provider's name as a person reads it.
func AutofillProviderLabel(name string) string {
	switch name {
	case AutofillClaudeCode:
		return "Claude Code"
	case AutofillAntigravity:
		return "Antigravity"
	case AutofillManvi:
		return "Manvi"
	case AutofillAnthropic:
		return "Claude (Manvi)"
	case AutofillGemini:
		return "Google AI Studio (Gemini)"
	case AutofillSubQ:
		return "SubQ Snap (Decision)"
	case AutofillOpenRouter:
		return "Liquid (OpenRouter Decision)"
	case AutofillGeminiDecision:
		return "Gemini Decision (AI Studio)"
	}
	return fmt.Sprintf("%q", name)
}
