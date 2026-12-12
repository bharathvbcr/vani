package pipeline

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/bharathvbcr/Vani/internal/ledger"
	"github.com/bharathvbcr/Vani/internal/posting"
	"github.com/bharathvbcr/Vani/internal/sources"
)

func scrapePosting(t *testing.T, token, url, title string) (sources.Board, posting.Posting) {
	t.Helper()
	k, err := posting.PageKey(token, url)
	if err != nil {
		t.Fatal(err)
	}
	b := sources.Board{ATS: posting.Page, Token: token, Company: "Acme"}
	p := posting.Posting{
		Key: k, ATS: posting.Page, Company: "Acme", Title: title, Location: "Remote",
		URL: url, Description: "role description",
	}
	return b, p
}

// Open, unmarked, unrefreshed pg:*-scrape:* postings defer once across an
// unwitnessed gap (> ClockWindow), then expire to Dead on the next run with
// DiedFromKey and an explicit reason, leaving watched boards untouched.
func TestExpireScrapesClosesStaleScrapesAndLeavesWatchedBoardsOpen(t *testing.T) {
	l := openLedger(t)
	rc := NewReconciler(l)

	liBoard, liPost := scrapePosting(t, "www-linkedin-com-scrape", "https://www.linkedin.com/jobs/view/1001", "Staff Engineer")
	gdBoard, gdPost := scrapePosting(t, "www-glassdoor-co-uk-scrape", "https://www.glassdoor.co.uk/job-listing/1002", "Platform Engineer")
	ghPost := ghJob(t, "9001", "Watched Role", "Remote", "https://boards.greenhouse.io/acme/jobs/9001")

	if _, err := rc.ReconcilePartial(ctx, liBoard, []posting.Posting{liPost}, t0); err != nil {
		t.Fatal(err)
	}
	if _, err := rc.ReconcilePartial(ctx, gdBoard, []posting.Posting{gdPost}, t0); err != nil {
		t.Fatal(err)
	}
	// Mark Glassdoor scrape as Digested to verify DiedFromKey preserves Digested.
	if err := l.Append(ctx, ledger.Event{V: ledger.SchemaVersion, At: t0.Add(time.Hour), Key: gdPost.Key, Status: posting.Digested}); err != nil {
		t.Fatal(err)
	}
	if _, err := rc.Reconcile(ctx, board, []posting.Posting{ghPost}, t0); err != nil {
		t.Fatal(err)
	}

	// Day 29: still fresh, nothing deferred or expired.
	day29 := t0.Add(29 * 24 * time.Hour)
	rep, err := ExpireScrapes(ctx, l, day29, ScrapeExpiryOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if rep.Open != 2 || rep.Expired != 0 || rep.Deferred != 0 {
		t.Fatalf("day 29: %+v, want Open=2 Expired=0 Deferred=0", rep)
	}

	// Day 31: unwitnessed gap (> ClockWindow) defers both for one read.
	day31 := t0.Add(31 * 24 * time.Hour)
	rep, err = ExpireScrapes(ctx, l, day31, ScrapeExpiryOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if rep.Open != 2 || rep.Expired != 0 || rep.Deferred != 2 {
		t.Fatalf("day 31: %+v, want Open=2 Expired=0 Deferred=2", rep)
	}
	if r := rec(t, l, liPost.Key); r.Status != posting.Live {
		t.Fatalf("deferred linkedin scrape status = %s, want Live", r.Status)
	}
	if r := rec(t, l, gdPost.Key); r.Status != posting.Digested {
		t.Fatalf("deferred glassdoor scrape status = %s, want Digested", r.Status)
	}

	// Day 32 (24h later, <= ClockWindow): both confirmed and expired to Dead.
	day32 := day31.Add(24 * time.Hour)
	rep, err = ExpireScrapes(ctx, l, day32, ScrapeExpiryOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if rep.Open != 2 || rep.Expired != 2 || rep.Deferred != 0 {
		t.Fatalf("day 32: %+v, want Open=2 Expired=2 Deferred=0", rep)
	}

	liRec := rec(t, l, liPost.Key)
	if liRec.Status != posting.Dead || liRec.Annotations[DiedFromKey] != string(posting.Live) {
		t.Fatalf("linkedin scrape = %s died_from=%q, want Dead from Live", liRec.Status, liRec.Annotations[DiedFromKey])
	}
	gdRec := rec(t, l, gdPost.Key)
	if gdRec.Status != posting.Dead || gdRec.Annotations[DiedFromKey] != string(posting.Digested) {
		t.Fatalf("glassdoor scrape = %s died_from=%q, want Dead from Digested", gdRec.Status, gdRec.Annotations[DiedFromKey])
	}
	// Watched board posting is untouched.
	wantLive(t, l, ghPost.Key)
}

// Marked (Protected) and worked-on (WorkedOn) scrapes are skipped by expiry.
func TestExpireScrapesSkipsProtectedAndWorkedOn(t *testing.T) {
	l := openLedger(t)
	rc := NewReconciler(l)

	liBoard, marked := scrapePosting(t, "www-linkedin-com-scrape", "https://www.linkedin.com/jobs/view/2001", "Marked Role")
	_, worked := scrapePosting(t, "www-linkedin-com-scrape", "https://www.linkedin.com/jobs/view/2002", "Worked Role")
	_, plain := scrapePosting(t, "www-linkedin-com-scrape", "https://www.linkedin.com/jobs/view/2003", "Plain Role")

	if _, err := rc.ReconcilePartial(ctx, liBoard, []posting.Posting{marked, worked, plain}, t0); err != nil {
		t.Fatal(err)
	}

	opt := ScrapeExpiryOptions{
		Protected: func(k posting.Key) bool { return k == marked.Key },
		WorkedOn:  func(k posting.Key) bool { return k == worked.Key },
	}
	day31 := t0.Add(31 * 24 * time.Hour)
	rep1, err := ExpireScrapes(ctx, l, day31, opt)
	if err != nil {
		t.Fatal(err)
	}
	if rep1.Protected != 2 || rep1.Deferred != 1 || rep1.Expired != 0 {
		t.Fatalf("day 31: %+v, want Protected=2 Deferred=1 Expired=0", rep1)
	}

	day32 := day31.Add(24 * time.Hour)
	rep2, err := ExpireScrapes(ctx, l, day32, opt)
	if err != nil {
		t.Fatal(err)
	}
	if rep2.Protected != 2 || rep2.Expired != 1 || rep2.Deferred != 0 {
		t.Fatalf("day 32: %+v, want Protected=2 Expired=1 Deferred=0", rep2)
	}
	wantLive(t, l, marked.Key, worked.Key)
	if r := rec(t, l, plain.Key); r.Status != posting.Dead {
		t.Fatalf("plain scrape = %s, want Dead", r.Status)
	}
}

// Clock-skew guards prevent a jumped or set-back clock from closing fresh
// scrapes early.
func TestExpireScrapesClockSkewGuards(t *testing.T) {
	t.Run("forward_jump_then_corrected_stays_open", func(t *testing.T) {
		l := openLedger(t)
		rc := NewReconciler(l)
		b, p := scrapePosting(t, "www-linkedin-com-scrape", "https://www.linkedin.com/jobs/view/3001", "Jump Role")
		if _, err := rc.ReconcilePartial(ctx, b, []posting.Posting{p}, t0); err != nil {
			t.Fatal(err)
		}
		// Clock jumps ahead 40 days: unwitnessed gap defers instead of expiring.
		jumped := t0.Add(40 * 24 * time.Hour)
		rep, err := ExpireScrapes(ctx, l, jumped, ScrapeExpiryOptions{})
		if err != nil {
			t.Fatal(err)
		}
		if rep.Deferred != 1 || rep.Expired != 0 {
			t.Fatalf("jumped: %+v, want Deferred=1 Expired=0", rep)
		}
		wantLive(t, l, p.Key)

		// Clock returns to day 5 (real time): posting is still fresh and stays open.
		realNow := t0.Add(5 * 24 * time.Hour)
		rep, err = ExpireScrapes(ctx, l, realNow, ScrapeExpiryOptions{})
		if err != nil {
			t.Fatal(err)
		}
		if rep.Expired != 0 || rep.Deferred != 0 {
			t.Fatalf("corrected: %+v, want Expired=0 Deferred=0", rep)
		}
		wantLive(t, l, p.Key)
	})

	t.Run("clock_behind_freezes_expiry", func(t *testing.T) {
		l := openLedger(t)
		rc := NewReconciler(l)
		b, old := scrapePosting(t, "www-linkedin-com-scrape", "https://www.linkedin.com/jobs/view/3002", "Old Role")
		_, fresh := scrapePosting(t, "www-linkedin-com-scrape", "https://www.linkedin.com/jobs/view/3003", "Future Role")
		if _, err := rc.ReconcilePartial(ctx, b, []posting.Posting{old}, t0); err != nil {
			t.Fatal(err)
		}
		day31 := t0.Add(31 * 24 * time.Hour)
		// Another scrape has a LastEvent 24h ahead of day31 (within ClockWindow):
		// clock looks behind, so expiry freezes completely.
		if _, err := rc.ReconcilePartial(ctx, b, []posting.Posting{fresh}, day31.Add(24*time.Hour)); err != nil {
			t.Fatal(err)
		}
		rep, err := ExpireScrapes(ctx, l, day31, ScrapeExpiryOptions{})
		if err != nil {
			t.Fatal(err)
		}
		if !rep.ClockBehind || rep.Expired != 0 || rep.Deferred != 0 {
			t.Fatalf("clock behind: %+v, want ClockBehind=true Expired=0 Deferred=0", rep)
		}
		wantLive(t, l, old.Key)
	})

	t.Run("unreadable_stamp_skips_expiry", func(t *testing.T) {
		l := openLedger(t)
		rc := NewReconciler(l)
		b, p := scrapePosting(t, "www-linkedin-com-scrape", "https://www.linkedin.com/jobs/view/3004", "Bad Stamp Role")
		if _, err := rc.ReconcilePartial(ctx, b, []posting.Posting{p}, t0); err != nil {
			t.Fatal(err)
		}
		if err := l.Append(ctx, ledger.Event{
			V: ledger.SchemaVersion, At: t0.Add(time.Hour), Key: p.Key, Status: posting.Live,
			Annotations: map[string]string{ScrapeSeenAtKey: "not-a-timestamp"},
		}); err != nil {
			t.Fatal(err)
		}
		rep, err := ExpireScrapes(ctx, l, t0.Add(40*24*time.Hour), ScrapeExpiryOptions{})
		if err != nil {
			t.Fatal(err)
		}
		if rep.Expired != 0 || rep.Deferred != 0 {
			t.Fatalf("unreadable stamp: %+v, want Expired=0 Deferred=0", rep)
		}
		wantLive(t, l, p.Key)
	})
}

// Re-scraping an unchanged posting refreshes its staleness clock; re-scraping
// an expired posting revives it cleanly via "reappeared" to its DiedFromKey
// status.
func TestExpireScrapesRefreshAndRevive(t *testing.T) {
	l := openLedger(t)
	rc := NewReconciler(l)
	b, p := scrapePosting(t, "www-glassdoor-com-scrape", "https://www.glassdoor.com/job-listing/4001", "Senior Engineer")

	if _, err := rc.ReconcilePartial(ctx, b, []posting.Posting{p}, t0); err != nil {
		t.Fatal(err)
	}
	if err := l.Append(ctx, ledger.Event{V: ledger.SchemaVersion, At: t0.Add(time.Hour), Key: p.Key, Status: posting.Digested}); err != nil {
		t.Fatal(err)
	}

	// Re-scrape on day 20: refreshes ScrapeSeenAtKey so day 35 is still fresh.
	day20 := t0.Add(20 * 24 * time.Hour)
	rc = NewReconciler(l)
	s, err := rc.ReconcilePartial(ctx, b, []posting.Posting{p}, day20)
	if err != nil {
		t.Fatal(err)
	}
	if s.Refreshed != 1 {
		t.Fatalf("day 20 re-scrape summary %+v, want Refreshed=1", s)
	}
	rep, err := ExpireScrapes(ctx, l, t0.Add(35*24*time.Hour), ScrapeExpiryOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if rep.Expired != 0 || rep.Deferred != 0 {
		t.Fatalf("day 35 after day-20 refresh: %+v, want still fresh", rep)
	}

	// Expire after day 51 (defer) and day 52 (expire).
	day51 := day20.Add(31 * 24 * time.Hour)
	if _, err := ExpireScrapes(ctx, l, day51, ScrapeExpiryOptions{}); err != nil {
		t.Fatal(err)
	}
	day52 := day51.Add(24 * time.Hour)
	if rep, err := ExpireScrapes(ctx, l, day52, ScrapeExpiryOptions{}); err != nil || rep.Expired != 1 {
		t.Fatalf("day 52: %+v %v, want Expired=1", rep, err)
	}
	if r := rec(t, l, p.Key); r.Status != posting.Dead || r.Annotations[DiedFromKey] != string(posting.Digested) {
		t.Fatalf("expired record = %s died_from=%q, want Dead from Digested", r.Status, r.Annotations[DiedFromKey])
	}

	// Re-scrape on day 55: revives cleanly via "reappeared" back to Digested.
	day55 := day52.Add(3 * 24 * time.Hour)
	rc = NewReconciler(l)
	s, err = rc.ReconcilePartial(ctx, b, []posting.Posting{p}, day55)
	if err != nil {
		t.Fatal(err)
	}
	if s.Reappeared != 1 {
		t.Fatalf("revive summary %+v, want Reappeared=1", s)
	}
	r := rec(t, l, p.Key)
	if r.Status != posting.Digested || r.Annotations[DiedFromKey] != "" {
		t.Fatalf("revived record = %s died_from=%q, want Digested with cleared died_from", r.Status, r.Annotations[DiedFromKey])
	}
}

func TestExpireScrapesRejectsOutOfRangeMaxAge(t *testing.T) {
	l := openLedger(t)
	for _, d := range []time.Duration{-time.Hour, time.Hour, MaxScrapeExpiry + 24*time.Hour} {
		if _, err := ExpireScrapes(context.Background(), l, t0, ScrapeExpiryOptions{MaxAge: d}); err == nil || !strings.Contains(err.Error(), "scrape expiry max age") {
			t.Errorf("MaxAge=%s: err=%v, want range error", d, err)
		}
	}
}

// Day-30 deferral advances LastEvent to now while preserving ScrapeSeenAtKey at
// t0: SurfaceVisibility must keep the record VisibilityPartialStale and Advance
// must skip it in the same run, then Day 32 expires it to Dead and clears
// ScrapeSeenAtKey.
func TestExpireScrapesDeferralStaysPartialStaleInSameRun(t *testing.T) {
	l := openLedger(t)
	rc := NewReconciler(l)
	b, p := scrapePosting(t, "www-linkedin-com-scrape", "https://www.linkedin.com/jobs/view/5001", "Staff Engineer")

	if _, err := rc.ReconcilePartial(ctx, b, []posting.Posting{p}, t0); err != nil {
		t.Fatal(err)
	}
	r := rec(t, l, p.Key)
	if got := r.Annotations[ScrapeSeenAtKey]; got != stampOf(t0) {
		t.Fatalf("initial ScrapeSeenAtKey = %q, want %q", got, stampOf(t0))
	}

	day15 := t0.Add(15 * 24 * time.Hour)
	if got := SurfaceVisibility(r, VisibilityOptions{Now: day15}); got != VisibilityPartialStale {
		t.Fatalf("day 15 SurfaceVisibility = %q, want %q", got, VisibilityPartialStale)
	}

	// Day 31: ExpireScrapes writes deferral event with At: day31.
	day31 := t0.Add(31 * 24 * time.Hour)
	rep, err := ExpireScrapes(ctx, l, day31, ScrapeExpiryOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if rep.Deferred != 1 || rep.Expired != 0 {
		t.Fatalf("day 31: %+v, want Deferred=1 Expired=0", rep)
	}
	r = rec(t, l, p.Key)
	if !r.LastEvent.Equal(day31) {
		t.Fatalf("deferred LastEvent = %s, want %s", r.LastEvent, day31)
	}
	if got := r.Annotations[ScrapeSeenAtKey]; got != stampOf(t0) {
		t.Fatalf("deferred ScrapeSeenAtKey = %q, want %q", got, stampOf(t0))
	}
	// Immediately after deferral in the same run: still VisibilityPartialStale.
	vis := VisibilityOptions{Now: day31}
	if got := SurfaceVisibility(r, vis); got != VisibilityPartialStale {
		t.Fatalf("day 31 after deferral SurfaceVisibility = %q, want %q", got, VisibilityPartialStale)
	}
	var advanced []posting.Key
	advRep, err := Advance(ctx, AdvancePlan{Limit: 10, Workers: 1, Visibility: &vis}, AdvanceDeps{
		Records: l.All(),
		Advance: func(_ context.Context, k posting.Key) error {
			advanced = append(advanced, k)
			return nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(advanced) != 0 || advRep.Paused != 1 {
		t.Fatalf("day 31 Advance: advanced=%v paused=%d, want none and paused=1", advanced, advRep.Paused)
	}

	// Day 32: confirmed and expired to Dead with ScrapeSeenAtKey cleared.
	day32 := day31.Add(24 * time.Hour)
	rep, err = ExpireScrapes(ctx, l, day32, ScrapeExpiryOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if rep.Expired != 1 || rep.Deferred != 0 {
		t.Fatalf("day 32: %+v, want Expired=1 Deferred=0", rep)
	}
	r = rec(t, l, p.Key)
	if r.Status != posting.Dead || r.Annotations[ScrapeSeenAtKey] != "" {
		t.Fatalf("expired record = %s scrape_seen_at=%q, want Dead with cleared ScrapeSeenAtKey", r.Status, r.Annotations[ScrapeSeenAtKey])
	}
}

// Appending a non-sighting near-duplicate annotationEvent on Day 10 advances
// LastEvent but leaves ScrapeSeenAtKey at t0, so visibility pauses at Day 15
// and expiry defers at Day 31.
func TestNearDupAnnotationDoesNotResetScrapeFreshnessOrExpiry(t *testing.T) {
	l := openLedger(t)
	rc := NewReconciler(l)
	b, p := scrapePosting(t, "www-linkedin-com-scrape", "https://www.linkedin.com/jobs/view/5002", "Platform Engineer")

	if _, err := rc.ReconcilePartial(ctx, b, []posting.Posting{p}, t0); err != nil {
		t.Fatal(err)
	}
	day10 := t0.Add(10 * 24 * time.Hour)
	ev := annotationEvent(day10, &dupRec{rec: rec(t, l, p.Key)}, map[string]string{
		AnnDupCandidateOf: "gh:acme:123",
		AnnDupScore:       "0.85",
	})
	if ev == nil {
		t.Fatal("expected non-nil annotationEvent")
	}
	if err := l.Append(ctx, *ev); err != nil {
		t.Fatal(err)
	}
	r := rec(t, l, p.Key)
	if !r.LastEvent.Equal(day10) {
		t.Fatalf("LastEvent = %s, want %s", r.LastEvent, day10)
	}
	if got := r.Annotations[ScrapeSeenAtKey]; got != stampOf(t0) {
		t.Fatalf("ScrapeSeenAtKey after annotation = %q, want %q", got, stampOf(t0))
	}

	// Day 15: paused as VisibilityPartialStale despite Day-10 annotation.
	day15 := t0.Add(15 * 24 * time.Hour)
	if got := SurfaceVisibility(r, VisibilityOptions{Now: day15}); got != VisibilityPartialStale {
		t.Fatalf("day 15 SurfaceVisibility = %q, want %q", got, VisibilityPartialStale)
	}

	// Day 31: triggers deferral (LastEvent was Day 10, gap 21d > ClockWindow).
	day31 := t0.Add(31 * 24 * time.Hour)
	rep, err := ExpireScrapes(ctx, l, day31, ScrapeExpiryOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if rep.Deferred != 1 || rep.Expired != 0 {
		t.Fatalf("day 31: %+v, want Deferred=1 Expired=0", rep)
	}
	// Day 32: expires to Dead.
	rep, err = ExpireScrapes(ctx, l, day31.Add(24*time.Hour), ScrapeExpiryOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if rep.Expired != 1 {
		t.Fatalf("day 32: %+v, want Expired=1", rep)
	}
}

// Adversarial ScrapeSeenAtKey values (pre-FirstSeen, future) fail safe and
// legacy records without ScrapeSeenAtKey fall back to LastEvent.
func TestExpireScrapesAdversarialStampsAndLegacyFallback(t *testing.T) {
	t.Run("pre_first_seen_stamp_skips_expiry", func(t *testing.T) {
		l := openLedger(t)
		rc := NewReconciler(l)
		b, p := scrapePosting(t, "www-linkedin-com-scrape", "https://www.linkedin.com/jobs/view/5003", "PreFirstSeen Role")
		if _, err := rc.ReconcilePartial(ctx, b, []posting.Posting{p}, t0); err != nil {
			t.Fatal(err)
		}
		if err := l.Append(ctx, ledger.Event{
			V: ledger.SchemaVersion, At: t0.Add(time.Hour), Key: p.Key, Status: posting.Live,
			Annotations: map[string]string{ScrapeSeenAtKey: stampOf(t0.Add(-MaxStampAhead - time.Hour))},
		}); err != nil {
			t.Fatal(err)
		}
		rep, err := ExpireScrapes(ctx, l, t0.Add(40*24*time.Hour), ScrapeExpiryOptions{})
		if err != nil {
			t.Fatal(err)
		}
		if rep.Expired != 0 || rep.Deferred != 0 {
			t.Fatalf("pre-FirstSeen stamp: %+v, want Expired=0 Deferred=0", rep)
		}
	})

	t.Run("future_stamp_skips_expiry", func(t *testing.T) {
		l := openLedger(t)
		rc := NewReconciler(l)
		b, p := scrapePosting(t, "www-linkedin-com-scrape", "https://www.linkedin.com/jobs/view/5004", "Future Stamp Role")
		if _, err := rc.ReconcilePartial(ctx, b, []posting.Posting{p}, t0); err != nil {
			t.Fatal(err)
		}
		day40 := t0.Add(40 * 24 * time.Hour)
		if err := l.Append(ctx, ledger.Event{
			V: ledger.SchemaVersion, At: t0.Add(time.Hour), Key: p.Key, Status: posting.Live,
			Annotations: map[string]string{ScrapeSeenAtKey: stampOf(day40.Add(MaxStampAhead + time.Hour))},
		}); err != nil {
			t.Fatal(err)
		}
		rep, err := ExpireScrapes(ctx, l, day40, ScrapeExpiryOptions{})
		if err != nil {
			t.Fatal(err)
		}
		if rep.Expired != 0 || rep.Deferred != 0 {
			t.Fatalf("future stamp: %+v, want Expired=0 Deferred=0", rep)
		}
	})

	t.Run("legacy_record_without_scrape_seen_at_expires_via_last_event", func(t *testing.T) {
		l := openLedger(t)
		_, p := scrapePosting(t, "www-linkedin-com-scrape", "https://www.linkedin.com/jobs/view/5005", "Legacy Role")
		if err := l.Append(ctx, ledger.Event{
			V: ledger.SchemaVersion, At: t0, Key: p.Key, Status: posting.Live, Posting: &p,
			Annotations: map[string]string{DescHashKey: p.DescriptionHash()}, Reason: "new",
		}); err != nil {
			t.Fatal(err)
		}
		day31 := t0.Add(31 * 24 * time.Hour)
		rep, err := ExpireScrapes(ctx, l, day31, ScrapeExpiryOptions{})
		if err != nil {
			t.Fatal(err)
		}
		if rep.Deferred != 1 || rep.Expired != 0 {
			t.Fatalf("legacy day 31: %+v, want Deferred=1 Expired=0", rep)
		}
		rep, err = ExpireScrapes(ctx, l, day31.Add(24*time.Hour), ScrapeExpiryOptions{})
		if err != nil {
			t.Fatal(err)
		}
		if rep.Expired != 1 {
			t.Fatalf("legacy day 32: %+v, want Expired=1", rep)
		}
	})
}

func TestReconcilePartialStampsScrapeSeenAtAcrossBranches(t *testing.T) {
	// Long neutral description suitable for KeepAcrossEdit (>= 0.90 5-word Jaccard, no sensitive edits).
	baseDesc := words("duty", 110) + " analytics platform."

	day20 := t0.Add(20 * 24 * time.Hour)
	day35 := t0.Add(35 * 24 * time.Hour)
	day51 := day20.Add(31 * 24 * time.Hour)
	day52 := day51.Add(24 * time.Hour)

	assertFreshUntilDay50 := func(t *testing.T, l ledger.Ledger, key posting.Key) {
		t.Helper()
		r := rec(t, l, key)
		if got := r.Annotations[ScrapeSeenAtKey]; got != stampOf(day20) {
			t.Fatalf("ScrapeSeenAtKey = %q, want %q", got, stampOf(day20))
		}
		// Day 35 (15 days after day20 re-scrape, 35 days after t0): still fresh.
		rep, err := ExpireScrapes(ctx, l, day35, ScrapeExpiryOptions{})
		if err != nil {
			t.Fatal(err)
		}
		if rep.Expired != 0 || rep.Deferred != 0 {
			t.Fatalf("day 35 after day-20 re-scrape: %+v, want Expired=0 Deferred=0", rep)
		}
		// Day 51 (31 days after day20): deferred; Day 52: expired.
		rep, err = ExpireScrapes(ctx, l, day51, ScrapeExpiryOptions{})
		if err != nil {
			t.Fatal(err)
		}
		if rep.Deferred != 1 || rep.Expired != 0 {
			t.Fatalf("day 51: %+v, want Deferred=1 Expired=0", rep)
		}
		rep, err = ExpireScrapes(ctx, l, day52, ScrapeExpiryOptions{})
		if err != nil {
			t.Fatal(err)
		}
		if rep.Expired != 1 {
			t.Fatalf("day 52: %+v, want Expired=1", rep)
		}
	}

	t.Run("kept_edit", func(t *testing.T) {
		l := openLedger(t)
		rc := NewReconciler(l)
		b, p := scrapePosting(t, "www-linkedin-com-scrape", "https://www.linkedin.com/jobs/view/6001", "Backend Engineer")
		p.Description = baseDesc
		if _, err := rc.ReconcilePartial(ctx, b, []posting.Posting{p}, t0); err != nil {
			t.Fatal(err)
		}
		if got := rec(t, l, p.Key).Annotations[ScrapeSeenAtKey]; got != stampOf(t0) {
			t.Fatalf("initial ScrapeSeenAtKey = %q, want %q", got, stampOf(t0))
		}
		// Add derived triage annotations so keepAcrossEdit applies.
		if err := l.Append(ctx, ledger.Event{
			V: ledger.SchemaVersion, At: t0.Add(time.Hour), Key: p.Key, Status: posting.Digested,
			Annotations: map[string]string{ledger.AnnTriagePrefix + "role_fit": "strong_fit"},
		}); err != nil {
			t.Fatal(err)
		}
		// Minor non-sensitive edit on day 20 hits keptEvent.
		edited := p
		edited.Description = strings.Replace(baseDesc, "analytics platform", "analytics engine", 1)
		rc = NewReconciler(l)
		s, err := rc.ReconcilePartial(ctx, b, []posting.Posting{edited}, day20)
		if err != nil {
			t.Fatal(err)
		}
		if s.Kept != 1 {
			t.Fatalf("kept summary = %+v, want Kept=1", s)
		}
		assertFreshUntilDay50(t, l, p.Key)
	})

	t.Run("rendered", func(t *testing.T) {
		l := openLedger(t)
		rc := NewReconciler(l)
		b, p := scrapePosting(t, "www-linkedin-com-scrape", "https://www.linkedin.com/jobs/view/6002", "Backend Engineer")
		p.Description = "Build distributed systems."
		if _, err := rc.ReconcilePartial(ctx, b, []posting.Posting{p}, t0); err != nil {
			t.Fatal(err)
		}
		rerendered := p
		rerendered.Description = "Pay range: USD 120000 – 150000 per year\n\nBuild distributed systems."
		rc = NewReconciler(l)
		s, err := rc.ReconcilePartial(ctx, b, []posting.Posting{rerendered}, day20)
		if err != nil {
			t.Fatal(err)
		}
		if s.Rerendered != 1 {
			t.Fatalf("rendered summary = %+v, want Rerendered=1", s)
		}
		assertFreshUntilDay50(t, l, p.Key)
	})

	t.Run("re_dated", func(t *testing.T) {
		l := openLedger(t)
		rc := NewReconciler(l)
		b, p := scrapePosting(t, "www-linkedin-com-scrape", "https://www.linkedin.com/jobs/view/6003", "Backend Engineer")
		if _, err := rc.ReconcilePartial(ctx, b, []posting.Posting{p}, t0); err != nil {
			t.Fatal(err)
		}
		redated := p
		redated.PostedAt = t0.Add(-24 * time.Hour)
		rc = NewReconciler(l)
		s, err := rc.ReconcilePartial(ctx, b, []posting.Posting{redated}, day20)
		if err != nil {
			t.Fatal(err)
		}
		if s.Redated != 1 {
			t.Fatalf("re-dated summary = %+v, want Redated=1", s)
		}
		assertFreshUntilDay50(t, l, p.Key)
	})

	t.Run("restore_open_and_dropped", func(t *testing.T) {
		dir := t.TempDir()
		l := reopenLedger(t, dir, nil)
		b, openPost := scrapePosting(t, "www-linkedin-com-scrape", "https://www.linkedin.com/jobs/view/6004", "Open Restored")
		openPost.Description = w1dText
		_, dropPost := scrapePosting(t, "www-linkedin-com-scrape", "https://www.linkedin.com/jobs/view/6005", "Drop Restored")
		dropPost.Description = w1dText

		rc := NewReconciler(l)
		if _, err := rc.ReconcilePartial(ctx, b, []posting.Posting{openPost, dropPost}, t0); err != nil {
			t.Fatal(err)
		}
		// Mark openPost Digested (still open, and eligible for body eviction on reopen)
		// and dropPost Dropped.
		openAt := t0.Add(time.Hour)
		if err := l.Append(ctx, ledger.Event{
			V: ledger.SchemaVersion, At: openAt, Key: openPost.Key, Status: posting.Digested,
			Reason: "digested",
		}); err != nil {
			t.Fatal(err)
		}
		dropAt := t0.Add(2 * time.Hour)
		if err := l.Append(ctx, ledger.Event{
			V: ledger.SchemaVersion, At: dropAt, Key: dropPost.Key, Status: posting.Dropped,
			Annotations: map[string]string{ScrapeSeenAtKey: ""}, Reason: "dropped",
		}); err != nil {
			t.Fatal(err)
		}
		// Reopen to evict dropPost's body and garble events.jsonl so dropPost hits restore via disk.
		l = reopenLedger(t, dir, l)
		path := dir + "/events.jsonl"
		raw, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(strings.ReplaceAll(string(raw), w1dText, w1dGarbled)), 0o600); err != nil {
			t.Fatal(err)
		}
		if r := rec(t, l, dropPost.Key); !r.BodyEvicted {
			t.Fatal("setup: dropPost body not evicted")
		}
		// Wrap l so openPost also presents an unreadable evicted body to ReconcilePartial.
		wrapped := &evictedLedger{Ledger: l, evicted: map[posting.Key]bool{openPost.Key: true}}

		rc = NewReconciler(wrapped)
		s, err := rc.ReconcilePartial(ctx, b, []posting.Posting{openPost, dropPost}, day20)
		if err != nil {
			t.Fatal(err)
		}
		if s.Refreshed != 2 {
			t.Fatalf("restore summary = %+v, want Refreshed=2", s)
		}

		// Open restored scrape preserves LastEvent == openAt and stamps ScrapeSeenAtKey == day20.
		openRec := rec(t, l, openPost.Key)
		if !openRec.LastEvent.Equal(openAt) {
			t.Fatalf("open restore LastEvent = %s, want %s", openRec.LastEvent, openAt)
		}
		if got := openRec.Annotations[ScrapeSeenAtKey]; got != stampOf(day20) {
			t.Fatalf("open restore ScrapeSeenAtKey = %q, want %q", got, stampOf(day20))
		}
		// SurfaceVisibility sees the fresh ScrapeSeenAtKey even though LastEvent is t0.
		if got := SurfaceVisibility(openRec, VisibilityOptions{Now: day20.Add(5 * 24 * time.Hour), PartialFreshnessTTL: DefaultPartialFreshnessTTL}); got != VisibleOK {
			t.Fatalf("open restore SurfaceVisibility = %q, want VisibleOK", got)
		}

		// Dropped restored scrape preserves LastEvent == dropAt and does NOT stamp ScrapeSeenAtKey.
		dropRec := rec(t, l, dropPost.Key)
		if !dropRec.LastEvent.Equal(dropAt) {
			t.Fatalf("dropped restore LastEvent = %s, want %s", dropRec.LastEvent, dropAt)
		}
		if got := dropRec.Annotations[ScrapeSeenAtKey]; got != "" {
			t.Fatalf("dropped restore ScrapeSeenAtKey = %q, want empty", got)
		}

		assertFreshUntilDay50(t, l, openPost.Key)
	})

	t.Run("changed_and_refresh_fields", func(t *testing.T) {
		l := openLedger(t)
		rc := NewReconciler(l)
		b, p := scrapePosting(t, "www-linkedin-com-scrape", "https://www.linkedin.com/jobs/view/6006", "Backend Engineer")
		if _, err := rc.ReconcilePartial(ctx, b, []posting.Posting{p}, t0); err != nil {
			t.Fatal(err)
		}
		// Substantive change on day 10.
		day10 := t0.Add(10 * 24 * time.Hour)
		changed := p
		changed.Description = "Completely new role description about distributed databases."
		rc = NewReconciler(l)
		s, err := rc.ReconcilePartial(ctx, b, []posting.Posting{changed}, day10)
		if err != nil {
			t.Fatal(err)
		}
		if s.Changed != 1 {
			t.Fatalf("changed summary = %+v, want Changed=1", s)
		}
		if got := rec(t, l, p.Key).Annotations[ScrapeSeenAtKey]; got != stampOf(day10) {
			t.Fatalf("changed ScrapeSeenAtKey = %q, want %q", got, stampOf(day10))
		}
		// Display field refresh on day 20.
		refreshed := changed
		refreshed.Location = "New York, NY"
		rc = NewReconciler(l)
		s, err = rc.ReconcilePartial(ctx, b, []posting.Posting{refreshed}, day20)
		if err != nil {
			t.Fatal(err)
		}
		if s.Refreshed != 1 {
			t.Fatalf("refreshFields summary = %+v, want Refreshed=1", s)
		}
		assertFreshUntilDay50(t, l, p.Key)
	})

	t.Run("unchanged_within_ordinary_hold_is_idempotent", func(t *testing.T) {
		l := openLedger(t)
		rc := NewReconciler(l)
		b, p := scrapePosting(t, "www-linkedin-com-scrape", "https://www.linkedin.com/jobs/view/6007", "Backend Engineer")
		if _, err := rc.ReconcilePartial(ctx, b, []posting.Posting{p}, t0); err != nil {
			t.Fatal(err)
		}
		// Re-scrape 10 hours later (< OrdinaryHold): no event appended.
		rc = NewReconciler(l)
		s, err := rc.ReconcilePartial(ctx, b, []posting.Posting{p}, t0.Add(10*time.Hour))
		if err != nil {
			t.Fatal(err)
		}
		if s.Unchanged != 1 || s.Refreshed != 0 {
			t.Fatalf("within OrdinaryHold summary = %+v, want Unchanged=1 Refreshed=0", s)
		}
		r := rec(t, l, p.Key)
		if !r.LastEvent.Equal(t0) || r.Annotations[ScrapeSeenAtKey] != stampOf(t0) {
			t.Fatalf("within OrdinaryHold mutated record: LastEvent=%s ScrapeSeenAtKey=%q", r.LastEvent, r.Annotations[ScrapeSeenAtKey])
		}
	})
}

type evictedLedger struct {
	ledger.Ledger
	evicted map[posting.Key]bool
}

func (e *evictedLedger) Get(k posting.Key) (ledger.Record, bool) {
	r, ok := e.Ledger.Get(k)
	if ok && e.evicted[k] {
		r.Posting.Description = ""
		r.BodyEvicted = true
	}
	return r, ok
}

func (e *evictedLedger) Append(ctx context.Context, ev ledger.Event) error {
	if ev.Posting != nil {
		delete(e.evicted, ev.Key)
	}
	return e.Ledger.Append(ctx, ev)
}
