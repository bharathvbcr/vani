package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/bharathvbcr/Vani/internal/config"
	"github.com/bharathvbcr/Vani/internal/contacts"
	"github.com/bharathvbcr/Vani/internal/decide/fieldtriage"
	"github.com/bharathvbcr/Vani/internal/decide/llmbackend"
	"github.com/bharathvbcr/Vani/internal/egress"
	"github.com/bharathvbcr/Vani/internal/jarvisio"
	"github.com/bharathvbcr/Vani/internal/suggest"
	"github.com/bharathvbcr/Vani/internal/track"
	"github.com/bharathvbcr/decide"
)

func TestSuggestBlocksLetterheadAndJarvisWithoutTrackWordsFile(t *testing.T) {
	dir := t.TempDir()
	basePath := filepath.Join(dir, "base.json")
	if err := os.WriteFile(basePath, []byte(`{
		"header": {
			"name": "Ada Lovelace",
			"email": "ada.letterhead@example.com"
		},
		"sections": []
	}`), 0o600); err != nil {
		t.Fatal(err)
	}
	bankPath := filepath.Join(dir, "bank.json")
	if err := os.WriteFile(bankPath, []byte(`{"entries":{}}`), 0o600); err != nil {
		t.Fatal(err)
	}

	cat := &fakeCatalog{
		keys: []string{"given_name", "family_name", "github"},
		text: map[string]string{
			"given_name":  "Zephyra",
			"family_name": "Kestrel",
			"github":      "github.com/zephyrakestrel",
		},
	}
	prevCat := openCatalog
	openCatalog = func() catalog { return cat }
	t.Cleanup(func() { openCatalog = prevCat })

	req := `{"job":{"company":"Modal","title":"Engineer","description":"Build the fastest serverless GPU platform for inference workloads."},
"fields":[
 {"id":"q1","label":"Why Modal?","kind":"textarea"},
 {"id":"q2","label":"Note for Ada Lovelace","kind":"text"},
 {"id":"q3","label":"Reference for Zephyra Kestrel","kind":"text"},
 {"id":"q4","label":"Pick a handle","kind":"choice","options":["Standard","github.com/zephyrakestrel"]}]}`

	p := &suggestLLM{kinds: map[string]string{"Why Modal?": "essay"}}
	suggestSetup(t, req, p)
	// Point the test config at our letterhead base selection; track.WordsFile is absent.
	cfgPath := filepath.Join(dir, "config.json")
	cfg := config.Default()
	cfg.LLM.Provider = "anthropic"
	cfg.LLM.Model = "claude-opus-5-5"
	cfg.LLM.InputNanoUSDPerToken = 1000
	cfg.LLM.OutputNanoUSDPerToken = 2000
	cfg.AllowedHosts = append(cfg.AllowedHosts, "api.anthropic.com")
	cfg.KB.BaseSelection = basePath
	cfg.KB.Selections = []string{basePath}
	cfg.KB.Bank = bankPath
	rawCfg, err := json.Marshal(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(cfgPath, rawCfg, 0o600); err != nil {
		t.Fatal(err)
	}

	var out, errb bytes.Buffer
	e := &env{stdout: &out, stderr: &errb, configPath: cfgPath, stateDir: t.TempDir()}
	if err := e.cmdSuggest(nil); err != nil {
		t.Fatalf("cmdSuggest: %v (stdout: %s, stderr: %s)", err, out.String(), errb.String())
	}
	r := suggestOut(t, out.String())
	if r.Error != "" || len(r.Fields) != 4 {
		t.Fatalf("reply = %+v", r)
	}
	byID := map[string]suggest.Suggestion{}
	for _, f := range r.Fields {
		byID[f.ID] = f
	}
	if byID["q1"].Status != suggest.Drafted {
		t.Errorf("clean field q1 = %+v, want drafted", byID["q1"])
	}
	for _, id := range []string{"q2", "q3", "q4"} {
		if byID[id].Status != suggest.Manual {
			t.Errorf("%s = %+v, want manual", id, byID[id])
		}
	}
	for _, m := range p.all {
		for _, secret := range []string{"Ada Lovelace", "Zephyra", "Kestrel", "zephyrakestrel"} {
			if strings.Contains(m, secret) {
				t.Errorf("owner string %q reached model: %q", secret, m)
			}
		}
	}
	if strings.Contains(errb.String(), "Zephyra") || strings.Contains(errb.String(), "Ada Lovelace") {
		t.Errorf("stderr leaked owner identity: %s", errb.String())
	}
}

func TestContactsChooseBlocksPersonalShapesAndUnifiedOwnerIdentity(t *testing.T) {
	dir := t.TempDir()
	basePath := filepath.Join(dir, "base.json")
	if err := os.WriteFile(basePath, []byte(`{"header":{"name":"Ada Lovelace"},"sections":[]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	bankPath := filepath.Join(dir, "bank.json")
	if err := os.WriteFile(bankPath, []byte(`{"entries":{}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	cfgPath := filepath.Join(dir, "config.json")
	cfg := config.Default()
	cfg.KB.BaseSelection = basePath
	cfg.KB.Selections = []string{basePath}
	cfg.KB.Bank = bankPath
	rawCfg, err := json.Marshal(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(cfgPath, rawCfg, 0o600); err != nil {
		t.Fatal(err)
	}

	cat := &fakeCatalog{
		keys: []string{"website", "given_name"},
		text: map[string]string{"website": "https://zephyra.example", "given_name": "Zephyra"},
	}
	prevCat := openCatalog
	openCatalog = func() catalog { return cat }
	models := 0
	prevModels := contactModels
	contactModels = func(context.Context, *env) (contacts.Asker, contacts.Asker, error) {
		models++
		return &scriptAsk{rd: decide.SlotReading{Reading: decide.Answered, Value: "website"}}, nil, nil
	}
	t.Cleanup(func() {
		openCatalog = prevCat
		contactModels = prevModels
	})

	for _, label := range []string{
		"Reach ada@example.com",
		"Phone +1 415-555-0199",
		"Link https://linkedin.com/in/ada",
		"Portfolio for Ada Lovelace",
		"Question for Zephyra",
	} {
		var out, errb bytes.Buffer
		e := &env{stdout: &out, stderr: &errb, configPath: cfgPath, stateDir: t.TempDir()}
		old := contactsInput
		contactsInput = strings.NewReader(fmt.Sprintf(`{"op":"choose","label":%q,"kind":"text"}`, label))
		err := e.cmdContacts(nil)
		contactsInput = old
		if err != nil {
			t.Fatalf("%q: err %v", label, err)
		}
		var got contactChoice
		if err := json.Unmarshal(out.Bytes(), &got); err != nil {
			t.Fatalf("%q: %v (%s)", label, err, out.String())
		}
		if got.Status != string(contacts.Skipped) || got.Detail != "blocked" {
			t.Errorf("%q: got %+v, want skipped/blocked", label, got)
		}
	}
	if models != 0 {
		t.Fatalf("contactModels called %d times for blocked labels, want 0", models)
	}
}

// TestDecisionBackendsScrubOutboundHTTPPayloads is an HTTP spy test verifying
// that contactModels and fieldRouter wrap their jev.Backend and fmbackend
// instances in llmbackend.ScrubbingBackend so zero raw PII crosses the wire.
func TestDecisionBackendsScrubOutboundHTTPPayloads(t *testing.T) {
	var mu sync.Mutex
	var bodies []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		mu.Lock()
		bodies = append(bodies, string(raw))
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"answers":{"key":{"choice":"website","confidence":0.95},"kind":{"choice":"essay","confidence":0.95}},"usage":{"input_tokens":10}}`))
	}))
	defer srv.Close()

	dir := t.TempDir()
	stateDir := t.TempDir()
	tracksDir := filepath.Join(stateDir, "tracks")
	if err := os.MkdirAll(tracksDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(tracksDir, track.WordsFile), []byte("TrackSecretOwner\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	basePath := filepath.Join(dir, "base.json")
	if err := os.WriteFile(basePath, []byte(`{"header":{"name":"Ada Lovelace"},"sections":[]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	bankPath := filepath.Join(dir, "bank.json")
	if err := os.WriteFile(bankPath, []byte(`{"entries":{}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	cat := &fakeCatalog{
		keys: []string{"given_name"},
		text: map[string]string{"given_name": "JarvisSecretName"},
	}
	prevCat := openCatalog
	openCatalog = func() catalog { return cat }
	t.Cleanup(func() { openCatalog = prevCat })

	cfg := config.Default()
	cfg.Decide.Provider = config.DecisionSubQ
	cfg.LLM.Provider = "anthropic"
	cfg.LLM.Model = "claude-opus-5-5"
	cfg.LLM.InputNanoUSDPerToken = 1000
	cfg.LLM.OutputNanoUSDPerToken = 2000
	cfg.AllowedHosts = append(cfg.AllowedHosts, "api.subq.ai", "api.anthropic.com")
	cfg.KB.BaseSelection = basePath
	cfg.KB.Selections = []string{basePath}
	cfg.KB.Bank = bankPath
	cfgPath := filepath.Join(dir, "config.json")
	rawCfg, err := json.Marshal(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(cfgPath, rawCfg, 0o600); err != nil {
		t.Fatal(err)
	}

	t.Setenv(noKeychainEnv, "1")
	t.Setenv("SUBQ_API_KEY", "test-subq-key")

	loopDoer := func(config.Config) (egress.Doer, error) {
		return egress.NewLoopback(5*time.Second, 0)
	}
	prevContactsEP, prevContactsDoer := contactsDecisionEndpoint, contactsDecisionDoer
	prevSuggestEP, prevSuggestDoer := suggestDecisionEndpoint, suggestDecisionDoer
	contactsDecisionEndpoint, contactsDecisionDoer = srv.URL+"/v1/systemone", loopDoer
	suggestDecisionEndpoint, suggestDecisionDoer = srv.URL+"/v1/systemone", loopDoer
	t.Cleanup(func() {
		contactsDecisionEndpoint, contactsDecisionDoer = prevContactsEP, prevContactsDoer
		suggestDecisionEndpoint, suggestDecisionDoer = prevSuggestEP, prevSuggestDoer
	})

	piiContext := "Field type: text\nQuestion label:\nAda Lovelace JarvisSecretName TrackSecretOwner ada@example.com +1 415-555-0199 https://linkedin.com/in/adalovelace www.ada.dev/cv"
	forbidden := []string{
		"Ada Lovelace",
		"JarvisSecretName",
		"TrackSecretOwner",
		"ada@example.com",
		"415-555-0199",
		"https://linkedin.com/in/adalovelace",
		"www.ada.dev/cv",
	}

	// 1. contactModels -> route.Ask
	e := &env{stdout: io.Discard, stderr: io.Discard, configPath: cfgPath, stateDir: stateDir}
	route, _, err := e.contactModels(context.Background())
	if err != nil {
		t.Fatalf("contactModels: %v", err)
	}
	qContacts := decide.Question{
		Task:    contacts.Task,
		Prompt:  contacts.Prompt,
		Context: []byte(piiContext),
		Slots:   []decide.Slot{{Name: contacts.Slot, Options: []string{"website", contacts.None}}},
	}
	if _, err := route.Ask(context.Background(), qContacts); err != nil {
		t.Fatalf("contactModels route.Ask: %v", err)
	}
	if string(qContacts.Context) != piiContext {
		t.Fatal("contactModels mutated caller Question.Context")
	}

	// 2. fieldRouter -> router.Decide
	w := &wired{cfg: cfg, stateDir: stateDir, warn: io.Discard}
	router, err := w.fieldRouter(&suggestLLM{})
	if err != nil {
		t.Fatalf("fieldRouter: %v", err)
	}
	qField := decide.Question{
		Task:    fieldtriage.Task,
		Prompt:  fieldtriage.Prompt,
		Context: []byte(piiContext),
		Slots:   []decide.Slot{{Name: fieldtriage.Slot, Options: []string{fieldtriage.Essay, fieldtriage.Other}}},
	}
	if _, err := router.Decide(context.Background(), qField); err != nil {
		t.Fatalf("fieldRouter Decide: %v", err)
	}
	if string(qField.Context) != piiContext {
		t.Fatal("fieldRouter mutated caller Question.Context")
	}

	mu.Lock()
	defer mu.Unlock()
	if len(bodies) < 2 {
		t.Fatalf("expected at least 2 HTTP spy requests (contactModels + fieldRouter), got %d", len(bodies))
	}
	for i, body := range bodies {
		for _, secret := range forbidden {
			if strings.Contains(body, secret) {
				t.Errorf("outbound HTTP request #%d leaked %q: %s", i, secret, body)
			}
		}
		if !strings.Contains(body, llmbackend.RedactedMask) {
			t.Errorf("outbound HTTP request #%d missing redacted mask: %s", i, body)
		}
	}
}

type failingGetCatalog struct {
	keys    []string
	listErr error
	getErr  error
}

func (f *failingGetCatalog) List(context.Context) ([]string, error) {
	if f.listErr != nil {
		return nil, f.listErr
	}
	return f.keys, nil
}

func (f *failingGetCatalog) Get(context.Context, string) (string, error) {
	return "", f.getErr
}

func TestOwnerIdentityFailsClosedOnJarvisAndLetterheadErrors(t *testing.T) {
	cfg := config.Default()
	stateDir := t.TempDir()

	// Missing Jarvis executable is not an error (Jarvis not installed).
	if _, err := loadOwnerIdentity(context.Background(), cfg, stateDir, &failingGetCatalog{
		listErr: &jarvisio.Error{Code: jarvisio.CodeUnavailable, Message: "jarvis executable is missing"},
	}); err != nil {
		t.Fatalf("missing jarvis executable should not fail: %v", err)
	}

	// Jarvis serve timeout / did-not-answer must fail closed.
	if _, err := loadOwnerIdentity(context.Background(), cfg, stateDir, &failingGetCatalog{
		listErr: &jarvisio.Error{Code: jarvisio.CodeUnavailable, Message: "jarvis serve did not answer"},
	}); err == nil {
		t.Fatal("jarvis serve timeout should fail closed")
	}

	// Partial Jarvis Get failure must fail closed.
	if _, err := loadOwnerIdentity(context.Background(), cfg, stateDir, &failingGetCatalog{
		keys:   []string{"given_name"},
		getErr: context.DeadlineExceeded,
	}); err == nil {
		t.Fatal("jarvis get failure should fail closed")
	}

	// Configured base selection that is malformed JSON must fail closed.
	badBase := filepath.Join(t.TempDir(), "bad.json")
	if err := os.WriteFile(badBase, []byte("{not-json"), 0o600); err != nil {
		t.Fatal(err)
	}
	cfgBad := config.Default()
	cfgBad.KB.BaseSelection = badBase
	if _, err := loadOwnerIdentity(context.Background(), cfgBad, stateDir, nil); err == nil {
		t.Fatal("malformed configured base selection should fail closed")
	}
}

// A key Jarvis lists but no longer stores has no value to redact: it is
// skipped like loadJarvisContacts does, and the stored keys still feed the
// scrubber. Any other read failure still fails closed.
func TestOwnerIdentitySkipsJarvisKeyNotStored(t *testing.T) {
	cfg := config.Default()
	stateDir := t.TempDir()
	store := &afJarvisStore{
		keys:   []string{"given_name", "phone"},
		values: map[string]string{"given_name": "Zqnotstoredowner"},
	}
	ident, err := loadOwnerIdentity(context.Background(), cfg, stateDir, store)
	if err != nil {
		t.Fatalf("listed but not stored key should be skipped, got %v", err)
	}
	if !ident.HasIdentifying("signed Zqnotstoredowner") {
		t.Fatal("stored Jarvis value missing from owner identity")
	}
	store.getErr = map[string]error{"phone": &jarvisio.Error{Code: jarvisio.CodeUnavailable, Message: "jarvis serve did not answer"}}
	if _, err := loadOwnerIdentity(context.Background(), cfg, stateDir, store); err == nil {
		t.Fatal("unavailable Jarvis read should fail closed")
	}
}

func TestFieldRouterLLMFallbackAndDraftUseUnifiedIdentity(t *testing.T) {
	dir := t.TempDir()
	stateDir := t.TempDir()
	cat := &fakeCatalog{
		keys: []string{"given_name"},
		text: map[string]string{"given_name": "JarvisOnlyOwner"},
	}
	prevCat := openCatalog
	openCatalog = func() catalog { return cat }
	t.Cleanup(func() { openCatalog = prevCat })

	// 1. fieldRouter falling through to llmbackend.New must scrub JarvisOnlyOwner and contact shapes.
	cfg := config.Default()
	cfg.LLM.Provider = "anthropic"
	cfg.LLM.Model = "claude-opus-5-5"
	cfg.LLM.InputNanoUSDPerToken = 1000
	cfg.LLM.OutputNanoUSDPerToken = 2000
	cfg.AllowedHosts = append(cfg.AllowedHosts, "api.anthropic.com")
	p := &suggestLLM{kinds: map[string]string{"Why Modal?": "essay"}}
	w := &wired{cfg: cfg, stateDir: stateDir, warn: io.Discard}
	router, err := w.fieldRouter(p)
	if err != nil {
		t.Fatalf("fieldRouter: %v", err)
	}
	q := decide.Question{
		Task:    fieldtriage.Task,
		Prompt:  fieldtriage.Prompt,
		Context: []byte("Field type: text\nQuestion label:\nJarvisOnlyOwner ada@example.com https://ada.dev/cv"),
		Slots:   []decide.Slot{{Name: fieldtriage.Slot, Options: []string{fieldtriage.Essay, fieldtriage.Other}}},
	}
	if _, err := router.Decide(context.Background(), q); err != nil {
		t.Fatalf("router.Decide: %v", err)
	}
	if len(p.all) == 0 {
		t.Fatal("expected fallback llmbackend.New to be invoked")
	}
	for _, msg := range p.all {
		for _, secret := range []string{"JarvisOnlyOwner", "ada@example.com", "https://ada.dev/cv"} {
			if strings.Contains(msg, secret) {
				t.Errorf("fieldRouter LLM fallback leaked %q: %q", secret, msg)
			}
		}
	}

	// 2. suggestOnce drafting with a Jarvis-only owner name in the job description must not send it to the draft model.
	p2 := &suggestLLM{kinds: map[string]string{"Why Modal?": "essay"}}
	req := `{"job":{"company":"Modal","title":"Engineer","description":"Role referred by JarvisOnlyOwner for serverless GPU systems."},
"fields":[{"id":"q1","label":"Why Modal?","kind":"textarea"}]}`
	suggestSetup(t, req, p2)
	cfgPath := filepath.Join(dir, "config.json")
	rawCfg, err := json.Marshal(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(cfgPath, rawCfg, 0o600); err != nil {
		t.Fatal(err)
	}
	var out, errb bytes.Buffer
	e := &env{stdout: &out, stderr: &errb, configPath: cfgPath, stateDir: stateDir}
	if err := e.cmdSuggest(nil); err != nil {
		t.Fatalf("cmdSuggest: %v", err)
	}
	for _, msg := range p2.all {
		if strings.Contains(msg, "JarvisOnlyOwner") {
			t.Errorf("draft request leaked Jarvis-only owner name: %q", msg)
		}
	}
}

func TestOwnerIdentityRedactsStandaloneLetterheadNamesWithoutJarvisAndFailsClosed(t *testing.T) {
	dir := t.TempDir()
	stateDir := t.TempDir()
	basePath := filepath.Join(dir, "base.json")
	bankPath := filepath.Join(dir, "bank.json")
	if err := os.WriteFile(basePath, []byte(`{"header":"primary","sections":[]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(bankPath, []byte(`{"headers":{"primary":{"name":"Ada Q. Lovelace","location":"New York, NY"}}}`), 0o600); err != nil {
		t.Fatal(err)
	}

	cfg := config.Default()
	cfg.KB.BaseSelection = basePath
	cfg.KB.Bank = bankPath

	// Jarvis is absent (nil catalog).
	ident, err := loadOwnerIdentity(context.Background(), cfg, stateDir, nil)
	if err != nil {
		t.Fatalf("loadOwnerIdentity failed: %v", err)
	}
	for _, text := range []string{"Welcome Ada", "Reference for Lovelace", "Ada Q. Lovelace"} {
		if !ident.HasIdentifying(text) {
			t.Errorf("HasIdentifying(%q) = false, want true", text)
		}
		if got := ident.Scrubber().Scrub(text); strings.Contains(got, "Ada") || strings.Contains(got, "Lovelace") {
			t.Errorf("Scrub(%q) = %q, leaked standalone letterhead name", text, got)
		}
	}
	// Non-name location words must not be split into standalone terms.
	if ident.HasIdentifying("Build new distributed systems") {
		t.Error("HasIdentifying matched ordinary word 'new' from location")
	}

	// Unreadable/missing bank for a named header must fail closed.
	cfgMissingBank := config.Default()
	cfgMissingBank.KB.BaseSelection = basePath
	cfgMissingBank.KB.Bank = filepath.Join(dir, "missing-bank.json")
	if _, err := loadOwnerIdentity(context.Background(), cfgMissingBank, stateDir, nil); err == nil {
		t.Fatal("expected loadOwnerIdentity to fail closed when configured bank header is unreadable")
	}
}
