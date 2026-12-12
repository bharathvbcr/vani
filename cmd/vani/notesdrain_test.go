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
	"github.com/bharathvbcr/Vani/internal/sources"
	"github.com/bharathvbcr/decide"
)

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

func TestNotesDrainOrderAndFullLiveAdvanceBudget(t *testing.T) {
	cfg := config.Default()
	cfg.AdvancePerRun = 2
	cfg.AdvanceConcurrency = 1
	w, _ := openWired(t, cfg)

	at := now().Add(-24 * time.Hour)
	// Seed 3 DeferBudget postings with distinct coverage -> distinct relevance:
	// low (40), high (95), mid (70), plus 1 DeferUnknownRelevance (must NOT be drained),
	// plus 2 Live postings (must get the full advance_per_run = 2 slots).
	seedLedgerRecord(t, w.led, "gh:acme:low", posting.Scored, "40.0", pipeline.DeferBudget, at)
	seedLedgerRecord(t, w.led, "gh:acme:high", posting.Scored, "95.0", pipeline.DeferBudget, at)
	seedLedgerRecord(t, w.led, "gh:acme:mid", posting.Scored, "70.0", pipeline.DeferBudget, at)
	seedLedgerRecord(t, w.led, "gh:acme:unk", posting.Scored, "", pipeline.DeferUnknownRelevance, at)
	seedLedgerRecord(t, w.led, "gh:acme:live1", posting.Live, "", "", at.Add(time.Hour))
	seedLedgerRecord(t, w.led, "gh:acme:live2", posting.Live, "", "", at.Add(2*time.Hour))

	capUSD := newNotesBudgetCap(t, w.stateDir, 1.00)
	ex := &recordingExplainer{spend: capUSD, costUSD: 0.01}
	tr := &noopTriager{}
	runner := &pipeline.Runner{
		Ledger:      w.led,
		Triager:     tr,
		Explainer:   ex,
		SkipScoring: true,
		Funnel:      buildFunnel(cfg, false, capUSD, notesRelevance(cfg, w.stateDir, w.led.All, w.warnf)),
	}

	var progressSnapshots []runProgress
	w.live = &liveNote{fn: func(p runProgress) { progressSnapshots = append(progressSnapshots, p) }}

	// Run drain pass + main pass through pipeline.Run to verify full orchestration and merged report.
	var gotRep pipeline.AdvanceReport
	err := pipeline.Run(context.Background(), pipeline.RunStages{
		Start: func(context.Context) (func(), error) { return nil, nil },
		Boards: func(context.Context) (pipeline.BoardCounts, error) {
			return pipeline.BoardCounts{Configured: 1, Read: 1}, nil
		},
		NearDups:   func(context.Context) error { return nil },
		Plan:       func() pipeline.AdvancePlan { return w.advancePlan(kindRun, runner.Policy, nil) },
		DrainNotes: func(ctx context.Context) (pipeline.AdvanceReport, error) { return w.drainDeferredNotes(ctx, runner) },
		Deps: func() pipeline.AdvanceDeps {
			return pipeline.AdvanceDeps{Records: w.led.All(), Advance: runner.Advance, Runner: runner}
		},
		Advanced: func(rep pipeline.AdvanceReport) { gotRep = rep },
	})
	if err != nil {
		t.Fatalf("pipeline.Run: %v", err)
	}

	// Verify drain explained the 3 DeferBudget postings in descending relevance order FIRST.
	explained := ex.keys()
	if len(explained) < 3 {
		t.Fatalf("explained = %v, want at least the 3 deferred notes first", explained)
	}
	wantDrainOrder := []posting.Key{"gh:acme:high", "gh:acme:mid", "gh:acme:low"}
	if !slices.Equal(explained[:3], wantDrainOrder) {
		t.Fatalf("drain order = %v, want %v", explained[:3], wantDrainOrder)
	}

	// DeferUnknownRelevance must NOT have been explained and stays Scored.
	if rec, ok := w.led.Get("gh:acme:unk"); !ok || rec.Status != posting.Scored || rec.Annotations[pipeline.AnnNotesDeferred] != pipeline.DeferUnknownRelevance {
		t.Fatalf("unknown relevance record changed: %+v", rec)
	}
	if slices.Contains(explained, "gh:acme:unk") {
		t.Fatalf("DeferUnknownRelevance was explained: %v", explained)
	}

	// Both Live postings must have been triaged (full advance_per_run=2 retained).
	if len(tr.keys()) != 2 {
		t.Fatalf("live triaged = %v, want 2", tr.keys())
	}

	// Merged AdvanceReport reflects both drain (3) and main (2) = 5 attempted, 1 deferred (unk).
	if gotRep.Attempted != 5 || gotRep.Failed != 0 || gotRep.Deferred != 1 || gotRep.Limit != 2 {
		t.Fatalf("merged AdvanceReport = %+v, want Attempted=5 Failed=0 Deferred=1 Limit=2", gotRep)
	}

	// Live progress snapshots were emitted during drain and main advance, all with Stage == progressAdvance.
	var sawDrainProgress bool
	for _, p := range progressSnapshots {
		if p.Stage != progressAdvance {
			t.Errorf("unexpected progress stage %q", p.Stage)
		}
		if p.Limit == notesDrainLimit && p.Eligible == 3 {
			sawDrainProgress = true
		}
	}
	if !sawDrainProgress {
		t.Fatalf("missing drain runProgress snapshot; got %+v", progressSnapshots)
	}
}

func TestNotesDrainSkippedWhenBudgetExhausted(t *testing.T) {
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

	rep, err := w.drainDeferredNotes(context.Background(), runner)
	if err != nil {
		t.Fatalf("drainDeferredNotes: %v", err)
	}
	if rep.Attempted != 0 || len(ex.keys()) != 0 {
		t.Fatalf("expected 0 attempted when exhausted; rep=%+v explained=%v", rep, ex.keys())
	}
}

func TestNotesDrainFailsClosedOnCorruptBudgetFile(t *testing.T) {
	cfg := config.Default()
	cfg.AdvanceConcurrency = 1
	w, warns := openWired(t, cfg)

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

	rep, err := w.drainDeferredNotes(context.Background(), runner)
	if err != nil {
		t.Fatalf("drainDeferredNotes: %v", err)
	}
	if rep.Attempted != 0 || len(ex.keys()) != 0 {
		t.Fatalf("corrupt budget did not fail closed; rep=%+v explained=%v", rep, ex.keys())
	}
	if !strings.Contains(warns.String(), "budget unreadable") {
		t.Fatalf("expected warning about unreadable budget, got %q", warns.String())
	}
}

func TestNotesDrainMidPassExhaustionStopsEarly(t *testing.T) {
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

	rep, err := w.drainDeferredNotes(context.Background(), runner)
	if err != nil {
		t.Fatalf("drainDeferredNotes: %v", err)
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

func TestNotesDrainExplainerFailureReturnsError(t *testing.T) {
	cfg := config.Default()
	cfg.AdvanceConcurrency = 1
	w, _ := openWired(t, cfg)

	at := now().Add(-24 * time.Hour)
	seedLedgerRecord(t, w.led, "gh:acme:1", posting.Scored, "90.0", pipeline.DeferBudget, at)
	seedLedgerRecord(t, w.led, "gh:acme:2", posting.Scored, "85.0", pipeline.DeferBudget, at)

	capUSD := newNotesBudgetCap(t, w.stateDir, 1.00)
	ex := &recordingExplainer{err: errors.New("openrouter 503")}
	runner := &pipeline.Runner{
		Ledger:    w.led,
		Explainer: ex,
		Funnel:    buildFunnel(cfg, false, capUSD, notesRelevance(cfg, w.stateDir, w.led.All, w.warnf)),
	}

	rep, err := w.drainDeferredNotes(context.Background(), runner)
	if !errors.Is(err, pipeline.ErrAdvanceFailing) {
		t.Fatalf("err = %v, want ErrAdvanceFailing", err)
	}
	if rep.Failed != 2 || rep.Stopped != pipeline.StopNoneAdvanced {
		t.Fatalf("rep = %+v, want Failed=2 Stopped=none_advanced", rep)
	}
}

func seedDeferredWithOpts(t *testing.T, l *ledger.File, key posting.Key, ats posting.ATS, cov string, extraAnn map[string]string, at time.Time) {
	t.Helper()
	p := posting.Posting{
		Key:         key,
		ATS:         ats,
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
	ann := map[string]string{
		"triage.role_fit":         "strong",
		"triage.role_fit.p":       "0.95",
		ledger.AnnCoverage:        cov,
		ledger.AnnRank:            cov,
		pipeline.AnnNotesDeferred: pipeline.DeferBudget,
	}
	for k, v := range extraAnn {
		ann[k] = v
	}
	if err := l.Append(context.Background(), ledger.Event{
		V:           ledger.SchemaVersion,
		At:          at.Add(time.Minute),
		Key:         key,
		Status:      posting.Scored,
		Annotations: ann,
		Reason:      "seeded",
	}); err != nil {
		t.Fatal(err)
	}
}

func TestNotesDrainSkipsUnverifiedPostings(t *testing.T) {
	oldNow := now
	fixed := time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)
	now = func() time.Time { return fixed }
	t.Cleanup(func() { now = oldNow })

	cfg := config.Default()
	cfg.AdvanceConcurrency = 1
	cfg.Watchlist = []sources.Board{
		{ATS: posting.Greenhouse, Token: "acme"},
		{ATS: posting.SmartRecruiters, Token: "ServiceNow"},
	}
	w, _ := openWired(t, cfg)
	w.boards = &boardsReport{
		stalePrefixes: map[string]bool{"sr:servicenow:": true},
	}

	recent := fixed.Add(-24 * time.Hour)
	expired := fixed.Add(-20 * 24 * time.Hour)

	// Active posting has lower coverage than the 4 paused postings so any
	// missing visibility check would explain the paused ones first.
	seedDeferredWithOpts(t, w.led, "gh:acme:active", posting.Greenhouse, "70.0", nil, recent)
	seedDeferredWithOpts(t, w.led, "gh:acme:absent", posting.Greenhouse, "95.0", map[string]string{
		ledger.MissedRunsKey: "1",
	}, recent)
	seedDeferredWithOpts(t, w.led, "gh:acme:held", posting.Greenhouse, "96.0", map[string]string{
		pipeline.MassMissedSinceKey: fixed.Add(-2 * time.Hour).Format(time.RFC3339),
	}, recent)
	seedDeferredWithOpts(t, w.led, "sr:servicenow:stale", posting.SmartRecruiters, "97.0", nil, recent)
	seedDeferredWithOpts(t, w.led, "pg:indeed-scrape:expired", posting.Page, "98.0", nil, expired)

	capUSD := newNotesBudgetCap(t, w.stateDir, 1.00)
	ex := &recordingExplainer{spend: capUSD, costUSD: 0.01}
	runner := &pipeline.Runner{
		Ledger:    w.led,
		Explainer: ex,
		Funnel:    buildFunnel(cfg, false, capUSD, notesRelevance(cfg, w.stateDir, w.led.All, w.warnf)),
	}

	rep, err := w.drainDeferredNotes(context.Background(), runner)
	if err != nil {
		t.Fatalf("drainDeferredNotes: %v", err)
	}
	wantExplained := []posting.Key{"gh:acme:active"}
	if !slices.Equal(ex.keys(), wantExplained) {
		t.Fatalf("explained = %v, want %v", ex.keys(), wantExplained)
	}
	if rep.Attempted != 1 || rep.Eligible != 1 || rep.Paused != 4 || rep.PausedScored != 4 {
		t.Fatalf("rep = %+v, want Attempted=1 Eligible=1 Paused=4 PausedScored=4", rep)
	}
	// Paused postings must remain unmutated in the ledger.
	for _, k := range []posting.Key{"gh:acme:absent", "gh:acme:held", "sr:servicenow:stale", "pg:indeed-scrape:expired"} {
		rec, ok := w.led.Get(k)
		if !ok || rec.Status != posting.Scored || rec.Annotations[pipeline.AnnNotesDeferred] != pipeline.DeferBudget {
			t.Fatalf("paused record %s mutated: %+v", k, rec)
		}
	}
	if rec, _ := w.led.Get("gh:acme:absent"); rec.MissedRuns != 1 {
		t.Fatalf("absent record MissedRuns = %d, want 1", rec.MissedRuns)
	}
	if rec, _ := w.led.Get("gh:acme:held"); rec.Annotations[pipeline.MassMissedSinceKey] == "" {
		t.Fatalf("held record lost MassMissedSinceKey: %+v", rec)
	}
}

func TestNotesDrainAllPausedSkipsAdvance(t *testing.T) {
	oldNow := now
	fixed := time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)
	now = func() time.Time { return fixed }
	t.Cleanup(func() { now = oldNow })

	cfg := config.Default()
	cfg.AdvanceConcurrency = 1
	cfg.Watchlist = []sources.Board{
		{ATS: posting.Greenhouse, Token: "acme"},
		{ATS: posting.SmartRecruiters, Token: "ServiceNow"},
	}
	w, _ := openWired(t, cfg)
	w.boards = &boardsReport{
		stalePrefixes: map[string]bool{"sr:servicenow:": true},
	}

	recent := fixed.Add(-24 * time.Hour)
	expired := fixed.Add(-20 * 24 * time.Hour)
	seedDeferredWithOpts(t, w.led, "gh:acme:absent", posting.Greenhouse, "95.0", map[string]string{
		ledger.MissedRunsKey: "1",
	}, recent)
	seedDeferredWithOpts(t, w.led, "gh:acme:held", posting.Greenhouse, "96.0", map[string]string{
		pipeline.MassMissedSinceKey: fixed.Add(-2 * time.Hour).Format(time.RFC3339),
	}, recent)
	seedDeferredWithOpts(t, w.led, "sr:servicenow:stale", posting.SmartRecruiters, "97.0", nil, recent)
	seedDeferredWithOpts(t, w.led, "pg:indeed-scrape:expired", posting.Page, "98.0", nil, expired)

	capUSD := newNotesBudgetCap(t, w.stateDir, 1.00)
	ex := &recordingExplainer{spend: capUSD, costUSD: 0.01}
	runner := &pipeline.Runner{
		Ledger:    w.led,
		Explainer: ex,
		Funnel:    buildFunnel(cfg, false, capUSD, notesRelevance(cfg, w.stateDir, w.led.All, w.warnf)),
	}

	var progressSnapshots []runProgress
	w.live = &liveNote{fn: func(p runProgress) { progressSnapshots = append(progressSnapshots, p) }}

	rep, err := w.drainDeferredNotes(context.Background(), runner)
	if err != nil {
		t.Fatalf("drainDeferredNotes: %v", err)
	}
	if rep.Attempted != 0 || rep.Eligible != 0 || rep.Paused != 0 {
		t.Fatalf("rep = %+v, want zero report when Advance is skipped", rep)
	}
	if len(ex.keys()) != 0 {
		t.Fatalf("explained = %v, want empty", ex.keys())
	}
	if len(progressSnapshots) != 0 {
		t.Fatalf("expected no drain progress snapshot when all deferred postings are paused, got %+v", progressSnapshots)
	}
}
