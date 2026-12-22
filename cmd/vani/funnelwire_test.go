package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/bharathvbcr/Vani/internal/config"
	"github.com/bharathvbcr/Vani/internal/ledger"
	"github.com/bharathvbcr/Vani/internal/pipeline"
	"github.com/bharathvbcr/Vani/internal/posting"
	"github.com/bharathvbcr/Vani/internal/sources"
	"github.com/bharathvbcr/decide"
)

func TestTriageModelIDTracksWhatAReadingDependsOn(t *testing.T) {
	base := config.Default()
	base.TargetSummary = "ML systems"
	id := triageModelID(base)
	if id != triageModelID(base) {
		t.Fatal("model id is not stable")
	}
	ggufPath := t.TempDir() + "/model.gguf"
	if err := os.WriteFile(ggufPath, []byte("gguf-v1-weights"), 0o600); err != nil {
		t.Fatal(err)
	}
	changes := map[string]func(c *config.Config){
		"openrouter model": func(c *config.Config) { c.Decide.OpenRouterModel = "other/model" },
		"llm model":        func(c *config.Config) { c.LLM.Model = "other" },
		"llm triage model": func(c *config.Config) { c.LLM.TriageModel = "haiku-triage" },
		"llm provider":     func(c *config.Config) { c.LLM.Provider = "anthropic" },
		"target summary":   func(c *config.Config) { c.TargetSummary = "data engineering" },
		"lappi shadow":     func(c *config.Config) { c.Decide.Lappi = &config.Lappi{} },
		"lappi primary":    func(c *config.Config) { c.Decide.Lappi = &config.Lappi{Primary: true} },
		"local gguf server": func(c *config.Config) {
			c.Decide.Local = &config.Local{Model: "d3", Server: &config.LocalServer{ModelPath: ggufPath}}
		},
	}
	seen := map[string]string{id: "base"}
	for name, mut := range changes {
		c := base
		mut(&c)
		got := triageModelID(c)
		if prev, dup := seen[got]; dup {
			t.Errorf("%s gives the same model id as %s: %s", name, prev, got)
		}
		seen[got] = name
	}
	// Updating the GGUF checkpoint bytes at the same model_path must change triageModelID.
	cLocal := base
	cLocal.Decide.Local = &config.Local{Model: "d3", Server: &config.LocalServer{ModelPath: ggufPath}}
	idV1 := triageModelID(cLocal)
	if err := os.WriteFile(ggufPath, []byte("gguf-v2-retrained-weights"), 0o600); err != nil {
		t.Fatal(err)
	}
	idV2 := triageModelID(cLocal)
	if idV1 == idV2 {
		t.Fatalf("modifying local GGUF checkpoint did not change triageModelID: %s", idV1)
	}
}

func TestTriageModelIDUsesEffectiveTriageModel(t *testing.T) {
	base := config.Default()
	base.TargetSummary = "ML systems"
	base.LLM.Provider = "anthropic"
	base.LLM.Model = "claude-opus-5-5"
	base.LLM.TriageModel = "claude-haiku-5-5"

	idBase := triageModelID(base)

	// Changing llm.triage_model must change triageModelID.
	changedTriage := base
	changedTriage.LLM.TriageModel = "claude-sonnet-5-5"
	if got := triageModelID(changedTriage); got == idBase {
		t.Fatalf("triageModelID did not change when llm.triage_model changed: %s", got)
	}

	// Changing only llm.model with a fixed llm.triage_model must NOT change triageModelID.
	changedMain := base
	changedMain.LLM.Model = "claude-sonnet-5-5"
	if got := triageModelID(changedMain); got != idBase {
		t.Fatalf("triageModelID changed when only llm.model changed with fixed llm.triage_model: got %s, want %s", got, idBase)
	}
}

func TestNotesSpendIsSeparateFromTriageSpend(t *testing.T) {
	dir := t.TempDir()
	cfg := config.Default()
	cfg.Decide.DailyUSD.OpenRouter = 0.25
	triage, err := decide.NewDailyCap(dir+"/budget/"+openRouterBudgetFile, 0.25)
	if err != nil {
		t.Fatal(err)
	}
	notes, err := notesSpend(dir, cfg, triage)
	if err != nil || notes == nil {
		t.Fatalf("notes cap: %v %v", notes, err)
	}
	ctx := context.Background()
	if err := notes.Charge(ctx, openRouterSpendKey, cfg.Funnel.NotesCapUSD()); err != nil {
		t.Fatal(err)
	}
	if err := notes.Allow(ctx, openRouterSpendKey); !errors.Is(err, decide.ErrBudget) {
		t.Fatalf("notes cap not spent: %v", err)
	}
	if err := triage.Allow(ctx, openRouterSpendKey); err != nil {
		t.Fatalf("spending the notes cap starved triage: %v", err)
	}
	if none, err := notesSpend(dir, cfg, nil); none != nil || err != nil {
		t.Fatalf("no OpenRouter, got %v %v", none, err)
	}
	// An unreadable cap fails closed rather than leaving notes unmetered.
	bad := dir + "/bad"
	if err := os.MkdirAll(bad+"/budget", 0o700); err != nil || os.WriteFile(bad+"/budget/"+notesBudgetFile, []byte("not json"), 0o600) != nil {
		t.Fatal(err)
	}
	if _, err := notesSpend(bad, cfg, triage); err == nil {
		t.Fatal("a corrupt notes budget was accepted")
	}
}

func TestBuildFunnel(t *testing.T) {
	cfg := config.Default()
	f := buildFunnel(cfg, true, nil, nil)
	if f.FailOpen == nil || f.Cache == nil || f.ModelID == "" || !f.ScoreFirst || f.Notes == nil || f.MinDescriptionRunes != config.DefaultMinDescriptionRunes {
		t.Fatalf("defaults: %+v", f)
	}
	if f.Notes.MinRelevance != config.DefaultNotesMinRelevance || f.Notes.Spend != nil {
		t.Fatalf("notes gate: %+v", f.Notes)
	}
	if off := buildFunnel(cfg, false, nil, nil); off.Notes == nil || off.ScoreFirst {
		t.Fatal("with scoring off the gate stays on (role_fit gives relevance) and nothing is scored first")
	}
	cfg.Funnel.ScoreAfterTriage = true
	if buildFunnel(cfg, true, nil, nil).ScoreFirst {
		t.Fatal("score_after_triage ignored")
	}
	if f.EscalateEnabled || f.EscalateBelowP != 0 || f.EscalateModel != "" {
		t.Fatalf("escalation disabled should leave policy zeroed: %+v", f)
	}
	below := 0.65
	cfg.LLM.Provider = "anthropic"
	cfg.LLM.Model = "claude-opus-5-5"
	cfg.LLM.TriageModel = "claude-haiku-5-5"
	cfg.Decide.Escalate = &config.Escalate{Enabled: true, BelowP: &below}
	escFunnel := buildFunnel(cfg, true, nil, nil)
	if !escFunnel.EscalateEnabled || escFunnel.EscalateBelowP != 0.65 || escFunnel.EscalateModel != "claude-haiku-5-5" {
		t.Fatalf("escalation policy not carried in buildFunnel: %+v", escFunnel)
	}
}

func TestFillFunnelReport(t *testing.T) {
	var warns []string
	warnf := func(f string, a ...any) { warns = append(warns, fmt.Sprintf(f, a...)) }
	r := &pipeline.Runner{Funnel: buildFunnel(config.Default(), true, nil, nil)}
	var rep advanceReport
	fillFunnelReport(&rep, r, warnf)
	if rep.FailOpen.Total() != 0 || len(warns) != 0 {
		t.Fatalf("a clean run reported fail-open: %+v %v", rep, warns)
	}
	r.FailOpen.Note(pipeline.CauseEmptyDescription)
	r.FailOpen.Note(pipeline.CauseLocationUnreadable)
	fillFunnelReport(&rep, r, warnf)
	if rep.FailOpen.EmptyDescription != 1 || rep.FailOpen.LocationUnreadable != 1 || len(warns) != 1 {
		t.Fatalf("%+v %v", rep, warns)
	}
	raw, err := json.Marshal(rep)
	if err != nil || !strings.Contains(string(raw), `"fail_open":{"empty_description":1,"location_unreadable":1}`) {
		t.Fatalf("not in the run record: %s %v", raw, err)
	}
	var plain advanceReport
	if raw, _ := json.Marshal(plain); strings.Contains(string(raw), "fail_open") || strings.Contains(string(raw), "notes") {
		t.Fatalf("an empty tally is written into the record: %s", raw)
	}
}

func TestOrderAdvanceSendsDeferredNotesLast(t *testing.T) {
	mk := func(id string, st posting.Status, deferred bool) ledger.Record {
		r := ledger.Record{Key: posting.Key("gh:acme:" + id), Status: st, Annotations: map[string]string{}}
		if deferred {
			r.Annotations[pipeline.AnnNotesDeferred] = pipeline.DeferBudget
		}
		return r
	}
	todo := []ledger.Record{mk("1", posting.Scored, true), mk("2", posting.Live, false), mk("3", posting.Scored, true), mk("4", posting.Scored, false)}
	orderAdvance(todo, todo, nil)
	var got []string
	for _, r := range todo {
		got = append(got, string(r.Key))
	}
	// Deferred notes cost no call but still use a slot; they wait behind work that can advance.
	if want := "gh:acme:2,gh:acme:4,gh:acme:1,gh:acme:3"; strings.Join(got, ",") != want {
		t.Fatalf("order %v, want %s", got, want)
	}
}

func TestTriageModelIDLappiModelVersion(t *testing.T) {
	base := config.Default()
	base.TargetSummary = "ML systems"

	// Empty ModelVersion must stay byte-identical to legacy token format.
	for _, tc := range []struct {
		name      string
		lappi     *config.Lappi
		wantToken string
	}{
		{"shadow", &config.Lappi{}, ";lappi=shadow;"},
		{"primary", &config.Lappi{Primary: true}, ";lappi=primary;"},
		{"primary_slots", &config.Lappi{PrimarySlots: []string{"role_fit"}}, ";lappi=slots:role_fit;"},
	} {
		cEmpty := base
		cEmpty.Decide.Lappi = tc.lappi
		idEmpty := triageModelID(cEmpty)
		if !strings.Contains(idEmpty, tc.wantToken) {
			t.Errorf("%s empty model_version: got %q, want %q", tc.name, idEmpty, tc.wantToken)
		}

		cV1 := base
		l1 := *tc.lappi
		l1.ModelVersion = "v1"
		cV1.Decide.Lappi = &l1
		idV1 := triageModelID(cV1)

		cV2 := base
		l2 := *tc.lappi
		l2.ModelVersion = "v2"
		cV2.Decide.Lappi = &l2
		idV2 := triageModelID(cV2)

		if idV1 == idEmpty || idV2 == idEmpty || idV1 == idV2 {
			t.Errorf("%s model_version did not isolate ids: empty=%q v1=%q v2=%q", tc.name, idEmpty, idV1, idV2)
		}
		wantV1 := strings.TrimSuffix(tc.wantToken, ";") + "@v1;"
		if !strings.Contains(idV1, wantV1) {
			t.Errorf("%s v1 token: got %q, want %q", tc.name, idV1, wantV1)
		}
	}
}

func TestTriageModelIDTracksEffectiveTriageModelAndEscalation(t *testing.T) {
	base := config.Default()
	base.TargetSummary = "ML systems"
	base.LLM.Provider = "anthropic"
	base.LLM.Model = "claude-opus-5-5"
	base.LLM.TriageModel = ""

	idBase := triageModelID(base)
	if strings.Contains(idBase, ";escalate=") {
		t.Fatalf("escalation off should not add escalate suffix: %q", idBase)
	}

	// Escalate struct present with Enabled=false must stay byte-identical to nil.
	escOff := base
	escOff.Decide.Escalate = &config.Escalate{Enabled: false}
	if got := triageModelID(escOff); got != idBase {
		t.Fatalf("escalate.enabled=false changed id: got %q, want %q", got, idBase)
	}

	// Setting llm.triage_model changes the id.
	pinned := base
	pinned.LLM.TriageModel = "claude-haiku-5-5"
	idPinned := triageModelID(pinned)
	if idPinned == idBase {
		t.Fatalf("setting llm.triage_model did not change id: %q", idPinned)
	}
	if !strings.Contains(idPinned, ";llm=anthropic/claude-haiku-5-5;") {
		t.Fatalf("id %q does not use EffectiveTriageModel", idPinned)
	}

	// Changing llm.model while llm.triage_model is pinned keeps the id unchanged.
	modelMoved := pinned
	modelMoved.LLM.Model = "claude-sonnet-5-5"
	if got := triageModelID(modelMoved); got != idPinned {
		t.Fatalf("changing llm.model under pinned triage_model changed id: got %q, want %q", got, idPinned)
	}

	// Changing llm.triage_model to a different model changes the id.
	otherTriage := pinned
	otherTriage.LLM.TriageModel = "claude-sonnet-5-5"
	if got := triageModelID(otherTriage); got == idPinned {
		t.Fatalf("changing llm.triage_model did not change id: %q", got)
	}

	// Enabling decide.escalate, tuning below_p, or changing max_per_run must
	// keep triageModelID unchanged so primary ReadCache entries stay reusable.
	escDefault := pinned
	escDefault.Decide.Escalate = &config.Escalate{Enabled: true}
	if got := triageModelID(escDefault); got != idPinned {
		t.Fatalf("enabling decide.escalate changed primary triageModelID: got %q, want %q", got, idPinned)
	}

	defP := config.DefaultEscalateBelowP
	maxRun := 42
	escExplicitDef := pinned
	escExplicitDef.Decide.Escalate = &config.Escalate{Enabled: true, BelowP: &defP, MaxPerRun: &maxRun}
	if got := triageModelID(escExplicitDef); got != idPinned {
		t.Fatalf("explicit below_p / max_per_run changed primary triageModelID: got %q, want %q", got, idPinned)
	}

	higherP := 0.75
	escHigher := pinned
	escHigher.Decide.Escalate = &config.Escalate{Enabled: true, BelowP: &higherP}
	if got := triageModelID(escHigher); got != idPinned {
		t.Fatalf("changing decide.escalate.below_p changed primary triageModelID: got %q, want %q", got, idPinned)
	}
}

func TestRetriagePolicyDropsTracksEffectiveTriageModel(t *testing.T) {
	ctx := context.Background()
	l, err := ledger.Open(filepath.Join(t.TempDir(), "ledger"))
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()

	board := sources.Board{ATS: posting.Greenhouse, Token: "acme"}
	baseCfg := config.Default()
	baseCfg.TargetSummary = "ML systems"
	baseCfg.LLM.Provider = "anthropic"
	baseCfg.LLM.Model = "claude-opus-5-5"
	baseCfg.LLM.TriageModel = "claude-haiku-5-5"
	baseCfg.Watchlist = []sources.Board{board}

	t0 := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	k, err := posting.GreenhouseKey("acme", "1")
	if err != nil {
		t.Fatal(err)
	}
	p := posting.Posting{
		Key:         k,
		ATS:         posting.Greenhouse,
		Company:     "Acme",
		Title:       "Software Engineer",
		Location:    "Remote",
		Description: "Build distributed ML inference systems in Go and Python.",
	}
	if _, err := pipeline.Reconcile(ctx, l, board, []posting.Posting{p}, t0); err != nil {
		t.Fatal(err)
	}
	dropAnn := map[string]string{
		ledger.AnnTriagePrefix + "backend":                                   baseCfg.Decide.OpenRouterModel,
		ledger.AnnTriagePrefix + "seniority":                                 "staff_plus",
		ledger.AnnTriagePrefix + "seniority" + ledger.AnnTriageSuffixReading: string(decide.Answered),
		ledger.AnnTriagePrefix + "seniority" + ledger.AnnTriageSuffixBackend: baseCfg.Decide.OpenRouterModel,
		ledger.AnnTriagePrefix + "seniority" + ledger.AnnTriageSuffixP:       "0.95",
		ledger.AnnTriagePrefix + "role_fit":                                  "strong_fit",
		ledger.AnnTriagePrefix + "role_fit" + ledger.AnnTriageSuffixReading:  string(decide.Answered),
		ledger.AnnTriagePrefix + "role_fit" + ledger.AnnTriageSuffixBackend:  baseCfg.Decide.OpenRouterModel,
		ledger.AnnTriagePrefix + "role_fit" + ledger.AnnTriageSuffixP:        "0.95",
		pipeline.AnnTriageModel:                                              triageModelID(baseCfg),
	}
	if err := l.Append(ctx, ledger.Event{
		V:           ledger.SchemaVersion,
		At:          t0.Add(time.Minute),
		Key:         p.Key,
		Status:      posting.Dropped,
		Reason:      "seniority=staff_plus",
		Annotations: dropAnn,
	}); err != nil {
		t.Fatal(err)
	}

	// Relaxed policy that no longer drops staff_plus.
	relaxed := pipeline.DropPolicy{
		OpenRouter: baseCfg.Decide.OpenRouterModel,
		Rules: []pipeline.DropRule{
			{Slot: "seniority", Values: []string{"manager"}, MinOpenRouterProb: 0.9},
			{Slot: "role_fit", Values: []string{"mismatch_domain"}, MinOpenRouterProb: 0.9},
		},
	}

	// Changing llm.triage_model must mark the older drop unjudged (not reopened on stored reading).
	changedTriage := baseCfg
	changedTriage.LLM.TriageModel = "claude-sonnet-5-5"
	got, err := pipeline.RetriagePolicyDrops(ctx, l, t0.Add(time.Hour), relaxed, reopenScope(changedTriage, "", nil), true)
	if err != nil {
		t.Fatal(err)
	}
	if got.Unjudged != 1 || len(got.Model) != 0 {
		t.Fatalf("changed llm.triage_model: got %+v, want Unjudged=1 Model=0", got)
	}

	// Changing llm.model while llm.triage_model stays pinned must keep the drop judged.
	changedMain := baseCfg
	changedMain.LLM.Model = "claude-sonnet-5-5"
	got, err = pipeline.RetriagePolicyDrops(ctx, l, t0.Add(time.Hour), relaxed, reopenScope(changedMain, "", nil), true)
	if err != nil {
		t.Fatal(err)
	}
	if got.Unjudged != 0 || !slices.Equal(got.Model, []posting.Key{p.Key}) {
		t.Fatalf("changed llm.model with pinned triage_model: got %+v, want Unjudged=0 Model=[%s]", got, p.Key)
	}

	// Toggling decide.escalate or tuning below_p must keep the drop judged (Rule 7).
	below := 0.75
	changedEsc := baseCfg
	changedEsc.Decide.Escalate = &config.Escalate{Enabled: true, BelowP: &below}
	got, err = pipeline.RetriagePolicyDrops(ctx, l, t0.Add(time.Hour), relaxed, reopenScope(changedEsc, "", nil), true)
	if err != nil {
		t.Fatal(err)
	}
	if got.Unjudged != 0 || !slices.Equal(got.Model, []posting.Key{p.Key}) {
		t.Fatalf("changed decide.escalate: got %+v, want Unjudged=0 Model=[%s]", got, p.Key)
	}
}
