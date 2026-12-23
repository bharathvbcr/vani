package main

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"time"

	"github.com/bharathvbcr/Manvi/manvi/llm"
	"github.com/bharathvbcr/Vani/internal/agentcli"
	"github.com/bharathvbcr/Vani/internal/autofill"
	"github.com/bharathvbcr/Vani/internal/config"
	"github.com/bharathvbcr/Vani/internal/decide/fielddecide"
	"github.com/bharathvbcr/Vani/internal/decide/fieldtriage"
	"github.com/bharathvbcr/Vani/internal/decide/llmbackend"
	"github.com/bharathvbcr/Vani/internal/draft"
	"github.com/bharathvbcr/Vani/internal/egress"
	"github.com/bharathvbcr/Vani/internal/jarvisio"
	"github.com/bharathvbcr/decide"
	"github.com/bharathvbcr/decide/jev"
)

// autofillInput is where `vani autofill` reads its request. Tests replace it.
var autofillInput io.Reader = os.Stdin

// autofillMaxTokens bounds one review's reply: a page of proposals.
const autofillMaxTokens = 16000

// newAgentCLI builds a CLI provider. Tests replace it with a fake.
var newAgentCLI = func(opt agentcli.Options) (llm.Provider, error) { return agentcli.New(opt) }

// autofillManviProvider is the Manvi provider for the "manvi" choice. Tests replace it.
var autofillManviProvider = func(ctx context.Context, w *wired) (llm.Provider, error) {
	return w.providerFor(ctx, config.WorkflowAutofillReview)
}

// autofillSpecProvider builds an explicit Manvi provider (anthropic, gemini). Tests replace it.
var autofillSpecProvider = func(ctx context.Context, w *wired, spec config.ResolvedLLM) (llm.Provider, error) {
	return w.providerForSpec(ctx, spec)
}

// Test seams for autofill decision backend calls.
var (
	autofillDecisionEndpoint string
	autofillDecisionDoer     = func(cfg config.Config) (egress.Doer, error) {
		return egress.New(decisionEgressConfig(cfg.AllowedHosts))
	}
)

// autofillHome is the user's home folder, for "~/" paths and the CLIs. Tests replace it.
var autofillHome = os.UserHomeDir

// autofillReply is the one JSON object `vani autofill` writes.
type autofillReply struct {
	Provider string `json:"provider,omitempty"`
	Model    string `json:"model,omitempty"`
	// Fields is always written on success, [] when there is nothing to change, so a clean review is told from a
	// reply without one. An error reply leaves it out.
	Fields   *[]autofill.Proposal `json:"fields,omitempty"`
	Kept     int                  `json:"kept"`
	Rejected []autofill.Rejected  `json:"rejected,omitempty"`
	// Withheld counts the personal values kept out of the prompt: a count, never a value or label.
	Withheld int `json:"withheld,omitempty"`
	// FieldDecisions holds local Lappi field proposals (indexes and closed tokens
	// only) when decide.field_decisions is enabled. Omitted when disabled.
	FieldDecisions []fielddecide.Proposal `json:"field_decisions,omitempty"`
	Ms             int64                  `json:"ms,omitempty"`
	Error          string                 `json:"error,omitempty"`
	Code           string                 `json:"code,omitempty"`
}

// cmdAutofill reads one filled form (JSON) on stdin and writes the model's
// validated proposals (JSON) on stdout: {"provider","model","fields":[...],
// "kept","rejected"} or {"error","code"}. --probe instead reports which
// providers can be asked.
func (e *env) cmdAutofill(args []string) error {
	if len(args) > 0 && args[0] == "issues" {
		return e.cmdAutofillIssues(args[1:])
	}
	fs := e.newFlags("autofill")
	probe := fs.Bool("probe", false, "report which providers are installed and configured, as JSON, and ask nothing")
	live := fs.Bool("live", false, "with --probe: ask each CLI provider one tiny question to check its login")
	if err := parse(fs, args); err != nil {
		return err
	}
	if *probe {
		return e.autofillProbe(*live)
	}
	start := time.Now()
	reply, code, err := e.autofillOnce()
	reply.Ms = time.Since(start).Milliseconds()
	if err != nil {
		reply = autofillReply{Provider: reply.Provider, Model: reply.Model, Error: err.Error(), Code: code, Ms: reply.Ms}
	}
	e.recordAutofill(reply)
	return e.writeReply(reply, err)
}

func (e *env) autofillOnce() (autofillReply, string, error) {
	raw, err := io.ReadAll(io.LimitReader(autofillInput, autofill.MaxRequestBytes+1))
	if err != nil {
		return autofillReply{}, draft.CodeBadRequest, fmt.Errorf("autofill: read request: %w", err)
	}
	if len(raw) > autofill.MaxRequestBytes {
		return autofillReply{}, draft.CodeBadRequest, fmt.Errorf("autofill: request larger than %d bytes", autofill.MaxRequestBytes)
	}
	var req autofill.Request
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil {
		return autofillReply{}, draft.CodeBadRequest, fmt.Errorf("autofill: request is not an autofill request: %w", err)
	}
	if err := req.Validate(); err != nil {
		return autofillReply{}, draft.CodeBadRequest, err
	}
	cfg, err := e.loadConfig()
	if err != nil {
		return autofillReply{}, codeConfig, err
	}
	wf := cfg.ResolveWorkflow(config.WorkflowAutofillReview)
	name := req.Provider
	reqModel := req.Model
	if name == "" {
		name = wf.Provider
		if name == "" {
			name = cfg.Autofill.EffectiveProvider()
		}
		if reqModel == "" && wf.Overridden {
			reqModel = wf.Model
		}
	}
	ctx, cancel := signalContext()
	defer cancel()
	// The CLI bounds itself at the configured timeout; this bounds the whole run.
	ctx, stop := context.WithTimeout(ctx, time.Duration(cfg.Autofill.EffectiveTimeoutSeconds()+30)*time.Second)
	defer stop()
	jarvisValues, err := loadJarvisContactMap(ctx)
	if err != nil {
		return autofillReply{Provider: name}, jarvisio.CodeUnavailable, fmt.Errorf("autofill: %w", err)
	}
	extraContacts := autofill.ContactAnswers(jarvisValues)
	jarvisStrings := jarvisContactStrings(jarvisValues)
	if isAutofillDecisionProvider(cfg, name) {
		return e.autofillWithDecision(ctx, cfg, req, name, reqModel, jarvisStrings, extraContacts)
	}
	ask, model, code, err := e.autofillAsker(ctx, cfg, name, reqModel, jarvisStrings)
	out := autofillReply{Provider: name, Model: model}
	if err != nil {
		return out, code, err
	}
	res, err := autofill.Run(ctx, req, ask, extraContacts...)
	if err != nil {
		return out, autofillCode(err), err
	}
	if res.Fields == nil {
		res.Fields = []autofill.Proposal{}
	}
	out.Fields, out.Kept, out.Rejected, out.Withheld = &res.Fields, res.Kept, res.Rejected, res.Withheld
	if cfg.Decide.FieldDecisions {
		out.FieldDecisions = e.autofillFieldDecisions(ctx, cfg, req)
	}
	return out, "", nil
}

// autofillFieldDecisions evaluates form fields through the local-only
// fielddecide.Asker backed by *lappi.Backend. When decide.field_decisions is
// disabled, every field reads not_asked ("disabled") without contacting Lappi.
func (e *env) autofillFieldDecisions(ctx context.Context, cfg config.Config, req autofill.Request) []fielddecide.Proposal {
	w := &wired{cfg: cfg, stateDir: e.stateDir, warn: e.stderr}
	asker, closeEmb := w.fieldDecideAsker(ctx)
	if closeEmb != nil {
		defer closeEmb()
	}
	out := make([]fielddecide.Proposal, 0, len(req.Fields))
	for _, f := range req.Fields {
		if f.IsChoice() {
			out = append(out, asker.Select(ctx, fieldtriage.Field{
				Label:   f.Label,
				Kind:    fieldtriage.KindChoice,
				Options: f.Options,
			}))
			continue
		}
		kind := f.Kind
		switch f.Kind {
		case "textarea":
			kind = fieldtriage.KindLong
		case "text":
			kind = fieldtriage.KindText
		}
		res := asker.Input(ctx, fieldtriage.Field{
			Label: f.Label,
			Kind:  kind,
		}, req.Bank)
		out = append(out, res.Proposal)
	}
	return out
}

// isAutofillDecisionProvider reports whether name is answered by a Decisions
// API: a dedicated built-in, or a custom provider of type "decisions".
func isAutofillDecisionProvider(cfg config.Config, name string) bool {
	switch name {
	case config.AutofillOpenRouter, config.AutofillSubQ, config.AutofillGeminiDecision:
		return true
	}
	return cfg.Providers[name].Type == config.ProviderTypeDecisions
}

// isAutofillLLMProvider reports whether name is asked through a Manvi adapter:
// Claude or Gemini directly, or a custom LLM provider from the config.
func isAutofillLLMProvider(cfg config.Config, name string) bool {
	switch name {
	case config.AutofillAnthropic, config.AutofillGemini:
		return true
	}
	p, ok := cfg.LookupLLMProvider(name)
	return ok && p.Custom
}

// autofillLLMModel is the model an explicitly named LLM provider reviews with
// when the request names none.
func autofillLLMModel(cfg config.Config, name string) string {
	if rl := cfg.ResolveLLMWorkflow(config.WorkflowAutofillReview); rl.Provider == name && rl.Model != "" {
		return rl.Model
	}
	return cfg.DefaultLLMModel(name)
}

// autofillWithDecision runs form-field decisions through fielddecide backed by
// a scrubbed cloud decision backend (openrouter, subq, or gemini-decision).
// Rule 7 holds: abstains and not_asked leave fields untouched; personal values
// are withheld and never sent.
func (e *env) autofillWithDecision(ctx context.Context, cfg config.Config, req autofill.Request, name, model string, jarvisStrings []string, extraContacts []autofill.Answer) (autofillReply, string, error) {
	canon := name
	if canon == config.AutofillGeminiDecision {
		canon = config.DecisionGemini
	}
	dp, ok := cfg.LookupDecisionProvider(canon)
	if !ok {
		return autofillReply{Provider: name}, draft.CodeBadRequest, fmt.Errorf("autofill: unknown decision provider %q", name)
	}
	if model == "" {
		if rd := cfg.ResolveDecisionWorkflow(config.WorkflowAutofillDecision); rd.Overridden && rd.Provider == canon && rd.Model != "" {
			model = rd.Model
		} else {
			model = cmp.Or(cfg.DecisionModelOf(canon), dp.DefaultModel)
		}
	}
	rd := config.ResolvedDecision{
		Workflow:        config.WorkflowAutofillReview,
		Provider:        canon,
		Model:           model,
		KeychainService: dp.KeychainService,
		Source:          "autofill",
		Overridden:      true,
	}
	if canon == config.DecisionOpenRouter {
		rd.KeyEnv = cfg.Decide.OpenRouterKeyEnv
	}
	if wfEntry, has := cfg.Workflows[config.WorkflowAutofillReview]; has {
		if wfEntry.KeyEnv != "" {
			rd.KeyEnv = wfEntry.KeyEnv
		}
		if wfEntry.KeychainService != "" {
			rd.KeychainService = wfEntry.KeychainService
		}
	}
	out := autofillReply{Provider: name, Model: model}
	w := &wired{cfg: cfg, stateDir: e.stateDir, warn: e.stderr, jarvisLoaded: jarvisStrings != nil, jarvisStrings: jarvisStrings}
	spend, err := decide.NewDailyCap(filepath.Join(w.stateDir, "budget", openRouterBudgetFile), cfg.Decide.DailyUSD.OpenRouter)
	if err != nil {
		return out, codeConfig, fmt.Errorf("autofill budget: %w", err)
	}
	d, err := autofillDecisionDoer(cfg)
	if err != nil {
		return out, codeConfig, err
	}
	backend, err := w.decisionBackendSpec(ctx, rd, jev.Config{
		Spend:    spend,
		SpendKey: openRouterSpendKey,
	}, autofillDecisionEndpoint, d)
	if err != nil {
		return out, codeConfig, err
	}
	asker := fielddecide.New(true, backend, e.stateDir)
	bank := make([]autofill.Answer, 0, len(req.Bank)+len(extraContacts))
	bank = append(bank, req.Bank...)
	bank = append(bank, extraContacts...)
	proposals := []autofill.Proposal{}
	kept := 0
	for _, f := range req.Fields {
		if f.Fill.State == autofill.StateTyped || f.Fill.State == autofill.StateConfident {
			kept++
			continue
		}
		switch {
		case f.IsChoice() && len(f.Options) >= 2 && len(f.Options) <= fielddecide.MaxOptions:
			prop := asker.Select(ctx, fieldtriage.Field{
				ID:      f.ID,
				Label:   f.Label,
				Kind:    fieldtriage.KindChoice,
				Options: f.Options,
			})
			if prop.Reading == decide.Answered && prop.Index >= 0 && prop.Index < len(f.Options) {
				proposals = append(proposals, autofill.Proposal{
					ID:            f.ID,
					Action:        autofill.ActionSet,
					OptionIndexes: []int{prop.Index},
					Confidence:    "medium",
					Reason:        "selected by decision model",
				})
			}
		case f.Kind == "text" || f.Kind == "textarea":
			fk := fieldtriage.KindText
			if f.Kind == "textarea" {
				fk = fieldtriage.KindLong
			}
			inRes := asker.Input(ctx, fieldtriage.Field{
				ID:    f.ID,
				Label: f.Label,
				Kind:  fk,
			}, bank)
			if inRes.Reading == decide.Answered && inRes.Index >= 0 && inRes.Index < len(inRes.Candidates) {
				cand := inRes.Candidates[inRes.Index]
				proposals = append(proposals, autofill.Proposal{
					ID:         f.ID,
					Action:     autofill.ActionSet,
					Text:       cand.Value,
					From:       []string{cand.Key},
					Confidence: "medium",
					Reason:     "matched saved answer via decision model",
				})
			}
		}
	}
	out.Fields, out.Kept = &proposals, kept
	return out, "", nil
}

// autofillCode is the reply code for a failed run.
func autofillCode(err error) string {
	var ae *agentcli.Error
	switch {
	case errors.Is(err, autofill.ErrBadRequest):
		return draft.CodeBadRequest
	case errors.Is(err, autofill.ErrNotJSON):
		return agentcli.CodeBadOutput
	case errors.As(err, &ae):
		return ae.Code
	case errors.Is(err, context.DeadlineExceeded):
		return draft.CodeTimeout
	}
	return draft.CodeProvider
}

// autofillAsker builds the model call for one provider name: a CLI run on the
// owner's own login, or the configured Manvi provider metered by the llm cap.
// It returns the model the call runs on ("" when the CLI chooses).
func (e *env) autofillAsker(ctx context.Context, cfg config.Config, name, model string, jarvisStrings []string) (autofill.Asker, string, string, error) {
	home, _ := autofillHome()
	w := &wired{cfg: cfg, stateDir: e.stateDir, warn: e.stderr, jarvisLoaded: jarvisStrings != nil, jarvisStrings: jarvisStrings}
	switch name {
	case config.AutofillClaudeCode, config.AutofillAntigravity:
		opt := agentcli.Options{
			Kind:    name,
			Home:    home,
			Timeout: time.Duration(cfg.Autofill.EffectiveTimeoutSeconds()) * time.Second,
		}
		if name == config.AutofillClaudeCode {
			opt.Binary = config.ExpandHome(cfg.Autofill.ClaudePath, home)
			opt.ConfigDir = config.ExpandHome(cfg.Autofill.ClaudeConfigDir, home)
			opt.Model = cfg.Autofill.EffectiveClaudeModel()
		} else {
			opt.Binary = config.ExpandHome(cfg.Autofill.AntigravityPath, home)
			opt.Model = cfg.Autofill.AntigravityModel
		}
		if model == "" {
			model = opt.Model
		}
		p, err := newAgentCLI(opt)
		if err != nil {
			return nil, model, agentcli.CodeOf(err), err
		}
		ident, err := w.ownerIdentity(ctx)
		if err != nil {
			return nil, model, codeConfig, err
		}
		p = llmbackend.WrapScrubbingWithScrubber(p, ident.Scrubber())
		return turnAsker(p, model, func(ctx context.Context) context.Context { return ctx }), model, "", nil
	case config.AutofillManvi:
		rl := cfg.ResolveLLMWorkflow(config.WorkflowAutofillReview)
		if !rl.Configured() {
			return nil, "", codeConfig, errors.New("autofill: the manvi provider needs llm.provider and llm.model in the config")
		}
		if model == "" {
			model = rl.Model
		}
		if _, err := w.ownerIdentity(ctx); err != nil {
			return nil, model, codeConfig, err
		}
		p, err := autofillManviProvider(ctx, w)
		if err != nil {
			return nil, model, codeConfig, err
		}
		return turnAsker(p, model, nil), model, "", nil
	}
	if isAutofillLLMProvider(cfg, name) {
		spec := config.ResolvedLLM{Workflow: config.WorkflowAutofillReview, Provider: name, Model: model}
		if spec.Model == "" {
			spec.Model = autofillLLMModel(cfg, name)
		}
		if rl := cfg.ResolveLLMWorkflow(config.WorkflowAutofillReview); rl.Provider == name {
			spec.KeyEnv, spec.KeychainService = rl.KeyEnv, rl.KeychainService
		} else if p, ok := cfg.LookupLLMProvider(name); ok {
			spec.KeychainService = p.KeychainService
		}
		spec.InputNanoUSD, spec.OutputNanoUSD, _ = cfg.ModelPrices(name, spec.Model)
		if _, err := w.ownerIdentity(ctx); err != nil {
			return nil, spec.Model, codeConfig, err
		}
		p, err := autofillSpecProvider(ctx, w, spec)
		if err != nil {
			return nil, spec.Model, codeConfig, err
		}
		return turnAsker(p, spec.Model, nil), spec.Model, "", nil
	}
	return nil, "", draft.CodeBadRequest, fmt.Errorf("autofill: unknown provider %q (want one of %v)", name, config.AutofillProviders())
}

// turnAsker is one model turn on p. A CLI provider gets the reply's JSON Schema
// (shape non-nil); a Manvi provider gets the decision calls' request shaping.
func turnAsker(p llm.Provider, model string, shape func(context.Context) context.Context) autofill.Asker {
	return func(ctx context.Context, system, user string, schema json.RawMessage) (string, error) {
		req := llm.Request{
			Model:     model,
			System:    system,
			Messages:  []llm.Message{{Role: llm.RoleUser, Content: []llm.ContentBlock{llm.TextBlock{Text: user}}}},
			MaxTokens: autofillMaxTokens,
		}
		if shape != nil {
			ctx = agentcli.WithJSONSchema(shape(ctx), schema)
		} else {
			llmbackend.Shape(p, &req)
		}
		r, err := llmbackend.TurnReply(ctx, p, req)
		switch {
		case err != nil:
			return "", err
		case r.Refused():
			return "", fmt.Errorf("autofill: %s declined to review the form", p.Name())
		case r.Truncated():
			return "", fmt.Errorf("autofill: %s's reply was cut off at its token limit", p.Name())
		}
		return r.Text, nil
	}
}

// autofillProbeRow is one provider in `vani autofill --probe`.
type autofillProbeRow struct {
	Name      string `json:"name"`
	Label     string `json:"label"`
	Default   bool   `json:"default,omitempty"`
	Available bool   `json:"available"`
	Binary    string `json:"binary,omitempty"`
	Model     string `json:"model,omitempty"`
	Detail    string `json:"detail,omitempty"`
	// Live is set by --live: whether one real question got an answer.
	Live *bool `json:"live,omitempty"`
}

func (e *env) autofillProbe(live bool) error {
	cfg, cfgErr := e.loadConfig()
	home, _ := autofillHome()
	rows := make([]autofillProbeRow, 0, 3)
	ctx, cancel := signalContext()
	defer cancel()
	defaultProv := ""
	if cfgErr == nil {
		defaultProv = cfg.ResolveWorkflow(config.WorkflowAutofillReview).Provider
		if defaultProv == "" {
			defaultProv = cfg.Autofill.EffectiveProvider()
		}
	}
	for _, name := range config.AutofillProviders() {
		row := autofillProbeRow{Name: name, Label: config.AutofillProviderLabel(name), Default: cfgErr == nil && name == defaultProv}
		switch name {
		case config.AutofillManvi:
			switch {
			case cfgErr != nil:
				row.Detail = "the config could not be read: " + oneLine(cfgErr.Error(), 300)
			case !cfg.ResolveLLMWorkflow(config.WorkflowAutofillReview).Configured():
				row.Detail = "no llm.provider and llm.model in the config"
			default:
				rl := cfg.ResolveLLMWorkflow(config.WorkflowAutofillReview)
				llmR := checkLLMReadiness(ctx, cfg, os.Getenv, keychainExists)
				row.Model = rl.Model
				if llmR.Ready {
					row.Available = true
					row.Detail = "Manvi " + rl.Provider + ", metered by the llm daily cap"
				} else {
					row.Available = false
					row.Detail = llmR.Detail
				}
			}
		case config.AutofillAnthropic, config.AutofillGemini:
			if cfgErr != nil {
				row.Detail = "the config could not be read: " + oneLine(cfgErr.Error(), 300)
				break
			}
			m := autofillLLMModel(cfg, name)
			row.Available, row.Model = m != "", m
			row.Detail = "Manvi " + name + ", metered by the llm daily cap"
		case config.AutofillOpenRouter, config.AutofillSubQ, config.AutofillGeminiDecision:
			canon := name
			if canon == config.AutofillGeminiDecision {
				canon = config.DecisionGemini
			}
			if dp, ok := cfg.LookupDecisionProvider(canon); ok {
				row.Available, row.Model = cfgErr == nil, cmp.Or(cfg.DecisionModelOf(canon), dp.DefaultModel)
				row.Detail = dp.Label + " decision backend, metered by decide.daily_usd.openrouter"
			}
		default:
			explicit, model := cfg.Autofill.ClaudePath, cfg.Autofill.EffectiveClaudeModel()
			if name == config.AutofillAntigravity {
				explicit, model = cfg.Autofill.AntigravityPath, cfg.Autofill.AntigravityModel
			}
			bin, err := agentcli.Resolve(name, config.ExpandHome(explicit, home), home, os.Getenv)
			row.Model = model
			if err != nil {
				row.Detail = err.Error()
				break
			}
			row.Available, row.Binary = true, bin
			row.Detail = "your own login, not an API key"
			if live {
				ok, why := e.autofillPing(ctx, cfg, name)
				row.Live = &ok
				if !ok {
					row.Detail = why
				}
			}
		}
		rows = append(rows, row)
	}
	return writeJSON(e.stdout, struct {
		Providers []autofillProbeRow `json:"providers"`
	}{rows})
}

// autofillPing asks one CLI a question whose answer is known.
func (e *env) autofillPing(ctx context.Context, cfg config.Config, name string) (bool, string) {
	ctx, cancel := context.WithTimeout(ctx, 120*time.Second)
	defer cancel()
	ask, _, _, err := e.autofillAsker(ctx, cfg, name, "", nil)
	if err != nil {
		return false, err.Error()
	}
	schema := json.RawMessage(`{"type":"object","properties":{"ok":{"type":"boolean"}},"required":["ok"]}`)
	text, err := ask(ctx, "Answer with JSON only.", `Reply with {"ok":true}.`, schema)
	if err != nil {
		return false, err.Error()
	}
	var v struct {
		OK bool `json:"ok"`
	}
	if b, ok := autofill.FirstObject(text); !ok || json.Unmarshal(b, &v) != nil || !v.OK {
		return false, "it answered, but not as asked: " + oneLine(text, 200)
	}
	return true, ""
}

// autofillOutcome is one line of <state>/autofill/outcomes.jsonl: counts and
// codes only, never a label, a value or the posting.
type autofillOutcome struct {
	V        int    `json:"v"`
	Time     string `json:"time"`
	Provider string `json:"provider,omitempty"`
	Model    string `json:"model,omitempty"`
	Set      int    `json:"set"`
	Flag     int    `json:"flag"`
	Kept     int    `json:"kept"`
	Rejected int    `json:"rejected"`
	// Withheld is how many personal values were kept out of the prompt.
	Withheld int    `json:"withheld,omitempty"`
	Ms       int64  `json:"ms"`
	Code     string `json:"code,omitempty"`
}

// maxAutofillLogBytes stops the outcome log growing past this; it is a
// success-rate record, not an archive.
const maxAutofillLogBytes = 4 << 20

// recordAutofill appends the run's counts to the outcome log. A failure to
// write it is a warning: the reply already holds the answer.
func (e *env) recordAutofill(r autofillReply) {
	if e.stateDir == "" {
		return
	}
	o := autofillOutcome{V: 1, Time: time.Now().UTC().Format(time.RFC3339), Provider: r.Provider, Model: r.Model, Kept: r.Kept, Rejected: len(r.Rejected), Withheld: r.Withheld, Ms: r.Ms, Code: r.Code}
	var fields []autofill.Proposal
	if r.Fields != nil {
		fields = *r.Fields
	}
	for _, f := range fields {
		if f.Action == autofill.ActionSet {
			o.Set++
		} else {
			o.Flag++
		}
	}
	dir := filepath.Join(e.stateDir, "autofill")
	path := filepath.Join(dir, "outcomes.jsonl")
	if st, err := os.Stat(path); err == nil && st.Size() > maxAutofillLogBytes {
		return
	}
	line, err := json.Marshal(o)
	if err == nil {
		err = os.MkdirAll(dir, 0o700)
	}
	if err == nil {
		var f *os.File
		if f, err = os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600); err == nil {
			_, err = f.Write(append(line, '\n'))
			if cerr := f.Close(); err == nil {
				err = cerr
			}
		}
	}
	if err != nil {
		fmt.Fprintf(e.stderr, "vani: autofill: outcome log not written: %v\n", err)
	}
}
