package main

import (
	"cmp"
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
	"github.com/bharathvbcr/Manvi/manvi/llm/openaicompat"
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

// llmHTTPTimeout bounds one HTTP request from an OpenAI-compatible provider
// adapter routed through egress.Doer.
var llmHTTPTimeout = 2 * time.Minute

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
// provider is a config.ProviderType*, baseURL its API root ("" for the default).
// When loopback is true (a local base URL), the caller uses
// egress.NewLoopback instead of egress.New.
func llmEgressConfig(allowed []string, provider, baseURL string) (cfg egress.Config, loopback bool, err error) {
	var host string
	switch provider {
	case config.ProviderTypeGemini:
		host = geminiAPIHost
		if baseURL != "" {
			host, loopback, err = config.CheckProviderBaseURL(baseURL)
		}
	case config.ProviderTypeAnthropic:
		host, loopback, err = validateAnthropicBaseURL(baseURL)
	default:
		err = fmt.Errorf("unknown provider %q", provider)
	}
	if err != nil {
		return egress.Config{}, false, err
	}
	if loopback {
		return egress.Config{NoRedirects: true}, true, nil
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

// manviEgressTransport is the transport a Manvi adapter of the given provider
// type is built with (withManviTransport), so every request it sends goes
// through Vani's egress policy.
func manviEgressTransport(allowed []string, provider, baseURL string) (http.RoundTripper, error) {
	cfg, loopback, err := llmEgressConfig(allowed, provider, baseURL)
	if err != nil {
		return nil, err
	}
	var d egress.Doer
	if loopback {
		d, err = egress.NewLoopback(llmHTTPTimeout, 0)
	} else {
		d, err = manviEgressDoer(cfg)
	}
	if err != nil {
		return nil, fmt.Errorf("llm egress: %w", err)
	}
	return doerRoundTripper{doer: d}, nil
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

// provider builds the configured global Manvi adapter from the unified
// providers registry, metered by a budget ledger that is one file per UTC day,
// so decide.daily_usd.llm is a daily cap.
func (w *wired) provider(ctx context.Context) (llm.Provider, error) {
	in, out, err := w.cfg.LLMPrices()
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
	if p, ok := w.cfg.LookupProvider(spec.Provider); ok {
		spec.KeychainService = p.KeychainService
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
// supporting per-workflow key_env and keychain_service overrides, unified
// custom providers, per-provider pricing, PII scrubbing, and the shared daily
// budget ledger.
func (w *wired) providerForSpec(ctx context.Context, spec config.ResolvedLLM) (llm.Provider, error) {
	in, out, err := spec.Prices()
	if err != nil {
		return nil, err
	}
	name := spec.Provider
	pc, ok := w.cfg.LookupProvider(name)
	if !ok {
		return nil, fmt.Errorf("unknown provider %q", name)
	}
	if pc.Type == config.ProviderTypeDecisions {
		return nil, fmt.Errorf("provider %q has type %q and cannot serve llm requests", name, pc.Type)
	}

	// A workflow's own key route replaces the provider's.
	if spec.KeyEnv != "" {
		pc.KeyEnvs = []string{spec.KeyEnv}
	}
	if spec.KeychainService != "" {
		pc.KeychainService = spec.KeychainService
	}

	if err := declareModels(pc, spec.Model); err != nil {
		return nil, fmt.Errorf("provider %q: %w", name, err)
	}

	var inner llm.Provider
	switch pc.Type {
	case config.ProviderTypeAnthropic:
		resolver := credentials.NewResolver()
		var resolve func() (credentials.Secret, error)
		if spec.KeyEnv != "" {
			if v := os.Getenv(spec.KeyEnv); v != "" {
				resolve = func() (credentials.Secret, error) { return credentials.NewSecret(v, spec.KeyEnv), nil }
			}
		}
		if resolve == nil && spec.KeychainService != "" {
			var envs []string
			if spec.KeyEnv != "" {
				envs = append(envs, spec.KeyEnv)
			}
			if key, _, _ := w.modelKey(ctx, name, envs, spec.KeychainService); key != "" {
				resolve = func() (credentials.Secret, error) {
					return credentials.NewSecret(key, "login Keychain item "+spec.KeychainService), nil
				}
			}
		}
		if resolve == nil && !config.IsBuiltinProvider(name) {
			// A gateway the config defines gets the key it names, never the
			// owner's ANTHROPIC_API_KEY.
			if resolve, err = w.resolveProviderSecret(ctx, name, pc, false); err != nil {
				return nil, err
			}
		}
		if resolve == nil {
			resolve = func() (credentials.Secret, error) { return resolver.Resolve("anthropic") }
			if _, err := resolve(); err != nil {
				return nil, err
			}
		}
		baseURL := pc.BaseURL
		if baseURL != "" {
			host, loopback, err := config.CheckProviderBaseURL(baseURL)
			if err != nil {
				return nil, fmt.Errorf("provider %q base_url: %w", name, err)
			}
			if !loopback && !egress.AllowsHost(w.cfg.AllowedHosts, host) {
				return nil, fmt.Errorf("provider %q host %q is not in allowed_hosts", name, host)
			}
		} else {
			baseURL = os.Getenv("ANTHROPIC_BASE_URL")
		}
		rt, err := manviEgressTransport(w.cfg.AllowedHosts, pc.Type, baseURL)
		if err != nil {
			return nil, err
		}
		var a *anthropic.Adapter
		withManviTransport(rt, func() {
			a, err = anthropic.NewForWorkspace(baseURL, os.Getenv(credentials.AnthropicWorkspaceEnv), resolve)
		})
		if err != nil {
			return nil, fmt.Errorf("%s: %w", credentials.AnthropicWorkspaceEnv, err)
		}
		inner = a

	case config.ProviderTypeGemini:
		if pc.BaseURL != "" {
			host, loopback, err := config.CheckProviderBaseURL(pc.BaseURL)
			if err != nil {
				return nil, fmt.Errorf("provider %q base_url: %w", name, err)
			}
			if !loopback && !egress.AllowsHost(w.cfg.AllowedHosts, host) {
				return nil, fmt.Errorf("provider %q host %q is not in allowed_hosts", name, host)
			}
		}
		resolve, err := w.resolveProviderSecret(ctx, name, pc, true)
		if err != nil {
			return nil, err
		}
		rt, err := manviEgressTransport(w.cfg.AllowedHosts, pc.Type, pc.BaseURL)
		if err != nil {
			return nil, err
		}
		withManviTransport(rt, func() {
			inner = gemini.New(pc.BaseURL, resolve)
		})

	case config.ProviderTypeOpenAICompat:
		host, loopback, err := config.CheckProviderBaseURL(pc.BaseURL)
		if err != nil {
			return nil, fmt.Errorf("provider %q base_url: %w", name, err)
		}
		var d egress.Doer
		if loopback {
			d, err = egress.NewLoopback(llmHTTPTimeout, 0)
		} else {
			if !egress.AllowsHost(w.cfg.AllowedHosts, host) {
				return nil, fmt.Errorf("provider %q host %q is not in allowed_hosts", name, host)
			}
			d, err = egress.New(egress.Config{
				AllowedHosts:    w.cfg.AllowedHosts,
				Timeout:         llmHTTPTimeout,
				PerHostInterval: 50 * time.Millisecond,
				NoRedirects:     true,
			})
		}
		if err != nil {
			return nil, fmt.Errorf("provider %q egress: %w", name, err)
		}
		var resolve func() (credentials.Secret, error)
		needsKey := len(pc.KeyEnvs) > 0 || pc.KeychainService != ""
		if needsKey {
			resolve, err = w.resolveProviderSecret(ctx, name, pc, false)
			if err != nil {
				return nil, err
			}
		}
		adapter := openaicompat.New(openaicompat.Options{
			Name:             name,
			BaseURL:          pc.BaseURL,
			DefaultMaxTokens: llmbackend.DefaultMaxTokens,
			Validate: func(req llm.Request) error {
				if strings.TrimSpace(req.Model) == "" {
					return errors.New("model is required")
				}
				if len(req.Model) > config.MaxModelName {
					return fmt.Errorf("model %q is longer than %d bytes", req.Model, config.MaxModelName)
				}
				return nil
			},
			Header: func() (http.Header, error) {
				h := http.Header{}
				if resolve == nil {
					return h, nil
				}
				sec, err := resolve()
				if err != nil {
					return nil, err
				}
				key, err := sec.Reveal()
				if err != nil {
					return nil, err
				}
				h.Set("Authorization", "Bearer "+key)
				return h, nil
			},
			HeaderTimeout: llmHTTPTimeout,
			StallTimeout:  llmHTTPTimeout,
		})
		// Route every HTTP call through Vani's egress.Doer.
		adapter.Client().HTTP = &http.Client{
			Transport: doerRoundTripper{doer: d},
			Timeout:   llmHTTPTimeout,
		}
		inner = &openAICompatProvider{
			Adapter:          adapter,
			defaultMaxTokens: llmbackend.DefaultMaxTokens,
			models:           pc.Models,
		}

	default:
		return nil, fmt.Errorf("unknown provider type %q for provider %q", pc.Type, name)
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

// Limits assumed for a Claude or Gemini id nobody has stated any for: low enough
// that every current model of either family accepts them. A model picked from
// the provider's live list carries its own.
const (
	assumedContextWindow   = 200_000
	assumedMaxOutputTokens = 32_000
)

// declareModels tells Manvi's adapter about the config's models it was not built
// with: p's saved ones and model, the one about to be asked. Manvi refuses an id
// it does not know, so without this a model released after this binary was built
// could be chosen but never answer. A model Manvi ships keeps its own facts.
func declareModels(p config.ProviderConfig, model string) error {
	var declare func(llm.Capability) error
	switch p.Type {
	case config.ProviderTypeAnthropic:
		declare = anthropic.DeclareModel
	case config.ProviderTypeGemini:
		declare = gemini.DeclareModel
	default:
		return nil // the OpenAI-compatible adapter takes any id
	}
	models := slices.Clone(p.Models)
	if model != "" && !slices.ContainsFunc(models, func(m config.LLMModelChoice) bool { return m.ID == model }) {
		models = append(models, config.LLMModelChoice{ID: model})
	}
	for _, m := range models {
		window := cmp.Or(m.ContextWindow, assumedContextWindow)
		// Reasoning is declared whether or not effort levels are known: it only
		// leaves temperature unset and allows for thinking in the token budget,
		// which a model that does not reason accepts too.
		if err := declare(llm.Capability{Model: m.ID, ContextWindow: window, MaxOutputTokens: min(cmp.Or(m.MaxOutputTokens, assumedMaxOutputTokens), window),
			SupportsTools: true, SupportsStreaming: true, SupportsReasoning: true, EffortLevels: m.EffortLevels}); err != nil {
			return err
		}
	}
	return nil
}

// resolveProviderSecret resolves the API key for a non-Anthropic provider from
// its configured environment variables first, then its validated Keychain
// service (respecting VANI_NO_KEYCHAIN=1). Never puts a key value in an error.
func (w *wired) resolveProviderSecret(ctx context.Context, name string, pc config.ProviderConfig, tryManviGemini bool) (func() (credentials.Secret, error), error) {
	if tryManviGemini && len(pc.KeyEnvs) == 0 {
		resolver := credentials.NewResolver()
		if _, err := resolver.Resolve("gemini"); err == nil {
			return func() (credentials.Secret, error) { return resolver.Resolve("gemini") }, nil
		}
	}
	key, from, why := w.modelKey(ctx, name, pc.KeyEnvs, pc.KeychainService)
	if key == "" {
		if tryManviGemini {
			resolver := credentials.NewResolver()
			if _, err := resolver.Resolve("gemini"); err == nil {
				return func() (credentials.Secret, error) { return resolver.Resolve("gemini") }, nil
			}
		}
		envHint := "no key environment variable is configured"
		if len(pc.KeyEnvs) > 0 {
			envHint = strings.Join(pc.KeyEnvs, " or ") + " is not set"
		}
		if why != "" {
			return nil, fmt.Errorf("provider %q: %s; %s", name, envHint, why)
		}
		return nil, fmt.Errorf("provider %q: %s", name, envHint)
	}
	source := "environment"
	if from == keyFromKeychain {
		source = "login Keychain item " + pc.KeychainService
	}
	return func() (credentials.Secret, error) {
		return credentials.NewSecret(key, source), nil
	}, nil
}

// openAICompatProvider wraps openaicompat.Adapter to satisfy llm.Provider and
// the optional budget/transport contracts checked by budget.Provider.
type openAICompatProvider struct {
	*openaicompat.Adapter
	defaultMaxTokens int
	// models state the limits of the models the provider's list described.
	models []config.LLMModelChoice
}

var (
	_ llm.Provider                   = (*openAICompatProvider)(nil)
	_ transport.AttemptGatedProvider = (*openAICompatProvider)(nil)
	_ budget.MaxTokensReporter       = (*openAICompatProvider)(nil)
	_ llm.ReasoningReplayer          = (*openAICompatProvider)(nil)
)

func (p *openAICompatProvider) Capability(model string) (llm.Capability, bool) {
	if strings.TrimSpace(model) == "" {
		return llm.Capability{}, false
	}
	window := 128_000
	if i := slices.IndexFunc(p.models, func(m config.LLMModelChoice) bool { return m.ID == model }); i >= 0 && p.models[i].ContextWindow > 0 {
		window = p.models[i].ContextWindow
	}
	return llm.Capability{
		Provider:          p.Name(),
		Model:             model,
		ContextWindow:     window,
		MaxOutputTokens:   p.defaultMaxTokens,
		SupportsTools:     true,
		SupportsStreaming: true,
	}, true
}

// AttemptGateSupported is true because openaicompat.Adapter.Stream routes every
// HTTP attempt through transport.Client.PostStream.
func (p *openAICompatProvider) AttemptGateSupported() bool { return true }

func (p *openAICompatProvider) AppliedMaxTokens(req llm.Request) int {
	if req.MaxTokens > 0 {
		return req.MaxTokens
	}
	return p.defaultMaxTokens
}

func (p *openAICompatProvider) ReplayableOn(fromModel, toModel string) bool { return false }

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
