package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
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
	"github.com/bharathvbcr/Vani/internal/decide/jdreasons"
	"github.com/bharathvbcr/Vani/internal/decide/jdtriage"
	"github.com/bharathvbcr/Vani/internal/decide/kbmatch"
	"github.com/bharathvbcr/Vani/internal/decide/llmbackend"
	"github.com/bharathvbcr/Vani/internal/egress"
	"github.com/bharathvbcr/Vani/internal/jarvisio"
	"github.com/bharathvbcr/Vani/internal/jobinsight"
	"github.com/bharathvbcr/Vani/internal/ledger"
	"github.com/bharathvbcr/Vani/internal/posting"
	"github.com/bharathvbcr/Vani/internal/suggest"
	"github.com/bharathvbcr/Vani/internal/track"
	"github.com/bharathvbcr/decide"
	"github.com/bharathvbcr/decide/jev"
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

	// Unconfigured Jarvis (no VANI_JARVIS_* set) is not an error.
	if _, err := loadOwnerIdentity(context.Background(), cfg, stateDir, &failingGetCatalog{
		listErr: &jarvisio.Error{Code: jarvisio.CodeUnavailable, Message: "jarvis serve is not configured"},
	}); err != nil {
		t.Fatalf("unconfigured jarvis should not fail: %v", err)
	}
	if _, err := loadOwnerIdentity(context.Background(), cfg, stateDir, jarvisio.Client{}); err != nil {
		t.Fatalf("empty jarvis client should not fail: %v", err)
	}

	// Missing Jarvis executable, relative paths, and missing bank must fail closed.
	for _, listErr := range []error{
		&jarvisio.Error{Code: jarvisio.CodeUnavailable, Message: "jarvis executable is missing"},
		&jarvisio.Error{Code: jarvisio.CodeUnavailable, Message: "jarvis binary and root must be absolute paths"},
		&jarvisio.Error{Code: jarvisio.CodeJarvis, Message: "inputs read failed: bank executable is missing"},
	} {
		if _, err := loadOwnerIdentity(context.Background(), cfg, stateDir, &failingGetCatalog{listErr: listErr}); err == nil {
			t.Fatalf("expected %v to fail closed", listErr)
		}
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
// skipped like loadJarvisContactMap does, and the stored keys still feed the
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

// TestAllCloudDecisionPathsScrubUnifiedOwnerIdentity verifies that every cloud
// jev.New path (daily triage runnerFor, kbmatchDecider, notes, fieldRouter,
// contactModels, and decisionBackend directly) scrubs terms from
// identifying-words.txt, strict letterhead, and Jarvis contacts before bytes
// leave the process.
func TestAllCloudDecisionPathsScrubUnifiedOwnerIdentity(t *testing.T) {
	ctx := context.Background()
	var mu sync.Mutex
	var bodies []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		mu.Lock()
		bodies = append(bodies, string(raw))
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"answers":{"kb_match":{"choice":"fit","confidence":0.9},"fit":{"choice":"none","confidence":0.9},"gap":{"choice":"none","confidence":0.9},"check":{"choice":"none","confidence":0.9},"role_fit":{"choice":"yes","confidence":0.9},"us_role":{"choice":"yes","confidence":0.9},"category":{"choice":"systems","confidence":0.9}},"usage":{"input_tokens":10}}`))
	}))
	defer srv.Close()

	dir := t.TempDir()
	stateDir := t.TempDir()
	tracksDir := filepath.Join(stateDir, "tracks")
	if err := os.MkdirAll(tracksDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(tracksDir, track.WordsFile), []byte("ZqDecisionTrack\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	basePath := filepath.Join(dir, "base.json")
	if err := os.WriteFile(basePath, []byte(`{"header":{"name":"ZqDecisionHeader"},"sections":[]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	cat := &fakeCatalog{
		keys: []string{"given_name"},
		text: map[string]string{"given_name": "ZqDecisionJarvis"},
	}
	prevCat := openCatalog
	openCatalog = func() catalog { return cat }
	t.Cleanup(func() { openCatalog = prevCat })

	t.Setenv(noKeychainEnv, "1")
	t.Setenv("SUBQ_API_KEY", "test-subq-key")

	cfg := config.Default()
	cfg.Decide.Provider = config.DecisionSubQ
	cfg.AllowedHosts = append(cfg.AllowedHosts, "api.subq.ai")
	cfg.KB.BaseSelection = basePath

	loopDoer, err := egress.NewLoopback(5*time.Second, 0)
	if err != nil {
		t.Fatal(err)
	}

	prevKBEP, prevKBDoer := kbmatchEndpoint, kbmatchDoer
	prevNotesEP := notesEndpoint
	kbmatchEndpoint = srv.URL + "/v1/systemone"
	kbmatchDoer = func(config.Config) (egress.Doer, error) { return loopDoer, nil }
	notesEndpoint = srv.URL + "/v1/systemone"
	t.Cleanup(func() {
		kbmatchEndpoint, kbmatchDoer = prevKBEP, prevKBDoer
		notesEndpoint = prevNotesEP
	})

	piiText := "Posting with ZqDecisionTrack, ZqDecisionHeader, ZqDecisionJarvis, and ada@example.com."
	forbidden := []string{"ZqDecisionTrack", "ZqDecisionHeader", "ZqDecisionJarvis", "ada@example.com"}

	// 1. Direct wired.decisionBackend (used by daily triage runnerFor and summarywhatiftriage).
	w := &wired{cfg: cfg, stateDir: stateDir, warn: io.Discard}
	db, err := w.decisionBackend(ctx, jev.Config{
		Descriptions: triageDescriptions(cfg.Decide),
		Instructions: triageInstructions(cfg.Decide),
	}, srv.URL+"/v1/systemone", loopDoer)
	if err != nil {
		t.Fatalf("decisionBackend: %v", err)
	}
	if _, err := db.Decide(ctx, decide.Question{
		Task:    jdtriage.Task,
		Prompt:  "Triage",
		Context: []byte(piiText),
		Slots:   []decide.Slot{{Name: "role_fit", Options: []string{"yes", "no"}}},
	}); err != nil {
		t.Fatalf("decisionBackend.Decide: %v", err)
	}

	// 2. kbmatchDecider OpenRouter path.
	wKB := &wired{cfg: cfg, stateDir: stateDir, warn: io.Discard}
	kbDec, err := kbmatchDecider(ctx, wKB, config.KBMatchOpenRouter)
	if err != nil {
		t.Fatalf("kbmatchDecider: %v", err)
	}
	if _, err := kbDec.Decide(ctx, decide.Question{
		Task:    kbmatch.Task,
		Prompt:  "Match",
		Context: []byte(piiText),
		Slots:   []decide.Slot{{Name: kbmatch.Slot, Options: append([]string(nil), jobinsight.KBMatchOrder[:]...)}},
	}); err != nil {
		t.Fatalf("kbmatchDecider.Decide: %v", err)
	}

	// 3. notes (reasonscmd.go) OpenRouter path.
	reasonsCat := jdreasons.Catalog{
		Version:      jdreasons.Version,
		TargetSHA256: jdreasons.TargetHash(cfg.TargetSummary),
		Fit:          []jdreasons.Item{{ID: "f1", Label: "Systems fit", Description: "Strong systems background."}},
		Gap:          []jdreasons.Item{{ID: "g1", Label: "Domain gap", Description: "Different domain."}},
		Check:        []jdreasons.Item{{ID: "c1", Label: "Level check", Description: "Verify level."}},
	}
	if err := jdreasons.Write(filepath.Join(stateDir, jdreasons.FileName), reasonsCat, true); err != nil {
		t.Fatal(err)
	}
	wNotes := &wired{cfg: cfg, stateDir: stateDir, warn: io.Discard}
	explainer, skip := wNotes.notes(loopDoer, nil)
	if skip || explainer == nil {
		t.Fatalf("w.notes returned (%v, %v), want active explainer", explainer, skip)
	}
	if _, err := explainer.Explain(ctx, ledger.Record{Posting: posting.Posting{
		Company:     "Acme",
		Title:       "Engineer",
		Description: piiText,
	}}); err != nil {
		t.Fatalf("notes Explain: %v", err)
	}

	// 4. Verify runnerFor wraps its OpenRouter decision backend in ScrubbingBackend.
	wRun := &wired{cfg: cfg, stateDir: stateDir, warn: io.Discard}
	if _, err := wRun.runnerFor(ctx, loopDoer, true); err != nil {
		t.Fatalf("runnerFor: %v", err)
	}
	if wRun.ownerIdent == nil {
		t.Fatal("runnerFor did not populate w.ownerIdent via decisionBackend")
	}

	mu.Lock()
	defer mu.Unlock()
	if len(bodies) < 3 {
		t.Fatalf("expected at least 3 HTTP spy requests, got %d", len(bodies))
	}
	for i, body := range bodies {
		for _, secret := range forbidden {
			if strings.Contains(body, secret) {
				t.Errorf("decision HTTP request #%d leaked %q: %s", i, secret, body)
			}
		}
		if !strings.Contains(body, llmbackend.RedactedMask) {
			t.Errorf("decision HTTP request #%d missing redacted mask: %s", i, body)
		}
	}
}

// checkScrubASTViolations inspects a parsed Go file in cmd/vani and reports
// any production call to jev.New outside the approved shared builders
// (decisionwire.go:decisionBackend and wire.go:localBackendNamed) or any call
// to llmbackend.WrapScrubbing (which omits identifying-words.txt).
func checkScrubASTViolations(filename string, f *ast.File, fset *token.FileSet) []string {
	var violations []string
	var inspectNode func(funcName string, node ast.Node)
	inspectNode = func(funcName string, node ast.Node) {
		ast.Inspect(node, func(n ast.Node) bool {
			call, ok := n.(*ast.CallExpr)
			if !ok {
				return true
			}
			sel, ok := call.Fun.(*ast.SelectorExpr)
			if !ok {
				return true
			}
			pkg, ok := sel.X.(*ast.Ident)
			if !ok {
				return true
			}
			pos := fset.Position(call.Pos())
			switch pkg.Name + "." + sel.Sel.Name {
			case "jev.New":
				allowed := (filename == "decisionwire.go" && funcName == "decisionBackend") ||
					(filename == "wire.go" && funcName == "localBackendNamed")
				if !allowed {
					violations = append(violations, fmt.Sprintf("%s:%d: direct jev.New call in %s (use wired.decisionBackend)", filename, pos.Line, funcName))
				}
			case "llmbackend.WrapScrubbing":
				violations = append(violations, fmt.Sprintf("%s:%d: direct llmbackend.WrapScrubbing call in %s (use llmbackend.WrapScrubbingWithScrubber with ownerIdentity)", filename, pos.Line, funcName))
			}
			return true
		})
	}
	for _, decl := range f.Decls {
		switch d := decl.(type) {
		case *ast.FuncDecl:
			inspectNode(d.Name.Name, d.Body)
		default:
			inspectNode("<top-level>", decl)
		}
	}
	return violations
}

// TestASTGuardNoDirectJevNewOrWrapScrubbing enforces that no production file
// in cmd/vani/ bypasses the shared ownerIdentity-scrubbed builders.
func TestASTGuardNoDirectJevNewOrWrapScrubbing(t *testing.T) {
	entries, err := os.ReadDir(".")
	if err != nil {
		t.Fatal(err)
	}
	fset := token.NewFileSet()
	parsed := 0
	for _, e := range entries {
		name := e.Name()
		if !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		f, err := parser.ParseFile(fset, name, nil, 0)
		if err != nil {
			t.Fatalf("parse %s: %v", name, err)
		}
		parsed++
		for _, v := range checkScrubASTViolations(name, f, fset) {
			t.Error(v)
		}
	}
	if parsed == 0 {
		t.Fatal("parsed 0 production .go files in cmd/vani")
	}

	// Self-test: verify the guard rejects direct jev.New and llmbackend.WrapScrubbing calls.
	t.Run("rejects_direct_calls", func(t *testing.T) {
		badSrc := `package main
func sneaky() {
	_, _ = jev.New(jc, d)
	_ = llmbackend.WrapScrubbing(p, nil)
}
`
		fset2 := token.NewFileSet()
		f, err := parser.ParseFile(fset2, "sneaky.go", badSrc, 0)
		if err != nil {
			t.Fatal(err)
		}
		got := checkScrubASTViolations("sneaky.go", f, fset2)
		if len(got) != 2 {
			t.Fatalf("expected 2 AST guard violations, got %d: %v", len(got), got)
		}
	})
}
