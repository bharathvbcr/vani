package pipeline

import (
	"context"
	"testing"
	"time"

	"github.com/bharathvbcr/Vani/internal/ledger"
	"github.com/bharathvbcr/Vani/internal/posting"
	"github.com/bharathvbcr/Vani/internal/sources"
)

func partialBoard() sources.Board {
	return sources.Board{ATS: posting.Page, Token: "careers-acme-com", Company: "Acme"}
}

func scraped(t *testing.T, url, title string) posting.Posting {
	t.Helper()
	url += "?req_id=" + roleReq(title, "Remote")
	k, err := posting.PageKey("careers-acme-com", url)
	if err != nil {
		t.Fatal(err)
	}
	return posting.Posting{Key: k, ATS: posting.Page, Company: "Acme", Title: title, Location: "Remote", URL: url,
		Description: "scraped snippet", SeenAt: time.Date(2026, 10, 19, 9, 0, 0, 0, time.UTC)}
}

// A partial listing lands new postings Live, like a full one.
func TestReconcilePartialLandsNewPostingsLive(t *testing.T) {
	l := openLedger(t)
	p := scraped(t, "https://careers.acme.com/jobs/1", "Platform Engineer")
	s, err := NewReconciler(l).ReconcilePartial(context.Background(), partialBoard(), []posting.Posting{p}, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if s.New != 1 {
		t.Fatalf("summary %+v, want one new", s)
	}
	if r, ok := l.Get(p.Key); !ok || r.Status != posting.Live {
		t.Fatalf("record %+v ok=%v, want live", r, ok)
	}
}

// The reason ReconcilePartial exists: a scrape is not the board's whole
// listing, so a record the batch lacks must not be missed, aged or killed,
// however many batches come. Reconcile, given the same input, ages it.
func TestReconcilePartialNeverAgesAbsentRecords(t *testing.T) {
	ctx := context.Background()
	l := openLedger(t)
	a := scraped(t, "https://careers.acme.com/jobs/1", "Platform Engineer")
	b := scraped(t, "https://careers.acme.com/jobs/2", "Data Engineer")
	rc := NewReconciler(l)
	if _, err := rc.ReconcilePartial(ctx, partialBoard(), []posting.Posting{a, b}, time.Now()); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < MissesToDead+1; i++ {
		s, err := rc.ReconcilePartial(ctx, partialBoard(), []posting.Posting{a}, time.Now())
		if err != nil {
			t.Fatal(err)
		}
		if s.Missed != 0 || s.Dead != 0 {
			t.Fatalf("round %d: summary %+v aged an absent record", i, s)
		}
	}
	r, _ := l.Get(b.Key)
	if r.Status != posting.Live || r.MissedRuns != 0 {
		t.Fatalf("absent record is %s with %d misses, want live and untouched", r.Status, r.MissedRuns)
	}

	// Control: the full-listing path does age the same record.
	full, err := rc.Reconcile(ctx, partialBoard(), []posting.Posting{a}, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if full.Missed != 1 {
		t.Fatalf("Reconcile summary %+v, want the absent record missed once", full)
	}
}

// A scraped posting that repeats an ATS-keyed role is the duplicate.
func TestReconcilePartialMarksATSTwinsDuplicate(t *testing.T) {
	ctx := context.Background()
	l := openLedger(t)
	rc := NewReconciler(l)
	gh := posting.Posting{ATS: posting.Greenhouse, Company: "Acme", Title: "Platform Engineer", Location: "Remote",
		URL: "https://boards.greenhouse.io/acme/jobs/9?req_id=" + roleReq("Platform Engineer", "Remote"), SeenAt: time.Now()}
	gh.Key, _ = posting.GreenhouseKey("acme", "9")
	if _, err := rc.Reconcile(ctx, sources.Board{ATS: posting.Greenhouse, Token: "acme", Company: "Acme"}, []posting.Posting{gh}, time.Now()); err != nil {
		t.Fatal(err)
	}
	p := scraped(t, "https://careers.acme.com/jobs/1", "Platform Engineer")
	s, err := rc.ReconcilePartial(ctx, partialBoard(), []posting.Posting{p}, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if s.Duplicate != 1 || s.New != 0 {
		t.Fatalf("summary %+v, want one duplicate and no new", s)
	}
	r, _ := l.Get(p.Key)
	if r.Status != posting.Duplicate || r.Annotations[DuplicateOfKey] != string(gh.Key) {
		t.Fatalf("record %s %v, want duplicate of %s", r.Status, r.Annotations, gh.Key)
	}
	if g, _ := l.Get(gh.Key); g.Status != posting.Live {
		t.Fatalf("the ATS record is %s, want live", g.Status)
	}
}

// The ATS role arriving after the scrape demotes the weak record instead.
func TestReconcilePartialRecordIsDemotedByLaterATSListing(t *testing.T) {
	ctx := context.Background()
	l := openLedger(t)
	rc := NewReconciler(l)
	p := scraped(t, "https://careers.acme.com/jobs/1", "Platform Engineer")
	if _, err := rc.ReconcilePartial(ctx, partialBoard(), []posting.Posting{p}, time.Now()); err != nil {
		t.Fatal(err)
	}
	gh := posting.Posting{ATS: posting.Greenhouse, Company: "Acme", Title: "Platform Engineer", Location: "Remote",
		URL: "https://boards.greenhouse.io/acme/jobs/9?req_id=" + roleReq("Platform Engineer", "Remote"), SeenAt: time.Now()}
	gh.Key, _ = posting.GreenhouseKey("acme", "9")
	if _, err := rc.Reconcile(ctx, sources.Board{ATS: posting.Greenhouse, Token: "acme", Company: "Acme"}, []posting.Posting{gh}, time.Now()); err != nil {
		t.Fatal(err)
	}
	if r, _ := l.Get(p.Key); r.Status != posting.Duplicate {
		t.Fatalf("scraped record is %s, want duplicate", r.Status)
	}
}

// Folding the same batch again changes nothing.
func TestReconcilePartialIsIdempotent(t *testing.T) {
	ctx := context.Background()
	l := openLedger(t)
	batch := []posting.Posting{
		scraped(t, "https://careers.acme.com/jobs/1", "Platform Engineer"),
		scraped(t, "https://careers.acme.com/jobs/2", "Data Engineer"),
	}
	if _, err := NewReconciler(l).ReconcilePartial(ctx, partialBoard(), batch, time.Now()); err != nil {
		t.Fatal(err)
	}
	before := l.All()
	s, err := NewReconciler(l).ReconcilePartial(ctx, partialBoard(), batch, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if s.New+s.Changed+s.Rerendered+s.Reappeared+s.Duplicate+s.Missed+s.Dead != 0 || s.Unchanged != 2 {
		t.Fatalf("second fold %+v, want two unchanged", s)
	}
	after := l.All()
	if len(after) != len(before) {
		t.Fatalf("%d records after, %d before", len(after), len(before))
	}
	for i := range before {
		if before[i].Status != after[i].Status || !before[i].LastEvent.Equal(after[i].LastEvent) {
			t.Fatalf("record %s changed on re-fold: %+v -> %+v", before[i].Key, before[i], after[i])
		}
	}
}

// A posting keyed outside the board is counted invalid and never written.
func TestReconcilePartialRefusesForeignKeys(t *testing.T) {
	l := openLedger(t)
	p := scraped(t, "https://careers.acme.com/jobs/1", "Platform Engineer")
	p.Key, _ = posting.PageKey("someone-else", p.URL)
	s, err := NewReconciler(l).ReconcilePartial(context.Background(), partialBoard(), []posting.Posting{p}, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if s.Invalid != 1 || len(l.All()) != 0 {
		t.Fatalf("summary %+v, %d records; want one invalid and nothing written", s, len(l.All()))
	}
}

// Every partial-ingest sighting branch stamps ScrapeSeenAtKey with stampOf(now)
// and restores VisibleOK when re-scraped after going stale.
func TestReconcilePartialStampsScrapeSeenAtAcrossBranches(t *testing.T) {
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
		if got := r.Annotations[ScrapeSeenAtKey]; got != stampOf(want) {
			t.Fatalf("%s: ScrapeSeenAtKey = %q, want %q", label, got, stampOf(want))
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
