package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"time"

	"github.com/bharathvbcr/Manvi/manvi/llm"
	"github.com/bharathvbcr/Vani/internal/config"
	"github.com/bharathvbcr/Vani/internal/decide/fielddecide"
	"github.com/bharathvbcr/Vani/internal/decide/fieldtriage"
	"github.com/bharathvbcr/Vani/internal/decide/fmbackend"
	"github.com/bharathvbcr/Vani/internal/decide/llmbackend"
	"github.com/bharathvbcr/Vani/internal/draft"
	"github.com/bharathvbcr/Vani/internal/egress"
	"github.com/bharathvbcr/Vani/internal/suggest"
	"github.com/bharathvbcr/decide"
	"github.com/bharathvbcr/decide/jev"
	"github.com/bharathvbcr/decide/lappi"
)

// maxSuggestInput caps the request read from stdin: 60 labels and a posting.
const maxSuggestInput = 256 << 10

// suggestInput is where `vani suggest` reads its request. Tests replace it.
var suggestInput io.Reader = os.Stdin

// suggestDecider builds the field-triage router. Tests replace it.
var suggestDecider = func(w *wired, p llm.Provider) (decide.Decider, error) { return w.fieldRouter(p) }

// Test seams matching kbmatchEndpoint/kbmatchDoer for loopback HTTP spy tests.
var (
	suggestDecisionEndpoint string
	suggestDecisionDoer     = func(cfg config.Config) (egress.Doer, error) {
		return egress.New(egress.Config{AllowedHosts: cfg.AllowedHosts})
	}
)

// suggestReply is the one JSON object `vani suggest` writes.
type suggestReply struct {
	Fields []suggest.Suggestion `json:"fields,omitempty"`
	Error  string               `json:"error,omitempty"`
	Code   string               `json:"code,omitempty"`
}

// cmdSuggest reads one page's new fields (JSON) on stdin and writes one reply
// (JSON) on stdout: {"fields":[...]} or {"error","code"}. The decision model
// sorts each field by its label; Claude (the configured Manvi provider) drafts
// only the fields read as essays, from the same daily ledger as `vani draft`.
func (e *env) cmdSuggest(args []string) error {
	fs := e.newFlags("suggest")
	if err := parse(fs, args); err != nil {
		return err
	}
	start := time.Now()
	out, code, err := e.suggestOnce()
	reply := suggestReply{Fields: out}
	if err != nil {
		reply = suggestReply{Error: err.Error(), Code: code}
		e.recordOutcome(suggest.FailureOutcome(suggest.OpSuggest, start, code))
	}
	return e.writeReply(reply, err)
}

func (e *env) suggestOnce() ([]suggest.Suggestion, string, error) {
	raw, err := io.ReadAll(io.LimitReader(suggestInput, maxSuggestInput+1))
	if err != nil {
		return nil, draft.CodeBadRequest, fmt.Errorf("suggest: read request: %w", err)
	}
	if len(raw) > maxSuggestInput {
		return nil, draft.CodeBadRequest, fmt.Errorf("suggest: request larger than %d bytes", maxSuggestInput)
	}
	var req suggest.Request
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil {
		return nil, draft.CodeBadRequest, fmt.Errorf("suggest: request is not a suggest request: %w", err)
	}
	if err := req.Validate(); err != nil {
		return nil, draft.CodeBadRequest, err
	}

	cfg, err := e.loadPromptConfig(false)
	if err != nil {
		return nil, codeConfig, err
	}
	draftLLM := cfg.ResolveLLMWorkflow(config.WorkflowDraft)
	ftLLM := cfg.ResolveLLMWorkflow(config.WorkflowFieldTriage)
	if !draftLLM.Configured() && !ftLLM.Configured() {
		return nil, codeConfig, errors.New("suggest: no llm provider is configured")
	}
	ctx, cancel := signalContext()
	defer cancel()

	ident, err := loadOwnerIdentity(ctx, cfg, e.stateDir, openCatalog())
	if err != nil {
		return nil, codeConfig, fmt.Errorf("suggest: %w", err)
	}
	w := &wired{cfg: cfg, workflow: config.WorkflowDraft, stateDir: e.stateDir, warn: e.stderr, ownerIdent: ident}
	// One metered provider for triage and drafts when they share a provider.
	p, err := draftProvider(ctx, w)
	if err != nil {
		return nil, codeConfig, err
	}
	jarvisMatch, code, err := e.loadIdentifyingMatcher(ctx, cfg, "suggest")
	if err != nil {
		return nil, code, err
	}
	// Owner identity (track words, letterhead, Jarvis catalog via loadOwnerIdentity)
	// and the Jarvis contact identifying words (loadIdentifyingMatcher) both gate
	// the drafts and the engine: a field either one flags is not sent.
	hasIdentifying := combineIdentifyingMatchers(jarvisMatch, ident.HasIdentifying)
	var d pageDrafter
	dr, code, err := e.drafterWithIdentifying(ctx, cfg, p, 0, hasIdentifying)
	switch {
	case err == nil:
		d = dr
	case code == codeKB:
		// An unreadable knowledge base costs the drafts and the answers, not the
		// triage: every field is still sorted, and the essays, facts and choices come
		// back failed with code kb.
		fmt.Fprintf(e.stderr, "vani: suggest: %v; nothing will be drafted or answered\n", err)
		d = kbFailedDrafter{err: &draft.Error{Code: draft.CodeKB, Err: err}}
	default:
		return nil, code, err
	}
	router, err := suggestDecider(w, p)
	if err != nil {
		return nil, codeConfig, err
	}
	out, err := suggest.Engine{D: router, Drafter: d, Answerer: d, HasIdentifying: hasIdentifying, Record: e.recordOutcome}.Run(ctx, req)
	if err != nil {
		code := draft.CodeProvider
		if errors.Is(err, suggest.ErrBadRequest) {
			code = draft.CodeBadRequest
		}
		return nil, code, err
	}
	return out, "", nil
}

// pageDrafter is what a suggest page needs of the drafter: essay drafts and the
// batched fact and choice answers (draft.Drafter does both).
type pageDrafter interface {
	suggest.Drafter
	suggest.Answerer
}

// kbFailedDrafter stands in for the drafter when the knowledge base did not
// load: every draft and answer fails with the same code, so suggest can still
// triage.
type kbFailedDrafter struct{ err error }

func (k kbFailedDrafter) Draft(context.Context, draft.Request) (draft.Result, error) {
	return draft.Result{}, k.err
}

func (k kbFailedDrafter) Answer(context.Context, draft.AnswerRequest) (draft.AnswerResult, error) {
	return draft.AnswerResult{}, k.err
}

// fieldRouter is the decision chain for career.form_field: the on-device Apple
// model (labels only; free, and absent or refusing on a Mac without Apple
// Intelligence, so the next backend answers), the fieldtriage/autofill_decision
// cloud decision model when configured (falling back to global decide), then
// the fieldtriage LLM fallback (falling back to llm.triage_model).
func (w *wired) fieldRouter(p llm.Provider) (decide.Decider, error) {
	ctx := context.Background()
	ident, err := w.ownerIdentity(ctx)
	if err != nil {
		return nil, fmt.Errorf("suggest: %w", err)
	}
	sc := ident.Scrubber()
	var backends []decide.Backend
	backends = append(backends, logErrors(llmbackend.WrapBackendWithScrubber(fmbackend.New(fmbackend.Config{Descriptions: fieldtriage.Descriptions()}), sc, llmbackend.ScrubModeAuto), w.warnf, nil))
	ftDec := w.cfg.ResolveDecisionWorkflow(config.WorkflowFieldTriage)
	if ftDec.Configured() {
		spend, err := decide.NewDailyCap(filepath.Join(w.stateDir, "budget", openRouterBudgetFile), w.cfg.Decide.DailyUSD.OpenRouter)
		if err != nil {
			return nil, fmt.Errorf("openrouter budget: %w", err)
		}
		d, err := suggestDecisionDoer(w.cfg)
		if err != nil {
			return nil, err
		}
		jb, err := w.decisionBackendFor(ctx, config.WorkflowFieldTriage, jev.Config{
			Descriptions: fieldtriage.Descriptions(),
			Spend:        spend,
			SpendKey:     openRouterSpendKey,
		}, suggestDecisionEndpoint, d)
		if err != nil {
			w.warnf("%s (%s) disabled: %v", ftDec.Provider, ftDec.Model, err)
		} else {
			backends = append(backends, logErrors(jb, w.warnf, nil))
		}
	}
	ftLLM := w.cfg.ResolveLLMWorkflow(config.WorkflowFieldTriage)
	draftLLM := w.cfg.ResolveLLMWorkflow(config.WorkflowDraft)
	llmProv := p
	if ftLLM.Overridden && (llmProv == nil || ftLLM.Provider != draftLLM.Provider || ftLLM.KeyEnv != draftLLM.KeyEnv || ftLLM.KeychainService != draftLLM.KeychainService) {
		fp, err := w.providerFor(ctx, config.WorkflowFieldTriage)
		if err != nil {
			w.warnf("fieldtriage llm (%s/%s) disabled: %v", ftLLM.Provider, ftLLM.Model, err)
		} else {
			llmProv = fp
		}
	}
	if llmProv != nil && ftLLM.Model != "" {
		lb, err := llmbackend.New(llmProv, llmbackend.Config{Model: ftLLM.Model})
		if err != nil {
			return nil, fmt.Errorf("llm backend: %w", err)
		}
		backends = append(backends, logErrors(llmbackend.WrapBackendWithScrubber(lb, sc, llmbackend.ScrubModeAuto), w.warnf, nil))
	}
	return decide.NewRouter(backends...), nil
}

// fieldDecider builds a provider-agnostic fielddecide.Asker when
// workflows.autofill_decision is configured (to a cloud decision provider or
// lappi), or when decide.field_decisions is enabled with lappi.
func (w *wired) fieldDecider(ctx context.Context, d egress.Doer) (*fielddecide.Asker, error) {
	rd := w.cfg.ResolveDecisionWorkflow(config.WorkflowAutofillDecision)
	if !rd.Overridden && !w.cfg.Decide.FieldDecisions {
		return fielddecide.New(false, nil, w.stateDir), nil
	}
	if rd.Provider == config.WorkflowLappi {
		if w.cfg.Decide.Lappi == nil {
			return fielddecide.New(true, nil, w.stateDir), nil
		}
		lb, err := lappi.NewBackend(lappi.BackendConfig{
			App:     "vani",
			Socket:  w.cfg.Decide.Lappi.Socket,
			Timeout: time.Duration(w.cfg.Decide.Lappi.TimeoutMS) * time.Millisecond,
		})
		if err != nil {
			return nil, fmt.Errorf("autofill_decision lappi: %w", err)
		}
		return fielddecide.New(true, lb, w.stateDir), nil
	}
	if !rd.Configured() {
		return fielddecide.New(false, nil, w.stateDir), nil
	}
	spend, err := decide.NewDailyCap(filepath.Join(w.stateDir, "budget", openRouterBudgetFile), w.cfg.Decide.DailyUSD.OpenRouter)
	if err != nil {
		return nil, fmt.Errorf("autofill_decision budget: %w", err)
	}
	if d == nil {
		d, err = suggestDecisionDoer(w.cfg)
		if err != nil {
			return nil, err
		}
	}
	jb, err := w.decisionBackendFor(ctx, config.WorkflowAutofillDecision, jev.Config{
		Spend:    spend,
		SpendKey: openRouterSpendKey,
	}, suggestDecisionEndpoint, d)
	if err != nil {
		return nil, err
	}
	return fielddecide.New(true, jb, w.stateDir), nil
}
