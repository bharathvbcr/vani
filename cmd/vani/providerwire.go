package main

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/bharathvbcr/Manvi/manvi/credentials"
	"github.com/bharathvbcr/Manvi/manvi/llm"
	"github.com/bharathvbcr/Manvi/manvi/llm/anthropic"
	"github.com/bharathvbcr/Manvi/manvi/llm/budget"
	"github.com/bharathvbcr/Manvi/manvi/llm/gemini"
	"github.com/bharathvbcr/Manvi/manvi/llm/transport"
	"github.com/bharathvbcr/Vani/internal/config"
	"github.com/bharathvbcr/Vani/internal/decide/llmbackend"
	"github.com/bharathvbcr/Vani/internal/egress"
)

const (
	// llmEgressTimeout bounds one streaming LLM HTTP request at egress's
	// ceiling while still honoring each caller's shorter context deadline.
	llmEgressTimeout = 5 * time.Minute

	geminiAPIHost    = "generativelanguage.googleapis.com"
	anthropicAPIHost = "api.anthropic.com"
)

// budgetClock is the one clock the llm budget day comes from (a seam for tests).
var budgetClock = time.Now

// manviEgressDoer builds the egress.Doer that backs Manvi LLM adapters.
// Tests replace it to inject fake DNS or loopback transports.
var manviEgressDoer = func(cfg egress.Config) (egress.Doer, error) {
	return egress.New(cfg)
}

// manviTransportMu serialises the temporary http.DefaultTransport swap used to
// attach doerRoundTripper to Manvi adapters whose transport.Client is unexported.
var manviTransportMu sync.Mutex

// doerRoundTripper adapts egress.Doer to http.RoundTripper so Manvi's
// transport.Client sends every HTTP request through egress.Doer.
type doerRoundTripper struct {
	doer egress.Doer
}

func (rt doerRoundTripper) RoundTrip(req *http.Request) (*http.Response, error) {
	if rt.doer == nil {
		return nil, errors.New("vani: nil egress.Doer")
	}
	return rt.doer.Do(req.Context(), req)
}

// withManviTransport temporarily installs rt as http.DefaultTransport while fn
// constructs a Manvi adapter. Manvi's transport.New captures http.DefaultTransport
// into client.HTTP.Transport at construction time for every non-loopback URL.
func withManviTransport(rt http.RoundTripper, fn func()) {
	manviTransportMu.Lock()
	prev := http.DefaultTransport
	http.DefaultTransport = rt
	defer func() {
		http.DefaultTransport = prev
		manviTransportMu.Unlock()
	}()
	fn()
}

// validateAnthropicBaseURL checks ANTHROPIC_BASE_URL (when set) against Vani's
// egress policy and returns its normalized hostname and whether it targets
// loopback. Empty returns the default Anthropic API host (non-loopback).
// Loopback URLs are permitted only over http/https with no userinfo and are
// routed through egress.NewLoopback; all non-loopback URLs must be https on
// port 443 with a valid allowlist hostname.
func validateAnthropicBaseURL(raw string) (host string, loopback bool, err error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return anthropicAPIHost, false, nil
	}
	u, err := url.Parse(trimmed)
	if err != nil {
		return "", false, fmt.Errorf("invalid ANTHROPIC_BASE_URL: %w", err)
	}
	if u.User != nil {
		return "", false, errors.New("invalid ANTHROPIC_BASE_URL: URL carries credentials")
	}
	host = strings.TrimRight(strings.ToLower(u.Hostname()), ".")
	if host == "" {
		return "", false, errors.New("invalid ANTHROPIC_BASE_URL: URL names no host")
	}
	if egress.IsLoopbackHost(host) {
		if !strings.EqualFold(u.Scheme, "http") && !strings.EqualFold(u.Scheme, "https") {
			return "", false, fmt.Errorf("invalid ANTHROPIC_BASE_URL: %w: %q", egress.ErrScheme, u.Scheme)
		}
		return host, true, nil
	}
	if !strings.EqualFold(u.Scheme, "https") {
		return "", false, fmt.Errorf("invalid ANTHROPIC_BASE_URL: %w: %q", egress.ErrScheme, u.Scheme)
	}
	if p := u.Port(); p != "" && p != "443" {
		return "", false, fmt.Errorf("invalid ANTHROPIC_BASE_URL: port %s is not allowed; only 443", p)
	}
	if err := egress.ValidAllowedHost(host); err != nil {
		return "", false, fmt.Errorf("invalid ANTHROPIC_BASE_URL: %w", err)
	}
	return host, false, nil
}

// llmEgressConfig builds the egress.Config for a Manvi LLM adapter:
// NoRedirects is always true, Timeout is bounded at llmEgressTimeout, and
// AllowedHosts covers allowed plus the configured provider's validated host.
// When loopback is true (a local ANTHROPIC_BASE_URL), the caller uses
// egress.NewLoopback instead of egress.New.
func llmEgressConfig(allowed []string, provider, anthropicBaseURL string) (cfg egress.Config, loopback bool, err error) {
	var host string
	switch provider {
	case "gemini":
		host = geminiAPIHost
	case "anthropic":
		host, loopback, err = validateAnthropicBaseURL(anthropicBaseURL)
		if err != nil {
			return egress.Config{}, false, err
		}
		if loopback {
			return egress.Config{NoRedirects: true}, true, nil
		}
	default:
		return egress.Config{}, false, fmt.Errorf("unknown provider %q", provider)
	}
	hosts := slices.Clone(allowed)
	if !egress.AllowsHost(hosts, host) {
		hosts = append(hosts, host)
	}
	return egress.Config{
		AllowedHosts: hosts,
		Timeout:      llmEgressTimeout,
		NoRedirects:  true,
	}, false, nil
}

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
	anthropicBaseURL := os.Getenv("ANTHROPIC_BASE_URL")
	egressCfg, loopback, err := llmEgressConfig(w.cfg.AllowedHosts, name, anthropicBaseURL)
	if err != nil {
		return nil, err
	}
	var doer egress.Doer
	if loopback {
		doer, err = egress.NewLoopback(2*time.Minute, 0)
	} else {
		doer, err = manviEgressDoer(egressCfg)
	}
	if err != nil {
		return nil, fmt.Errorf("llm egress: %w", err)
	}
	rt := doerRoundTripper{doer: doer}
	var inner llm.Provider
	switch name {
	case "gemini":
		withManviTransport(rt, func() {
			inner = gemini.New("", resolve)
		})
	case "anthropic":
		// As Manvi's own CLI does: ANTHROPIC_WORKSPACE_ID names the workspace
		// for a key not scoped to one (Anthropic refuses such a key's requests
		// with a 400 otherwise), and ANTHROPIC_BASE_URL overrides the host.
		var a *anthropic.Adapter
		var aerr error
		withManviTransport(rt, func() {
			a, aerr = anthropic.NewForWorkspace(anthropicBaseURL, os.Getenv(credentials.AnthropicWorkspaceEnv), resolve)
		})
		if aerr != nil {
			return nil, fmt.Errorf("%s: %w", credentials.AnthropicWorkspaceEnv, aerr)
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

// metadataProvider returns an unauthenticated adapter for name so callers that
// only inspect Capability or published prices (pricing.go) never resolve a key
// or touch the network, while keeping provider construction isolated here.
func metadataProvider(name string) llm.Provider {
	noResolve := func() (credentials.Secret, error) {
		return credentials.Secret{}, errors.New("unauthenticated metadata provider")
	}
	switch name {
	case "gemini":
		return gemini.New("", noResolve)
	case "anthropic":
		return anthropic.New("", noResolve)
	default:
		return nil
	}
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
