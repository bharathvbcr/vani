package ledger

import (
	"context"
	"testing"
	"time"

	"github.com/bharathvbcr/Vani/internal/posting"
)

// A sighting recorded while the clock ran 40 days fast must not pin
// LastSeenAt in the future once the clock is corrected: the next verified
// sighting replaces it, live and after replay. An ordinary out-of-order older
// sighting still leaves LastSeenAt where it is.
func TestFutureSightingIsRepairedByACorrectedSighting(t *testing.T) {
	const key = "pg:ext-scrape:ahead"
	ctx := context.Background()
	dir := t.TempDir()
	f := mustOpen(t, dir)
	p := posting.Posting{Key: key, Title: "Staff Engineer"}

	first := ev(key, posting.Live, t0)
	first.SeenAt, first.Posting = t0, &p
	ahead := t0.Add(40 * 24 * time.Hour) // the clock ran fast for one run
	fast := ev(key, posting.Live, ahead)
	fast.SeenAt = ahead
	fixed := t0.Add(24 * time.Hour) // the clock was corrected
	again := ev(key, posting.Live, fixed)
	again.SeenAt = fixed
	for _, e := range []Event{first, fast, again} {
		if err := f.Append(ctx, e); err != nil {
			t.Fatal(err)
		}
	}
	check := func(when string, f *File) {
		t.Helper()
		r, ok := f.Get(key)
		if !ok {
			t.Fatalf("%s: missing record", when)
		}
		if !r.LastSeenAt.Equal(fixed) {
			t.Fatalf("%s: LastSeenAt = %v, want the corrected sighting %v (not the fast clock's %v)", when, r.LastSeenAt, fixed, ahead)
		}
	}
	check("live", f)

	// Within the bound, an older sighting is out of order and ignored.
	old := ev(key, posting.Live, fixed.Add(30*time.Minute))
	old.SeenAt = t0
	if err := f.Append(ctx, old); err != nil {
		t.Fatal(err)
	}
	check("after an older sighting", f)
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	g := mustOpen(t, dir)
	defer g.Close()
	check("replay", g)
}

func TestNewerSighting(t *testing.T) {
	for _, tc := range []struct {
		name             string
		stored, seen, at time.Time
		want             bool
	}{
		{"first sighting", time.Time{}, t0, t0, true},
		{"later sighting", t0, t0.Add(time.Minute), t0.Add(time.Minute), true},
		{"older sighting, stored agrees with the clock", t0, t0.Add(-time.Hour), t0, false},
		{"equal sighting", t0, t0, t0, false},
		{"stored exactly at the bound", t0.Add(MaxSeenAhead), t0, t0, false},
		{"stored past the bound", t0.Add(MaxSeenAhead + time.Second), t0, t0, true},
	} {
		if got := newerSighting(tc.stored, tc.seen, tc.at); got != tc.want {
			t.Errorf("%s: newerSighting = %v, want %v", tc.name, got, tc.want)
		}
	}
}
