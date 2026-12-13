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

// A fast first scrape event sets FirstSeen and LastSeenAt in the future. After
// the clock is corrected and the posting is re-scraped, both FirstSeen and
// LastSeenAt are repaired and persisted, so SurfaceVisibility marks it stale
// and ExpireScrapes closes it on schedule even after real time passes the fast
// stamp.
func TestFastFirstScrapeRepairsFirstSeenAndExpiresOnSchedule(t *testing.T) {
	ctx := context.Background()
	dir := filepath.Join(t.TempDir(), "ledger")
	l, err := ledger.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	const key = posting.Key("pg:ext-scrape:fast-first")
	fixed := time.Now().UTC()
	ahead := fixed.Add(3 * 24 * time.Hour)
	p := posting.Posting{Key: key, Title: "Staff Platform Engineer"}

	first := ledger.Event{V: ledger.SchemaVersion, At: ahead, SeenAt: ahead, Key: key, Status: posting.Live, Posting: &p}
	if err := l.Append(ctx, first); err != nil {
		t.Fatal(err)
	}
	repair := ledger.Event{V: ledger.SchemaVersion, At: fixed, SeenAt: fixed, Key: key, Status: posting.Live}
	if err := l.Append(ctx, repair); err != nil {
		t.Fatal(err)
	}
	if err := l.Close(); err != nil {
		t.Fatal(err)
	}

	// Reopen to ensure the repaired FirstSeen and LastSeenAt survive replay.
	l, err = ledger.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()

	rec, ok := l.Get(key)
	if !ok {
		t.Fatal("missing record")
	}
	if !rec.FirstSeen.Equal(fixed) || !rec.LastSeenAt.Equal(fixed) {
		t.Fatalf("reopened record: FirstSeen=%v LastSeenAt=%v, want %v / %v", rec.FirstSeen, rec.LastSeenAt, fixed, fixed)
	}

	// Past both the fast stamp and PartialFreshnessTTL, scrapeSighting accepts
	// the repaired sighting and SurfaceVisibility marks the posting stale.
	staleNow := fixed.Add(DefaultPartialFreshnessTTL + time.Hour)
	if got, ok := scrapeSighting(rec, staleNow); !ok || !got.Equal(fixed) {
		t.Fatalf("scrapeSighting at %v = %v, %v; want %v, true", staleNow, got, ok, fixed)
	}
	if vis := SurfaceVisibility(rec, VisibilityOptions{Now: staleNow}); vis != VisibilityPartialStale {
		t.Fatalf("SurfaceVisibility = %v, want %v", vis, VisibilityPartialStale)
	}

	// Past DefaultScrapeExpiry, ExpireScrapes defers once for the unwitnessed
	// gap (> ClockWindow) and then closes the posting on the next pass.
	expireNow := fixed.Add(DefaultScrapeExpiry + time.Hour)
	rep1, err := ExpireScrapes(ctx, l, expireNow, ScrapeExpiryOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if rep1.Deferred != 1 || rep1.Expired != 0 {
		t.Fatalf("first ExpireScrapes = %+v, want Deferred=1 Expired=0", rep1)
	}
	rep2, err := ExpireScrapes(ctx, l, expireNow.Add(time.Hour), ScrapeExpiryOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if rep2.Expired != 1 {
		t.Fatalf("second ExpireScrapes = %+v, want Expired=1", rep2)
	}
	deadRec, ok := l.Get(key)
	if !ok || deadRec.Status != posting.Dead {
		t.Fatalf("after expiry: status=%v, want %v", deadRec.Status, posting.Dead)
	}
}
