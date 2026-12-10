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
	"slices"
	"strings"
	"time"

	"github.com/bharathvbcr/Manvi/manvi/llm"
	"github.com/bharathvbcr/Vani/internal/agentcli"
	"github.com/bharathvbcr/Vani/internal/autofill"
	"github.com/bharathvbcr/Vani/internal/config"
	"github.com/bharathvbcr/Vani/internal/contacts"
	"github.com/bharathvbcr/Vani/internal/decide/llmbackend"
	"github.com/bharathvbcr/Vani/internal/draft"
	"github.com/bharathvbcr/Vani/internal/jarvisio"
)

// autofillInput is where `vani autofill` reads its request. Tests replace it.
var autofillInput io.Reader = os.Stdin

// autofillMaxTokens bounds one review's reply: a page of proposals.
const autofillMaxTokens = 16000

// newAgentCLI builds a CLI provider. Tests replace it with a fake.
var newAgentCLI = func(opt agentcli.Options) (llm.Provider, error) { return agentcli.New(opt) }

// autofillManviProvider is the Manvi provider for the "manvi" choice. Tests replace it.
var autofillManviProvider = func(ctx context.Context, w *wired) (llm.Provider, error) { return w.provider(ctx) }

// autofillHome is the user's home folder, for "~/" paths and the CLIs. Tests replace it.
var autofillHome = os.UserHomeDir

// autofillJarvisTimeout bounds the total Jarvis contact lookup (List and Get
// calls) inside one autofill run. Tests may shorten it.
var autofillJarvisTimeout = 10 * time.Second

// autofillJarvisStore returns the Jarvis contact store when Jarvis is
// configured in the environment, or nil when it is not. Tests replace it.
var autofillJarvisStore = func() contacts.Store {
	c := jarvisFromEnv()
	if c.Binary == "" && c.Root == "" && c.Bank == "" {
		return nil
	}
	return c
}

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
	Withheld int    `json:"withheld,omitempty"`
	Ms       int64  `json:"ms,omitempty"`
	Error    string `json:"error,omitempty"`
	Code     string `json:"code,omitempty"`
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
	name := req.Provider
	if name == "" {
		name = cfg.Autofill.EffectiveProvider()
	}
	ctx, cancel := signalContext()
	defer cancel()
	// The CLI bounds itself at the configured timeout; this bounds the whole run.
	ctx, stop := context.WithTimeout(ctx, time.Duration(cfg.Autofill.EffectiveTimeoutSeconds()+30)*time.Second)
	defer stop()
	if store := autofillJarvisStore(); store != nil {
		jarvisContacts, err := loadJarvisContacts(ctx, store)
		if err != nil {
			return autofillReply{Provider: name}, jarvisio.CodeUnavailable, err
		}
		req.Contacts = jarvisContacts
	}
	ask, model, code, err := e.autofillAsker(ctx, cfg, name, req.Model)
	out := autofillReply{Provider: name, Model: model}
	if err != nil {
		return out, code, err
	}
	res, err := autofill.Run(ctx, req, ask)
	if err != nil {
		return out, autofillCode(err), err
	}
	if res.Fields == nil {
		res.Fields = []autofill.Proposal{}
	}
	out.Fields, out.Kept, out.Rejected, out.Withheld = &res.Fields, res.Kept, res.Rejected, res.Withheld
	return out, "", nil
}

// loadJarvisContacts reads all stored Vani catalog contact values from Jarvis
// within autofillJarvisTimeout so they can be merged into prompt withholding.
// Missing keys (jarvisio.NotStored) are skipped; any other error or timeout
// fails closed without including contact values in the error.
func loadJarvisContacts(ctx context.Context, store contacts.Store) ([]autofill.Answer, error) {
	jctx, cancel := context.WithTimeout(ctx, autofillJarvisTimeout)
	defer cancel()
	keys, err := store.List(jctx)
	if err != nil {
		return nil, jarvisContactError(err)
	}
	var out []autofill.Answer
	for _, key := range contacts.Keys {
		if !slices.Contains(keys, key) {
			continue
		}
		val, err := store.Get(jctx, key)
		if err != nil {
			if jarvisio.NotStored(err) {
				continue
			}
			return nil, jarvisContactError(err)
		}
		if strings.TrimSpace(val) == "" {
			continue
		}
		out = append(out, jarvisContactAnswer(key, val))
	}
	return out, nil
}

func jarvisContactAnswer(key, val string) autofill.Answer {
	answerKey := contacts.AnswerKeys[key]
	if answerKey == "" {
		answerKey = key
	}
	kind := "text"
	switch key {
	case "email":
		kind = "email"
	case "phone":
		kind = "tel"
	case "linkedin", "github", "website":
		kind = "url"
	}
	return autofill.Answer{
		Key:    answerKey,
		Labels: []string{answerKey},
		Kind:   kind,
		Value:  []string{val},
	}
}

func jarvisContactError(err error) error {
	switch {
	case errors.Is(err, context.DeadlineExceeded):
		return errors.New("autofill: jarvis contacts timed out")
	case errors.Is(err, context.Canceled):
		return errors.New("autofill: jarvis contacts cancelled")
	case jarvisio.BankMissing(err):
		return errors.New("autofill: jarvis contacts unavailable: bank executable is missing")
	}
	var je *jarvisio.Error
	if errors.As(err, &je) && je.Message != "" {
		return fmt.Errorf("autofill: jarvis contacts unavailable: %s", je.Message)
	}
	return errors.New("autofill: jarvis contacts unavailable")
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
func (e *env) autofillAsker(ctx context.Context, cfg config.Config, name, model string) (autofill.Asker, string, string, error) {
	home, _ := autofillHome()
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
		return turnAsker(p, model, func(ctx context.Context) context.Context { return ctx }), model, "", nil
	case config.AutofillManvi:
		if cfg.LLM.Provider == "" || cfg.LLM.Model == "" {
			return nil, "", codeConfig, errors.New("autofill: the manvi provider needs llm.provider and llm.model in the config")
		}
		if model == "" {
			model = cfg.LLM.Model
		}
		w := &wired{cfg: cfg, stateDir: e.stateDir, warn: e.stderr}
		p, err := autofillManviProvider(ctx, w)
		if err != nil {
			return nil, model, codeConfig, err
		}
		return turnAsker(p, model, nil), model, "", nil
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
	for _, name := range config.AutofillProviders() {
		row := autofillProbeRow{Name: name, Label: config.AutofillProviderLabel(name), Default: cfgErr == nil && name == cfg.Autofill.EffectiveProvider()}
		switch name {
		case config.AutofillManvi:
			switch {
			case cfgErr != nil:
				row.Detail = "the config could not be read: " + oneLine(cfgErr.Error(), 300)
			case cfg.LLM.Provider == "" || cfg.LLM.Model == "":
				row.Detail = "no llm.provider and llm.model in the config"
			default:
				row.Available, row.Model = true, cfg.LLM.Model
				row.Detail = "Manvi " + cfg.LLM.Provider + ", metered by the llm daily cap"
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
	ask, _, _, err := e.autofillAsker(ctx, cfg, name, "")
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
