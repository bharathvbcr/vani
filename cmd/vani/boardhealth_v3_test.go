package main

import (
	"bytes"
	"context"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/bharathvbcr/Vani/internal/config"
	"github.com/bharathvbcr/Vani/internal/ledger"
	"github.com/bharathvbcr/Vani/internal/pipeline"
	"github.com/bharathvbcr/Vani/internal/posting"
	"github.com/bharathvbcr/Vani/internal/sources"
	"github.com/bharathvbcr/Vani/internal/sources/srctest"
	"github.com/bharathvbcr/Vani/internal/sources/srcutil"
)

// TestBoardHealthV2ToV3MigrationLossless verifies that an existing v2
// health.json file upgrades cleanly to v3 on load without losing LastOK, Fails,
// or GoneSince, and deterministically populates State, NotFoundCount,
// LastNotFoundAt, and HoldStartedAt.
func TestBoardHealthV2ToV3MigrationLossless(t *testing.T) {
	state := t.TempDir()
	path := boardHealthPath(state)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	tOK := bhNow.Add(-120 * time.Hour)
	tNF1 := bhNow.Add(-72 * time.Hour)
	tNF2 := bhNow.Add(-48 * time.Hour)
	tNF3 := bhNow.Add(-12 * time.Hour)
	tDegraded := bhNow.Add(-10 * time.Hour)

	v2JSON := fmt.Sprintf(`{
  "version": 2,
  "updated": %q,
  "boards": {
    "gh:healthy": {
      "last_ok": %q,
      "last_tried": %q,
      "outcome": "read",
      "failure_class": "none",
      "last_listed": 12
    },
    "gh:degraded": {
      "last_ok": %q,
      "fail_since": %q,
      "fails": 2,
      "last_tried": %q,
      "outcome": "failed",
      "failure_class": "not_found",
      "gone_since": %q,
      "recent": [
        {"class": "not_found", "at": %q},
        {"class": "rate_limited", "at": %q}
      ]
    },
    "gh:confirmed": {
      "last_ok": %q,
      "fail_since": %q,
      "fails": 4,
      "last_tried": %q,
      "outcome": "rate_limited",
      "failure_class": "rate_limited",
      "gone_since": %q,
      "recent": [
        {"class": "not_found", "at": %q},
        {"class": "not_found", "at": %q},
        {"class": "not_found", "at": %q},
        {"class": "rate_limited", "at": %q}
      ]
    }
  }
}`,
		bhNow.Format(time.RFC3339),
		tOK.Format(time.RFC3339), tOK.Format(time.RFC3339),
		tOK.Format(time.RFC3339), tDegraded.Format(time.RFC3339), tDegraded.Format(time.RFC3339),
		tDegraded.Format(time.RFC3339), tDegraded.Format(time.RFC3339), bhNow.Add(-2*time.Hour).Format(time.RFC3339),
		tOK.Format(time.RFC3339), tNF1.Format(time.RFC3339), bhNow.Add(-time.Hour).Format(time.RFC3339),
		tNF1.Format(time.RFC3339),
		tNF1.Format(time.RFC3339), tNF2.Format(time.RFC3339), tNF3.Format(time.RFC3339), bhNow.Add(-time.Hour).Format(time.RFC3339),
	)
	if err := os.WriteFile(path, []byte(v2JSON), 0o600); err != nil {
		t.Fatal(err)
	}

	doc, ok, warn := loadBoardHealthAt(path, bhNow)
	if !ok || warn != "" {
		t.Fatalf("loadBoardHealthAt v2: ok=%v warn=%q", ok, warn)
	}
	if doc.Version != boardHealthVersion || boardHealthVersion != 3 {
		t.Fatalf("version = %d, want 3", doc.Version)
	}

	h := doc.Boards["gh:healthy"]
	if h.State != BoardStateHealthy || !h.LastOK.Equal(tOK) || h.Fails != 0 {
		t.Errorf("healthy migrated wrong: %+v", h)
	}

	d := doc.Boards["gh:degraded"]
	if d.State != BoardStateDegraded || !d.LastOK.Equal(tOK) || d.Fails != 2 || !d.GoneSince.Equal(tDegraded) || d.NotFoundCount != 1 {
		t.Errorf("degraded migrated wrong: %+v", d)
	}

	c := doc.Boards["gh:confirmed"]
	if c.State != BoardStateGoneConfirmed || !c.LastOK.Equal(tOK) || c.Fails != 4 || !c.GoneSince.Equal(tNF1) || c.NotFoundCount != 3 || !c.LastNotFoundAt.Equal(tNF3) || !c.HoldStartedAt.Equal(tNF3) {
		t.Errorf("confirmed migrated wrong: %+v", c)
	}
}

// TestBoardLifecycleStateMachineTransitions verifies:
//   - Transient 404s (fewer than minGoneNotFoundCount OR shorter than minGoneConfirmDuration) stay Degraded.
//   - Confirmed 404s (>= minGoneNotFoundCount AND >= minGoneConfirmDuration) enter GoneConfirmed with HoldStartedAt.
//   - Long streaks of rate-limited, skipped, or transient failures never clear GoneConfirmed.
//   - Only a good read transitions back to Healthy and clears gone fields.
func TestBoardLifecycleStateMachineTransitions(t *testing.T) {
	b := bhBoard("MovedCorp")
	notFound := boardReport{
		ATS:           string(b.ATS),
		Token:         b.Token,
		Company:       b.Company,
		Outcome:       boardFailed,
		Error:         srcutil.ErrBoardNotFound.Error() + ": 404",
		BoardNotFound: true,
	}
	rateLimited := boardReport{
		ATS:     string(b.ATS),
		Token:   b.Token,
		Company: b.Company,
		Outcome: boardRateLimited,
		Error:   "sources: rate limited (429)",
	}
	skipped := boardReport{
		ATS:     string(b.ATS),
		Token:   b.Token,
		Company: b.Company,
		Outcome: boardSkipped,
		Error:   "adapter quarantined",
	}
	transient := bhFail(b, "context deadline exceeded")

	t0 := time.Date(2026, 7, 1, 9, 0, 0, 0, time.UTC)
	r := applyAttempt(boardHealthRec{}, bhRead(b), t0, false)
	if r.State != BoardStateHealthy {
		t.Fatalf("initial state = %q, want healthy", r.State)
	}

	// Three 404s in the same afternoon (< minGoneConfirmDuration) must NOT enter GoneConfirmed.
	for i := 1; i <= 3; i++ {
		r = applyAttempt(r, notFound, t0.Add(time.Duration(i)*time.Hour), false)
		if r.State != BoardStateDegraded {
			t.Fatalf("afternoon 404 #%d: state = %q, want degraded", i, r.State)
		}
		if !r.HoldStartedAt.IsZero() {
			t.Fatalf("afternoon 404 #%d set HoldStartedAt early: %v", i, r.HoldStartedAt)
		}
	}

	// A 404 after minGoneConfirmDuration since GoneSince transitions to GoneConfirmed.
	confirmAt := r.GoneSince.Add(minGoneConfirmDuration)
	r = applyAttempt(r, notFound, confirmAt, false)
	if r.State != BoardStateGoneConfirmed {
		t.Fatalf("after 48h + >=3 404s: state = %q, want gone_confirmed", r.State)
	}
	if !r.HoldStartedAt.Equal(confirmAt) || r.NotFoundCount != 4 {
		t.Fatalf("HoldStartedAt=%v NotFoundCount=%d, want %v / 4", r.HoldStartedAt, r.NotFoundCount, confirmAt)
	}

	// 10 consecutive non-404 failures (429, skipped, transient) never clear GoneConfirmed.
	for i := 1; i <= 10; i++ {
		att := transient
		switch i % 3 {
		case 0:
			att = rateLimited
		case 1:
			att = skipped
		}
		at := confirmAt.Add(time.Duration(i) * time.Hour)
		r = applyAttempt(r, att, at, false)
		if r.State != BoardStateGoneConfirmed || !r.isGone(at) || !r.HoldStartedAt.Equal(confirmAt) {
			t.Fatalf("non-404 #%d cleared GoneConfirmed: %+v", i, r)
		}
	}

	// A good read restores Healthy and clears gone state.
	recoverAt := confirmAt.Add(24 * time.Hour)
	r = applyAttempt(r, bhRead(b), recoverAt, false)
	if r.State != BoardStateHealthy || r.isGone(recoverAt) || r.NotFoundCount != 0 || !r.GoneSince.IsZero() || !r.HoldStartedAt.IsZero() {
		t.Fatalf("good read did not restore Healthy: %+v", r)
	}
}

// TestReadBoardsGoneBoardClosesUnmarkedAfterHoldAndRevivesOnRecovery verifies
// the full end-to-end lifecycle through readBoards:
//   - 404 probes confirm the board as GoneConfirmed and start the hold.
//   - During the hold, postings remain Live.
//   - After the hold expires, unmarked/unworked-on postings close to Dead while
//     Protected postings stay Live, and the board transitions to Retired.
//   - If the board recovers later (HTTP 200), it returns to Healthy and revives
//     the closed posting.
func TestReadBoardsGoneBoardClosesUnmarkedAfterHoldAndRevivesOnRecovery(t *testing.T) {
	t.Setenv("VANI_NO_KEYCHAIN", "1")
	state := t.TempDir()
	led, err := ledger.Open(filepath.Join(state, "ledger"))
	if err != nil {
		t.Fatal(err)
	}
	defer led.Close()

	b := sources.Board{ATS: posting.Greenhouse, Token: "vanishco", Company: "VanishCo"}
	base := time.Date(2026, 8, 1, 10, 0, 0, 0, time.UTC)
	curNow := base
	origNow := now
	now = func() time.Time { return curNow }
	defer func() { now = origNow }()

	okBody := `{"jobs":[{"id":1,"title":"Backend Engineer","absolute_url":"https://boards.greenhouse.io/vanishco/jobs/1","content":"Build Go systems.","location":{"name":"Remote"}},{"id":2,"title":"Staff Engineer","absolute_url":"https://boards.greenhouse.io/vanishco/jobs/2","content":"Lead Go systems.","location":{"name":"Remote"}}]}`
	isGone := false
	doer := srctest.NewFunc(func(srctest.Request) (srctest.Reply, bool) {
		if isGone {
			return srctest.Reply{Status: http.StatusNotFound, Body: []byte(`{"error":"not found"}`)}, true
		}
		return srctest.Reply{Status: http.StatusOK, Body: []byte(okBody)}, true
	})

	cfg := config.Default()
	cfg.Watchlist = []sources.Board{b}
	cfg.Liveness.GoneBoardHoldHours = 48 // 2 days for fast test progression

	k1 := posting.Key(b.KeyPrefix() + "1")
	k2 := posting.Key(b.KeyPrefix() + "2")
	protect := func(k posting.Key) bool { return k == k2 }

	runOnce := func(at time.Time) string {
		t.Helper()
		curNow = at
		var warn bytes.Buffer
		w := &wired{cfg: cfg, stateDir: state, led: led, warn: &warn, live: &liveNote{}}
		if _, err := w.readBoards(context.Background(), SourceDeps{Doer: doer}, pipeline.DropPolicy{}, protect); err != nil {
			t.Fatalf("readBoards at %v: %v", at, err)
		}
		return warn.String()
	}

	// Day 0: healthy read seeds both postings.
	runOnce(base)
	if r, ok := led.Get(k1); !ok || r.Status != posting.Live {
		t.Fatalf("day 0 k1 = %v %v", ok, r.Status)
	}

	// Board starts returning 404.
	isGone = true
	runOnce(base.Add(24 * time.Hour)) // 404 #1 (Degraded)
	runOnce(base.Add(48 * time.Hour)) // 404 #2 (Degraded)
	doc, ok, _ := loadBoardHealthAt(boardHealthPath(state), curNow)
	if !ok || doc.Boards["gh:vanishco"].State != BoardStateDegraded {
		t.Fatalf("after 2 404s: state = %q, want degraded", doc.Boards["gh:vanishco"].State)
	}

	// 404 #3 at +72h (48h after GoneSince): enters GoneConfirmed, hold starts.
	runOnce(base.Add(72 * time.Hour))
	doc, _, _ = loadBoardHealthAt(boardHealthPath(state), curNow)
	if doc.Boards["gh:vanishco"].State != BoardStateGoneConfirmed {
		t.Fatalf("after 3rd 404 at +48h: state = %q, want gone_confirmed", doc.Boards["gh:vanishco"].State)
	}
	if r, _ := led.Get(k1); r.Status != posting.Live {
		t.Fatalf("k1 closed before hold expired: %s", r.Status)
	}

	// +96h (24h into 48h hold): still held, nothing closed.
	runOnce(base.Add(96 * time.Hour))
	if r, _ := led.Get(k1); r.Status != posting.Live {
		t.Fatalf("k1 closed mid-hold: %s", r.Status)
	}

	// +120h (48h hold expired): k1 closes to Dead, protected k2 stays Live, board transitions to Retired.
	runOnce(base.Add(120 * time.Hour))
	if r, _ := led.Get(k1); r.Status != posting.Dead {
		t.Fatalf("k1 after hold expiry = %s, want Dead", r.Status)
	}
	if r, _ := led.Get(k2); r.Status != posting.Live {
		t.Fatalf("protected k2 after hold expiry = %s, want Live", r.Status)
	}
	doc, _, _ = loadBoardHealthAt(boardHealthPath(state), curNow)
	if doc.Boards["gh:vanishco"].State != BoardStateRetired {
		t.Fatalf("after hold closure: state = %q, want retired", doc.Boards["gh:vanishco"].State)
	}

	// Board recovers later: returns to Healthy and revives k1.
	isGone = false
	runOnce(base.Add(144 * time.Hour))
	doc, _, _ = loadBoardHealthAt(boardHealthPath(state), curNow)
	if doc.Boards["gh:vanishco"].State != BoardStateHealthy {
		t.Fatalf("after recovery: state = %q, want healthy", doc.Boards["gh:vanishco"].State)
	}
	if r, _ := led.Get(k1); r.Status != posting.Live {
		t.Fatalf("k1 after recovery = %s, want Live", r.Status)
	}
}

// TestReadsEmptyEscalationFollowsGoneHoldPolicy verifies Requirement 6:
// when EscalateEmptyReads is enabled, sustained empty reads on an
// UnknownReadsEmpty adapter (SmartRecruiters) with previously open postings
// escalate to GoneConfirmed, emit a migration alert, and close unmarked
// postings after the hold while preserving Protected postings.
func TestReadsEmptyEscalationFollowsGoneHoldPolicy(t *testing.T) {
	t.Setenv("VANI_NO_KEYCHAIN", "1")
	state := t.TempDir()
	led, err := ledger.Open(filepath.Join(state, "ledger"))
	if err != nil {
		t.Fatal(err)
	}
	defer led.Close()

	b := sources.Board{ATS: posting.SmartRecruiters, Token: "movedsr", Company: "MovedSR"}
	base := time.Date(2026, 9, 1, 10, 0, 0, 0, time.UTC)
	curNow := base
	origNow := now
	now = func() time.Time { return curNow }
	defer func() { now = origNow }()

	// Seed two open postings for SmartRecruiters board.
	k1 := posting.Key(b.KeyPrefix() + "101")
	k2 := posting.Key(b.KeyPrefix() + "102")
	for _, k := range []posting.Key{k1, k2} {
		p := posting.Posting{Key: k, ATS: posting.SmartRecruiters, Company: "MovedSR", Title: "Engineer", Description: "Desc"}
		if err := led.Append(context.Background(), ledger.Event{V: ledger.SchemaVersion, At: base, Key: k, Status: posting.Live, Posting: &p}); err != nil {
			t.Fatal(err)
		}
	}

	doer := srctest.NewFunc(func(srctest.Request) (srctest.Reply, bool) {
		return srctest.Reply{Status: http.StatusOK, Body: []byte(`{"totalFound":0,"offset":0,"limit":100,"content":[]}`)}, true
	})

	cfg := config.Default()
	cfg.Watchlist = []sources.Board{b}
	cfg.Liveness.EscalateEmptyReads = true
	cfg.Liveness.GoneBoardHoldHours = 48
	cfg.Liveness.MassHoldHours = 336 // 14d mass hold; gone-board hold is 48h

	protect := func(k posting.Key) bool { return k == k2 }
	runOnce := func(at time.Time) string {
		t.Helper()
		curNow = at
		var warn bytes.Buffer
		w := &wired{cfg: cfg, stateDir: state, led: led, warn: &warn, live: &liveNote{}}
		if _, err := w.readBoards(context.Background(), SourceDeps{Doer: doer}, pipeline.DropPolicy{}, protect); err != nil {
			t.Fatalf("readBoards at %v: %v", at, err)
		}
		return warn.String()
	}

	// 3 empty reads over 48h trigger escalation on the 3rd read.
	runOnce(base.Add(24 * time.Hour))
	runOnce(base.Add(48 * time.Hour))
	warn3 := runOnce(base.Add(72 * time.Hour))
	if !strings.Contains(warn3, "empty board escalated") || !strings.Contains(warn3, unknownReadsEmptyNoteText) {
		t.Fatalf("expected migration alert on escalation, got:\n%s", warn3)
	}
	doc, _, _ := loadBoardHealthAt(boardHealthPath(state), curNow)
	if doc.Boards["sr:movedsr"].State != BoardStateGoneConfirmed {
		t.Fatalf("state after empty escalation = %q, want gone_confirmed", doc.Boards["sr:movedsr"].State)
	}

	// Next empty read after 48h hold expires closes unmarked k1 and keeps protected k2.
	runOnce(base.Add(120 * time.Hour))
	if r, _ := led.Get(k1); r.Status != posting.Dead {
		t.Fatalf("k1 after empty-escalation hold = %s, want Dead", r.Status)
	}
	if r, _ := led.Get(k2); r.Status != posting.Live {
		t.Fatalf("protected k2 after empty-escalation hold = %s, want Live", r.Status)
	}
	doc, _, _ = loadBoardHealthAt(boardHealthPath(state), curNow)
	if doc.Boards["sr:movedsr"].State != BoardStateRetired {
		t.Fatalf("state after empty-escalation closure = %q, want retired", doc.Boards["sr:movedsr"].State)
	}
}

// TestReconcileBoardRoutesByCapabilities verifies that reconcileBoard routes
// Full, SearchBoard, AlwaysWindowed, and ConditionalWindowed boards purely via
// BoardCapabilities without hardcoded ATS switches.
func TestReconcileBoardRoutesByCapabilities(t *testing.T) {
	t0 := time.Date(2026, 10, 1, 9, 0, 0, 0, time.UTC)

	seedBoard := func(ats posting.ATS, token string) (*wired, sources.Board, []posting.Posting) {
		l := newTestLedger(t)
		b := sources.Board{ATS: ats, Token: token, Company: "TestCo"}
		var all []posting.Posting
		for i := 1; i <= 4; i++ {
			k := posting.Key(fmt.Sprintf("%s%d", b.KeyPrefix(), i))
			p := posting.Posting{Key: k, ATS: ats, Company: "TestCo", Title: "Eng", Description: "Desc"}
			if err := l.Append(context.Background(), ledger.Event{V: ledger.SchemaVersion, At: t0, Key: k, Status: posting.Live, Posting: &p}); err != nil {
				t.Fatal(err)
			}
			all = append(all, p)
		}
		return &wired{cfg: config.Default(), stateDir: t.TempDir(), led: l, warn: &bytes.Buffer{}, live: &liveNote{}}, b, all
	}

	// 1. ListingFull (Greenhouse): ordinary 20h hold kills on day 2.
	t.Run("ListingFull uses OrdinaryHold", func(t *testing.T) {
		w, b, all := seedBoard(posting.Greenhouse, "fullco")
		foldNotes(t, w, b, all[:3], t0.Add(24*time.Hour))
		s, _ := foldNotes(t, w, b, all[:3], t0.Add(48*time.Hour))
		if s.Dead != 1 {
			t.Fatalf("Full board day 2 Dead = %d, want 1", s.Dead)
		}
	})

	// 2. ListingSearchBoard (Himalayas): SearchBoardHold (7d) holds past 48h.
	t.Run("ListingSearchBoard uses SearchBoardHold", func(t *testing.T) {
		w, b, all := seedBoard(posting.Himalayas, "himalayas")
		foldNotes(t, w, b, all[:3], t0.Add(24*time.Hour))
		s, _ := foldNotes(t, w, b, all[:3], t0.Add(48*time.Hour))
		if s.Dead != 0 || s.Held != 1 {
			t.Fatalf("SearchBoard day 2: %+v, want Dead=0 Held=1", s)
		}
	})

	// 3. ListingAlwaysWindowed (ZipRecruiter): always routes to ReconcileWindow even with empty fetch.
	t.Run("ListingAlwaysWindowed uses ReconcileWindow", func(t *testing.T) {
		w, b, all := seedBoard(posting.ZipRecruiter, "ziprecruiter")
		s, _ := foldNotes(t, w, b, nil, t0.Add(24*time.Hour))
		if s.Mass || s.MassMarked != 0 {
			t.Fatalf("AlwaysWindowed empty read: %+v, want Mass=false MassMarked=0", s)
		}
		r, _ := w.led.Get(all[0].Key)
		if r.Annotations[pipeline.MassShortKey] != "short" {
			t.Fatalf("AlwaysWindowed MassShortKey = %q, want short", r.Annotations[pipeline.MassShortKey])
		}
	})

	// 4. ListingConditionalWindowed (Dice): ReconcileWindow when f.Windowed=true, ReconcileSearchBoard when false.
	t.Run("ListingConditionalWindowed switches on f.Windowed", func(t *testing.T) {
		w, b, all := seedBoard(posting.Dice, "dice")
		s, _ := foldNotes(t, w, b, nil, t0.Add(24*time.Hour), boardFetch{Windowed: true})
		if s.Mass {
			t.Fatalf("ConditionalWindowed(windowed=true): Mass=true, want false")
		}
		r, _ := w.led.Get(all[0].Key)
		if r.Annotations[pipeline.MassShortKey] != "short" {
			t.Fatalf("ConditionalWindowed(windowed=true) MassShortKey = %q, want short", r.Annotations[pipeline.MassShortKey])
		}

		w2, b2, all2 := seedBoard(posting.Dice, "dice")
		foldNotes(t, w2, b2, all2[:3], t0.Add(24*time.Hour))
		s2, _ := foldNotes(t, w2, b2, all2[:3], t0.Add(48*time.Hour))
		if s2.Dead != 0 || s2.Held != 1 {
			t.Fatalf("ConditionalWindowed(windowed=false) day 2: %+v, want Dead=0 Held=1 (SearchBoardHold)", s2)
		}
	})
}
