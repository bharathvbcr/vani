package pipeline

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/bharathvbcr/Vani/internal/ledger"
	"github.com/bharathvbcr/Vani/internal/posting"
)

// One run with the clock 3 days fast, then a corrected re-scrape: expiry and
// visibility read the corrected sighting instead of rejecting a future one
// (review on #383, internal/ledger/file.go). The ledger tests the fast stamp
// against its own clock, here the real one, so the times are set around it.
func TestCorrectedRescrapeRepairsAFutureSighting(t *testing.T) {
	ctx := context.Background()
	l, err := ledger.Open(filepath.Join(t.TempDir(), "ledger"))
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	const key = posting.Key("pg:ext-scrape:ahead")
	fixed := time.Now().UTC()
	t0 := fixed.Add(-24 * time.Hour)
	p := posting.Posting{Key: key, Title: "Platform Engineer"}
	for _, at := range []time.Time{t0, fixed.Add(3 * 24 * time.Hour), fixed} {
		e := ledger.Event{V: ledger.SchemaVersion, At: at, SeenAt: at, Key: key, Status: posting.Live}
		if at.Equal(t0) {
			e.Posting = &p
		}
		if err := l.Append(ctx, e); err != nil {
			t.Fatal(err)
		}
	}
	rec, ok := l.Get(key)
	if !ok {
		t.Fatal("missing record")
	}
	got, ok := scrapeSighting(rec, fixed.Add(15*24*time.Hour))
	if !ok || !got.Equal(fixed) {
		t.Fatalf("scrapeSighting = %v, %v; want the corrected sighting %v", got, ok, fixed)
	}
}

// A scraped posting whose very first event was written by a fast clock gets
// both FirstSeen and LastSeenAt repaired by the next corrected rescrape. Once
// real time catches up to and passes the original fast FirstSeen, scrapeSighting,
// lastSightingOf, and ExpireScrapes all accept the repaired sighting and expire
// the stale posting on schedule (live and after full replay).
func TestFastClockInitialFirstSeenExpiresOnSchedule(t *testing.T) {
	ctx := context.Background()
	dir := filepath.Join(t.TempDir(), "ledger")
	l, err := ledger.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	const key = posting.Key("pg:ext-scrape:fast-first")
	fixed := time.Now().UTC().Truncate(time.Second)
	ahead := fixed.Add(3 * 24 * time.Hour)
	p := posting.Posting{Key: key, Title: "Staff Engineer"}

	first := ledger.Event{
		V:       ledger.SchemaVersion,
		At:      ahead,
		SeenAt:  ahead,
		Key:     key,
		Status:  posting.Live,
		Posting: &p,
	}
	if err := l.Append(ctx, first); err != nil {
		t.Fatal(err)
	}
	corrected := ledger.Event{
		V:      ledger.SchemaVersion,
		At:     fixed,
		SeenAt: fixed,
		Key:    key,
		Status: posting.Live,
	}
	if err := l.Append(ctx, corrected); err != nil {
		t.Fatal(err)
	}
	if err := l.Close(); err != nil {
		t.Fatal(err)
	}

	// Reopen to verify full replay preserves repaired FirstSeen and LastSeenAt.
	reopened, err := ledger.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()

	rec, ok := reopened.Get(key)
	if !ok {
		t.Fatal("missing record after reopen")
	}
	if !rec.FirstSeen.Equal(fixed) || !rec.LastSeenAt.Equal(fixed) {
		t.Fatalf("after reopen: FirstSeen=%v LastSeenAt=%v, want both %v", rec.FirstSeen, rec.LastSeenAt, fixed)
	}

	// Real time has now passed the original fast FirstSeen and exceeded DefaultScrapeExpiry.
	evalNow := fixed.Add(DefaultScrapeExpiry + 24*time.Hour)
	if !evalNow.After(ahead) {
		t.Fatalf("evalNow %v must be after ahead %v", evalNow, ahead)
	}
	if got, ok := scrapeSighting(rec, evalNow); !ok || !got.Equal(fixed) {
		t.Fatalf("scrapeSighting = %v, %v; want %v, true", got, ok, fixed)
	}
	if got, ok := lastSightingOf(rec, evalNow); !ok || !got.Equal(fixed) {
		t.Fatalf("lastSightingOf = %v, %v; want %v, true", got, ok, fixed)
	}
	if vis := SurfaceVisibility(rec, VisibilityOptions{Now: evalNow}); vis != VisibilityPartialStale {
		t.Fatalf("SurfaceVisibility = %q, want %q", vis, VisibilityPartialStale)
	}

	// First ExpireScrapes pass defers one read due to the unwitnessed gap guard.
	rep1, err := ExpireScrapes(ctx, reopened, evalNow, ScrapeExpiryOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if rep1.Deferred != 1 || rep1.Expired != 0 {
		t.Fatalf("pass 1 report = %+v, want Deferred=1 Expired=0", rep1)
	}

	// Second pass within ClockWindow expires the stale posting.
	rep2, err := ExpireScrapes(ctx, reopened, evalNow.Add(time.Hour), ScrapeExpiryOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if rep2.Expired != 1 {
		t.Fatalf("pass 2 report = %+v, want Expired=1", rep2)
	}
	after, ok := reopened.Get(key)
	if !ok {
		t.Fatal("missing record after expiry")
	}
	if after.Status != posting.Dead {
		t.Fatalf("status after expiry = %q, want %q", after.Status, posting.Dead)
	}
}
