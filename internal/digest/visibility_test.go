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

	day31 := t0.Add(31 * 24 * time.Hour)
	rc := pipeline.NewReconciler(l)
	if _, err := rc.ReconcilePartial(ctx, liBoard, []posting.Posting{newScrape, digScrape}, t0); err != nil {
		t.Fatal(err)
	}
	if _, err := rc.Reconcile(ctx, ghBoard, []posting.Posting{freshATS}, day31.Add(-5*24*time.Hour)); err != nil {
		t.Fatal(err)
	}
	for _, ev := range []ledger.Event{
		{V: ledger.SchemaVersion, At: t0.Add(time.Hour), Key: newKey, Status: posting.Explained, Annotations: map[string]string{ledger.AnnRank: "90"}},
		{V: ledger.SchemaVersion, At: t0.Add(time.Hour), Key: digKey, Status: posting.Digested, Annotations: map[string]string{ledger.AnnRank: "85"}},
		{V: ledger.SchemaVersion, At: day31.Add(-4 * 24 * time.Hour), Key: freshATS.Key, Status: posting.Explained, Annotations: map[string]string{ledger.AnnRank: "80"}},
	} {
		if err := l.Append(ctx, ev); err != nil {
			t.Fatal(err)
		}
	}

	// Day 31: ExpireScrapes defers both scrapes (moving LastEvent to day31 while preserving old ScrapeSeenAtKey).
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

// Explore's two pools take Top open's age cap: a role older than it is likely
// filled, and p_select counts only the roles inside the cap. Adapted from #658
// (its separate ExploreMaxAge option and dropped-liveness sidecar were not
// taken).
func TestExploreAgeCapAndPSelect(t *testing.T) {
	now := time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)
	mk := func(key posting.Key, status posting.Status, rank string, ageDays int) ledger.Record {
		at := now.Add(-time.Duration(ageDays) * 24 * time.Hour)
		return ledger.Record{
			Key: key, Status: status, FirstSeen: at, LastEvent: at,
			Annotations: map[string]string{
				ledger.AnnRank: rank, ledger.AnnCoverage: rank,
				"triage.role_fit": "strong_fit", "triage.backend": "title",
			},
			Posting: posting.Posting{
				Key: key, Company: "Co-" + string(key), Title: "Role " + string(key),
				URL: "https://example.com/" + string(key), Description: "Distributed Go services", PostedAt: at,
			},
		}
	}
	recs := []ledger.Record{
		mk("gh:a:top1", posting.Digested, "95", 5),
		mk("gh:a:fresh1", posting.Digested, "70", 10),
		mk("gh:a:fresh2", posting.Digested, "60", 20),
		mk("gh:a:old1", posting.Digested, "99", 35),
		mk("gh:a:old2", posting.Digested, "50", 60),
		mk("gh:a:drop-fresh1", posting.Dropped, "40", 5),
		mk("gh:a:drop-fresh2", posting.Dropped, "40", 15),
		mk("gh:a:drop-old1", posting.Dropped, "40", 40),
		mk("gh:a:drop-old2", posting.Dropped, "40", 90),
	}
	for _, tc := range []struct {
		name   string
		maxAge time.Duration
	}{{"explicit 30 days", 30 * 24 * time.Hour}, {"zero is the 30-day default", 0}} {
		t.Run(tc.name, func(t *testing.T) {
			md, _, shown := RenderShown(recs, nil, now, Counts{}, Options{
				TopOpen: 1, ExploreBelowFold: 1, ExploreDropped: 1, TopOpenMaxAge: tc.maxAge,
			})
			var top []posting.Key
			var fold, drop []Shown
			for _, s := range shown {
				switch {
				case s.Section == SectionTopOpen:
					top = append(top, s.Key)
				case s.Section == SectionExplore && s.Source == ExploreSourceBelowFold:
					fold = append(fold, s)
				case s.Section == SectionExplore && s.Source == ExploreSourceDropped:
					drop = append(drop, s)
				}
			}
			if len(top) != 1 || top[0] != "gh:a:top1" {
				t.Fatalf("top open = %v, want [gh:a:top1]", top)
			}
			if len(fold) != 1 || (fold[0].Key != "gh:a:fresh1" && fold[0].Key != "gh:a:fresh2") || fold[0].PSelect != 0.5 {
				t.Fatalf("explore below fold = %+v, want one of fresh1/fresh2 at p_select 0.5", fold)
			}
			if len(drop) != 1 || (drop[0].Key != "gh:a:drop-fresh1" && drop[0].Key != "gh:a:drop-fresh2") || drop[0].PSelect != 0.5 {
				t.Fatalf("explore dropped = %+v, want one of drop-fresh1/drop-fresh2 at p_select 0.5", drop)
			}
			if !strings.Contains(md, "p_select 0.5") {
				t.Fatalf("markdown missing p_select 0.5:\n%s", md)
			}
		})
	}
	_, _, shown := RenderShown(recs, nil, now, Counts{}, Options{
		TopOpen: 1, ExploreBelowFold: 10, ExploreDropped: 10, TopOpenMaxAge: -time.Second,
	})
	n := 0
	for _, s := range shown {
		if s.Section == SectionExplore {
			n++
		}
	}
	if n != 8 {
		t.Fatalf("a negative cap (disabled) listed %d Explore rows, want 8", n)
	}
}

func TestDigestExcludesAgedPostingsAcrossAllActiveSections(t *testing.T) {
	now := time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)
	rankedAnn := map[string]string{
		ledger.AnnRank:     "85",
		ledger.AnnCoverage: "85",
		"triage.role_fit":  "strong_fit",
		"triage.backend":   "title",
	}
	mk := func(key posting.Key, status posting.Status, company, title string, ann map[string]string, postedAt, firstSeen time.Time) ledger.Record {
		return ledger.Record{
			Key:         key,
			Status:      status,
			FirstSeen:   firstSeen,
			LastEvent:   firstSeen,
			Annotations: ann,
			Posting: posting.Posting{
				Key:         key,
				Company:     company,
				Title:       title,
				URL:         "https://example.com/" + string(key),
				Description: "Build distributed Go services",
				PostedAt:    postedAt,
			},
		}
	}

	recs := []ledger.Record{
		// Fresh Explained (ranked + unranked) -> included
		mk("gh:acme:fresh-ranked", posting.Explained, "Acme", "Fresh Ranked", rankedAnn, now.Add(-5*24*time.Hour), now.Add(-5*24*time.Hour)),
		mk("gh:acme:fresh-unranked", posting.Explained, "Acme", "Fresh Unranked", nil, now.Add(-3*24*time.Hour), now.Add(-3*24*time.Hour)),
		// 90d and 365d Explained (ranked + unranked) -> excluded
		mk("gh:acme:old-90d-ranked", posting.Explained, "Acme", "Old 90d Ranked", rankedAnn, now.Add(-90*24*time.Hour), now.Add(-24*time.Hour)),
		mk("gh:acme:old-365d-ranked", posting.Explained, "Acme", "Old 365d Ranked", rankedAnn, now.Add(-365*24*time.Hour), now.Add(-24*time.Hour)),
		mk("gh:acme:old-90d-unranked", posting.Explained, "Acme", "Old 90d Unranked", nil, now.Add(-90*24*time.Hour), now.Add(-24*time.Hour)),
		// Undated AgeNeutral 90d -> included
		mk("gh:google:neutral-90d", posting.Explained, "Google", "Neutral Undated", rankedAnn, time.Time{}, now.Add(-90*24*time.Hour)),
		// Zero and future timestamps -> included (fail-safe)
		mk("gh:acme:zero-ts", posting.Explained, "Acme", "Zero TS", rankedAnn, time.Time{}, time.Time{}),
		mk("gh:acme:future-ts", posting.Explained, "Acme", "Future TS", rankedAnn, now.Add(48*time.Hour), time.Time{}),
		// Saved 90d role -> stays in SectionSaved with inline "(unverified: aged out)" label
		mk("gh:acme:saved-90d", posting.Digested, "Acme", "Saved Old Role", rankedAnn, now.Add(-90*24*time.Hour), now.Add(-90*24*time.Hour)),
	}
	m := map[posting.Key]marks.Mark{
		"gh:acme:saved-90d": marks.Saved,
	}
	opts := Options{
		TopOpen:       10,
		TopOpenMaxAge: 30 * 24 * time.Hour,
		AgeNeutral:    map[string]bool{"google": true},
	}

	md, keys, shown := RenderShown(recs, m, now, Counts{}, opts)
	keySet := map[posting.Key]bool{}
	for _, k := range keys {
		keySet[k] = true
	}
	for _, want := range []posting.Key{"gh:acme:fresh-ranked", "gh:acme:fresh-unranked", "gh:google:neutral-90d", "gh:acme:zero-ts", "gh:acme:future-ts"} {
		if !keySet[want] {
			t.Fatalf("expected key %s in returned keys, got %v", want, keys)
		}
	}
	for _, unwanted := range []posting.Key{"gh:acme:old-90d-ranked", "gh:acme:old-365d-ranked", "gh:acme:old-90d-unranked"} {
		if keySet[unwanted] {
			t.Fatalf("aged key %s must not be in returned keys: %v", unwanted, keys)
		}
	}
	for _, s := range shown {
		if s.Section == SectionRanked || s.Section == SectionUnranked {
			if s.Key == "gh:acme:old-90d-ranked" || s.Key == "gh:acme:old-365d-ranked" || s.Key == "gh:acme:old-90d-unranked" {
				t.Fatalf("aged key %s surfaced in section %q", s.Key, s.Section)
			}
		}
	}

	// Saved aged role must stay in Saved with inline label.
	wantSavedLine := "- Saved Old Role at Acme: <https://example.com/gh:acme:saved-90d> (unverified: aged out)\n"
	if !strings.Contains(md, wantSavedLine) {
		t.Fatalf("saved section missing aged-out inline label %q:\n%s", wantSavedLine, md)
	}
	// Paused footer must report the 4 aged-out open roles (3 Explained + 1 Digested saved).
	wantFooter := "Paused (unverified): 4 open role(s) (4 aged out)"
	if !strings.Contains(md, wantFooter) {
		t.Fatalf("footer missing %q:\n%s", wantFooter, md)
	}

	// Negative TopOpenMaxAge disables the posting-age gate for historical fixtures.
	disabledOpts := opts
	disabledOpts.TopOpenMaxAge = -time.Second
	_, allKeys, _ := RenderShown(recs, m, now, Counts{}, disabledOpts)
	if len(allKeys) != 8 {
		t.Fatalf("disabled TopOpenMaxAge returned %d keys (%v), want 8", len(allKeys), allKeys)
	}
}
