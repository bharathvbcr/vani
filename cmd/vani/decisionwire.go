package main

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/bharathvbcr/Manvi/manvi/llm"
	"github.com/bharathvbcr/Vani/internal/config"
	"github.com/bharathvbcr/Vani/internal/decide/fielddecide"
	"github.com/bharathvbcr/Vani/internal/decide/fmbackend"
	"github.com/bharathvbcr/Vani/internal/decide/jdtriage"
	"github.com/bharathvbcr/Vani/internal/decide/llmbackend"
	"github.com/bharathvbcr/Vani/internal/decide/skillpick"
	"github.com/bharathvbcr/Vani/internal/egress"
	"github.com/bharathvbcr/Vani/internal/jobcategory"
	"github.com/bharathvbcr/Vani/internal/semantic"
	"github.com/bharathvbcr/decide"
	"github.com/bharathvbcr/decide/jev"
	"github.com/bharathvbcr/decide/lappi"
)

// errNoDecisionKey is decisionJev's error for a SubQ or Gemini decision model
// with no key in the environment or the Keychain. The backend is then off,
// exactly as an OpenRouter model without a key is.
var errNoDecisionKey = errors.New("no API key for the decision model")

// decisionJev fills c with the configured decision model, so every client vani
// builds for it (the run, suggest, contacts, notes, kbmatch) reaches the same
// provider with the same model, name, wire, price and key. Callers set the
// question's fields (Descriptions, Instructions, State) and the spend.
//
// endpoint, when not empty, replaces the provider's Decisions URL: the test
// seams notesEndpoint and kbmatchEndpoint. A SubQ or Gemini key travels to
// whatever URL that names; an OpenRouter key from the environment still goes
// only to openrouter.ai (decide/jev's rule).
//
// The OpenRouter key keeps its path (decide.openrouter_key_env through
// openRouterGetenv). SubQ's and Gemini's keys are resolved here, environment
// first and then the provider's Keychain item, and passed as Config.Key: jev
// sends an environment key to openrouter.ai only, and sends no Authorization
// at all to another host without Config.Key.
func (w *wired) decisionJev(c jev.Config, endpoint string) (jev.Config, error) {
	return w.decisionJevForCtx(context.Background(), config.WorkflowTriage, c, endpoint)
}

func (w *wired) decisionJevCtx(ctx context.Context, c jev.Config, endpoint string) (jev.Config, error) {
	return w.decisionJevForCtx(ctx, config.WorkflowTriage, c, endpoint)
}

// decisionJevFor fills c with the decision model resolved for workflow.
func (w *wired) decisionJevFor(workflow string, c jev.Config, endpoint string) (jev.Config, error) {
	return w.decisionJevForCtx(context.Background(), workflow, c, endpoint)
}

func (w *wired) decisionJevForCtx(ctx context.Context, workflow string, c jev.Config, endpoint string) (jev.Config, error) {
	rd := w.cfg.ResolveDecisionWorkflow(workflow)
	return w.decisionJevSpecCtx(ctx, rd, c, endpoint)
}

func (w *wired) decisionJevSpec(rd config.ResolvedDecision, c jev.Config, endpoint string) (jev.Config, error) {
	return w.decisionJevSpecCtx(context.Background(), rd, c, endpoint)
}

func (w *wired) decisionJevSpecCtx(ctx context.Context, rd config.ResolvedDecision, c jev.Config, endpoint string) (jev.Config, error) {
	p, ok := w.cfg.DecisionProviderFor(rd)
	if !ok {
		return c, fmt.Errorf("workflow %s: provider %q is not a cloud decision provider", rd.Workflow, rd.Provider)
	}
	c.Name, c.Model = rd.DecisionName(), rd.Model
	c.Endpoint = p.Endpoint
	if endpoint != "" {
		c.Endpoint = endpoint
	}
	c.InputUSDPerMTok = p.InputUSDPerMTok
	if p.Gemini {
		c.Wire = jev.WireGemini
	}
	if p.ID == config.DecisionOpenRouter {
		keyEnv := rd.KeyEnv
		if keyEnv == "" {
			keyEnv = w.cfg.Decide.OpenRouterKeyEnv
		}
		if rd.KeychainService != "" && rd.KeychainService != p.KeychainService {
			key, _, why := w.decisionKeyForCtx(ctx, rd)
			if key == "" {
				return c, fmt.Errorf("%w: workflow %s needs %s or login Keychain item %s (%s)", errNoDecisionKey, rd.Workflow, keyEnv, rd.KeychainService, why)
			}
			c.Key = key
			return c, nil
		}
		c.KeyEnv, c.Getenv = keyEnv, w.openRouterGetenvCtx(ctx)
		return c, nil
	}
	key, _, why := w.decisionKeyForCtx(ctx, rd)
	if key == "" {
		envs := p.KeyEnvs
		if rd.KeyEnv != "" {
			envs = append([]string{rd.KeyEnv}, envs...)
		}
		msg := fmt.Sprintf("%s is not set", strings.Join(envs, " or "))
		if why != "" {
			msg += " and " + why
		}
		return c, fmt.Errorf("%w (%s): %s", errNoDecisionKey, p.ID, msg)
	}
	c.Key = key
	return c, nil
}

// decisionBackend builds the configured cloud decision backend (jev.New) and
// wraps it with the unified owner-identity transport scrubber in ScrubModeAuto.
// It fails closed when owner identity cannot be loaded.
//
// When c already carries a resolved Model and Endpoint (as prepared by
// decisionBackendSpec via decisionJevSpec), those values are used directly;
// otherwise decisionJev fills c for the default triage workflow.
func (w *wired) decisionBackend(ctx context.Context, c jev.Config, endpoint string, d egress.Doer) (decide.Backend, error) {
	ident, err := w.ownerIdentity(ctx)
	if err != nil {
		return nil, err
	}
	jc := c
	if jc.Model == "" || jc.Endpoint == "" {
		jc, err = w.decisionJevCtx(ctx, c, endpoint)
		if err != nil {
			return nil, err
		}
	}
	jb, err := jev.New(jc, d)
	if err != nil {
		return nil, err
	}
	return llmbackend.WrapBackendWithScrubber(jb, ident.Scrubber(), llmbackend.ScrubModeAuto), nil
}

// decisionBackendFor builds the scrubbed cloud decision backend for workflow.
func (w *wired) decisionBackendFor(ctx context.Context, workflow string, c jev.Config, endpoint string, d egress.Doer) (decide.Backend, error) {
	rd := w.cfg.ResolveDecisionWorkflow(workflow)
	return w.decisionBackendSpec(ctx, rd, c, endpoint, d)
}

func (w *wired) decisionBackendSpec(ctx context.Context, rd config.ResolvedDecision, c jev.Config, endpoint string, d egress.Doer) (decide.Backend, error) {
	jc, err := w.decisionJevSpecCtx(ctx, rd, c, endpoint)
	if err != nil {
		return nil, err
	}
	return w.decisionBackend(ctx, jc, "", d)
}

// triageExtraSlots returns the additive slots appended to triage questions via
// jdtriage.Triager.ExtraSlots: always category, plus domain_fit when enabled.
func triageExtraSlots(d config.Decide) []decide.Slot {
	slots := []decide.Slot{jobcategory.DecideSlot()}
	if d.DomainFit {
		slots = append(slots, jdtriage.DomainFitSlot())
	}
	return slots
}

// triageDescriptions returns the slot -> option -> description map for
// decision-model backends: unified triage + category, plus domain_fit when
// enabled.
func triageDescriptions(d config.Decide) map[string]map[string]string {
	desc := jobcategory.UnifiedDescriptions()
	if d.DomainFit {
		desc[jdtriage.SlotDomainFit] = jdtriage.DomainFitDescriptions()
	}
	return desc
}

// triagePerSlotInstructions returns the per-slot question map for every unified
// triage slot: all jdtriage families plus category, and domain_fit when enabled.
func triagePerSlotInstructions(d config.Decide) map[string]string {
	instr := jobcategory.UnifiedInstructions()
	if d.DomainFit {
		instr[jdtriage.SlotDomainFit] = jdtriage.DomainFitPrompt
	}
	return instr
}

// triageInstructions is the per-slot question map for the run's unified
// triage question: nil for providers configured with CombinedTriagePrompt
// (keeping OpenRouter's Liquid requests byte-identical), and every slot's own
// question for providers that answer each named question on its own.
func triageInstructions(cfg config.Config) map[string]string {
	p, _ := cfg.LookupDecisionProvider(cfg.Decide.Provider)
	return triageInstructionsFor(p, cfg.Decide.DomainFit)
}

func triageInstructionsFor(p config.DecisionProvider, domainFit bool) map[string]string {
	if p.CombinedTriagePrompt {
		return nil
	}
	return triagePerSlotInstructions(config.Decide{DomainFit: domainFit})
}

// decisionWhere names where the decision model is asked, for a dry run's
// account of what a command will send: the provider's host.
func decisionWhere(cfg config.Config) string {
	if p, ok := cfg.LookupDecisionProvider(cfg.Decide.Provider); ok {
		return p.Host
	}
	return "decide.provider " + cfg.Decide.Provider
}

// decisionKey is the configured decision model's key, where it came from and,
// when there is none, why the Keychain gave none: openRouterKey for OpenRouter,
// else the provider's variables and then its Keychain item. Never logged.
func (w *wired) decisionKey() (key, from, why string) {
	return w.decisionKeyCtx(context.Background())
}

func (w *wired) decisionKeyCtx(ctx context.Context) (key, from, why string) {
	return w.decisionKeyForCtx(ctx, w.cfg.ResolveDecisionWorkflow(config.WorkflowTriage))
}

// decisionKeyFor resolves the API key for one workflow's decision backend.
func (w *wired) decisionKeyFor(rd config.ResolvedDecision) (key, from, why string) {
	return w.decisionKeyForCtx(context.Background(), rd)
}

func (w *wired) decisionKeyForCtx(ctx context.Context, rd config.ResolvedDecision) (key, from, why string) {
	p, ok := w.cfg.DecisionProviderFor(rd)
	if !ok {
		return "", "", "decision provider " + rd.Provider + " is unknown"
	}
	kc := p.KeychainService
	if rd.KeychainService != "" {
		kc = rd.KeychainService
	}
	var envs []string
	if rd.KeyEnv != "" {
		envs = append(envs, rd.KeyEnv)
	}
	if p.ID == config.DecisionOpenRouter {
		keyEnv := rd.KeyEnv
		if keyEnv == "" {
			keyEnv = w.cfg.Decide.OpenRouterKeyEnv
		}
		if kc == p.KeychainService {
			return w.openRouterKey(ctx, keyEnv)
		}
		if keyEnv != "" && len(envs) == 0 {
			envs = append(envs, keyEnv)
		}
		return w.modelKey(ctx, p.ID, envs, kc)
	}
	envs = append(envs, p.KeyEnvs...)
	return w.modelKey(ctx, p.ID, envs, kc)
}

// decisionTier identifies a backend tier that a workflow profile may include.
type decisionTier string

const (
	tierLappi    decisionTier = "lappi"
	tierFM       decisionTier = "fm"
	tierDecision decisionTier = "decision"
	tierLLM      decisionTier = "llm"
	tierLocal    decisionTier = "local"
)

// errLocalOnlyViolation is returned when a LocalOnly workflow profile attempts
// to configure a cloud backend, shadow hook, escalation wrapper, or remote endpoint.
var errLocalOnlyViolation = errors.New("decision router: local-only profile forbids cloud backends, shadow, and escalation")

// decisionProfile declaratively describes how a CLI workflow constructs its
// decide.Router through the central factory.
type decisionProfile struct {
	// Name identifies the workflow for diagnostics and tests.
	Name string
	// Workflow is the config.Workflow* name whose routing (workflows.<name>)
	// picks the provider, model and key of tierDecision and tierLLM. Empty uses
	// the global decide and llm settings.
	Workflow string
	// Tiers lists the allowed backend tiers in fallback order.
	Tiers []decisionTier
	// Descriptions maps slot -> option -> description for decision-model and FM tiers.
	Descriptions map[string]map[string]string
	// Instructions maps slot -> per-slot question for SubQ / Gemini decision models.
	Instructions map[string]string
	// Spend overrides the default shared per-process decide.DailyCap for tierDecision.
	Spend decide.Spend
	// SpendKey overrides openRouterSpendKey when non-empty.
	SpendKey string
	// LocalOnly enforces on-device privacy: cloud tiers (tierDecision, tierLLM),
	// shadow hooks, escalation wrappers, cloud providers, egress doers, and
	// remote endpoints are rejected at construction time.
	LocalOnly bool
	// AllowShadow / Shadow / AllowEscalate declare shadow or escalation wiring.
	// Any of these is rejected when LocalOnly is true.
	AllowShadow   bool
	Shadow        decide.Backend
	AllowEscalate bool
	// Timeout, when positive, is assigned to Router.Timeout.
	Timeout time.Duration
	// Endpoint overrides the decision model URL (test seams).
	Endpoint string
	// Doer or DoerFunc supplies the egress client for tierDecision.
	Doer     egress.Doer
	DoerFunc func(config.Config) (egress.Doer, error)
	// Provider or ProviderFunc supplies the metered llm.Provider for tierLLM.
	// When both are nil, the Workflow's own provider is used when it has one,
	// else w.sharedProvider(ctx).
	Provider     llm.Provider
	ProviderFunc func(context.Context, *wired) (llm.Provider, error)
	// AllowNoneOption is llmbackend.Config.AllowNoneOption for tierLLM: the
	// question itself offers "none" (contacts).
	AllowNoneOption bool
	// LLMModel, when non-empty, overrides the Workflow's model (or, with no
	// Workflow, w.cfg.LLM.EffectiveTriageModel()).
	LLMModel string
	// LLMName overrides the llmbackend backend name when non-empty.
	LLMName string
	// TagLLMModel wraps the LLM backend in modelTagged.
	TagLLMModel bool
	// LappiTasks / LappiRoutes configure the tasks or per-slot routes for tierLappi.
	LappiTasks  []string
	LappiRoutes []lappi.Route
	// LogErrors wraps each constructed backend in logErrors.
	LogErrors bool
	// RecordBackendErrs forwards w.backendErrs to logErrors when LogErrors is true.
	RecordBackendErrs bool
	// OptionalDecision warns and skips tierDecision on budget/key/build errors
	// instead of returning an error.
	OptionalDecision bool
	// OptionalLLM warns and skips tierLLM when the provider/backend cannot be built.
	OptionalLLM bool
	// WarnPrefix prepends a prefix (e.g. "contacts: ") to optional-tier warnings.
	WarnPrefix string
	// OnBackendError observes raw backend errors before Router converts them to
	// Unavailable readings (e.g. jobs retriage mapping budget.ErrExhausted).
	OnBackendError func(backend string, err error)
	// RequireBackend returns errNoBackend when no backend could be built.
	RequireBackend bool
	// Advance records shadow/local warnings into w.noteShadow when true.
	Advance bool
}

// onBuildDecisionRouter is an optional test hook called whenever
// buildDecisionRouter constructs a router. Nil in production.
var onBuildDecisionRouter func(profileName string)

// validateDecisionProfile enforces declarative profile invariants, including
// the strict LocalOnly privacy guard.
func validateDecisionProfile(prof decisionProfile) error {
	if prof.LocalOnly {
		if prof.AllowShadow || prof.Shadow != nil || prof.AllowEscalate {
			return fmt.Errorf("%w (profile %q: shadow/escalation not permitted)", errLocalOnlyViolation, prof.Name)
		}
		if prof.Provider != nil || prof.ProviderFunc != nil || prof.Doer != nil || prof.DoerFunc != nil || prof.Endpoint != "" {
			return fmt.Errorf("%w (profile %q: cloud transport/provider not permitted)", errLocalOnlyViolation, prof.Name)
		}
		for _, t := range prof.Tiers {
			if t == tierDecision || t == tierLLM {
				return fmt.Errorf("%w (profile %q: cloud tier %q not permitted)", errLocalOnlyViolation, prof.Name, t)
			}
		}
	}
	for _, t := range prof.Tiers {
		switch t {
		case tierLappi, tierFM, tierDecision, tierLLM, tierLocal:
		default:
			return fmt.Errorf("decision router: unknown tier %q in profile %q", t, prof.Name)
		}
	}
	return nil
}

// decisionCapEntry caches one *decide.DailyCap per cleaned budget file path
// and cap amount so parallel callers in the same process share one lock and
// ledger instead of double-spending.
type decisionCapEntry struct {
	capUSD float64
	cap    *decide.DailyCap
}

var (
	decisionCapsMu sync.Mutex
	decisionCaps   = map[string]decisionCapEntry{}
)

// sharedDecisionCap returns the process-wide *decide.DailyCap for stateDir's
// OpenRouter/SubQ/Gemini budget file at capUSD.
func sharedDecisionCap(stateDir string, capUSD float64) (*decide.DailyCap, error) {
	path := filepath.Clean(filepath.Join(stateDir, "budget", openRouterBudgetFile))
	decisionCapsMu.Lock()
	defer decisionCapsMu.Unlock()
	if e, ok := decisionCaps[path]; ok && e.capUSD == capUSD && e.cap != nil {
		return e.cap, nil
	}
	c, err := decide.NewDailyCap(path, capUSD)
	if err != nil {
		return nil, err
	}
	decisionCaps[path] = decisionCapEntry{capUSD: capUSD, cap: c}
	return c, nil
}

func (w *wired) sharedDecisionDailyCap() (*decide.DailyCap, error) {
	return sharedDecisionCap(w.stateDir, w.cfg.Decide.DailyUSD.OpenRouter)
}

// errHookBackend observes raw errors returned by inner.Decide before
// decide.Router converts them into Unavailable readings.
type errHookBackend struct {
	decide.Backend
	onErr func(backend string, err error)
}

func (e errHookBackend) Decide(ctx context.Context, q decide.Question) (decide.Answer, error) {
	ans, err := e.Backend.Decide(ctx, q)
	if err != nil && e.onErr != nil {
		e.onErr(e.Backend.Name(), err)
	}
	return ans, err
}

func (w *wired) wrapFactoryBackend(b decide.Backend, prof decisionProfile) decide.Backend {
	if prof.OnBackendError != nil {
		b = errHookBackend{Backend: b, onErr: prof.OnBackendError}
	}
	if prof.LogErrors {
		var sink *backendErrors
		if prof.RecordBackendErrs {
			sink = w.backendErrs
		}
		b = logErrors(b, w.warnf, sink)
	}
	return b
}

// buildDecisionBackends constructs the ordered backend chain for prof,
// enforcing LocalOnly privacy, shared spend caps, owner-identity scrubbing in
// ScrubModeAuto (fail-closed), and uniform error logging.
func (w *wired) buildDecisionBackends(ctx context.Context, prof decisionProfile) ([]decide.Backend, error) {
	if err := validateDecisionProfile(prof); err != nil {
		return nil, err
	}
	if ctx == nil {
		ctx = context.Background()
	}

	var ident *ownerIdentity
	loadIdent := func() (*ownerIdentity, error) {
		if ident != nil {
			return ident, nil
		}
		var err error
		ident, err = w.ownerIdentity(ctx)
		if err != nil {
			return nil, err
		}
		return ident, nil
	}

	decision := w.cfg.ResolveDecisionWorkflow(cmp.Or(prof.Workflow, config.WorkflowTriage))
	var wfLLM config.ResolvedLLM
	if prof.Workflow != "" {
		wfLLM = w.cfg.ResolveLLMWorkflow(prof.Workflow)
	}

	var backends []decide.Backend
	for _, tier := range prof.Tiers {
		switch tier {
		case tierFM:
			id, err := loadIdent()
			if err != nil {
				return nil, err
			}
			fb := llmbackend.WrapBackendWithScrubber(
				fmbackend.New(fmbackend.Config{Descriptions: prof.Descriptions}),
				id.Scrubber(),
				llmbackend.ScrubModeAuto,
			)
			backends = append(backends, w.wrapFactoryBackend(fb, prof))

		case tierDecision:
			if !decision.Configured() {
				if prof.OptionalDecision {
					continue
				}
				return nil, errors.New("no decision model is configured (set decide.openrouter_model)")
			}
			spend := prof.Spend
			if spend == nil {
				dc, err := w.sharedDecisionDailyCap()
				if err != nil {
					if prof.OptionalDecision {
						w.warnf("%sopenrouter budget: %v", prof.WarnPrefix, err)
						continue
					}
					return nil, fmt.Errorf("openrouter budget: %w", err)
				}
				spend = dc
			}
			doer := prof.Doer
			if doer == nil {
				var err error
				if prof.DoerFunc != nil {
					doer, err = prof.DoerFunc(w.cfg)
				} else {
					doer, err = egress.New(decisionEgressConfig(w.cfg.AllowedHosts))
				}
				if err != nil {
					return nil, fmt.Errorf("egress: %w", err)
				}
			}
			spendKey := prof.SpendKey
			if spendKey == "" {
				spendKey = openRouterSpendKey
			}
			jb, err := w.decisionBackendSpec(ctx, decision, jev.Config{
				Descriptions: prof.Descriptions,
				Instructions: prof.Instructions,
				Spend:        spend,
				SpendKey:     spendKey,
			}, prof.Endpoint, doer)
			if err != nil {
				if prof.OptionalDecision {
					w.warnf("%s%s (%s) disabled: %v", prof.WarnPrefix, decision.Provider, decision.Model, err)
					continue
				}
				return nil, fmt.Errorf("decision model: %w", err)
			}
			backends = append(backends, w.wrapFactoryBackend(jb, prof))

		case tierLLM:
			if prof.Provider == nil && prof.ProviderFunc == nil && !wfLLM.Overridden && w.cfg.LLM.Provider == "" {
				if prof.OptionalLLM {
					continue
				}
				return nil, errors.New("llm: no provider is configured")
			}
			id, err := loadIdent()
			if err != nil {
				return nil, err
			}
			p := prof.Provider
			if p == nil {
				switch {
				case prof.ProviderFunc != nil:
					p, err = prof.ProviderFunc(ctx, w)
				case wfLLM.Overridden:
					p, err = w.providerFor(ctx, prof.Workflow)
				default:
					p, err = w.sharedProvider(ctx)
				}
				if err != nil {
					if prof.OptionalLLM {
						w.warnf("%sllm disabled: %v", prof.WarnPrefix, err)
						continue
					}
					return nil, err
				}
			}
			model := cmp.Or(prof.LLMModel, wfLLM.Model, w.cfg.LLM.EffectiveTriageModel())
			lb, err := llmbackend.New(p, llmbackend.Config{Model: model, Name: prof.LLMName, AllowNoneOption: prof.AllowNoneOption})
			if err != nil {
				if prof.OptionalLLM {
					w.warnf("%sllm disabled: %v", prof.WarnPrefix, err)
					continue
				}
				return nil, fmt.Errorf("llm backend: %w", err)
			}
			var b decide.Backend = llmbackend.WrapBackendWithScrubber(lb, id.Scrubber(), llmbackend.ScrubModeAuto)
			if prof.TagLLMModel {
				b = modelTagged{Backend: b, model: model}
			}
			backends = append(backends, w.wrapFactoryBackend(b, prof))

		case tierLappi:
			if w.cfg.Decide.Lappi == nil {
				continue
			}
			lb, err := lappi.NewBackend(lappi.BackendConfig{
				App:     "vani",
				Tasks:   prof.LappiTasks,
				Routes:  prof.LappiRoutes,
				Socket:  w.cfg.Decide.Lappi.Socket,
				Timeout: time.Duration(w.cfg.Decide.Lappi.TimeoutMS) * time.Millisecond,
			})
			if err != nil {
				msg := fmt.Sprintf("lappi disabled: %v", err)
				w.warnf("%s%s", prof.WarnPrefix, msg)
				if prof.Advance {
					w.noteShadow(msg)
				}
				continue
			}
			backends = append(backends, w.wrapFactoryBackend(lb, prof))

		case tierLocal:
			l := w.cfg.Decide.Local
			if l == nil {
				continue
			}
			endpoint := l.Endpoint
			if l.Server != nil {
				endpoint = w.localEndpoint
			}
			lb, err := localBackend(w.cfg.Decide, l, endpoint)
			switch {
			case err != nil && l.Server != nil && !prof.Advance:
				// A pass that asks nothing starts no server (startRun).
			case err != nil:
				msg := fmt.Sprintf("local decision model disabled: %v", err)
				w.warnf("%s%s", prof.WarnPrefix, msg)
				if prof.Advance {
					w.noteShadow(msg)
				}
			default:
				backends = append(backends, w.wrapFactoryBackend(lb, prof))
			}
		}
	}

	if prof.RequireBackend && len(backends) == 0 {
		return nil, errNoBackend
	}
	return backends, nil
}

// buildDecisionRouter is the central router factory for all discrete CLI
// decision workflows.
func (w *wired) buildDecisionRouter(ctx context.Context, prof decisionProfile) (*decide.Router, error) {
	backends, err := w.buildDecisionBackends(ctx, prof)
	if err != nil {
		return nil, err
	}
	return w.newRouterForProfile(prof, backends...), nil
}

// newRouterForProfile wraps already-built backends into a *decide.Router,
// recording the profile in onBuildDecisionRouter and applying Timeout/Shadow.
func (w *wired) newRouterForProfile(prof decisionProfile, backends ...decide.Backend) *decide.Router {
	if onBuildDecisionRouter != nil {
		onBuildDecisionRouter(prof.Name)
	}
	rt := decide.NewRouter(backends...)
	if prof.Timeout > 0 {
		rt.Timeout = prof.Timeout
	}
	if !prof.LocalOnly && prof.Shadow != nil {
		rt.Shadow = prof.Shadow
	}
	return rt
}

// buildLocalLappiBackend builds a *lappi.Backend for a strict LocalOnly
// workflow profile (fielddecide, skillpick). It rejects any non-LocalOnly
// profile or any cloud/shadow/escalation setting at construction time, and
// returns (nil, nil) when Lappi is not configured so the asker abstains cleanly.
func (w *wired) buildLocalLappiBackend(prof decisionProfile) (*lappi.Backend, error) {
	if !prof.LocalOnly {
		return nil, fmt.Errorf("%w (profile %q: must set LocalOnly)", errLocalOnlyViolation, prof.Name)
	}
	if err := validateDecisionProfile(prof); err != nil {
		return nil, err
	}
	for _, t := range prof.Tiers {
		if t != tierLappi {
			return nil, fmt.Errorf("%w (profile %q: local Lappi builder accepts only tierLappi, got %q)", errLocalOnlyViolation, prof.Name, t)
		}
	}
	if onBuildDecisionRouter != nil {
		onBuildDecisionRouter(prof.Name)
	}
	l := w.cfg.Decide.Lappi
	if l == nil {
		return nil, nil
	}
	lb, err := lappi.NewBackend(lappi.BackendConfig{
		App:     "vani",
		Tasks:   prof.LappiTasks,
		Routes:  prof.LappiRoutes,
		Socket:  l.Socket,
		Timeout: time.Duration(l.TimeoutMS) * time.Millisecond,
	})
	if err != nil {
		w.warnf("%s: lappi unavailable: %v", prof.Name, err)
		return nil, nil
	}
	return lb, nil
}

// fieldDecideProfile is the strict LocalOnly profile for form-field decisions.
func (w *wired) fieldDecideProfile() decisionProfile {
	return decisionProfile{
		Name:       "fielddecide",
		LocalOnly:  true,
		Tiers:      []decisionTier{tierLappi},
		LappiTasks: []string{fielddecide.TaskSelect, fielddecide.TaskInput},
	}
}

// skillPickProfile is the strict LocalOnly profile for resume skill picking.
func (w *wired) skillPickProfile() decisionProfile {
	return decisionProfile{
		Name:       "skillpick",
		LocalOnly:  true,
		Tiers:      []decisionTier{tierLappi},
		LappiTasks: []string{skillpick.Task},
	}
}

// localRerank builds the on-device embedding reranker when decide.embed_rerank
// is enabled. When disabled or unavailable, it returns (nil, nil) so callers
// keep deterministic word-overlap ordering without opening the embedder.
func (w *wired) localRerank(ctx context.Context) (*fielddecide.Rerank, func() error) {
	if !w.cfg.Decide.EmbedRerank {
		return nil, nil
	}
	emb, closeEmb, err := openEmbedderForExit(ctx, w.cfg)
	if err != nil || emb == nil {
		return nil, nil
	}
	cacheDir := filepath.Join(w.stateDir, "semantic", "rerank")
	ranker := semantic.NewRanker(emb, cacheDir, semantic.KindQuery, semantic.KindDocument)
	return fielddecide.NewRerank(true, ranker), closeEmb
}

// fieldDecideAsker constructs the local-only fielddecide.Asker gated by
// decide.field_decisions and optional decide.embed_rerank.
func (w *wired) fieldDecideAsker(ctx context.Context) (*fielddecide.Asker, func() error) {
	if !w.cfg.Decide.FieldDecisions {
		return fielddecide.New(false, nil, w.stateDir), nil
	}
	lb, err := w.buildLocalLappiBackend(w.fieldDecideProfile())
	if err != nil {
		w.warnf("fielddecide: %v", err)
		return fielddecide.New(true, nil, w.stateDir), nil
	}
	a := fielddecide.New(true, lb, w.stateDir)
	rr, closeEmb := w.localRerank(ctx)
	if rr != nil {
		a = a.WithRerank(rr)
	}
	return a, closeEmb
}

// skillPickAsker constructs the local-only skillpick.Asker gated by
// decide.skill_pick and optional decide.embed_rerank.
func (w *wired) skillPickAsker(ctx context.Context) (*skillpick.Asker, func() error) {
	if !w.cfg.Decide.SkillPick {
		return skillpick.New(false, nil), nil
	}
	lb, err := w.buildLocalLappiBackend(w.skillPickProfile())
	if err != nil {
		w.warnf("skillpick: %v", err)
		return skillpick.New(true, nil), nil
	}
	a := skillpick.New(true, lb)
	rr, closeEmb := w.localRerank(ctx)
	if rr != nil {
		a = a.WithRerank(rr)
	}
	return a, closeEmb
}
