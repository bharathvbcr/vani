package main

import (
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/bharathvbcr/Vani/internal/config"
	"github.com/bharathvbcr/Vani/internal/digest"
	"github.com/bharathvbcr/Vani/internal/ledger"
	"github.com/bharathvbcr/Vani/internal/marks"
	"github.com/bharathvbcr/Vani/internal/pipeline"
	"github.com/bharathvbcr/Vani/internal/posting"
	"github.com/bharathvbcr/Vani/internal/sources"
)

func TestStalePrefixesNoTruncationOver20Boards(t *testing.T) {
	at := time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)
	oldOK := at.Add(-48 * time.Hour)
	doc := boardHealthDoc{Version: boardHealthVersion, Updated: at, Boards: map[string]boardHealthRec{}}
	var watchlist []sources.Board
	for i := 0; i < 25; i++ {
		tok := fmt.Sprintf("board-%02d", i)
		b := sources.Board{ATS: posting.Greenhouse, Token: tok, Company: fmt.Sprintf("Co %02d", i)}
		watchlist = append(watchlist, b)
		doc.Boards[boardHealthKey(string(b.ATS), b.Token)] = boardHealthRec{
			LastOK:    oldOK,
			FailSince: at.Add(-40 * time.Hour),
			Fails:     3,
			Outcome:   boardFailed,
		}
	}

	// Display helper still truncates at maxStaleListed (20), while total count is 25.
	listed, total := staleOf(doc, watchlist, at)
	if len(listed) != maxStaleListed || total != 25 {
		t.Fatalf("staleOf = %d/%d, want %d/25", len(listed), total, maxStaleListed)
	}

	// Visibility prefix set must NOT truncate.
	prefixes := stalePrefixesOf(doc, watchlist, at)
	if len(prefixes) != 25 {
		t.Fatalf("stalePrefixesOf returned %d prefixes, want 25", len(prefixes))
	}
	for _, b := range watchlist {
		if !prefixes[b.KeyPrefix()] {
			t.Fatalf("missing stale prefix %q", b.KeyPrefix())
		}
	}

	// Also verify round-trip through boards/health.json on disk.
	dir := t.TempDir()
	if err := saveBoardHealth(boardHealthPath(dir), doc); err != nil {
		t.Fatalf("saveBoardHealth: %v", err)
	}
	fromDisk := readStaleBoardPrefixes(dir, watchlist, at)
	if len(fromDisk) != 25 {
		t.Fatalf("readStaleBoardPrefixes returned %d prefixes, want 25", len(fromDisk))
	}
}

func TestReadStaleBoardPrefixesMissingOrCorruptFailsSafe(t *testing.T) {
	at := time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)
	wl := []sources.Board{{ATS: posting.Greenhouse, Token: "acme"}}

	// Missing health file.
	if got := readStaleBoardPrefixes(t.TempDir(), wl, at); len(got) != 0 {
		t.Fatalf("missing file returned %v, want nil/empty", got)
	}
	// Empty state dir.
	if got := readStaleBoardPrefixes("", wl, at); len(got) != 0 {
		t.Fatalf("empty stateDir returned %v, want nil/empty", got)
	}
	// Corrupt health file.
	dir := t.TempDir()
	p := boardHealthPath(dir)
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte("{not-json"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := readStaleBoardPrefixes(dir, wl, at); len(got) != 0 {
		t.Fatalf("corrupt file returned %v, want nil/empty", got)
	}
}

func TestAdvancePlanGatesKindRunAndKindInbox(t *testing.T) {
	oldNow := now
	fixed := time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)
	now = func() time.Time { return fixed }
	t.Cleanup(func() { now = oldNow })

	dir := t.TempDir()
	staleBoard := sources.Board{ATS: posting.SmartRecruiters, Token: "ServiceNow"}
	doc := boardHealthDoc{
		Version: boardHealthVersion,
		Updated: fixed,
		Boards: map[string]boardHealthRec{
			boardHealthKey(string(staleBoard.ATS), staleBoard.Token): {
				LastOK: fixed.Add(-48 * time.Hour), Fails: 2, Outcome: boardFailed,
			},
		},
	}
	if err := saveBoardHealth(boardHealthPath(dir), doc); err != nil {
		t.Fatal(err)
	}

	w := &wired{
		stateDir: dir,
		cfg: config.Config{
			Watchlist: []sources.Board{staleBoard, {ATS: posting.Greenhouse, Token: "ok"}},
		},
		warn: io.Discard,
	}

	recs := []ledger.Record{
		{Key: "gh:ok:1", Status: posting.Live, FirstSeen: fixed, LastEvent: fixed},
		{Key: "sr:servicenow:1", Status: posting.Live, FirstSeen: fixed, LastEvent: fixed},
		{Key: "gh:ok:2", Status: posting.Live, MissedRuns: 1},
		{Key: "pg:indeed-scrape:old", Status: posting.Live, FirstSeen: fixed.Add(-20 * 24 * time.Hour), LastEvent: fixed.Add(-20 * 24 * time.Hour)},
	}

	for _, kind := range []advanceKind{kindRun, kindInbox} {
		plan := w.advancePlan(kind, pipeline.DropPolicy{}, nil)
		if plan.Visibility == nil {
			t.Fatalf("kind %d: Visibility is nil", kind)
		}
		var advanced []posting.Key
		rep, err := pipeline.Advance(context.Background(), plan, pipeline.AdvanceDeps{
			Records: recs,
			Advance: func(_ context.Context, k posting.Key) error {
				advanced = append(advanced, k)
				return nil
			},
		})
		if err != nil {
			t.Fatalf("kind %d: Advance error: %v", kind, err)
		}
		if len(advanced) != 1 || advanced[0] != "gh:ok:1" {
			t.Fatalf("kind %d: advanced = %v, want [gh:ok:1]", kind, advanced)
		}
		if rep.Eligible != 1 || rep.Paused != 3 || rep.PausedLive != 3 {
			t.Fatalf("kind %d: report = %+v, want eligible=1 paused=3 pausedLive=3", kind, rep)
		}
	}
}

func TestPublishDigestExcludesPausedFromFooterCountsAndSurfaces(t *testing.T) {
	oldNow := now
	fixed := time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)
	now = func() time.Time { return fixed }
	t.Cleanup(func() { now = oldNow })

	dir := t.TempDir()
	l := &memLedger{recs: map[posting.Key]*ledger.Record{
		"gh:ok:live": {
			Key: "gh:ok:live", Status: posting.Live, FirstSeen: fixed, LastEvent: fixed,
			Posting: posting.Posting{Key: "gh:ok:live", Company: "OkCo", Title: "Active Live", URL: "https://example.com/1"},
		},
		"sr:servicenow:live": {
			Key: "sr:servicenow:live", Status: posting.Live, FirstSeen: fixed, LastEvent: fixed,
			Posting: posting.Posting{Key: "sr:servicenow:live", Company: "ServiceNow", Title: "Stale Live", URL: "https://example.com/2"},
		},
		"sr:servicenow:scored": {
			Key: "sr:servicenow:scored", Status: posting.Scored, FirstSeen: fixed, LastEvent: fixed,
			Annotations: map[string]string{pipeline.AnnNotesDeferred: pipeline.DeferBudget},
			Posting:     posting.Posting{Key: "sr:servicenow:scored", Company: "ServiceNow", Title: "Stale Scored", URL: "https://example.com/3"},
		},
		"sr:servicenow:saved": {
			Key: "sr:servicenow:saved", Status: posting.Digested, FirstSeen: fixed.Add(-48 * time.Hour), LastEvent: fixed.Add(-48 * time.Hour),
			Posting: posting.Posting{Key: "sr:servicenow:saved", Company: "ServiceNow", Title: "Saved Stale", URL: "https://example.com/4"},
		},
	}}
	if _, err := marks.SetMark(marks.Dir(dir), "sr:servicenow:saved", marks.Saved, fixed); err != nil {
		t.Fatal(err)
	}

	e := &env{stateDir: dir, stdout: io.Discard, stderr: io.Discard}
	app := &App{
		Ledger: l,
		RunReport: func() runDetail {
			return runDetail{Boards: &boardsReport{
				stalePrefixes: map[string]bool{"sr:servicenow:": true},
			}}
		},
	}
	pub, err := e.publishDigest(context.Background(), app, fixed, time.UTC, digest.Options{TopOpen: 10})
	if err != nil {
		t.Fatalf("publishDigest: %v", err)
	}
	raw, err := os.ReadFile(pub.path)
	if err != nil {
		t.Fatal(err)
	}
	md := string(raw)
	if !strings.Contains(md, "Awaiting triage: 1 ") {
		t.Fatalf("expected only 1 active Live awaiting triage, got:\n%s", md)
	}
	if strings.Contains(md, "Notes deferred:") {
		t.Fatalf("paused Scored role must not be counted in Notes deferred:\n%s", md)
	}
	if !strings.Contains(md, "Saved Stale at ServiceNow: <https://example.com/4> (unverified: board stale)") {
		t.Fatalf("saved stale role missing inline label:\n%s", md)
	}
	if !strings.Contains(md, "Paused (unverified): 3 open role(s) (3 on stale boards)") {
		t.Fatalf("missing paused footer summary:\n%s", md)
	}
}

func TestStalePrefixesOfEmptyReturnsNonNilAndSkipsDiskFallback(t *testing.T) {
	at := time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)
	b := sources.Board{ATS: posting.SmartRecruiters, Token: "ServiceNow", Company: "ServiceNow"}
	wl := []sources.Board{b}

	// Zero stale boards: stalePrefixesOf must return a non-nil empty map.
	freshDoc := boardHealthDoc{
		Version: boardHealthVersion,
		Updated: at,
		Boards: map[string]boardHealthRec{
			boardHealthKey(string(b.ATS), b.Token): {
				LastOK:  at,
				Outcome: boardRead,
			},
		},
	}
	got := stalePrefixesOf(freshDoc, wl, at)
	if got == nil {
		t.Fatal("stalePrefixesOf returned nil for zero stale boards, want non-nil empty map")
	}
	if len(got) != 0 {
		t.Fatalf("stalePrefixesOf returned %v, want empty map", got)
	}

	// Disk still holds stale health.json (simulating a saveBoardHealth failure
	// after the board recovered in memory).
	dir := t.TempDir()
	staleDoc := boardHealthDoc{
		Version: boardHealthVersion,
		Updated: at.Add(-48 * time.Hour),
		Boards: map[string]boardHealthRec{
			boardHealthKey(string(b.ATS), b.Token): {
				LastOK:    at.Add(-48 * time.Hour),
				FailSince: at.Add(-40 * time.Hour),
				Fails:     3,
				Outcome:   boardFailed,
			},
		},
	}
	if err := saveBoardHealth(boardHealthPath(dir), staleDoc); err != nil {
		t.Fatalf("saveBoardHealth: %v", err)
	}

	// When board health was computed this run (non-nil empty stalePrefixes),
	// visibilityOptions must NOT fall back to the stale on-disk health.json.
	w := &wired{
		stateDir: dir,
		cfg:      config.Config{Watchlist: wl},
		boards:   &boardsReport{stalePrefixes: got},
		warn:     io.Discard,
	}
	vis := w.visibilityOptions(at)
	if len(vis.StaleBoards) != 0 {
		t.Fatalf("visibilityOptions fell back to stale disk health: StaleBoards = %v, want empty", vis.StaleBoards)
	}

	// Contrast: when board health was never computed (w.boards == nil or
	// stalePrefixes == nil), visibilityOptions falls back to on-disk health.json.
	wNoHealth := &wired{
		stateDir: dir,
		cfg:      config.Config{Watchlist: wl},
		warn:     io.Discard,
	}
	visFallback := wNoHealth.visibilityOptions(at)
	if !visFallback.StaleBoards[b.KeyPrefix()] {
		t.Fatalf("expected disk fallback when health not computed, got StaleBoards = %v", visFallback.StaleBoards)
	}
}

