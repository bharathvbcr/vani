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
