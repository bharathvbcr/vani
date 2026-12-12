package main

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/bharathvbcr/Vani/internal/config"
	"github.com/bharathvbcr/Vani/internal/contacts"
	"github.com/bharathvbcr/Vani/internal/cover"
	"github.com/bharathvbcr/Vani/internal/decide/fmbackend"
	"github.com/bharathvbcr/Vani/internal/decide/llmbackend"
	"github.com/bharathvbcr/Vani/internal/egress"
	"github.com/bharathvbcr/Vani/internal/jobcategory"
	"github.com/bharathvbcr/Vani/internal/track"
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
	d := w.cfg.Decide
	p, ok := d.DecisionProvider()
	if !ok {
		return c, fmt.Errorf("decide.provider %q is not a decision provider", d.Provider)
	}
	c.Name, c.Model = d.DecisionName(), d.DecisionModel()
	c.Endpoint = p.Endpoint
	if endpoint != "" {
		c.Endpoint = endpoint
	}
	c.InputUSDPerMTok = p.InputUSDPerMTok
	if p.Gemini {
		c.Wire = jev.WireGemini
	}
	if p.ID == config.DecisionOpenRouter {
		c.KeyEnv, c.Getenv = d.OpenRouterKeyEnv, w.openRouterGetenv
		return c, nil
	}
	key, _, why := w.decisionKey()
	if key == "" {
		msg := fmt.Sprintf("%s is not set", strings.Join(p.KeyEnvs, " or "))
		if why != "" {
			msg += " and " + why
		}
		return c, fmt.Errorf("%w (%s): %s", errNoDecisionKey, p.ID, msg)
	}
	c.Key = key
	return c, nil
}

// jarvisScrubTimeout bounds reading available Jarvis catalog entries once per
// wired host instance for decision-transport scrubbing.
const jarvisScrubTimeout = 5 * time.Second

// decisionScrubConfig loads owner identity strings once per wired host
// instance from track.LoadWords, cover.LetterheadLines, and available Jarvis
// catalog entries. Raw owner strings are never logged.
func (w *wired) decisionScrubConfig(ctx context.Context) llmbackend.ScrubBackendConfig {
	w.ownerOnce.Do(func() {
		var cfg llmbackend.ScrubBackendConfig
		if words, err := track.LoadWords(track.Dir(w.cfg, w.stateDir)); err != nil {
			if w.warn != nil {
				w.warnf("decision scrub: %v", err)
			}
		} else if owner := words.OwnerOnly(); owner.Personal {
			cfg.HasOwner = func(s string) bool { return len(owner.Found(s)) > 0 }
			cfg.ScrubOwner = func(s string) string {
				out, _ := owner.Redact(s)
				return out
			}
		}
		if lines := cover.LetterheadLines(w.cfg.KB.BaseSelection, w.cfg.KB.Bank); len(lines) > 0 {
			cfg.OwnerStrings = append(cfg.OwnerStrings, lines...)
		}
		if ctx == nil {
			ctx = context.Background()
		}
		jctx, cancel := context.WithTimeout(ctx, jarvisScrubTimeout)
		defer cancel()
		if cat := openCatalog(); cat != nil {
			if keys, err := cat.List(jctx); err == nil {
				seen := map[string]bool{}
				for _, k := range keys {
					if !contacts.Known(k) || seen[k] {
						continue
					}
					seen[k] = true
					if val, err := cat.Get(jctx, k); err == nil && strings.TrimSpace(val) != "" {
						cfg.OwnerStrings = append(cfg.OwnerStrings, val)
					}
				}
			}
		}
		w.ownerScrub = cfg
	})
	return w.ownerScrub
}

// wrapDecisionBackend wraps b in a ScrubbingBackend configured with this
// wired host's owner identity strings.
func (w *wired) wrapDecisionBackend(ctx context.Context, b decide.Backend) decide.Backend {
	return llmbackend.NewScrubbingBackend(b, w.decisionScrubConfig(ctx))
}

// newDecisionBackend configures and constructs a jev.Backend wrapped in
// ScrubbingBackend so every command that builds a decision client via
// decisionJev inherits transport privacy protection automatically.
func (w *wired) newDecisionBackend(ctx context.Context, c jev.Config, endpoint string, d egress.Doer) (decide.Backend, error) {
	jc, err := w.decisionJev(c, endpoint)
	if err != nil {
		return nil, err
	}
	jb, err := jev.New(jc, d)
	if err != nil {
		return nil, err
	}
	return w.wrapDecisionBackend(ctx, jb), nil
}

// newFMBackend constructs an fmbackend.Backend wrapped in ScrubbingBackend.
func (w *wired) newFMBackend(ctx context.Context, c fmbackend.Config) decide.Backend {
	return w.wrapDecisionBackend(ctx, fmbackend.New(c))
}

// triageInstructions is the per-slot question map for the run's unified
// triage question: nil for OpenRouter, whose Liquid model was validated on the
// combined prompt (its requests stay byte-identical), and every slot's own
// question for SubQ and Gemini, which answer each named question on its own and
// never show the model the key (Google's docs say so; SubQ's do not say).
func triageInstructions(d config.Decide) map[string]string {
	if d.ProviderID() == config.DecisionOpenRouter {
		return nil
	}
	return jobcategory.UnifiedInstructions()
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
	d := w.cfg.Decide
	p, ok := d.DecisionProvider()
	switch {
	case !ok:
		return "", "", ""
	case p.ID == config.DecisionOpenRouter:
		return w.openRouterKey(d.OpenRouterKeyEnv)
	}
	return w.modelKey(p.ID, p.KeyEnvs, p.KeychainService)
}
