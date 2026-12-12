package pipeline

import (
	"context"
	"testing"
	"time"

	"github.com/bharathvbcr/Vani/internal/ledger"
	"github.com/bharathvbcr/Vani/internal/posting"
	"github.com/bharathvbcr/Vani/internal/sources"
)

// A partial-ingest careers-page posting (not a pg:*-scrape:* key, so no legacy
// scrape_seen_at stamp) must age by its last sighting, not by its last event:
// a triage annotation ten days after the sighting is not a sighting. Before
// Event.SeenAt / Record.LastSeenAt this record read VisibleOK on day 15.
func TestNonScrapePartialStaysStaleAfterNonSightingEvent(t *testing.T) {
	l := openLedger(t)
	b := sources.Board{ATS: posting.Page, Token: "acme-careers", Company: "Acme"}
	k, err := posting.PageKey(b.Token, "https://acme.example/jobs/1")
	if err != nil {
		t.Fatal(err)
	}
	p := posting.Posting{Key: k, ATS: posting.Page, Company: "Acme", Title: "Staff Engineer", URL: "https://acme.example/jobs/1", Description: "Build Go systems"}
	if _, err := NewReconciler(l).ReconcilePartial(ctx, b, []posting.Posting{p}, t0); err != nil {
		t.Fatal(err)
	}
	day10 := t0.Add(10 * 24 * time.Hour)
	if err := l.Append(ctx, ledger.Event{V: ledger.SchemaVersion, At: day10, Key: k, Status: posting.Triaged, Annotations: map[string]string{"triage.role_fit": "strong_fit"}}); err != nil {
		t.Fatal(err)
	}
	day15 := t0.Add(15 * 24 * time.Hour)
	if got := SurfaceVisibility(rec(t, l, k), VisibilityOptions{Now: day15}); got != VisibilityPartialStale {
		t.Fatalf("day 15, last sighted day 0, triaged day 10: %q, want partial_stale", got)
	}
}

// Every partial-ingest sighting branch advances Record.LastSeenAt to the
// sighting time, writes no legacy scrape_seen_at stamp, and restores
// VisibleOK when re-scraped after going stale. (Ported from PR #321, which
// asserted the legacy annotation; PR #253 replaced it with LastSeenAt.)
func TestReconcilePartialSightingLifecycle(t *testing.T) {
	ctx := context.Background()
	l := openLedger(t)
	b, p := scrapePosting(t, "www-linkedin-com-scrape", "https://www.linkedin.com/jobs/view/6001", "Staff Engineer")
	p.Description = "Build distributed Go services for cloud infrastructure and developer tooling across multiple regions. " +
		"Design resilient storage engines, high-throughput messaging queues, and clear operational dashboards for internal customers. " +
		"Collaborate closely with product partners on API design, schema evolution, latency budgets, and incident reviews. " +
		"Write thorough automated tests, mentor teammates through code reviews, and continuously improve build and deployment pipelines for everyday reliability."

	assertStamp := func(label string, want time.Time) {
		t.Helper()
		r := rec(t, l, p.Key)
		if !r.LastSeenAt.Equal(want) {
			t.Fatalf("%s: LastSeenAt = %v, want %v", label, r.LastSeenAt, want)
		}
		if got := r.Annotations[ScrapeSeenAtKey]; got != "" {
			t.Fatalf("%s: legacy ScrapeSeenAtKey = %q, want none written", label, got)
		}
		if got := SurfaceVisibility(r, VisibilityOptions{Now: want}); got != VisibleOK {
			t.Fatalf("%s: SurfaceVisibility = %q, want VisibleOK", label, got)
		}
	}

	// 1. Initial ingestion (!known)
	if _, err := NewReconciler(l).ReconcilePartial(ctx, b, []posting.Posting{p}, t0); err != nil {
		t.Fatal(err)
	}
	assertStamp("initial", t0)

	// 2. Unchanged re-scrape after OrdinaryHold (and after going stale at day 15)
	day15 := t0.Add(15 * 24 * time.Hour)
	if got := SurfaceVisibility(rec(t, l, p.Key), VisibilityOptions{Now: day15}); got != VisibilityPartialStale {
		t.Fatalf("day 15 before re-scrape: %q, want VisibilityPartialStale", got)
	}
	if s, err := NewReconciler(l).ReconcilePartial(ctx, b, []posting.Posting{p}, day15); err != nil || s.Refreshed != 1 {
		t.Fatalf("unchanged re-scrape: s=%+v err=%v, want Refreshed=1", s, err)
	}
	assertStamp("unchanged re-scrape", day15)

	// 3. Re-dated (undated -> PostedAt set)
	day16 := day15.Add(24 * time.Hour)
	pDated := p
	pDated.PostedAt = day16.Add(-2 * time.Hour)
	if s, err := NewReconciler(l).ReconcilePartial(ctx, b, []posting.Posting{pDated}, day16); err != nil || s.Redated != 1 {
		t.Fatalf("re-dated: s=%+v err=%v, want Redated=1", s, err)
	}
	assertStamp("re-dated", day16)

	// 4. Field refresh (Location changed)
	day17 := day16.Add(24 * time.Hour)
	pField := pDated
	pField.Location = "San Francisco, CA"
	if s, err := NewReconciler(l).ReconcilePartial(ctx, b, []posting.Posting{pField}, day17); err != nil || s.Refreshed != 1 {
		t.Fatalf("refreshFields: s=%+v err=%v, want Refreshed=1", s, err)
	}
	assertStamp("refreshFields", day17)

	// 5. Kept edit (near-identical edit on a triaged record)
	if err := l.Append(ctx, ledger.Event{
		V: ledger.SchemaVersion, At: day17.Add(time.Hour), Key: p.Key, Status: posting.Triaged,
		Annotations: map[string]string{"triage.role_fit": "strong_fit"},
	}); err != nil {
		t.Fatal(err)
	}
	day18 := day17.Add(24 * time.Hour)
	pKept := pField
	pKept.Description = pField.Description + " Apply online."
	if s, err := NewReconciler(l).ReconcilePartial(ctx, b, []posting.Posting{pKept}, day18); err != nil || s.Kept != 1 {
		t.Fatalf("keptEvent: s=%+v err=%v, want Kept=1", s, err)
	}
	assertStamp("keptEvent", day18)

	// 6. Content change (changed)
	day19 := day18.Add(24 * time.Hour)
	pChanged := pKept
	pChanged.Description = "Completely rewritten job description for a machine learning researcher working on training clusters."
	if s, err := NewReconciler(l).ReconcilePartial(ctx, b, []posting.Posting{pChanged}, day19); err != nil || s.Changed != 1 {
		t.Fatalf("changed: s=%+v err=%v, want Changed=1", s, err)
	}
	assertStamp("changed", day19)

	// 7. Re-rendered (synthesized Pay range header line changes full hash, same sourceHash)
	day20 := day19.Add(24 * time.Hour)
	pRendered := pChanged
	pRendered.Description = "Pay range: USD 200000 - 250000 per year\n\n" + pChanged.Description
	if s, err := NewReconciler(l).ReconcilePartial(ctx, b, []posting.Posting{pRendered}, day20); err != nil || s.Rerendered != 1 {
		t.Fatalf("re-rendered: s=%+v err=%v, want Rerendered=1", s, err)
	}
	assertStamp("re-rendered", day20)

	// 8. MissedRuns > 0 reappearance
	if err := l.Append(ctx, ledger.Event{
		V: ledger.SchemaVersion, At: day20.Add(time.Hour), Key: p.Key, Status: posting.Live,
		Annotations: map[string]string{ledger.MissedRunsKey: "1", MissedSinceKey: stampOf(day20.Add(time.Hour))},
	}); err != nil {
		t.Fatal(err)
	}
	day21 := day20.Add(24 * time.Hour)
	if s, err := NewReconciler(l).ReconcilePartial(ctx, b, []posting.Posting{pRendered}, day21); err != nil || s.Reappeared != 1 {
		t.Fatalf("missed reappearance: s=%+v err=%v, want Reappeared=1", s, err)
	}
	assertStamp("missed reappearance", day21)

	// 9. Dead revival
	if err := l.Append(ctx, ledger.Event{
		V: ledger.SchemaVersion, At: day21.Add(time.Hour), Key: p.Key, Status: posting.Dead,
		Annotations: map[string]string{DiedFromKey: string(posting.Live), ScrapeSeenAtKey: ""},
	}); err != nil {
		t.Fatal(err)
	}
	day22 := day21.Add(24 * time.Hour)
	if s, err := NewReconciler(l).ReconcilePartial(ctx, b, []posting.Posting{pRendered}, day22); err != nil || s.Reappeared != 1 {
		t.Fatalf("dead revival: s=%+v err=%v, want Reappeared=1", s, err)
	}
	assertStamp("dead revival", day22)
}
