package main

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/bharathvbcr/Manvi/manvi/credentials"
	"github.com/bharathvbcr/Manvi/manvi/llm/anthropic"
	"github.com/bharathvbcr/Manvi/manvi/llm/budget"
	"github.com/bharathvbcr/Vani/internal/config"
	"github.com/bharathvbcr/Vani/internal/decide/jdtriage"
	"github.com/bharathvbcr/Vani/internal/jobcategory"
	"github.com/bharathvbcr/Vani/internal/ledger"
	"github.com/bharathvbcr/Vani/internal/pipeline"
	"github.com/bharathvbcr/Vani/internal/posting"
)

// anthropicConfig is a valid config whose only decision backend is the
// Anthropic LLM, reached through ANTHROPIC_BASE_URL on loopback.
func anthropicConfig(t *testing.T) config.Config {
	t.Helper()
	clearKeys(t)
	t.Setenv("ANTHROPIC_API_KEY", "test-key-not-real")
	t.Setenv(credentials.AnthropicWorkspaceEnv, "")
	cfg := config.Default()
	cfg.Decide.OpenRouterModel = ""
	cfg.LLM = config.LLM{Provider: "anthropic", Model: "claude-opus-5-5", InputNanoUSDPerToken: 4000, OutputNanoUSDPerToken: 20000}
	cfg.Decide.DailyUSD.LLM = 10
	cfg.Watchlist = nil
	if err := cfg.Validate(); err != nil {
		t.Fatal(err)
	}
	return cfg
}

// triageReply is the JSON an LLM would answer the triage question with: every
// slot's first option, except the ones in pick.
func triageReply(pick map[string]string) string {
	obj := map[string]string{}
	for _, s := range jdtriage.Slots {
		obj[s.Name] = s.Options[0].Value
		if v, ok := pick[s.Name]; ok {
			obj[s.Name] = v
		}
	}
	for k, v := range pick {
		if _, exists := obj[k]; !exists {
			obj[k] = v
		}
	}
	b, _ := json.Marshal(obj)
	return string(b)
}

func liveEvent(key posting.Key) ledger.Event {
	return ledger.Event{V: ledger.SchemaVersion, At: now().UTC().Truncate(time.Second), Key: key, Status: posting.Live, Reason: "listed",
		Posting: &posting.Posting{Key: key, Company: "Acme", Title: "Engineer", Description: "Build and operate large-scale inference systems for production models. Fully remote within the US."}}
}

// `vani status --json` carries what each decision backend did in the last real
// run: a configured run through the CLI, the wired pipeline and a fake Lappi
// agent writes backend_stats into the run record, and status reads it back.
// (runReport once left BackendStats out, so the meter was collected and then
// lost.)
func TestWiredRunWritesBackendStatsToTheRunRecord(t *testing.T) {
	cfgPath, stateDir := setup(t)
	sock, calls := fakeLappiAgent(t, nil)
	cfg := lappiPrimaryConfig(t, sock)
	if err := config.Save(cfgPath, cfg); err != nil {
		t.Fatal(err)
	}
	l, err := ledger.Open(filepath.Join(stateDir, "ledger"))
	if err != nil {
		t.Fatal(err)
	}
	if err := l.Append(context.Background(), liveEvent("gh:acme:1")); err != nil {
		t.Fatal(err)
	}
	if err := l.Close(); err != nil {
		t.Fatal(err)
	}

	_, stderr := mustCode(t, 0, "run-once")
	if got := calls.Load(); got != int64(len(jdtriage.Families)) {
		t.Fatalf("%d requests reached Lappi, want %d\nstderr: %s", got, len(jdtriage.Families), stderr)
	}
	out, _ := mustCode(t, 0, "status", "--json")
	var raw struct {
		LastRun struct {
			BackendStats map[string]struct {
				Calls    int            `json:"calls"`
				Readings map[string]int `json:"readings"`
			} `json:"backend_stats"`
		} `json:"last_run"`
	}
	if err := json.Unmarshal([]byte(out), &raw); err != nil {
		t.Fatal(err)
	}
	st, ok := raw.LastRun.BackendStats["lappi"]
	if !ok || st.Calls != 1 || st.Readings["answered"] != len(jdtriage.Families) {
		t.Fatalf("status --json last_run.backend_stats = %+v\n%s", raw.LastRun.BackendStats, out)
	}
	if rec, err := readRunRecord(stateDir); err != nil || rec == nil || rec.BackendStats["lappi"].Calls != 1 {
		t.Fatalf("run record %+v, %v", rec, err)
	}
}

// requestModel reads the "model" the Anthropic request body names.
func requestModel(t *testing.T, body string) string {
	t.Helper()
	var req struct {
		Model string `json:"model"`
	}
	if err := json.Unmarshal([]byte(body), &req); err != nil {
		t.Fatalf("request body: %v\n%s", err, body)
	}
	return req.Model
}

// shadowLLMBodies runs one posting through the wired runner for cfg (with an
// OpenRouter primary and decide.shadow = "llm") and returns the request bodies
// the LLM shadow was sent.
func shadowLLMBodies(t *testing.T, cfg config.Config) []string {
	t.Helper()
	jev := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(jevAt(nil)))
	}))
	t.Cleanup(jev.Close)
	srvURL, bodies := sseMessages(t, triageReply(nil))
	t.Setenv("ANTHROPIC_BASE_URL", srvURL)
	w := &wired{cfg: cfg, stateDir: t.TempDir(), warn: os.Stderr, backendErrs: newBackendErrors()}
	r, err := w.runner(context.Background(), rewriteDoer{jev})
	if err != nil {
		t.Fatal(err)
	}
	sh := wiredShadow(r)
	if sh == nil {
		t.Fatal("no llm shadow is wired")
	}
	if _, err := sh.Decide(context.Background(), jdtriage.Question(*liveEvent("gh:acme:1").Posting)); err != nil {
		t.Fatal(err)
	}
	return *bodies
}

// The LLM shadow (decide.shadow = "llm") asks llm.triage_model when one is set
// and llm.model otherwise; with none set the request is byte for byte what it
// was before the key existed (the same as naming llm.model explicitly).
func TestTriageFallbackUsesTheTriageModel(t *testing.T) {
	cfg := anthropicConfig(t)
	t.Setenv("OPENROUTER_API_KEY", "test-not-a-real-key")
	cfg.Decide.OpenRouterModel = "liquid/d1-ultra"
	cfg.Decide.Shadow = "llm"
	cfg.Decide.ShadowEvery = 1
	if err := cfg.Validate(); err != nil {
		t.Fatal(err)
	}
	def := shadowLLMBodies(t, cfg)
	if len(def) != 1 || requestModel(t, def[0]) != "claude-opus-5-5" {
		t.Fatalf("default: %v", def)
	}
	cfg.LLM.TriageModel = "claude-opus-5-5"
	if same := shadowLLMBodies(t, cfg); len(same) != 1 || same[0] != def[0] {
		t.Fatalf("naming the model as triage_model changed the request:\n%v\nvs\n%v", same, def)
	}
	cfg.LLM.TriageModel = "claude-haiku-5-5"
	if err := cfg.Validate(); err != nil {
		t.Fatal(err)
	}
	got := shadowLLMBodies(t, cfg)
	if len(got) != 1 || requestModel(t, got[0]) != "claude-haiku-5-5" {
		t.Fatalf("triage_model ignored: %v", got)
	}
}

// The shared provider meters llm.model at the configured rates, as before, and
// the triage_model at Manvi's table; a triage_model changes no price of llm.model.
func TestTriageModelIsPricedFromTheTableAndLLMModelFromConfig(t *testing.T) {
	cfg := anthropicConfig(t)
	cfg.LLM.TriageModel = "claude-haiku-5-5"
	srvURL, _ := sseMessages(t, "ok")
	t.Setenv("ANTHROPIC_BASE_URL", srvURL)
	w := &wired{cfg: cfg, stateDir: t.TempDir(), warn: os.Stderr}
	p, err := w.provider(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	bp := p.(*budget.Provider)
	opus, ok := bp.PriceOf("claude-opus-5-5")
	if !ok || opus.Input != 4000 || opus.Output != 20000 {
		t.Fatalf("llm.model priced at %+v", opus)
	}
	haiku, _ := anthropic.PriceOf("claude-haiku-5-5")
	if got, _ := bp.PriceOf("claude-haiku-5-5"); got != haiku {
		t.Fatalf("triage_model priced at %+v, want Manvi's table %+v", got, haiku)
	}
}

// rewriteDoer sends every request to srv whatever its URL says, standing in for
// OpenRouter (the wiring builds the decide/jev client with its default endpoint).
type rewriteDoer struct{ srv *httptest.Server }

func (d rewriteDoer) Do(ctx context.Context, req *http.Request) (*http.Response, error) {
	u, _ := url.Parse(d.srv.URL)
	r := req.Clone(ctx)
	r.URL.Scheme, r.URL.Host, r.Host = u.Scheme, u.Host, u.Host
	return d.srv.Client().Do(r)
}

// jevAt answers every triage slot with its first option at the probability p
// names (default 0.9).
func jevAt(ps map[string]float64) string {
	answers := map[string]any{}
	for _, s := range jdtriage.Slots {
		p := 0.9
		if v, ok := ps[s.Name]; ok {
			p = v
		}
		answers[s.Name] = map[string]any{"choice": s.Options[0].Value, "confidence": p}
	}
	// Liquid D answers every slot it is asked, and the question also carries the
	// job-category slot the Triager appends (ExtraSlots).
	catP := 0.9
	if v, ok := ps[jobcategory.Slot]; ok {
		catP = v
	}
	answers[jobcategory.Slot] = map[string]any{"choice": jobcategory.OptionValues()[0], "confidence": catP}
	if v, ok := ps[jdtriage.SlotDomainFit]; ok {
		answers[jdtriage.SlotDomainFit] = map[string]any{"choice": jdtriage.DomainFitOptions[0].Value, "confidence": v}
	}
	b, _ := json.Marshal(map[string]any{"answers": answers, "usage": map[string]any{"cost": 0}})
	return string(b)
}

// escalationRig is the real wiring with an OpenRouter primary (a fake Liquid D on
// loopback) and the Claude tier (a fake Anthropic on loopback), escalating
// below 0.5 during Stage 2 post-screening backfill.
type escalationRig struct {
	w *wired
	r *pipeline.Runner
	l interface {
		Get(posting.Key) (ledger.Record, bool)
	}
	jevCalls   *atomic.Int64
	claudeBody *[]string
}

func newEscalationRig(t *testing.T, mut func(*config.Config), jevPs map[string]float64, tier map[string]string) *escalationRig {
	t.Helper()
	cfg := anthropicConfig(t)
	t.Setenv("OPENROUTER_API_KEY", "test-not-a-real-key")
	cfg.Decide.OpenRouterModel = "liquid/d1-ultra"
	cfg.LLM.TriageModel = "claude-haiku-5-5"
	cfg.Decide.Escalate = &config.Escalate{Enabled: true}
	cfg.DropRules = []config.DropRule{{Slot: "role_fit", Values: []string{"mismatch_domain"}, MinOpenRouterProb: 0.9}}
	if mut != nil {
		mut(&cfg)
	}
	if err := cfg.Validate(); err != nil {
		t.Fatal(err)
	}
	var jevCalls atomic.Int64
	jev := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		jevCalls.Add(1)
		_, _ = w.Write([]byte(jevAt(jevPs)))
	}))
	t.Cleanup(jev.Close)
	claudeURL, bodies := sseMessages(t, triageReply(tier))
	t.Setenv("ANTHROPIC_BASE_URL", claudeURL)

	stateDir := t.TempDir()
	l, err := ledger.Open(filepath.Join(stateDir, "ledger"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = l.Close() })
	if err := l.Append(context.Background(), liveEvent("gh:acme:1")); err != nil {
		t.Fatal(err)
	}
	w := &wired{cfg: cfg, stateDir: stateDir, led: l, warn: os.Stderr, backendErrs: newBackendErrors()}
	r, err := w.runner(context.Background(), rewriteDoer{jev})
	if err != nil {
		t.Fatal(err)
	}
	return &escalationRig{w: w, r: r, l: l, jevCalls: &jevCalls, claudeBody: bodies}
}

// The whole path on the real wiring: Stage 1 reads role_fit at p=0.3 and the
// rest at 0.9 with zero Claude calls; Stage 2 post-screening backfill asks the
// Claude tier only for role_fit on llm.triage_model, recording its differing
// answer as the slot's shadow with the "escalate" backend and a disagreement.
// The primary value and its probability are untouched, and the run's meter
// shows both backends.
func TestWiredEscalationEndToEnd(t *testing.T) {
	rig := newEscalationRig(t, nil, map[string]float64{"role_fit": 0.3}, map[string]string{"role_fit": "mismatch_domain"})
	if err := rig.r.Advance(context.Background(), "gh:acme:1"); err != nil {
		t.Fatal(err)
	}
	if n := len(*rig.claudeBody); n != 0 {
		t.Fatalf("Stage 1 sent %d Claude request(s), want 0", n)
	}
	rig.w.runEscalateBackfill(context.Background(), rig.r)

	rec, _ := rig.l.Get("gh:acme:1")
	ann := rec.Annotations
	want := map[string]string{
		"triage.role_fit":                "strong_fit",
		"triage.role_fit.p":              "0.3",
		"triage.role_fit.backend":        "d1-ultra",
		"triage.role_fit.shadow":         "mismatch_domain",
		"triage.role_fit.shadow_reading": "answered",
		"triage.role_fit.shadow_backend": "escalate",
		"triage.role_fit.disagree":       "true",
	}
	for k, v := range want {
		if ann[k] != v {
			t.Errorf("annotation %s = %q, want %q (all: %v)", k, ann[k], v, ann)
		}
	}
	for _, slot := range []string{"sponsorship", "work_mode", "seniority"} {
		for _, suffix := range []string{".shadow", ".shadow_reading", ".shadow_backend", ".disagree"} {
			if v, has := ann["triage."+slot+suffix]; has {
				t.Errorf("%s was not escalated but has triage.%s%s = %q", slot, slot, suffix, v)
			}
		}
	}
	if rec.Status == posting.Dropped {
		t.Fatalf("the Claude tier's mismatch_domain dropped the posting: %+v", rec)
	}

	bodies := *rig.claudeBody
	if len(bodies) != 1 || requestModel(t, bodies[0]) != "claude-haiku-5-5" {
		t.Fatalf("Claude requests: %v", bodies)
	}
	// The question lists one `- "<slot>": [options]` line per slot asked (in the
	// JSON body the quotes are escaped; an option value like mismatch_seniority
	// names a slot without being one).
	listed := func(slot string) bool { return strings.Contains(bodies[0], `- \"`+slot+`\":`) }
	if !listed("role_fit") || listed("sponsorship") || listed("work_mode") || listed("seniority") {
		t.Fatalf("the escalation asked more or other than role_fit:\n%s", bodies[0])
	}
	stats := rig.w.runReport().BackendStats
	if stats["d1-ultra"].Calls != 1 || stats["escalate"].Calls != 1 || stats["escalate"].Readings["answered"] != 1 {
		t.Fatalf("backend_stats %+v", stats)
	}
	if _, has := stats["llm"]; has {
		t.Fatalf("the triage fallback was called though the primary read every slot: %+v", stats)
	}

	// One metered provider: the Claude tier's spend is in the same single daily
	// ledger, priced as Haiku (120 in, 30 out: 27,000 nano-USD, where Opus at the
	// configured rates would be 1,080,000).
	files, _ := filepath.Glob(filepath.Join(rig.w.stateDir, "budget", "llm-*.json"))
	if len(files) != 1 {
		t.Fatalf("budget ledgers %v, want one shared by all LLM spend", files)
	}
	snap, err := budget.Inspect(context.Background(), files[0])
	if err != nil {
		t.Fatal(err)
	}
	if snap.Settled != 1 || snap.SpentNanoUSD <= 0 || snap.SpentNanoUSD > 100_000 {
		t.Fatalf("ledger %+v: want one settled Haiku-priced attempt", snap)
	}
}

// A posting dropped in Stage 1 triggers zero escalation calls during Stage 1
// and is skipped by Stage 2 post-screening backfill even if another slot had
// low confidence; only surviving kept postings are escalated.
func TestWiredEscalationSkipsDroppedPostings(t *testing.T) {
	cfg := anthropicConfig(t)
	t.Setenv("OPENROUTER_API_KEY", "test-not-a-real-key")
	cfg.Decide.OpenRouterModel = "liquid/d1-ultra"
	cfg.LLM.TriageModel = "claude-haiku-5-5"
	cfg.Decide.Escalate = &config.Escalate{Enabled: true}
	cfg.DropRules = []config.DropRule{{Slot: "work_mode", Values: []string{"onsite"}, MinOpenRouterProb: 0.9}}
	if err := cfg.Validate(); err != nil {
		t.Fatal(err)
	}
	jev := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		answers := map[string]any{}
		for _, s := range jdtriage.Slots {
			v, p := s.Options[0].Value, 0.95
			if s.Name == "role_fit" {
				p = 0.3
			}
			if s.Name == "work_mode" && strings.Contains(string(body), "DROP_ME") {
				v, p = "onsite", 0.95
			}
			answers[s.Name] = map[string]any{"choice": v, "confidence": p}
		}
		answers[jobcategory.Slot] = map[string]any{"choice": jobcategory.OptionValues()[0], "confidence": 0.95}
		_ = json.NewEncoder(w).Encode(map[string]any{"answers": answers, "usage": map[string]any{"cost": 0}})
	}))
	t.Cleanup(jev.Close)
	claudeURL, claudeBodies := sseMessages(t, triageReply(map[string]string{"role_fit": "mismatch_domain"}))
	t.Setenv("ANTHROPIC_BASE_URL", claudeURL)

	stateDir := t.TempDir()
	l, err := ledger.Open(filepath.Join(stateDir, "ledger"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = l.Close() })
	keptEv := liveEvent("gh:acme:kept")
	dropEv := liveEvent("gh:acme:drop")
	dropEv.Posting.Description += " DROP_ME."
	for _, ev := range []ledger.Event{keptEv, dropEv} {
		if err := l.Append(context.Background(), ev); err != nil {
			t.Fatal(err)
		}
	}
	w := &wired{cfg: cfg, stateDir: stateDir, led: l, warn: os.Stderr, backendErrs: newBackendErrors()}
	r, err := w.runner(context.Background(), rewriteDoer{jev})
	if err != nil {
		t.Fatal(err)
	}
	for _, k := range []posting.Key{"gh:acme:kept", "gh:acme:drop"} {
		if err := r.Advance(context.Background(), k); err != nil {
			t.Fatal(err)
		}
	}
	if n := len(*claudeBodies); n != 0 {
		t.Fatalf("Stage 1 sent %d Claude request(s), want 0", n)
	}
	dropRec, _ := l.Get("gh:acme:drop")
	if dropRec.Status != posting.Dropped {
		t.Fatalf("gh:acme:drop status = %s, want dropped", dropRec.Status)
	}
	w.runEscalateBackfill(context.Background(), r)
	if n := len(*claudeBodies); n != 1 {
		t.Fatalf("Stage 2 backfill sent %d Claude request(s), want 1 (kept posting only)", n)
	}
	keptRec, _ := l.Get("gh:acme:kept")
	if keptRec.Annotations["triage.role_fit.shadow_backend"] != "escalate" {
		t.Fatalf("kept posting not escalated: %v", keptRec.Annotations)
	}
	dropRec, _ = l.Get("gh:acme:drop")
	if v, has := dropRec.Annotations["triage.role_fit.shadow_backend"]; has {
		t.Fatalf("dropped posting was escalated: %q", v)
	}
}

// Past the llm daily cap the Stage 2 escalation is refused by the same ledger
// every other LLM call is metered on: no request is sent, backfill counts the
// slot as unavailable without recording an annotation (so a later run retries),
// the error is in the meter, and the primary answer and posting status are
// untouched.
func TestWiredEscalationStopsAtTheLLMDailyCap(t *testing.T) {
	rig := newEscalationRig(t, func(c *config.Config) { c.Decide.DailyUSD.LLM = 0.0000001 }, map[string]float64{"role_fit": 0.3}, nil)
	if err := rig.r.Advance(context.Background(), "gh:acme:1"); err != nil {
		t.Fatalf("advance failed: %v", err)
	}
	if n := len(*rig.claudeBody); n != 0 {
		t.Fatalf("Stage 1 sent %d request(s)", n)
	}
	bf := rig.w.runEscalateBackfill(context.Background(), rig.r)
	if n := len(*rig.claudeBody); n != 0 {
		t.Fatalf("%d request(s) sent past the cap", n)
	}
	rec, _ := rig.l.Get("gh:acme:1")
	ann := rec.Annotations
	if ann["triage.role_fit"] != "strong_fit" || ann["triage.role_fit.p"] != "0.3" {
		t.Fatalf("primary annotations changed: %v", ann)
	}
	if _, has := ann["triage.role_fit.shadow_reading"]; has {
		t.Fatalf("outage recorded a shadow annotation (blocking retry): %v", ann)
	}
	if _, has := ann["triage.role_fit.disagree"]; has {
		t.Fatalf("an outage is not a disagreement: %v", ann)
	}
	if bf == nil || bf.Unavailable != 1 || bf.Recorded != 0 {
		t.Fatalf("backfill report %+v", bf)
	}
	rep := rig.w.runReport()
	if st := rep.BackendStats["escalate"]; st.Calls != 1 || st.Errors != 1 {
		t.Fatalf("escalate stats %+v", st)
	}
	if rep.BackendErrors == nil || rep.BackendErrors.Causes[0].Backend != "escalate" {
		t.Fatalf("backend errors %+v", rep.BackendErrors)
	}
}

// Only the triage slots escalate: `vani eval` measures those and no other, so
// a low-confidence job category stays the primary's reading, asks Claude
// nothing and spends none of max_per_run.
func TestWiredEscalationLeavesTheCategorySlotAlone(t *testing.T) {
	rig := newEscalationRig(t, nil, map[string]float64{jobcategory.Slot: 0.3}, nil)
	if err := rig.r.Advance(context.Background(), "gh:acme:1"); err != nil {
		t.Fatal(err)
	}
	rig.w.runEscalateBackfill(context.Background(), rig.r)
	if n := len(*rig.claudeBody); n != 0 {
		t.Fatalf("%d Claude request(s) for a low-confidence category", n)
	}
	rec, _ := rig.l.Get("gh:acme:1")
	for k := range rec.Annotations {
		if strings.Contains(k, "shadow") || strings.HasSuffix(k, ".disagree") {
			t.Errorf("unexpected %s", k)
		}
	}
	if got := rec.Annotations[ledger.AnnTriagePrefix+jobcategory.Slot]; got != jobcategory.OptionValues()[0] {
		t.Fatalf("category reading %q, want the primary's %q", got, jobcategory.OptionValues()[0])
	}
}

// With escalation off the same run asks Claude nothing and writes no shadow.
func TestWiredRunWithoutEscalationAsksClaudeNothing(t *testing.T) {
	rig := newEscalationRig(t, func(c *config.Config) { c.Decide.Escalate = nil }, map[string]float64{"role_fit": 0.3}, nil)
	if err := rig.r.Advance(context.Background(), "gh:acme:1"); err != nil {
		t.Fatal(err)
	}
	rig.w.runEscalateBackfill(context.Background(), rig.r)
	rec, _ := rig.l.Get("gh:acme:1")
	for k := range rec.Annotations {
		if strings.Contains(k, "shadow") {
			t.Errorf("unexpected %s", k)
		}
	}
	if n := len(*rig.claudeBody); n != 0 {
		t.Fatalf("%d Claude request(s)", n)
	}
}

// When decide.domain_fit is enabled, a low-confidence domain_fit reading
// escalates to Claude during Stage 2 backfill while a low-confidence category
// slot still does not.
func TestWiredEscalationDomainFitAndCategory(t *testing.T) {
	rig := newEscalationRig(
		t,
		func(c *config.Config) { c.Decide.DomainFit = true },
		map[string]float64{
			jdtriage.SlotDomainFit: 0.3,
			jobcategory.Slot:       0.2,
		},
		map[string]string{jdtriage.SlotDomainFit: "mismatch_domain"},
	)
	if err := rig.r.Advance(context.Background(), "gh:acme:1"); err != nil {
		t.Fatal(err)
	}
	if n := len(*rig.claudeBody); n != 0 {
		t.Fatalf("Stage 1 sent %d Claude request(s), want 0", n)
	}
	rig.w.runEscalateBackfill(context.Background(), rig.r)
	rec, _ := rig.l.Get("gh:acme:1")
	ann := rec.Annotations
	want := map[string]string{
		"triage.domain_fit":                "strong_fit",
		"triage.domain_fit.p":              "0.3",
		"triage.domain_fit.backend":        "d1-ultra",
		"triage.domain_fit.shadow":         "mismatch_domain",
		"triage.domain_fit.shadow_reading": "answered",
		"triage.domain_fit.shadow_backend": "escalate",
		"triage.domain_fit.disagree":       "true",
	}
	for k, v := range want {
		if ann[k] != v {
			t.Errorf("annotation %s = %q, want %q (all: %v)", k, ann[k], v, ann)
		}
	}
	for _, suffix := range []string{".shadow", ".shadow_reading", ".shadow_backend", ".disagree"} {
		if v, has := ann["triage."+jobcategory.Slot+suffix]; has {
			t.Errorf("category must not escalate, got %s = %q", "triage."+jobcategory.Slot+suffix, v)
		}
	}
	bodies := *rig.claudeBody
	if len(bodies) != 1 {
		t.Fatalf("%d Claude requests, want 1", len(bodies))
	}
	listed := func(slot string) bool { return strings.Contains(bodies[0], `- \"`+slot+`\":`) }
	if !listed(jdtriage.SlotDomainFit) || listed(jobcategory.Slot) || listed("role_fit") {
		t.Fatalf("escalation asked unexpected slots:\n%s", bodies[0])
	}
}

// After an escalation outage or max_per_run cap on posting 1, posting 2 (an
// identical posting) reuses the primary reading from ReadCache (zero extra
// primary calls) and still invokes the escalation tier independently.
func TestWiredEscalationRunsOnReadCacheHitAfterOutageOrCap(t *testing.T) {
	t.Run("after escalation failure in same run", func(t *testing.T) {
		cfg := anthropicConfig(t)
		t.Setenv("OPENROUTER_API_KEY", "test-not-a-real-key")
		cfg.Decide.OpenRouterModel = "liquid/d1-ultra"
		cfg.LLM.TriageModel = "claude-haiku-5-5"
		cfg.Decide.Escalate = &config.Escalate{Enabled: true}
		cfg.DropRules = []config.DropRule{{Slot: "role_fit", Values: []string{"mismatch_domain"}, MinOpenRouterProb: 0.9}}
		if err := cfg.Validate(); err != nil {
			t.Fatal(err)
		}
		var jevCalls atomic.Int64
		jev := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			jevCalls.Add(1)
			_, _ = w.Write([]byte(jevAt(map[string]float64{"role_fit": 0.3})))
		}))
		t.Cleanup(jev.Close)

		// First Claude call fails with a non-retryable 400 so posting 1 records
		// an Unavailable shadow; second succeeds with mismatch_domain.
		var claudeCalls atomic.Int64
		okURL, _ := sseMessages(t, triageReply(map[string]string{"role_fit": "mismatch_domain"}))
		client := &http.Client{}
		claudeSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if claudeCalls.Add(1) == 1 {
				http.Error(w, "temporary outage", http.StatusBadRequest)
				return
			}
			req, err := http.NewRequestWithContext(r.Context(), r.Method, okURL+r.URL.RequestURI(), r.Body)
			if err != nil {
				http.Error(w, err.Error(), http.StatusInternalServerError)
				return
			}
			req.Header = r.Header.Clone()
			resp, err := client.Do(req)
			if err != nil {
				http.Error(w, err.Error(), http.StatusBadGateway)
				return
			}
			defer resp.Body.Close()
			for k, vs := range resp.Header {
				for _, v := range vs {
					w.Header().Add(k, v)
				}
			}
			w.WriteHeader(resp.StatusCode)
			var buf [4096]byte
			for {
				n, rerr := resp.Body.Read(buf[:])
				if n > 0 {
					_, _ = w.Write(buf[:n])
				}
				if rerr != nil {
					break
				}
			}
		}))
		t.Cleanup(claudeSrv.Close)
		t.Setenv("ANTHROPIC_BASE_URL", claudeSrv.URL)

		l := bfLedger(t)
		w := &wired{cfg: cfg, stateDir: t.TempDir(), led: l, warn: os.Stderr, backendErrs: newBackendErrors()}
		r, err := w.runner(context.Background(), rewriteDoer{jev})
		if err != nil {
			t.Fatal(err)
		}
		for _, k := range []posting.Key{"gh:acme:1", "gh:acme:2"} {
			if err := l.Append(context.Background(), liveEvent(k)); err != nil {
				t.Fatal(err)
			}
		}

		if err := r.Advance(context.Background(), "gh:acme:1"); err != nil {
			t.Fatal(err)
		}
		if err := r.Advance(context.Background(), "gh:acme:2"); err != nil {
			t.Fatal(err)
		}

		if got := jevCalls.Load(); got != 1 {
			t.Fatalf("primary OpenRouter called %d times, want 1 (posting 2 must hit ReadCache)", got)
		}
		if got := claudeCalls.Load(); got != 0 {
			t.Fatalf("Stage 1 sent %d Claude request(s), want 0", got)
		}
		// The first request fails, so the first pass leaves a posting pending;
		// the next pass asks about it again.
		w.escalateBackfill(context.Background(), r)
		w.escalateBackfill(context.Background(), r)
		if got := claudeCalls.Load(); got < 2 {
			t.Fatalf("escalation Claude called %d times, want >= 2 (posting 2 must still invoke escalation)", got)
		}
		rec2, _ := l.Get("gh:acme:2")
		if rec2.Status == posting.Dropped {
			t.Fatalf("Rule 7 violated: escalation shadow dropped posting 2: %+v", rec2)
		}
		if rec2.Annotations[pipeline.AnnTriageInheritedFrom] != "gh:acme:1" {
			t.Fatalf("posting 2 did not inherit from gh:acme:1: %v", rec2.Annotations)
		}
		if rec2.Annotations["triage.role_fit.shadow"] != "mismatch_domain" ||
			rec2.Annotations["triage.role_fit.shadow_reading"] != "answered" ||
			rec2.Annotations["triage.role_fit.shadow_backend"] != "escalate" {
			t.Fatalf("posting 2 missing escalation shadow: %v", rec2.Annotations)
		}
	})

	t.Run("after max_per_run cap on prior run", func(t *testing.T) {
		// Run 1: max_per_run=1 is spent by gh:acme:0, so gh:acme:1 gets primary only (no shadow).
		// Run 2 (fresh runner & ReadCache seeded from ledger): gh:acme:2 hits ReadCache for
		// primary reading and still invokes escalation.
		cfg := anthropicConfig(t)
		t.Setenv("OPENROUTER_API_KEY", "test-not-a-real-key")
		cfg.Decide.OpenRouterModel = "liquid/d1-ultra"
		cfg.LLM.TriageModel = "claude-haiku-5-5"
		maxOne := 1
		cfg.Decide.Escalate = &config.Escalate{Enabled: true, MaxPerRun: &maxOne}
		if err := cfg.Validate(); err != nil {
			t.Fatal(err)
		}
		var jevCalls atomic.Int64
		jev := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			jevCalls.Add(1)
			_, _ = w.Write([]byte(jevAt(map[string]float64{"role_fit": 0.3})))
		}))
		t.Cleanup(jev.Close)
		claudeURL, bodies := sseMessages(t, triageReply(map[string]string{"role_fit": "mismatch_domain"}))
		t.Setenv("ANTHROPIC_BASE_URL", claudeURL)

		l := bfLedger(t)
		ev0 := liveEvent("gh:acme:0")
		ev0.Posting.Title = "Different Role"
		for _, ev := range []ledger.Event{ev0, liveEvent("gh:acme:1"), liveEvent("gh:acme:2")} {
			if err := l.Append(context.Background(), ev); err != nil {
				t.Fatal(err)
			}
		}

		// Run 1: one posting spends the single escalation slot; the other hits the cap.
		w1 := &wired{cfg: cfg, stateDir: t.TempDir(), led: l, warn: os.Stderr, backendErrs: newBackendErrors()}
		r1, err := w1.runner(context.Background(), rewriteDoer{jev})
		if err != nil {
			t.Fatal(err)
		}
		if err := r1.Advance(context.Background(), "gh:acme:0"); err != nil {
			t.Fatal(err)
		}
		if err := r1.Advance(context.Background(), "gh:acme:1"); err != nil {
			t.Fatal(err)
		}
		escalated := func() int {
			n := 0
			for _, rec := range l.All() {
				if rec.Annotations["triage.role_fit.shadow"] == "mismatch_domain" {
					n++
				}
			}
			return n
		}
		w1.escalateBackfill(context.Background(), r1)
		if len(*bodies) != 1 || escalated() != 1 {
			t.Fatalf("run 1: %d Claude calls and %d escalated posting(s), want 1 and 1 (max_per_run)", len(*bodies), escalated())
		}

		// Run 2: fresh runner seeds ReadCache from ledger; gh:acme:2 reuses primary and escalates.
		cfg.Decide.Escalate = &config.Escalate{Enabled: true}
		w2 := &wired{cfg: cfg, stateDir: t.TempDir(), led: l, warn: os.Stderr, backendErrs: newBackendErrors()}
		r2, err := w2.runner(context.Background(), rewriteDoer{jev})
		if err != nil {
			t.Fatal(err)
		}
		if err := r2.Advance(context.Background(), "gh:acme:2"); err != nil {
			t.Fatal(err)
		}
		if got := jevCalls.Load(); got != 2 {
			t.Fatalf("primary OpenRouter called %d times, want 2 (gh:acme:2 must hit ReadCache)", got)
		}
		w2.escalateBackfill(context.Background(), r2)
		if len(*bodies) < 2 || escalated() != 3 {
			t.Fatalf("run 2: %d total Claude calls and %d escalated posting(s), want >= 2 and all 3", len(*bodies), escalated())
		}
		rec2, _ := l.Get("gh:acme:2")
		if rec2.Annotations[pipeline.AnnTriageInheritedFrom] != "gh:acme:1" {
			t.Fatalf("gh:acme:2 did not inherit from gh:acme:1: %v", rec2.Annotations)
		}
		if rec2.Annotations["triage.role_fit.shadow"] != "mismatch_domain" {
			t.Fatalf("gh:acme:2 missing escalation shadow: %v", rec2.Annotations)
		}
	})
}
