package pipeline

import (
	"context"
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

// A 31-day-old scrape deferred by ExpireScrapes updates LastEvent to now for
// ClockWindow tracking while keeping LastSeenAt at its original sighting, so
// SurfaceVisibility keeps it in VisibilityPartialStale.
func TestExpireScrapesDeferralKeepsVisibilityPartialStale(t *testing.T) {
	l := openLedger(t)
	rc := NewReconciler(l)
	b, p := scrapePosting(t, "www-linkedin-com-scrape", "https://www.linkedin.com/jobs/view/5001", "Staff Engineer")

	if _, err := rc.ReconcilePartial(ctx, b, []posting.Posting{p}, t0); err != nil {
		t.Fatal(err)
	}
	day31 := t0.Add(31 * 24 * time.Hour)
	rep, err := ExpireScrapes(ctx, l, day31, ScrapeExpiryOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if rep.Deferred != 1 || rep.Expired != 0 {
		t.Fatalf("day 31: %+v, want Deferred=1 Expired=0", rep)
	}
	r := rec(t, l, p.Key)
	if !r.LastEvent.Equal(day31) {
		t.Fatalf("LastEvent = %v, want %v", r.LastEvent, day31)
	}
	if !r.LastSeenAt.Equal(t0) {
		t.Fatalf("LastSeenAt = %v, want original sighting %v", r.LastSeenAt, t0)
	}
	if r.Annotations[ScrapeSeenAtKey] != "" {
		t.Fatalf("deferral should not write %s annotation, got %q", ScrapeSeenAtKey, r.Annotations[ScrapeSeenAtKey])
	}
	if got := SurfaceVisibility(r, VisibilityOptions{Now: day31}); got != VisibilityPartialStale {
		t.Fatalf("SurfaceVisibility after deferral = %q, want %q", got, VisibilityPartialStale)
	}
}

// A future-dated LastSeenAt fails safe in ExpireScrapes (never expired or deferred).
func TestExpireScrapesFutureLastSeenAtFailsSafe(t *testing.T) {
	l := openLedger(t)
	_, p := scrapePosting(t, "www-linkedin-com-scrape", "https://www.linkedin.com/jobs/view/5002", "Future Seen Role")
	day31 := t0.Add(31 * 24 * time.Hour)
	future := day31.Add(MaxStampAhead + time.Hour)

	if err := l.Append(ctx, ledger.Event{
		V: ledger.SchemaVersion, At: t0, SeenAt: future, Key: p.Key, Status: posting.Live, Posting: &p,
	}); err != nil {
		t.Fatal(err)
	}
	rep, err := ExpireScrapes(ctx, l, day31, ScrapeExpiryOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if rep.Expired != 0 || rep.Deferred != 0 {
		t.Fatalf("future LastSeenAt: %+v, want Expired=0 Deferred=0", rep)
	}
	wantLive(t, l, p.Key)
}

// Re-scraping an open posting through keptEvent, restore, rendered, or re-dated
// updates LastSeenAt to now and extends both SurfaceVisibility and 30-day expiry.
func TestReconcileSightingBranchesUpdateLastSeenAt(t *testing.T) {
	longDesc := strings.Repeat("build reliable distributed systems with clean interfaces and strong observability across teams ", 5)

	t.Run("keptEvent", func(t *testing.T) {
		l := openLedger(t)
		rc := NewReconciler(l)
		b, p := scrapePosting(t, "www-linkedin-com-scrape", "https://www.linkedin.com/jobs/view/6001", "Backend Engineer")
		p.Description = longDesc
		if _, err := rc.ReconcilePartial(ctx, b, []posting.Posting{p}, t0); err != nil {
			t.Fatal(err)
		}
		// Add triage annotation so keepAcrossEdit is eligible.
		if err := l.Append(ctx, ledger.Event{
			V: ledger.SchemaVersion, At: t0.Add(time.Hour), Key: p.Key, Status: posting.Triaged,
			Annotations: map[string]string{"triage.role_fit": "strong_fit"},
		}); err != nil {
			t.Fatal(err)
		}

		day20 := t0.Add(20 * 24 * time.Hour)
		pEdit := p
		pEdit.Description = longDesc + "extra"
		rc = NewReconciler(l)
		s, err := rc.ReconcilePartial(ctx, b, []posting.Posting{pEdit}, day20)
		if err != nil {
			t.Fatal(err)
		}
		if s.Kept != 1 {
			t.Fatalf("summary = %+v, want Kept=1", s)
		}
		r := rec(t, l, p.Key)
		if !r.LastSeenAt.Equal(day20) {
			t.Fatalf("LastSeenAt = %v, want %v", r.LastSeenAt, day20)
		}
		day31 := t0.Add(31 * 24 * time.Hour)
		if got := SurfaceVisibility(r, VisibilityOptions{Now: day31}); got != VisibleOK {
			t.Fatalf("SurfaceVisibility day 31 = %q, want VisibleOK", got)
		}
		if rep, err := ExpireScrapes(ctx, l, day31, ScrapeExpiryOptions{}); err != nil || rep.Expired != 0 || rep.Deferred != 0 {
			t.Fatalf("ExpireScrapes day 31 = %+v %v, want fresh", rep, err)
		}
	})

	t.Run("rendered", func(t *testing.T) {
		l := openLedger(t)
		rc := NewReconciler(l)
		b, p := scrapePosting(t, "www-linkedin-com-scrape", "https://www.linkedin.com/jobs/view/6002", "Platform Engineer")
		p.Description = "Build cloud infrastructure."
		if _, err := rc.ReconcilePartial(ctx, b, []posting.Posting{p}, t0); err != nil {
			t.Fatal(err)
		}

		day20 := t0.Add(20 * 24 * time.Hour)
		pRendered := p
		pRendered.Description = "Compensation: $180,000 - $210,000 USD\n\nBuild cloud infrastructure."
		rc = NewReconciler(l)
		s, err := rc.ReconcilePartial(ctx, b, []posting.Posting{pRendered}, day20)
		if err != nil {
			t.Fatal(err)
		}
		if s.Rerendered != 1 {
			t.Fatalf("summary = %+v, want Rerendered=1", s)
		}
		r := rec(t, l, p.Key)
		if !r.LastSeenAt.Equal(day20) {
			t.Fatalf("LastSeenAt = %v, want %v", r.LastSeenAt, day20)
		}
		day31 := t0.Add(31 * 24 * time.Hour)
		if got := SurfaceVisibility(r, VisibilityOptions{Now: day31}); got != VisibleOK {
			t.Fatalf("SurfaceVisibility day 31 = %q, want VisibleOK", got)
		}
		if rep, err := ExpireScrapes(ctx, l, day31, ScrapeExpiryOptions{}); err != nil || rep.Expired != 0 || rep.Deferred != 0 {
			t.Fatalf("ExpireScrapes day 31 = %+v %v, want fresh", rep, err)
		}
	})

	t.Run("re_dated", func(t *testing.T) {
		l := openLedger(t)
		rc := NewReconciler(l)
		b, p := scrapePosting(t, "www-linkedin-com-scrape", "https://www.linkedin.com/jobs/view/6003", "Infra Engineer")
		if _, err := rc.ReconcilePartial(ctx, b, []posting.Posting{p}, t0); err != nil {
			t.Fatal(err)
		}

		day20 := t0.Add(20 * 24 * time.Hour)
		pDated := p
		pDated.PostedAt = t0.Add(-24 * time.Hour)
		rc = NewReconciler(l)
		s, err := rc.ReconcilePartial(ctx, b, []posting.Posting{pDated}, day20)
		if err != nil {
			t.Fatal(err)
		}
		if s.Redated != 1 {
			t.Fatalf("summary = %+v, want Redated=1", s)
		}
		r := rec(t, l, p.Key)
		if !r.LastSeenAt.Equal(day20) {
			t.Fatalf("LastSeenAt = %v, want %v", r.LastSeenAt, day20)
		}
		day31 := t0.Add(31 * 24 * time.Hour)
		if got := SurfaceVisibility(r, VisibilityOptions{Now: day31}); got != VisibleOK {
			t.Fatalf("SurfaceVisibility day 31 = %q, want VisibleOK", got)
		}
		if rep, err := ExpireScrapes(ctx, l, day31, ScrapeExpiryOptions{}); err != nil || rep.Expired != 0 || rep.Deferred != 0 {
			t.Fatalf("ExpireScrapes day 31 = %+v %v, want fresh", rep, err)
		}
	})

	t.Run("restore_open_and_dropped", func(t *testing.T) {
		b, pOpen := scrapePosting(t, "www-linkedin-com-scrape", "https://www.linkedin.com/jobs/view/6004", "Open Evicted Role")
		_, pDrop := scrapePosting(t, "www-linkedin-com-scrape", "https://www.linkedin.com/jobs/view/6005", "Dropped Evicted Role")
		openHash := pOpen.DescriptionHash()
		dropHash := pDrop.DescriptionHash()

		// Use an in-memory stub ledger that returns BodyEvicted=true on Get (simulating
		// an unreadable evicted body) so reconcileIn takes the restore branch.
		stub := &evictedLedger{
			recs: map[posting.Key]ledger.Record{
				pOpen.Key: {
					Key: pOpen.Key, Status: posting.Live, BodyEvicted: true,
					FirstSeen: t0, LastEvent: t0, LastSeenAt: t0,
					Posting:     posting.Posting{Key: pOpen.Key, ATS: pOpen.ATS, Company: pOpen.Company, Title: pOpen.Title, Location: pOpen.Location, URL: pOpen.URL},
					Annotations: map[string]string{DescHashKey: openHash},
				},
				pDrop.Key: {
					Key: pDrop.Key, Status: posting.Dropped, BodyEvicted: true,
					FirstSeen: t0, LastEvent: t0, LastSeenAt: t0,
					Posting:     posting.Posting{Key: pDrop.Key, ATS: pDrop.ATS, Company: pDrop.Company, Title: pDrop.Title, Location: pDrop.Location, URL: pDrop.URL},
					Annotations: map[string]string{DescHashKey: dropHash},
				},
			},
		}

		day20 := t0.Add(20 * 24 * time.Hour)
		rc := NewReconciler(stub)
		s, err := rc.ReconcilePartial(ctx, b, []posting.Posting{pOpen, pDrop}, day20)
		if err != nil {
			t.Fatal(err)
		}
		if s.Refreshed != 2 {
			t.Fatalf("summary = %+v, want Refreshed=2", s)
		}

		rOpen, _ := stub.Get(pOpen.Key)
		if !rOpen.LastEvent.Equal(t0) {
			t.Fatalf("open restore LastEvent = %v, want unchanged %v", rOpen.LastEvent, t0)
		}
		if !rOpen.LastSeenAt.Equal(day20) {
			t.Fatalf("open restore LastSeenAt = %v, want %v", rOpen.LastSeenAt, day20)
		}
		day31 := t0.Add(31 * 24 * time.Hour)
		if got := SurfaceVisibility(rOpen, VisibilityOptions{Now: day31}); got != VisibleOK {
			t.Fatalf("SurfaceVisibility day 31 = %q, want VisibleOK", got)
		}
		if rep, err := ExpireScrapes(ctx, stub, day31, ScrapeExpiryOptions{}); err != nil || rep.Expired != 0 || rep.Deferred != 0 {
			t.Fatalf("ExpireScrapes day 31 = %+v %v, want fresh", rep, err)
		}

		// Dropped record must keep its original drop date (At == t0) and not gain SeenAt.
		rDrop, _ := stub.Get(pDrop.Key)
		if !rDrop.LastEvent.Equal(t0) {
			t.Fatalf("dropped restore LastEvent = %v, want unchanged drop date %v", rDrop.LastEvent, t0)
		}
	})
}

type evictedLedger struct {
	recs map[posting.Key]ledger.Record
}

func (m *evictedLedger) Append(_ context.Context, e ledger.Event) error {
	r := m.recs[e.Key]
	r.LastEvent = e.At
	r.Status = e.Status
	if !e.SeenAt.IsZero() {
		r.LastSeenAt = e.SeenAt
	} else if e.Posting != nil {
		r.LastSeenAt = e.At
	}
	if e.Posting != nil {
		r.Posting = *e.Posting
		r.BodyEvicted = false
	}
	m.recs[e.Key] = r
	return nil
}

func (m *evictedLedger) AppendBatch(ctx context.Context, evs []ledger.Event) error {
	for _, e := range evs {
		if err := m.Append(ctx, e); err != nil {
			return err
		}
	}
	return nil
}

func (m *evictedLedger) Get(k posting.Key) (ledger.Record, bool) {
	r, ok := m.recs[k]
	return r, ok
}

func (m *evictedLedger) All() []ledger.Record {
	out := make([]ledger.Record, 0, len(m.recs))
	for _, r := range m.recs {
		out = append(out, r)
	}
	return out
}

func (m *evictedLedger) Close() error { return nil }
