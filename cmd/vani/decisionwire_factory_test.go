package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/bharathvbcr/Manvi/manvi/llm"
	"github.com/bharathvbcr/Vani/internal/autofill"
	"github.com/bharathvbcr/Vani/internal/config"
	"github.com/bharathvbcr/Vani/internal/decide/fielddecide"
	"github.com/bharathvbcr/Vani/internal/decide/jdreasons"
	"github.com/bharathvbcr/Vani/internal/decide/skillpick"
	"github.com/bharathvbcr/Vani/internal/egress"
	"github.com/bharathvbcr/Vani/internal/ledger"
	"github.com/bharathvbcr/Vani/internal/posting"
	"github.com/bharathvbcr/Vani/internal/track"
	"github.com/bharathvbcr/decide"
	"github.com/bharathvbcr/decide/lappi"
)

// startFakeLappiSocket starts a local Unix domain socket server speaking the
// Lappi JSON-line protocol. answers maps task -> chosen option value.
func startFakeLappiSocket(t *testing.T, answers map[string]string) (string, *[]string, *sync.Mutex) {
	t.Helper()
	dir, err := os.MkdirTemp("/tmp", "vani-lappi-*")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	sock := filepath.Join(dir, "l.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	var mu sync.Mutex
	var asked []string
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go func() {
				defer func() { _ = conn.Close() }()
				line, err := bufio.NewReader(conn).ReadBytes('\n')
				if err != nil {
					return
				}
				var req lappi.Request
				if json.Unmarshal(line, &req) != nil || len(req.Slots) != 1 {
					return
				}
				mu.Lock()
				asked = append(asked, req.Task)
				mu.Unlock()
				val, ok := answers[req.Task]
				if !ok && len(req.Slots[0].Options) > 0 {
					val = req.Slots[0].Options[0]
				}
				resp := map[string]any{
					"status":         "ok",
					"schema_version": 1,
					"backend":        "qd-metal/test",
					"degraded":       false,
					"slots": map[string]any{
						req.Slots[0].Name: map[string]any{
							"value":         val,
							"conformal_set": []string{val},
							"score":         0.85,
							"noul":          false,
							"degraded":      false,
						},
					},
				}
				b, _ := json.Marshal(resp)
				_, _ = conn.Write(append(b, '\n'))
			}()
		}
	}()
	return sock, &asked, &mu
}

func TestCentralFactoryLocalOnlyPrivacyGuards(t *testing.T) {
	w := &wired{cfg: config.Default(), stateDir: t.TempDir(), warn: io.Discard}
	fakeProv := &retriageLLM{text: rtAnswer}
	fakeDoer, err := egress.New(egress.Config{AllowedHosts: []string{"openrouter.ai"}})
	if err != nil {
		t.Fatal(err)
	}
	fakeShadow := &escFake{}

	cases := []struct {
		name string
		prof decisionProfile
	}{
		{
			name: "cloud decision tier",
			prof: decisionProfile{Name: "p1", LocalOnly: true, Tiers: []decisionTier{tierDecision}},
		},
		{
			name: "cloud llm tier",
			prof: decisionProfile{Name: "p2", LocalOnly: true, Tiers: []decisionTier{tierLLM}},
		},
		{
			name: "shadow flag",
			prof: decisionProfile{Name: "p3", LocalOnly: true, Tiers: []decisionTier{tierLappi}, AllowShadow: true},
		},
		{
			name: "shadow backend",
			prof: decisionProfile{Name: "p4", LocalOnly: true, Tiers: []decisionTier{tierLappi}, Shadow: fakeShadow},
		},
		{
			name: "escalation flag",
			prof: decisionProfile{Name: "p5", LocalOnly: true, Tiers: []decisionTier{tierLappi}, AllowEscalate: true},
		},
		{
			name: "cloud provider",
			prof: decisionProfile{Name: "p6", LocalOnly: true, Tiers: []decisionTier{tierLappi}, Provider: fakeProv},
		},
		{
			name: "egress doer",
			prof: decisionProfile{Name: "p7", LocalOnly: true, Tiers: []decisionTier{tierLappi}, Doer: fakeDoer},
		},
		{
			name: "remote endpoint",
			prof: decisionProfile{Name: "p8", LocalOnly: true, Tiers: []decisionTier{tierLappi}, Endpoint: "https://openrouter.ai/api/v1/decisions"},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := w.buildDecisionRouter(context.Background(), tc.prof); !errors.Is(err, errLocalOnlyViolation) {
				t.Fatalf("buildDecisionRouter(%s) err = %v, want errLocalOnlyViolation", tc.name, err)
			}
			if _, err := w.buildLocalLappiBackend(tc.prof); !errors.Is(err, errLocalOnlyViolation) {
				t.Fatalf("buildLocalLappiBackend(%s) err = %v, want errLocalOnlyViolation", tc.name, err)
			}
		})
	}

	// buildLocalLappiBackend also rejects profiles that do not declare LocalOnly.
	if _, err := w.buildLocalLappiBackend(decisionProfile{Name: "non-local", Tiers: []decisionTier{tierLappi}}); !errors.Is(err, errLocalOnlyViolation) {
		t.Fatalf("non-LocalOnly buildLocalLappiBackend err = %v, want errLocalOnlyViolation", err)
	}

	// Valid LocalOnly profile succeeds cleanly with no cloud requests.
	rt, err := w.buildDecisionRouter(context.Background(), w.fieldDecideProfile())
	if err != nil || rt == nil {
		t.Fatalf("valid LocalOnly profile failed: rt=%v err=%v", rt, err)
	}
	if rt.Shadow != nil {
		t.Fatalf("LocalOnly router must never have a Shadow backend")
	}
}

func TestCentralFactorySharedSpendCapAndProvider(t *testing.T) {
	state := t.TempDir()
	cap1, err := sharedDecisionCap(state, 2.50)
	if err != nil {
		t.Fatal(err)
	}
	cap2, err := sharedDecisionCap(state, 2.50)
	if err != nil {
		t.Fatal(err)
	}
	if cap1 != cap2 {
		t.Fatalf("expected shared *decide.DailyCap instance for same stateDir and capUSD, got %p != %p", cap1, cap2)
	}

	cfg := anthropicConfig(t)
	w := &wired{cfg: cfg, stateDir: state, warn: io.Discard}
	p1, err := w.sharedProvider(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	p2, err := w.sharedProvider(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if p1 != p2 {
		t.Fatalf("expected shared metered llm.Provider instance on wired, got %p != %p", p1, p2)
	}
	w.reload(cfg)
	p3, err := w.sharedProvider(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if p3 == p1 {
		t.Fatalf("expected reload to refresh sharedProvider instance")
	}
}

func TestCentralFactoryCloudScrubbingAndFailClosed(t *testing.T) {
	state := t.TempDir()
	cfg := config.Default()
	cfg.LLM = config.LLM{Provider: "anthropic", Model: "claude-sonnet-5-5", InputNanoUSDPerToken: 1000, OutputNanoUSDPerToken: 5000}

	// Seed an owner identifying word and verify the factory scrubs it before
	// reaching the cloud LLM provider.
	wordsDir := track.Dir(cfg, state)
	if err := os.MkdirAll(wordsDir, 0o700); err != nil {
		t.Fatal(err)
	}
	ownerSecret := "ZaphodBeeblebroxUniqueOwner"
	if err := os.WriteFile(filepath.Join(wordsDir, track.WordsFile), []byte(ownerSecret+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	fakeLLM := &retriageLLM{text: rtAnswer}
	w := &wired{cfg: cfg, stateDir: state, warn: io.Discard}
	rt, err := w.buildDecisionRouter(context.Background(), decisionProfile{
		Name:     "scrub-test",
		Tiers:    []decisionTier{tierLLM},
		Provider: fakeLLM,
		LLMModel: "claude-sonnet-5-5",
	})
	if err != nil {
		t.Fatalf("buildDecisionRouter: %v", err)
	}
	q := decide.Question{
		Task:    "career.jd_triage",
		Prompt:  "Triage",
		Context: []byte("Candidate " + ownerSecret + " builds ML inference systems."),
		Slots:   []decide.Slot{{Name: "role_fit", Options: []string{"strong_fit", "mismatch"}}},
	}
	if _, err := rt.Decide(context.Background(), q); err != nil {
		t.Fatalf("rt.Decide: %v", err)
	}
	if len(fakeLLM.reqs) != 1 {
		t.Fatalf("expected 1 LLM request, got %d", len(fakeLLM.reqs))
	}
	var sent strings.Builder
	for _, m := range fakeLLM.reqs[0].Messages {
		for _, b := range m.Content {
			if tb, ok := b.(llm.TextBlock); ok {
				sent.WriteString(tb.Text)
			}
		}
	}
	if strings.Contains(sent.String(), ownerSecret) {
		t.Fatalf("owner identity leaked through central factory cloud backend: %q", sent.String())
	}

	// Fail closed when owner identity cannot be loaded (oversized identifying-words.txt).
	badState := t.TempDir()
	badTrack := track.Dir(cfg, badState)
	if err := os.MkdirAll(badTrack, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(badTrack, track.WordsFile), bytes.Repeat([]byte("a"), 2<<20), 0o600); err != nil {
		t.Fatal(err)
	}
	wBad := &wired{cfg: cfg, stateDir: badState, warn: io.Discard}
	if _, err := wBad.buildDecisionRouter(context.Background(), decisionProfile{
		Name:     "fail-closed-test",
		Tiers:    []decisionTier{tierLLM},
		Provider: fakeLLM,
		LLMModel: "claude-sonnet-5-5",
	}); err == nil {
		t.Fatalf("expected buildDecisionRouter to fail closed when owner identity cannot load")
	}
}

func TestAllElevenCLIWorkflowsUseCentralFactory(t *testing.T) {
	clearKeys(t)
	t.Setenv("OPENROUTER_API_KEY", "test-or-key")
	t.Setenv("ANTHROPIC_API_KEY", "test-anth-key")

	var mu sync.Mutex
	var built []string
	oldHook := onBuildDecisionRouter
	onBuildDecisionRouter = func(name string) {
		mu.Lock()
		built = append(built, name)
		mu.Unlock()
	}
	t.Cleanup(func() { onBuildDecisionRouter = oldHook })

	state := t.TempDir()
	cfg := config.Default()
	cfg.TargetSummary = "ML inference systems engineer"
	cfg.Decide.OpenRouterModel = "liquid/d1.3-ultra"
	cfg.Decide.DailyUSD.OpenRouter = 5.0
	cfg.Decide.DailyUSD.LLM = 10.0
	cfg.Decide.Escalate = &config.Escalate{Enabled: true}
	cfg.LLM = config.LLM{Provider: "anthropic", Model: "claude-sonnet-5-5", TriageModel: "claude-haiku-5-5", InputNanoUSDPerToken: 1000, OutputNanoUSDPerToken: 5000}
	cfg.AllowedHosts = []string{"openrouter.ai"}
	cfgPath := filepath.Join(state, "config.json")
	if err := config.Save(cfgPath, cfg); err != nil {
		t.Fatal(err)
	}

	ctx := context.Background()
	doer, err := egress.New(egress.Config{AllowedHosts: cfg.AllowedHosts})
	if err != nil {
		t.Fatal(err)
	}
	w := &wired{cfg: cfg, stateDir: state, warn: io.Discard}
	fakeLLM := &retriageLLM{text: rtAnswer, usage: llm.Usage{InputTokens: 10, OutputTokens: 5}}

	// 1. jobs retriage
	asker := &retriageAsker{cfg: cfg, w: w, model: "claude-haiku-5-5", summary: cfg.TargetSummary, pin: 1000, pout: 5000}
	rec := ledger.Record{Key: "gh:acme:1", Posting: posting.Posting{Key: "gh:acme:1", Title: "ML Engineer", Description: rtDesc}}
	pr, err := asker.question(ctx, rec)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, re := asker.read(ctx, fakeLLM, filepath.Join(state, "manual"), rec, pr); re != nil {
		t.Fatalf("retriage read failed: %+v", re)
	}

	// 2, 3, 4. teacher, auditor, silver (all share teacherDecider)
	tdLLM, err := teacherDecider(ctx, w, "claude-haiku-5-5")
	if err != nil {
		t.Fatalf("teacherDecider LLM: %v", err)
	}
	if _, ok := tdLLM.(*decide.Router); !ok {
		t.Fatalf("teacherDecider LLM returned %T, want *decide.Router", tdLLM)
	}
	tdDec, err := teacherDecider(ctx, w, cfg.Decide.DecisionModel())
	if err != nil {
		t.Fatalf("teacherDecider decision model: %v", err)
	}
	if _, ok := tdDec.(*decide.Router); !ok {
		t.Fatalf("teacherDecider decision model returned %T, want *decide.Router", tdDec)
	}

	// 5. escalate (metered LLM and secondary decision model)
	escLLM, err := w.escalateRouter(ctx, fakeLLM, doer)
	if err != nil || escLLM == nil {
		t.Fatalf("escalateRouter LLM: rt=%v err=%v", escLLM, err)
	}
	escDec, err := w.buildDecisionRouter(ctx, w.escalateProfile(nil, doer))
	if err != nil || escDec == nil {
		t.Fatalf("escalate secondary decision model: rt=%v err=%v", escDec, err)
	}

	// 6. contacts (primary chain + Claude slotAsker behind router profile)
	e := &env{configPath: cfgPath, stateDir: state, stdout: io.Discard, stderr: io.Discard}
	if _, _, err := e.contactModels(ctx); err != nil {
		t.Fatalf("contactModels: %v", err)
	}

	// 7. kbmatch (both LLM and OpenRouter decision model)
	if _, err := kbmatchDecider(ctx, w, config.KBMatchLLM); err != nil {
		t.Fatalf("kbmatchDecider LLM: %v", err)
	}
	if _, err := kbmatchDecider(ctx, w, config.KBMatchOpenRouter); err != nil {
		t.Fatalf("kbmatchDecider OpenRouter: %v", err)
	}

	// 8. reasons
	catPath := filepath.Join(state, jdreasons.FileName)
	cat := jdreasons.Catalog{
		Version:      jdreasons.Version,
		TargetSHA256: jdreasons.TargetHash(cfg.TargetSummary),
		Fit:          []jdreasons.Item{{ID: "ml", Label: "ML inference", Description: "ML inference systems"}},
		Gap:          []jdreasons.Item{{ID: "gap1", Label: "Different stack", Description: "Different stack"}},
		Check:        []jdreasons.Item{{ID: "chk1", Label: "Team scope", Description: "Team scope"}},
	}
	catBytes, err := json.Marshal(cat)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(catPath, catBytes, 0o600); err != nil {
		t.Fatal(err)
	}
	if exp, skip := w.notes(doer, nil); exp == nil || skip {
		t.Fatalf("w.notes failed: exp=%v skip=%v", exp, skip)
	}

	// 9. suggest
	if _, err := w.fieldRouter(fakeLLM); err != nil {
		t.Fatalf("fieldRouter: %v", err)
	}

	// 10. wire (triage)
	if _, err := w.runnerFor(ctx, doer, true); err != nil {
		t.Fatalf("runnerFor: %v", err)
	}

	// 11. summarywhatiftriage
	if _, err := defaultOpenWhatIfTriager(ctx, cfg, state, nil); err != nil {
		t.Fatalf("defaultOpenWhatIfTriager: %v", err)
	}

	wantProfiles := []string{
		"retriage",
		"teacher",
		"teacher-decision",
		"escalate",
		"contacts",
		"contacts-llm",
		"kbmatch-llm",
		"kbmatch-decision",
		"reasons",
		"suggest",
		"triage",
		"whatif-triage",
	}
	mu.Lock()
	got := slices.Clone(built)
	mu.Unlock()
	for _, want := range wantProfiles {
		if !slices.Contains(got, want) {
			t.Errorf("expected workflow profile %q to be built through central factory; got %v", want, got)
		}
	}
}

func TestFieldDecideCLIIntegration(t *testing.T) {
	var cloudHits atomic.Int64
	cloudSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		cloudHits.Add(1)
		http.Error(w, "cloud must not be called", http.StatusForbidden)
	}))
	t.Cleanup(cloudSrv.Close)

	sock, asked, askedMu := startFakeLappiSocket(t, map[string]string{
		fielddecide.TaskSelect: "Yes",
		fielddecide.TaskInput:  "5 years",
	})

	req := autofill.Request{
		V: 1,
		Fields: []autofill.Field{
			{ID: "f1", Label: "Are you willing to relocate?", Kind: "select", Options: []string{"No", "Yes"}},
			{ID: "f2", Label: "Years of Go experience", Kind: "text"},
		},
		Bank: []autofill.Answer{
			{Key: "go_years", Labels: []string{"Years of Go experience"}, Value: []string{"5 years"}},
			{Key: "py_years", Labels: []string{"Years of Python experience"}, Value: []string{"3 years"}},
		},
	}

	e := &env{stateDir: t.TempDir(), stdout: io.Discard, stderr: io.Discard}

	// Disabled (default): returns not_asked ("disabled") with zero Lappi or cloud calls.
	cfgOff := config.Default()
	cfgOff.Decide.FieldDecisions = false
	cfgOff.Decide.Lappi = &config.Lappi{Socket: sock, TimeoutMS: 2000}
	offProps := e.autofillFieldDecisions(context.Background(), cfgOff, req)
	if len(offProps) != 2 {
		t.Fatalf("disabled proposals len = %d, want 2", len(offProps))
	}
	for i, p := range offProps {
		if p.Reading != decide.NotAsked || p.Detail != "disabled" {
			t.Fatalf("disabled proposal[%d] = %+v, want not_asked/disabled", i, p)
		}
	}
	askedMu.Lock()
	if len(*asked) != 0 {
		t.Fatalf("disabled fielddecide called Lappi: %v", *asked)
	}
	askedMu.Unlock()

	// Enabled: routes Select and Input to *lappi.Backend over local socket, zero cloud hits.
	cfgOn := config.Default()
	cfgOn.Decide.FieldDecisions = true
	cfgOn.Decide.Lappi = &config.Lappi{Socket: sock, TimeoutMS: 2000}
	onProps := e.autofillFieldDecisions(context.Background(), cfgOn, req)
	if len(onProps) != 2 {
		t.Fatalf("enabled proposals len = %d, want 2", len(onProps))
	}
	if onProps[0].Reading != decide.Answered || onProps[0].Index != 1 {
		t.Fatalf("select proposal = %+v, want answered index 1 ('Yes')", onProps[0])
	}
	if onProps[1].Reading != decide.Answered || onProps[1].Index < 0 {
		t.Fatalf("input proposal = %+v, want answered", onProps[1])
	}
	askedMu.Lock()
	gotTasks := slices.Clone(*asked)
	askedMu.Unlock()
	if !slices.Contains(gotTasks, fielddecide.TaskSelect) || !slices.Contains(gotTasks, fielddecide.TaskInput) {
		t.Fatalf("expected Lappi tasks %q and %q, got %v", fielddecide.TaskSelect, fielddecide.TaskInput, gotTasks)
	}
	if cloudHits.Load() != 0 {
		t.Fatalf("local-only fielddecide sent %d requests to cloud", cloudHits.Load())
	}

	// Enabled without Lappi configured: abstains cleanly with not_asked/no_backend.
	cfgNoLappi := config.Default()
	cfgNoLappi.Decide.FieldDecisions = true
	cfgNoLappi.Decide.Lappi = nil
	noLappiProps := e.autofillFieldDecisions(context.Background(), cfgNoLappi, req)
	for i, p := range noLappiProps {
		if p.Reading != decide.NotAsked || p.Detail != "no_backend" {
			t.Fatalf("no-lappi proposal[%d] = %+v, want not_asked/no_backend", i, p)
		}
	}
}

func TestSkillPickCLIIntegration(t *testing.T) {
	var cloudHits atomic.Int64
	cloudSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		cloudHits.Add(1)
		http.Error(w, "cloud must not be called", http.StatusForbidden)
	}))
	t.Cleanup(cloudSrv.Close)

	sock, asked, askedMu := startFakeLappiSocket(t, map[string]string{
		skillpick.Task: "Kubernetes",
	})

	// Build a minimal eligible KB bank + selection + fake rkb claims runner.
	dir := t.TempDir()
	bankPath := filepath.Join(dir, "bank.json")
	bankJSON := `{"entries":{"role_1":{"title":"Backend Engineer","stack":"Go, Kubernetes, PostgreSQL","bullets":["b1"]}},"bullets":{"b1":{"text":"Built distributed Go services on Kubernetes."}}}`

	e := &env{stateDir: t.TempDir(), stdout: io.Discard, stderr: io.Discard}
	terms := []string{"Container orchestration with Kubernetes"}

	// Disabled (default): returns not_asked ("disabled") with zero Lappi or cloud calls.
	cfgOff := config.Default()
	cfgOff.Decide.SkillPick = false
	cfgOff.Decide.Lappi = &config.Lappi{Socket: sock, TimeoutMS: 2000}
	cfgOff.KB.Bank = bankPath
	wireEligibleKB(t, &cfgOff, bankPath, bankJSON)
	offProps := e.coverageSkillPicks(context.Background(), cfgOff, terms)
	if len(offProps) != 1 || offProps[0].Reading != decide.NotAsked || offProps[0].Detail != "disabled" {
		t.Fatalf("disabled skillpick proposals = %+v, want not_asked/disabled", offProps)
	}
	askedMu.Lock()
	if len(*asked) != 0 {
		t.Fatalf("disabled skillpick called Lappi: %v", *asked)
	}
	askedMu.Unlock()

	// Enabled: routes PickFrom to *lappi.Backend over local socket, zero cloud hits.
	cfgOn := cfgOff
	cfgOn.Decide.SkillPick = true
	onProps := e.coverageSkillPicks(context.Background(), cfgOn, terms)
	if len(onProps) != 1 || onProps[0].Reading != decide.Answered || onProps[0].Index < 0 {
		t.Fatalf("enabled skillpick proposals = %+v, want answered", onProps)
	}
	askedMu.Lock()
	gotTasks := slices.Clone(*asked)
	askedMu.Unlock()
	if !slices.Contains(gotTasks, skillpick.Task) {
		t.Fatalf("expected Lappi task %q, got %v", skillpick.Task, gotTasks)
	}
	if cloudHits.Load() != 0 {
		t.Fatalf("local-only skillpick sent %d requests to cloud", cloudHits.Load())
	}

	// Enabled without Lappi configured: abstains cleanly with not_asked/no_backend.
	cfgNoLappi := cfgOn
	cfgNoLappi.Decide.Lappi = nil
	noLappiProps := e.coverageSkillPicks(context.Background(), cfgNoLappi, terms)
	if len(noLappiProps) != 1 || noLappiProps[0].Reading != decide.NotAsked || noLappiProps[0].Detail != "no_backend" {
		t.Fatalf("no-lappi skillpick proposals = %+v, want not_asked/no_backend", noLappiProps)
	}
}
