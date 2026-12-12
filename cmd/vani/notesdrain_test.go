package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/bharathvbcr/Vani/internal/config"
	"github.com/bharathvbcr/Vani/internal/ledger"
	"github.com/bharathvbcr/Vani/internal/pipeline"
	"github.com/bharathvbcr/Vani/internal/posting"
	"github.com/bharathvbcr/Vani/internal/resume"
	"github.com/bharathvbcr/decide"
)

type fixedScorer struct {
	byDesc map[string]float64
}

func (s fixedScorer) Gap(_ context.Context, desc, _ string) (resume.Gap, error) {
	for needle, pct := range s.byDesc {
		if strings.Contains(desc, needle) {
			return resume.Gap{CoveragePct: pct}, nil
		}
	}
	return resume.Gap{CoveragePct: 50}, nil
}

func (s fixedScorer) Score(_ context.Context, _, _ string) (resume.Score, error) {
	return resume.Score{BlockIDs: []string{"b1"}}, nil
}

type recordingExplainer struct {
	mu      sync.Mutex
	order   []posting.Key
	spend   decide.Spend
	costUSD float64
	err     error
}

func (e *recordingExplainer) Explain(ctx context.Context, r ledger.Record) (string, error) {
	if e.err != nil {
		return "", e.err
	}
	e.mu.Lock()
	e.order = append(e.order, r.Key)
	e.mu.Unlock()
	if e.spend != nil && e.costUSD > 0 {
		if err := e.spend.Charge(ctx, openRouterSpendKey, e.costUSD); err != nil {
			return "", err
		}
	}
	return "ranked note for " + string(r.Key), nil
}

func (e *recordingExplainer) keys() []posting.Key {
	e.mu.Lock()
	defer e.mu.Unlock()
	return slices.Clone(e.order)
}

type noopTriager struct {
	mu    sync.Mutex
	order []posting.Key
}

func (t *noopTriager) Triage(_ context.Context, p posting.Posting) (decide.Answer, error) {
	t.mu.Lock()
	t.order = append(t.order, p.Key)
	t.mu.Unlock()
	return decide.Answer{
		Backend: "test",
		Slots: map[string]decide.SlotReading{
			"role_fit": {Reading: decide.Answered, Value: "strong"},
		},
	}, nil
}

func (t *noopTriager) keys() []posting.Key {
	t.mu.Lock()
	defer t.mu.Unlock()
	return slices.Clone(t.order)
}

func seedLedgerRecord(t *testing.T, l *ledger.File, key posting.Key, st posting.Status, cov string, deferReason string, at time.Time) {
	t.Helper()
	p := posting.Posting{
		Key:         key,
		ATS:         posting.Greenhouse,
		Title:       "Staff Backend Engineer",
		Company:     "Acme",
		Location:    "Remote, US",
		Description: fmt.Sprintf("Role %s: %s", key, strings.Repeat("distributed systems Go infrastructure ", 20)),
		PostedAt:    at,
	}
	if err := l.Append(context.Background(), ledger.Event{
		V:       ledger.SchemaVersion,
		At:      at,
		Key:     key,
		Status:  posting.Live,
		Posting: &p,
		Reason:  "listed",
	}); err != nil {
		t.Fatal(err)
	}
	if st == posting.Live {
		return
	}
	ann := map[string]string{
		"triage.role_fit":   "strong",
		"triage.role_fit.p": "0.95",
	}
	if cov != "" {
		ann[ledger.AnnCoverage] = cov
		ann[ledger.AnnRank] = cov
	}
	if deferReason != "" {
		ann[pipeline.AnnNotesDeferred] = deferReason
	}
	if err := l.Append(context.Background(), ledger.Event{
		V:           ledger.SchemaVersion,
		At:          at.Add(time.Minute),
		Key:         key,
		Status:      st,
		Annotations: ann,
		Reason:      "seeded",
	}); err != nil {
		t.Fatal(err)
	}
}

func newNotesBudgetCap(t *testing.T, stateDir string, capUSD float64) *decide.DailyCap {
	t.Helper()
	c, err := decide.NewDailyCap(filepath.Join(stateDir, "budget", notesBudgetFile), capUSD)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func TestExplainNotesGlobalOrderAndFullLiveAdvanceBudget(t *testing.T) {
	cfg := config.Default()
	cfg.AdvancePerRun = 2
	cfg.AdvanceConcurrency = 1
	w, _ := openWired(t, cfg)

	at := now().Add(-24 * time.Hour)
	// Seed 3 previously DeferBudget postings with coverage 40, 90, 70,
	// 1 previously DeferUnknownRelevance posting,
	// plus 2 new Live postings that score 95 (live1) and 80 (live2).
	// Main Advance must spend its full advance_per_run=2 on the Live postings
	// with zero calls to Explainer.Explain, then ExplainNotes ranks all Scored
	// postings together in global relevance order: live1(95), high(90), live2(80), mid(70), low(40).
	seedLedgerRecord(t, w.led, "gh:acme:low", posting.Scored, "40.0", pipeline.DeferBudget, at)
	seedLedgerRecord(t, w.led, "gh:acme:high", posting.Scored, "90.0", pipeline.DeferBudget, at)
	seedLedgerRecord(t, w.led, "gh:acme:mid", posting.Scored, "70.0", pipeline.DeferBudget, at)
	seedLedgerRecord(t, w.led, "gh:acme:unk", posting.Scored, "", pipeline.DeferUnknownRelevance, at)
	seedLedgerRecord(t, w.led, "gh:acme:live1", posting.Live, "", "", at.Add(time.Hour))
	seedLedgerRecord(t, w.led, "gh:acme:live2", posting.Live, "", "", at.Add(2*time.Hour))

	capUSD := newNotesBudgetCap(t, w.stateDir, 1.00)
	ex := &recordingExplainer{spend: capUSD, costUSD: 0.01}
	tr := &noopTriager{}
	sc := fixedScorer{byDesc: map[string]float64{
		"gh:acme:live1": 95.0,
		"gh:acme:live2": 80.0,
	}}
	runner := &pipeline.Runner{
		Ledger:    w.led,
		Triager:   tr,
		Scorer:    sc,
		Explainer: ex,
		Funnel:    buildFunnel(cfg, true, capUSD, notesRelevance(cfg, w.stateDir, w.led.All, w.warnf)),
	}

	var progressSnapshots []runProgress
	w.live = &liveNote{fn: func(p runProgress) { progressSnapshots = append(progressSnapshots, p) }}

	var explainedDuringMain int
	var gotRep pipeline.AdvanceReport
	err := pipeline.Run(context.Background(), pipeline.RunStages{
		Start: func(context.Context) (func(), error) { return nil, nil },
		Boards: func(context.Context) (pipeline.BoardCounts, error) {
			return pipeline.BoardCounts{Configured: 1, Read: 1}, nil
		},
		NearDups: func(context.Context) error { return nil },
		Plan:     func() pipeline.AdvancePlan { return w.advancePlan(kindRun, runner.Policy, nil) },
		Deps: func() pipeline.AdvanceDeps {
			return pipeline.AdvanceDeps{Records: w.led.All(), Advance: runner.AdvanceToScored, Runner: runner}
		},
		ExplainNotes: func(ctx context.Context) (pipeline.AdvanceReport, error) {
			explainedDuringMain = len(ex.keys())
			return w.explainScoredNotes(ctx, runner)
		},
		Advanced: func(rep pipeline.AdvanceReport) { gotRep = rep },
	})
	if err != nil {
		t.Fatalf("pipeline.Run: %v", err)
	}
	if explainedDuringMain != 0 {
		t.Fatalf("Explainer called %d times during main Advance, want 0", explainedDuringMain)
	}

	// Both Live postings must have been triaged (full advance_per_run=2 retained).
	if len(tr.keys()) != 2 {
		t.Fatalf("live triaged = %v, want 2", tr.keys())
	}

	// ExplainNotes ranked newly scored and previously deferred postings together by relevance.
	wantOrder := []posting.Key{"gh:acme:live1", "gh:acme:high", "gh:acme:live2", "gh:acme:mid", "gh:acme:low"}
	if !slices.Equal(ex.keys(), wantOrder) {
		t.Fatalf("explain order = %v, want %v", ex.keys(), wantOrder)
	}

	// DeferUnknownRelevance must NOT have been explained and stays Scored.
	if rec, ok := w.led.Get("gh:acme:unk"); !ok || rec.Status != posting.Scored || rec.Annotations[pipeline.AnnNotesDeferred] != pipeline.DeferUnknownRelevance {
		t.Fatalf("unknown relevance record changed: %+v", rec)
	}

	// Merged AdvanceReport reflects main (2) + explain (6 scored including unk) = 8 attempted, Limit=2.
	if gotRep.Attempted != 8 || gotRep.Failed != 0 || gotRep.Deferred != 0 || gotRep.Limit != 2 {
		t.Fatalf("merged AdvanceReport = %+v, want Attempted=8 Failed=0 Deferred=0 Limit=2", gotRep)
	}

	// Live progress snapshots were emitted during main advance and explain, all with Stage == progressAdvance.
	var sawExplainProgress bool
	for _, p := range progressSnapshots {
		if p.Stage != progressAdvance {
			t.Errorf("unexpected progress stage %q", p.Stage)
		}
		if p.Limit == notesDrainLimit && p.Eligible == 6 {
			sawExplainProgress = true
		}
	}
	if !sawExplainProgress {
		t.Fatalf("missing explain runProgress snapshot; got %+v", progressSnapshots)
	}
}

func TestExplainNotesSkippedWhenBudgetExhausted(t *testing.T) {
	cfg := config.Default()
	cfg.AdvanceConcurrency = 1
	w, _ := openWired(t, cfg)

	at := now().Add(-24 * time.Hour)
	seedLedgerRecord(t, w.led, "gh:acme:1", posting.Scored, "90.0", pipeline.DeferBudget, at)
	seedLedgerRecord(t, w.led, "gh:acme:2", posting.Scored, "85.0", pipeline.DeferBudget, at)

	capUSD := newNotesBudgetCap(t, w.stateDir, 0.10)
	if err := capUSD.Charge(context.Background(), openRouterSpendKey, 0.10); err != nil {
		t.Fatal(err)
	}
	ex := &recordingExplainer{spend: capUSD, costUSD: 0.01}
	runner := &pipeline.Runner{
		Ledger:    w.led,
		Explainer: ex,
		Funnel:    buildFunnel(cfg, false, capUSD, notesRelevance(cfg, w.stateDir, w.led.All, w.warnf)),
	}

	rep, err := w.explainScoredNotes(context.Background(), runner)
	if err != nil {
		t.Fatalf("explainScoredNotes: %v", err)
	}
	if rep.Attempted != 0 || len(ex.keys()) != 0 {
		t.Fatalf("expected 0 attempted when exhausted; rep=%+v explained=%v", rep, ex.keys())
	}
}

func TestExplainNotesFailsClosedOnCorruptBudgetFile(t *testing.T) {
	cfg := config.Default()
	cfg.AdvanceConcurrency = 1
	w, warns := openWired(t, cfg)
	w.recordGaps = true

	at := now().Add(-24 * time.Hour)
	seedLedgerRecord(t, w.led, "gh:acme:1", posting.Scored, "90.0", pipeline.DeferBudget, at)

	// Open a valid cap, then corrupt jev-notes.json on disk so Allow returns a read/parse error.
	capUSD := newNotesBudgetCap(t, w.stateDir, 1.00)
	budgetPath := filepath.Join(w.stateDir, "budget", notesBudgetFile)
	if err := os.WriteFile(budgetPath, []byte("{corrupt json"), 0o600); err != nil {
		t.Fatal(err)
	}

	ex := &recordingExplainer{spend: capUSD, costUSD: 0.01}
	runner := &pipeline.Runner{
		Ledger:    w.led,
		Explainer: ex,
		Funnel:    buildFunnel(cfg, false, capUSD, notesRelevance(cfg, w.stateDir, w.led.All, w.warnf)),
	}

	rep, err := w.explainScoredNotes(context.Background(), runner)
	if err != nil {
		t.Fatalf("explainScoredNotes: %v", err)
	}
	if rep.Attempted != 0 || len(ex.keys()) != 0 {
		t.Fatalf("corrupt budget did not fail closed; rep=%+v explained=%v", rep, ex.keys())
	}
	if !strings.Contains(warns.String(), "budget unreadable") {
		t.Fatalf("expected warning about unreadable budget, got %q", warns.String())
	}
	if w.explain == nil || w.explain.Mode != explainPaused {
		t.Fatalf("w.explain = %+v, want Mode=%q", w.explain, explainPaused)
	}
}

func TestExplainNotesMidPassExhaustionStopsEarly(t *testing.T) {
	cfg := config.Default()
	cfg.AdvanceConcurrency = 1
	w, _ := openWired(t, cfg)

	at := now().Add(-24 * time.Hour)
	for i := 1; i <= 10; i++ {
		cov := fmt.Sprintf("%.1f", float64(50+i*4))
		seedLedgerRecord(t, w.led, posting.Key(fmt.Sprintf("gh:acme:%02d", i)), posting.Scored, cov, pipeline.DeferBudget, at)
	}

	// Cap allows 2 calls at $0.05 each; the 3rd triggers ErrBudget.
	capUSD := newNotesBudgetCap(t, w.stateDir, 0.10)
	ex := &recordingExplainer{spend: capUSD, costUSD: 0.05}
	runner := &pipeline.Runner{
		Ledger:    w.led,
		Explainer: ex,
		Funnel:    buildFunnel(cfg, false, capUSD, notesRelevance(cfg, w.stateDir, w.led.All, w.warnf)),
	}

	rep, err := w.explainScoredNotes(context.Background(), runner)
	if err != nil {
		t.Fatalf("explainScoredNotes: %v", err)
	}
	if rep.Stopped != pipeline.StopEarly {
		t.Fatalf("Stopped = %q, want %q", rep.Stopped, pipeline.StopEarly)
	}
	if !runner.Notes.Exhausted() {
		t.Fatal("expected runner.Notes.Exhausted() to be true")
	}
	// Highest-relevance 2 roles (#10 and #09) explained, #08 hit ErrBudget, remaining 7 untouched.
	wantExplained := []posting.Key{"gh:acme:10", "gh:acme:09"}
	if !slices.Equal(ex.keys(), wantExplained) {
		t.Fatalf("explained = %v, want %v", ex.keys(), wantExplained)
	}
	if rep.Attempted != 3 || rep.Deferred != 7 {
		t.Fatalf("rep = %+v, want Attempted=3 Deferred=7", rep)
	}
	// Remaining 8 postings (#01..#08) stay Scored with DeferBudget.
	for i := 1; i <= 8; i++ {
		k := posting.Key(fmt.Sprintf("gh:acme:%02d", i))
		if rec, ok := w.led.Get(k); !ok || rec.Status != posting.Scored || rec.Annotations[pipeline.AnnNotesDeferred] != pipeline.DeferBudget {
			t.Fatalf("%s did not remain Scored/DeferBudget: %+v", k, rec)
		}
	}
}

func TestExplainNotesOutageDegradesToExplainPausedWithoutAbortingRun(t *testing.T) {
	cfg := config.Default()
	cfg.AdvancePerRun = 5
	cfg.AdvanceConcurrency = 1
	w, warns := openWired(t, cfg)
	w.recordGaps = true

	at := now().Add(-24 * time.Hour)
	seedLedgerRecord(t, w.led, "gh:acme:old", posting.Scored, "90.0", pipeline.DeferBudget, at)
	seedLedgerRecord(t, w.led, "gh:acme:new", posting.Live, "", "", at.Add(time.Hour))

	capUSD := newNotesBudgetCap(t, w.stateDir, 1.00)
	ex := &recordingExplainer{err: errors.New("openrouter 503")}
	tr := &noopTriager{}
	sc := fixedScorer{byDesc: map[string]float64{"gh:acme:new": 85.0}}
	runner := &pipeline.Runner{
		Ledger:    w.led,
		Triager:   tr,
		Scorer:    sc,
		Explainer: ex,
		Funnel:    buildFunnel(cfg, true, capUSD, notesRelevance(cfg, w.stateDir, w.led.All, w.warnf)),
	}

	var backfillRan bool
	var gotRep pipeline.AdvanceReport
	err := pipeline.Run(context.Background(), pipeline.RunStages{
		Start: func(context.Context) (func(), error) { return nil, nil },
		Boards: func(context.Context) (pipeline.BoardCounts, error) {
			return pipeline.BoardCounts{Configured: 1, Read: 1}, nil
		},
		NearDups: func(context.Context) error { return nil },
		Plan:     func() pipeline.AdvancePlan { return w.advancePlan(kindRun, runner.Policy, nil) },
		Deps: func() pipeline.AdvanceDeps {
			return pipeline.AdvanceDeps{Records: w.led.All(), Advance: runner.AdvanceToScored, Runner: runner}
		},
		ExplainNotes: func(ctx context.Context) (pipeline.AdvanceReport, error) {
			return w.explainScoredNotes(ctx, runner)
		},
		Advanced: func(rep pipeline.AdvanceReport) { gotRep = rep },
		Backfill: func(context.Context) { backfillRan = true },
	})
	if err != nil {
		t.Fatalf("pipeline.Run returned error on OpenRouter outage: %v", err)
	}
	if !backfillRan {
		t.Fatal("expected Backfill to run despite OpenRouter outage in ExplainNotes")
	}
	if w.explain == nil || w.explain.Mode != explainPaused {
		t.Fatalf("w.explain = %+v, want Mode=%q", w.explain, explainPaused)
	}
	if !strings.Contains(warns.String(), "notes paused:") {
		t.Fatalf("expected notes paused warning, got %q", warns.String())
	}
	// Both postings remain Scored (new was triaged & scored; neither was explained).
	for _, k := range []posting.Key{"gh:acme:old", "gh:acme:new"} {
		if rec, ok := w.led.Get(k); !ok || rec.Status != posting.Scored {
			t.Fatalf("%s status = %s, want %s", k, rec.Status, posting.Scored)
		}
	}
	// Merged report: 1 attempted in main + 2 failed attempts in ExplainNotes = 3 attempted, 2 failed.
	if gotRep.Attempted != 3 || gotRep.Failed != 2 {
		t.Fatalf("merged report = %+v, want Attempted=3 Failed=2", gotRep)
	}
}

func TestExplainNotesCancellationPropagatesWithoutExplainPaused(t *testing.T) {
	cfg := config.Default()
	cfg.AdvanceConcurrency = 1
	w, _ := openWired(t, cfg)
	w.recordGaps = true

	at := now().Add(-24 * time.Hour)
	seedLedgerRecord(t, w.led, "gh:acme:1", posting.Scored, "90.0", pipeline.DeferBudget, at)

	cctx, cancel := context.WithCancel(context.Background())
	cancel()

	capUSD := newNotesBudgetCap(t, w.stateDir, 1.00)
	ex := &recordingExplainer{spend: capUSD, costUSD: 0.01}
	runner := &pipeline.Runner{
		Ledger:    w.led,
		Explainer: ex,
		Funnel:    buildFunnel(cfg, false, capUSD, notesRelevance(cfg, w.stateDir, w.led.All, w.warnf)),
	}

	_, err := w.explainScoredNotes(cctx, runner)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want context.Canceled", err)
	}
	if w.explain != nil {
		t.Fatalf("cancellation should not set w.explain, got %+v", w.explain)
	}
}

func TestExplainNotesWhenSkipExplainEnabled(t *testing.T) {
	cfg := config.Default()
	cfg.AdvanceConcurrency = 1
	w, _ := openWired(t, cfg)

	at := now().Add(-24 * time.Hour)
	seedLedgerRecord(t, w.led, "gh:acme:1", posting.Scored, "90.0", "", at)

	runner := &pipeline.Runner{
		Ledger:      w.led,
		SkipExplain: true,
	}

	rep, err := w.explainScoredNotes(context.Background(), runner)
	if err != nil {
		t.Fatalf("explainScoredNotes: %v", err)
	}
	if rep.Attempted != 1 || rep.Failed != 0 {
		t.Fatalf("rep = %+v, want Attempted=1 Failed=0", rep)
	}
	if rec, ok := w.led.Get("gh:acme:1"); !ok || rec.Status != posting.Explained {
		t.Fatalf("status = %s, want %s", rec.Status, posting.Explained)
	}
}
