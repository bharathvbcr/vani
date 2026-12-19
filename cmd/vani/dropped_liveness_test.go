package main

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/bharathvbcr/Vani/internal/config"
	"github.com/bharathvbcr/Vani/internal/digest"
	"github.com/bharathvbcr/Vani/internal/ledger"
	"github.com/bharathvbcr/Vani/internal/pipeline"
	"github.com/bharathvbcr/Vani/internal/posting"
	"github.com/bharathvbcr/Vani/internal/sources"
)

func TestDroppedLivenessReplayEndToEndInCmdVani(t *testing.T) {
	oldNow := now
	t0 := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	curNow := t0
	now = func() time.Time { return curNow }
	t.Cleanup(func() { now = oldNow })

	ctx := context.Background()
	stateDir := t.TempDir()
	b := sources.Board{ATS: posting.Greenhouse, Token: "acme", Company: "Acme"}
	cfg := config.Config{Watchlist: []sources.Board{b}}

	led, err := ledger.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	openKey := posting.Key("gh:acme:open1")
	goneDrop := posting.Key("gh:acme:drop-gone")
	liveDrop := posting.Key("gh:acme:drop-live")

	appendRec := func(k posting.Key, title string, drop bool) {
		p := posting.Posting{Key: k, ATS: b.ATS, Title: title, Company: "Acme", URL: "https://example.com/" + string(k), Description: "desc " + string(k), PostedAt: t0}
		if err := led.Append(ctx, ledger.Event{V: ledger.SchemaVersion, At: t0, SeenAt: t0, Key: k, Status: posting.Live, Posting: &p, Reason: "new"}); err != nil {
			t.Fatal(err)
		}
		if drop {
			if err := led.Append(ctx, ledger.Event{V: ledger.SchemaVersion, At: t0.Add(time.Minute), Key: k, Status: posting.Dropped,
				Annotations: map[string]string{"triage.backend": pipeline.TitleBackend, "triage.role_fit": "mismatch_domain"}, Reason: "title drop"}); err != nil {
				t.Fatal(err)
			}
		}
	}
	appendRec(openKey, "Software Engineer", false)
	appendRec(goneDrop, "Account Executive", true)
	appendRec(liveDrop, "Sales Director", true)

	w := &wired{stateDir: stateDir, cfg: cfg, led: led, warn: io.Discard}
	listed := []posting.Posting{
		{Key: openKey, ATS: b.ATS, Title: "Software Engineer", Company: "Acme", URL: "https://example.com/open1", Description: "desc " + string(openKey), PostedAt: t0},
		{Key: liveDrop, ATS: b.ATS, Title: "Sales Director", Company: "Acme", URL: "https://example.com/drop-live", Description: "desc " + string(liveDrop), PostedAt: t0},
	}

	// Run 1 at t0+2h: first miss for goneDrop.
	curNow = t0.Add(2 * time.Hour)
	rec1, finish1, err := w.runReconciler(nil, curNow)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := rec1.Reconcile(ctx, b, listed, curNow); err != nil {
		t.Fatal(err)
	}
	finish1()

	// Run 2 at t0+26h: past OrdinaryHold -> goneDrop marked absent in sidecar.
	curNow = t0.Add(26 * time.Hour)
	rec2, finish2, err := w.runReconciler(nil, curNow)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := rec2.Reconcile(ctx, b, listed, curNow); err != nil {
		t.Fatal(err)
	}
	finish2()

	// Daily drop count on t0 must still be 2 (LastEvent preserved).
	if c := countsFor(led.All(), nil, t0, time.UTC); c.Dropped != 2 {
		t.Fatalf("countsFor(t0).Dropped = %d, want 2", c.Dropped)
	}
	if c := countsFor(led.All(), nil, curNow, time.UTC); c.Dropped != 0 {
		t.Fatalf("countsFor(t0+26h).Dropped = %d, want 0", c.Dropped)
	}

	// digestOptions reads AbsentDropped from stateDir and excludes goneDrop from explore:dropped.
	dopts, _ := digestOptions(cfg, stateDir)
	dopts.ExploreDropped = 10
	if !dopts.AbsentDropped[goneDrop] || dopts.AbsentDropped[liveDrop] {
		t.Fatalf("digestOptions.AbsentDropped = %v, want only %s", dopts.AbsentDropped, goneDrop)
	}
	_, _, shown := digest.RenderShown(led.All(), nil, curNow, digest.Counts{}, dopts)
	var exploreDropped []posting.Key
	for _, s := range shown {
		if s.Section == digest.SectionExplore && s.Source == digest.ExploreSourceDropped {
			exploreDropped = append(exploreDropped, s.Key)
		}
	}
	if len(exploreDropped) != 1 || exploreDropped[0] != liveDrop {
		t.Fatalf("explore:dropped = %v, want only [%s]", exploreDropped, liveDrop)
	}

	// Run 3 at t0+50h: re-sighting goneDrop clears it from the sidecar.
	curNow = t0.Add(50 * time.Hour)
	rec3, finish3, err := w.runReconciler(nil, curNow)
	if err != nil {
		t.Fatal(err)
	}
	listedAll := append(listed, posting.Posting{Key: goneDrop, ATS: b.ATS, Title: "Account Executive", Company: "Acme", URL: "https://example.com/drop-gone", Description: "desc " + string(goneDrop), PostedAt: t0})
	if _, err := rec3.Reconcile(ctx, b, listedAll, curNow); err != nil {
		t.Fatal(err)
	}
	finish3()

	if got := readAbsentDropped(stateDir); len(got) != 0 {
		t.Fatalf("after resight readAbsentDropped = %v, want empty", got)
	}
}

func TestReadAbsentDroppedMissingOrCorruptFailsSafe(t *testing.T) {
	if got := readAbsentDropped(""); got != nil {
		t.Fatalf("empty stateDir = %v, want nil", got)
	}
	if got := readAbsentDropped(t.TempDir()); got != nil {
		t.Fatalf("missing sidecar = %v, want nil", got)
	}
	dir := t.TempDir()
	p := filepath.Join(dir, pipeline.DroppedLivenessFile)
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte("{corrupt"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := readAbsentDropped(dir); got != nil {
		t.Fatalf("corrupt sidecar = %v, want nil", got)
	}
}
