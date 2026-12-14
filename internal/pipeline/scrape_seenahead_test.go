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

// When the very first scrape of a posting is recorded 3 days ahead under a fast
// clock and a subsequent re-scrape runs under a corrected clock, both FirstSeen
// and LastSeenAt repair to the corrected timestamp. Once real time passes the
// original fast-clock timestamp, scrapeSighting still trusts the repaired
// sighting, SurfaceVisibility pauses it as VisibilityPartialStale after 14
// days, and ExpireScrapes marks it Dead after 30 days.
func TestFastFirstScrapeRepairedExpiresAndGoesStale(t *testing.T) {
	ctx := context.Background()
	dir := filepath.Join(t.TempDir(), "ledger")
	l, err := ledger.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()

	const key = posting.Key("pg:ext-scrape:fast-first")
	fixed := time.Now().UTC()
	ahead := fixed.Add(3 * 24 * time.Hour)
	p := posting.Posting{Key: key, Title: "Staff Engineer", ATS: posting.Page}

	// First event under a clock 3 days fast.
	if err := l.Append(ctx, ledger.Event{
		V:       ledger.SchemaVersion,
		At:      ahead,
		SeenAt:  ahead,
		Key:     key,
		Status:  posting.Live,
		Posting: &p,
	}); err != nil {
		t.Fatal(err)
	}
	// Second event: corrected re-scrape under real time.
	if err := l.Append(ctx, ledger.Event{
		V:      ledger.SchemaVersion,
		At:     fixed,
		SeenAt: fixed,
		Key:    key,
		Status: posting.Live,
	}); err != nil {
		t.Fatal(err)
	}

	rec, ok := l.Get(key)
	if !ok {
		t.Fatal("missing record")
	}
	if !rec.FirstSeen.Equal(fixed) || !rec.LastSeenAt.Equal(fixed) {
		t.Fatalf("repaired record: FirstSeen=%v LastSeenAt=%v, want both %v", rec.FirstSeen, rec.LastSeenAt, fixed)
	}

	// After real time passes the original fast-clock timestamp, scrapeSighting still succeeds.
	afterFast := ahead.Add(2 * time.Hour)
	got, ok := scrapeSighting(rec, afterFast)
	if !ok || !got.Equal(fixed) {
		t.Fatalf("scrapeSighting after fast stamp passed = %v, %v; want %v, true", got, ok, fixed)
	}

	// SurfaceVisibility: active before 14 days, VisibilityPartialStale after 14 days.
	if vis := SurfaceVisibility(rec, VisibilityOptions{Now: fixed.Add(DefaultPartialFreshnessTTL - time.Hour)}); vis != VisibleOK {
		t.Fatalf("SurfaceVisibility before TTL = %q, want %q", vis, VisibleOK)
	}
	if vis := SurfaceVisibility(rec, VisibilityOptions{Now: fixed.Add(DefaultPartialFreshnessTTL + time.Hour)}); vis != VisibilityPartialStale {
		t.Fatalf("SurfaceVisibility after 14d = %q, want %q", vis, VisibilityPartialStale)
	}

	// ExpireScrapes after 30 days: first pass defers on the unwitnessed gap guard,
	// second pass marks the posting Dead.
	day30 := fixed.Add(DefaultScrapeExpiry + time.Hour)
	rep1, err := ExpireScrapes(ctx, l, day30, ScrapeExpiryOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if rep1.Deferred != 1 || rep1.Expired != 0 {
		t.Fatalf("first ExpireScrapes at 30d = %+v, want Deferred=1 Expired=0", rep1)
	}
	rep2, err := ExpireScrapes(ctx, l, day30.Add(time.Hour), ScrapeExpiryOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if rep2.Expired != 1 {
		t.Fatalf("second ExpireScrapes at 30d = %+v, want Expired=1", rep2)
	}
	expired, ok := l.Get(key)
	if !ok || expired.Status != posting.Dead {
		t.Fatalf("post-expiry status = %v (ok=%v), want %v", expired.Status, ok, posting.Dead)
	}
}
