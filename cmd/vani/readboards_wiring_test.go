package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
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
	"github.com/bharathvbcr/Vani/internal/sources/adzuna"
	"github.com/bharathvbcr/Vani/internal/sources/dice"
	"github.com/bharathvbcr/Vani/internal/sources/page"
	"github.com/bharathvbcr/Vani/internal/sources/remoteok"
	"github.com/bharathvbcr/Vani/internal/sources/srctest"
	"github.com/bharathvbcr/Vani/internal/sources/ziprecruiter"
)

func TestAllAdaptersDeclareCapabilities(t *testing.T) {
	d := srctest.New(nil)
	srcs := apiSources(d)
	srcs[posting.Page] = page.New(nil, page.ProxyInfo{})

	wantWindowed := map[posting.ATS]bool{
		posting.RemoteOK:     true,
		posting.ZipRecruiter: true,
		posting.Dice:         true,
		posting.Adzuna:       true,
	}

	for ats, s := range srcs {
		cap, ok := sources.CapabilitiesOf(s)
		if !ok {
			t.Fatalf("adapter %s does not implement sources.Capable", ats)
		}
		if cap.UnknownBoard == "" {
			t.Fatalf("adapter %s declared empty UnknownBoard capability", ats)
		}
		switch ats {
		case posting.SmartRecruiters:
			if cap.UnknownBoard != sources.UnknownBoardEmpty200 {
				t.Fatalf("smartrecruiters UnknownBoard = %q, want %q", cap.UnknownBoard, sources.UnknownBoardEmpty200)
			}
		case posting.OracleHCM:
			if cap.UnknownBoard != sources.UnknownBoardTenantFallback {
				t.Fatalf("oraclehcm UnknownBoard = %q, want %q", cap.UnknownBoard, sources.UnknownBoardTenantFallback)
			}
		default:
			if cap.UnknownBoard != sources.UnknownBoard404 {
				t.Fatalf("adapter %s UnknownBoard = %q, want %q", ats, cap.UnknownBoard, sources.UnknownBoard404)
			}
		}
		if cap.Windowed != wantWindowed[ats] {
			t.Fatalf("adapter %s Windowed = %v, want %v", ats, cap.Windowed, wantWindowed[ats])
		}
	}

	// Verify capability-driven warning notes cover both non-404 behaviors.
	if note := unknownBoardNoteFor(posting.SmartRecruiters); !strings.Contains(note, "unknown company") {
		t.Fatalf("SmartRecruiters note = %q", note)
	}
	if note := unknownBoardNoteFor(posting.OracleHCM); !strings.Contains(note, "site number") {
		t.Fatalf("OracleHCM note = %q", note)
	}
	if note := unknownBoardNoteFor(posting.Greenhouse); note != "" {
		t.Fatalf("Greenhouse note = %q, want empty", note)
	}
}

func TestReadBoardsOfflineWindowedMatrix(t *testing.T) {
	t.Setenv(adzunaAppIDEnv, "test-id")
	t.Setenv(adzunaAppKeyEnv, "test-key")

	t0 := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	t1 := t0.Add(24 * time.Hour)
	oldNow := now
	now = func() time.Time { return t1 }
	t.Cleanup(func() { now = oldNow })

	mcpInit := func(id json.RawMessage) srctest.Reply {
		return srctest.Reply{
			Status: http.StatusOK,
			Header: http.Header{"Content-Type": {"application/json"}},
			Body:   []byte(`{"jsonrpc":"2.0","id":` + string(id) + `,"result":{"protocolVersion":"2025-06-18","capabilities":{"tools":{"listChanged":false}},"serverInfo":{"name":"test-mcp","version":"1.0.0"}}}`),
		}
	}

	d := srctest.NewFunc(func(r srctest.Request) (srctest.Reply, bool) {
		switch {
		case strings.Contains(r.URL, "remoteok.com"):
			return srctest.Reply{
				Status: http.StatusOK,
				Body:   []byte(`[{"legal":"notice"}]`),
			}, true
		case r.URL == ziprecruiter.Endpoint:
			var msg struct {
				ID     json.RawMessage `json:"id"`
				Method string          `json:"method"`
			}
			_ = json.Unmarshal(r.Body, &msg)
			switch msg.Method {
			case "initialize":
				return mcpInit(msg.ID), true
			case "notifications/initialized":
				return srctest.Reply{Status: http.StatusAccepted}, true
			case "tools/call":
				res, _ := json.Marshal(map[string]any{
					"jsonrpc": "2.0",
					"id":      msg.ID,
					"result": map[string]any{
						"structuredContent": map[string]any{
							"status":  "NO_RESULTS",
							"results": []any{},
							"meta":    map[string]any{"count": 0, "total": 0},
						},
					},
				})
				return srctest.Reply{
					Status: http.StatusOK,
					Header: http.Header{"Content-Type": {"application/json"}},
					Body:   res,
				}, true
			}
		case r.URL == dice.Endpoint:
			var msg struct {
				ID     json.RawMessage `json:"id"`
				Method string          `json:"method"`
			}
			_ = json.Unmarshal(r.Body, &msg)
			switch msg.Method {
			case "initialize":
				return mcpInit(msg.ID), true
			case "notifications/initialized":
				return srctest.Reply{Status: http.StatusAccepted}, true
			case "tools/call":
				res, _ := json.Marshal(map[string]any{
					"jsonrpc": "2.0",
					"id":      msg.ID,
					"result": map[string]any{
						"structuredContent": map[string]any{
							"data":     []any{},
							"metadata": map[string]any{"page": 1, "pageSize": 100, "total": 0, "totalPages": 0},
						},
					},
				})
				return srctest.Reply{
					Status: http.StatusOK,
					Header: http.Header{"Content-Type": {"application/json"}},
					Body:   res,
				}, true
			}
		case strings.Contains(r.URL, adzuna.Host):
			return srctest.Reply{
				Status: http.StatusOK,
				Body:   []byte(`{"count":0,"results":[]}`),
			}, true
		}
		return srctest.Reply{}, false
	})

	boards := []sources.Board{
		{ATS: posting.RemoteOK, Token: remoteok.Token, Company: "Remote OK"},
		{ATS: posting.ZipRecruiter, Token: ziprecruiter.Token, Company: "ZipRecruiter", Search: "go engineer", Filters: map[string][]string{"country": {"US"}}},
		{ATS: posting.Dice, Token: dice.Token, Company: "Dice", Search: "go engineer", Filters: map[string][]string{"posted_within_days": {"3"}}},
		{ATS: posting.Adzuna, Token: "us", Company: "Adzuna", Search: "go engineer", Filters: map[string][]string{"max_days_old": {"3"}}},
	}

	l := newTestLedger(t)
	seedKeys := []posting.Key{
		"ro:remoteok:1001",
		"zr:ziprecruiter:2001",
		"dc:dice:3001",
		"ad:us:4001",
	}
	for i, k := range seedKeys {
		p := posting.Posting{
			Key: k, ATS: boards[i].ATS, Company: boards[i].Company,
			Title: "Backend Engineer", Description: "Build Go services.",
		}
		if err := l.Append(context.Background(), ledger.Event{
			V: ledger.SchemaVersion, At: t0, Key: k, Status: posting.Live, Posting: &p,
		}); err != nil {
			t.Fatal(err)
		}
	}

	cfg := config.Default()
	cfg.Watchlist = boards
	w := &wired{
		cfg:      cfg,
		watched:  boards,
		stateDir: t.TempDir(),
		led:      l,
		warn:     &bytes.Buffer{},
		live:     &liveNote{},
	}

	counts, err := w.readBoards(context.Background(), d, pipeline.DropPolicy{}, nil)
	if err != nil {
		t.Fatalf("readBoards: %v", err)
	}
	if counts.Configured != 4 || counts.Read != 4 {
		t.Fatalf("counts = %+v, want Configured=4 Read=4; warnings:\n%s", counts, w.warn.(*bytes.Buffer).String())
	}
	if w.boards == nil || w.boards.Windowed != 4 {
		t.Fatalf("boards.Windowed = %d, want 4 (a windowed Report hook is unwired!)", w.boards.Windowed)
	}
	if !w.boards.boardState.Present {
		t.Fatal("boards.boardState.Present = false, want true")
	}
	for i, b := range boards {
		prefix := b.KeyPrefix()
		if !w.boards.boardState.Windowed[prefix] {
			t.Errorf("board %s not marked Windowed in BoardStateSnapshot (states=%v)", prefix, w.boards.boardState.States)
		}
		r, ok := l.Get(seedKeys[i])
		if !ok {
			t.Fatalf("missing seeded record %s", seedKeys[i])
		}
		if r.Status != posting.Live || r.MissedRuns != 1 || r.Annotations[pipeline.MassShortKey] != "short" {
			t.Errorf("board %s absent posting: status=%s missed=%d mass_short=%q; want live, missed=1, mass_short=short",
				prefix, r.Status, r.MissedRuns, r.Annotations[pipeline.MassShortKey])
		}
	}
}

func TestReadBoardsCapabilityDrivenEmptyWarning(t *testing.T) {
	t0 := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	t1 := t0.Add(24 * time.Hour)
	oldNow := now
	now = func() time.Time { return t1 }
	t.Cleanup(func() { now = oldNow })

	b := sources.Board{ATS: posting.SmartRecruiters, Token: "MovedCo", Company: "MovedCo"}
	l := newTestLedger(t)
	for _, id := range []string{"1", "2"} {
		k := posting.Key("sr:movedco:" + id)
		p := posting.Posting{Key: k, ATS: posting.SmartRecruiters, Company: "MovedCo", Title: "Engineer " + id, Description: "Desc"}
		if err := l.Append(context.Background(), ledger.Event{
			V: ledger.SchemaVersion, At: t0, Key: k, Status: posting.Live, Posting: &p,
		}); err != nil {
			t.Fatal(err)
		}
	}

	d := srctest.NewFunc(func(r srctest.Request) (srctest.Reply, bool) {
		if strings.Contains(r.URL, "api.smartrecruiters.com") {
			return srctest.Reply{Status: http.StatusOK, Body: []byte(`{"totalFound":0,"content":[]}`)}, true
		}
		return srctest.Reply{}, false
	})

	warnBuf := &bytes.Buffer{}
	cfg := config.Default()
	cfg.Watchlist = []sources.Board{b}
	w := &wired{
		cfg:      cfg,
		stateDir: t.TempDir(),
		led:      l,
		warn:     warnBuf,
		live:     &liveNote{},
	}

	if _, err := w.readBoards(context.Background(), d, pipeline.DropPolicy{}, nil); err != nil {
		t.Fatalf("readBoards: %v", err)
	}
	if w.boards == nil || w.boards.EmptyCount != 1 {
		t.Fatalf("EmptyCount = %d, want 1", w.boards.EmptyCount)
	}
	if !strings.Contains(warnBuf.String(), "this API answers an unknown company the same way") {
		t.Fatalf("expected capability-driven empty-200 warning, got:\n%s", warnBuf.String())
	}
}

func TestReadBoardsGone404LifecycleAndAutoClose(t *testing.T) {
	t0 := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	curTime := t0
	oldNow := now
	now = func() time.Time { return curTime }
	t.Cleanup(func() { now = oldNow })

	b := sources.Board{ATS: posting.Greenhouse, Token: "migrated", Company: "MigratedCo"}
	l := newTestLedger(t)
	pOpen := posting.Posting{Key: "gh:migrated:1", ATS: posting.Greenhouse, Company: "MigratedCo", Title: "Open Role", Description: "Body", URL: "https://example.com/1"}
	pSaved := posting.Posting{Key: "gh:migrated:2", ATS: posting.Greenhouse, Company: "MigratedCo", Title: "Saved Role", Description: "Body", URL: "https://example.com/2"}
	for _, p := range []posting.Posting{pOpen, pSaved} {
		if err := l.Append(context.Background(), ledger.Event{
			V: ledger.SchemaVersion, At: t0, Key: p.Key, Status: posting.Live, Posting: &p,
		}); err != nil {
			t.Fatal(err)
		}
	}

	stateDir := t.TempDir()
	if _, err := marks.SetMark(marks.Dir(stateDir), pSaved.Key, marks.Saved, t0); err != nil {
		t.Fatal(err)
	}

	d404 := srctest.NewFunc(func(r srctest.Request) (srctest.Reply, bool) {
		return srctest.Reply{Status: http.StatusNotFound, Body: []byte(`{"error":"not found"}`)}, true
	})

	cfg := config.Default()
	cfg.Watchlist = []sources.Board{b}
	w := &wired{
		cfg:      cfg,
		watched:  []sources.Board{b},
		stateDir: stateDir,
		led:      l,
		warn:     &bytes.Buffer{},
		live:     &liveNote{},
	}

	// Simulate 3 runs returning 404 across 8 days (auto-close disabled first).
	for _, dayOffset := range []int{1, 4, 9} {
		curTime = t0.Add(time.Duration(dayOffset) * 24 * time.Hour)
		if _, err := w.readBoards(context.Background(), d404, pipeline.DropPolicy{}, w.markProtector()); err != nil {
			t.Fatalf("day %d readBoards: %v", dayOffset, err)
		}
	}

	if !w.boards.boardState.Gone404[b.KeyPrefix()] {
		t.Fatalf("board not in Gone404 after 3 runs over 8 days: %+v", w.boards.boardState)
	}
	// Visibility pauses postings on gone_404 boards even with auto-close disabled.
	vis := w.visibilityOptions(curTime)
	rOpen, _ := l.Get(pOpen.Key)
	if got := pipeline.SurfaceVisibility(rOpen, vis); got != pipeline.VisibilityBoardGone {
		t.Fatalf("SurfaceVisibility = %q, want %q", got, pipeline.VisibilityBoardGone)
	}
	// Auto-close disabled by default -> postings remain open.
	if rOpen.Status != posting.Live {
		t.Fatalf("auto-close disabled but pOpen status = %s", rOpen.Status)
	}

	// Enable opt-in Gone404AutoClose and run one more pass: unmarked closes, saved stays open.
	w.cfg.Liveness.Gone404AutoClose = true
	curTime = t0.Add(10 * 24 * time.Hour)
	if _, err := w.readBoards(context.Background(), d404, pipeline.DropPolicy{}, w.markProtector()); err != nil {
		t.Fatalf("auto-close readBoards: %v", err)
	}
	rOpen, _ = l.Get(pOpen.Key)
	rSaved, _ := l.Get(pSaved.Key)
	if rOpen.Status != posting.Dead {
		t.Fatalf("pOpen status = %s, want dead", rOpen.Status)
	}
	if rSaved.Status != posting.Live {
		t.Fatalf("protected pSaved was closed: %s", rSaved.Status)
	}
}

func TestBoardStateSnapshotRecoveredBoardIgnoresDiskOnSaveFailure(t *testing.T) {
	at := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	oldNow := now
	now = func() time.Time { return at }
	t.Cleanup(func() { now = oldNow })

	b := sources.Board{ATS: posting.Greenhouse, Token: "recovered", Company: "RecoveredCo"}
	dir := t.TempDir()
	// Disk health.json says the board is stale.
	staleDoc := boardHealthDoc{
		Version: boardHealthVersion,
		Updated: at.Add(-48 * time.Hour),
		Boards: map[string]boardHealthRec{
			boardHealthKey(string(b.ATS), b.Token): {
				LastOK:  at.Add(-72 * time.Hour),
				Fails:   4,
				Outcome: boardFailed,
			},
		},
	}
	if err := saveBoardHealth(boardHealthPath(dir), staleDoc); err != nil {
		t.Fatal(err)
	}

	// In-memory snapshot from this run says all boards recovered (Present=true, empty Stale).
	// Even though health.json on disk still says stale (as when saveBoardHealth fails),
	// visibilityOptions and publishDigest must NOT fall back to disk.
	w := &wired{
		stateDir: dir,
		cfg:      config.Config{Watchlist: []sources.Board{b}},
		warn:     io.Discard,
		boards: &boardsReport{
			HealthError: "disk full",
			boardState: pipeline.BoardStateSnapshot{
				Present: true,
				At:      at,
				States:  map[string]pipeline.BoardState{b.KeyPrefix(): pipeline.BoardHealthy},
				Stale:   map[string]bool{},
				Gone404: map[string]bool{},
			},
		},
	}

	vis := w.visibilityOptions(at)
	rec := ledger.Record{Key: "gh:recovered:1", Status: posting.Live, FirstSeen: at, LastEvent: at}
	if got := pipeline.SurfaceVisibility(rec, vis); got != pipeline.VisibleOK {
		t.Fatalf("recovered board fell back to stale disk health.json: SurfaceVisibility = %q", got)
	}

	// Also verify publishDigest respects the recovered in-memory snapshot over stale disk opts.
	l := &memLedger{recs: map[posting.Key]*ledger.Record{
		"gh:recovered:1": {
			Key: "gh:recovered:1", Status: posting.Live, FirstSeen: at, LastEvent: at,
			Posting: posting.Posting{Key: "gh:recovered:1", Company: "RecoveredCo", Title: "Staff Engineer", URL: "https://example.com/1"},
		},
	}}
	e := &env{stateDir: dir, stdout: io.Discard, stderr: io.Discard}
	app := &App{
		Ledger: l,
		RunReport: func() runDetail {
			return runDetail{Boards: w.boards}
		},
	}
	// Pre-populate opts.StaleBoards as digestOptions() would have read from disk.
	pub, err := e.publishDigest(context.Background(), app, at, time.UTC, digest.Options{
		TopOpen:     10,
		StaleBoards: map[string]bool{b.KeyPrefix(): true},
	})
	if err != nil {
		t.Fatalf("publishDigest: %v", err)
	}
	raw, err := os.ReadFile(pub.path)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), "Paused (unverified)") {
		t.Fatalf("publishDigest fell back to stale disk state for recovered board:\n%s", string(raw))
	}
}

func TestBoardHealthV1UpgradeToV2NoDataLoss(t *testing.T) {
	at := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	lastOK := at.Add(-4 * time.Hour)
	zeroSince := at.Add(-8 * 24 * time.Hour)
	v1JSON := `{
  "version": 1,
  "updated": "` + lastOK.Format(time.RFC3339) + `",
  "boards": {
    "gh:healthy": {
      "last_ok": "` + lastOK.Format(time.RFC3339) + `",
      "last_tried": "` + lastOK.Format(time.RFC3339) + `",
      "outcome": "read"
    },
    "gh:empty": {
      "last_ok": "` + lastOK.Format(time.RFC3339) + `",
      "last_tried": "` + lastOK.Format(time.RFC3339) + `",
      "outcome": "read",
      "zero_since": "` + zeroSince.Format(time.RFC3339) + `",
      "zero_reads": 4
    }
  }
}`
	path := filepath.Join(t.TempDir(), "boards", "health.json")
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(v1JSON), 0o600); err != nil {
		t.Fatal(err)
	}

	doc, ok, warn := loadBoardHealth(path)
	if !ok || warn != "" {
		t.Fatalf("loadBoardHealth(v1) ok=%v warn=%q", ok, warn)
	}
	if doc.Version != 2 {
		t.Fatalf("upgraded Version = %d, want 2", doc.Version)
	}
	h := doc.Boards["gh:healthy"]
	if !h.LastOK.Equal(lastOK) {
		t.Fatalf("LastOK = %v, want %v", h.LastOK, lastOK)
	}
	if _, stale := h.IsStale(at, pipeline.DefaultBoardLivenessPolicy()); stale {
		t.Fatal("healthy v1 board falsely flagged stale after upgrade")
	}
	z := doc.Boards["gh:empty"]
	if !z.ZeroSince.Equal(zeroSince) || z.ZeroReads != 4 {
		t.Fatalf("ZeroSince/ZeroReads lost on upgrade: %+v", z)
	}
	if st := z.Evaluate(at, pipeline.DefaultBoardLivenessPolicy()); st != pipeline.BoardEmptySuspect {
		t.Fatalf("empty v1 board state = %q, want %q", st, pipeline.BoardEmptySuspect)
	}
}

func TestDrainNotesPlanEnforcesVisibilityAndDeferredScrapeStaysPartialStale(t *testing.T) {
	t0 := time.Date(2026, 11, 1, 12, 0, 0, 0, time.UTC)
	day31 := t0.Add(31 * 24 * time.Hour)
	oldNow := now
	now = func() time.Time { return day31 }
	t.Cleanup(func() { now = oldNow })

	l := newTestLedger(t)
	rc := pipeline.NewReconciler(l)
	scrapeBoard := sources.Board{ATS: posting.Page, Token: "www-linkedin-com-scrape", Company: "LinkedIn"}
	pScrape := posting.Posting{Key: "pg:www-linkedin-com-scrape:1", ATS: posting.Page, Company: "Co", Title: "Scrape Role", Description: "Body"}
	if _, err := rc.ReconcilePartial(context.Background(), scrapeBoard, []posting.Posting{pScrape}, t0); err != nil {
		t.Fatal(err)
	}
	// Move scrape to Scored with notes deferred by budget.
	if err := l.Append(context.Background(), ledger.Event{
		V: ledger.SchemaVersion, At: t0.Add(time.Hour), Key: pScrape.Key, Status: posting.Scored,
		Annotations: map[string]string{pipeline.AnnNotesDeferred: pipeline.DeferBudget},
	}); err != nil {
		t.Fatal(err)
	}
	// Run ExpireScrapes after 31 days (>72h clock gap): defers and writes fresh LastEvent=day31 with ScrapeSeenAtKey=t0.
	expRep, err := pipeline.ExpireScrapes(context.Background(), l, day31, pipeline.ScrapeExpiryOptions{})
	if err != nil || expRep.Deferred != 1 {
		t.Fatalf("ExpireScrapes = %+v %v, want Deferred=1", expRep, err)
	}

	scrapeRec, _ := l.Get(pScrape.Key)
	if got := pipeline.SurfaceVisibility(scrapeRec, pipeline.VisibilityOptions{Now: day31, PartialFreshnessTTL: pipeline.DefaultPartialFreshnessTTL}); got != pipeline.VisibilityPartialStale {
		t.Fatalf("deferred scrape SurfaceVisibility = %q, want %q", got, pipeline.VisibilityPartialStale)
	}

	// Build drainNotesPlan with an active board, a stale board, a gone_404 board, and the deferred scrape.
	w := &wired{
		stateDir: t.TempDir(),
		cfg: config.Config{
			Watchlist: []sources.Board{
				{ATS: posting.Greenhouse, Token: "ok"},
				{ATS: posting.Greenhouse, Token: "stale"},
				{ATS: posting.Greenhouse, Token: "gone"},
			},
		},
		warn: io.Discard,
		boards: &boardsReport{
			boardState: pipeline.BoardStateSnapshot{
				Present: true,
				At:      day31,
				Stale:   map[string]bool{"gh:stale:": true, "gh:gone:": true},
				Gone404: map[string]bool{"gh:gone:": true},
			},
		},
	}

	plan := w.drainNotesPlan(nil)
	if plan.Visibility == nil {
		t.Fatal("drainNotesPlan must set non-nil Visibility")
	}

	recs := []ledger.Record{
		{
			Key: "gh:ok:1", Status: posting.Scored, FirstSeen: day31, LastEvent: day31,
			Annotations: map[string]string{pipeline.AnnNotesDeferred: pipeline.DeferBudget},
		},
		{
			Key: "gh:stale:1", Status: posting.Scored, FirstSeen: day31, LastEvent: day31,
			Annotations: map[string]string{pipeline.AnnNotesDeferred: pipeline.DeferBudget},
		},
		{
			Key: "gh:gone:1", Status: posting.Scored, FirstSeen: day31, LastEvent: day31,
			Annotations: map[string]string{pipeline.AnnNotesDeferred: pipeline.DeferBudget},
		},
		scrapeRec,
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
		t.Fatalf("Advance(drainNotesPlan): %v", err)
	}
	if len(advanced) != 1 || advanced[0] != "gh:ok:1" {
		t.Fatalf("drainNotesPlan advanced = %v, want [gh:ok:1]", advanced)
	}
	if rep.Paused != 3 || rep.PausedScored != 3 {
		t.Fatalf("drainNotesPlan paused = %d (scored %d), want 3 (scored 3)", rep.Paused, rep.PausedScored)
	}
}
