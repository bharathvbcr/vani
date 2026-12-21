package pipeline

import (
	"context"
	"math"
	"strings"
	"testing"
	"time"

	"github.com/bharathvbcr/Vani/internal/ledger"
	"github.com/bharathvbcr/Vani/internal/posting"
	"github.com/bharathvbcr/decide"
)

func TestAdvancePausesStalePostingsBeforeTriageAndNotes(t *testing.T) {
	now := time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)
	oldAt := now.Add(-60 * 24 * time.Hour)
	freshAt := now.Add(-5 * 24 * time.Hour)

	l := openLedger(t)
	staleLive := dupPost(t, "stale-live", "Austin, TX", longDesc)
	staleLive.PostedAt = oldAt
	freshLive := dupPost(t, "fresh-live", "Austin, TX", longDesc+" fresh")
	freshLive.PostedAt = freshAt
	staleScored := dupPost(t, "stale-scored", "Austin, TX", longDesc+" scored")
	staleScored.PostedAt = oldAt

	if _, err := Reconcile(ctx, l, board, []posting.Posting{staleLive, staleScored}, oldAt); err != nil {
		t.Fatal(err)
	}
	if _, err := Reconcile(ctx, l, board, []posting.Posting{staleLive, staleScored, freshLive}, freshAt); err != nil {
		t.Fatal(err)
	}
	// Move staleScored to Scored so we verify stale Scored rows are paused before notes.
	if err := l.Append(ctx, ledger.Event{
		V:      1,
		At:     oldAt.Add(time.Minute),
		Key:    staleScored.Key,
		Status: posting.Scored,
		Reason: "scored",
		Annotations: map[string]string{
			ledger.AnnRank:     "80",
			ledger.AnnCoverage: "80",
		},
	}); err != nil {
		t.Fatal(err)
	}

	tr := &seqTriager{answers: []decide.Answer{okAns("remote", 0.99)}}
	ex := &countExplainer{}
	r := newRunner(l, tr, Funnel{Notes: &NotesGate{MinRelevance: 10, Relevance: fromRank}})
	r.Explainer = ex

	vis := VisibilityOptions{Now: now}
	rep, err := Advance(context.Background(), AdvancePlan{
		Limit:      10,
		Workers:    1,
		Visibility: &vis,
		MaxAge:     DefaultMaxAge,
	}, AdvanceDeps{
		Records: l.All(),
		Advance: r.Advance,
		Runner:  r,
	})
	if err != nil {
		t.Fatalf("Advance error: %v", err)
	}
	if rep.Eligible != 1 || rep.Attempted != 1 {
		t.Fatalf("eligible/attempted = %d/%d, want 1/1 (rep=%+v)", rep.Eligible, rep.Attempted, rep)
	}
	if rep.Paused != 2 || rep.PausedLive != 1 || rep.PausedScored != 1 {
		t.Fatalf("paused = %d (live %d, scored %d), want 2 (live 1, scored 1)", rep.Paused, rep.PausedLive, rep.PausedScored)
	}
	if tr.calls != 1 {
		t.Fatalf("Triager.Triage calls = %d, want 1 (only fresh posting)", tr.calls)
	}
	if ex.calls != 1 {
		t.Fatalf("Explainer.Explain calls = %d, want 1 (only fresh posting)", ex.calls)
	}
	// Stale postings must remain open in the ledger (Rule 7: paused, not dropped).
	if got := rec(t, l, staleLive.Key); got.Status != posting.Live {
		t.Fatalf("staleLive status = %s, want Live", got.Status)
	}
	if got := rec(t, l, staleScored.Key); got.Status != posting.Scored {
		t.Fatalf("staleScored status = %s, want Scored", got.Status)
	}
	if got := rec(t, l, freshLive.Key); got.Status != posting.Explained {
		t.Fatalf("freshLive status = %s, want Explained", got.Status)
	}
}

func TestReadCacheReusesAcrossCitiesAndSeparatesWorkMode(t *testing.T) {
	t.Run("multi-city unspecified reuses in-run and cross-run", func(t *testing.T) {
		l := openLedger(t)
		a := dupPost(t, "city-austin", "Austin, TX", longDesc)
		b := dupPost(t, "city-sf", "San Francisco, CA", longDesc)
		c := dupPost(t, "city-nyc", "New York, NY", longDesc)
		reconcileFunnel(t, l, a, b, c)

		tr := &seqTriager{answers: []decide.Answer{okAns("remote", 0.99)}}
		r1 := newRunner(l, tr, Funnel{Cache: NewReadCache(), ModelID: "m1"})
		for _, k := range []posting.Key{a.Key, b.Key} {
			if err := r1.Advance(ctx, k); err != nil {
				t.Fatal(err)
			}
		}
		if tr.calls != 1 {
			t.Fatalf("in-run multi-city calls = %d, want 1", tr.calls)
		}
		if got := rec(t, l, b.Key).Annotations[AnnTriageInheritedFrom]; got != string(a.Key) {
			t.Fatalf("sf inherited_from = %q, want %q", got, a.Key)
		}

		// Cross-run seeded cache must also reuse across cities.
		r2 := newRunner(l, tr, Funnel{Cache: NewReadCache(), ModelID: "m1"})
		if err := r2.Advance(ctx, c.Key); err != nil {
			t.Fatal(err)
		}
		if tr.calls != 1 {
			t.Fatalf("cross-run multi-city calls = %d, want 1", tr.calls)
		}
		if got := rec(t, l, c.Key).Annotations[AnnTriageInheritedFrom]; got != string(a.Key) {
			t.Fatalf("nyc inherited_from = %q, want %q", got, a.Key)
		}
	})

	t.Run("distinct work-mode headers do not share cache", func(t *testing.T) {
		l := openLedger(t)
		rem1 := dupPost(t, "rem-1", "Remote", longDesc)
		rem2 := dupPost(t, "rem-2", "Remote - US", longDesc)
		ons1 := dupPost(t, "ons-1", "Onsite", longDesc)
		ons2 := dupPost(t, "ons-2", "On-site - Seattle, WA", longDesc)
		hyb1 := dupPost(t, "hyb-1", "Hybrid - Austin, TX", longDesc)
		hyb2 := dupPost(t, "hyb-2", "Hybrid: Boston, MA", longDesc)
		reconcileFunnel(t, l, rem1, rem2, ons1, ons2, hyb1, hyb2)

		tr := &seqTriager{answers: []decide.Answer{
			okAns("remote", 0.99),
			okAns("remote", 0.99),
			okAns("remote", 0.99),
		}}
		r := newRunner(l, tr, Funnel{Cache: NewReadCache(), ModelID: "m1"})
		for _, k := range []posting.Key{rem1.Key, rem2.Key, ons1.Key, ons2.Key, hyb1.Key, hyb2.Key} {
			if err := r.Advance(ctx, k); err != nil {
				t.Fatal(err)
			}
		}
		if tr.calls != 3 {
			t.Fatalf("triage calls across remote/onsite/hybrid pairs = %d, want 3", tr.calls)
		}
		if got := rec(t, l, rem2.Key).Annotations[AnnTriageInheritedFrom]; got != string(rem1.Key) {
			t.Fatalf("rem2 inherited_from = %q, want %q", got, rem1.Key)
		}
		if got := rec(t, l, ons2.Key).Annotations[AnnTriageInheritedFrom]; got != string(ons1.Key) {
			t.Fatalf("ons2 inherited_from = %q, want %q", got, ons1.Key)
		}
		if got := rec(t, l, hyb2.Key).Annotations[AnnTriageInheritedFrom]; got != string(hyb1.Key) {
			t.Fatalf("hyb2 inherited_from = %q, want %q", got, hyb1.Key)
		}
	})
}

func TestWorkModeSignalBuckets(t *testing.T) {
	cases := []struct {
		loc  string
		want string
	}{
		{"", readModeUnspecified},
		{"Austin, TX", readModeUnspecified},
		{"San Francisco, CA", readModeUnspecified},
		{"Remote", readModeRemote},
		{"Remote - US", readModeRemote},
		{"Work From Home (US)", readModeRemote},
		{"WFH / Distributed", readModeRemote},
		{"Hybrid - New York, NY", readModeHybrid},
		{"Remote / On-site", readModeHybrid},
		{"In-office or Remote", readModeHybrid},
		{"Onsite", readModeOnsite},
		{"On-site - Seattle, WA", readModeOnsite},
		{"In-office (Boston, MA)", readModeOnsite},
		{"In-person, Chicago, IL", readModeOnsite},
		{"Office-based, London", readModeOnsite},
		{"Non-remote - Austin, TX", readModeOnsite},
		{"Not remote", readModeOnsite},
		{"Not in office", readModeUnspecified},
		{strings.Repeat("a ", 600) + "remote", readModeUnspecified}, // beyond MaxInputRunes bound
	}
	for _, tc := range cases {
		if got := workModeSignal(tc.loc); got != tc.want {
			t.Errorf("workModeSignal(%q) = %q, want %q", tc.loc, got, tc.want)
		}
	}
}

func TestAdvanceBypassVisibilityExemptsStalePostings(t *testing.T) {
	now := time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)
	oldAt := now.Add(-90 * 24 * time.Hour)
	recs := []ledger.Record{
		{
			Key: "gh:acme:old", Status: posting.Live, FirstSeen: oldAt, LastEvent: oldAt,
			Posting: posting.Posting{Key: "gh:acme:old", Company: "Acme", PostedAt: oldAt},
		},
	}
	var advanced []posting.Key
	vis := VisibilityOptions{Now: now}
	rep, err := Advance(context.Background(), AdvancePlan{
		Limit:            10,
		Workers:          1,
		Visibility:       &vis,
		MaxAge:           DefaultMaxAge,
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
	if len(advanced) != 1 || rep.Eligible != 1 || rep.Paused != 0 || rep.PausedStale != 0 {
		t.Fatalf("BypassVisibility did not exempt stale record: advanced=%v rep=%+v", advanced, rep)
	}
}

func TestNotesGateRelevanceCheckStates(t *testing.T) {
	cases := []struct {
		name      string
		fn        func(ledger.Record) (float64, RelevanceKind)
		status    posting.Status
		calls     int
		wantDefer string
		wantSkip  bool
		wantNoSig int
		wantUnk   int
	}{
		{
			name:      "no signals skips terminally",
			fn:        func(ledger.Record) (float64, RelevanceKind) { return 0, RelevanceNoSignals },
			status:    posting.Explained,
			calls:     0,
			wantDefer: "",
			wantSkip:  true,
			wantNoSig: 1,
		},
		{
			name:      "unavailable defers",
			fn:        func(ledger.Record) (float64, RelevanceKind) { return 0, RelevanceUnavailable },
			status:    posting.Scored,
			calls:     0,
			wantDefer: DeferUnknownRelevance,
			wantUnk:   1,
		},
		{
			name:      "NaN defers as unavailable",
			fn:        func(ledger.Record) (float64, RelevanceKind) { return math.NaN(), RelevanceKnown },
			status:    posting.Scored,
			calls:     0,
			wantDefer: DeferUnknownRelevance,
			wantUnk:   1,
		},
		{
			name:      "Inf defers as unavailable",
			fn:        func(ledger.Record) (float64, RelevanceKind) { return math.Inf(1), RelevanceKnown },
			status:    posting.Scored,
			calls:     0,
			wantDefer: DeferUnknownRelevance,
			wantUnk:   1,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			g := &NotesGate{MinRelevance: 40, RelevanceCheck: tc.fn}
			r, ex, l, k := scoredRunner(t, 0, g)
			if err := r.Advance(ctx, k); err != nil {
				t.Fatal(err)
			}
			got := rec(t, l, k)
			if got.Status != tc.status || ex.calls != tc.calls || got.Annotations[AnnNotesDeferred] != tc.wantDefer {
				t.Fatalf("status=%s calls=%d defer=%q ann=%v", got.Status, ex.calls, got.Annotations[AnnNotesDeferred], got.Annotations)
			}
			if tc.wantSkip && got.Annotations[AnnNotesSkipped] != SkipNoRelevanceSignals {
				t.Fatalf("AnnNotesSkipped=%q, want %q", got.Annotations[AnnNotesSkipped], SkipNoRelevanceSignals)
			}
			c := g.Counts()
			if c.NoSignals != tc.wantNoSig || c.UnknownRelevance != tc.wantUnk {
				t.Fatalf("counts=%+v, want NoSignals=%d UnknownRelevance=%d", c, tc.wantNoSig, tc.wantUnk)
			}
		})
	}
}
