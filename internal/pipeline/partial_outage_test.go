package pipeline

import (
	"context"
	"fmt"
	"reflect"
	"testing"
	"time"

	"github.com/bharathvbcr/Vani/internal/ledger"
	"github.com/bharathvbcr/Vani/internal/posting"
	"github.com/bharathvbcr/decide"
)

func TestPartialOutageAnnotations(t *testing.T) {
	t.Run("mixed answered and unavailable sets partial_outage without unsure", func(t *testing.T) {
		ans := decide.Answer{Backend: "lappi+d1-ultra", Slots: map[string]decide.SlotReading{
			"role_fit": {Reading: decide.Unavailable, Detail: "502"},
			"remote":   {Reading: decide.NotAsked, Detail: "budget"},
			"level":    {Reading: decide.Answered, Value: "senior"},
		}}
		r, l, k := runnerWith(t, ans, nil)
		r.SkipScoring, r.SkipExplain = true, true
		if err := r.Advance(ctx, k); err != nil {
			t.Fatal(err)
		}
		got := rec(t, l, k)
		if got.Annotations[ledger.AnnTriagePartialOutage] != "remote,role_fit" {
			t.Fatalf("partial_outage = %q, want %q", got.Annotations[ledger.AnnTriagePartialOutage], "remote,role_fit")
		}
		if got.Annotations[ledger.AnnTriageUnsure] != "" {
			t.Fatalf("unexpected triage.unsure = %q", got.Annotations[ledger.AnnTriageUnsure])
		}
	})

	t.Run("semantic unsure beside unavailable sets both unsure and partial_outage", func(t *testing.T) {
		for _, rd := range []decide.Reading{decide.Failed, decide.Abstained, decide.Refused} {
			t.Run(string(rd), func(t *testing.T) {
				ans := decide.Answer{Backend: "lappi+d1-ultra", Slots: map[string]decide.SlotReading{
					"remote":   {Reading: rd},
					"role_fit": {Reading: decide.Unavailable},
				}}
				r, l, k := runnerWith(t, ans, nil)
				r.SkipScoring, r.SkipExplain = true, true
				if err := r.Advance(ctx, k); err != nil {
					t.Fatal(err)
				}
				got := rec(t, l, k)
				if got.Annotations[ledger.AnnTriageUnsure] == "" {
					t.Fatalf("want triage.unsure for %s ruled slot, got %v", rd, got.Annotations)
				}
				if got.Annotations[ledger.AnnTriagePartialOutage] != "role_fit" {
					t.Fatalf("partial_outage = %q, want role_fit", got.Annotations[ledger.AnnTriagePartialOutage])
				}
			})
		}
	})

	t.Run("confident drop with unavailable unruled slot does not set partial_outage", func(t *testing.T) {
		ans := decide.Answer{Backend: "d1-ultra", Slots: map[string]decide.SlotReading{
			"remote":   jev("onsite", 0.99),
			"role_fit": {Reading: decide.Unavailable},
		}}
		r, l, k := runnerWith(t, ans, nil)
		r.SkipScoring, r.SkipExplain = true, true
		if err := r.Advance(ctx, k); err != nil {
			t.Fatal(err)
		}
		got := rec(t, l, k)
		if got.Status != posting.Dropped {
			t.Fatalf("status = %s, want dropped", got.Status)
		}
		if got.Annotations[ledger.AnnTriagePartialOutage] != "" {
			t.Fatalf("dropped posting should not carry partial_outage: %v", got.Annotations)
		}
	})

	t.Run("partial outage is not cached or inherited by ReadCache", func(t *testing.T) {
		l := openLedger(t)
		p1 := ghPost(t, "c1", "identical job description")
		p2 := ghPost(t, "c2", "identical job description")
		for _, p := range []posting.Posting{p1, p2} {
			if err := l.Append(ctx, ledger.Event{V: ledger.SchemaVersion, At: t0, Key: p.Key, Status: posting.Live, Posting: &p}); err != nil {
				t.Fatal(err)
			}
		}
		ft := &fakeTriager{ans: decide.Answer{Backend: "lappi+d1-ultra", Slots: map[string]decide.SlotReading{
			"remote":   {Reading: decide.Answered, Value: "remote"},
			"role_fit": {Reading: decide.Unavailable},
		}}}
		r := &Runner{
			Ledger: l, Triager: ft, Policy: policy,
			SkipScoring: true, SkipExplain: true,
			Funnel: Funnel{Cache: NewReadCache(), ModelID: "m1"},
			Now:    func() time.Time { return t0.Add(time.Minute) },
		}
		if err := r.Advance(ctx, p1.Key); err != nil {
			t.Fatal(err)
		}
		if err := r.Advance(ctx, p2.Key); err != nil {
			t.Fatal(err)
		}
		if ft.calls != 2 {
			t.Fatalf("triager calls = %d, want 2 (partial outage must not be cached)", ft.calls)
		}
	})
}

func TestAdvancePartialOutageBreaker(t *testing.T) {
	t.Run("stops at MaxConsecutivePartialOutage and reports count", func(t *testing.T) {
		total := MaxConsecutivePartialOutage + 10
		recs := make([]ledger.Record, total)
		for i := range recs {
			k := posting.Key(fmt.Sprintf("gh:a:%d", i))
			recs[i] = ledger.Record{Key: k, Status: posting.Live}
		}
		var warnings []string
		rep, err := Advance(context.Background(), AdvancePlan{
			Limit:   total,
			Workers: 1,
			PartialOutage: func(posting.Key) bool {
				return true
			},
			Warn: func(format string, args ...any) {
				warnings = append(warnings, fmt.Sprintf(format, args...))
			},
		}, AdvanceDeps{
			Records: recs,
			Advance: func(context.Context, posting.Key) error { return nil },
		})
		if err != nil {
			t.Fatalf("err = %v, want nil (bounded partial outage allows digest)", err)
		}
		if rep.Stopped != StopPartialOutageStreak {
			t.Fatalf("Stopped = %q, want %q", rep.Stopped, StopPartialOutageStreak)
		}
		if rep.PartialOutage != MaxConsecutivePartialOutage {
			t.Fatalf("PartialOutage = %d, want %d", rep.PartialOutage, MaxConsecutivePartialOutage)
		}
		if rep.Attempted != MaxConsecutivePartialOutage {
			t.Fatalf("Attempted = %d, want %d", rep.Attempted, MaxConsecutivePartialOutage)
		}
		if rep.Deferred != total-MaxConsecutivePartialOutage {
			t.Fatalf("Deferred = %d, want %d", rep.Deferred, total-MaxConsecutivePartialOutage)
		}
		if len(warnings) == 0 {
			t.Fatal("expected a warning when partial-outage breaker tripped")
		}
	})

	t.Run("clean read resets partial outage streak", func(t *testing.T) {
		total := MaxConsecutivePartialOutage + 5
		recs := make([]ledger.Record, total)
		for i := range recs {
			k := posting.Key(fmt.Sprintf("gh:b:%d", i))
			recs[i] = ledger.Record{Key: k, Status: posting.Live}
		}
		cleanKey := recs[MaxConsecutivePartialOutage-1].Key
		rep, err := Advance(context.Background(), AdvancePlan{
			Limit:   total,
			Workers: 1,
			PartialOutage: func(k posting.Key) bool {
				return k != cleanKey
			},
		}, AdvanceDeps{
			Records: recs,
			Advance: func(context.Context, posting.Key) error { return nil },
		})
		if err != nil {
			t.Fatalf("err = %v", err)
		}
		if rep.Stopped != "" {
			t.Fatalf("Stopped = %q, want empty (streak was reset)", rep.Stopped)
		}
		if rep.Attempted != total || rep.PartialOutage != total-1 {
			t.Fatalf("Attempted=%d PartialOutage=%d, want %d/%d", rep.Attempted, rep.PartialOutage, total, total-1)
		}
	})

	t.Run("end-to-end with Runner and Ledger stops on partial outage streak", func(t *testing.T) {
		l := openLedger(t)
		total := MaxConsecutivePartialOutage + 5
		for i := range total {
			p := ghPost(t, fmt.Sprintf("e2e-%d", i), fmt.Sprintf("jd %d", i))
			if err := l.Append(ctx, ledger.Event{V: ledger.SchemaVersion, At: t0, Key: p.Key, Status: posting.Live, Posting: &p}); err != nil {
				t.Fatal(err)
			}
		}
		r := &Runner{
			Ledger: l, Policy: policy,
			SkipScoring: true, SkipExplain: true,
			Triager: &fakeTriager{ans: decide.Answer{Backend: "lappi+d1-ultra", Slots: map[string]decide.SlotReading{
				"remote":   {Reading: decide.Unavailable},
				"level":    {Reading: decide.Answered, Value: "senior"},
				"role_fit": {Reading: decide.Unavailable},
			}}},
			Now: func() time.Time { return t0.Add(time.Minute) },
		}
		rep, err := Advance(ctx, AdvancePlan{Limit: total, Workers: 1}, AdvanceDeps{
			Records: l.All(),
			Advance: r.Advance,
			Runner:  r,
		})
		if err != nil {
			t.Fatalf("err = %v", err)
		}
		if rep.Stopped != StopPartialOutageStreak || rep.PartialOutage != MaxConsecutivePartialOutage {
			t.Fatalf("rep = %+v, want Stopped=%q PartialOutage=%d", rep, StopPartialOutageStreak, MaxConsecutivePartialOutage)
		}
	})
}

func TestPartialOutageAndRetriagePartial(t *testing.T) {
	t.Run("predicate", func(t *testing.T) {
		cases := []struct {
			name string
			ann  map[string]string
			want bool
		}{
			{"explicit annotation", map[string]string{ledger.AnnTriagePartialOutage: "role_fit"}, true},
			{"legacy unavailable reading", map[string]string{"triage.remote.reading": "unavailable", "triage.level.reading": "answered"}, true},
			{"legacy not_asked reading", map[string]string{"triage.remote.reading": "not_asked", "triage.level.reading": "answered"}, true},
			{"clean answered", map[string]string{"triage.remote.reading": "answered"}, false},
			{"semantic failed only", map[string]string{"triage.remote.reading": "failed", ledger.AnnTriageUnsure: "failed"}, false},
			{"shadow unavailable ignored", map[string]string{"triage.remote.reading": "answered", "triage.remote.shadow_reading": "unavailable"}, false},
			{"blank partial_outage ignored", map[string]string{ledger.AnnTriagePartialOutage: "  "}, false},
		}
		for _, c := range cases {
			if got := PartialOutage(ledger.Record{Annotations: c.ann}); got != c.want {
				t.Errorf("%s: PartialOutage = %v, want %v", c.name, got, c.want)
			}
		}
	})

	t.Run("retriage dry-run, live reopen, and includeDigested", func(t *testing.T) {
		l := openLedger(t)
		add := func(id string, st posting.Status, ann map[string]string) posting.Key {
			p := ghPost(t, id, "jd "+id)
			if err := l.Append(ctx, ledger.Event{V: ledger.SchemaVersion, At: t0, Key: p.Key, Status: st, Posting: &p, Annotations: ann}); err != nil {
				t.Fatal(err)
			}
			return p.Key
		}
		kAnnotated := add("1", posting.Explained, map[string]string{
			ledger.AnnTriagePartialOutage: "role_fit",
			"triage.level.reading":        "answered",
			"triage.role_fit.reading":     "unavailable",
			ledger.AnnRank:                "75",
			ledger.AnnExplanation:         "good fit",
			ledger.AnnLCA:                 "H-1B history",
		})
		kLegacy := add("2", posting.Scored, map[string]string{
			"triage.remote.reading": "not_asked",
			"triage.level.reading":  "answered",
		})
		kDigested := add("3", posting.Digested, map[string]string{
			ledger.AnnTriagePartialOutage: "remote",
			"triage.remote.reading":       "unavailable",
			"triage.level.reading":        "answered",
		})
		kClean := add("4", posting.Explained, map[string]string{
			"triage.remote.reading": "answered",
		})
		kDropped := add("5", posting.Dropped, map[string]string{
			"triage.remote.reading":   "answered",
			"triage.role_fit.reading": "unavailable",
		})

		wantUndigested := []posting.Key{kAnnotated, kLegacy}
		got, err := RetriagePartial(ctx, l, t0.Add(time.Hour), false, true)
		if err != nil || !reflect.DeepEqual(got, wantUndigested) {
			t.Fatalf("dry run = %v, %v; want %v", got, err, wantUndigested)
		}
		if rec(t, l, kAnnotated).Status != posting.Explained {
			t.Fatal("dry run modified ledger")
		}

		got, err = RetriagePartial(ctx, l, t0.Add(time.Hour), false, false)
		if err != nil || !reflect.DeepEqual(got, wantUndigested) {
			t.Fatalf("reopen = %v, %v; want %v", got, err, wantUndigested)
		}
		r1 := rec(t, l, kAnnotated)
		if r1.Status != posting.Live {
			t.Fatalf("kAnnotated status = %s, want live", r1.Status)
		}
		if r1.Annotations[ledger.AnnTriagePartialOutage] != "" || r1.Annotations[ledger.AnnRank] != "" || r1.Annotations[ledger.AnnExplanation] != "" {
			t.Fatalf("annotations not cleared: %v", r1.Annotations)
		}
		if r1.Annotations[ledger.AnnLCA] != "H-1B history" {
			t.Fatalf("LCA badge lost: %v", r1.Annotations)
		}
		if rec(t, l, kDigested).Status != posting.Digested {
			t.Fatal("digested record reopened without includeDigested")
		}
		if rec(t, l, kClean).Status != posting.Explained || rec(t, l, kDropped).Status != posting.Dropped {
			t.Fatal("clean or dropped record was modified")
		}

		// With includeDigested=true, the digested partial-outage record is reopened.
		got, err = RetriagePartial(ctx, l, t0.Add(2*time.Hour), true, false)
		if err != nil || !reflect.DeepEqual(got, []posting.Key{kDigested}) {
			t.Fatalf("includeDigested reopen = %v, %v; want [%s]", got, err, kDigested)
		}
		if rec(t, l, kDigested).Status != posting.Live || rec(t, l, kDigested).Annotations[ledger.AnnTriagePartialOutage] != "" {
			t.Fatalf("digested record not properly reopened: %+v", rec(t, l, kDigested))
		}
	})
}

// A slot no backend in the chain is configured to read (Lappi's no_route or
// task_not_trained, slot_filtered, not_served, or the router's no_backend) is
// settled, not an outage: a Lappi-only or slot-filtered setup must not mark
// every posting partial and trip the partial-outage breaker. A transient
// NotAsked (budget, auth, empty) or Unavailable still counts.
func TestPartialOutageSlotsIgnoresStructuralNotAsked(t *testing.T) {
	ans := func(cat decide.SlotReading) decide.Answer {
		return decide.Answer{Slots: map[string]decide.SlotReading{
			"role_fit": {Reading: decide.Answered, Value: "strong_fit"},
			"category": cat,
		}}
	}
	for _, reason := range []decide.NotAskedReason{
		decide.ReasonNoRoute,
		decide.ReasonTaskNotTrained,
		decide.ReasonNoBackend,
		decide.ReasonSlotFiltered,
		decide.ReasonNotServed,
	} {
		sr := decide.SlotReading{
			Reading:        decide.NotAsked,
			NotAskedReason: reason,
			Detail:         string(reason) + ";backend=lappi",
		}
		if got := partialOutageSlots(ans(sr)); got != nil {
			t.Errorf("NotAsked %q: partial slots = %v, want none", reason, got)
		}
	}
	for _, sr := range []decide.SlotReading{
		{Reading: decide.Unavailable, NotAskedReason: decide.ReasonNoRoute, Detail: "no_route"},
		{Reading: decide.NotAsked, NotAskedReason: decide.ReasonBudget, Detail: "budget;backend=d1-ultra"},
		{Reading: decide.NotAsked, NotAskedReason: decide.ReasonAuth, Detail: "backend=d1-ultra"},
		{Reading: decide.NotAsked, Detail: "no_route"},
		{Reading: decide.NotAsked},
	} {
		if got := partialOutageSlots(ans(sr)); len(got) != 1 || got[0] != "category" {
			t.Errorf("%+v: partial slots = %v, want [category]", sr, got)
		}
	}
	// Only structural NotAsked slots besides answered ones: nothing partial, and
	// not every slot an outage either.
	only := decide.Answer{Slots: map[string]decide.SlotReading{
		"category": {Reading: decide.NotAsked, NotAskedReason: decide.ReasonNoRoute, Detail: "no_route;backend=lappi"},
	}}
	if got := partialOutageSlots(only); got != nil {
		t.Errorf("lone structural slot: %v, want none", got)
	}
}

type routedBackend struct {
	name string
	fn   func(context.Context, decide.Question) (decide.Answer, error)
}

func (b *routedBackend) Name() string       { return b.name }
func (b *routedBackend) Serves(string) bool { return true }
func (b *routedBackend) Decide(ctx context.Context, q decide.Question) (decide.Answer, error) {
	return b.fn(ctx, q)
}

type routerTriager struct {
	router *decide.Router
	calls  int
}

func (rt *routerTriager) Triage(ctx context.Context, _ posting.Posting) (decide.Answer, error) {
	rt.calls++
	q := decide.Question{
		Task:   "career.jd_triage",
		Prompt: "triage",
		Slots: []decide.Slot{
			{Name: "remote", Options: []string{"remote", "onsite"}},
			{Name: "level", Options: []string{"senior", "junior"}},
			{Name: "category", Options: []string{"swe", "other"}},
		},
	}
	return rt.router.Decide(ctx, q)
}

func TestRoutedStructuralSkipAdvanceReadCacheRetriageAndKeepReading(t *testing.T) {
	t.Run("routed Lappi-only and slot-filtered runs advance past partial-outage streak", func(t *testing.T) {
		for _, tc := range []struct {
			name   string
			reason decide.NotAskedReason
		}{
			{"lappi no_route", decide.ReasonNoRoute},
			{"slot_filtered", decide.ReasonSlotFiltered},
		} {
			t.Run(tc.name, func(t *testing.T) {
				l := openLedger(t)
				total := MaxConsecutivePartialOutage + 5
				for i := range total {
					p := ghPost(t, fmt.Sprintf("post-%d", i), fmt.Sprintf("unique jd %d", i))
					if err := l.Append(ctx, ledger.Event{V: ledger.SchemaVersion, At: t0, Key: p.Key, Status: posting.Live, Posting: &p}); err != nil {
						t.Fatal(err)
					}
				}
				backend := &routedBackend{name: "lappi", fn: func(_ context.Context, q decide.Question) (decide.Answer, error) {
					return decide.Answer{Backend: "lappi", Slots: map[string]decide.SlotReading{
						"remote":   {Reading: decide.Answered, Value: "remote", Lappi: &decide.LappiCalib{Score: 0.9}},
						"level":    {Reading: decide.Answered, Value: "senior", Lappi: &decide.LappiCalib{Score: 0.9}},
						"category": {Reading: decide.NotAsked, NotAskedReason: tc.reason, Detail: string(tc.reason)},
					}}, nil
				}}
				r := &Runner{
					Ledger:      l,
					Triager:     &routerTriager{router: decide.NewRouter(backend)},
					Policy:      policy,
					SkipScoring: true,
					SkipExplain: true,
					Now:         func() time.Time { return t0.Add(time.Minute) },
				}
				rep, err := Advance(ctx, AdvancePlan{Limit: total, Workers: 1}, AdvanceDeps{
					Records: l.All(),
					Advance: r.Advance,
					Runner:  r,
				})
				if err != nil {
					t.Fatalf("Advance err = %v", err)
				}
				if rep.Stopped != "" || rep.PartialOutage != 0 || rep.Attempted != total {
					t.Fatalf("rep = %+v, want Stopped=\"\" PartialOutage=0 Attempted=%d", rep, total)
				}
				for _, rRec := range l.All() {
					if rRec.Annotations[ledger.AnnTriagePartialOutage] != "" {
						t.Fatalf("%s unexpectedly marked partial_outage: %v", rRec.Key, rRec.Annotations)
					}
					if got := rRec.Annotations[ledger.AnnTriagePrefix+"category"+ledger.AnnTriageSuffixReason]; got != string(tc.reason) {
						t.Fatalf("%s category.reason = %q, want %q", rRec.Key, got, tc.reason)
					}
					if PartialOutage(rRec) {
						t.Fatalf("%s reported PartialOutage == true", rRec.Key)
					}
				}
			})
		}
	})

	t.Run("ReadCache seeds from ledger and serves hits across fresh instances", func(t *testing.T) {
		l := openLedger(t)
		p1 := ghPost(t, "cache-1", "identical jd for cache")
		p2 := ghPost(t, "cache-2", "identical jd for cache")
		p1.Title, p2.Title = "Senior Engineer", "Senior Engineer"
		for _, p := range []posting.Posting{p1, p2} {
			if err := l.Append(ctx, ledger.Event{V: ledger.SchemaVersion, At: t0, Key: p.Key, Status: posting.Live, Posting: &p}); err != nil {
				t.Fatal(err)
			}
		}
		backend := &routedBackend{name: "lappi", fn: func(_ context.Context, _ decide.Question) (decide.Answer, error) {
			return decide.Answer{Backend: "lappi", Slots: map[string]decide.SlotReading{
				"remote":   {Reading: decide.Answered, Value: "remote", Lappi: &decide.LappiCalib{Score: 0.9}},
				"level":    {Reading: decide.Answered, Value: "senior", Lappi: &decide.LappiCalib{Score: 0.9}},
				"category": {Reading: decide.NotAsked, NotAskedReason: decide.ReasonNoRoute, Detail: "no_route"},
			}}, nil
		}}
		rt := &routerTriager{router: decide.NewRouter(backend)}
		r1 := &Runner{
			Ledger: l, Triager: rt, Policy: policy,
			SkipScoring: true, SkipExplain: true,
			Funnel: Funnel{Cache: NewReadCache(), ModelID: "lappi-v1"},
			Now:    func() time.Time { return t0.Add(time.Minute) },
		}
		if err := r1.Advance(ctx, p1.Key); err != nil {
			t.Fatal(err)
		}
		if rt.calls != 1 {
			t.Fatalf("first advance calls = %d, want 1", rt.calls)
		}

		// Fresh ReadCache instance seeds p1 from the ledger and serves p2 without calling Triager.
		r2 := &Runner{
			Ledger: l, Triager: rt, Policy: policy,
			SkipScoring: true, SkipExplain: true,
			Funnel: Funnel{Cache: NewReadCache(), ModelID: "lappi-v1"},
			Now:    func() time.Time { return t0.Add(2 * time.Minute) },
		}
		if err := r2.Advance(ctx, p2.Key); err != nil {
			t.Fatal(err)
		}
		if rt.calls != 1 {
			t.Fatalf("second advance calls = %d, want 1 (fresh ReadCache must hit seeded structural skip)", rt.calls)
		}
		got2 := rec(t, l, p2.Key)
		if got2.Annotations[AnnTriageInheritedFrom] != string(p1.Key) {
			t.Fatalf("inherited_from = %q, want %q", got2.Annotations[AnnTriageInheritedFrom], p1.Key)
		}
		if got2.Annotations[ledger.AnnTriagePartialOutage] != "" {
			t.Fatalf("inherited record stamped partial_outage: %v", got2.Annotations)
		}
		if got2.Annotations[ledger.AnnTriagePrefix+"category"+ledger.AnnTriageSuffixReason] != string(decide.ReasonNoRoute) {
			t.Fatalf("inherited category.reason = %q, want %q", got2.Annotations[ledger.AnnTriagePrefix+"category"+ledger.AnnTriageSuffixReason], decide.ReasonNoRoute)
		}
	})

	t.Run("RetriagePartial ignores structural skips and reopens unavailable, transient, and legacy not_asked", func(t *testing.T) {
		l := openLedger(t)
		add := func(id string, ann map[string]string) posting.Key {
			p := ghPost(t, id, "jd "+id)
			if err := l.Append(ctx, ledger.Event{V: ledger.SchemaVersion, At: t0, Key: p.Key, Status: posting.Explained, Posting: &p, Annotations: ann}); err != nil {
				t.Fatal(err)
			}
			return p.Key
		}
		kStructural := add("struct", map[string]string{
			"triage.remote.reading":   "answered",
			"triage.category.reading": "not_asked",
			"triage.category.reason":  string(decide.ReasonNoRoute),
		})
		kFiltered := add("filtered", map[string]string{
			"triage.remote.reading":   "answered",
			"triage.category.reading": "not_asked",
			"triage.category.reason":  string(decide.ReasonSlotFiltered),
		})
		kUnavail := add("unavail", map[string]string{
			"triage.remote.reading":   "answered",
			"triage.category.reading": "unavailable",
			"triage.category.reason":  string(decide.ReasonNoRoute),
		})
		kBudget := add("budget", map[string]string{
			"triage.remote.reading":   "answered",
			"triage.category.reading": "not_asked",
			"triage.category.reason":  string(decide.ReasonBudget),
		})
		kAuth := add("auth", map[string]string{
			"triage.remote.reading":   "answered",
			"triage.category.reading": "not_asked",
			"triage.category.reason":  string(decide.ReasonAuth),
		})
		kLegacy := add("legacy", map[string]string{
			"triage.remote.reading":   "answered",
			"triage.category.reading": "not_asked",
		})

		got, err := RetriagePartial(ctx, l, t0.Add(time.Hour), false, false)
		if err != nil {
			t.Fatal(err)
		}
		want := []posting.Key{kAuth, kBudget, kLegacy, kUnavail}
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("RetriagePartial = %v, want %v", got, want)
		}
		if rec(t, l, kStructural).Status != posting.Explained || rec(t, l, kFiltered).Status != posting.Explained {
			t.Fatalf("structural skip records were reopened: %s, %s", rec(t, l, kStructural).Status, rec(t, l, kFiltered).Status)
		}
	})

	t.Run("keepReadingEvent preserves structural skip without stamping partial_outage", func(t *testing.T) {
		l := openLedger(t)
		p := ghPost(t, "drop-reopen", "jd text")
		r := ledger.Record{
			Key:     p.Key,
			Status:  posting.Dropped,
			Posting: p,
			Annotations: map[string]string{
				"triage.backend":          "lappi",
				"triage.remote":           "remote",
				"triage.remote.reading":   "answered",
				"triage.remote.backend":   "lappi",
				"triage.category.reading": "not_asked",
				"triage.category.backend": "lappi",
				"triage.category.reason":  string(decide.ReasonNoRoute),
			},
		}
		ev := keepReadingEvent(l, r, policy, t0.Add(time.Hour))
		if ev.Status != posting.Triaged {
			t.Fatalf("status = %s, want triaged", ev.Status)
		}
		if ev.Annotations[ledger.AnnTriagePartialOutage] != "" {
			t.Fatalf("keepReadingEvent stamped partial_outage: %v", ev.Annotations)
		}
	})
}
