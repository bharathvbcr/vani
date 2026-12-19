package pipeline

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/bharathvbcr/Vani/internal/ledger"
	"github.com/bharathvbcr/Vani/internal/posting"
	"github.com/bharathvbcr/Vani/internal/sources"
)

func seedBoardWithOpenAndDropped(t *testing.T, l ledger.Ledger, b sources.Board, openKeys, droppedKeys []posting.Key, t0 time.Time) {
	t.Helper()
	ctx := context.Background()
	for _, k := range openKeys {
		p := posting.Posting{Key: k, ATS: b.ATS, Title: "Engineer", Company: "Acme", Description: "desc " + string(k)}
		if err := l.Append(ctx, ledger.Event{V: ledger.SchemaVersion, At: t0, SeenAt: t0, Key: k, Status: posting.Live, Posting: &p, Reason: "new"}); err != nil {
			t.Fatal(err)
		}
	}
	for _, k := range droppedKeys {
		p := posting.Posting{Key: k, ATS: b.ATS, Title: "Sales", Company: "Acme", Description: "desc " + string(k)}
		if err := l.Append(ctx, ledger.Event{V: ledger.SchemaVersion, At: t0, SeenAt: t0, Key: k, Status: posting.Live, Posting: &p, Reason: "new"}); err != nil {
			t.Fatal(err)
		}
		if err := l.Append(ctx, ledger.Event{V: ledger.SchemaVersion, At: t0.Add(time.Minute), Key: k, Status: posting.Dropped,
			Annotations: map[string]string{"triage.backend": TitleBackend, "triage.role_fit": "mismatch_domain"}, Reason: "title drop"}); err != nil {
			t.Fatal(err)
		}
	}
}

func TestDroppedLivenessTracksCleanAbsenceAndClearsOnResight(t *testing.T) {
	ctx := context.Background()
	l, err := ledger.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	b := sources.Board{ATS: posting.Greenhouse, Token: "acme"}
	t0 := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)

	openKey := posting.Key("gh:acme:open1")
	dropGone := posting.Key("gh:acme:drop1")
	dropStill := posting.Key("gh:acme:drop2")
	seedBoardWithOpenAndDropped(t, l, b, []posting.Key{openKey}, []posting.Key{dropGone, dropStill}, t0)

	origDropEvent := func(k posting.Key) time.Time {
		r, ok := l.Get(k)
		if !ok {
			t.Fatalf("missing %s", k)
		}
		return r.LastEvent
	}
	drop1Last := origDropEvent(dropGone)

	dl := NewDroppedLiveness()
	rc := NewReconciler(l)
	rc.TrackDroppedLiveness(dl)

	listed := []posting.Posting{
		{Key: openKey, ATS: b.ATS, Title: "Engineer", Company: "Acme", Description: "desc " + string(openKey)},
		{Key: dropStill, ATS: b.ATS, Title: "Sales", Company: "Acme", Description: "desc " + string(dropStill)},
	}

	// Miss 1 at t0+2h: tracked, not yet absent.
	sum1, err := rc.Reconcile(ctx, b, listed, t0.Add(2*time.Hour))
	if err != nil {
		t.Fatalf("Reconcile 1: %v", err)
	}
	if sum1.Open != 1 || sum1.Absent != 0 || sum1.Mass {
		t.Fatalf("open/mass stats must ignore dropped records: %+v", sum1)
	}
	if dl.AbsentSet()[dropGone] {
		t.Fatal("dropped key marked absent after only 1 miss")
	}
	if dl.Len() != 1 {
		t.Fatalf("dl.Len() = %d, want 1", dl.Len())
	}

	// Miss 2 at t0+5h (inside OrdinaryHold): still not absent.
	if _, err := rc.Reconcile(ctx, b, listed, t0.Add(5*time.Hour)); err != nil {
		t.Fatalf("Reconcile 2: %v", err)
	}
	if dl.AbsentSet()[dropGone] {
		t.Fatal("dropped key marked absent inside OrdinaryHold")
	}

	// Miss 3 at t0+24h (past OrdinaryHold): now absent.
	if _, err := rc.Reconcile(ctx, b, listed, t0.Add(24*time.Hour)); err != nil {
		t.Fatalf("Reconcile 3: %v", err)
	}
	absent := dl.AbsentSet()
	if !absent[dropGone] || absent[dropStill] {
		t.Fatalf("AbsentSet = %v, want only %s", absent, dropGone)
	}

	// Verify ledger invariants: Dropped record stayed closed, LastEvent & MissedRuns untouched, KeepsStoredBody still true.
	rGone, _ := l.Get(dropGone)
	if rGone.Status != posting.Dropped || rGone.MissedRuns != 0 || !rGone.LastEvent.Equal(drop1Last) || !KeepsStoredBody(rGone) {
		t.Fatalf("dropped ledger record mutated: status=%s missed=%d lastEvent=%v keepsBody=%v",
			rGone.Status, rGone.MissedRuns, rGone.LastEvent, KeepsStoredBody(rGone))
	}

	// SurfaceVisibility / IsActiveForSurface gates dropped record using AbsentDropped.
	vis := VisibilityOptions{Now: t0.Add(24 * time.Hour), AbsentDropped: absent}
	if got := SurfaceVisibility(rGone, vis); got != VisibilityAbsent {
		t.Fatalf("SurfaceVisibility(absent dropped) = %q, want %q", got, VisibilityAbsent)
	}
	if IsActiveForSurface(rGone, vis) {
		t.Fatal("IsActiveForSurface(absent dropped) = true, want false")
	}
	rStill, _ := l.Get(dropStill)
	if !IsActiveForSurface(rStill, vis) {
		t.Fatal("IsActiveForSurface(present dropped) = false, want true")
	}

	// Save and reload round-trip.
	path := filepath.Join(t.TempDir(), DroppedLivenessFile)
	if err := dl.Save(path, t0.Add(24*time.Hour)); err != nil {
		t.Fatalf("Save: %v", err)
	}
	if dl.Changed() {
		t.Fatal("Changed() should be false after Save")
	}
	loaded, err := LoadDroppedLiveness(path)
	if err != nil {
		t.Fatalf("LoadDroppedLiveness: %v", err)
	}
	if !loaded.AbsentSet()[dropGone] {
		t.Fatalf("reloaded AbsentSet missing %s: %v", dropGone, loaded.AbsentSet())
	}

	// Re-sighting on a full listing clears the absent key without touching LastEvent.
	rc2 := NewReconciler(l)
	rc2.TrackDroppedLiveness(loaded)
	listedAll := append(listed, posting.Posting{Key: dropGone, ATS: b.ATS, Title: "Sales", Company: "Acme", Description: "desc " + string(dropGone)})
	if _, err := rc2.Reconcile(ctx, b, listedAll, t0.Add(48*time.Hour)); err != nil {
		t.Fatalf("Reconcile resight: %v", err)
	}
	if loaded.AbsentSet()[dropGone] || loaded.Len() != 0 {
		t.Fatalf("re-sighted key not cleared: len=%d absent=%v", loaded.Len(), loaded.AbsentSet())
	}
	rGoneAfter, _ := l.Get(dropGone)
	if !rGoneAfter.LastEvent.Equal(drop1Last) {
		t.Fatalf("re-sight moved LastEvent: got %v want %v", rGoneAfter.LastEvent, drop1Last)
	}
}

func TestDroppedLivenessSkipsShortMassAndClockBehindListings(t *testing.T) {
	ctx := context.Background()
	l, err := ledger.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	b := sources.Board{ATS: posting.Greenhouse, Token: "acme"}
	t0 := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)

	open1, open2 := posting.Key("gh:acme:o1"), posting.Key("gh:acme:o2")
	drop1 := posting.Key("gh:acme:d1")
	seedBoardWithOpenAndDropped(t, l, b, []posting.Key{open1, open2}, []posting.Key{drop1}, t0)

	dl := NewDroppedLiveness()
	rc := NewReconciler(l)
	rc.TrackDroppedLiveness(dl)

	onlyOpen := []posting.Posting{
		{Key: open1, ATS: b.ATS, Title: "Engineer", Company: "Acme", Description: "desc " + string(open1)},
		{Key: open2, ATS: b.ATS, Title: "Engineer", Company: "Acme", Description: "desc " + string(open2)},
	}

	// Short / unreadable / window / searchboard listings must not mark dropped postings absent.
	if _, err := rc.ReconcileShort(ctx, b, onlyOpen, t0.Add(2*time.Hour)); err != nil {
		t.Fatal(err)
	}
	if _, err := rc.ReconcileUnreadable(ctx, b, onlyOpen, t0.Add(26*time.Hour)); err != nil {
		t.Fatal(err)
	}
	if _, err := rc.ReconcileWindow(ctx, b, onlyOpen, t0.Add(50*time.Hour)); err != nil {
		t.Fatal(err)
	}
	if _, err := rc.ReconcileSearchBoard(ctx, b, onlyOpen, t0.Add(74*time.Hour)); err != nil {
		t.Fatal(err)
	}
	// Empty listing triggers mass absence (2 open >= EmptyListingMinOpen) and must not mark dropped absent.
	if sum, err := rc.Reconcile(ctx, b, nil, t0.Add(98*time.Hour)); err != nil || !sum.Mass {
		t.Fatalf("empty listing: sum=%+v err=%v, want Mass=true", sum, err)
	}
	// Clock behind (t0+96h is 2h behind the t0+98h events) must not mark dropped absent
	// even though all open postings are listed (so sum.Absent == 0).
	if _, err := rc.Reconcile(ctx, b, onlyOpen, t0.Add(96*time.Hour)); err != nil {
		t.Fatalf("clock behind: %v", err)
	}
	if dl.Len() != 0 || len(dl.AbsentSet()) != 0 {
		t.Fatalf("non-clean listings should not track dropped absence: len=%d absent=%v", dl.Len(), dl.AbsentSet())
	}
}

func TestDroppedLivenessFailSafeLoadAndCapBound(t *testing.T) {
	dir := t.TempDir()

	// Missing file returns empty index without error.
	dl, err := LoadDroppedLiveness(filepath.Join(dir, "missing.json"))
	if err != nil || dl.Len() != 0 {
		t.Fatalf("missing file: dl=%v err=%v", dl, err)
	}

	// Malformed JSON, unknown field, wrong version, bad entry, oversized file all error.
	badCases := []struct {
		name string
		body string
	}{
		{"corrupt json", `{not-json`},
		{"unknown field", `{"v":1,"updated":"2026-12-01T00:00:00Z","items":{},"extra":1}`},
		{"wrong version", `{"v":99,"updated":"2026-12-01T00:00:00Z","items":{}}`},
		{"bad key", `{"v":1,"updated":"2026-12-01T00:00:00Z","items":{"badkey":{"first_missed":"2026-12-01T00:00:00Z","last_missed":"2026-12-01T00:00:00Z","misses":1}}}`},
		{"zero misses", `{"v":1,"updated":"2026-12-01T00:00:00Z","items":{"gh:a:1":{"first_missed":"2026-12-01T00:00:00Z","last_missed":"2026-12-01T00:00:00Z","misses":0}}}`},
	}
	for _, tc := range badCases {
		p := filepath.Join(dir, strings.ReplaceAll(tc.name, " ", "_")+".json")
		if err := os.WriteFile(p, []byte(tc.body), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := LoadDroppedLiveness(p); err == nil {
			t.Errorf("%s: LoadDroppedLiveness succeeded, want error", tc.name)
		}
	}

	// ClearUnwatched removes entries for removed boards.
	t0 := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	dl = NewDroppedLiveness()
	dl.Items["gh:keep:1"] = DroppedMiss{FirstMissed: t0, LastMissed: t0, Misses: 2, Absent: true}
	dl.Items["gh:drop:1"] = DroppedMiss{FirstMissed: t0, LastMissed: t0, Misses: 2, Absent: true}
	n := dl.ClearUnwatched(func(k posting.Key) bool { return strings.HasPrefix(string(k), "gh:keep:") })
	if n != 1 || dl.Len() != 1 || !dl.AbsentSet()["gh:keep:1"] {
		t.Fatalf("ClearUnwatched: n=%d len=%d absent=%v", n, dl.Len(), dl.AbsentSet())
	}
}
