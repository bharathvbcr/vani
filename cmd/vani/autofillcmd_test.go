package main

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/bharathvbcr/Manvi/manvi/llm"
	"github.com/bharathvbcr/Vani/internal/agentcli"
	"github.com/bharathvbcr/Vani/internal/autofill"
	"github.com/bharathvbcr/Vani/internal/config"
	"github.com/bharathvbcr/Vani/internal/testutil/fakepath"
)

// afProvider answers every request with text and records what it was asked.
type afProvider struct {
	name string
	text string
	err  error
	got  []llm.Request
	ctxs []context.Context
}

func (p *afProvider) Name() string { return p.name }
func (p *afProvider) Capability(m string) (llm.Capability, bool) {
	return llm.Capability{Provider: p.name, Model: m, MaxOutputTokens: 32000}, true
}
func (p *afProvider) Stream(ctx context.Context, req llm.Request) (llm.Stream, error) {
	p.got = append(p.got, req)
	p.ctxs = append(p.ctxs, ctx)
	if p.err != nil {
		return nil, p.err
	}
	return &afStream{text: p.text}, nil
}

type afStream struct {
	text string
	n    int
}

func (s *afStream) Next() (llm.Chunk, error) {
	s.n++
	if s.n > 1 {
		return llm.Chunk{}, io.EOF
	}
	return llm.Chunk{Kind: llm.ChunkText, Text: s.text}, nil
}
func (s *afStream) Response() (llm.Response, error) {
	return llm.Response{Message: llm.Message{Role: llm.RoleAssistant, Content: []llm.ContentBlock{llm.TextBlock{Text: s.text}}}, StopReason: llm.StopEndTurn}, nil
}
func (s *afStream) Close() error { return nil }

const afRequest = `{"v":1,"provider":"%s","job":{"company":"Acme","title":"Engineer","description":"Build."},
"fields":[{"id":"a0","label":"Country","kind":"select","options":["Canada","United States"],"fill":{"state":"none","reason":"no_option"}},
 {"id":"a1","label":"Phone","kind":"tel","value":["5550100"],"fill":{"state":"typed"}}],
"bank":[{"key":"country","labels":["Country of residence"],"value":["USA"]},{"key":"phone","value":["555 0100"]}]}`

func afSetup(t *testing.T, provider string, p *afProvider, mut func(*config.Config)) {
	t.Helper()
	setup(t)
	mustCode(t, 0, "init")
	path := os.Getenv("VANI_CONFIG")
	cfg, err := config.Load(path)
	if err != nil {
		t.Fatal(err)
	}
	cfg.Autofill.ClaudeConfigDir = "~/.claude-alt"
	if mut != nil {
		mut(&cfg)
	}
	writeConfig(t, path, cfg)
	home := t.TempDir()
	var gotOpt agentcli.Options
	oldCLI, oldManvi, oldIn, oldHome := newAgentCLI, autofillManviProvider, autofillInput, autofillHome
	newAgentCLI = func(opt agentcli.Options) (llm.Provider, error) {
		gotOpt = opt
		if p == nil {
			return nil, &agentcli.Error{Code: agentcli.CodeNotInstalled, Err: errors.New("agentcli: claude-code is not installed")}
		}
		p.name = opt.Kind
		return p, nil
	}
	autofillManviProvider = func(context.Context, *wired) (llm.Provider, error) { p.name = "anthropic"; return p, nil }
	autofillHome = func() (string, error) { return home, nil }
	autofillInput = strings.NewReader(strings.Replace(afRequest, "%s", provider, 1))
	t.Cleanup(func() {
		newAgentCLI, autofillManviProvider, autofillInput, autofillHome = oldCLI, oldManvi, oldIn, oldHome
		if gotOpt.Kind == config.AutofillClaudeCode && gotOpt.ConfigDir != filepath.Join(home, ".claude-alt") {
			t.Errorf("claude config dir = %q, want ~ expanded", gotOpt.ConfigDir)
		}
	})
}

func afOut(t *testing.T, stdout string) autofillReply {
	t.Helper()
	var r autofillReply
	if err := json.Unmarshal([]byte(stdout), &r); err != nil {
		t.Fatalf("reply %q: %v", stdout, err)
	}
	return r
}

func TestAutofillClaudeCodeEndToEnd(t *testing.T) {
	// The country and phone are personal: the model sees their keys and wordings, never their values, and picks the
	// country by key; the extension fills the saved value.
	p := &afProvider{text: `{"fields":[{"id":"a0","action":"set","from":["country"],"basis":"bank","confidence":"high","reason":"the saved country"},
	 {"id":"a1","action":"set","from":["phone"],"basis":"bank"}]}`}
	afSetup(t, "claude-code", p, nil)
	stdout, _ := mustCode(t, 0, "autofill")
	r := afOut(t, stdout)
	if r.Error != "" || r.Provider != "claude-code" || r.Model != config.DefaultAutofillClaudeModel {
		t.Fatalf("reply = %+v", r)
	}
	if fs := afFields(r); len(fs) != 1 || !fs[0].ValueWithheld || len(fs[0].Values) != 0 || fs[0].Text != "" || len(r.Rejected) != 1 || !strings.Contains(r.Rejected[0].Why, "typed") {
		t.Fatalf("fields %+v rejected %+v", afFields(r), r.Rejected)
	}
	if r.Withheld != 3 {
		t.Errorf("withheld = %d, want 3 (two answers, one field value)", r.Withheld)
	}
	if len(p.got) != 1 || p.got[0].Model != config.DefaultAutofillClaudeModel || !strings.Contains(p.got[0].Messages[0].Text(), "Country of residence") {
		t.Fatalf("asked %+v", p.got)
	}
	for _, v := range []string{"USA", "5550100", "555 0100"} {
		if strings.Contains(p.got[0].Messages[0].Text(), v) {
			t.Errorf("the prompt holds the personal value %q", v)
		}
	}
	if p.got[0].Temperature != nil {
		t.Error("a CLI request was shaped like a Manvi one")
	}
	raw, err := os.ReadFile(filepath.Join(os.Getenv("VANI_STATE_DIR"), "autofill", "outcomes.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	var o autofillOutcome
	if err := json.Unmarshal(raw, &o); err != nil || o.Set != 1 || o.Rejected != 1 || o.Withheld != 3 || o.Provider != "claude-code" {
		t.Errorf("outcome %s: %+v %v", raw, o, err)
	}
	if strings.Contains(string(raw), "USA") || strings.Contains(string(raw), "Country") {
		t.Errorf("the outcome log holds page or bank text: %s", raw)
	}
}

func TestAutofillDefaultProviderFromConfig(t *testing.T) {
	p := &afProvider{text: `{"fields":[]}`}
	afSetup(t, "", p, func(c *config.Config) {
		c.Autofill.Provider = config.AutofillAntigravity
		c.Autofill.AntigravityModel = "gemini-4-neon-high"
	})
	r := afOut(t, func() string { s, _ := mustCode(t, 0, "autofill"); return s }())
	if r.Provider != "antigravity" || r.Model != "gemini-4-neon-high" || r.Kept != 0 {
		t.Errorf("reply = %+v", r)
	}
}

func TestAutofillManviNeedsLLM(t *testing.T) {
	p := &afProvider{text: `{"fields":[]}`}
	afSetup(t, "manvi", p, func(c *config.Config) { c.LLM = config.LLM{} })
	stdout, _ := mustCode(t, 1, "autofill")
	if r := afOut(t, stdout); r.Code != codeConfig || !strings.Contains(r.Error, "llm.provider") {
		t.Errorf("reply = %+v", r)
	}
	if len(p.got) != 0 {
		t.Error("a model was asked")
	}
}

func TestAutofillFailuresCarryCodes(t *testing.T) {
	for _, c := range []struct {
		name, provider string
		p              *afProvider
		code           string
	}{
		{"not installed", "claude-code", nil, agentcli.CodeNotInstalled},
		{"unknown provider", "codex", &afProvider{}, "bad_request"},
		{"not logged in", "claude-code", &afProvider{err: &agentcli.Error{Code: agentcli.CodeNotLoggedIn, Err: errors.New("log in")}}, agentcli.CodeNotLoggedIn},
		{"not json", "antigravity", &afProvider{text: "I could not do that."}, agentcli.CodeBadOutput},
	} {
		t.Run(c.name, func(t *testing.T) {
			afSetup(t, c.provider, c.p, nil)
			stdout, _ := mustCode(t, 1, "autofill")
			if r := afOut(t, stdout); r.Code != c.code || r.Error == "" {
				t.Errorf("reply = %+v, want code %s", r, c.code)
			}
		})
	}
}

func TestAutofillRefusesMalformedRequests(t *testing.T) {
	for name, body := range map[string]string{
		"unknown key": `{"v":1,"fields":[{"id":"a","label":"x","kind":"text","fill":{}}],"bank":[],"extra":1}`,
		"no fields":   `{"v":1,"fields":[],"bank":[]}`,
		"oversized":   `{"v":1,"job":{"description":"` + strings.Repeat("x", 800<<10) + `"}}`,
		"not json":    `hello`,
	} {
		t.Run(name, func(t *testing.T) {
			p := &afProvider{}
			afSetup(t, "claude-code", p, nil)
			autofillInput = strings.NewReader(body)
			stdout, _ := mustCode(t, 1, "autofill")
			if r := afOut(t, stdout); r.Code != "bad_request" || len(p.got) != 0 {
				t.Errorf("reply = %+v, asked %d", r, len(p.got))
			}
		})
	}
}

func TestAutofillProbe(t *testing.T) {
	claude := fakepath.Abs("/nonexistent/claude")
	afSetup(t, "", &afProvider{}, func(c *config.Config) { c.Autofill.ClaudePath = claude })
	stdout, _ := mustCode(t, 0, "autofill", "--probe")
	var out struct {
		Providers []autofillProbeRow `json:"providers"`
	}
	if err := json.Unmarshal([]byte(stdout), &out); err != nil || len(out.Providers) != 3 {
		t.Fatalf("%s: %v", stdout, err)
	}
	cc := out.Providers[0]
	if cc.Name != "claude-code" || !cc.Default || cc.Available || !strings.Contains(cc.Detail, strconv.Quote(claude)) {
		t.Errorf("claude-code row = %+v", cc)
	}
	if out.Providers[2].Name != "manvi" {
		t.Errorf("rows = %+v", out.Providers)
	}
}

func TestAutofillConfigValidation(t *testing.T) {
	for _, a := range []config.Autofill{
		{Provider: "codex"},
		{ClaudePath: "relative/claude"},
		{ClaudeConfigDir: "relative"},
		{TimeoutSeconds: config.MaxAutofillTimeoutSeconds + 1},
		{ClaudeModel: "has space"},
	} {
		cfg := config.Default()
		cfg.Autofill = a
		if err := cfg.Validate(); err == nil || !strings.Contains(err.Error(), "autofill.") {
			t.Errorf("%+v: %v", a, err)
		}
	}
	cfg := config.Default()
	cfg.Autofill = config.Autofill{Provider: "manvi", ClaudePath: "~/bin/claude", ClaudeConfigDir: fakepath.Abs("/x"), TimeoutSeconds: 60, ClaudeModel: "claude-opus-5-5"}
	if err := cfg.Validate(); err != nil && strings.Contains(err.Error(), "autofill.") {
		t.Errorf("a good autofill section was refused: %v", err)
	}
}

// afFields is the reply's proposals, nil when the reply has none.
func afFields(r autofillReply) []autofill.Proposal {
	if r.Fields == nil {
		return nil
	}
	return *r.Fields
}

// A review with nothing to change still says so: "fields":[] is written, so the extension can tell it from a
// reply that is not a review.
func TestAutofillCleanReviewWritesEmptyFields(t *testing.T) {
	p := &afProvider{text: `{"fields":[{"id":"a0","action":"keep","reason":"right"}]}`}
	afSetup(t, "claude-code", p, nil)
	stdout, _ := mustCode(t, 0, "autofill")
	if !strings.Contains(stdout, `"fields":[]`) {
		t.Fatalf("a clean review left fields out: %s", stdout)
	}
}
