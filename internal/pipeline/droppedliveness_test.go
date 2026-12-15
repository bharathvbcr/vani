package pipeline

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/bharathvbcr/Vani/internal/ledger"
	"github.com/bharathvbcr/Vani/internal/posting"
	"github.com/bharathvbcr/Vani/internal/sources"
)

func seedDroppedLivenessBoard(t *testing.T, l ledger.Ledger, b sources.Board, openIDs, droppedIDs []string, at time.Time) (openPosts, droppedPosts []posting.Posting) {
	t.Helper()
	ctx := context.Background()
	mk := func(id string) posting.Posting {
		k := posting.Key(b.KeyPrefix() + id)
		return posting.Posting{
			Key:         k,
			ATS:         b.ATS,
			Company:     b.Company,
			Title:       "Engineer " + id,
			Location:    "Remote",
			URL:         "https://boards.greenhouse.io/" + b.Token + "/jobs/" + id,
			Description: "Build systems " + id,
			PostedAt:    at,
		}
	}
	for _, id := range openIDs {
		p := mk(id)
		if err := l.Append(ctx, ledger.Event{
			V: ledger.SchemaVersion, At: at, SeenAt: at, Key: p.Key, Status: posting.Live, Posting: &p, Reason: "new",
		}); err != nil {
			t.Fatal(err)
		}
		openPosts = append(openPosts, p)
	}
	for _, id := range droppedIDs {
		p := mk(id)
		if err := l.Append(ctx, ledger.Event{
			V: ledger.SchemaVersion, At: at, SeenAt: at, Key: p.Key, Status: posting.Live, Posting: &p, Reason: "new",
		}); err != nil {
			t.Fatal(err)
		}
		if err := l.Append(ctx, ledger.Event{
			V: ledger.SchemaVersion, At: at, Key: p.Key, Status: posting.Dropped, Reason: "title drop",
		}); err != nil {
			t.Fatal(err)
		}
		droppedPosts = append(droppedPosts, p)
	}
	return openPosts, droppedPosts
}

func TestDroppedLivenessCleanFullReconcile(t *testing.T) {
	ctx := context.Background()
	l := openLedger(t)
	b := sources.Board{ATS: posting.Greenhouse, Token: "acme", Company: "Acme"}
	openPosts, droppedPosts := seedDroppedLivenessBoard(t, l, b, []string{"1"}, []string{"2"}, t0)
	droppedKey := droppedPosts[0].Key
	origLastEvent := rec(t, l, droppedKey).LastEvent

	dl := NewDroppedLiveness()
	run := func(listed []posting.Posting, at time.Time) Summary {
		t.Helper()
		rc := NewReconciler(l)
		rc.TrackDroppedLiveness(dl)
		s, err := rc.Reconcile(ctx, b, listed, at)
		if err != nil {
			t.Fatal(err)
		}
		return s
	}

	// Run 1: dropped role absent on clean full listing -> 1 miss, not yet Gone.
	t1 := t0.Add(24 * time.Hour)
	s1 := run(openPosts, t1)
	if s1.Open != 1 || s1.Absent != 0 || s1.Dead != 0 || s1.Mass {
		t.Fatalf("run 1 summary = %+v, want Open=1 Absent=0 Dead=0 Mass=false", s1)
	}
	if !dl.Changed() || dl.Len() != 1 || dl.GoneLen() != 0 {
		t.Fatalf("after run 1: changed=%v len=%d gone=%d, want true/1/0", dl.Changed(), dl.Len(), dl.GoneLen())
	}
	if got := dl.Items[droppedKey]; got.Misses != 1 || !got.FirstMissed.Equal(t1.UTC()) || got.Gone {
		t.Fatalf("after run 1: item = %+v", got)
	}
	if abs := dl.AbsentKeys(); len(abs) != 0 {
		t.Fatalf("after run 1: AbsentKeys = %v, want empty", abs)
	}

	// Run 2: 2 hours later (< OrdinaryHold) -> 2 misses, still not Gone.
	t2 := t1.Add(2 * time.Hour)
	run(openPosts, t2)
	if got := dl.Items[droppedKey]; got.Misses != 2 || !got.FirstMissed.Equal(t1.UTC()) || got.Gone {
		t.Fatalf("after run 2 (inside hold): item = %+v", got)
	}
	if abs := dl.AbsentKeys(); len(abs) != 0 {
		t.Fatalf("after run 2: AbsentKeys = %v, want empty", abs)
	}

	// Run 3: 21 hours after t1 (>= OrdinaryHold) -> Gone=true.
	t3 := t1.Add(OrdinaryHold + time.Hour)
	run(openPosts, t3)
	if got := dl.Items[droppedKey]; got.Misses != 3 || !got.Gone {
		t.Fatalf("after run 3 (past hold): item = %+v", got)
	}
	if abs := dl.AbsentKeys(); !abs[droppedKey] || len(abs) != 1 {
		t.Fatalf("after run 3: AbsentKeys = %v, want [%s]", abs, droppedKey)
	}

	// Verify zero ledger events were appended to the dropped record.
	afterDropRec := rec(t, l, droppedKey)
	if !afterDropRec.LastEvent.Equal(origLastEvent) || afterDropRec.MissedRuns != 0 || afterDropRec.Status != posting.Dropped {
		t.Fatalf("dropped record mutated by sidecar pass: status=%s missed=%d lastEvent=%s (want %s)",
			afterDropRec.Status, afterDropRec.MissedRuns, afterDropRec.LastEvent, origLastEvent)
	}

	// Run 4: still absent after Gone -> no mutation (Changed stays false after save).
	path := filepath.Join(t.TempDir(), DroppedLivenessFile)
	if err := dl.Save(path, t3); err != nil {
		t.Fatal(err)
	}
	if dl.Changed() {
		t.Fatal("Changed() should be false right after Save")
	}
	run(openPosts, t3.Add(24*time.Hour))
	if dl.Changed() {
		t.Fatal("already-Gone dropped record should not mark store Changed on repeat absence")
	}

	// Run 5: dropped role reappears on a clean full listing -> cleared.
	both := append(append([]posting.Posting{}, openPosts...), droppedPosts...)
	run(both, t3.Add(48*time.Hour))
	if !dl.Changed() || dl.Len() != 0 || dl.GoneLen() != 0 || len(dl.AbsentKeys()) != 0 {
		t.Fatalf("after reappearance: changed=%v len=%d gone=%d absent=%v", dl.Changed(), dl.Len(), dl.GoneLen(), dl.AbsentKeys())
	}
	if !rec(t, l, droppedKey).LastEvent.Equal(origLastEvent) {
		t.Fatalf("reappearance on clean listing should not write ledger event for dropped record")
	}
}

func TestDroppedLivenessIgnoresNonCleanListings(t *testing.T) {
	ctx := context.Background()
	l := openLedger(t)
	b := sources.Board{ATS: posting.Greenhouse, Token: "beta", Company: "Beta"}
	openPosts, droppedPosts := seedDroppedLivenessBoard(t, l, b, []string{"1"}, []string{"2"}, t0)
	droppedKey := droppedPosts[0].Key

	dl := NewDroppedLiveness()
	at := t0.Add(24 * time.Hour)

	rc := NewReconciler(l)
	rc.TrackDroppedLiveness(dl)
	if _, err := rc.ReconcilePartial(ctx, b, openPosts, at); err != nil {
		t.Fatal(err)
	}
	if _, err := rc.ReconcileShort(ctx, b, openPosts, at.Add(24*time.Hour)); err != nil {
		t.Fatal(err)
	}
	if _, err := rc.ReconcileUnreadable(ctx, b, openPosts, at.Add(48*time.Hour)); err != nil {
		t.Fatal(err)
	}
	if _, err := rc.ReconcileWindow(ctx, b, openPosts, at.Add(72*time.Hour)); err != nil {
		t.Fatal(err)
	}
	if _, err := rc.ReconcileSearchBoard(ctx, b, openPosts, at.Add(96*time.Hour)); err != nil {
		t.Fatal(err)
	}
	if dl.Len() != 0 || dl.Changed() {
		t.Fatalf("non-clean listings should not touch dropped liveness: len=%d changed=%v", dl.Len(), dl.Changed())
	}

	// Clock-behind run: seed a future event on this board so clock.behind is true.
	futureTime := t0.Add(24 * time.Hour)
	if err := l.Append(ctx, ledger.Event{
		V: ledger.SchemaVersion, At: futureTime, SeenAt: futureTime, Key: openPosts[0].Key, Status: posting.Live, Reason: "future",
	}); err != nil {
		t.Fatal(err)
	}
	rc2 := NewReconciler(l)
	rc2.TrackDroppedLiveness(dl)
	s, err := rc2.Reconcile(ctx, b, nil, t0.Add(1*time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if !s.ClockBehind {
		t.Fatalf("expected ClockBehind=true, got %+v", s)
	}
	if _, ok := dl.Items[droppedKey]; ok || dl.Changed() {
		t.Fatalf("clock-behind run should not record dropped misses: items=%v", dl.Items)
	}
}

func TestDroppedLivenessPreservesMassAbsenceDenominator(t *testing.T) {
	ctx := context.Background()
	l := openLedger(t)
	b := sources.Board{ATS: posting.Greenhouse, Token: "massco", Company: "MassCo"}
	var openIDs, dropIDs []string
	for i := 0; i < 10; i++ {
		openIDs = append(openIDs, fmt.Sprintf("open-%d", i))
	}
	for i := 0; i < 30; i++ {
		dropIDs = append(dropIDs, fmt.Sprintf("drop-%d", i))
	}
	openPosts, _ := seedDroppedLivenessBoard(t, l, b, openIDs, dropIDs, t0)

	dl := NewDroppedLiveness()
	// Leave out 1 of 10 open postings (10% < 25% MassShare) and all 30 dropped postings.
	t1 := t0.Add(24 * time.Hour)
	rc := NewReconciler(l)
	rc.TrackDroppedLiveness(dl)
	s1, err := rc.Reconcile(ctx, b, openPosts[1:], t1)
	if err != nil {
		t.Fatal(err)
	}
	if s1.Open != 10 || s1.Absent != 1 || s1.Mass || s1.Dead != 0 {
		t.Fatalf("run 1 summary = %+v, want Open=10 Absent=1 Mass=false Dead=0", s1)
	}
	if dl.Len() != 30 || dl.GoneLen() != 0 {
		t.Fatalf("after run 1: len=%d gone=%d, want 30/0", dl.Len(), dl.GoneLen())
	}

	// Second run 24h later: 1 open dies ordinarily, 30 drops become Gone in sidecar, Summary.Dead == 1.
	t2 := t1.Add(24 * time.Hour)
	rc2 := NewReconciler(l)
	rc2.TrackDroppedLiveness(dl)
	s2, err := rc2.Reconcile(ctx, b, openPosts[1:], t2)
	if err != nil {
		t.Fatal(err)
	}
	if s2.Open != 10 || s2.Absent != 1 || s2.Mass || s2.Dead != 1 {
		t.Fatalf("run 2 summary = %+v, want Open=10 Absent=1 Mass=false Dead=1", s2)
	}
	if dl.GoneLen() != 30 {
		t.Fatalf("after run 2: gone=%d, want 30", dl.GoneLen())
	}
}

func TestDroppedLivenessClearUnwatchedAndFutureStamp(t *testing.T) {
	dl := NewDroppedLiveness()
	dl.Items["gh:watched:1"] = DroppedMiss{Misses: 2, FirstMissed: t0, Gone: true}
	dl.Items["gh:removed:2"] = DroppedMiss{Misses: 1, FirstMissed: t0}
	watched := WatchedBy([]sources.Board{{ATS: posting.Greenhouse, Token: "watched", Company: "Watched"}})

	n := dl.ClearUnwatched(watched)
	if n != 1 || !dl.Changed() || dl.Len() != 1 {
		t.Fatalf("ClearUnwatched = %d changed=%v len=%d, want 1/true/1", n, dl.Changed(), dl.Len())
	}
	if _, ok := dl.Items["gh:watched:1"]; !ok {
		t.Fatal("watched key was pruned")
	}

	// Future-stamped FirstMissed (> now + MaxStampAhead) restarts cleanly.
	dl2 := NewDroppedLiveness()
	k := posting.Key("gh:watched:9")
	dl2.Items[k] = DroppedMiss{Misses: 1, FirstMissed: t0.Add(48 * time.Hour)}
	dl2.reconcileBoard([]posting.Key{k}, map[posting.Key]recInfo{k: {status: posting.Dropped}}, map[posting.Key]bool{}, t0)
	got := dl2.Items[k]
	if got.Misses != 1 || !got.FirstMissed.Equal(t0.UTC()) || got.Gone {
		t.Fatalf("future-stamped restart = %+v, want Misses=1 FirstMissed=%s Gone=false", got, t0.UTC())
	}
}

func TestDroppedLivenessPersistenceAndAdversarial(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, DroppedLivenessFile)

	// Missing file returns empty store.
	empty, err := LoadDroppedLiveness(path)
	if err != nil || empty.Len() != 0 {
		t.Fatalf("missing file: err=%v len=%d", err, empty.Len())
	}

	// Round-trip save & load.
	empty.Items["gh:acme:1"] = DroppedMiss{Misses: 2, FirstMissed: t0.UTC(), Gone: true}
	empty.Items["gh:acme:2"] = DroppedMiss{Misses: 1, FirstMissed: t0.UTC()}
	if err := empty.Save(path, t0); err != nil {
		t.Fatal(err)
	}
	loaded, err := LoadDroppedLiveness(path)
	if err != nil {
		t.Fatal(err)
	}
	if loaded.Len() != 2 || loaded.GoneLen() != 1 || !loaded.AbsentKeys()["gh:acme:1"] {
		t.Fatalf("loaded = %+v, want 2 items / 1 gone", loaded)
	}

	// Adversarial files must return errors.
	badCases := map[string]string{
		"malformed":     "{not json",
		"wrong_version": `{"v":99,"updated":"2026-10-01T09:00:00Z","items":{}}`,
		"unknown_field": `{"v":1,"updated":"2026-10-01T09:00:00Z","items":{},"extra":true}`,
		"bad_key":       `{"v":1,"updated":"2026-10-01T09:00:00Z","items":{"badkey":{"misses":1,"first_missed":"2026-10-01T09:00:00Z"}}}`,
		"zero_misses":   `{"v":1,"updated":"2026-10-01T09:00:00Z","items":{"gh:a:1":{"misses":0,"first_missed":"2026-10-01T09:00:00Z"}}}`,
		"zero_time":     `{"v":1,"updated":"2026-10-01T09:00:00Z","items":{"gh:a:1":{"misses":1}}}`,
		"gone_low_miss": `{"v":1,"updated":"2026-10-01T09:00:00Z","items":{"gh:a:1":{"misses":1,"first_missed":"2026-10-01T09:00:00Z","gone":true}}}`,
	}
	for name, body := range badCases {
		t.Run(name, func(t *testing.T) {
			p := filepath.Join(dir, name+".json")
			if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
				t.Fatal(err)
			}
			if _, err := LoadDroppedLiveness(p); err == nil {
				t.Fatalf("expected error for %s, got nil", name)
			}
		})
	}
}
