package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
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
	"github.com/bharathvbcr/decide"
)

func TestTriageModelIDTracksWhatAReadingDependsOn(t *testing.T) {
	base := config.Default()
	base.TargetSummary = "ML systems"
	id := triageModelID(base)
	if id != triageModelID(base) {
		t.Fatal("model id is not stable")
	}
	changes := map[string]func(c *config.Config){
		"openrouter model": func(c *config.Config) { c.Decide.OpenRouterModel = "other/model" },
		"llm model":        func(c *config.Config) { c.LLM.Model = "other" },
		"llm provider":     func(c *config.Config) { c.LLM.Provider = "anthropic" },
		"target summary":   func(c *config.Config) { c.TargetSummary = "data engineering" },
		"lappi shadow":     func(c *config.Config) { c.Decide.Lappi = &config.Lappi{} },
		"lappi primary":    func(c *config.Config) { c.Decide.Lappi = &config.Lappi{Primary: true} },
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

func TestOrderAdvanceBudgetAwareDeferral(t *testing.T) {
	base := time.Date(2026, 11, 12, 9, 0, 0, 0, time.UTC)
	mk := func(id, title string, st posting.Status, posted time.Time, deferReason string) ledger.Record {
		r := ledger.Record{
			Key:       posting.Key("gh:acme:" + id),
			Status:    st,
			FirstSeen: posted.Add(time.Minute),
			Posting:   posting.Posting{Key: posting.Key("gh:acme:" + id), Title: title, PostedAt: posted},
		}
		if deferReason != "" {
			r.Annotations = map[string]string{pipeline.AnnNotesDeferred: deferReason}
		}
		return r
	}
	rank := func(p posting.Posting) int {
		if strings.Contains(p.Title, "Staff") {
			return 2
		}
		if strings.Contains(p.Title, "Senior") {
			return 1
		}
		return 0
	}
	recs := []ledger.Record{
		mk("unknown", "Staff ML Engineer", posting.Scored, base.Add(-1*time.Hour), pipeline.DeferUnknownRelevance),
		mk("budget-top", "Staff Systems Engineer", posting.Scored, base.Add(-2*time.Hour), pipeline.DeferBudget),
		mk("live-mid", "Senior Engineer", posting.Live, base.Add(-1*time.Hour), ""),
		mk("budget-low", "Software Engineer", posting.Scored, base.Add(-3*time.Hour), pipeline.DeferBudget),
		mk("scored-ok", "Senior Platform Engineer", posting.Scored, base.Add(-30*time.Minute), ""),
	}

	// With notes budget available: DeferBudget stays in normal rank & freshness order
	// (budget-top ahead of scored-ok/live-mid, budget-low behind them), while
	// DeferUnknownRelevance still sorts last.
	avail := slices.Clone(recs)
	orderAdvance(avail, recs, rank, withNotesBudgetAvailable(true))
	if want := []string{"gh:acme:budget-top", "gh:acme:scored-ok", "gh:acme:live-mid", "gh:acme:budget-low", "gh:acme:unknown"}; !slices.Equal(keysOf(avail), want) {
		t.Fatalf("budget available order = %v, want %v", keysOf(avail), want)
	}

	// With notes budget unavailable (explicit false and omitted): both DeferBudget
	// and DeferUnknownRelevance sort last behind non-deferred work.
	for name, opts := range map[string][]orderOption{
		"false":   {withNotesBudgetAvailable(false)},
		"omitted": nil,
	} {
		todo := slices.Clone(recs)
		orderAdvance(todo, recs, rank, opts...)
		if want := []string{"gh:acme:scored-ok", "gh:acme:live-mid", "gh:acme:unknown", "gh:acme:budget-top", "gh:acme:budget-low"}; !slices.Equal(keysOf(todo), want) {
			t.Errorf("%s: order = %v, want %v", name, keysOf(todo), want)
		}
	}

	// withWarmPriority remains unchanged: unknown-relevance postings are not demoted.
	warm := slices.Clone(recs)
	orderAdvance(warm, recs, rank, withWarmPriority(), withNotesBudgetAvailable(false))
	if warm[0].Key != "gh:acme:unknown" {
		t.Fatalf("warm order demoted unknown relevance: %v", keysOf(warm))
	}
}

type probeSpend struct {
	err   error
	calls int
	keys  []string
}

func (p *probeSpend) Charge(context.Context, string, float64) error { return nil }
func (p *probeSpend) Allow(ctx context.Context, key string) error {
	p.calls++
	p.keys = append(p.keys, key)
	if err := ctx.Err(); err != nil {
		return err
	}
	return p.err
}

func TestAdvancePlanNotesBudgetProbeAndRollover(t *testing.T) {
	base := time.Date(2026, 11, 12, 9, 0, 0, 0, time.UTC)
	mk := func(id, title string, st posting.Status, deferReason string) ledger.Record {
		r := ledger.Record{
			Key:       posting.Key("gh:acme:" + id),
			Status:    st,
			FirstSeen: base.Add(-2 * time.Hour),
			Posting:   posting.Posting{Key: posting.Key("gh:acme:" + id), Title: title, PostedAt: base.Add(-2 * time.Hour)},
		}
		if deferReason != "" {
			r.Annotations = map[string]string{pipeline.AnnNotesDeferred: deferReason}
		}
		return r
	}
	recs := []ledger.Record{
		mk("live", "Software Engineer", posting.Live, ""),
		mk("budget", "Inference Engineer", posting.Scored, pipeline.DeferBudget),
		mk("unknown", "Inference Engineer", posting.Scored, pipeline.DeferUnknownRelevance),
	}

	for _, kind := range []advanceKind{kindRun, kindInbox} {
		t.Run(fmt.Sprint(kind), func(t *testing.T) {
			dir := t.TempDir()
			cfg := config.Default()
			cfg.AdvancePerRun = 8
			cfg.TitleSignals = config.TitleSignals{Include: []string{"Inference"}}
			w := newWired(cfg, dir, io.Discard)

			// 1. nil notesSpend -> budget available: DeferBudget leads by title rank, unknown stays last.
			todo := slices.Clone(recs)
			w.advancePlan(context.Background(), kind, pipeline.DropPolicy{}, nil).Order(todo, recs)
			if want := []string{"gh:acme:budget", "gh:acme:live", "gh:acme:unknown"}; !slices.Equal(keysOf(todo), want) {
				t.Fatalf("nil spend order = %v, want %v", keysOf(todo), want)
			}

			// 2. Real DailyCap over budget/jev-notes.json: exhausted today -> DeferBudget demoted.
			capPath := filepath.Join(dir, "budget", notesBudgetFile)
			notesCap, err := decide.NewDailyCap(capPath, cfg.Funnel.NotesCapUSD())
			if err != nil {
				t.Fatal(err)
			}
			if err := notesCap.Charge(context.Background(), openRouterSpendKey, cfg.Funnel.NotesCapUSD()); err != nil {
				t.Fatal(err)
			}
			todo = slices.Clone(recs)
			w.advancePlan(context.Background(), kind, pipeline.DropPolicy{}, notesCap).Order(todo, recs)
			if want := []string{"gh:acme:live", "gh:acme:budget", "gh:acme:unknown"}; !slices.Equal(keysOf(todo), want) {
				t.Fatalf("exhausted cap order = %v, want %v", keysOf(todo), want)
			}

			// 3. UTC day rollover without restarting wired or DailyCap: rewrite jev-notes.json
			// so only yesterday's UTC date is at cap; today has 0 spent.
			yesterday := time.Now().UTC().AddDate(0, 0, -1).Format("2006-01-02")
			rolled := fmt.Sprintf(`{"version":1,"days":{%q:{%q:%v}}}`, yesterday, openRouterSpendKey, cfg.Funnel.NotesCapUSD())
			if err := os.WriteFile(capPath, []byte(rolled), 0o600); err != nil {
				t.Fatal(err)
			}
			todo = slices.Clone(recs)
			w.advancePlan(context.Background(), kind, pipeline.DropPolicy{}, notesCap).Order(todo, recs)
			if want := []string{"gh:acme:budget", "gh:acme:live", "gh:acme:unknown"}; !slices.Equal(keysOf(todo), want) {
				t.Fatalf("after UTC rollover order = %v, want %v", keysOf(todo), want)
			}

			// 4. Corrupt jev-notes.json -> fails closed to false, DeferBudget demoted.
			if err := os.WriteFile(capPath, []byte("{corrupt json"), 0o600); err != nil {
				t.Fatal(err)
			}
			todo = slices.Clone(recs)
			w.advancePlan(context.Background(), kind, pipeline.DropPolicy{}, notesCap).Order(todo, recs)
			if want := []string{"gh:acme:live", "gh:acme:budget", "gh:acme:unknown"}; !slices.Equal(keysOf(todo), want) {
				t.Fatalf("corrupt budget file order = %v, want %v", keysOf(todo), want)
			}

			// 5. Probed exactly once per advancePlan with openRouterSpendKey, and fails closed
			// on arbitrary errors or cancelled context.
			probe := &probeSpend{}
			plan := w.advancePlan(context.Background(), kind, pipeline.DropPolicy{}, probe)
			plan.Order(slices.Clone(recs), recs)
			plan.Order(slices.Clone(recs), recs)
			if probe.calls != 1 || !slices.Equal(probe.keys, []string{openRouterSpendKey}) {
				t.Fatalf("probe calls = %d keys = %v, want 1 call with %q", probe.calls, probe.keys, openRouterSpendKey)
			}

			boom := &probeSpend{err: errors.New("disk unreadable")}
			todo = slices.Clone(recs)
			w.advancePlan(context.Background(), kind, pipeline.DropPolicy{}, boom).Order(todo, recs)
			if todo[0].Key != "gh:acme:live" {
				t.Fatalf("error spend did not fail closed: %v", keysOf(todo))
			}

			cctx, cancel := context.WithCancel(context.Background())
			cancel()
			todo = slices.Clone(recs)
			w.advancePlan(cctx, kind, pipeline.DropPolicy{}, &probeSpend{}).Order(todo, recs)
			if todo[0].Key != "gh:acme:live" {
				t.Fatalf("cancelled ctx did not fail closed: %v", keysOf(todo))
			}
		})
	}
}
