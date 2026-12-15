package digest

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/bharathvbcr/Vani/internal/ledger"
	"github.com/bharathvbcr/Vani/internal/marks"
	"github.com/bharathvbcr/Vani/internal/pipeline"
	"github.com/bharathvbcr/Vani/internal/posting"
	"github.com/bharathvbcr/Vani/internal/sources"
)

func TestDigestVisibilityGatingAcrossSections(t *testing.T) {
	now := time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)
	mk := func(key posting.Key, status posting.Status, title string, missed int, ann map[string]string, ageDays int) ledger.Record {
		a := map[string]string{
			ledger.AnnRank:     "80",
			ledger.AnnCoverage: "80",
			"triage.role_fit":  "strong_fit",
			"triage.backend":   "title",
		}
		for k, v := range ann {
			a[k] = v
		}
		at := now.Add(-time.Duration(ageDays) * 24 * time.Hour)
		return ledger.Record{
			Key:         key,
			Status:      status,
			FirstSeen:   at,
			LastEvent:   at,
			MissedRuns:  missed,
			Annotations: a,
			Posting: posting.Posting{
				Key:         key,
				Company:     "Co-" + string(key),
				Title:       title,
				URL:         "https://example.com/" + string(key),
				Description: "Build distributed Go services",
				PostedAt:    at,
			},
		}
	}

	massAnn := map[string]string{pipeline.MassMissedSinceKey: now.Add(-48 * time.Hour).Format(time.RFC3339)}
	unreadableAnn := map[string]string{pipeline.MassMissedSinceKey: now.Add(-72 * time.Hour).Format(time.RFC3339), pipeline.MassShortKey: "unreadable"}

	recs := []ledger.Record{
		// New (Explained)
		mk("gh:ok:new", posting.Explained, "Active New", 0, nil, 1),
		mk("gh:abs:new", posting.Explained, "Absent New", 1, nil, 1),
		mk("gh:held:new", posting.Explained, "Held New", 2, massAnn, 1),
		mk("hm:himalayas:co:unread-new", posting.Explained, "Unreadable New", 3, unreadableAnn, 1),
		mk("sr:servicenow:stale-new", posting.Explained, "Stale New", 0, nil, 1),
		mk("pg:indeed:expired-new", posting.Explained, "Expired Partial New", 0, nil, 20),

		// Top open (Digested)
		mk("gh:ok:top", posting.Digested, "Active Top", 0, nil, 5),
		mk("gh:abs:top", posting.Digested, "Absent Top", 1, nil, 5),
		mk("gh:held:top", posting.Digested, "Held Top", 2, massAnn, 5),
		mk("sr:servicenow:stale-top", posting.Digested, "Stale Top", 0, nil, 5),
		mk("pg:indeed:expired-top", posting.Digested, "Expired Partial Top", 0, nil, 20),

		// Explore dropped (Dropped)
		mk("gh:ok:drop", posting.Dropped, "Active Drop", 0, nil, 2),
		mk("sr:servicenow:stale-drop", posting.Dropped, "Stale Drop", 0, nil, 2),
		mk("gh:held:drop", posting.Dropped, "Held Drop", 2, massAnn, 2),
	}

	opts := Options{
		TopOpen:             10,
		ExploreBelowFold:    5,
		ExploreDropped:      5,
		StaleBoards:         map[string]bool{"sr:servicenow:": true},
		PartialFreshnessTTL: 14 * 24 * time.Hour,
		TopOpenMaxAge:       30 * 24 * time.Hour,
	}

	md, keys, shown := RenderShown(recs, nil, now, Counts{}, opts)
	if len(keys) != 1 || keys[0] != "gh:ok:new" {
		t.Fatalf("new keys = %v, want [gh:ok:new]", keys)
	}
	gotBySection := map[string][]posting.Key{}
	for _, s := range shown {
		gotBySection[s.Section] = append(gotBySection[s.Section], s.Key)
	}
	if len(gotBySection[SectionRanked]) != 1 || gotBySection[SectionRanked][0] != "gh:ok:new" {
		t.Fatalf("ranked = %v, want [gh:ok:new]", gotBySection[SectionRanked])
	}
	if len(gotBySection[SectionTopOpen]) != 1 || gotBySection[SectionTopOpen][0] != "gh:ok:top" {
		t.Fatalf("top_open = %v, want [gh:ok:top]", gotBySection[SectionTopOpen])
	}
	if len(gotBySection[SectionExplore]) != 1 || gotBySection[SectionExplore][0] != "gh:ok:drop" {
		t.Fatalf("explore = %v, want [gh:ok:drop]", gotBySection[SectionExplore])
	}

	// Open paused roles: 2 absent + 3 held (2 mass + 1 unreadable) + 2 stale + 2 unrefreshed = 9.
	wantFooter := "Paused (unverified): 9 open role(s) (2 absent, 3 held, 2 on stale boards, 2 unrefreshed)"
	if !strings.Contains(md, wantFooter) {
		t.Fatalf("footer missing %q:\n%s", wantFooter, md)
	}
}

func TestTopOpenMaxAgeRotation(t *testing.T) {
	now := time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)
	mkDigested := func(key posting.Key, postedAt, firstSeen time.Time) ledger.Record {
		return ledger.Record{
			Key:       key,
			Status:    posting.Digested,
			FirstSeen: firstSeen,
			LastEvent: firstSeen,
			Annotations: map[string]string{
				ledger.AnnRank:     "90",
				ledger.AnnCoverage: "90",
				"triage.role_fit":  "strong_fit",
			},
			Posting: posting.Posting{
				Key:         key,
				Company:     "Co-" + string(key),
				Title:       "Role " + string(key),
				URL:         "https://example.com/" + string(key),
				Description: "Distributed systems",
				PostedAt:    postedAt,
			},
		}
	}

	epoch := time.Date(1970, 1, 1, 0, 0, 0, 0, time.UTC)
	recs := []ledger.Record{
		mkDigested("gh:a:fresh", now.Add(-10*24*time.Hour), now.Add(-10*24*time.Hour)),
		mkDigested("gh:a:old-posted", now.Add(-35*24*time.Hour), now.Add(-5*24*time.Hour)),
		mkDigested("gh:a:old-firstseen", time.Time{}, now.Add(-35*24*time.Hour)),
		mkDigested("gh:a:zero-ts", time.Time{}, time.Time{}),
		mkDigested("gh:a:future-ts", now.Add(48*time.Hour), now.Add(24*time.Hour)),
		mkDigested("gh:a:epoch-fresh-seen", epoch, now.Add(-5*24*time.Hour)),
		mkDigested("gh:a:epoch-zero-seen", epoch, time.Time{}),
		mkDigested("gh:a:epoch-old-seen", epoch, now.Add(-35*24*time.Hour)),
		mkDigested("gh:a:repost-refreshed", now.Add(-2*24*time.Hour), now.Add(-35*24*time.Hour)),
		mkDigested("gh:a:repost-clock-skew", now.Add(-30*24*time.Hour+11*time.Hour), now.Add(-30*24*time.Hour-time.Hour)),
	}

	_, _, shown := RenderShown(recs, nil, now, Counts{}, Options{TopOpen: 10, TopOpenMaxAge: 30 * 24 * time.Hour})
	got := map[posting.Key]bool{}
	for _, s := range shown {
		if s.Section == SectionTopOpen {
			got[s.Key] = true
		}
	}
	for _, want := range []posting.Key{"gh:a:fresh", "gh:a:zero-ts", "gh:a:future-ts", "gh:a:epoch-fresh-seen", "gh:a:epoch-zero-seen"} {
		if !got[want] {
			t.Fatalf("expected %s in Top open, got %v", want, got)
		}
	}
	for _, unwanted := range []posting.Key{"gh:a:old-posted", "gh:a:old-firstseen", "gh:a:epoch-old-seen", "gh:a:repost-refreshed", "gh:a:repost-clock-skew"} {
		if got[unwanted] {
			t.Fatalf("expected %s to be rotated out of Top open, got %v", unwanted, got)
		}
	}
}

func TestSavedRetainsUnverifiedWithInlineLabels(t *testing.T) {
	now := time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)
	mk := func(key posting.Key, title string, missed int, ann map[string]string, ageDays int) ledger.Record {
		at := now.Add(-time.Duration(ageDays) * 24 * time.Hour)
		return ledger.Record{
			Key:         key,
			Status:      posting.Digested,
			FirstSeen:   at,
			LastEvent:   at,
			MissedRuns:  missed,
			Annotations: ann,
			Posting: posting.Posting{
				Key:     key,
				Company: "Acme",
				Title:   title,
				URL:     "https://example.com/" + string(key),
			},
		}
	}
	recs := []ledger.Record{
		mk("gh:ok:1", "Active Saved", 0, nil, 2),
		mk("gh:abs:1", "Absent Saved", 1, nil, 2),
		mk("gh:held:1", "Held Saved", 2, map[string]string{pipeline.MassMissedSinceKey: now.Add(-24 * time.Hour).Format(time.RFC3339)}, 2),
		mk("sr:servicenow:1", "Stale Saved", 0, nil, 2),
		mk("pg:indeed:1", "Unrefreshed Saved", 0, nil, 20),
	}
	m := map[posting.Key]marks.Mark{
		"gh:ok:1":         marks.Saved,
		"gh:abs:1":        marks.Saved,
		"gh:held:1":       marks.Saved,
		"sr:servicenow:1": marks.Saved,
		"pg:indeed:1":     marks.Saved,
	}
	md, _, shown := RenderShown(recs, m, now, Counts{}, Options{
		StaleBoards:         map[string]bool{"sr:servicenow:": true},
		PartialFreshnessTTL: 14 * 24 * time.Hour,
	})

	savedCount := 0
	for _, s := range shown {
		if s.Section == SectionSaved {
			savedCount++
		}
	}
	if savedCount != 5 {
		t.Fatalf("savedCount = %d, want 5 (all saved roles must remain visible)", savedCount)
	}
	for _, want := range []string{
		"- Active Saved at Acme: <https://example.com/gh:ok:1>\n",
		"- Absent Saved at Acme: <https://example.com/gh:abs:1> (unverified: absent)\n",
		"- Held Saved at Acme: <https://example.com/gh:held:1> (unverified: held)\n",
		"- Stale Saved at Acme: <https://example.com/sr:servicenow:1> (unverified: board stale)\n",
		"- Unrefreshed Saved at Acme: <https://example.com/pg:indeed:1> (unverified: unrefreshed)\n",
	} {
		if !strings.Contains(md, want) {
			t.Fatalf("saved section missing %q:\n%s", want, md)
		}
	}
}

func TestDigestRecoveryAfterCleanReconcile(t *testing.T) {
	ctx := context.Background()
	l, err := ledger.Open(t.TempDir())
	if err != nil {
		t.Fatalf("open ledger: %v", err)
	}
	t.Cleanup(func() { _ = l.Close() })
	b := sources.Board{ATS: posting.SmartRecruiters, Token: "ServiceNow", Company: "ServiceNow"}
	t0 := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	p1 := posting.Posting{Key: "sr:servicenow:1", ATS: posting.SmartRecruiters, Company: "ServiceNow", Title: "Staff Engineer", Description: "Build systems", URL: "https://example.com/1"}
	p2 := posting.Posting{Key: "sr:servicenow:2", ATS: posting.SmartRecruiters, Company: "ServiceNow", Title: "Senior Engineer", Description: "Build more", URL: "https://example.com/2"}

	if _, err := pipeline.Reconcile(ctx, l, b, []posting.Posting{p1, p2}, t0); err != nil {
		t.Fatalf("reconcile: %v", err)
	}
	// Mark p1 Explained so it is eligible for New.
	if err := l.Append(ctx, ledger.Event{V: ledger.SchemaVersion, At: t0.Add(time.Hour), Key: p1.Key, Status: posting.Explained, Annotations: map[string]string{ledger.AnnRank: "80"}}); err != nil {
		t.Fatalf("explain: %v", err)
	}
	// Empty listing triggers mass hold.
	if _, err := pipeline.Reconcile(ctx, l, b, nil, t0.Add(24*time.Hour)); err != nil {
		t.Fatalf("empty reconcile: %v", err)
	}
	_, keys, _ := RenderShown(l.All(), nil, t0.Add(24*time.Hour), Counts{}, Options{})
	if len(keys) != 0 {
		t.Fatalf("held posting must not surface in digest, got %v", keys)
	}
	// Clean listing clears miss marks: p1 immediately surfaces again.
	if _, err := pipeline.Reconcile(ctx, l, b, []posting.Posting{p1, p2}, t0.Add(48*time.Hour)); err != nil {
		t.Fatalf("recovery reconcile: %v", err)
	}
	_, keys, _ = RenderShown(l.All(), nil, t0.Add(48*time.Hour), Counts{}, Options{})
	if len(keys) != 1 || keys[0] != p1.Key {
		t.Fatalf("recovered posting must surface in digest, got %v", keys)
	}
}

func TestDigestSuppressesDeferredScrapes(t *testing.T) {
	ctx := context.Background()
	l, err := ledger.Open(t.TempDir())
	if err != nil {
		t.Fatalf("open ledger: %v", err)
	}
	t.Cleanup(func() { _ = l.Close() })

	t0 := time.Date(2026, 11, 1, 12, 0, 0, 0, time.UTC)
	liBoard := sources.Board{ATS: posting.Page, Token: "www-linkedin-com-scrape", Company: "Acme"}
	newKey, err := posting.PageKey(liBoard.Token, "https://www.linkedin.com/jobs/view/7001")
	if err != nil {
		t.Fatal(err)
	}
	digKey, err := posting.PageKey(liBoard.Token, "https://www.linkedin.com/jobs/view/7002")
	if err != nil {
		t.Fatal(err)
	}
	newScrape := posting.Posting{
		Key: newKey, ATS: posting.Page, Company: "Acme", Title: "Deferred New Scrape",
		Location: "Remote", URL: "https://www.linkedin.com/jobs/view/7001", Description: "Build Go services",
	}
	digScrape := posting.Posting{
		Key: digKey, ATS: posting.Page, Company: "Acme", Title: "Deferred Digested Scrape",
		Location: "Remote", URL: "https://www.linkedin.com/jobs/view/7002", Description: "Build Go platforms",
	}
	ghBoard := sources.Board{ATS: posting.Greenhouse, Token: "acme", Company: "Acme"}
	freshATS := posting.Posting{
		Key: "gh:acme:7003", ATS: posting.Greenhouse, Company: "Acme", Title: "Active ATS Role",
		Location: "Remote", URL: "https://boards.greenhouse.io/acme/jobs/7003", Description: "Build Go systems",
	}

	rc := pipeline.NewReconciler(l)
	if _, err := rc.ReconcilePartial(ctx, liBoard, []posting.Posting{newScrape, digScrape}, t0); err != nil {
		t.Fatal(err)
	}
	if _, err := rc.Reconcile(ctx, ghBoard, []posting.Posting{freshATS}, t0); err != nil {
		t.Fatal(err)
	}
	for _, ev := range []ledger.Event{
		{V: ledger.SchemaVersion, At: t0.Add(time.Hour), Key: newKey, Status: posting.Explained, Annotations: map[string]string{ledger.AnnRank: "90"}},
		{V: ledger.SchemaVersion, At: t0.Add(time.Hour), Key: digKey, Status: posting.Digested, Annotations: map[string]string{ledger.AnnRank: "85"}},
		{V: ledger.SchemaVersion, At: t0.Add(time.Hour), Key: freshATS.Key, Status: posting.Explained, Annotations: map[string]string{ledger.AnnRank: "80"}},
	} {
		if err := l.Append(ctx, ev); err != nil {
			t.Fatal(err)
		}
	}

	// Day 31: ExpireScrapes defers both scrapes (moving LastEvent to day31 while preserving old ScrapeSeenAtKey).
	day31 := t0.Add(31 * 24 * time.Hour)
	rep, err := pipeline.ExpireScrapes(ctx, l, day31, pipeline.ScrapeExpiryOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if rep.Deferred != 2 || rep.Expired != 0 {
		t.Fatalf("day 31 ExpireScrapes = %+v, want Deferred=2 Expired=0", rep)
	}

	md, keys, shown := RenderShown(l.All(), nil, day31, Counts{}, Options{
		TopOpen:             5,
		ExploreBelowFold:    5,
		PartialFreshnessTTL: pipeline.DefaultPartialFreshnessTTL,
	})
	if len(keys) != 1 || keys[0] != freshATS.Key {
		t.Fatalf("new keys = %v, want [%s]", keys, freshATS.Key)
	}
	for _, s := range shown {
		if s.Key == newKey || s.Key == digKey {
			t.Fatalf("deferred scrape %s surfaced in digest section %q", s.Key, s.Section)
		}
	}
	if strings.Contains(md, "Deferred New Scrape") || strings.Contains(md, "Deferred Digested Scrape") {
		t.Fatalf("deferred scrape appeared in digest markdown:\n%s", md)
	}
}

// Ported from PR #321: a deferred stale scrape neither advances nor surfaces
// in the same run, and expires the next day.
func TestDeferredStaleScrapeDoesNotAdvanceOrSurfaceInDigest(t *testing.T) {
	ctx := context.Background()
	l, err := ledger.Open(t.TempDir())
	if err != nil {
		t.Fatalf("open ledger: %v", err)
	}
	t.Cleanup(func() { _ = l.Close() })

	t0 := time.Date(2026, 11, 1, 12, 0, 0, 0, time.UTC)
	b := sources.Board{ATS: posting.Page, Token: "www-linkedin-com-scrape", Company: "Acme"}
	kLive, err := posting.PageKey(b.Token, "https://www.linkedin.com/jobs/view/7001")
	if err != nil {
		t.Fatal(err)
	}
	kExplained, err := posting.PageKey(b.Token, "https://www.linkedin.com/jobs/view/7002")
	if err != nil {
		t.Fatal(err)
	}
	pLive := posting.Posting{Key: kLive, ATS: posting.Page, Company: "Acme", Title: "Staff Engineer", Location: "Remote", URL: "https://www.linkedin.com/jobs/view/7001", Description: "Build Go systems"}
	pExplained := posting.Posting{Key: kExplained, ATS: posting.Page, Company: "Acme", Title: "Platform Engineer", Location: "Remote", URL: "https://www.linkedin.com/jobs/view/7002", Description: "Build distributed systems"}

	if _, err := pipeline.NewReconciler(l).ReconcilePartial(ctx, b, []posting.Posting{pLive, pExplained}, t0); err != nil {
		t.Fatal(err)
	}
	if err := l.Append(ctx, ledger.Event{
		V: ledger.SchemaVersion, At: t0.Add(time.Hour), Key: kExplained, Status: posting.Explained,
		Annotations: map[string]string{ledger.AnnRank: "85", ledger.AnnCoverage: "85", "triage.role_fit": "strong_fit"},
	}); err != nil {
		t.Fatal(err)
	}

	// Day 31: ExpireScrapes defers both stale scrapes (LastEvent advances to day31).
	day31 := t0.Add(31 * 24 * time.Hour)
	rep, err := pipeline.ExpireScrapes(ctx, l, day31, pipeline.ScrapeExpiryOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if rep.Deferred != 2 || rep.Expired != 0 {
		t.Fatalf("day 31 ExpireScrapes = %+v, want Deferred=2 Expired=0", rep)
	}

	// Same run on Day 31: Advance must skip the Live stale scrape.
	vis := pipeline.VisibilityOptions{Now: day31}
	var advanced []posting.Key
	advRep, err := pipeline.Advance(ctx, pipeline.AdvancePlan{Limit: 10, Workers: 1, Visibility: &vis}, pipeline.AdvanceDeps{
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

	// Same run on Day 31: Digest must not surface the Explained stale scrape.
	_, keys, shown := RenderShown(l.All(), nil, day31, Counts{}, Options{TopOpen: 10})
	if len(keys) != 0 || len(shown) != 0 {
		t.Fatalf("day 31 Digest: keys=%v shown=%v, want empty", keys, shown)
	}

	// Day 32: ExpireScrapes marks both Dead.
	day32 := day31.Add(24 * time.Hour)
	rep, err = pipeline.ExpireScrapes(ctx, l, day32, pipeline.ScrapeExpiryOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if rep.Expired != 2 || rep.Deferred != 0 {
		t.Fatalf("day 32 ExpireScrapes = %+v, want Expired=2 Deferred=0", rep)
	}
}

func TestExploreAgeCapAndPSelect(t *testing.T) {
	now := time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)
	mk := func(key posting.Key, status posting.Status, rank string, ageDays int) ledger.Record {
		at := now.Add(-time.Duration(ageDays) * 24 * time.Hour)
		return ledger.Record{
			Key:       key,
			Status:    status,
			FirstSeen: at,
			LastEvent: at,
			Annotations: map[string]string{
				ledger.AnnRank:     rank,
				ledger.AnnCoverage: rank,
				"triage.role_fit":  "strong_fit",
				"triage.backend":   "title",
			},
			Posting: posting.Posting{
				Key:         key,
				Company:     "Co-" + string(key),
				Title:       "Role " + string(key),
				URL:         "https://example.com/" + string(key),
				Description: "Distributed Go services",
				PostedAt:    at,
			},
		}
	}

	recs := []ledger.Record{
		// Digested: 1 topOpen winner (5d), 2 fresh below-fold (10d, 20d), 2 old (>30d: 35d, 60d).
		mk("gh:a:top1", posting.Digested, "95", 5),
		mk("gh:a:fresh1", posting.Digested, "70", 10),
		mk("gh:a:fresh2", posting.Digested, "60", 20),
		mk("gh:a:old1", posting.Digested, "99", 35),
		mk("gh:a:old2", posting.Digested, "50", 60),
		// Dropped: 2 fresh (5d, 15d), 2 old (>30d: 40d, 90d).
		mk("gh:a:drop-fresh1", posting.Dropped, "40", 5),
		mk("gh:a:drop-fresh2", posting.Dropped, "40", 15),
		mk("gh:a:drop-old1", posting.Dropped, "40", 40),
		mk("gh:a:drop-old2", posting.Dropped, "40", 90),
	}

	// Default ExploreMaxAge falls back to TopOpenMaxAge (30d).
	md, _, shown := RenderShown(recs, nil, now, Counts{}, Options{
		TopOpen:          1,
		ExploreBelowFold: 1,
		ExploreDropped:   1,
		TopOpenMaxAge:    30 * 24 * time.Hour,
	})
	var topKeys []posting.Key
	var foldShown, dropShown []Shown
	for _, s := range shown {
		switch s.Section {
		case SectionTopOpen:
			topKeys = append(topKeys, s.Key)
		case SectionExplore:
			switch s.Source {
			case ExploreSourceBelowFold:
				foldShown = append(foldShown, s)
			case ExploreSourceDropped:
				dropShown = append(dropShown, s)
			}
		}
	}
	if len(topKeys) != 1 || topKeys[0] != "gh:a:top1" {
		t.Fatalf("topOpen = %v, want [gh:a:top1]", topKeys)
	}
	// Filtered below-fold pool has 2 fresh roles (fresh1, fresh2) -> p_select = 1/2 = 0.5.
	if len(foldShown) != 1 || (foldShown[0].Key != "gh:a:fresh1" && foldShown[0].Key != "gh:a:fresh2") {
		t.Fatalf("explore:below_fold = %+v, want 1 of fresh1/fresh2", foldShown)
	}
	if foldShown[0].PSelect != 0.5 {
		t.Fatalf("explore:below_fold p_select = %v, want 0.5 (1 of 2 filtered)", foldShown[0].PSelect)
	}
	// Filtered dropped pool has 2 fresh roles -> p_select = 1/2 = 0.5.
	if len(dropShown) != 1 || (dropShown[0].Key != "gh:a:drop-fresh1" && dropShown[0].Key != "gh:a:drop-fresh2") {
		t.Fatalf("explore:dropped = %+v, want 1 of drop-fresh1/drop-fresh2", dropShown)
	}
	if dropShown[0].PSelect != 0.5 {
		t.Fatalf("explore:dropped p_select = %v, want 0.5 (1 of 2 filtered)", dropShown[0].PSelect)
	}
	if !strings.Contains(md, "p_select 0.5") {
		t.Fatalf("markdown missing filtered p_select 0.5:\n%s", md)
	}

	// Explicit ExploreMaxAge (12d) overrides TopOpenMaxAge (30d): only fresh1 (10d) and drop-fresh1 (5d) remain.
	_, _, shown12 := RenderShown(recs, nil, now, Counts{}, Options{
		TopOpen:          1,
		ExploreBelowFold: 5,
		ExploreDropped:   5,
		TopOpenMaxAge:    30 * 24 * time.Hour,
		ExploreMaxAge:    12 * 24 * time.Hour,
	})
	var exKeys12 []posting.Key
	for _, s := range shown12 {
		if s.Section == SectionExplore {
			exKeys12 = append(exKeys12, s.Key)
			if s.PSelect != 1 {
				t.Fatalf("12d explore row %s p_select = %v, want 1", s.Key, s.PSelect)
			}
		}
	}
	if len(exKeys12) != 2 || exKeys12[0] != "gh:a:fresh1" || exKeys12[1] != "gh:a:drop-fresh1" {
		t.Fatalf("12d explore keys = %v, want [gh:a:fresh1 gh:a:drop-fresh1]", exKeys12)
	}

	// Negative ExploreMaxAge disables Explore cap while TopOpenMaxAge still caps topOpen.
	_, _, shownNoCap := RenderShown(recs, nil, now, Counts{}, Options{
		TopOpen:          1,
		ExploreBelowFold: 10,
		ExploreDropped:   10,
		TopOpenMaxAge:    30 * 24 * time.Hour,
		ExploreMaxAge:    -time.Second,
	})
	exCount := 0
	for _, s := range shownNoCap {
		if s.Section == SectionExplore {
			exCount++
		}
	}
	if exCount != 8 {
		t.Fatalf("disabled ExploreMaxAge count = %d, want 8 (4 below_fold + 4 dropped)", exCount)
	}
}

func TestExploreDroppedAbsentGating(t *testing.T) {
	now := time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)
	mkDrop := func(key posting.Key) ledger.Record {
		at := now.Add(-3 * 24 * time.Hour)
		return ledger.Record{
			Key:       key,
			Status:    posting.Dropped,
			FirstSeen: at,
			LastEvent: at,
			Annotations: map[string]string{
				"triage.role_fit": "not_fit",
				"triage.backend":  "title",
			},
			Posting: posting.Posting{
				Key:         key,
				Company:     "Acme",
				Title:       "Drop " + string(key),
				URL:         "https://example.com/" + string(key),
				Description: "Description",
				PostedAt:    at,
			},
		}
	}

	recs := []ledger.Record{
		mkDrop("gh:a:live-drop"),
		mkDrop("gh:a:absent-drop"),
		mkDrop("gh:a:saved-absent-drop"),
	}
	m := map[posting.Key]marks.Mark{
		"gh:a:saved-absent-drop": marks.Saved,
	}
	md, _, shown := RenderShown(recs, m, now, Counts{}, Options{
		ExploreDropped: 1,
		DroppedAbsent: map[posting.Key]bool{
			"gh:a:absent-drop":       true,
			"gh:a:saved-absent-drop": true,
		},
	})
	var dropShown []Shown
	for _, s := range shown {
		if s.Section == SectionExplore && s.Source == ExploreSourceDropped {
			dropShown = append(dropShown, s)
		}
	}
	// Only gh:a:live-drop is eligible -> p_select = 1.
	if len(dropShown) != 1 || dropShown[0].Key != "gh:a:live-drop" || dropShown[0].PSelect != 1 {
		t.Fatalf("explore:dropped = %+v, want [gh:a:live-drop p_select=1]", dropShown)
	}
	// Dropped records never appear in pausedFooterLine.
	if strings.Contains(md, "Paused (unverified):") {
		t.Fatalf("dropped absent should not appear in pausedFooterLine:\n%s", md)
	}
	// Saved absent dropped role gets inline unverified label.
	if !strings.Contains(md, "(unverified: absent)") {
		t.Fatalf("saved absent dropped role missing inline label:\n%s", md)
	}
}
