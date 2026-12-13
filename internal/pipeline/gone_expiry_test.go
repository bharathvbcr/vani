package pipeline

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/bharathvbcr/Vani/internal/ledger"
	"github.com/bharathvbcr/Vani/internal/posting"
	"github.com/bharathvbcr/Vani/internal/sources"
)

func seedBoardPosting(t *testing.T, l ledger.Ledger, ats posting.ATS, token, id string, at time.Time) posting.Key {
	t.Helper()
	k := posting.Key(fmt.Sprintf("%s:%s:%s", ats, token, id))
	p := posting.Posting{
		Key:         k,
		ATS:         ats,
		Company:     token,
		Title:       "Engineer " + id,
		Description: "Build systems.",
		URL:         "https://example.com/jobs/" + id,
	}
	if err := l.Append(context.Background(), ledger.Event{
		V:       ledger.SchemaVersion,
		At:      at,
		Key:     k,
		Status:  posting.Live,
		Posting: &p,
	}); err != nil {
		t.Fatal(err)
	}
	return k
}

func TestExpireGoneBoardsDisabledWhenMaxAgeZero(t *testing.T) {
	ctx := context.Background()
	l := openLedger(t)
	t0 := time.Date(2026, 10, 1, 12, 0, 0, 0, time.UTC)
	k := seedBoardPosting(t, l, posting.Greenhouse, "gone", "1", t0)

	rep, err := ExpireGoneBoards(ctx, l, t0.Add(60*24*time.Hour), GoneBoardExpiryOptions{
		MaxAge: 0,
		Boards: []GoneBoard{{Prefix: "gh:gone:", GoneSince: t0}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if rep != (GoneBoardExpiryReport{}) {
		t.Fatalf("disabled report = %+v, want zero", rep)
	}
	if r, _ := l.Get(k); r.Status != posting.Live {
		t.Fatalf("status = %s, want live", r.Status)
	}
}

func TestExpireGoneBoardsClosesAgedPostingsAndLeavesHealthyBoardsOpen(t *testing.T) {
	ctx := context.Background()
	l := openLedger(t)
	t0 := time.Date(2026, 10, 1, 12, 0, 0, 0, time.UTC)
	kGone := seedBoardPosting(t, l, posting.Greenhouse, "gone", "1", t0)
	kHealthy := seedBoardPosting(t, l, posting.Greenhouse, "healthy", "1", t0)

	goneAt := t0.Add(24 * time.Hour)
	opt := GoneBoardExpiryOptions{
		MaxAge: 14 * 24 * time.Hour,
		Boards: []GoneBoard{{Prefix: "gh:gone:", GoneSince: goneAt}},
	}

	// Day 13 after goneAt: not yet past MaxAge.
	rep, err := ExpireGoneBoards(ctx, l, goneAt.Add(13*24*time.Hour), opt)
	if err != nil {
		t.Fatal(err)
	}
	if rep.Boards != 0 || rep.Expired != 0 || rep.Deferred != 0 {
		t.Fatalf("day 13 report = %+v, want empty", rep)
	}

	// Day 15 after goneAt: gap since LastEvent (16d) > ClockWindow (7d) -> deferred once.
	day15 := goneAt.Add(15 * 24 * time.Hour)
	rep, err = ExpireGoneBoards(ctx, l, day15, opt)
	if err != nil {
		t.Fatal(err)
	}
	if rep.Boards != 1 || rep.Open != 1 || rep.Deferred != 1 || rep.Expired != 0 {
		t.Fatalf("day 15 report = %+v, want Boards=1 Open=1 Deferred=1 Expired=0", rep)
	}
	if r, _ := l.Get(kGone); r.Status != posting.Live {
		t.Fatalf("day 15 status = %s, want live (deferred)", r.Status)
	}

	// Day 16 after goneAt: within ClockWindow of deferral -> expires to Dead.
	day16 := day15.Add(24 * time.Hour)
	rep, err = ExpireGoneBoards(ctx, l, day16, opt)
	if err != nil {
		t.Fatal(err)
	}
	if rep.Boards != 1 || rep.Open != 1 || rep.Expired != 1 || rep.Deferred != 0 {
		t.Fatalf("day 16 report = %+v, want Boards=1 Open=1 Expired=1", rep)
	}
	rGone, _ := l.Get(kGone)
	if rGone.Status != posting.Dead {
		t.Fatalf("gone posting status = %s, want dead", rGone.Status)
	}
	if rGone.Annotations[DiedFromKey] != string(posting.Live) {
		t.Fatalf("DiedFromKey = %q, want %q", rGone.Annotations[DiedFromKey], posting.Live)
	}
	if rHealthy, _ := l.Get(kHealthy); rHealthy.Status != posting.Live {
		t.Fatalf("healthy board posting status = %s, want live", rHealthy.Status)
	}
}

func TestExpireGoneBoardsSkipsProtectedAndWorkedOn(t *testing.T) {
	ctx := context.Background()
	l := openLedger(t)
	t0 := time.Date(2026, 10, 1, 12, 0, 0, 0, time.UTC)
	kPlain := seedBoardPosting(t, l, posting.Greenhouse, "gone", "plain", t0)
	kMarked := seedBoardPosting(t, l, posting.Greenhouse, "gone", "marked", t0)
	kWorked := seedBoardPosting(t, l, posting.Greenhouse, "gone", "worked", t0)

	// 2-day MaxAge checked at 50h (within 72h ClockWindow) expires immediately.
	opt := GoneBoardExpiryOptions{
		MaxAge:    2 * 24 * time.Hour,
		Boards:    []GoneBoard{{Prefix: "gh:gone:", GoneSince: t0}},
		Protected: func(k posting.Key) bool { return k == kMarked },
		WorkedOn:  func(k posting.Key) bool { return k == kWorked },
	}
	rep, err := ExpireGoneBoards(ctx, l, t0.Add(50*time.Hour), opt)
	if err != nil {
		t.Fatal(err)
	}
	if rep.Open != 3 || rep.Expired != 1 || rep.Protected != 2 {
		t.Fatalf("report = %+v, want Open=3 Expired=1 Protected=2", rep)
	}
	if r, _ := l.Get(kPlain); r.Status != posting.Dead {
		t.Fatalf("plain status = %s, want dead", r.Status)
	}
	if r, _ := l.Get(kMarked); r.Status != posting.Live {
		t.Fatalf("marked status = %s, want live", r.Status)
	}
	if r, _ := l.Get(kWorked); r.Status != posting.Live {
		t.Fatalf("worked status = %s, want live", r.Status)
	}
}

func TestExpireGoneBoardsClockSkewGuards(t *testing.T) {
	ctx := context.Background()
	t0 := time.Date(2026, 10, 1, 12, 0, 0, 0, time.UTC)

	t.Run("clock behind newest ledger event skips expiry", func(t *testing.T) {
		l := openLedger(t)
		k := seedBoardPosting(t, l, posting.Greenhouse, "gone", "1", t0)
		// A later event stamped at t0+5d makes a run at t0+4d look behind.
		seedBoardPosting(t, l, posting.Greenhouse, "gone", "2", t0.Add(5*24*time.Hour))

		rep, err := ExpireGoneBoards(ctx, l, t0.Add(4*24*time.Hour), GoneBoardExpiryOptions{
			MaxAge: 3 * 24 * time.Hour,
			Boards: []GoneBoard{{Prefix: "gh:gone:", GoneSince: t0}},
		})
		if err != nil {
			t.Fatal(err)
		}
		if !rep.ClockBehind || rep.Expired != 0 {
			t.Fatalf("report = %+v, want ClockBehind=true Expired=0", rep)
		}
		if r, _ := l.Get(k); r.Status != posting.Live {
			t.Fatalf("status = %s, want live", r.Status)
		}
	})

	t.Run("future-skewed GoneSince fails safe", func(t *testing.T) {
		l := openLedger(t)
		k := seedBoardPosting(t, l, posting.Greenhouse, "gone", "1", t0)
		now := t0.Add(4 * 24 * time.Hour)
		rep, err := ExpireGoneBoards(ctx, l, now, GoneBoardExpiryOptions{
			MaxAge: 3 * 24 * time.Hour,
			Boards: []GoneBoard{{Prefix: "gh:gone:", GoneSince: now.Add(MaxStampAhead + time.Hour)}},
		})
		if err != nil {
			t.Fatal(err)
		}
		if rep.Boards != 0 || rep.Expired != 0 {
			t.Fatalf("report = %+v, want empty", rep)
		}
		if r, _ := l.Get(k); r.Status != posting.Live {
			t.Fatalf("status = %s, want live", r.Status)
		}
	})
}

func TestExpireGoneBoardsRevivesCleanlyOnBoardRecovery(t *testing.T) {
	ctx := context.Background()
	l := openLedger(t)
	t0 := time.Date(2026, 10, 1, 12, 0, 0, 0, time.UTC)
	k := seedBoardPosting(t, l, posting.Greenhouse, "gone", "1", t0)

	day2 := t0.Add(50 * time.Hour)
	rep, err := ExpireGoneBoards(ctx, l, day2, GoneBoardExpiryOptions{
		MaxAge: 2 * 24 * time.Hour,
		Boards: []GoneBoard{{Prefix: "gh:gone:", GoneSince: t0}},
	})
	if err != nil || rep.Expired != 1 {
		t.Fatalf("expire = %+v, %v", rep, err)
	}
	if r, _ := l.Get(k); r.Status != posting.Dead {
		t.Fatalf("status = %s, want dead", r.Status)
	}

	// Board comes back with HTTP 200 and lists the posting again -> Reconcile revives it.
	b := sources.Board{ATS: posting.Greenhouse, Token: "gone", Company: "Gone"}
	p := posting.Posting{
		Key:         k,
		ATS:         posting.Greenhouse,
		Company:     "Gone",
		Title:       "Engineer 1",
		Description: "Build systems.",
		URL:         "https://example.com/jobs/1",
	}
	rec := NewReconciler(l)
	sum, err := rec.Reconcile(ctx, b, []posting.Posting{p}, day2.Add(24*time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if sum.Reappeared != 1 {
		t.Fatalf("reconcile summary = %+v, want Reappeared=1", sum)
	}
	if r, _ := l.Get(k); r.Status != posting.Live {
		t.Fatalf("revived status = %s, want live", r.Status)
	}
}

func TestExpireGoneBoardsRejectsOutOfRangeMaxAge(t *testing.T) {
	l := openLedger(t)
	t0 := time.Date(2026, 10, 1, 12, 0, 0, 0, time.UTC)
	for _, d := range []time.Duration{-time.Hour, time.Hour, MaxGoneBoardExpiry + 24*time.Hour} {
		if _, err := ExpireGoneBoards(context.Background(), l, t0, GoneBoardExpiryOptions{MaxAge: d}); err == nil || !strings.Contains(err.Error(), "gone board expiry max age") {
			t.Errorf("MaxAge=%s: err=%v, want out-of-range error", d, err)
		}
	}
}
