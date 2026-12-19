package main

import (
	"context"
	"errors"
	"io"
	"sync"
	"testing"
	"time"

	"github.com/bharathvbcr/Vani/internal/config"
	"github.com/bharathvbcr/Vani/internal/ledger"
	"github.com/bharathvbcr/Vani/internal/marks"
	"github.com/bharathvbcr/Vani/internal/pipeline"
	"github.com/bharathvbcr/Vani/internal/posting"
	"github.com/bharathvbcr/Vani/internal/sources"
	"github.com/bharathvbcr/decide"
)

type spyTriager struct {
	mu    sync.Mutex
	calls []posting.Key
}

func (s *spyTriager) Triage(_ context.Context, p posting.Posting) (decide.Answer, error) {
	s.mu.Lock()
	s.calls = append(s.calls, p.Key)
	s.mu.Unlock()
	return decide.Answer{
		Backend: "d1-ultra",
		Slots: map[string]decide.SlotReading{
			"role_fit": {Reading: decide.Answered, Value: "strong_fit", Jev: &decide.JevCalib{Probability: 0.9}},
		},
	}, nil
}

type spyExplainer struct {
	mu    sync.Mutex
	calls []posting.Key
}

func (s *spyExplainer) Explain(_ context.Context, r ledger.Record) (string, error) {
	s.mu.Lock()
	s.calls = append(s.calls, r.Key)
	s.mu.Unlock()
	return "good role", nil
}

func TestAdvancePlanAgeGatingAndAgeNeutralExemption(t *testing.T) {
	oldNow := now
	fixed := time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)
	now = func() time.Time { return fixed }
	t.Cleanup(func() { now = oldNow })

	oldAt := fixed.Add(-60 * 24 * time.Hour)
	freshAt := fixed.Add(-5 * 24 * time.Hour)

	stateDir := t.TempDir()
	l, err := ledger.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	board := sources.Board{ATS: posting.Greenhouse, Token: "acme", Company: "Acme"}
	mkPost := func(id, company string, posted time.Time) posting.Posting {
		k := posting.Key("gh:acme:" + id)
		return posting.Posting{
			Key:         k,
			ATS:         posting.Greenhouse,
			Company:     company,
			Title:       "ML Engineer " + id,
			Location:    "Austin, TX",
			URL:         "https://boards.greenhouse.io/acme/jobs/" + id,
			Description: "Build and operate ML inference systems in Go at scale.",
			PostedAt:    posted,
		}
	}
	staleNonNeutral := mkPost("stale-non-neutral", "Acme", oldAt)
	neutralUndated := mkPost("neutral-undated", "Google", time.Time{})
	neutralDated := mkPost("neutral-dated", "Google", oldAt)
	freshPost := mkPost("fresh", "Acme", freshAt)

	ctx := context.Background()
	if _, err := pipeline.Reconcile(ctx, l, board, []posting.Posting{staleNonNeutral, neutralUndated, neutralDated}, oldAt); err != nil {
		t.Fatal(err)
	}
	if _, err := pipeline.Reconcile(ctx, l, board, []posting.Posting{staleNonNeutral, neutralUndated, neutralDated, freshPost}, freshAt); err != nil {
		t.Fatal(err)
	}

	cfg := config.Default()
	cfg.Watchlist = []sources.Board{board}
	cfg.AgeNeutralCompanies = []string{"Google"}

	w := &wired{stateDir: stateDir, cfg: cfg, led: l, warn: io.Discard}
	tr := &spyTriager{}
	ex := &spyExplainer{}
	runner := &pipeline.Runner{
		Ledger:      l,
		Triager:     tr,
		Explainer:   ex,
		SkipScoring: true,
		Now:         func() time.Time { return fixed },
	}

	plan := w.advancePlan(kindRun, pipeline.DropPolicy{}, nil)
	plan.Workers = 1
	rep, err := pipeline.Advance(ctx, plan, pipeline.AdvanceDeps{
		Records: l.All(),
		Advance: runner.Advance,
		Runner:  runner,
	})
	if err != nil {
		t.Fatalf("Advance error: %v", err)
	}
	if rep.Eligible != 2 || rep.Attempted != 2 || rep.Paused != 2 || rep.PausedLive != 2 {
		t.Fatalf("report = %+v, want eligible=2 attempted=2 paused=2 pausedLive=2", rep)
	}
	if len(tr.calls) != 2 || len(ex.calls) != 2 {
		t.Fatalf("triage calls=%v explain calls=%v, want 2 each (neutralUndated + fresh)", tr.calls, ex.calls)
	}
	for _, k := range []posting.Key{staleNonNeutral.Key, neutralDated.Key} {
		rec, ok := l.Get(k)
		if !ok || rec.Status != posting.Live {
			t.Fatalf("%s status = %v (ok=%v), want Live (paused, not dropped)", k, rec.Status, ok)
		}
	}
	for _, k := range []posting.Key{neutralUndated.Key, freshPost.Key} {
		rec, ok := l.Get(k)
		if !ok || rec.Status != posting.Explained {
			t.Fatalf("%s status = %v (ok=%v), want Explained", k, rec.Status, ok)
		}
	}
}

func TestNotesGateSkipsZeroRelevanceSignalsTerminally(t *testing.T) {
	ctx := context.Background()
	fixed := time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)

	l, err := ledger.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	board := sources.Board{ATS: posting.Greenhouse, Token: "acme", Company: "Acme"}
	k := posting.Key("gh:acme:zero-signal")
	p := posting.Posting{
		Key:         k,
		ATS:         posting.Greenhouse,
		Company:     "Acme",
		Title:       "Software Engineer",
		Location:    "Austin, TX",
		URL:         "https://boards.greenhouse.io/acme/jobs/zero-signal",
		Description: "Build and maintain internal tools and backend services at scale.",
		PostedAt:    fixed.Add(-24 * time.Hour),
	}
	if _, err := pipeline.Reconcile(ctx, l, board, []posting.Posting{p}, fixed); err != nil {
		t.Fatal(err)
	}
	if err := l.Append(ctx, ledger.Event{
		V:           1,
		At:          fixed.Add(time.Minute),
		Key:         k,
		Status:      posting.Scored,
		Reason:      "scored without signals",
		Annotations: map[string]string{pipeline.AnnNotesDeferred: pipeline.DeferUnknownRelevance},
	}); err != nil {
		t.Fatal(err)
	}

	cfg := config.Default() // no target summary; record has no coverage/fit/semantic -> RelevanceKnown == 0
	stateDir := t.TempDir()
	ex := &spyExplainer{}
	runner := &pipeline.Runner{
		Ledger:      l,
		Explainer:   ex,
		SkipScoring: true,
		Now:         func() time.Time { return fixed.Add(2 * time.Minute) },
		Funnel:      buildFunnel(cfg, false, nil, notesRelevance(cfg, stateDir, l.All, func(string, ...any) {})),
	}

	// Run 1: healthy RankContext with RelevanceKnown == 0 must skip notes terminally.
	rep1, err := pipeline.Advance(ctx, pipeline.AdvancePlan{
		Limit:      10,
		Workers:    1,
		FillFunnel: true,
	}, pipeline.AdvanceDeps{
		Records: l.All(),
		Advance: runner.Advance,
		Runner:  runner,
	})
	if err != nil {
		t.Fatalf("run 1 Advance error: %v", err)
	}
	if len(ex.calls) != 0 {
		t.Fatalf("explainer called %d times, want 0", len(ex.calls))
	}
	got, ok := l.Get(k)
	if !ok {
		t.Fatal("record missing")
	}
	if got.Status != posting.Explained {
		t.Fatalf("status = %s, want Explained (ann=%v)", got.Status, got.Annotations)
	}
	if got.Annotations[pipeline.AnnNotesSkipped] == "" {
		t.Fatalf("AnnNotesSkipped is empty, want non-empty reason (ann=%v)", got.Annotations)
	}
	if got.Annotations[pipeline.AnnNotesDeferred] != "" {
		t.Fatalf("AnnNotesDeferred = %q, want cleared", got.Annotations[pipeline.AnnNotesDeferred])
	}
	if rep1.Notes.UnknownRelevance != 0 {
		t.Fatalf("UnknownRelevance = %d, want 0 for healthy zero-signal row", rep1.Notes.UnknownRelevance)
	}

	// Run 2: record must not re-enter Advance.
	rep2, err := pipeline.Advance(ctx, pipeline.AdvancePlan{
		Limit:   10,
		Workers: 1,
	}, pipeline.AdvanceDeps{
		Records: l.All(),
		Advance: runner.Advance,
		Runner:  runner,
	})
	if err != nil {
		t.Fatalf("run 2 Advance error: %v", err)
	}
	if rep2.Eligible != 0 || rep2.Attempted != 0 {
		t.Fatalf("run 2 re-entered Advance: eligible=%d attempted=%d", rep2.Eligible, rep2.Attempted)
	}
	if rep1.Notes.NoSignals != 1 {
		t.Fatalf("run 1 Notes.NoSignals = %d, want 1", rep1.Notes.NoSignals)
	}
}

func TestNotesGateDefersWhenRankContextFailsToLoad(t *testing.T) {
	oldBuilder := buildNotesInsight
	buildNotesInsight = func(config.Config, error, string, float64, ledger.Snapshot, map[posting.Key]marks.Entry) (*insight, error) {
		return nil, errors.New("vocab corrupt")
	}
	t.Cleanup(func() { buildNotesInsight = oldBuilder })

	ctx := context.Background()
	fixed := time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)

	l, err := ledger.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	board := sources.Board{ATS: posting.Greenhouse, Token: "acme", Company: "Acme"}
	k := posting.Key("gh:acme:rc-fail")
	p := posting.Posting{
		Key:         k,
		ATS:         posting.Greenhouse,
		Company:     "Acme",
		Title:       "Software Engineer",
		Location:    "Austin, TX",
		URL:         "https://boards.greenhouse.io/acme/jobs/rc-fail",
		Description: "Build and maintain backend services in Go at scale.",
		PostedAt:    fixed.Add(-24 * time.Hour),
	}
	if _, err := pipeline.Reconcile(ctx, l, board, []posting.Posting{p}, fixed); err != nil {
		t.Fatal(err)
	}
	if err := l.Append(ctx, ledger.Event{
		V:      1,
		At:     fixed.Add(time.Minute),
		Key:    k,
		Status: posting.Scored,
		Reason: "scored",
		Annotations: map[string]string{
			ledger.AnnRank:     "80",
			ledger.AnnCoverage: "80",
		},
	}); err != nil {
		t.Fatal(err)
	}

	cfg := config.Default()
	ex := &spyExplainer{}
	runner := &pipeline.Runner{
		Ledger:      l,
		Explainer:   ex,
		SkipScoring: true,
		Now:         func() time.Time { return fixed.Add(2 * time.Minute) },
		Funnel:      buildFunnel(cfg, false, nil, notesRelevance(cfg, t.TempDir(), l.All, func(string, ...any) {})),
	}

	rep, err := pipeline.Advance(ctx, pipeline.AdvancePlan{
		Limit:      10,
		Workers:    1,
		FillFunnel: true,
	}, pipeline.AdvanceDeps{
		Records: l.All(),
		Advance: runner.Advance,
		Runner:  runner,
	})
	if err != nil {
		t.Fatalf("Advance error: %v", err)
	}
	if len(ex.calls) != 0 {
		t.Fatalf("explainer called %d times, want 0", len(ex.calls))
	}
	got, ok := l.Get(k)
	if !ok {
		t.Fatal("record missing")
	}
	if got.Status != posting.Scored {
		t.Fatalf("status = %s, want Scored", got.Status)
	}
	if got.Annotations[pipeline.AnnNotesDeferred] != pipeline.DeferUnknownRelevance {
		t.Fatalf("AnnNotesDeferred = %q, want %q", got.Annotations[pipeline.AnnNotesDeferred], pipeline.DeferUnknownRelevance)
	}
	if got.Annotations[pipeline.AnnNotesSkipped] != "" {
		t.Fatalf("AnnNotesSkipped = %q, want empty", got.Annotations[pipeline.AnnNotesSkipped])
	}
	if rep.Notes.UnknownRelevance != 1 || rep.Notes.NoSignals != 0 {
		t.Fatalf("NotesCounts = %+v, want UnknownRelevance=1 NoSignals=0", rep.Notes)
	}
}
