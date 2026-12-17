package main

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/bharathvbcr/Manvi/manvi/credentials"
	"github.com/bharathvbcr/Manvi/manvi/llm"
	"github.com/bharathvbcr/Manvi/manvi/llm/anthropic"
	"github.com/bharathvbcr/Manvi/manvi/llm/budget"
	"github.com/bharathvbcr/Manvi/manvi/llm/gemini"
	"github.com/bharathvbcr/Manvi/manvi/llm/transport"
	"github.com/bharathvbcr/Vani/internal/config"
	"github.com/bharathvbcr/Vani/internal/decide/llmbackend"
)

// budgetClock is the one clock the llm budget day comes from (a seam for tests).
var budgetClock = time.Now

// budgetLedgerPath is the llm budget ledger file for this run's UTC day. The
// day is fixed on the first read and again by startRun, so the provider that
// meters into the ledger and anything that reads the day's spend or cap (vani
// teacher) name the same file even when one run crosses UTC midnight. The next
// run of this process takes the UTC day it starts on.
func (w *wired) budgetLedgerPath() string {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.day == "" {
		w.day = budgetClock().UTC().Format("2006-01-02")
	}
	return filepath.Join(w.stateDir, "budget", "llm-"+w.day+".json")
}

// provider builds the configured global Manvi adapter, metered by a budget
// ledger that is one file per UTC day, so decide.daily_usd.llm is a daily cap.
func (w *wired) provider(ctx context.Context) (llm.Provider, error) {
	in, out, err := w.cfg.LLM.Prices()
	if err != nil {
		return nil, err
	}
	spec := config.ResolvedLLM{
		Workflow:      "llm",
		Provider:      w.cfg.LLM.Provider,
		Model:         w.cfg.LLM.Model,
		InputNanoUSD:  in,
		OutputNanoUSD: out,
	}
	if spec.Provider == "gemini" {
		spec.KeychainService = config.KeychainGemini
	}
	return w.providerForSpec(ctx, spec)
}

// providerFor builds the Manvi adapter resolved for workflow (e.g. "draft",
// "resume", "fieldtriage"), metered into the shared daily LLM budget ledger
// and wrapped with owner-identity PII scrubbing.
func (w *wired) providerFor(ctx context.Context, workflow string) (llm.Provider, error) {
	spec := w.cfg.ResolveLLMWorkflow(workflow)
	if !spec.Configured() {
		return nil, fmt.Errorf("workflow %s: no llm provider is configured", workflow)
	}
	return w.providerForSpec(ctx, spec)
}

// providerForSpec builds a Manvi adapter for an explicit ResolvedLLM spec,
// supporting per-workflow key_env and keychain_service overrides, per-provider
// pricing, PII scrubbing, and the shared daily budget ledger.
func (w *wired) providerForSpec(ctx context.Context, spec config.ResolvedLLM) (llm.Provider, error) {
	in, out, err := spec.Prices()
	if err != nil {
		return nil, err
	}
	name := spec.Provider
	resolver := credentials.NewResolver()
	var resolve func() (credentials.Secret, error)
	if spec.KeyEnv != "" {
		if v := os.Getenv(spec.KeyEnv); v != "" {
			resolve = func() (credentials.Secret, error) {
				return credentials.NewSecret(v, "env "+spec.KeyEnv), nil
			}
		}
	}
	if resolve == nil {
		resolve = func() (credentials.Secret, error) { return resolver.Resolve(name) }
		if _, err := resolver.Resolve(name); err != nil {
			kcService := spec.KeychainService
			if kcService == "" && name == "gemini" {
				kcService = config.KeychainGemini
			}
			if kcService == "" {
				return nil, err
			}
			var envs []string
			if spec.KeyEnv != "" {
				envs = append(envs, spec.KeyEnv)
			}
			if name == "gemini" {
				envs = append(envs, config.GeminiKeyEnvs...)
			}
			key, _, why := w.modelKey(name, envs, kcService)
			if key == "" {
				return nil, fmt.Errorf("%w; %s", err, why)
			}
			resolve = func() (credentials.Secret, error) {
				return credentials.NewSecret(key, "login Keychain item "+kcService), nil
			}
		}
	}
	var inner llm.Provider
	switch name {
	case "gemini":
		inner = gemini.New("", resolve)
	case "anthropic":
		// As Manvi's own CLI does: ANTHROPIC_WORKSPACE_ID names the workspace
		// for a key not scoped to one (Anthropic refuses such a key's requests
		// with a 400 otherwise), and ANTHROPIC_BASE_URL overrides the host.
		a, err := anthropic.NewForWorkspace(os.Getenv("ANTHROPIC_BASE_URL"), os.Getenv(credentials.AnthropicWorkspaceEnv), resolve)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", credentials.AnthropicWorkspaceEnv, err)
		}
		inner = a
	default:
		return nil, fmt.Errorf("unknown provider %q", name)
	}
	limit := int64(w.cfg.Decide.DailyUSD.LLM * 1e9)
	l, err := budget.Open(ctx, w.budgetLedgerPath(), limit)
	if err != nil {
		return nil, fmt.Errorf("llm budget: %w", err)
	}
	ident, err := w.ownerIdentity(ctx)
	if err != nil {
		return nil, err
	}
	pricedModel := spec.Model
	if !spec.Overridden && w.cfg.LLM.Model != "" {
		pricedModel = w.cfg.LLM.Model
	}
	scrubbed := llmbackend.WrapScrubbingWithScrubber(newPricedProvider(inner, pricedModel, in, out), ident.Scrubber())
	return &budget.Provider{Inner: scrubbed, Ledger: l}, nil
}

// pricedProvider meters the adapter at the configured prices for the configured
// model (the operator's conservative figures, which win over any table the
// adapter publishes) and at the adapter's table for any other model (pricing.go).
//
// Embedding llm.Provider exposes only that interface, so every optional
// contract budget.Provider looks for on its inner provider is forwarded here
// by hand. Without AttemptGateSupported, budget.Provider refuses every request
// before it is sent ("does not route every attempt through the admission gate").
type pricedProvider struct {
	llm.Provider
	prices budget.Prices
	model  string // the configured model; empty meters every model at prices
}

// AttemptGateSupported is true only when the adapter itself makes that promise.
func (p pricedProvider) AttemptGateSupported() bool {
	g, ok := p.Provider.(transport.AttemptGatedProvider)
	return ok && g.AttemptGateSupported()
}

// AppliedMaxTokens forwards the adapter's output bound; without one it is what
// budget.Provider would assume: the request's bound, else the model ceiling.
func (p pricedProvider) AppliedMaxTokens(req llm.Request) int {
	if r, ok := p.Provider.(budget.MaxTokensReporter); ok {
		return r.AppliedMaxTokens(req)
	}
	if req.MaxTokens > 0 {
		return req.MaxTokens
	}
	c, _ := p.Provider.Capability(req.Model)
	return c.MaxOutputTokens
}

// RejectionUnbilled forwards the adapter's rule; without one nothing is unbilled.
func (p pricedProvider) RejectionUnbilled(status int) bool {
	r, ok := p.Provider.(budget.UnbilledRejector)
	return ok && r.RejectionUnbilled(status)
}

// ReplayableOn forwards the adapter's rule; without one only the same model replays.
func (p pricedProvider) ReplayableOn(fromModel, toModel string) bool {
	if r, ok := p.Provider.(llm.ReasoningReplayer); ok {
		return r.ReplayableOn(fromModel, toModel)
	}
	return fromModel == toModel
}
