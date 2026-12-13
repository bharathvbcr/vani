package main

import (
	"bytes"
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/bharathvbcr/Vani/internal/config"
	"github.com/bharathvbcr/Vani/internal/ledger"
	"github.com/bharathvbcr/Vani/internal/pipeline"
	"github.com/bharathvbcr/Vani/internal/posting"
	"github.com/bharathvbcr/Vani/internal/sources"
	"github.com/bharathvbcr/Vani/internal/sources/remoteok"
	"github.com/bharathvbcr/Vani/internal/sources/srctest"
)

// TestReadBoardsGoneBoardExpiryEndToEnd verifies that:
//   - when gone_board_expiry_days is 0 (default), gone-board postings stay open;
//   - when gone_board_expiry_days is enabled and a board has stayed gone past
//     that duration, open unmarked/unworked-on postings expire to Dead while
//     protected postings stay Live;
//   - run logs, boardsReport, and vani status reflect the expiry configuration
//     and closure counts.
func TestReadBoardsGoneBoardExpiryEndToEnd(t *testing.T) {
	b := sources.Board{ATS: posting.Greenhouse, Token: "goneco", Company: "GoneCo"}
	const ghURL = "https://boards-api.greenhouse.io/v1/boards/goneco/jobs?content=true"
	nowTime := time.Now().UTC().Truncate(time.Second)
	// Seed postings and GoneSince 50h ago (past a 2-day expiry, within 72h ClockWindow).
	goneAt := nowTime.Add(-50 * time.Hour)

	seedState := func(t *testing.T) (*ledger.File, string, posting.Key, posting.Key) {
		t.Helper()
		l := newTestLedger(t)
		state := t.TempDir()
		kPlain := posting.Key("gh:goneco:1")
		kProtected := posting.Key("gh:goneco:2")
		for _, k := range []posting.Key{kPlain, kProtected} {
			p := posting.Posting{
				Key: k, ATS: posting.Greenhouse, Company: "GoneCo",
				Title: "Engineer", Description: "Build systems.", URL: "https://example.com/" + string(k),
			}
			if err := l.Append(context.Background(), ledger.Event{
				V: ledger.SchemaVersion, At: goneAt, Key: k, Status: posting.Live, Posting: &p,
			}); err != nil {
				t.Fatal(err)
			}
		}
		doc := boardHealthDoc{
			Version: boardHealthVersion,
			Updated: goneAt,
			Boards: map[string]boardHealthRec{
				boardHealthKey("gh", "goneco"): {
					LastOK:       goneAt.Add(-24 * time.Hour),
					FailSince:    goneAt,
					LastTried:    goneAt,
					Fails:        1,
					Outcome:      boardFailed,
					FailureClass: FailureNotFound,
					GoneSince:    goneAt,
					Recent:       []boardHealthAttempt{{Class: FailureNotFound, At: goneAt}},
				},
			},
		}
		if err := saveBoardHealth(boardHealthPath(state), doc); err != nil {
			t.Fatal(err)
		}
		return l, state, kPlain, kProtected
	}

	t.Run("disabled by default keeps gone-board postings open", func(t *testing.T) {
		l, state, kPlain, kProtected := seedState(t)
		cfg := config.Default()
		cfg.Watchlist = []sources.Board{b}
		w := &wired{cfg: cfg, stateDir: state, led: l, warn: &bytes.Buffer{}, live: &liveNote{}}
		w.watch(cfg.Watchlist, nowTime)
		d := srctest.New(map[string]srctest.Reply{ghURL: {Status: 404}})
		if _, err := w.readBoards(context.Background(), SourceDeps{Doer: d}, pipeline.DropPolicy{}, nil); err != nil {
			t.Fatal(err)
		}
		if r, _ := l.Get(kPlain); r.Status != posting.Live {
			t.Fatalf("plain status = %s, want live when disabled", r.Status)
		}
		if r, _ := l.Get(kProtected); r.Status != posting.Live {
			t.Fatalf("protected status = %s, want live when disabled", r.Status)
		}
		if w.boards.GoneExpired != 0 {
			t.Fatalf("GoneExpired = %d, want 0", w.boards.GoneExpired)
		}
	})

	t.Run("enabled closes unmarked postings and protects marked ones", func(t *testing.T) {
		l, state, kPlain, kProtected := seedState(t)
		cfg := config.Default()
		cfg.Watchlist = []sources.Board{b}
		cfg.Liveness.GoneBoardExpiryDays = 2
		warnBuf := &bytes.Buffer{}
		w := &wired{cfg: cfg, stateDir: state, led: l, warn: warnBuf, live: &liveNote{}}
		w.watch(cfg.Watchlist, nowTime)
		d := srctest.New(map[string]srctest.Reply{ghURL: {Status: 404}})
		protect := func(k posting.Key) bool { return k == kProtected }
		if _, err := w.readBoards(context.Background(), SourceDeps{Doer: d}, pipeline.DropPolicy{}, protect); err != nil {
			t.Fatal(err)
		}
		if r, _ := l.Get(kPlain); r.Status != posting.Dead {
			t.Fatalf("plain status = %s, want dead", r.Status)
		}
		if r, _ := l.Get(kProtected); r.Status != posting.Live {
			t.Fatalf("protected status = %s, want live", r.Status)
		}
		if w.boards.GoneExpired != 1 || w.boards.GoneExpiryDays != 2 {
			t.Fatalf("boards = GoneExpired:%d GoneExpiryDays:%d, want 1 and 2", w.boards.GoneExpired, w.boards.GoneExpiryDays)
		}
		if !strings.Contains(warnBuf.String(), "gone-board expiry: 1 expired") {
			t.Fatalf("run log missing gone-board expiry count:\n%s", warnBuf.String())
		}

		// Verify vani status reflects gone_board_expiry_days in goneAdvice.
		e := &env{stateDir: state}
		facet := e.boardHealthFacet(cfg, nowTime)
		if facet.GoneExpiryDays != 2 {
			t.Fatalf("facet.GoneExpiryDays = %d, want 2", facet.GoneExpiryDays)
		}
		statusText := strings.Join(boardHealthLines(facet, nowTime), "\n")
		if !strings.Contains(statusText, "gone_board_expiry_days=2") {
			t.Fatalf("status missing expiry advice:\n%s", statusText)
		}

		// Verify runs show reports the gone-board expiry closure count.
		rec := histRec(1, outcomeOK)
		rec.Boards = w.boards
		report := e.runReportOf(runRef{ID: runID(rec), Rec: rec}, nowTime, true)
		if !strings.Contains(report.Text, "1 posting(s) expired on gone board(s)") {
			t.Fatalf("runs show missing gone-board expiry count:\n%s", report.Text)
		}
	})
}

// TestWindowedCapabilityGuardrailAndConditionalSearchBoards verifies that:
//   - unconditionally windowed adapters (RemoteOK, ZipRecruiter) default to
//     ReconcileWindow and report Windowed=true even without a Report hook;
//   - conditional search adapters (Dice, Adzuna) route to ReconcileSearchBoard
//     when boardFetch.Windowed is false, and ReconcileWindow when true.
func TestWindowedCapabilityGuardrailAndConditionalSearchBoards(t *testing.T) {
	t0 := time.Date(2026, 10, 1, 12, 0, 0, 0, time.UTC)

	t.Run("always-windowed RemoteOK defaults to ReconcileWindow without Report hook", func(t *testing.T) {
		l := newTestLedger(t)
		b := sources.Board{ATS: posting.RemoteOK, Token: remoteok.Token, Company: "Remote OK"}
		k, _ := posting.RemoteOKKey(b.Token, "1001")
		p := posting.Posting{Key: k, ATS: posting.RemoteOK, Company: "Acme", Title: "Role", Description: "Body"}
		if err := l.Append(context.Background(), ledger.Event{V: ledger.SchemaVersion, At: t0, Key: k, Status: posting.Live, Posting: &p}); err != nil {
			t.Fatal(err)
		}
		w := &wired{warn: &bytes.Buffer{}}
		rec := pipeline.NewReconciler(l)
		// No w.noteBoardFetch called: BoardCapabilities.Windowed must still route to ReconcileWindow.
		sum, err := w.reconcileBoard(context.Background(), rec, b, nil, t0.Add(24*time.Hour))
		if err != nil {
			t.Fatal(err)
		}
		if sum.Mass {
			t.Fatalf("always-windowed board should not flag true Mass: %+v", sum)
		}
		r, _ := l.Get(k)
		if r.Annotations[pipeline.MassShortKey] != "short" {
			t.Fatalf("absent posting on RemoteOK not held via ReconcileWindow: %+v", r.Annotations)
		}

		// applyFetchesLocked marks read RemoteOK boards Windowed=true even with empty w.fetches.
		rep := boardsReportOf(1, []boardReport{{ATS: string(posting.RemoteOK), Token: b.Token, Outcome: boardRead}})
		w.mu.Lock()
		w.applyFetchesLocked(&rep)
		w.mu.Unlock()
		if rep.Windowed != 1 || !rep.Items[0].Windowed {
			t.Fatalf("applyFetchesLocked = Windowed:%d item:%+v, want 1/true", rep.Windowed, rep.Items[0])
		}
	})

	t.Run("conditional Dice without recency filter uses ReconcileSearchBoard not ReconcileWindow", func(t *testing.T) {
		l := newTestLedger(t)
		b := sources.Board{ATS: posting.Dice, Token: "dice", Company: "Dice", Search: "golang"}
		k := posting.Key(fmt.Sprintf("%s:%s:job1", b.ATS, b.Token))
		p := posting.Posting{Key: k, ATS: posting.Dice, Company: "Acme", Title: "Role", Description: "Body"}
		if err := l.Append(context.Background(), ledger.Event{V: ledger.SchemaVersion, At: t0, Key: k, Status: posting.Live, Posting: &p}); err != nil {
			t.Fatal(err)
		}
		w := &wired{warn: &bytes.Buffer{}}
		rec := pipeline.NewReconciler(l)
		// Non-windowed Dice (Windowed=false): absent posting should NOT get MassShortKey="short".
		if _, err := w.reconcileBoard(context.Background(), rec, b, nil, t0.Add(24*time.Hour)); err != nil {
			t.Fatal(err)
		}
		r, _ := l.Get(k)
		if r.Annotations[pipeline.MassShortKey] == "short" {
			t.Fatalf("non-windowed Dice was mistakenly routed to ReconcileWindow: %+v", r.Annotations)
		}

		// Windowed Dice (Stats.Windowed=true via posted_within_days): routes to ReconcileWindow.
		w.noteBoardFetch(b, boardFetch{Windowed: true})
		if _, err := w.reconcileBoard(context.Background(), rec, b, nil, t0.Add(48*time.Hour)); err != nil {
			t.Fatal(err)
		}
		r, _ = l.Get(k)
		if r.Annotations[pipeline.MassShortKey] != "short" {
			t.Fatalf("windowed Dice was not routed to ReconcileWindow: %+v", r.Annotations)
		}
	})
}
