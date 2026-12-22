package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"time"

	"github.com/bharathvbcr/Manvi/manvi/llm"
	"github.com/bharathvbcr/Vani/internal/config"
	"github.com/bharathvbcr/Vani/internal/decide/fielddecide"
	"github.com/bharathvbcr/Vani/internal/decide/fieldtriage"
	"github.com/bharathvbcr/Vani/internal/draft"
	"github.com/bharathvbcr/Vani/internal/egress"
	"github.com/bharathvbcr/Vani/internal/jarvisio"
	"github.com/bharathvbcr/Vani/internal/suggest"
	"github.com/bharathvbcr/decide"
	"github.com/bharathvbcr/decide/jev"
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
		return egress.New(decisionEgressConfig(cfg.AllowedHosts))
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

	cfg, err := e.loadConfig()
	if err != nil {
		return nil, codeConfig, err
	}
	ctx, cancel := signalContext()
	defer cancel()

	// One Jarvis read serves the owner identity and the contact matcher below,
	// and its failure keeps its own code.
	var jarvisValues map[string]string
	var ident *ownerIdentity
	if _, configured := autofillJarvisStore(); configured {
		jarvisValues, err = loadJarvisContactMap(ctx)
		if err != nil {
			return nil, jarvisio.CodeUnavailable, fmt.Errorf("suggest: %w", err)
		}
		ident, err = loadOwnerIdentityWithJarvisStrings(cfg, e.stateDir, jarvisContactStrings(jarvisValues))
	} else {
		ident, err = loadOwnerIdentity(ctx, cfg, e.stateDir, openCatalog())
	}
	if err != nil {
		return nil, codeConfig, fmt.Errorf("suggest: %w", err)
	}
	// Checked on the identity just loaded, not on a second Jarvis read.
	if err := checkPromptSummaryWithIdentity(cfg, e.stateDir, false, ident); err != nil {
		return nil, codeConfig, err
	}
	draftLLM := cfg.ResolveLLMWorkflow(config.WorkflowDraft)
	ftLLM := cfg.ResolveLLMWorkflow(config.WorkflowFieldTriage)
	if !draftLLM.Configured() && !ftLLM.Configured() {
		return nil, codeConfig, errors.New("suggest: no llm provider is configured")
	}
	w := &wired{cfg: cfg, workflow: config.WorkflowDraft, stateDir: e.stateDir, warn: e.stderr, ownerIdent: ident}
	// One metered provider for triage and drafts when they share a provider.
	p, err := draftProvider(ctx, w)
	if err != nil {
		return nil, codeConfig, err
	}
	jarvisMatch, code, err := e.identifyingMatcherFor(cfg, "suggest", jarvisValues)
	if err != nil {
		return nil, code, err
	}
	// Owner identity (track words, letterhead, Jarvis catalog)
	// and the Jarvis contact identifying words (identifyingMatcherFor) both gate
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
	// p is the draft workflow's provider. A fieldtriage entry that names another
	// provider or key gets its own; without a model the LLM tier is left out.
	ftLLM, draftLLM := w.cfg.ResolveLLMWorkflow(config.WorkflowFieldTriage), w.cfg.ResolveLLMWorkflow(config.WorkflowDraft)
	if ftLLM.Overridden && (p == nil || ftLLM.Provider != draftLLM.Provider || ftLLM.KeyEnv != draftLLM.KeyEnv || ftLLM.KeychainService != draftLLM.KeychainService) {
		fp, err := w.providerFor(ctx, config.WorkflowFieldTriage)
		if err != nil {
			w.warnf("fieldtriage llm (%s/%s) disabled: %v", ftLLM.Provider, ftLLM.Model, err)
		} else {
			p = fp
		}
	}
	tiers := []decisionTier{tierFM, tierDecision}
	if p != nil && ftLLM.Model != "" {
		tiers = append(tiers, tierLLM)
	}
	rt, err := w.buildDecisionRouter(ctx, decisionProfile{
		Name:             "suggest",
		Workflow:         config.WorkflowFieldTriage,
		Tiers:            tiers,
		Descriptions:     fieldtriage.Descriptions(),
		Endpoint:         suggestDecisionEndpoint,
		DoerFunc:         suggestDecisionDoer,
		Provider:         p,
		LogErrors:        true,
		OptionalDecision: true,
	})
	if err != nil {
		return nil, fmt.Errorf("suggest: %w", err)
	}
	return rt, nil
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
		lb, err := w.buildLocalLappiBackend(w.fieldDecideProfile())
		if err != nil {
			return nil, fmt.Errorf("autofill_decision lappi: %w", err)
		}
		if lb == nil { // not a typed nil in the backend interface
			return fielddecide.New(true, nil, w.stateDir), nil
		}
		return fielddecide.New(true, lb, w.stateDir), nil
	}
	if !rd.Configured() {
		return fielddecide.New(false, nil, w.stateDir), nil
	}
	spend, err := w.sharedDecisionDailyCap()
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
