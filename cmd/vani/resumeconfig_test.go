package main

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/bharathvbcr/Manvi/manvi/llm"
	"github.com/bharathvbcr/Vani/internal/config"
	"github.com/bharathvbcr/Vani/internal/contacts"
	"github.com/bharathvbcr/Vani/internal/jarvisio"
	"github.com/bharathvbcr/Vani/internal/rkbresume"
)

// resumeConfig is the one place the rkbresume.Config of every resume command is
// built: the same kb.* keys, validator report, work and lock folders and PDF cap
// for `vani resume` and `vani jobs resume`, and the model only when asked for.
func TestResumeConfigIsBuiltOnceForEveryCommand(t *testing.T) {
	f := &fakeResumeRKB{pages: 2, pdf: testPDF}
	p := &draftLLM{text: resumeReply1}
	resumeSetup(t, "", f, resumePriced{p})
	stateDir := os.Getenv("VANI_STATE_DIR")
	e := &env{configPath: os.Getenv("VANI_CONFIG"), stateDir: stateDir, stdout: io.Discard, stderr: io.Discard}

	asked := 0
	old := resumeProvider
	resumeProvider = func(ctx context.Context, w *wired) (llm.Provider, error) { asked++; return old(ctx, w) }
	t.Cleanup(func() { resumeProvider = old })

	w, err := e.resumeConfig(context.Background(), true)
	if err != nil {
		t.Fatal(err)
	}
	rc := w.RC
	if rc.Model != rkbresume.Model || rc.Provider == nil || rc.NoModel != "" || asked != 1 {
		t.Errorf("with a model: Model %q, provider %v, NoModel %q, asked %d", rc.Model, rc.Provider != nil, rc.NoModel, asked)
	}
	if rc.WorkDir != filepath.Join(stateDir, "resumes", ".tmp") || rc.LockDir != stateDir || rc.MaxPDF != maxResumePDF || rc.AllowBase || rc.Runner != rkbresume.Runner(f) {
		t.Errorf("config = %+v", rc)
	}
	if rc.Bank != w.Cfg.KB.Bank || rc.BaseSelection != w.Cfg.KB.BaseSelection || len(rc.Selections) != 1 || rc.VMReport != "" || w.VMNote == "" {
		t.Errorf("kb keys not carried: %+v note %q", rc, w.VMNote)
	}

	w, err = e.resumeConfig(context.Background(), false)
	if err != nil {
		t.Fatal(err)
	}
	if w.RC.Provider != nil || w.RC.Model != "" || asked != 1 {
		t.Errorf("without a model the provider was still built: %v %q asked %d", w.RC.Provider != nil, w.RC.Model, asked)
	}
}

func TestResumeConfigRefusesAnUnsetKnowledgeBaseWithTheConfigCode(t *testing.T) {
	resumeSetup(t, "", &fakeResumeRKB{}, nil)
	cfgPath := os.Getenv("VANI_CONFIG")
	e := &env{configPath: cfgPath, stateDir: os.Getenv("VANI_STATE_DIR"), stdout: io.Discard, stderr: io.Discard}
	cfg, err := config.Load(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	cfg.KB.RKB = ""
	if err := config.Save(cfgPath, cfg); err != nil {
		t.Fatal(err)
	}
	_, err = e.resumeConfig(context.Background(), false)
	var ce *codedError
	if err == nil || !errors.As(err, &ce) || ce.code != codeConfig {
		t.Fatalf("err = %v, want a coded %q error", err, codeConfig)
	}
}

func TestResumeConfigPopulatesExtraOwnerStringsFromJarvisAndFailsClosed(t *testing.T) {
	f := &fakeResumeRKB{pages: 2, pdf: testPDF}
	p := &draftLLM{text: resumeReply1}
	resumeSetup(t, "", f, resumePriced{p})
	e := &env{configPath: os.Getenv("VANI_CONFIG"), stateDir: os.Getenv("VANI_STATE_DIR"), stdout: io.Discard, stderr: io.Discard}

	jarvis := &countingJarvisStore{
		inner: &afJarvisStore{
			keys: []string{"given_name", "family_name", "address", "linkedin", "city", "country"},
			values: map[string]string{
				"given_name":  "Zqjarvisgiven",
				"family_name": "Zqjarvisfamily",
				"address":     "742 Zqevergreen Terrace",
				"linkedin":    "https://www.linkedin.com/in/zqjarvishandle",
				"city":        "Zqportland",
				"country":     "Zqcanada",
			},
		},
	}
	setFakeJarvis(t, jarvis, 0)

	w, err := e.resumeConfig(context.Background(), true)
	if err != nil {
		t.Fatalf("resumeConfig: %v", err)
	}
	for _, want := range []string{
		"Zqjarvisgiven Zqjarvisfamily",
		"Zqjarvisgiven",
		"Zqjarvisfamily",
		"742 Zqevergreen Terrace",
		"linkedin.com/in/zqjarvishandle",
		"Zqportland",
		"Zqcanada",
	} {
		if !slices.Contains(w.RC.ExtraOwnerStrings, want) {
			t.Errorf("ExtraOwnerStrings missing %q: %v", want, w.RC.ExtraOwnerStrings)
		}
	}
	if got := jarvis.listCalls.Load(); got != 1 {
		t.Errorf("jarvis List calls = %d, want 1", got)
	}

	// Fail closed when Jarvis errors or times out.
	for _, tc := range []struct {
		name    string
		store   contacts.Store
		timeout time.Duration
	}{
		{"list_error", &afJarvisStore{listErr: &jarvisio.Error{Code: jarvisio.CodeUnavailable, Message: "jarvis unavailable"}}, 0},
		{"timeout", &afJarvisStore{block: true}, 25 * time.Millisecond},
	} {
		t.Run(tc.name, func(t *testing.T) {
			setFakeJarvis(t, tc.store, tc.timeout)
			_, err := e.resumeConfig(context.Background(), true)
			var ce *codedError
			if err == nil || !errors.As(err, &ce) || ce.code != jarvisio.CodeUnavailable {
				t.Fatalf("err = %v, want coded %q error", err, jarvisio.CodeUnavailable)
			}
			if strings.Contains(err.Error(), "Zqjarvisgiven") {
				t.Errorf("error leaked contact value: %v", err)
			}
		})
	}
}

func TestResumeCommandScrubsJarvisContactsBeforeModelAndFailsClosed(t *testing.T) {
	f := &fakeResumeRKB{pages: 2, pdf: testPDF}
	p := &draftLLM{text: resumeReply1}
	req := `{"job":{"company":"Acme for Zqjarvisgiven","title":"Engineer (zqjarvishandle)","description":"Build research tools in Python and TypeScript for evaluation, tracing, latency, and agents.\nApplicant: Zqjarvisgiven Zqjarvisfamily.\nLocation: Zqportland, Zqcanada.\nProfile: linkedin.com/in/zqjarvishandle."}}`
	resumeSetup(t, req, f, resumePriced{p})

	jarvis := &afJarvisStore{
		keys: []string{"given_name", "family_name", "github", "linkedin", "city", "country"},
		values: map[string]string{
			"given_name":  "Zqjarvisgiven",
			"family_name": "Zqjarvisfamily",
			"github":      "zqjarvishandle",
			"linkedin":    "https://www.linkedin.com/in/zqjarvishandle",
			"city":        "Zqportland",
			"country":     "Zqcanada",
		},
	}
	setFakeJarvis(t, jarvis, 0)

	stdout, stderr := mustCode(t, 0, "resume")
	if !strings.Contains(stdout, `"selection":"tailored"`) {
		t.Fatalf("resume stdout = %q stderr = %q", stdout, stderr)
	}
	if len(p.reqs) != 1 {
		t.Fatalf("model calls = %d, want 1", len(p.reqs))
	}
	sent := p.reqs[0].Messages[0].Text()
	for _, secret := range []string{"Zqjarvisgiven", "Zqjarvisfamily", "zqjarvishandle", "Zqportland", "Zqcanada"} {
		if strings.Contains(sent, secret) {
			t.Errorf("vani resume model prompt leaked Jarvis value %q:\n%s", secret, sent)
		}
		if strings.Contains(stderr, secret) {
			t.Errorf("vani resume stderr leaked Jarvis value %q:\n%s", secret, stderr)
		}
	}

	// Fail closed when Jarvis is unreachable: 0 model calls and code unavailable.
	p2 := &draftLLM{text: resumeReply1}
	resumeSetup(t, req, &fakeResumeRKB{pages: 2, pdf: testPDF}, resumePriced{p2})
	setFakeJarvis(t, &afJarvisStore{
		listErr: &jarvisio.Error{Code: jarvisio.CodeUnavailable, Message: "jarvis serve did not answer"},
	}, 0)

	stdout, _ = mustCode(t, 1, "resume")
	if !strings.Contains(stdout, `"`+jarvisio.CodeUnavailable+`"`) {
		t.Fatalf("unreachable jarvis resume stdout = %q, want code %q", stdout, jarvisio.CodeUnavailable)
	}
	if len(p2.reqs) != 0 {
		t.Fatalf("vani resume called model %d times despite unreachable Jarvis", len(p2.reqs))
	}
}
