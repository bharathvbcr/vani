package pipeline

import (
	"context"
	"testing"
	"time"

	"github.com/bharathvbcr/Vani/internal/ledger"
	"github.com/bharathvbcr/Vani/internal/posting"
	"github.com/bharathvbcr/Vani/internal/sources"
)

func TestBoardPrefix(t *testing.T) {
	cases := []struct {
		key  posting.Key
		want string
	}{
		{"gh:acme:123", "gh:acme:"},
		{"sr:servicenow:7440000123", "sr:servicenow:"},
		{"hm:himalayas:acme-co:staff-eng", "hm:himalayas:"},
		{"wd:kla:search:req-42", "wd:kla:search:"},
		{"oc:oracle:cx_1:999", "oc:oracle:cx_1:"},
		{"pg:www-indeed-com-scrape:abc123", "pg:www-indeed-com-scrape:"},
		{"x:deadbeef1234", ""},
		{"", ""},
		{"invalid", ""},
	}
	for _, tc := range cases {
		if got := BoardPrefix(tc.key); got != tc.want {
			t.Errorf("BoardPrefix(%q) = %q, want %q", tc.key, got, tc.want)
		}
	}
}

func TestSurfaceVisibilityReasons(t *testing.T) {
	now := time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)
	watched := WatchedPrefixSet([]sources.Board{
		{ATS: posting.Page, Token: "chroma-careers"},
		{ATS: posting.SmartRecruiters, Token: "ServiceNow"},
	})
	opts := VisibilityOptions{
		Now: now,
		StaleBoards: map[string]bool{
			"sr:servicenow:": true,
			"hm:himalayas:":  true,
			"wd:kla:search:": true,
		},
		WatchedBoards:       watched,
		PartialFreshnessTTL: 14 * 24 * time.Hour,
	}

	cases := []struct {
		name string
		rec  ledger.Record
		want VisibilityReason
	}{
		{
			name: "active ats posting",
			rec:  ledger.Record{Key: "gh:acme:1", Status: posting.Live, FirstSeen: now.Add(-48 * time.Hour), LastEvent: now.Add(-48 * time.Hour)},
			want: VisibleOK,
		},
		{
			name: "ordinary absence",
			rec:  ledger.Record{Key: "gh:acme:2", Status: posting.Live, MissedRuns: 1},
			want: VisibilityAbsent,
		},
		{
			name: "mass hold",
			rec: ledger.Record{
				Key: "gh:acme:3", Status: posting.Live, MissedRuns: 2,
				Annotations: map[string]string{MassMissedSinceKey: now.Add(-24 * time.Hour).Format(time.RFC3339)},
			},
			want: VisibilityHeld,
		},
		{
			name: "unreadable hold",
			rec: ledger.Record{
				Key: "hm:himalayas:co:role", Status: posting.Explained, MissedRuns: 3,
				Annotations: map[string]string{
					MassMissedSinceKey: now.Add(-72 * time.Hour).Format(time.RFC3339),
					MassShortKey:       massUnreadableValue,
				},
			},
			want: VisibilityHeld,
		},
		{
			name: "stale smartrecruiters board",
			rec:  ledger.Record{Key: "sr:servicenow:100", Status: posting.Live},
			want: VisibilityBoardStale,
		},
		{
			name: "stale himalayas 4-part key",
			rec:  ledger.Record{Key: "hm:himalayas:acme:eng", Status: posting.Digested},
			want: VisibilityBoardStale,
		},
		{
			name: "stale workday 4-part key",
			rec:  ledger.Record{Key: "wd:kla:search:req9", Status: posting.Scored},
			want: VisibilityBoardStale,
		},
		{
			name: "fresh partial ingest page record",
			rec:  ledger.Record{Key: "pg:www-indeed-com-scrape:abc", Status: posting.Live, FirstSeen: now.Add(-5 * 24 * time.Hour), LastEvent: now.Add(-5 * 24 * time.Hour)},
			want: VisibleOK,
		},
		{
			name: "expired partial ingest page record",
			rec:  ledger.Record{Key: "pg:www-indeed-com-scrape:old", Status: posting.Live, FirstSeen: now.Add(-20 * 24 * time.Hour), LastEvent: now.Add(-15 * 24 * time.Hour)},
			want: VisibilityPartialStale,
		},
		{
			name: "stale partial ingest with recent internal LastEvent",
			rec: ledger.Record{
				Key: "pg:www-indeed-com-scrape:deferred", Status: posting.Live,
				FirstSeen: now.Add(-31 * 24 * time.Hour), LastSeenAt: now.Add(-31 * 24 * time.Hour), LastEvent: now,
			},
			want: VisibilityPartialStale,
		},
		{
			name: "fresh partial ingest LastSeenAt",
			rec: ledger.Record{
				Key: "pg:www-indeed-com-scrape:resighted", Status: posting.Live,
				FirstSeen: now.Add(-31 * 24 * time.Hour), LastSeenAt: now.Add(-2 * 24 * time.Hour), LastEvent: now.Add(-2 * 24 * time.Hour),
			},
			want: VisibleOK,
		},
		{
			name: "watched page board exempt from partial TTL",
			rec:  ledger.Record{Key: "pg:chroma-careers:old", Status: posting.Digested, FirstSeen: now.Add(-45 * 24 * time.Hour), LastEvent: now.Add(-45 * 24 * time.Hour)},
			want: VisibleOK,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := SurfaceVisibility(tc.rec, opts)
			if got != tc.want {
				t.Fatalf("SurfaceVisibility = %q, want %q", got, tc.want)
			}
			if IsActiveForSurface(tc.rec, opts) != (tc.want == VisibleOK) {
				t.Fatalf("IsActiveForSurface inconsistent with SurfaceVisibility(%q)", got)
			}
		})
	}
}

func TestSurfaceVisibilityAdversarial(t *testing.T) {
	now := time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)

	// Empty stale-board map.
	r := ledger.Record{Key: "gh:acme:1", Status: posting.Live}
	if !IsActiveForSurface(r, VisibilityOptions{Now: now, StaleBoards: map[string]bool{}}) {
		t.Fatal("empty stale-board map must not pause active record")
	}

	// Zero timestamps (fail-safe: not expired).
	pgZero := ledger.Record{Key: "pg:ext:zero", Status: posting.Live}
	if !IsActiveForSurface(pgZero, VisibilityOptions{Now: now}) {
		t.Fatal("zero timestamps must fail safe as active")
	}

	// Zero Now (fail-safe: not expired).
	pgOld := ledger.Record{Key: "pg:ext:old", Status: posting.Live, LastEvent: now.Add(-60 * 24 * time.Hour)}
	if !IsActiveForSurface(pgOld, VisibilityOptions{}) {
		t.Fatal("zero Now must fail safe as active")
	}

	// Future timestamp (clock skew: not expired).
	pgFuture := ledger.Record{Key: "pg:ext:future", Status: posting.Live, LastEvent: now.Add(48 * time.Hour)}
	if !IsActiveForSurface(pgFuture, VisibilityOptions{Now: now}) {
		t.Fatal("future timestamp (clock skew) must fail safe as active")
	}

	// Future LastSeenAt (clock skew: not expired even with old LastEvent).
	pgFutureSeen := ledger.Record{
		Key: "pg:ext:future-seen", Status: posting.Live,
		FirstSeen: now.Add(-30 * 24 * time.Hour), LastEvent: now.Add(-30 * 24 * time.Hour), LastSeenAt: now.Add(48 * time.Hour),
	}
	if !IsActiveForSurface(pgFutureSeen, VisibilityOptions{Now: now}) {
		t.Fatal("future LastSeenAt (clock skew) must fail safe as active")
	}

	// Pre-FirstSeen LastSeenAt (clock setback: fails safe as active).
	pgPreFirstSeen := ledger.Record{
		Key: "pg:ext:pre-first-seen", Status: posting.Live,
		FirstSeen: now.Add(-5 * 24 * time.Hour), LastEvent: now.Add(-5 * 24 * time.Hour), LastSeenAt: now.Add(-20 * 24 * time.Hour),
	}
	if !IsActiveForSurface(pgPreFirstSeen, VisibilityOptions{Now: now}) {
		t.Fatal("pre-FirstSeen LastSeenAt must fail safe as active")
	}

	// Negative TTL disables partial-ingest expiration.
	if !IsActiveForSurface(pgOld, VisibilityOptions{Now: now, PartialFreshnessTTL: -time.Second}) {
		t.Fatal("negative PartialFreshnessTTL should disable partial expiration")
	}
}

func TestAdvanceSkipsUnverifiedAndCountsPaused(t *testing.T) {
	now := time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)
	recs := []ledger.Record{
		{Key: "gh:ok:1", Status: posting.Live, FirstSeen: now, LastEvent: now},
		{Key: "gh:ok:2", Status: posting.Scored, FirstSeen: now, LastEvent: now},
		{Key: "gh:absent:1", Status: posting.Live, MissedRuns: 1},
		{Key: "sr:servicenow:held", Status: posting.Live, MissedRuns: 3, Annotations: map[string]string{MassMissedSinceKey: now.Add(-48 * time.Hour).Format(time.RFC3339)}},
		{Key: "hm:himalayas:co:unread", Status: posting.Scored, MissedRuns: 4, Annotations: map[string]string{MassMissedSinceKey: now.Add(-96 * time.Hour).Format(time.RFC3339), MassShortKey: massUnreadableValue}},
		{Key: "wd:kla:search:stale", Status: posting.Live},
		{Key: "pg:indeed-scrape:old", Status: posting.Live, FirstSeen: now.Add(-20 * 24 * time.Hour), LastEvent: now.Add(-20 * 24 * time.Hour)},
	}

	var advanced []posting.Key
	vis := VisibilityOptions{
		Now:                 now,
		StaleBoards:         map[string]bool{"wd:kla:search:": true},
		PartialFreshnessTTL: 14 * 24 * time.Hour,
	}
	rep, err := Advance(context.Background(), AdvancePlan{
		Limit:      2, // tight cap: paused records must not consume slots
		Workers:    1,
		Visibility: &vis,
	}, AdvanceDeps{
		Records: recs,
		Advance: func(_ context.Context, k posting.Key) error {
			advanced = append(advanced, k)
			return nil
		},
	})
	if err != nil {
		t.Fatalf("Advance error: %v", err)
	}
	if len(advanced) != 2 || advanced[0] != "gh:ok:1" || advanced[1] != "gh:ok:2" {
		t.Fatalf("advanced = %v, want [gh:ok:1 gh:ok:2]", advanced)
	}
	if rep.Eligible != 2 || rep.Attempted != 2 || rep.Deferred != 0 {
		t.Fatalf("report eligible/attempted/deferred = %d/%d/%d, want 2/2/0", rep.Eligible, rep.Attempted, rep.Deferred)
	}
	if rep.Paused != 5 || rep.PausedLive != 4 || rep.PausedScored != 1 {
		t.Fatalf("paused = %d (live %d, scored %d), want 5 (live 4, scored 1)", rep.Paused, rep.PausedLive, rep.PausedScored)
	}
	// Verify paused records were not mutated.
	for _, r := range recs[2:] {
		if closed(r.Status) {
			t.Fatalf("paused record %s was closed (%s)", r.Key, r.Status)
		}
	}
}

func TestReconcileRecoveryClearsVisibilityPause(t *testing.T) {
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

	if _, err := Reconcile(ctx, l, b, []posting.Posting{p1, p2}, t0); err != nil {
		t.Fatalf("initial reconcile: %v", err)
	}
	// Empty listing triggers mass absence hold (both stay open, mass-marked).
	if _, err := Reconcile(ctx, l, b, nil, t0.Add(24*time.Hour)); err != nil {
		t.Fatalf("empty reconcile: %v", err)
	}
	r1, _ := l.Get(p1.Key)
	if r1.Status != posting.Live || r1.MissedRuns == 0 || r1.Annotations[MassMissedSinceKey] == "" {
		t.Fatalf("expected open mass-held record, got status=%s missed=%d ann=%v", r1.Status, r1.MissedRuns, r1.Annotations)
	}
	vis := VisibilityOptions{Now: t0.Add(24 * time.Hour)}
	if IsActiveForSurface(r1, vis) {
		t.Fatal("mass-held record must not be active for surface")
	}

	// Clean read lists p1 and p2 again: miss marks clear and Advance immediately picks them up.
	if _, err := Reconcile(ctx, l, b, []posting.Posting{p1, p2}, t0.Add(48*time.Hour)); err != nil {
		t.Fatalf("recovery reconcile: %v", err)
	}
	r1, _ = l.Get(p1.Key)
	if !IsActiveForSurface(r1, VisibilityOptions{Now: t0.Add(48 * time.Hour)}) {
		t.Fatalf("recovered record must be active immediately, got missed=%d ann=%v", r1.MissedRuns, r1.Annotations)
	}
	var got []posting.Key
	rep, err := Advance(ctx, AdvancePlan{
		Limit:      10,
		Workers:    1,
		Visibility: &VisibilityOptions{Now: t0.Add(48 * time.Hour)},
	}, AdvanceDeps{
		Records: l.All(),
		Advance: func(_ context.Context, k posting.Key) error {
			got = append(got, k)
			return nil
		},
	})
	if err != nil {
		t.Fatalf("Advance after recovery: %v", err)
	}
	if rep.Eligible != 2 || rep.Paused != 0 || len(got) != 2 {
		t.Fatalf("after recovery: eligible=%d paused=%d advanced=%v", rep.Eligible, rep.Paused, got)
	}
}

func TestAdvanceSelectEnforcesVisibilityUnlessBypassed(t *testing.T) {
	now := time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)
	recs := []ledger.Record{
		{Key: "gh:ok:1", Status: posting.Scored, FirstSeen: now, LastEvent: now},
		{Key: "gh:absent:1", Status: posting.Scored, MissedRuns: 1},
		{
			Key: "sr:servicenow:held", Status: posting.Live, MissedRuns: 3,
			Annotations: map[string]string{MassMissedSinceKey: now.Add(-48 * time.Hour).Format(time.RFC3339)},
		},
	}
	selectAll := func(ledger.Record) bool { return true }

	t.Run("default_enforces_visibility", func(t *testing.T) {
		var advanced []posting.Key
		rep, err := Advance(context.Background(), AdvancePlan{
			Limit:   10,
			Workers: 1,
			Select:  selectAll,
		}, AdvanceDeps{
			Records: recs,
			Advance: func(_ context.Context, k posting.Key) error {
				advanced = append(advanced, k)
				return nil
			},
		})
		if err != nil {
			t.Fatalf("Advance error: %v", err)
		}
		if len(advanced) != 1 || advanced[0] != "gh:ok:1" {
			t.Fatalf("advanced = %v, want [gh:ok:1]", advanced)
		}
		if rep.Eligible != 1 || rep.Paused != 2 || rep.PausedLive != 1 || rep.PausedScored != 1 {
			t.Fatalf("report = %+v, want eligible=1 paused=2 pausedLive=1 pausedScored=1", rep)
		}
	})

	t.Run("bypass_visibility_opts_out", func(t *testing.T) {
		var advanced []posting.Key
		rep, err := Advance(context.Background(), AdvancePlan{
			Limit:            10,
			Workers:          1,
			Select:           selectAll,
			BypassVisibility: true,
		}, AdvanceDeps{
			Records: recs,
			Advance: func(_ context.Context, k posting.Key) error {
				advanced = append(advanced, k)
				return nil
			},
		})
		if err != nil {
			t.Fatalf("Advance error: %v", err)
		}
		if len(advanced) != 3 {
			t.Fatalf("advanced = %v, want all 3 records", advanced)
		}
		if rep.Eligible != 3 || rep.Paused != 0 || rep.PausedLive != 0 || rep.PausedScored != 0 {
			t.Fatalf("report = %+v, want eligible=3 paused=0", rep)
		}
	})
}

func TestSurfaceVisibilityScrapeSeenAt(t *testing.T) {
	now := time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)
	opts := VisibilityOptions{
		Now:                 now,
		PartialFreshnessTTL: 14 * 24 * time.Hour,
	}

	cases := []struct {
		name string
		rec  ledger.Record
		want VisibilityReason
	}{
		{
			name: "stale scrape_seen_at overrides fresh LastEvent after deferral",
			rec: ledger.Record{
				Key:       "pg:www-linkedin-com-scrape:deferred",
				Status:    posting.Live,
				FirstSeen: now.Add(-31 * 24 * time.Hour),
				LastEvent: now,
				Annotations: map[string]string{
					ScrapeSeenAtKey: stampOf(now.Add(-31 * 24 * time.Hour)),
				},
			},
			want: VisibilityPartialStale,
		},
		{
			name: "fresh scrape_seen_at overrides old LastEvent after restore",
			rec: ledger.Record{
				Key:       "pg:www-linkedin-com-scrape:restored",
				Status:    posting.Live,
				FirstSeen: now.Add(-25 * 24 * time.Hour),
				LastEvent: now.Add(-25 * 24 * time.Hour),
				Annotations: map[string]string{
					ScrapeSeenAtKey: stampOf(now.Add(-5 * 24 * time.Hour)),
				},
			},
			want: VisibleOK,
		},
		{
			name: "malformed scrape_seen_at fails safe instead of falling back to stale LastEvent",
			rec: ledger.Record{
				Key:       "pg:www-linkedin-com-scrape:malformed",
				Status:    posting.Live,
				FirstSeen: now.Add(-31 * 24 * time.Hour),
				LastEvent: now.Add(-31 * 24 * time.Hour),
				Annotations: map[string]string{
					ScrapeSeenAtKey: "not-a-timestamp",
				},
			},
			want: VisibleOK,
		},
		{
			name: "future scrape_seen_at fails safe",
			rec: ledger.Record{
				Key:       "pg:www-linkedin-com-scrape:future",
				Status:    posting.Live,
				FirstSeen: now.Add(-31 * 24 * time.Hour),
				LastEvent: now.Add(-31 * 24 * time.Hour),
				Annotations: map[string]string{
					ScrapeSeenAtKey: stampOf(now.Add(MaxStampAhead + time.Hour)),
				},
			},
			want: VisibleOK,
		},
		{
			name: "pre-FirstSeen scrape_seen_at fails safe",
			rec: ledger.Record{
				Key:       "pg:www-linkedin-com-scrape:prefirstseen",
				Status:    posting.Live,
				FirstSeen: now.Add(-5 * 24 * time.Hour),
				LastEvent: now.Add(-5 * 24 * time.Hour),
				Annotations: map[string]string{
					ScrapeSeenAtKey: stampOf(now.Add(-20 * 24 * time.Hour)),
				},
			},
			want: VisibleOK,
		},
		{
			name: "legacy record without scrape_seen_at falls back to LastEvent",
			rec: ledger.Record{
				Key:       "pg:www-linkedin-com-scrape:legacy-last",
				Status:    posting.Live,
				FirstSeen: now.Add(-31 * 24 * time.Hour),
				LastEvent: now.Add(-20 * 24 * time.Hour),
			},
			want: VisibilityPartialStale,
		},
		{
			name: "legacy record without scrape_seen_at or LastEvent falls back to FirstSeen",
			rec: ledger.Record{
				Key:       "pg:www-linkedin-com-scrape:legacy-first",
				Status:    posting.Live,
				FirstSeen: now.Add(-20 * 24 * time.Hour),
			},
			want: VisibilityPartialStale,
		},
		{
			name: "legacy record with only Posting.SeenAt falls back to Posting.SeenAt",
			rec: ledger.Record{
				Key:     "pg:www-linkedin-com-scrape:legacy-seenat",
				Status:  posting.Live,
				Posting: posting.Posting{SeenAt: now.Add(-20 * 24 * time.Hour)},
			},
			want: VisibilityPartialStale,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := SurfaceVisibility(tc.rec, opts); got != tc.want {
				t.Fatalf("SurfaceVisibility = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestExpireScrapesDeferralStaysPartialStaleInVisibilityAndAdvance(t *testing.T) {
	ctx := context.Background()
	l := openLedger(t)
	rc := NewReconciler(l)

	liBoard, liPost := scrapePosting(t, "www-linkedin-com-scrape", "https://www.linkedin.com/jobs/view/5001", "Staff Engineer")
	ghPost := ghJob(t, "5002", "Fresh ATS Role", "Remote", "https://boards.greenhouse.io/acme/jobs/5002")

	if _, err := rc.ReconcilePartial(ctx, liBoard, []posting.Posting{liPost}, t0); err != nil {
		t.Fatal(err)
	}
	if _, err := rc.Reconcile(ctx, board, []posting.Posting{ghPost}, t0); err != nil {
		t.Fatal(err)
	}

	day31 := t0.Add(31 * 24 * time.Hour)
	rep, err := ExpireScrapes(ctx, l, day31, ScrapeExpiryOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if rep.Deferred != 1 || rep.Expired != 0 {
		t.Fatalf("day 31 ExpireScrapes = %+v, want Deferred=1 Expired=0", rep)
	}

	liRec := rec(t, l, liPost.Key)
	if !liRec.LastEvent.Equal(day31) {
		t.Fatalf("deferred LastEvent = %s, want %s", liRec.LastEvent, day31)
	}
	vis := VisibilityOptions{Now: day31, PartialFreshnessTTL: DefaultPartialFreshnessTTL}
	if got := SurfaceVisibility(liRec, vis); got != VisibilityPartialStale {
		t.Fatalf("SurfaceVisibility after deferral = %q, want %q", got, VisibilityPartialStale)
	}

	var advanced []posting.Key
	advRep, err := Advance(ctx, AdvancePlan{
		Limit:      10,
		Workers:    1,
		Visibility: &vis,
	}, AdvanceDeps{
		Records: l.All(),
		Advance: func(_ context.Context, k posting.Key) error {
			advanced = append(advanced, k)
			return nil
		},
	})
	if err != nil {
		t.Fatalf("Advance: %v", err)
	}
	if len(advanced) != 1 || advanced[0] != ghPost.Key {
		t.Fatalf("advanced = %v, want [%s]", advanced, ghPost.Key)
	}
	if advRep.Paused != 1 || advRep.PausedLive != 1 {
		t.Fatalf("Advance paused = %d (live %d), want 1 (live 1)", advRep.Paused, advRep.PausedLive)
	}
}

func TestSurfaceVisibilityDroppedAbsent(t *testing.T) {
	now := time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)
	opts := VisibilityOptions{
		Now: now,
		DroppedAbsent: map[posting.Key]bool{
			"gh:acme:drop-absent": true,
			"gh:acme:reopened":    true,
		},
	}
	droppedAbsent := ledger.Record{Key: "gh:acme:drop-absent", Status: posting.Dropped}
	if got := SurfaceVisibility(droppedAbsent, opts); got != VisibilityDroppedAbsent {
		t.Fatalf("dropped absent = %q, want %q", got, VisibilityDroppedAbsent)
	}
	if IsActiveForSurface(droppedAbsent, opts) {
		t.Fatal("IsActiveForSurface should be false for absent dropped record")
	}

	droppedPresent := ledger.Record{Key: "gh:acme:drop-present", Status: posting.Dropped}
	if got := SurfaceVisibility(droppedPresent, opts); got != VisibleOK {
		t.Fatalf("dropped present = %q, want VisibleOK", got)
	}

	// Non-dropped record (e.g. reopened before sidecar cleared) is not blocked by DroppedAbsent.
	reopened := ledger.Record{Key: "gh:acme:reopened", Status: posting.Digested}
	if got := SurfaceVisibility(reopened, opts); got != VisibleOK {
		t.Fatalf("reopened record = %q, want VisibleOK", got)
	}
}
