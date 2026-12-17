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

// provider builds the configured Manvi adapter, metered by a budget ledger
// that is one file per UTC day, so decide.daily_usd.llm is a daily cap.
func (w *wired) provider(ctx context.Context) (llm.Provider, error) {
	in, out, err := w.cfg.LLM.Prices()
	if err != nil {
		return nil, err
	}
	name := w.cfg.LLM.Provider
	resolver := credentials.NewResolver()
	resolve := func() (credentials.Secret, error) { return resolver.Resolve(name) }
	if _, err := resolver.Resolve(name); err != nil {
		if name != "gemini" {
			return nil, err
		}
		// The AI Studio key the Mac app keeps in the login Keychain, the one
		// the Gemini decision model reads too, under the same rules: the
		// environment first (Manvi just looked), VANI_NO_KEYCHAIN opts out.
		key, _, why := w.modelKey("gemini", config.GeminiKeyEnvs, config.KeychainGemini)
		if key == "" {
			return nil, fmt.Errorf("%w; %s", err, why)
		}
		resolve = func() (credentials.Secret, error) {
			return credentials.NewSecret(key, "login Keychain item "+config.KeychainGemini), nil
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
	scrubbed := llmbackend.WrapScrubbingWithScrubber(newPricedProvider(inner, w.cfg.LLM.Model, in, out), ident.Scrubber())
	return &budget.Provider{Inner: scrubbed, Ledger: l}, nil
}

// sharedProvider returns the process/run's shared metered llm.Provider for
// today's UTC budget ledger path, building it once on first use so parallel
// callers (such as triage fallback and escalation) cannot open two ledgers on
// the same file and double-spend.
func (w *wired) sharedProvider(ctx context.Context) (llm.Provider, error) {
	path := w.budgetLedgerPath()
	w.mu.Lock()
	if w.meteredProvider != nil && w.providerPath == path {
		p := w.meteredProvider
		w.mu.Unlock()
		return p, nil
	}
	w.mu.Unlock()

	w.providerLoad.Lock()
	defer w.providerLoad.Unlock()

	path = w.budgetLedgerPath()
	w.mu.Lock()
	if w.meteredProvider != nil && w.providerPath == path {
		p := w.meteredProvider
		w.mu.Unlock()
		return p, nil
	}
	w.mu.Unlock()

	p, err := w.provider(ctx)
	if err != nil {
		return nil, err
	}
	w.mu.Lock()
	w.providerPath = path
	w.meteredProvider = p
	w.mu.Unlock()
	return p, nil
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
