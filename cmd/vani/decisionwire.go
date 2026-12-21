package main

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/bharathvbcr/Vani/internal/config"
	"github.com/bharathvbcr/Vani/internal/decide/jdtriage"
	"github.com/bharathvbcr/Vani/internal/decide/llmbackend"
	"github.com/bharathvbcr/Vani/internal/egress"
	"github.com/bharathvbcr/Vani/internal/jobcategory"
	"github.com/bharathvbcr/decide"
	"github.com/bharathvbcr/decide/jev"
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
	p, ok := rd.DecisionProvider()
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
	jc, err := w.decisionJevSpec(rd, c, endpoint)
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

// triageInstructions is the per-slot question map for the run's unified
// triage question: nil for OpenRouter, whose Liquid model was validated on the
// combined prompt (its requests stay byte-identical), and every slot's own
// question for SubQ and Gemini, which answer each named question on its own and
// never show the model the key (Google's docs say so; SubQ's do not say).
func triageInstructions(d config.Decide) map[string]string {
	return triageInstructionsFor(d.ProviderID(), d)
}

func triageInstructionsFor(providerID string, d config.Decide) map[string]string {
	if providerID == config.DecisionOpenRouter {
		return nil
	}
	instr := jobcategory.UnifiedInstructions()
	if d.DomainFit {
		instr[jdtriage.SlotDomainFit] = jdtriage.DomainFitPrompt
	}
	return instr
}

// decisionWhere names where the decision model is asked, for a dry run's
// account of what a command will send: the provider's host.
func decisionWhere(d config.Decide) string {
	if p, ok := d.DecisionProvider(); ok {
		return p.Host
	}
	return "decide.provider " + d.Provider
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
	p, ok := rd.DecisionProvider()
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
