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
	"github.com/bharathvbcr/Vani/internal/digest"
	"github.com/bharathvbcr/Vani/internal/ledger"
	"github.com/bharathvbcr/Vani/internal/marks"
	"github.com/bharathvbcr/Vani/internal/pipeline"
	"github.com/bharathvbcr/Vani/internal/posting"
	"github.com/bharathvbcr/Vani/internal/resume"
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

func TestNotesDrainExplainerFailurePausesNotesAndRecordsGap(t *testing.T) {
	cfg := config.Default()
	cfg.AdvanceConcurrency = 1
	w, warns := openWired(t, cfg)
	w.recordGaps = true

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
	if !runner.Notes.Paused() {
		t.Fatal("expected runner.Notes.Paused() to be true after ErrAdvanceFailing")
	}
	if !strings.Contains(warns.String(), "notes paused") {
		t.Fatalf("expected warning about notes paused, got %q", warns.String())
	}
	if w.explain == nil || w.explain.Mode != explainPaused {
		t.Fatalf("w.explain = %+v, want Mode=%q", w.explain, explainPaused)
	}
}

type fixedScorer struct {
	cov float64
}

func (s fixedScorer) Score(context.Context, string, string) (resume.Score, error) {
	return resume.Score{BlockIDs: []string{"b1"}}, nil
}

func (s fixedScorer) Gap(context.Context, string, string) (resume.Gap, error) {
	return resume.Gap{CoveragePct: s.cov}, nil
}

func TestNotesDrainOutageContinuesMainAdvanceAndCountsDeferred(t *testing.T) {
	cfg := config.Default()
	cfg.AdvancePerRun = 5
	cfg.AdvanceConcurrency = 1
	w, warns := openWired(t, cfg)
	w.recordGaps = true

	at := now().Add(-24 * time.Hour)
	seedLedgerRecord(t, w.led, "gh:acme:def1", posting.Scored, "90.0", pipeline.DeferBudget, at)
	seedLedgerRecord(t, w.led, "gh:acme:def2", posting.Scored, "85.0", pipeline.DeferBudget, at)
	seedLedgerRecord(t, w.led, "gh:acme:live1", posting.Live, "", "", at.Add(time.Hour))
	seedLedgerRecord(t, w.led, "gh:acme:live2", posting.Live, "", "", at.Add(2*time.Hour))

	capUSD := newNotesBudgetCap(t, w.stateDir, 1.00)
	ex := &recordingExplainer{err: errors.New("openrouter 503")}
	tr := &noopTriager{}
	runner := &pipeline.Runner{
		Ledger:    w.led,
		Triager:   tr,
		Scorer:    fixedScorer{cov: 80},
		Explainer: ex,
		Funnel:    buildFunnel(cfg, true, capUSD, notesRelevance(cfg, w.stateDir, w.led.All, w.warnf)),
	}
	runner.Funnel.Notes.OnPause = func(reason string) {
		w.warnf("%s", reason)
		w.noteExplain(explainPaused, reason)
	}

	var gotRep pipeline.AdvanceReport
	var backfillRan bool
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
		Backfill: func(context.Context) { backfillRan = true },
	})
	if err != nil {
		t.Fatalf("pipeline.Run returned %v, want nil during notes outage", err)
	}
	if !backfillRan {
		t.Fatal("expected Backfill to run after isolated drain failure")
	}
	if !runner.Notes.Paused() {
		t.Fatal("expected runner.Notes.Paused() to be true")
	}
	if w.explain == nil || w.explain.Mode != explainPaused {
		t.Fatalf("w.explain = %+v, want Mode=%q", w.explain, explainPaused)
	}
	if !strings.Contains(warns.String(), "notes paused") {
		t.Fatalf("expected notes paused warning, got %q", warns.String())
	}
	// Both new Live postings were triaged and scored, and left Scored with AnnNotesDeferred set.
	if len(tr.keys()) != 2 {
		t.Fatalf("live triaged = %v, want 2", tr.keys())
	}
	for _, k := range []posting.Key{"gh:acme:live1", "gh:acme:live2"} {
		rec, ok := w.led.Get(k)
		if !ok || rec.Status != posting.Scored || rec.Annotations[pipeline.AnnNotesDeferred] != pipeline.DeferPaused {
			t.Fatalf("%s = status %s defer %q, want scored / %q", k, rec.Status, rec.Annotations[pipeline.AnnNotesDeferred], pipeline.DeferPaused)
		}
	}
	// Previously budget-deferred postings remain Scored with DeferBudget intact.
	for _, k := range []posting.Key{"gh:acme:def1", "gh:acme:def2"} {
		rec, ok := w.led.Get(k)
		if !ok || rec.Status != posting.Scored || rec.Annotations[pipeline.AnnNotesDeferred] != pipeline.DeferBudget {
			t.Fatalf("%s = status %s defer %q, want scored / %q", k, rec.Status, rec.Annotations[pipeline.AnnNotesDeferred], pipeline.DeferBudget)
		}
	}
	// Digest counts all 4 deferred scored postings for its footer.
	if c := countsFor(w.led.All(), nil, now(), time.UTC); c.NotesDeferred != 4 {
		t.Fatalf("digest counts.NotesDeferred = %d, want 4", c.NotesDeferred)
	}
	// Merged report preserves drain's 2 failed attempts alongside main's 4 attempts and paused count.
	if gotRep.Failed != 2 || gotRep.Attempted != 6 || gotRep.Notes.Paused != 4 {
		t.Fatalf("merged report = %+v, want Failed=2 Attempted=6 Notes.Paused=4", gotRep)
	}
}

type cancellingExplainer struct {
	cancel context.CancelFunc
}

func (e cancellingExplainer) Explain(ctx context.Context, _ ledger.Record) (string, error) {
	e.cancel()
	return "", ctx.Err()
}

func TestNotesDrainCancellationAbortsRun(t *testing.T) {
	cfg := config.Default()
	cfg.AdvancePerRun = 5
	cfg.AdvanceConcurrency = 1
	w, _ := openWired(t, cfg)
	w.recordGaps = true

	at := now().Add(-24 * time.Hour)
	seedLedgerRecord(t, w.led, "gh:acme:def1", posting.Scored, "90.0", pipeline.DeferBudget, at)
	seedLedgerRecord(t, w.led, "gh:acme:live1", posting.Live, "", "", at.Add(time.Hour))

	cctx, cancel := context.WithCancel(context.Background())
	capUSD := newNotesBudgetCap(t, w.stateDir, 1.00)
	tr := &noopTriager{}
	runner := &pipeline.Runner{
		Ledger:      w.led,
		Triager:     tr,
		Explainer:   cancellingExplainer{cancel: cancel},
		SkipScoring: true,
		Funnel:      buildFunnel(cfg, false, capUSD, notesRelevance(cfg, w.stateDir, w.led.All, w.warnf)),
	}

	var mainRan, backfillRan bool
	err := pipeline.Run(cctx, pipeline.RunStages{
		Start: func(context.Context) (func(), error) { return nil, nil },
		Boards: func(context.Context) (pipeline.BoardCounts, error) {
			return pipeline.BoardCounts{Configured: 1, Read: 1}, nil
		},
		NearDups:   func(context.Context) error { return nil },
		Plan:       func() pipeline.AdvancePlan { return w.advancePlan(kindRun, runner.Policy, nil) },
		DrainNotes: func(ctx context.Context) (pipeline.AdvanceReport, error) { return w.drainDeferredNotes(ctx, runner) },
		Deps: func() pipeline.AdvanceDeps {
			mainRan = true
			return pipeline.AdvanceDeps{Records: w.led.All(), Advance: runner.Advance, Runner: runner}
		},
		Backfill: func(context.Context) { backfillRan = true },
	})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want context.Canceled", err)
	}
	if mainRan || backfillRan || len(tr.keys()) != 0 {
		t.Fatalf("mainRan=%v backfillRan=%v triaged=%v, want all skipped on cancel", mainRan, backfillRan, tr.keys())
	}
	if runner.Notes.Paused() {
		t.Fatal("cancellation should not pause runner.Notes")
	}
}

func TestNotesDrainSkipsUnverifiedPostingsAndSkipsAdvanceWhenNoneActive(t *testing.T) {
	oldNow := now
	fixed := time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)
	now = func() time.Time { return fixed }
	t.Cleanup(func() { now = oldNow })

	cfg := config.Default()
	cfg.AdvanceConcurrency = 1
	cfg.Watchlist = []sources.Board{
		{ATS: posting.Greenhouse, Token: "acme", Company: "Acme"},
		{ATS: posting.SmartRecruiters, Token: "ServiceNow", Company: "ServiceNow"},
	}
	w, _ := openWired(t, cfg)
	w.boards = &boardsReport{
		stalePrefixes:         map[string]bool{"sr:servicenow:": true},
		stalePrefixesComputed: true,
	}

	at := fixed.Add(-24 * time.Hour)
	// 1. Absent deferred posting (MissedRuns == 1).
	seedLedgerRecord(t, w.led, "gh:acme:absent", posting.Scored, "95.0", pipeline.DeferBudget, at)
	if err := w.led.Append(context.Background(), ledger.Event{
		V:           ledger.SchemaVersion,
		At:          at.Add(2 * time.Minute),
		Key:         "gh:acme:absent",
		Status:      posting.Scored,
		Annotations: map[string]string{ledger.MissedRunsKey: "1"},
		Reason:      "missed",
	}); err != nil {
		t.Fatal(err)
	}
	// 2. Mass-held deferred posting.
	seedLedgerRecord(t, w.led, "gh:acme:held", posting.Scored, "94.0", pipeline.DeferBudget, at)
	if err := w.led.Append(context.Background(), ledger.Event{
		V:      ledger.SchemaVersion,
		At:     at.Add(2 * time.Minute),
		Key:    "gh:acme:held",
		Status: posting.Scored,
		Annotations: map[string]string{
			ledger.MissedRunsKey:        "3",
			pipeline.MassMissedSinceKey: at.Format(time.RFC3339),
		},
		Reason: "mass-held",
	}); err != nil {
		t.Fatal(err)
	}
	// 3. Stale-board deferred posting.
	seedLedgerRecord(t, w.led, "sr:servicenow:stale", posting.Scored, "93.0", pipeline.DeferBudget, at)
	// 4. Expired partial-ingest deferred posting (> 14d default TTL).
	seedLedgerRecord(t, w.led, "pg:indeed-scrape:old", posting.Scored, "92.0", pipeline.DeferBudget, fixed.Add(-20*24*time.Hour))

	capUSD := newNotesBudgetCap(t, w.stateDir, 1.00)
	ex := &recordingExplainer{spend: capUSD, costUSD: 0.05}
	runner := &pipeline.Runner{
		Ledger:    w.led,
		Explainer: ex,
		Funnel:    buildFunnel(cfg, false, capUSD, notesRelevance(cfg, w.stateDir, w.led.All, w.warnf)),
	}

	var progressCalls int
	w.live = &liveNote{fn: func(runProgress) { progressCalls++ }}

	// When no deferred postings are active, drainDeferredNotes skips pipeline.Advance entirely.
	rep, err := w.drainDeferredNotes(context.Background(), runner)
	if err != nil {
		t.Fatalf("drainDeferredNotes (all unverified): %v", err)
	}
	if rep != (pipeline.AdvanceReport{}) {
		t.Fatalf("expected zero AdvanceReport when Advance is skipped, got %+v", rep)
	}
	if len(ex.keys()) != 0 {
		t.Fatalf("expected 0 explained postings, got %v", ex.keys())
	}
	if progressCalls != 0 {
		t.Fatalf("expected pipeline.Advance to be skipped (0 progress calls), got %d", progressCalls)
	}

	// Add one active deferred posting: only it is explained, while the 4 unverified stay paused.
	seedLedgerRecord(t, w.led, "gh:acme:active", posting.Scored, "91.0", pipeline.DeferBudget, at)
	rep, err = w.drainDeferredNotes(context.Background(), runner)
	if err != nil {
		t.Fatalf("drainDeferredNotes (with 1 active): %v", err)
	}
	if !slices.Equal(ex.keys(), []posting.Key{"gh:acme:active"}) {
		t.Fatalf("explained = %v, want [gh:acme:active]", ex.keys())
	}
	if rep.Eligible != 1 || rep.Attempted != 1 || rep.Paused != 4 || rep.PausedScored != 4 {
		t.Fatalf("rep = %+v, want Eligible=1 Attempted=1 Paused=4 PausedScored=4", rep)
	}
	if progressCalls == 0 {
		t.Fatal("expected pipeline.Advance to emit progress when an active deferred posting exists")
	}
}

func TestPermanentUnknownRelevanceExplainedAndDigestSelectable(t *testing.T) {
	cfg := config.Default()
	cfg.AdvanceConcurrency = 1
	w, _ := openWired(t, cfg)

	at := now().Add(-24 * time.Hour)
	// Seed a Scored posting with no coverage, no triage reading, and no target summary -> RelevanceKnown == 0.
	key := posting.Key("gh:acme:perm-unk")
	p := posting.Posting{
		Key:         key,
		ATS:         posting.Greenhouse,
		Title:       "Staff Engineer",
		Company:     "Acme",
		Location:    "Remote, US",
		Description: strings.Repeat("distributed systems Go infrastructure ", 20),
		PostedAt:    at,
	}
	if err := w.led.Append(context.Background(), ledger.Event{
		V: ledger.SchemaVersion, At: at, Key: key, Status: posting.Live, Posting: &p, Reason: "listed",
	}); err != nil {
		t.Fatal(err)
	}
	if err := w.led.Append(context.Background(), ledger.Event{
		V: ledger.SchemaVersion, At: at.Add(time.Minute), Key: key, Status: posting.Scored, Reason: "scored without signals",
	}); err != nil {
		t.Fatal(err)
	}

	ex := &recordingExplainer{}
	runner := &pipeline.Runner{
		Ledger:    w.led,
		Explainer: ex,
		Funnel:    buildFunnel(cfg, false, nil, notesRelevance(cfg, w.stateDir, w.led.All, w.warnf)),
	}
	if err := runner.Advance(context.Background(), key); err != nil {
		t.Fatalf("Advance: %v", err)
	}
	if len(ex.keys()) != 0 {
		t.Fatalf("expected 0 paid explainer calls, got %v", ex.keys())
	}
	rec, ok := w.led.Get(key)
	if !ok || rec.Status != posting.Explained {
		t.Fatalf("record = %+v, want status Explained", rec)
	}
	if rec.Annotations[pipeline.AnnNotesSkipped] != pipeline.DeferUnknownRelevance {
		t.Fatalf("notes.skipped = %q, want %q", rec.Annotations[pipeline.AnnNotesSkipped], pipeline.DeferUnknownRelevance)
	}
	if rec.Annotations[pipeline.AnnNotesDeferred] != "" {
		t.Fatalf("notes.deferred = %q, want empty", rec.Annotations[pipeline.AnnNotesDeferred])
	}

	selected := digest.Select(w.led.All(), nil)
	if len(selected) != 1 || selected[0].Key != key {
		t.Fatalf("digest.Select = %v, want [%s]", selected, key)
	}
}

func TestTransientInsightErrorDefersAndDrainsOnHealthyRun(t *testing.T) {
	cfg := config.Default()
	cfg.AdvanceConcurrency = 1
	w, warns := openWired(t, cfg)

	at := now().Add(-24 * time.Hour)
	key := posting.Key("gh:acme:transient")
	seedLedgerRecord(t, w.led, key, posting.Scored, "85.0", "", at)

	origBuild := buildNotesInsight
	t.Cleanup(func() { buildNotesInsight = origBuild })
	buildNotesInsight = func(config.Config, error, string, float64, ledger.Snapshot, map[posting.Key]marks.Entry) (*insight, error) {
		return nil, errors.New("vocab unavailable")
	}

	ex := &recordingExplainer{}
	runner1 := &pipeline.Runner{
		Ledger:    w.led,
		Explainer: ex,
		Funnel:    buildFunnel(cfg, false, nil, notesRelevance(cfg, w.stateDir, w.led.All, w.warnf)),
	}
	if err := runner1.Advance(context.Background(), key); err != nil {
		t.Fatalf("first Advance: %v", err)
	}
	if len(ex.keys()) != 0 {
		t.Fatalf("expected 0 explainer calls during context error, got %v", ex.keys())
	}
	rec, ok := w.led.Get(key)
	if !ok || rec.Status != posting.Scored || rec.Annotations[pipeline.AnnNotesDeferred] != pipeline.DeferRelevanceUnavailable {
		t.Fatalf("after transient error: status=%s defer=%q, want scored / %q", rec.Status, rec.Annotations[pipeline.AnnNotesDeferred], pipeline.DeferRelevanceUnavailable)
	}
	if !strings.Contains(warns.String(), "notes relevance unavailable") {
		t.Fatalf("expected warning about unavailable notes relevance, got %q", warns.String())
	}

	// Next healthy run: restore newInsightFor and run drainDeferredNotes (with nil Spend).
	buildNotesInsight = origBuild
	runner2 := &pipeline.Runner{
		Ledger:    w.led,
		Explainer: ex,
		Funnel:    buildFunnel(cfg, false, nil, notesRelevance(cfg, w.stateDir, w.led.All, w.warnf)),
	}
	rep, err := w.drainDeferredNotes(context.Background(), runner2)
	if err != nil {
		t.Fatalf("drainDeferredNotes: %v", err)
	}
	if rep.Attempted != 1 || !slices.Equal(ex.keys(), []posting.Key{key}) {
		t.Fatalf("rep=%+v explained=%v, want Attempted=1 explained=[%s]", rep, ex.keys(), key)
	}
	rec, ok = w.led.Get(key)
	if !ok || rec.Status != posting.Explained || rec.Annotations[pipeline.AnnNotesDeferred] != "" {
		t.Fatalf("after healthy drain: status=%s defer=%q, want explained / empty", rec.Status, rec.Annotations[pipeline.AnnNotesDeferred])
	}
}

func TestPausedNotesDrainWithAndWithoutSpend(t *testing.T) {
	for _, withSpend := range []bool{true, false} {
		name := "without_spend"
		if withSpend {
			name = "with_spend"
		}
		t.Run(name, func(t *testing.T) {
			cfg := config.Default()
			cfg.AdvanceConcurrency = 1
			w, _ := openWired(t, cfg)

			at := now().Add(-24 * time.Hour)
			seedLedgerRecord(t, w.led, "gh:acme:paused-lo", posting.Scored, "55.0", pipeline.DeferPaused, at)
			seedLedgerRecord(t, w.led, "gh:acme:paused-hi", posting.Scored, "92.0", pipeline.DeferPaused, at)

			var capUSD *decide.DailyCap
			var spend decide.Spend
			if withSpend {
				capUSD = newNotesBudgetCap(t, w.stateDir, 1.00)
				spend = capUSD
			}
			ex := &recordingExplainer{spend: spend, costUSD: 0.01}
			runner := &pipeline.Runner{
				Ledger:    w.led,
				Explainer: ex,
				Funnel:    buildFunnel(cfg, false, capUSD, notesRelevance(cfg, w.stateDir, w.led.All, w.warnf)),
			}

			rep, err := w.drainDeferredNotes(context.Background(), runner)
			if err != nil {
				t.Fatalf("drainDeferredNotes: %v", err)
			}
			wantOrder := []posting.Key{"gh:acme:paused-hi", "gh:acme:paused-lo"}
			if rep.Attempted != 2 || !slices.Equal(ex.keys(), wantOrder) {
				t.Fatalf("rep=%+v explained=%v, want Attempted=2 order=%v", rep, ex.keys(), wantOrder)
			}
			for _, k := range wantOrder {
				rec, ok := w.led.Get(k)
				if !ok || rec.Status != posting.Explained || rec.Annotations[pipeline.AnnNotesDeferred] != "" {
					t.Fatalf("%s: status=%s defer=%q, want explained / empty", k, rec.Status, rec.Annotations[pipeline.AnnNotesDeferred])
				}
			}
		})
	}
}

func TestOrderNotesDrainKnownRelevanceBeforeUnknown(t *testing.T) {
	cfg := config.Default()
	w, _ := openWired(t, cfg)

	at := now().Add(-24 * time.Hour)
	unk := ledger.Record{
		Key:         "gh:acme:unk",
		Status:      posting.Scored,
		FirstSeen:   at,
		Posting:     posting.Posting{Key: "gh:acme:unk", Company: "Acme", Title: "Engineer", PostedAt: at},
		Annotations: map[string]string{pipeline.AnnNotesDeferred: pipeline.DeferRelevanceUnavailable},
	}
	lo := ledger.Record{
		Key:         "gh:acme:lo",
		Status:      posting.Scored,
		FirstSeen:   at,
		Posting:     posting.Posting{Key: "gh:acme:lo", Company: "Acme", Title: "Engineer", PostedAt: at},
		Annotations: map[string]string{ledger.AnnCoverage: "40", pipeline.AnnNotesDeferred: pipeline.DeferPaused},
	}
	hi := ledger.Record{
		Key:         "gh:acme:hi",
		Status:      posting.Scored,
		FirstSeen:   at,
		Posting:     posting.Posting{Key: "gh:acme:hi", Company: "Acme", Title: "Engineer", PostedAt: at},
		Annotations: map[string]string{ledger.AnnCoverage: "90", pipeline.AnnNotesDeferred: pipeline.DeferBudget},
	}
	todo := []ledger.Record{unk, lo, hi}
	w.orderNotesDrain(todo, todo)
	got := []posting.Key{todo[0].Key, todo[1].Key, todo[2].Key}
	want := []posting.Key{"gh:acme:hi", "gh:acme:lo", "gh:acme:unk"}
	if !slices.Equal(got, want) {
		t.Fatalf("orderNotesDrain = %v, want %v", got, want)
	}
}
