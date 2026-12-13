package pipeline

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/bharathvbcr/Vani/internal/ledger"
	"github.com/bharathvbcr/Vani/internal/posting"
	"github.com/bharathvbcr/Vani/internal/sources"
)

func goneTestBoard() sources.Board {
	return sources.Board{ATS: posting.Greenhouse, Token: "goneco", Company: "GoneCo"}
}

func seedGoneBoardLedger(t *testing.T, b sources.Board, at time.Time, ids ...string) (*ledger.File, []posting.Posting) {
	t.Helper()
	l, err := ledger.Open(filepath.Join(t.TempDir(), "ledger"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = l.Close() })
	var posts []posting.Posting
	for _, id := range ids {
		k := posting.Key(b.KeyPrefix() + id)
		p := posting.Posting{
			Key:         k,
			ATS:         b.ATS,
			Company:     b.Company,
			Title:       "Engineer " + id,
			Description: "Role " + id,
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
		posts = append(posts, p)
	}
	return l, posts
}

func TestReconcileGoneHoldsThenClosesAndPreservesProtectedAndWorkedOn(t *testing.T) {
	ctx := context.Background()
	b := goneTestBoard()
	t0 := time.Date(2026, 6, 1, 9, 0, 0, 0, time.UTC)
	l, posts := seedGoneBoardLedger(t, b, t0, "1", "2", "3")

	protectedKey := posts[1].Key
	workedKey := posts[2].Key
	holdStart := t0.Add(48 * time.Hour)
	hold := 7 * 24 * time.Hour

	opt := GoneOptions{
		Hold:          hold,
		HoldStartedAt: holdStart,
		Reason:        "board not found",
		Protected:     func(k posting.Key) bool { return k == protectedKey },
		WorkedOn:      func(k posting.Key) bool { return k == workedKey },
	}

	// Before hold expires: nothing closes; 1 held, 2 protected/worked-on.
	rep, err := ReconcileGone(ctx, l, b, holdStart.Add(hold-time.Hour), opt)
	if err != nil {
		t.Fatalf("before hold expiry: %v", err)
	}
	if rep.Open != 3 || rep.Held != 1 || rep.Protected != 2 || rep.Closed != 0 {
		t.Fatalf("before hold expiry: got %+v", rep)
	}
	for _, p := range posts {
		r, _ := l.Get(p.Key)
		if r.Status != posting.Live {
			t.Fatalf("posting %s closed early: %s", p.Key, r.Status)
		}
	}

	// After hold expires: unmarked posting closes, protected and worked-on stay Live.
	atExpire := holdStart.Add(hold)
	rep, err = ReconcileGone(ctx, l, b, atExpire, opt)
	if err != nil {
		t.Fatalf("at hold expiry: %v", err)
	}
	if rep.Open != 3 || rep.Held != 0 || rep.Protected != 2 || rep.Closed != 1 {
		t.Fatalf("at hold expiry: got %+v", rep)
	}
	r0, _ := l.Get(posts[0].Key)
	if r0.Status != posting.Dead || r0.Annotations[DiedFromKey] != string(posting.Live) {
		t.Fatalf("unmarked posting = %s (died_from=%q), want Dead from Live", r0.Status, r0.Annotations[DiedFromKey])
	}
	for _, pk := range []posting.Key{protectedKey, workedKey} {
		r, _ := l.Get(pk)
		if r.Status != posting.Live {
			t.Fatalf("protected/worked-on posting %s = %s, want Live", pk, r.Status)
		}
	}

	// Recovery: if the board comes back later and lists posts[0], Reconcile revives it.
	sum, err := Reconcile(ctx, l, b, posts, atExpire.Add(24*time.Hour))
	if err != nil {
		t.Fatalf("recovery reconcile: %v", err)
	}
	if sum.Reappeared != 1 {
		t.Fatalf("recovery Reappeared = %d, want 1 (%+v)", sum.Reappeared, sum)
	}
	r0, _ = l.Get(posts[0].Key)
	if r0.Status != posting.Live {
		t.Fatalf("recovered posting = %s, want Live", r0.Status)
	}
}

func TestReconcileGoneRespectsClockSafety(t *testing.T) {
	ctx := context.Background()
	b := goneTestBoard()
	t0 := time.Date(2026, 6, 1, 9, 0, 0, 0, time.UTC)
	l, posts := seedGoneBoardLedger(t, b, t0, "1")

	t.Run("future HoldStartedAt pauses closure", func(t *testing.T) {
		now := t0.Add(20 * 24 * time.Hour)
		futureHold := now.Add(MaxStampAhead + time.Minute)
		rep, err := ReconcileGone(ctx, l, b, now, GoneOptions{
			Hold:          DefaultGoneBoardHold,
			HoldStartedAt: futureHold,
		})
		if err != nil {
			t.Fatal(err)
		}
		if !rep.ClockBehind || rep.Closed != 0 {
			t.Fatalf("future HoldStartedAt: got %+v, want ClockBehind=true Closed=0", rep)
		}
	})

	t.Run("ledger ahead of clock pauses closure", func(t *testing.T) {
		now := t0.Add(-2 * MaxStampAhead) // behind t0 by 2h (within ClockWindow)
		rep, err := ReconcileGone(ctx, l, b, now, GoneOptions{
			Hold:          OrdinaryHold,
			HoldStartedAt: now.Add(-48 * time.Hour),
		})
		if err != nil {
			t.Fatal(err)
		}
		if !rep.ClockBehind || rep.Closed != 0 {
			t.Fatalf("ledger ahead: got %+v, want ClockBehind=true Closed=0", rep)
		}
		r, _ := l.Get(posts[0].Key)
		if r.Status != posting.Live {
			t.Fatalf("posting closed while clock behind: %s", r.Status)
		}
	})

	t.Run("zero HoldStartedAt holds without closing", func(t *testing.T) {
		rep, err := ReconcileGone(ctx, l, b, t0.Add(30*24*time.Hour), GoneOptions{
			Hold: DefaultGoneBoardHold,
		})
		if err != nil {
			t.Fatal(err)
		}
		if rep.Held != 1 || rep.Closed != 0 {
			t.Fatalf("zero HoldStartedAt: got %+v, want Held=1 Closed=0", rep)
		}
	})

	t.Run("invalid hold rejected", func(t *testing.T) {
		if _, err := ReconcileGone(ctx, l, b, t0.Add(48*time.Hour), GoneOptions{
			Hold:          time.Hour,
			HoldStartedAt: t0,
		}); err == nil {
			t.Fatal("expected error for hold shorter than OrdinaryHold")
		}
	})
}
