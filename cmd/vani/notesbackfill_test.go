package main

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/bharathvbcr/Vani/internal/config"
	"github.com/bharathvbcr/Vani/internal/ledger"
	"github.com/bharathvbcr/Vani/internal/pipeline"
	"github.com/bharathvbcr/Vani/internal/posting"
	"github.com/bharathvbcr/decide"
)

type stubBackfillExplainer struct {
	calls atomic.Int64
}

func (s *stubBackfillExplainer) Explain(_ context.Context, r ledger.Record) (string, error) {
	s.calls.Add(1)
	return "Backfilled fit note for " + r.Posting.Title, nil
}

func TestNotesBackfillPlanAndOrderingRespectDailyCapAndAvoidStarvation(t *testing.T) {
	dir := t.TempDir()
	budgetPath := filepath.Join(dir, "budget", notesBudgetFile)
	capUSD, err := decide.NewDailyCap(budgetPath, 0.25)
	if err != nil {
		t.Fatal(err)
	}
	l, err := ledger.Open(filepath.Join(dir, "ledger.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = l.Close() })

	ctx := context.Background()
	at := time.Date(2026, 10, 18, 15, 0, 0, 0, time.UTC)

	seed := func(id string, st posting.Status, firstSeen time.Time, ann map[string]string) posting.Key {
		k := posting.Key("gh:acme:" + id)
		p := posting.Posting{
			Key:         k,
			Company:     "Acme",
			Title:       "Engineer " + id,
			Location:    "Remote, US",
			URL:         "https://x.example/" + id,
			Description: "Distributed systems engineering role.",
		}
		if err := l.Append(ctx, ledger.Event{
			V: ledger.SchemaVersion, At: firstSeen, Key: k, Status: st, Posting: &p, Annotations: ann, Reason: "seed",
		}); err != nil {
			t.Fatal(err)
		}
		return k
	}

	// Build a real ledger with:
	// - 1 Digested DeferBudget role from yesterday
	// - 1 Scored DeferBudget role from yesterday
	// - 1 Scored DeferUnknownRelevance role
	// - 5 fresher Live postings (larger than AdvancePerRun=3 to test anti-starvation)
	digestedKey := seed("digested-top", posting.Digested, at.Add(-24*time.Hour), map[string]string{
		ledger.AnnRank:            "90",
		pipeline.AnnNotesDeferred: pipeline.DeferBudget,
	})
	scoredKey := seed("scored-top", posting.Scored, at.Add(-24*time.Hour), map[string]string{
		ledger.AnnRank:            "85",
		pipeline.AnnNotesDeferred: pipeline.DeferBudget,
	})
	unknownKey := seed("unknown-rel", posting.Scored, at.Add(-24*time.Hour), map[string]string{
		pipeline.AnnNotesDeferred: pipeline.DeferUnknownRelevance,
	})
	var liveKey posting.Key
	for i := 0; i < 5; i++ {
		k := seed("live-"+string(rune('a'+i)), posting.Live, at.Add(-time.Duration(i)*time.Minute), nil)
		if i == 0 {
			liveKey = k
		}
	}

	mustGet := func(k posting.Key) ledger.Record {
		t.Helper()
		r, ok := l.Get(k)
		if !ok {
			t.Fatalf("missing key %s", k)
		}
		return r
	}

	cfg := config.Default()
	cfg.AdvancePerRun = 3
	cfg.AdvanceConcurrency = 1
	w := &wired{cfg: cfg, stateDir: dir, led: l, warn: io.Discard}

	ex := &stubBackfillExplainer{}
	runner := &pipeline.Runner{
		Ledger:    l,
		Explainer: ex,
		Funnel: pipeline.Funnel{
			Notes: &pipeline.NotesGate{
				MinRelevance: 32,
				Relevance:    func(r ledger.Record) (float64, bool) { return 80, r.Key != unknownKey },
				Spend:        capUSD,
				SpendKey:     openRouterSpendKey,
			},
		},
	}

	// 1. Exhaust the notes budget: DeferBudget records must be excluded from selection
	//    and consume 0 advance slots; orderAdvance must demote them.
	if err := capUSD.Charge(ctx, openRouterSpendKey, 0.25); err != nil {
		t.Fatal(err)
	}
	planSpent := w.runAdvancePlan(ctx, runner)
	if planSpent.Select(mustGet(digestedKey)) {
		t.Fatal("spent budget: digested DeferBudget was selected")
	}
	if planSpent.Select(mustGet(scoredKey)) {
		t.Fatal("spent budget: scored DeferBudget was selected")
	}
	if !planSpent.Select(mustGet(liveKey)) {
		t.Fatal("spent budget: Live posting was not selected")
	}
	orderCheck := []ledger.Record{mustGet(digestedKey), mustGet(scoredKey), mustGet(liveKey)}
	orderAdvance(orderCheck, orderCheck, nil, withNotesBudget(false))
	if orderCheck[0].Key != liveKey {
		t.Fatalf("withNotesBudget(false) did not demote DeferBudget: first=%s", orderCheck[0].Key)
	}

	// 2. Corrupt jev-notes.json: must fail closed and exclude DeferBudget records.
	if err := os.WriteFile(budgetPath, []byte("not-json"), 0o600); err != nil {
		t.Fatal(err)
	}
	planCorrupt := w.runAdvancePlan(ctx, runner)
	if planCorrupt.Select(mustGet(digestedKey)) || planCorrupt.Select(mustGet(scoredKey)) {
		t.Fatal("corrupt budget: DeferBudget records were selected instead of failing closed")
	}

	// 3. Simulate UTC rollover (fresh empty budget file): DeferBudget records are
	//    selected, prioritized ahead of the 5 Live postings (even with Limit=3),
	//    backfilled without changing Digested status, and never re-digested.
	if err := os.Remove(budgetPath); err != nil {
		t.Fatal(err)
	}
	planReset := w.runAdvancePlan(ctx, runner)
	if !planReset.Select(mustGet(digestedKey)) {
		t.Fatal("reset budget: digested DeferBudget was not selected")
	}
	if !planReset.Select(mustGet(scoredKey)) {
		t.Fatal("reset budget: scored DeferBudget was not selected")
	}

	var (
		mu       sync.Mutex
		advanced []posting.Key
	)
	rep, err := pipeline.Advance(ctx, planReset, pipeline.AdvanceDeps{
		Records: l.All(),
		Advance: func(ctx context.Context, k posting.Key) error {
			mu.Lock()
			advanced = append(advanced, k)
			mu.Unlock()
			if r, ok := l.Get(k); ok && r.Status == posting.Live {
				return nil // skip triage in this focused test
			}
			return runner.Advance(ctx, k)
		},
		Runner: runner,
	})
	if err != nil {
		t.Fatalf("Advance after rollover failed: %v", err)
	}
	if rep.Attempted != 3 || len(advanced) != 3 {
		t.Fatalf("Attempted = %d (advanced=%v), want 3", rep.Attempted, advanced)
	}
	if ex.calls.Load() != 2 {
		t.Fatalf("explainer calls = %d, want 2 (digested-top + scored-top)", ex.calls.Load())
	}
	if got := mustGet(digestedKey); got.Status != posting.Digested || got.Annotations[pipeline.AnnNotesDeferred] != "" || !strings.Contains(got.Annotations[ledger.AnnExplanation], "Backfilled fit note") {
		t.Fatalf("digested-top after backfill: status=%s ann=%v", got.Status, got.Annotations)
	}
	if got := mustGet(scoredKey); got.Status != posting.Explained || got.Annotations[pipeline.AnnNotesDeferred] != "" || !strings.Contains(got.Annotations[ledger.AnnExplanation], "Backfilled fit note") {
		t.Fatalf("scored-top after backfill: status=%s ann=%v", got.Status, got.Annotations)
	}

	// Publishing a digest after backfill must list scored-top (now Explained) and
	// must NOT re-list digested-top (already Digested).
	md := w4aPublishDigest(t, l)
	if w4aListed(md, "digested-top") {
		t.Errorf("digested-top was duplicated in digest after backfill:\n%s", md)
	}
	if !w4aListed(md, "scored-top") {
		t.Errorf("scored-top was missing from digest after backfill:\n%s", md)
	}
}
