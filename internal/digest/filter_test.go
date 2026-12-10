package digest

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/bharathvbcr/Vani/internal/ledger"
	"github.com/bharathvbcr/Vani/internal/marks"
	"github.com/bharathvbcr/Vani/internal/pipeline"
	"github.com/bharathvbcr/Vani/internal/posting"
)

func TestDigestFilterOmitsAbsentHeldStaleAndExpiredPartialIngest(t *testing.T) {
	okExpl := rec("gh:ok:1", posting.Explained, "Verified New", fit("strong_fit"))
	absentExpl := rec("gh:ok:2", posting.Explained, "Absent New", fit("strong_fit"))
	absentExpl.MissedRuns = 1

	heldExpl := rec("gh:ok:3", posting.Explained, "Held New", fit("strong_fit"))
	heldExpl.Annotations[pipeline.MassMissedSinceKey] = "2026-10-10T00:00:00Z"

	staleGH := rec("gh:stale:1", posting.Explained, "Stale GH", fit("strong_fit"))
	staleWD := rec("wd:acme:external:r-1", posting.Explained, "Stale WD", fit("strong_fit"))
	staleHM := rec("hm:himalayas:co:job-1", posting.Explained, "Stale HM", fit("strong_fit"))
	staleSR := rec("sr:ServiceNow:99", posting.Unsure, "Stale SR", fit("strong_fit"))
	// Prefix boundary check: "gh:stale:" must not match "gh:stale-corp:1".
	nearStale := rec("gh:stale-corp:1", posting.Explained, "Near Stale OK", fit("strong_fit"))

	// Partial-ingest posting.Page records (token ends in "-scrape"):
	expiredPartial := rec("pg:www-indeed-com-scrape:old", posting.Explained, "Expired Indeed", fit("strong_fit"))
	expiredPartial.Posting.ATS = posting.Page
	expiredPartial.Posting.SeenAt = day.Add(-15 * 24 * time.Hour)
	expiredPartial.FirstSeen = expiredPartial.Posting.SeenAt

	freshPartial := rec("pg:www-indeed-com-scrape:fresh", posting.Explained, "Fresh Indeed", fit("strong_fit"))
	freshPartial.Posting.ATS = posting.Page
	freshPartial.Posting.SeenAt = day.Add(-5 * 24 * time.Hour)
	freshPartial.FirstSeen = freshPartial.Posting.SeenAt

	// Watched posting.Page board (token does NOT end in "-scrape") is not expired by partial TTL.
	watchedPage := rec("pg:chroma-careers:1", posting.Explained, "Watched Page Old", fit("strong_fit"))
	watchedPage.Posting.ATS = posting.Page
	watchedPage.Posting.SeenAt = day.Add(-30 * 24 * time.Hour)
	watchedPage.FirstSeen = watchedPage.Posting.SeenAt

	// Top open and Explore candidates (Digested and Dropped):
	okOpen := rec("gh:ok:open", posting.Digested, "Verified Open", fit("strong_fit"))
	absentOpen := rec("gh:ok:open-absent", posting.Digested, "Absent Open", fit("strong_fit"))
	absentOpen.MissedRuns = 1
	heldOpen := rec("gh:ok:open-held", posting.Digested, "Held Open", fit("strong_fit"))
	heldOpen.Annotations[pipeline.MassMissedSinceKey] = "2026-10-10T00:00:00Z"
	staleOpen := rec("gh:stale:open", posting.Digested, "Stale Open", fit("strong_fit"))
	expiredOpen := rec("pg:indeed-scrape:open", posting.Digested, "Expired Open", fit("strong_fit"))
	expiredOpen.Posting.ATS = posting.Page
	expiredOpen.FirstSeen = day.Add(-20 * 24 * time.Hour)

	okDrop := dropped("gh:ok:drop", "title", "role_fit", "mismatch_domain")
	absentDrop := dropped("gh:ok:drop-absent", "title", "role_fit", "mismatch_domain")
	absentDrop.MissedRuns = 2
	staleDrop := dropped("gh:stale:drop", "title", "role_fit", "mismatch_domain")

	recs := []ledger.Record{
		okExpl, absentExpl, heldExpl, staleGH, staleWD, staleHM, staleSR, nearStale,
		expiredPartial, freshPartial, watchedPage,
		okOpen, absentOpen, heldOpen, staleOpen, expiredOpen,
		okDrop, absentDrop, staleDrop,
	}
	opts := Options{
		TopOpen:          10,
		ExploreBelowFold: 5,
		ExploreDropped:   5,
		Rules:            rules,
		StaleBoardPrefixes: map[string]bool{
			"gh:stale:":         true,
			"wd:acme:external:": true,
			"hm:himalayas:":     true,
			"sr:servicenow:":    true,
		},
	}

	md, keys, shown := RenderShown(recs, nil, day, Counts{}, opts)

	wantNew := []posting.Key{"gh:ok:1", "gh:stale-corp:1", "pg:chroma-careers:1", "pg:www-indeed-com-scrape:fresh"}
	gotNew := slices.Clone(keys)
	slices.Sort(gotNew)
	slices.Sort(wantNew)
	if !slices.Equal(gotNew, wantNew) {
		t.Fatalf("new keys = %v, want %v", gotNew, wantNew)
	}

	if got := sectionKeys(shown, SectionTopOpen); !slices.Equal(got, []string{"gh:ok:open"}) {
		t.Fatalf("top open = %v, want [gh:ok:open]", got)
	}
	if got := sectionKeys(shown, SectionExplore); !slices.Equal(got, []string{"gh:ok:drop"}) {
		t.Fatalf("explore = %v, want [gh:ok:drop]", got)
	}

	for _, forbidden := range []string{
		"Absent New", "Held New", "Stale GH", "Stale WD", "Stale HM", "Stale SR", "Expired Indeed",
		"Absent Open", "Held Open", "Stale Open", "Expired Open",
		"gh:ok:drop-absent", "gh:stale:drop",
	} {
		if strings.Contains(md, forbidden) {
			t.Errorf("digest leaked suppressed role %q:\n%s", forbidden, md)
		}
	}

	// 7 suppressed New + 4 suppressed Digested + 2 suppressed Dropped = 13.
	if !strings.Contains(md, "Suppressed unverified roles: 13 ") {
		t.Fatalf("footer missing suppressed count (want 13):\n%s", md)
	}

	// Custom PartialIngestTTL of 3 days expires the 5-day-old partial ingest.
	opts.PartialIngestTTL = 3 * 24 * time.Hour
	_, keysShort, _ := RenderShown([]ledger.Record{freshPartial}, nil, day, Counts{}, opts)
	if len(keysShort) != 0 {
		t.Fatalf("custom TTL did not expire 5d partial ingest: %v", keysShort)
	}
	// Negative TTL falls back to DefaultPartialIngestTTL (14 days).
	opts.PartialIngestTTL = -5 * time.Hour
	_, keysNeg, _ := RenderShown([]ledger.Record{freshPartial, expiredPartial}, nil, day, Counts{}, opts)
	if !slices.Equal(keysNeg, []posting.Key{"pg:www-indeed-com-scrape:fresh"}) {
		t.Fatalf("negative TTL fallback keys = %v", keysNeg)
	}
}

func TestSuppressedRolesNotMarkedDigestedAndPublishOnRecovery(t *testing.T) {
	expl := rec("gh:flaky:1", posting.Explained, "Flaky Explained", fit("strong_fit"))
	uns := rec("gh:flaky:2", posting.Unsure, "Flaky Unsure", fit("partial_fit"))
	recs := []ledger.Record{expl, uns}

	md, keys, shown := RenderShown(recs, nil, day, Counts{}, Options{
		StaleBoardPrefixes: map[string]bool{"gh:flaky:": true},
	})
	if len(keys) != 0 || len(shown) != 0 {
		t.Fatalf("suppressed roles returned keys=%v shown=%v, want empty", keys, shown)
	}
	if !strings.Contains(md, "Suppressed unverified roles: 2 ") {
		t.Fatalf("footer missing suppressed count:\n%s", md)
	}

	// Once the board recovers, both publish and are returned in keys to be marked Digested.
	md2, keys2, _ := RenderShown(recs, nil, day, Counts{}, Options{})
	if !slices.Equal(keys2, []posting.Key{"gh:flaky:1", "gh:flaky:2"}) {
		t.Fatalf("recovered keys = %v, want [gh:flaky:1 gh:flaky:2]", keys2)
	}
	if strings.Contains(md2, "Suppressed unverified roles:") {
		t.Fatalf("footer printed suppressed count when 0:\n%s", md2)
	}
}

func TestTopOpenAgeDecayDemotesOlderEquallyRelevantRoles(t *testing.T) {
	freshStrong := aged(rec("gh:a:fresh", posting.Digested, "Fresh Strong", fit("strong_fit")), 0)
	monthOldStrong := aged(rec("gh:a:month", posting.Digested, "Month Old Strong", fit("strong_fit")), 30)
	staleStrong := aged(rec("gh:a:ancient", posting.Digested, "Ancient Strong", fit("strong_fit")), 120)
	freshPartial := aged(rec("gh:a:partial", posting.Digested, "Fresh Partial", fit("partial_fit")), 0)

	recs := []ledger.Record{staleStrong, monthOldStrong, freshPartial, freshStrong}
	_, _, shown := RenderShown(recs, nil, day, Counts{}, Options{TopOpen: 10})
	got := sectionKeys(shown, SectionTopOpen)

	// Fresh strong must beat 30d strong; fresh partial must beat 120d strong.
	if got[0] != "gh:a:fresh" {
		t.Fatalf("top open = %v, want fresh strong first", got)
	}
	idxMonth := slices.Index(got, "gh:a:month")
	idxFresh := slices.Index(got, "gh:a:fresh")
	idxPartial := slices.Index(got, "gh:a:partial")
	idxAncient := slices.Index(got, "gh:a:ancient")
	if !(idxFresh < idxMonth) {
		t.Fatalf("expected fresh strong before 30d strong, got %v", got)
	}
	if !(idxPartial < idxAncient) {
		t.Fatalf("expected fresh partial before 120d strong, got %v", got)
	}
}

func TestSavedRolesKeptWithEscapedUnverifiedNote(t *testing.T) {
	okSaved := rec("gh:ok:1", posting.Digested, "Verified Saved", fit("strong_fit"))
	absentSaved := rec("gh:ok:2", posting.Digested, "Absent Saved", fit("strong_fit"))
	absentSaved.MissedRuns = 1
	heldSaved := rec("gh:ok:3", posting.Digested, "Held Saved", fit("strong_fit"))
	heldSaved.Annotations[pipeline.MassMissedSinceKey] = "2026-10-10T00:00:00Z"
	staleSaved := rec("gh:stale:4", posting.Digested, "Stale Saved", fit("strong_fit"))
	expiredSaved := rec("pg:indeed-scrape:5", posting.Digested, "Expired Saved", fit("strong_fit"))
	expiredSaved.Posting.ATS = posting.Page
	expiredSaved.Posting.SeenAt = day.Add(-20 * 24 * time.Hour)

	m := map[posting.Key]marks.Mark{
		okSaved.Key:      marks.Saved,
		absentSaved.Key:  marks.Saved,
		heldSaved.Key:    marks.Saved,
		staleSaved.Key:   marks.Saved,
		expiredSaved.Key: marks.Saved,
	}
	recs := []ledger.Record{okSaved, absentSaved, heldSaved, staleSaved, expiredSaved}
	md, _, shown := RenderShown(recs, m, day, Counts{}, Options{
		StaleBoardPrefixes: map[string]bool{"gh:stale:": true},
	})

	if got := len(sectionKeys(shown, SectionSaved)); got != 5 {
		t.Fatalf("saved listed %d roles, want all 5: %v", got, sectionKeys(shown, SectionSaved))
	}

	for _, line := range strings.Split(md, "\n") {
		switch {
		case strings.Contains(line, "Verified Saved"):
			if strings.Contains(line, "unverified") {
				t.Errorf("verified saved role should not carry unverified note: %q", line)
			}
		case strings.Contains(line, "Absent Saved"):
			want := "(" + Escape("unverified: absent from last board listing", maxFieldRunes) + ")"
			if !strings.Contains(line, want) {
				t.Errorf("absent saved role missing escaped note %q: %q", want, line)
			}
		case strings.Contains(line, "Held Saved"):
			want := "(" + Escape("unverified: held after board absence", maxFieldRunes) + ")"
			if !strings.Contains(line, want) {
				t.Errorf("held saved role missing escaped note %q: %q", want, line)
			}
		case strings.Contains(line, "Stale Saved"):
			want := "(" + Escape("unverified: stale board", maxFieldRunes) + ")"
			if !strings.Contains(line, want) {
				t.Errorf("stale saved role missing escaped note %q: %q", want, line)
			}
		case strings.Contains(line, "Expired Saved"):
			want := "(" + Escape("unverified: partial ingest expired", maxFieldRunes) + ")"
			if !strings.Contains(line, want) {
				t.Errorf("expired saved role missing escaped note %q: %q", want, line)
			}
		}
	}
}

func TestDigestFilterAdversarial(t *testing.T) {
	t.Run("more than 20 stale boards all filtered", func(t *testing.T) {
		stale := map[string]bool{}
		var recs []ledger.Record
		for i := 0; i < 30; i++ {
			prefix := fmt.Sprintf("gh:stale%02d:", i)
			stale[prefix] = true
			recs = append(recs, rec(prefix+"1", posting.Explained, fmt.Sprintf("Stale %02d", i), fit("strong_fit")))
		}
		recs = append(recs, rec("gh:healthy:1", posting.Explained, "Healthy", fit("strong_fit")))

		_, keys, _ := RenderShown(recs, nil, day, Counts{}, Options{StaleBoardPrefixes: stale})
		if !slices.Equal(keys, []posting.Key{"gh:healthy:1"}) {
			t.Fatalf("keys = %v, want only [gh:healthy:1]", keys)
		}
	})

	t.Run("empty and malformed stale prefixes", func(t *testing.T) {
		r := rec("gh:ok:1", posting.Explained, "OK", fit("strong_fit"))
		stale := map[string]bool{
			"":          true,
			":":         true,
			"   ":       true,
			"gh:ok:":    false, // false entry must not suppress
			"GH:OTHER":  true,  // normalized without trailing colon
		}
		other := rec("gh:other:1", posting.Explained, "Other", fit("strong_fit"))
		_, keys, _ := RenderShown([]ledger.Record{r, other}, nil, day, Counts{}, Options{StaleBoardPrefixes: stale})
		if !slices.Equal(keys, []posting.Key{"gh:ok:1"}) {
			t.Fatalf("keys = %v, want [gh:ok:1]", keys)
		}
	})

	t.Run("clock-skewed timestamps", func(t *testing.T) {
		// Far-future SeenAt (> MaxStampAhead) falls back to FirstSeen (20d old) -> expired.
		farFutureSeen := rec("pg:indeed-scrape:skew1", posting.Explained, "Far Future Seen", fit("strong_fit"))
		farFutureSeen.Posting.ATS = posting.Page
		farFutureSeen.Posting.SeenAt = day.Add(5 * 365 * 24 * time.Hour)
		farFutureSeen.FirstSeen = day.Add(-20 * 24 * time.Hour)

		// Slight future SeenAt (30m ahead) -> fresh, not expired.
		slightFuture := rec("pg:indeed-scrape:skew2", posting.Explained, "Slight Future Seen", fit("strong_fit"))
		slightFuture.Posting.ATS = posting.Page
		slightFuture.Posting.SeenAt = day.Add(30 * time.Minute)
		slightFuture.FirstSeen = day.Add(-20 * 24 * time.Hour)

		// Both SeenAt and FirstSeen far in the future -> treated as not expired, no panic.
		bothFuture := rec("pg:indeed-scrape:skew3", posting.Explained, "Both Future", fit("strong_fit"))
		bothFuture.Posting.ATS = posting.Page
		bothFuture.Posting.SeenAt = day.Add(2 * 365 * 24 * time.Hour)
		bothFuture.FirstSeen = day.Add(2 * 365 * 24 * time.Hour)

		_, keys, _ := RenderShown([]ledger.Record{farFutureSeen, slightFuture, bothFuture}, nil, day, Counts{}, Options{})
		slices.Sort(keys)
		want := []posting.Key{"pg:indeed-scrape:skew2", "pg:indeed-scrape:skew3"}
		if !slices.Equal(keys, want) {
			t.Fatalf("clock-skewed partial ingest keys = %v, want %v", keys, want)
		}

		// Top open with future PostedAt/FirstSeen clamps age to 0 without NaN or panic.
		futureOpen := rec("gh:a:future", posting.Digested, "Future Open", fit("strong_fit"))
		futureOpen.Posting.PostedAt = day.Add(48 * time.Hour)
		futureOpen.FirstSeen = day.Add(48 * time.Hour)
		oldOpen := aged(rec("gh:a:old", posting.Digested, "Old Open", fit("strong_fit")), 30)
		_, _, shown := RenderShown([]ledger.Record{oldOpen, futureOpen}, nil, day, Counts{}, Options{TopOpen: 5})
		if got := sectionKeys(shown, SectionTopOpen); !slices.Equal(got, []string{"gh:a:future", "gh:a:old"}) {
			t.Fatalf("clock-skewed top open = %v, want [gh:a:future gh:a:old]", got)
		}
	})
}
