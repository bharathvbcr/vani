package digest

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/bharathvbcr/Vani/internal/jobinsight"
	"github.com/bharathvbcr/Vani/internal/ledger"
	"github.com/bharathvbcr/Vani/internal/marks"
	"github.com/bharathvbcr/Vani/internal/posting"
)

func TestNewRolesStalenessCapDefaultExcludesStalePostings(t *testing.T) {
	now := time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)
	mk := func(key posting.Key, status posting.Status, rank string, postedAgeDays, seenAgeDays int) ledger.Record {
		ann := map[string]string{"triage.role_fit": "strong_fit", "triage.role_fit.reading": "answered", "triage.role_fit.p": "0.9"}
		if rank != "" {
			ann[ledger.AnnRank] = rank
			ann[ledger.AnnCoverage] = rank
		}
		if status == posting.Unsure {
			ann[ledger.AnnTriageUnsure] = "ambiguous"
		}
		posted := now.Add(-time.Duration(postedAgeDays) * 24 * time.Hour)
		seen := now.Add(-time.Duration(seenAgeDays) * 24 * time.Hour)
		return ledger.Record{
			Key: key, Status: status, FirstSeen: seen, LastEvent: seen,
			Annotations: ann,
			Posting: posting.Posting{
				Key: key, Company: "Co-" + string(key), Title: "Engineer " + string(key),
				URL:         "https://boards.greenhouse.io/acme/jobs/" + string(key),
				Description: "Distributed systems in Go", PostedAt: posted,
			},
		}
	}

	recs := []ledger.Record{
		mk("gh:acme:fresh-ranked", posting.Explained, "85", 5, 2),
		mk("gh:acme:fresh-unranked", posting.Explained, "", 3, 1),
		mk("gh:acme:fresh-unsure", posting.Unsure, "", 1, 1),
		mk("gh:acme:boundary-30d", posting.Explained, "80", 30, 1),
		mk("gh:acme:stale-90d-ranked", posting.Explained, "95", 90, 1),
		mk("gh:acme:stale-365d-ranked", posting.Explained, "98", 365, 1),
		mk("gh:acme:stale-90d-unranked", posting.Explained, "", 90, 1),
		mk("gh:acme:stale-90d-unsure", posting.Unsure, "", 90, 1),
	}

	statusBefore := make(map[posting.Key]posting.Status, len(recs))
	for _, r := range recs {
		statusBefore[r.Key] = r.Status
	}
	md, keys, shown := RenderShown(recs, nil, now, Counts{}, Options{
		WatchedBoards: map[string]bool{"gh:acme:": true},
	})

	wantKeys := []posting.Key{
		"gh:acme:fresh-ranked",
		"gh:acme:fresh-unranked",
		"gh:acme:fresh-unsure",
		"gh:acme:boundary-30d",
	}
	if len(keys) != len(wantKeys) {
		t.Fatalf("keys = %v, want %d keys (%v)", keys, len(wantKeys), wantKeys)
	}
	for _, wk := range wantKeys {
		if !slices.Contains(keys, wk) {
			t.Errorf("expected key %s in keys %v", wk, keys)
		}
	}
	for _, staleKey := range []posting.Key{
		"gh:acme:stale-90d-ranked",
		"gh:acme:stale-365d-ranked",
		"gh:acme:stale-90d-unranked",
		"gh:acme:stale-90d-unsure",
	} {
		if slices.Contains(keys, staleKey) {
			t.Errorf("stale key %s unexpectedly included in keys %v", staleKey, keys)
		}
		for _, s := range shown {
			if s.Key == staleKey {
				t.Errorf("stale key %s unexpectedly surfaced in section %q", staleKey, s.Section)
			}
		}
	}
	if wantFooter := "Stale new roles withheld: 4 role(s) older than 30 days"; !strings.Contains(md, wantFooter) {
		t.Fatalf("digest footer missing %q:\n%s", wantFooter, md)
	}
	// Verify ledger records were not mutated: each keeps the status it had.
	for _, r := range recs {
		if r.Status != statusBefore[r.Key] {
			t.Errorf("record %s status mutated from %s to %s", r.Key, statusBefore[r.Key], r.Status)
		}
	}
}

// The withheld count includes Saved and Applied roles (Listable excludes only
// Hidden), which the default Jobs view ("new") leaves out, so the footer
// points to the view that lists them.
func TestNewRolesStaleFooterPointsToAViewWithMarkedRoles(t *testing.T) {
	now := time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)
	at := now.Add(-90 * 24 * time.Hour)
	k := posting.Key("gh:acme:applied-90d")
	recs := []ledger.Record{{
		Key: k, Status: posting.Explained, FirstSeen: at, LastEvent: at,
		Annotations: map[string]string{ledger.AnnRank: "80", ledger.AnnCoverage: "80"},
		Posting: posting.Posting{Key: k, Company: "Acme", Title: "Role",
			URL: "https://boards.greenhouse.io/acme/jobs/1", PostedAt: at},
	}}
	md, _, _ := RenderShown(recs, map[posting.Key]marks.Mark{k: marks.Applied}, now, Counts{}, Options{})
	if want := "Stale new roles withheld: 1 role(s) older than 30 days"; !strings.Contains(md, want) {
		t.Fatalf("footer missing %q:\n%s", want, md)
	}
	if want := "vani jobs list --view all"; !strings.Contains(md, want) {
		t.Fatalf("footer does not point to %q, which lists marked roles:\n%s", want, md)
	}
}

func TestNewRolesStalenessCapOverridesDisableAndFooterAccounting(t *testing.T) {
	now := time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)
	mk := func(key posting.Key, status posting.Status, ageDays int) ledger.Record {
		at := now.Add(-time.Duration(ageDays) * 24 * time.Hour)
		return ledger.Record{
			Key: key, Status: status, FirstSeen: at, LastEvent: at,
			Annotations: map[string]string{ledger.AnnRank: "80", ledger.AnnCoverage: "80"},
			Posting: posting.Posting{
				Key: key, Company: "Acme", Title: "Role " + string(key),
				URL: "https://example.com/" + string(key), PostedAt: at,
			},
		}
	}

	recs := []ledger.Record{
		mk("gh:a:fresh5", posting.Explained, 5),
		mk("gh:a:mid20", posting.Explained, 20),
		mk("gh:a:old90", posting.Explained, 90),
		mk("gh:a:hidden90", posting.Explained, 90),
		mk("gh:stale:paused90", posting.Explained, 90),
		mk("gh:a:digested20", posting.Digested, 20),
		mk("gh:a:dropped90", posting.Dropped, 90),
		mk("gh:a:dead90", posting.Dead, 90),
	}
	m := map[posting.Key]marks.Mark{"gh:a:hidden90": marks.Hidden}

	// Custom 14-day NewRolesMaxAge filters mid20 and old90, independent of 60-day TopOpenMaxAge.
	// Hidden, paused (stale board), Digested, Dropped, and Dead roles must not be counted.
	md, keys, shown := RenderShown(recs, m, now, Counts{}, Options{
		TopOpen:        5,
		TopOpenMaxAge:  60 * 24 * time.Hour,
		NewRolesMaxAge: 14 * 24 * time.Hour,
		StaleBoards:    map[string]bool{"gh:stale:": true},
	})
	if len(keys) != 1 || keys[0] != "gh:a:fresh5" {
		t.Fatalf("14d cap keys = %v, want [gh:a:fresh5]", keys)
	}
	hasTopOpen := false
	for _, s := range shown {
		if s.Key == "gh:a:digested20" && s.Section == SectionTopOpen {
			hasTopOpen = true
		}
	}
	if !hasTopOpen {
		t.Fatalf("Top open should honor TopOpenMaxAge (60d) independently of NewRolesMaxAge (14d)")
	}
	if want := "Stale new roles withheld: 2 role(s) older than 14 days"; !strings.Contains(md, want) {
		t.Fatalf("footer missing %q:\n%s", want, md)
	}

	// Negative NewRolesMaxAge disables the cap and omits the stale-withheld footer line.
	mdDisabled, keysDisabled, _ := RenderShown(recs, m, now, Counts{}, Options{
		NewRolesMaxAge: -time.Second,
		StaleBoards:    map[string]bool{"gh:stale:": true},
	})
	if len(keysDisabled) != 3 {
		t.Fatalf("disabled cap keys = %v, want 3 (fresh5, mid20, old90)", keysDisabled)
	}
	if strings.Contains(mdDisabled, "Stale new roles withheld") {
		t.Fatalf("disabled cap should not emit stale-withheld footer:\n%s", mdDisabled)
	}

	// No stale roles withheld -> footer line omitted.
	mdFresh, _, _ := RenderShown([]ledger.Record{mk("gh:a:fresh5", posting.Explained, 5)}, nil, now, Counts{}, Options{})
	if strings.Contains(mdFresh, "Stale new roles withheld") {
		t.Fatalf("all-fresh digest should not emit stale-withheld footer:\n%s", mdFresh)
	}
}

func TestNewRolesStalenessCapFailSafeAndAgeNeutral(t *testing.T) {
	now := time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)
	mk := func(key posting.Key, company string, posted, seen time.Time) ledger.Record {
		return ledger.Record{
			Key: key, Status: posting.Explained, FirstSeen: seen, LastEvent: seen,
			Annotations: map[string]string{ledger.AnnRank: "80", ledger.AnnCoverage: "80"},
			Posting: posting.Posting{
				Key: key, Company: company, Title: "Engineer " + string(key),
				URL: "https://example.com/" + string(key), PostedAt: posted,
			},
		}
	}

	recs := []ledger.Record{
		// Zero timestamps fail safe -> eligible.
		mk("gh:a:zero", "Acme", time.Time{}, time.Time{}),
		// Future timestamps fail safe -> eligible.
		mk("gh:a:future", "Acme", now.Add(48*time.Hour), now.Add(48*time.Hour)),
		// Placeholder 1970-01-01 PostedAt with recent FirstSeen -> falls back to FirstSeen -> eligible.
		mk("gh:a:epoch", "Acme", time.Date(1970, 1, 1, 0, 0, 0, 0, time.UTC), now.Add(-3*24*time.Hour)),
		// Refreshed repost PostedAt (2d) newer than old FirstSeen (60d) -> uses FirstSeen -> withheld.
		mk("gh:a:repost", "Acme", now.Add(-2*24*time.Hour), now.Add(-60*24*time.Hour)),
		// Undated posting from AgeNeutral employer seen 90d ago -> exempt -> eligible.
		mk("gh:a:neutral-undated", "  Google  ", time.Time{}, now.Add(-90*24*time.Hour)),
		// Dated posting from AgeNeutral employer posted 90d ago -> uses PostedAt -> withheld.
		mk("gh:a:neutral-dated", "Google", now.Add(-90*24*time.Hour), now.Add(-2*24*time.Hour)),
		// Saved stale role -> withheld from new roles, still shown under Saved.
		mk("gh:a:saved-stale", "Acme", now.Add(-90*24*time.Hour), now.Add(-90*24*time.Hour)),
	}
	m := map[posting.Key]marks.Mark{"gh:a:saved-stale": marks.Saved}

	md, keys, shown := RenderShown(recs, m, now, Counts{}, Options{
		RankContext: &jobinsight.RankContext{AgeNeutral: jobinsight.AgeNeutralSet([]string{"Google"})},
	})

	wantEligible := []posting.Key{"gh:a:zero", "gh:a:future", "gh:a:epoch", "gh:a:neutral-undated"}
	if len(keys) != len(wantEligible) {
		t.Fatalf("keys = %v, want %v", keys, wantEligible)
	}
	for _, k := range wantEligible {
		if !slices.Contains(keys, k) {
			t.Errorf("expected fail-safe/exempt key %s in keys %v", k, keys)
		}
	}
	for _, k := range []posting.Key{"gh:a:repost", "gh:a:neutral-dated", "gh:a:saved-stale"} {
		if slices.Contains(keys, k) {
			t.Errorf("key %s should have been withheld from new-role keys %v", k, keys)
		}
	}
	savedShown := false
	for _, s := range shown {
		if s.Key == "gh:a:saved-stale" && s.Section == SectionSaved {
			savedShown = true
		}
	}
	if !savedShown {
		t.Fatalf("saved stale role should still appear in SectionSaved")
	}
	if want := "Stale new roles withheld: 3 role(s) older than 30 days"; !strings.Contains(md, want) {
		t.Fatalf("footer missing %q:\n%s", want, md)
	}
}

// With NewRolesMaxAge unset, the new-roles cap is TopOpenMaxAge: one config
// knob (digest.top_open_max_age_days) governs New, Top open and Explore.
func TestNewRolesStalenessCapInheritsTopOpenMaxAge(t *testing.T) {
	now := time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)
	mk := func(key posting.Key, ageDays int) ledger.Record {
		at := now.Add(-time.Duration(ageDays) * 24 * time.Hour)
		return ledger.Record{
			Key: key, Status: posting.Explained, FirstSeen: at, LastEvent: at,
			Annotations: map[string]string{ledger.AnnRank: "80", ledger.AnnCoverage: "80"},
			Posting: posting.Posting{
				Key: key, Company: "Acme", Title: "Role " + string(key),
				URL: "https://example.com/" + string(key), PostedAt: at,
			},
		}
	}
	recs := []ledger.Record{mk("gh:a:fresh5", 5), mk("gh:a:mid20", 20)}

	md, keys, _ := RenderShown(recs, nil, now, Counts{}, Options{TopOpenMaxAge: 14 * 24 * time.Hour})
	if len(keys) != 1 || keys[0] != "gh:a:fresh5" {
		t.Fatalf("keys = %v, want [gh:a:fresh5] under the inherited 14-day cap", keys)
	}
	if want := "Stale new roles withheld: 1 role(s) older than 14 days"; !strings.Contains(md, want) {
		t.Fatalf("footer missing %q:\n%s", want, md)
	}

	// A negative TopOpenMaxAge disables both caps.
	_, keys, _ = RenderShown(recs, nil, now, Counts{}, Options{TopOpenMaxAge: -time.Second})
	if len(keys) != 2 {
		t.Fatalf("keys = %v, want both roles with the inherited cap disabled", keys)
	}
}

func TestTopOpenAndExploreAgeNeutralExemption(t *testing.T) {
	now := time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)
	mk := func(key posting.Key, status posting.Status, company, rank string, posted, seen time.Time) ledger.Record {
		ann := map[string]string{
			"triage.role_fit": "strong_fit", "triage.role_fit.reading": "answered", "triage.role_fit.p": "0.9",
		}
		if rank != "" {
			ann[ledger.AnnRank] = rank
			ann[ledger.AnnCoverage] = rank
		}
		return ledger.Record{
			Key: key, Status: status, FirstSeen: seen, LastEvent: seen,
			Annotations: ann,
			Posting: posting.Posting{
				Key: key, Company: company, Title: "Engineer " + string(key),
				URL: "https://example.com/" + string(key), PostedAt: posted,
			},
		}
	}

	old := now.Add(-90 * 24 * time.Hour)
	recent := now.Add(-2 * 24 * time.Hour)
	epoch := time.Date(1970, 1, 1, 0, 0, 0, 0, time.UTC)

	recs := []ledger.Record{
		// Undated AgeNeutral Digested > 30d (trimmed/case-insensitive company) -> eligible for Top open.
		mk("gh:g:top-undated", posting.Digested, "  Google  ", "95", time.Time{}, old),
		// Placeholder 1970-01-01 PostedAt on AgeNeutral Digested > 30d -> FromSeen -> eligible (below fold when TopOpen=1).
		mk("gh:g:fold-epoch", posting.Digested, "Google", "70", epoch, old),
		// Refreshed PostedAt newer than old FirstSeen on AgeNeutral Digested > 30d -> FromSeen -> eligible (below fold when TopOpen=1).
		mk("gh:g:fold-repost", posting.Digested, "GOOGLE", "60", recent, old),
		// Dated AgeNeutral Digested > 30d -> FromPosted -> still expires.
		mk("gh:g:top-dated", posting.Digested, "Google", "99", old, recent),
		// Non-neutral undated Digested > 30d -> still expires.
		mk("gh:a:top-undated", posting.Digested, "Acme", "99", time.Time{}, old),
		// Undated AgeNeutral Dropped > 30d -> eligible for explore:dropped.
		mk("gh:g:drop-undated", posting.Dropped, "  Google  ", "", time.Time{}, old),
		// Dated AgeNeutral Dropped > 30d -> still expires.
		mk("gh:g:drop-dated", posting.Dropped, "Google", "", old, recent),
		// Non-neutral undated Dropped > 30d -> still expires.
		mk("gh:a:drop-undated", posting.Dropped, "Acme", "", time.Time{}, old),
	}

	ageNeutral := jobinsight.AgeNeutralSet([]string{"Google"})

	// With TopOpen=1, gh:g:top-undated takes Top open, leaving the 2 other exempt
	// Digested roles for explore:below_fold (p_select = 1/2) and 1 exempt Dropped
	// role for explore:dropped (p_select = 1).
	_, _, shown := RenderShown(recs, nil, now, Counts{}, Options{
		TopOpen:          1,
		ExploreBelowFold: 1,
		ExploreDropped:   1,
		RankContext:      &jobinsight.RankContext{AgeNeutral: ageNeutral},
	})

	var topKeys []posting.Key
	var belowFold, dropped []Shown
	expiredKeys := map[posting.Key]bool{
		"gh:g:top-dated":    true,
		"gh:a:top-undated":  true,
		"gh:g:drop-dated":   true,
		"gh:a:drop-undated": true,
	}
	for _, s := range shown {
		if expiredKeys[s.Key] {
			t.Errorf("expired key %s unexpectedly surfaced in section %q (source %q)", s.Key, s.Section, s.Source)
		}
		switch s.Section {
		case SectionTopOpen:
			topKeys = append(topKeys, s.Key)
		case SectionExplore:
			switch s.Source {
			case ExploreSourceBelowFold:
				belowFold = append(belowFold, s)
			case ExploreSourceDropped:
				dropped = append(dropped, s)
			}
		}
	}
	if !slices.Equal(topKeys, []posting.Key{"gh:g:top-undated"}) {
		t.Fatalf("TopOpen keys = %v, want [gh:g:top-undated]", topKeys)
	}
	if len(belowFold) != 1 {
		t.Fatalf("explore:below_fold count = %d, want 1", len(belowFold))
	}
	if belowFold[0].Key != "gh:g:fold-epoch" && belowFold[0].Key != "gh:g:fold-repost" {
		t.Errorf("explore:below_fold key = %s, want gh:g:fold-epoch or gh:g:fold-repost", belowFold[0].Key)
	}
	if belowFold[0].PSelect != 0.5 {
		t.Errorf("explore:below_fold PSelect = %g, want 0.5 (1 of 2 eligible)", belowFold[0].PSelect)
	}
	if len(dropped) != 1 || dropped[0].Key != "gh:g:drop-undated" || dropped[0].PSelect != 1 {
		t.Fatalf("explore:dropped = %+v, want [gh:g:drop-undated with PSelect=1]", dropped)
	}

	// With TopOpen=10, all three exempt Digested roles appear in Top open.
	_, _, shownAll := RenderShown(recs, nil, now, Counts{}, Options{
		TopOpen:        10,
		ExploreDropped: 10,
		RankContext:    &jobinsight.RankContext{AgeNeutral: ageNeutral},
	})
	var allTop []posting.Key
	for _, s := range shownAll {
		if s.Section == SectionTopOpen {
			allTop = append(allTop, s.Key)
		}
	}
	for _, want := range []posting.Key{"gh:g:top-undated", "gh:g:fold-epoch", "gh:g:fold-repost"} {
		if !slices.Contains(allTop, want) {
			t.Errorf("TopOpen missing exempt key %s (got %v)", want, allTop)
		}
	}
	if len(allTop) != 3 {
		t.Errorf("TopOpen len = %d (%v), want 3", len(allTop), allTop)
	}
}
