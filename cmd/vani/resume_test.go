package main

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/bharathvbcr/Manvi/manvi/llm"
	"github.com/bharathvbcr/Manvi/manvi/llm/anthropic"
	"github.com/bharathvbcr/Manvi/manvi/llm/budget"
	"github.com/bharathvbcr/Vani/internal/config"
	"github.com/bharathvbcr/Vani/internal/rkbresume"
	"github.com/bharathvbcr/Vani/internal/testutil/fakepath"
	"github.com/bharathvbcr/Vani/internal/testutil/faketool"
)

// fakeResumeRKB plays rkb for `vani resume`: it answers claims export, lint,
// render and fit, and records the arguments and the selections it was handed.
type fakeResumeRKB struct {
	mu    sync.Mutex
	args  [][]string
	sels  []string
	lint  int    // exit code of rkb lint
	fit   int    // status of rkb fit (and its exit code)
	pages int    // pages the fit report names
	pdf   []byte // what fit writes
	die   bool   // fit dies: exit 2, no report
	err   error  // runner error for every call
	// unverified: the used-in export no longer double-verifies clmLat (rkb gives a
	// reason against it); usedErr: the used-in export cannot run.
	unverified bool
	usedErr    error
	lintFn     func(sel string) (int, string)
}

// usedIn counts the `claims export --used-in` runs recorded so far.
func (f *fakeResumeRKB) usedIn() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	n := 0
	for _, a := range f.args {
		for _, s := range a {
			if s == "--used-in" {
				n++
			}
		}
	}
	return n
}

var testPDF = []byte("%PDF-1.7\n%neutral test file\n%%EOF\n")

func (f *fakeResumeRKB) Run(_ context.Context, c rkbresume.Command, _ time.Duration) (rkbresume.Output, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.args = append(f.args, c.Args)
	if f.err != nil {
		return rkbresume.Output{}, f.err
	}
	val := func(name string) string {
		for i, a := range c.Args {
			if a == name && i+1 < len(c.Args) {
				return c.Args[i+1]
			}
		}
		return ""
	}
	switch c.Args[0] {
	case "claims":
		// Like real rkb, an export of no selection judges no claim double-verified (and
		// says nothing against it); one of a selection judges it for that selection.
		view := `{"claims":{"clmLat":{"value":"42%","double_verified":false},"clmCnt":{"value":"12","double_verified":false}}}`
		if sel := val("--used-in"); sel != "" {
			if f.usedErr != nil {
				return rkbresume.Output{}, f.usedErr
			}
			b, _ := os.ReadFile(sel)
			f.sels = append(f.sels, string(b))
			view = `{"claims":{"clmLat":{"value":"42%","double_verified":true},"clmCnt":{"value":"12","double_verified":true}}}`
			if f.unverified {
				view = `{"claims":{"clmLat":{"value":"42%","double_verified":false,"problems":["pass 2 missing for: a sentence"]},"clmCnt":{"value":"12","double_verified":true}}}`
			}
		}
		return rkbresume.Output{}, os.WriteFile(val("--out"), []byte(view), 0o600)
	case "lint":
		if f.lintFn != nil {
			b, _ := os.ReadFile(c.Args[1])
			code, out := f.lintFn(string(b))
			return rkbresume.Output{Exit: code, Stdout: out}, nil
		}
		return rkbresume.Output{Exit: f.lint, Stdout: "ERROR b1: weak verb\n"}, nil
	case "render":
		dir := val("--out-dir")
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return rkbresume.Output{}, err
		}
		return rkbresume.Output{}, os.WriteFile(filepath.Join(dir, "resume.html"), []byte("<html></html>"), 0o600)
	case "fit":
		if f.die {
			return rkbresume.Output{Exit: 2, Stderr: "rkb: no Chrome/Chromium found"}, nil
		}
		if err := os.WriteFile(val("--out"), f.pdf, 0o600); err != nil {
			return rkbresume.Output{}, err
		}
		rep, _ := json.Marshal(map[string]any{"status": f.fit, "advice": "OVERFLOW: cut a line", "pages": f.pages})
		if err := os.WriteFile(val("--report"), rep, 0o600); err != nil {
			return rkbresume.Output{}, err
		}
		return rkbresume.Output{Exit: f.fit}, nil
	}
	return rkbresume.Output{}, errors.New("unexpected rkb command " + c.Args[0])
}

// resumeLLM is the llm the resume tests configure, also as workflows.resume: anthropic, on a
// model that is not Opus, so a request on Opus can only come from the default pin (config.ResumeModel).
var resumeLLM = config.LLM{Provider: "anthropic", Model: "claude-sonnet-5-5", InputNanoUSDPerToken: 2000, OutputNanoUSDPerToken: 10000}

// resumePriced is a provider that, like the metered Anthropic one, publishes
// Anthropic's price table.
type resumePriced struct{ llm.Provider }

func (resumePriced) PriceOf(model string) (budget.Prices, bool) { return anthropic.PriceOf(model) }

// resumeOnly serves and prices only the models it lists, and counts the turns.
type resumeOnly struct {
	*draftLLM
	serves map[string]bool
}

func (p resumeOnly) Capability(model string) (llm.Capability, bool) {
	if !p.serves[model] {
		return llm.Capability{}, false
	}
	return p.draftLLM.Capability(model)
}

func (p resumeOnly) PriceOf(model string) (budget.Prices, bool) {
	if !p.serves[model] {
		return budget.Prices{}, false
	}
	return anthropic.PriceOf(model)
}

const goodResumeReq = `{"job":{"company":"Acme Robotics","title":"Software Engineer, Tools","description":"Build research tools in Python and TypeScript for evaluation, tracing, latency, agents and kernels."},` +
	`"header":{"name":"Test Applicant","contact_lines":["applicant@example.invalid | 555-0100","https://example.invalid/in/test"]}}`

const resumeReply1 = `{"sections":[{"title":"Experience","entries":[{"entry":"alpha-job","bullets":["b2","b1"]}]}],` +
	`"jd_keywords":["research","tools","Python","TypeScript","evaluation","tracing","latency","agents"]}`

// resumeSetup writes a synthetic bank, two bullets both readers passed, a base
// selection and a config that names them, and replaces the stdin, rkb and
// provider seams. withLLM adds the test provider's configuration.
func resumeSetup(t *testing.T, input string, f *fakeResumeRKB, p llm.Provider) {
	t.Helper()
	cfgPath, _ := setup(t)
	mustCode(t, 0, "init")
	dir := t.TempDir()
	bin := filepath.Join(dir, "bin")
	if err := os.MkdirAll(bin, 0o755); err != nil {
		t.Fatal(err)
	}
	faketool.PDFToText(t, bin)
	t.Setenv("PATH", bin)

	bank := filepath.Join(dir, "bank.json")
	raw, _ := json.Marshal(map[string]any{
		"entries": map[string]any{"alpha-job": draftEntry("Engineer", "Acme", "b1", "b2")},
		"bullets": map[string]any{
			"b1": reviewedBullet("Cut latency by {{clmLat}}.", "Cut latency by 42%."),
			"b2": reviewedBullet("Built a tracing pipeline for evaluation.", "Built a tracing pipeline for evaluation."),
		},
	})
	if err := os.WriteFile(bank, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	base := filepath.Join(dir, "base.json")
	sel, _ := json.Marshal(map[string]any{
		"bank": "bank.json", "header": "default",
		"meta": map[string]any{"pages": 2, "output_basename": "Owner_Name_Resume"},
		"sections": []any{
			map[string]any{"title": "Experience", "kind": "entries", "entries": []any{map[string]any{"entry": "alpha-job", "bullets": []string{"b1", "b2"}}}},
			map[string]any{"title": "Skills", "kind": "lines", "lines": []any{map[string]any{"label": "Languages", "text": "Go"}}},
		},
	})
	if err := os.WriteFile(base, sel, 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.Load(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	cfg.KB = config.KB{Bank: bank, RKB: fakepath.Abs("/fake/rkb"), CodeRoot: dir, Selections: []string{base}, BaseSelection: base}
	if p != nil {
		cfg.LLM = resumeLLM
		cfg.Workflows = map[string]config.WorkflowModel{config.WorkflowResume: {Provider: resumeLLM.Provider, Model: resumeLLM.Model}}
	}
	if err := config.Save(cfgPath, cfg); err != nil {
		t.Fatal(err)
	}
	oldIn, oldRun, oldProv := resumeInput, resumeRunner, resumeProvider
	resumeInput = strings.NewReader(input)
	resumeRunner = f
	resumeProvider = func(context.Context, *wired) (llm.Provider, error) {
		if p == nil {
			return nil, errors.New("no provider in this test")
		}
		return p, nil
	}
	t.Cleanup(func() { resumeInput, resumeRunner, resumeProvider = oldIn, oldRun, oldProv })
}

func resumeOut(t *testing.T, stdout string) resumeReply {
	t.Helper()
	var r resumeReply
	if err := json.Unmarshal([]byte(stdout), &r); err != nil {
		t.Fatalf("stdout is not one JSON reply: %q (%v)", stdout, err)
	}
	return r
}

func noPersonalData(t *testing.T, where string, texts ...string) {
	t.Helper()
	for _, s := range texts {
		for _, personal := range []string{"Test Applicant", "applicant@example.invalid", "555-0100"} {
			if strings.Contains(s, personal) {
				t.Errorf("%q in %s: %q", personal, where, s)
			}
		}
	}
}

func TestResumeBuildsABasePDFWithoutAModelAndWithoutDevPrism(t *testing.T) {
	f := &fakeResumeRKB{pages: 2, pdf: testPDF}
	resumeSetup(t, goodResumeReq, f, nil)
	stdout, stderr := mustCode(t, 0, "resume")
	r := resumeOut(t, stdout)
	got, err := base64.StdEncoding.DecodeString(r.PDF)
	if err != nil || string(got) != string(testPDF) || r.Bytes != len(testPDF) || r.Error != "" {
		t.Fatalf("reply = %+v", r)
	}
	if r.Name != "Resume_Acme_Robotics.pdf" || r.Pages != 2 || r.Selection != "base" || r.Reason != "no llm provider is configured" {
		t.Errorf("reply = %+v", r)
	}
	// The shape the app and the extension read, unchanged, plus the new fields.
	var m map[string]any
	_ = json.Unmarshal([]byte(stdout), &m)
	for _, k := range []string{"pdf", "name", "bytes", "pages", "selection", "reason"} {
		if _, ok := m[k]; !ok {
			t.Errorf("reply lacks %q: %v", k, m)
		}
	}
	// The header was decoded and then left out of everything.
	noPersonalData(t, "the reply or stderr", stdout, stderr)
	for _, sel := range f.sels {
		noPersonalData(t, "a selection rkb read", sel)
		if strings.Contains(sel, "Owner_Name_Resume") {
			t.Error("the owner's output name was passed on")
		}
	}
	if strings.Contains(strings.Join(f.args[len(f.args)-1], " "), "--final") {
		t.Errorf("fit args = %v", f.args[len(f.args)-1])
	}
}

// The header is no longer required or validated (step 1 of its removal): the
// extension still sends one, an older or newer client may send none or one
// that was refused before (no name, a control character, too many lines), and
// each builds the same page, with nothing of it in the reply or on stderr.
func TestResumeNeitherRequiresNorValidatesTheHeader(t *testing.T) {
	const job = `"job":{"company":"Acme Robotics","title":"Engineer","description":"Build research tools in Python."}`
	for name, input := range map[string]string{
		"no header":                 `{` + job + `}`,
		"empty header":              `{` + job + `,"header":{}}`,
		"no name":                   `{` + job + `,"header":{"name":" "}}`,
		"name with a newline":       `{` + job + `,"header":{"name":"Test\nApplicant"}}`,
		"five contact lines":        `{` + job + `,"header":{"name":"Test Applicant","contact_lines":["1","2","3","4","5"]}}`,
		"contact line with control": `{` + job + `,"header":{"name":"Test Applicant","contact_lines":["555-0100\u0007"]}}`,
		"a normal header":           goodResumeReq,
	} {
		t.Run(name, func(t *testing.T) {
			f := &fakeResumeRKB{pages: 2, pdf: testPDF}
			resumeSetup(t, input, f, nil)
			stdout, stderr := mustCode(t, 0, "resume")
			r := resumeOut(t, stdout)
			if r.Error != "" || r.Code != "" || r.PDF == "" || r.Pages != 2 {
				t.Fatalf("reply = %+v", r)
			}
			noPersonalData(t, "the reply or stderr", stdout, stderr)
			for _, sel := range f.sels {
				noPersonalData(t, "a selection rkb read", sel)
			}
		})
	}
}

func TestResumeTailorsWithTheProviderAndNeverSendsTheHeader(t *testing.T) {
	f := &fakeResumeRKB{pages: 2, pdf: testPDF}
	p := &draftLLM{text: resumeReply1}
	resumeSetup(t, goodResumeReq, f, resumePriced{p})
	stdout, stderr := mustCode(t, 0, "resume")
	r := resumeOut(t, stdout)
	if r.Selection != "tailored" || r.Reason != "" || r.Error != "" || r.Pages != 2 {
		t.Fatalf("reply = %+v", r)
	}
	if len(p.reqs) != 1 {
		t.Fatalf("%d model turns", len(p.reqs))
	}
	if p.reqs[0].Model != resumeLLM.Model {
		t.Errorf("the turn ran on %q, want configured llm.model %q", p.reqs[0].Model, resumeLLM.Model)
	}
	noPersonalData(t, "the prompt", p.reqs[0].System, p.reqs[0].Messages[0].Text())
	noPersonalData(t, "the reply or stderr", stdout, stderr)
	user := p.reqs[0].Messages[0].Text()
	if !strings.Contains(user, "Build research tools") || !strings.Contains(user, "b1: Cut latency by 42%.") {
		t.Errorf("prompt lacks the posting or the evidence:\n%s", user)
	}
	if !strings.Contains(f.sels[len(f.sels)-1], `"b2"`) || strings.Index(f.sels[len(f.sels)-1], `"b2"`) > strings.Index(f.sels[len(f.sels)-1], `"b1"`) {
		t.Errorf("the model's order was not built:\n%s", f.sels[len(f.sels)-1])
	}
}

func TestResumeFallsBackToTheBaseWhenTheModelCannotAnswer(t *testing.T) {
	for name, p := range map[string]*draftLLM{
		"budget exhausted": {err: errors.Join(budget.ErrExhausted, errors.New("spent"))},
		"prose":            {text: "I would pick b1."},
	} {
		t.Run(name, func(t *testing.T) {
			f := &fakeResumeRKB{pages: 2, pdf: testPDF}
			resumeSetup(t, goodResumeReq, f, resumePriced{p})
			stdout, _ := mustCode(t, 0, "resume")
			r := resumeOut(t, stdout)
			if r.Selection != "base" || r.Reason == "" || r.PDF == "" {
				t.Fatalf("reply = %+v", r)
			}
		})
	}
}

func TestResumeWithoutAUsableProviderBuildsTheBase(t *testing.T) {
	f := &fakeResumeRKB{pages: 2, pdf: testPDF}
	resumeSetup(t, goodResumeReq, f, nil)
	cfgPath := os.Getenv("VANI_CONFIG")
	cfg, _ := config.Load(cfgPath)
	cfg.LLM = resumeLLM // configured, but the provider cannot be built (no key)
	if err := config.Save(cfgPath, cfg); err != nil {
		t.Fatal(err)
	}
	stdout, stderr := mustCode(t, 0, "resume")
	r := resumeOut(t, stdout)
	if r.Selection != "base" || r.Reason != "the model provider is not available" {
		t.Fatalf("reply = %+v", r)
	}
	if !strings.Contains(stderr, "no model") {
		t.Errorf("stderr = %q", stderr)
	}
}

// A provider that does not serve or price the configured resume model builds
// the base, says why, and never makes a model turn.
func TestResumeRefusesWhenModelCannotAnswer(t *testing.T) {
	geminiLLM := config.LLM{Provider: "gemini", Model: "gemini-4-hydrogen"}
	cases := map[string]struct {
		llm    config.LLM
		serves map[string]bool
		want   string
	}{
		"anthropic model not served": {resumeLLM, map[string]bool{"claude-opus-5-5": true}, "the provider does not serve " + resumeLLM.Model},
		"gemini model not served":    {geminiLLM, map[string]bool{"gemini-2.5-flash": true}, "the provider does not serve " + geminiLLM.Model},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			f := &fakeResumeRKB{pages: 2, pdf: testPDF}
			p := &draftLLM{text: resumeReply1}
			resumeSetup(t, goodResumeReq, f, resumeOnly{p, c.serves})
			cfgPath := os.Getenv("VANI_CONFIG")
			cfg, _ := config.Load(cfgPath)
			cfg.LLM = c.llm
			cfg.Workflows = map[string]config.WorkflowModel{config.WorkflowResume: {Provider: c.llm.Provider, Model: c.llm.Model}}
			if err := config.Save(cfgPath, cfg); err != nil {
				t.Fatal(err)
			}
			stdout, _ := mustCode(t, 0, "resume")
			r := resumeOut(t, stdout)
			if r.Selection != "base" || r.Reason != c.want || r.PDF == "" {
				t.Fatalf("reply = %+v, want a base resume because %q", r, c.want)
			}
			if len(p.reqs) != 0 {
				t.Errorf("%d model turns were made", len(p.reqs))
			}
		})
	}
}

// Without workflows.resume the turn runs on Opus, not llm.model, and a provider other than
// anthropic gets nothing.
func TestResumeWithoutAWorkflowIsOpusOnly(t *testing.T) {
	for name, c := range map[string]struct {
		llm    config.LLM
		reason string
	}{
		"llm.model is sonnet":    {resumeLLM, "the provider does not serve " + config.ResumeModel},
		"llm.provider is gemini": {config.LLM{Provider: "gemini", Model: "gemini-4-hydrogen"}, "resumes use " + config.ResumeModel + ", which needs llm.provider anthropic; set workflows.resume to use another"},
	} {
		t.Run(name, func(t *testing.T) {
			p := &draftLLM{text: resumeReply1}
			resumeSetup(t, goodResumeReq, &fakeResumeRKB{pages: 2, pdf: testPDF}, resumeOnly{p, map[string]bool{c.llm.Model: true}})
			cfgPath := os.Getenv("VANI_CONFIG")
			cfg, err := config.Load(cfgPath)
			if err != nil {
				t.Fatal(err)
			}
			cfg.LLM, cfg.Workflows = c.llm, nil
			if err := config.Save(cfgPath, cfg); err != nil {
				t.Fatal(err)
			}
			stdout, _ := mustCode(t, 0, "resume")
			if r := resumeOut(t, stdout); r.Selection != "base" || r.Reason != c.reason || len(p.reqs) != 0 {
				t.Fatalf("reply = %+v, %d turns; want a base resume because %q", r, len(p.reqs), c.reason)
			}
		})
	}
}

func TestResumeTailorsWithGeminiProvider(t *testing.T) {
	f := &fakeResumeRKB{pages: 2, pdf: testPDF}
	p := &draftLLM{text: resumeReply1}
	geminiCfg := config.LLM{Provider: "gemini", Model: "gemini-4-hydrogen"}
	priced := newPricedProvider(p, geminiCfg.Model, config.GeminiInputNanoUSD, config.GeminiOutputNanoUSD)
	resumeSetup(t, goodResumeReq, f, priced)
	cfgPath := os.Getenv("VANI_CONFIG")
	cfg, err := config.Load(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	cfg.LLM = geminiCfg
	cfg.Workflows = map[string]config.WorkflowModel{config.WorkflowResume: {Provider: geminiCfg.Provider, Model: geminiCfg.Model}}
	if err := config.Save(cfgPath, cfg); err != nil {
		t.Fatal(err)
	}
	stdout, stderr := mustCode(t, 0, "resume")
	r := resumeOut(t, stdout)
	if r.Selection != "tailored" || r.Reason != "" || r.Error != "" || r.Pages != 2 {
		t.Fatalf("reply = %+v", r)
	}
	if len(p.reqs) != 1 || p.reqs[0].Model != geminiCfg.Model {
		t.Fatalf("reqs = %+v, want 1 turn on %q", p.reqs, geminiCfg.Model)
	}
	noPersonalData(t, "the reply or stderr", stdout, stderr)
}

// A provider that publishes no price for the model would meter it at nothing
// known, so the turn is not made.
func TestResumeRefusesAnUnpricedProvider(t *testing.T) {
	f := &fakeResumeRKB{pages: 2, pdf: testPDF}
	p := &draftLLM{text: resumeReply1}
	resumeSetup(t, goodResumeReq, f, p) // draftLLM is not a budget.Pricer
	stdout, _ := mustCode(t, 0, "resume")
	r := resumeOut(t, stdout)
	if r.Selection != "base" || r.Reason != "the provider has no price for "+resumeLLM.Model || len(p.reqs) != 0 {
		t.Fatalf("reply = %+v, %d turns", r, len(p.reqs))
	}
}

func TestResumeRefusalsAreJSONWithCodes(t *testing.T) {
	big := append([]byte("%PDF-1.7\n"), make([]byte, maxResumePDF)...)
	cases := []struct {
		name, input, code string
		f                 *fakeResumeRKB
		mutate            func(t *testing.T, cfgPath string)
	}{
		{"not json", "{", "bad_request", &fakeResumeRKB{}, nil},
		{"unknown field", `{"job":{"description":"x"},"header":{"name":"A"},"ssn":"1"}`, "bad_request", &fakeResumeRKB{}, nil},
		{"unknown header field", `{"job":{"description":"x"},"header":{"name":"A","ssn":"1"}}`, "bad_request", &fakeResumeRKB{}, nil},
		{"no description", `{"job":{"company":"A"},"header":{"name":"A"}}`, "bad_request", &fakeResumeRKB{}, nil},
		{"oversized", `{"job":{"description":"` + strings.Repeat("d", maxResumeInput) + `"},"header":{"name":"A"}}`, "bad_request", &fakeResumeRKB{}, nil},
		{"kb not configured", goodResumeReq, "config", &fakeResumeRKB{}, func(t *testing.T, p string) {
			cfg, _ := config.Load(p)
			cfg.KB = config.KB{}
			if err := config.Save(p, cfg); err != nil {
				t.Fatal(err)
			}
		}},
		{"no base selection", goodResumeReq, "config", &fakeResumeRKB{}, func(t *testing.T, p string) {
			cfg, _ := config.Load(p)
			cfg.KB.Selections, cfg.KB.BaseSelection = nil, ""
			if err := config.Save(p, cfg); err != nil {
				t.Fatal(err)
			}
		}},
		{"rkb cannot run", goodResumeReq, "kb", &fakeResumeRKB{err: errors.New("exec: no such file")}, nil},
		{"lint errors", goodResumeReq, "lint", &fakeResumeRKB{lint: 1, pages: 2, pdf: testPDF}, nil},
		{"fit overflow", goodResumeReq, "fit", &fakeResumeRKB{fit: 2, pages: 3, pdf: testPDF}, nil},
		{"fit short", goodResumeReq, "fit", &fakeResumeRKB{fit: 3, pages: 1, pdf: testPDF}, nil},
		{"fit dies (no Chrome)", goodResumeReq, "render", &fakeResumeRKB{die: true}, nil},
		{"not a pdf", goodResumeReq, "render", &fakeResumeRKB{pages: 2, pdf: []byte("<html>")}, nil},
		{"over the cap", goodResumeReq, "too_large", &fakeResumeRKB{pages: 2, pdf: big}, nil},
		{"three pages", goodResumeReq, "pages", &fakeResumeRKB{pages: 3, pdf: testPDF}, nil},
		{"no page count", goodResumeReq, "render", &fakeResumeRKB{pages: 0, pdf: testPDF}, nil},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			resumeSetup(t, c.input, c.f, nil)
			if c.mutate != nil {
				c.mutate(t, os.Getenv("VANI_CONFIG"))
			}
			stdout, stderr := mustCode(t, 1, "resume")
			r := resumeOut(t, stdout)
			if r.Code != c.code || r.Error == "" || r.PDF != "" {
				t.Fatalf("reply = %+v, want code %q (stderr %q)", r, c.code, stderr)
			}
			noPersonalData(t, "the output", stdout, stderr)
		})
	}
}

// kb.vm_report wins and is never replaced by a guess; unset, the fallback in
// rkb's CV folder is used and the reply's note says which file and how old.
func TestResumeVMReportIsConfiguredOrNamedInTheNote(t *testing.T) {
	now := time.Now()
	root := t.TempDir()
	cfg := config.Config{KB: config.KB{CodeRoot: root}}
	if got, note, err := resumeVMReport(cfg, now); got != "" || err != nil || !strings.Contains(note, "no validator report") {
		t.Errorf("no report: %q %q %v", got, note, err)
	}
	cv := filepath.Join(root, "career", "CurriculumVitae")
	if err := os.MkdirAll(cv, 0o755); err != nil {
		t.Fatal(err)
	}
	plain := filepath.Join(cv, "vm_report.txt")
	if err := os.WriteFile(plain, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got, note, err := resumeVMReport(cfg, now); got != plain || err != nil || !strings.Contains(note, "vm_report.txt") {
		t.Errorf("got %q %q %v, want %q named in the note", got, note, err, plain)
	}
	full := filepath.Join(cv, "vm_report_full.txt")
	if err := os.WriteFile(full, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got, note, _ := resumeVMReport(cfg, now); got != full || !strings.Contains(note, "vm_report_full.txt") || !strings.Contains(note, "kb.vm_report is not set") {
		t.Errorf("got %q %q, want %q", got, note, full)
	}
	cfg.KB.VMReport = plain // the owner's choice beats the fallback, with no note
	if got, note, err := resumeVMReport(cfg, now); got != plain || note != "" || err != nil {
		t.Errorf("configured: %q %q %v", got, note, err)
	}
	cfg.KB.VMReport = filepath.Join(cv, "gone.txt") // set but missing: an error, not a guess
	if got, _, err := resumeVMReport(cfg, now); got != "" || err == nil {
		t.Errorf("missing configured report: %q %v", got, err)
	}
	cfg.KB.VMReport = cv // a folder is not a report
	if _, _, err := resumeVMReport(cfg, now); err == nil {
		t.Error("a folder must not pass as the report")
	}
}

func TestResumeVMReportSkipsQuietFallbackForBankDirReportAndFailsWhenOnlyFallbackIsBroken(t *testing.T) {
	now := time.Now()
	root := t.TempDir()
	cv := filepath.Join(root, "career", "CurriculumVitae")
	resumeDir := filepath.Join(cv, "resume")
	if err := os.MkdirAll(resumeDir, 0o755); err != nil {
		t.Fatal(err)
	}
	quietFull := filepath.Join(cv, "vm_report_full.txt")
	const quietBody = "[FAIL   ] broken edge\n  PRIMARY (recomputed from artifacts) : 102\n  LEDGER  (CV agrees with results doc): 29\n  FAIL                                : 1\nRESULT: PROBLEMS FOUND\n"
	if err := os.WriteFile(quietFull, []byte(quietBody), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg := config.Config{KB: config.KB{CodeRoot: root, Bank: filepath.Join(resumeDir, "bank.json")}}

	// Unset kb.vm_report with ONLY a broken/quiet fallback must fail closed, never pretend no report existed.
	if got, _, err := resumeVMReport(cfg, now); err == nil {
		t.Fatalf("broken-only fallback succeeded with %q; want error", got)
	}

	// Unset kb.vm_report with a quiet cv/vm_report_full.txt and a valid resume/vm_report.txt beside kb.bank
	// skips the quiet report, picks resume/vm_report.txt, and records both in the note.
	goodBankRep := filepath.Join(resumeDir, "vm_report.txt")
	const goodBody = "# rkb-vm-report generated=2026-10-01T00:00:00Z\n[PRIMARY] c1 40%\n  PRIMARY (recomputed from artifacts) : 1\n  LEDGER  (CV agrees with results doc): 0\nRESULT: PASSED\n"
	if err := os.WriteFile(goodBankRep, []byte(goodBody), 0o600); err != nil {
		t.Fatal(err)
	}
	got, note, err := resumeVMReport(cfg, now)
	if err != nil || got != goodBankRep {
		t.Fatalf("got (%q, %q, %v), want %q", got, note, err, goodBankRep)
	}
	if !strings.Contains(note, "vm_report.txt") || !strings.Contains(note, "vm_report_full.txt") {
		t.Errorf("note = %q; want both chosen vm_report.txt and skipped vm_report_full.txt named", note)
	}

	// Explicitly configured kb.vm_report pointing to quietFull must NEVER silently fall back to goodBankRep.
	f := &fakeResumeRKB{pages: 2, pdf: testPDF}
	resumeSetup(t, goodResumeReq, f, nil)
	c2, err := config.Load(os.Getenv("VANI_CONFIG"))
	if err != nil {
		t.Fatal(err)
	}
	c2.KB.VMReport = quietFull
	if err := config.Save(os.Getenv("VANI_CONFIG"), c2); err != nil {
		t.Fatal(err)
	}
	stdout, _ := mustCode(t, 1, "resume")
	if r := resumeOut(t, stdout); r.Code != "config" || !strings.Contains(r.Error, "131") {
		t.Errorf("explicit broken kb.vm_report reply = %+v; want code=config naming 131 passing checks", r)
	}
}

func TestResumeFileName(t *testing.T) {
	for in, want := range map[string]string{
		"Acme Robotics":          "Resume_Acme_Robotics.pdf",
		"  ":                     "Resume.pdf",
		"Ünïcode & Co., Inc.":    "Resume_Ünïcode_Co_Inc.pdf",
		"Acme\u0000\n<script>":   "Resume_Acme_script.pdf",
		"../../etc/passwd":       "Resume_etc_passwd.pdf",
		strings.Repeat("a", 500): "Resume_" + strings.Repeat("a", 60) + ".pdf",
	} {
		if got := resumeFileName(in); got != want {
			t.Errorf("resumeFileName(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestResumeIsInTheUsage(t *testing.T) {
	setup(t)
	_, stderr := mustCode(t, 2, "bogus")
	if !strings.Contains(stderr, "  resume ") {
		t.Errorf("usage does not list resume:\n%s", stderr)
	}
}
