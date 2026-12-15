package main

import (
	"bytes"
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/bharathvbcr/Vani/internal/config"
	"github.com/bharathvbcr/Vani/internal/ledger"
	"github.com/bharathvbcr/Vani/internal/pipeline"
	"github.com/bharathvbcr/Vani/internal/posting"
	"github.com/bharathvbcr/Vani/internal/sources"
)

func TestDroppedLivenessEndToEndRunReconcilerAndDigestOptions(t *testing.T) {
	ctx := context.Background()
	l := newTestLedger(t)
	board := sources.Board{ATS: posting.Greenhouse, Token: "acme", Company: "Acme"}
	day0 := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)

	openPost := posting.Posting{
		Key: "gh:acme:open1", ATS: posting.Greenhouse, Company: "Acme",
		Title: "Staff Engineer", Description: "Build Go systems", PostedAt: day0,
	}
	dropPost := posting.Posting{
		Key: "gh:acme:drop1", ATS: posting.Greenhouse, Company: "Acme",
		Title: "Sales Manager", Description: "Enterprise sales", PostedAt: day0,
	}
	for _, p := range []posting.Posting{openPost, dropPost} {
		if err := l.Append(ctx, ledger.Event{V: ledger.SchemaVersion, At: day0, SeenAt: day0, Key: p.Key, Status: posting.Live, Posting: &p}); err != nil {
			t.Fatal(err)
		}
	}
	if err := l.Append(ctx, ledger.Event{V: ledger.SchemaVersion, At: day0, Key: dropPost.Key, Status: posting.Dropped, Reason: "title drop"}); err != nil {
		t.Fatal(err)
	}

	stateDir := t.TempDir()
	cfg := config.Default()
	cfg.Watchlist = []sources.Board{board}
	w := &wired{cfg: cfg, stateDir: stateDir, led: l, warn: &bytes.Buffer{}, live: &liveNote{}}

	reconcileRun := func(listed []posting.Posting, at time.Time) {
		t.Helper()
		rec, finish, err := w.runReconciler(nil, at)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := rec.Reconcile(ctx, board, listed, at); err != nil {
			finish()
			t.Fatal(err)
		}
		finish()
	}

	// Day 1: first clean full miss -> not yet Gone in digestOptions.
	day1 := day0.Add(24 * time.Hour)
	reconcileRun([]posting.Posting{openPost}, day1)
	opts1, _ := digestOptions(cfg, stateDir)
	if len(opts1.DroppedAbsent) != 0 {
		t.Fatalf("day 1 DroppedAbsent = %v, want empty", opts1.DroppedAbsent)
	}

	// Day 2: second clean full miss past OrdinaryHold -> Gone in digestOptions.
	day2 := day1.Add(24 * time.Hour)
	reconcileRun([]posting.Posting{openPost}, day2)
	opts2, _ := digestOptions(cfg, stateDir)
	if !opts2.DroppedAbsent[dropPost.Key] || len(opts2.DroppedAbsent) != 1 {
		t.Fatalf("day 2 DroppedAbsent = %v, want [%s]", opts2.DroppedAbsent, dropPost.Key)
	}

	// Daily drop counts: day0 has 1 drop, day1 and day2 have 0 (no ledger events written).
	if c := countsFor(l.All(), nil, day0, time.UTC); c.Dropped != 1 {
		t.Fatalf("day 0 countsFor.Dropped = %d, want 1", c.Dropped)
	}
	if c := countsFor(l.All(), nil, day1, time.UTC); c.Dropped != 0 {
		t.Fatalf("day 1 countsFor.Dropped = %d, want 0", c.Dropped)
	}
	if c := countsFor(l.All(), nil, day2, time.UTC); c.Dropped != 0 {
		t.Fatalf("day 2 countsFor.Dropped = %d, want 0", c.Dropped)
	}

	// Day 3: dropped role reappears -> cleared from sidecar and digestOptions.
	day3 := day2.Add(24 * time.Hour)
	reconcileRun([]posting.Posting{openPost, dropPost}, day3)
	opts3, _ := digestOptions(cfg, stateDir)
	if len(opts3.DroppedAbsent) != 0 {
		t.Fatalf("day 3 DroppedAbsent = %v, want empty after reappearance", opts3.DroppedAbsent)
	}

	// Unwatched board pruning during runReconciler.
	path := filepath.Join(stateDir, pipeline.DroppedLivenessFile)
	dl := pipeline.NewDroppedLiveness()
	dl.Items["gh:removed:99"] = pipeline.DroppedMiss{Misses: 2, FirstMissed: day0, Gone: true}
	if err := dl.Save(path, day3); err != nil {
		t.Fatal(err)
	}
	reconcileRun([]posting.Posting{openPost, dropPost}, day3.Add(time.Hour))
	after, err := pipeline.LoadDroppedLiveness(path)
	if err != nil {
		t.Fatal(err)
	}
	if after.Len() != 0 {
		t.Fatalf("unwatched entry was not pruned: %+v", after.Items)
	}
}
