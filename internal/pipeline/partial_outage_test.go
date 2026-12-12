package pipeline

import (
	"context"
	"errors"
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
			// A slot name with a dot is still a slot: its outage counts, as before
			// structural skip reasons were read.
			{"dotted slot unavailable", map[string]string{"triage.team.remote.reading": "unavailable"}, true},
			{"dotted slot structural not_asked", map[string]string{"triage.team.remote.reading": "not_asked", "triage.team.remote.reason": "not_served"}, false},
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

// A slot no backend in the chain is configured to read (Lappi's no_route,
// task_not_trained or not_served, slotFilter's slot_filtered, or the router's
// no_backend or not_served) is settled, not an outage: a Lappi-only or
// slot-filtered setup must not mark every posting partial and trip the
// partial-outage breaker. A transient NotAsked (budget, auth, empty) or
// Unavailable still counts.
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
		{Reading: decide.NotAsked, NotAskedReason: decide.ReasonAuth, Detail: "auth;backend=d1-ultra"},
		{Reading: decide.NotAsked, Detail: "no_route"},
		{Reading: decide.NotAsked},
	} {
		if got := partialOutageSlots(ans(sr)); len(got) != 1 || got[0] != "category" {
			t.Errorf("%+v: partial slots = %v, want [category]", sr, got)
		}
	}
	// Only structural NotAsked slots: nothing partial, and not an outage either.
	only := decide.Answer{Slots: map[string]decide.SlotReading{
		"category": {Reading: decide.NotAsked, NotAskedReason: decide.ReasonNoRoute, Detail: "no_route;backend=lappi"},
	}}
	if got := partialOutageSlots(only); got != nil {
		t.Errorf("lone structural slot: %v, want none", got)
	}
	if !noReading(only) {
		t.Errorf("noReading(lone structural slot) = false, want true: no backend read the posting")
	}
}

type fakeDecideBackend struct {
	name   string
	serves bool
	fn     func(ctx context.Context, q decide.Question) (decide.Answer, error)
	calls  int
}

func (b *fakeDecideBackend) Name() string       { return b.name }
func (b *fakeDecideBackend) Serves(string) bool { return b.serves }
func (b *fakeDecideBackend) Decide(ctx context.Context, q decide.Question) (decide.Answer, error) {
	b.calls++
	return b.fn(ctx, q)
}

type routerTriager struct {
	router *decide.Router
	calls  int
}

func (rt *routerTriager) Triage(ctx context.Context, p posting.Posting) (decide.Answer, error) {
	rt.calls++
	q := decide.Question{
		Task:   "career.jd_triage",
		Prompt: p.Description,
		Slots: []decide.Slot{
			{Name: "role_fit", Options: []string{"strong_fit", "weak_fit"}},
			{Name: "remote", Options: []string{"remote", "onsite"}},
			{Name: "category", Options: []string{"swe", "ml"}},
			{Name: "level", Options: []string{"senior", "staff"}},
		},
	}
	return rt.router.Decide(ctx, q)
}

func newLappiOnlyBackend() *fakeDecideBackend {
	return &fakeDecideBackend{
		name:   "lappi",
		serves: true,
		fn: func(_ context.Context, q decide.Question) (decide.Answer, error) {
			return decide.Answer{
				Backend: "lappi",
				Slots: map[string]decide.SlotReading{
					"role_fit": {Reading: decide.Answered, Value: "strong_fit", Lappi: &decide.LappiCalib{Score: 0.9}},
					"remote":   {Reading: decide.Answered, Value: "remote", Lappi: &decide.LappiCalib{Score: 0.9}},
					"category": {Reading: decide.NotAsked, NotAskedReason: decide.ReasonNoRoute, Detail: string(decide.ReasonNoRoute)},
					"level":    {Reading: decide.NotAsked, NotAskedReason: decide.ReasonTaskNotTrained, Detail: string(decide.ReasonTaskNotTrained)},
				},
			}, nil
		},
	}
}

func TestRoutedStructuralSkipAdvanceReadCacheRetriageAndKeepReading(t *testing.T) {
	t.Run("router tags detail and Advance finishes past MaxConsecutivePartialOutage", func(t *testing.T) {
		lappi := newLappiOnlyBackend()
		rt := &routerTriager{router: decide.NewRouter(lappi)}

		ans, err := rt.Triage(ctx, ghPost(t, "probe", "backend engineer"))
		if err != nil {
			t.Fatal(err)
		}
		if got := ans.Slots["category"].Detail; got != "no_route;backend=lappi" {
			t.Fatalf("category.Detail = %q, want %q", got, "no_route;backend=lappi")
		}
		if got := ans.Slots["level"].Detail; got != "task_not_trained;backend=lappi" {
			t.Fatalf("level.Detail = %q, want %q", got, "task_not_trained;backend=lappi")
		}
		if got := partialOutageSlots(ans); got != nil {
			t.Fatalf("partialOutageSlots = %v, want nil", got)
		}

		// Verify triageAnnotations persists structural skip reasons and never writes
		// transient details into triage.<slot>.reason.
		ann := triageAnnotations(ans)
		if ann["triage.category.reason"] != "no_route" || ann["triage.level.reason"] != "task_not_trained" {
			t.Fatalf("missing structural reasons in annotations: %v", ann)
		}
		if _, ok := ann["triage.role_fit.reason"]; ok {
			t.Fatalf("answered slot should not carry .reason: %v", ann)
		}
		transientAnn := triageAnnotations(decide.Answer{
			Backend: "jev",
			Slots: map[string]decide.SlotReading{
				"remote":   {Reading: decide.NotAsked, NotAskedReason: decide.ReasonBudget, Detail: "budget;backend=jev"},
				"category": {Reading: decide.NotAsked, NotAskedReason: decide.ReasonAuth, Detail: "auth;backend=d1-ultra"},
				"role_fit": {Reading: decide.Unavailable, NotAskedReason: decide.ReasonNoRoute, Detail: "no_route;backend=lappi"},
			},
		})
		for _, slot := range []string{"remote", "category", "role_fit"} {
			if v := transientAnn[ledger.AnnTriagePrefix+slot+ledger.AnnTriageSuffixReason]; v != "" {
				t.Fatalf("non-structural slot %s wrote reason %q", slot, v)
			}
		}

		// End-to-end Advance batch > MaxConsecutivePartialOutage (20).
		l := openLedger(t)
		total := MaxConsecutivePartialOutage + 5
		for i := range total {
			p := ghPost(t, fmt.Sprintf("lappi-%d", i), fmt.Sprintf("unique backend jd %d", i))
			if err := l.Append(ctx, ledger.Event{V: ledger.SchemaVersion, At: t0, Key: p.Key, Status: posting.Live, Posting: &p}); err != nil {
				t.Fatal(err)
			}
		}
		r := &Runner{
			Ledger: l, Policy: policy,
			SkipScoring: true, SkipExplain: true,
			Triager: rt,
			Now:     func() time.Time { return t0.Add(time.Minute) },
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
				t.Fatalf("%s unexpectedly marked partial_outage=%q", rRec.Key, rRec.Annotations[ledger.AnnTriagePartialOutage])
			}
			if rRec.Annotations["triage.category.reason"] != "no_route" || rRec.Annotations["triage.level.reason"] != "task_not_trained" {
				t.Fatalf("%s missing persisted skip reasons: %v", rRec.Key, rRec.Annotations)
			}
			if PartialOutage(rRec) {
				t.Fatalf("%s reported PartialOutage == true", rRec.Key)
			}
		}
	})

	t.Run("ReadCache stores in memory and seeds from ledger across runs", func(t *testing.T) {
		l := openLedger(t)
		p1 := ghPost(t, "c1", "identical routed lappi jd")
		p2 := ghPost(t, "c2", "identical routed lappi jd")
		p3 := ghPost(t, "c3", "identical routed lappi jd")
		p1.Title, p2.Title, p3.Title = "Backend Engineer", "Backend Engineer", "Backend Engineer"
		for _, p := range []posting.Posting{p1, p2, p3} {
			if err := l.Append(ctx, ledger.Event{V: ledger.SchemaVersion, At: t0, Key: p.Key, Status: posting.Live, Posting: &p}); err != nil {
				t.Fatal(err)
			}
		}
		lappi := newLappiOnlyBackend()
		rt := &routerTriager{router: decide.NewRouter(lappi)}
		r1 := &Runner{
			Ledger: l, Triager: rt, Policy: policy,
			SkipScoring: true, SkipExplain: true,
			Funnel: Funnel{Cache: NewReadCache(), ModelID: "lappi-only-v1"},
			Now:    func() time.Time { return t0.Add(time.Minute) },
		}
		if err := r1.Advance(ctx, p1.Key); err != nil {
			t.Fatal(err)
		}
		if err := r1.Advance(ctx, p2.Key); err != nil {
			t.Fatal(err)
		}
		if rt.calls != 1 || lappi.calls != 1 {
			t.Fatalf("in-memory cache miss: rt.calls=%d lappi.calls=%d, want 1", rt.calls, lappi.calls)
		}
		if got := rec(t, l, p2.Key); got.Annotations[ledger.AnnTriagePartialOutage] != "" ||
			got.Annotations["triage.category.reason"] != "no_route" ||
			got.Annotations["triage.level.reason"] != "task_not_trained" {
			t.Fatalf("p2 annotations = %v", got.Annotations)
		}

		// Fresh ReadCache simulates a new run seeding from the ledger.
		r2 := &Runner{
			Ledger: l, Triager: rt, Policy: policy,
			SkipScoring: true, SkipExplain: true,
			Funnel: Funnel{Cache: NewReadCache(), ModelID: "lappi-only-v1"},
			Now:    func() time.Time { return t0.Add(2 * time.Minute) },
		}
		if err := r2.Advance(ctx, p3.Key); err != nil {
			t.Fatal(err)
		}
		if rt.calls != 1 || lappi.calls != 1 {
			t.Fatalf("seeded cache miss: rt.calls=%d lappi.calls=%d, want 1", rt.calls, lappi.calls)
		}
		if got := rec(t, l, p3.Key); got.Annotations[ledger.AnnTriagePartialOutage] != "" ||
			got.Annotations[AnnTriageInheritedFrom] != string(p1.Key) ||
			got.Annotations["triage.category.reason"] != "no_route" ||
			got.Annotations["triage.level.reason"] != "task_not_trained" {
			t.Fatalf("p3 annotations = %v", got.Annotations)
		}
	})

	t.Run("PartialOutage and RetriagePartial skip structural reasons but reopen outages, dotted slots, and legacy records", func(t *testing.T) {
		for _, tc := range []struct {
			name string
			ann  map[string]string
			want bool
		}{
			{"structural no_route", map[string]string{"triage.role_fit.reading": "answered", "triage.category.reading": "not_asked", "triage.category.reason": "no_route"}, false},
			{"structural task_not_trained", map[string]string{"triage.role_fit.reading": "answered", "triage.level.reading": "not_asked", "triage.level.reason": "task_not_trained"}, false},
			{"structural slot_filtered", map[string]string{"triage.role_fit.reading": "answered", "triage.category.reading": "not_asked", "triage.category.reason": "slot_filtered"}, false},
			{"structural not_served", map[string]string{"triage.role_fit.reading": "answered", "triage.category.reading": "not_asked", "triage.category.reason": "not_served"}, false},
			{"structural no_backend", map[string]string{"triage.role_fit.reading": "answered", "triage.category.reading": "not_asked", "triage.category.reason": "no_backend"}, false},
			{"transient budget reason", map[string]string{"triage.role_fit.reading": "answered", "triage.category.reading": "not_asked", "triage.category.reason": "budget"}, true},
			{"transient auth reason", map[string]string{"triage.role_fit.reading": "answered", "triage.category.reading": "not_asked", "triage.category.reason": "auth"}, true},
			{"unavailable ignores reason", map[string]string{"triage.role_fit.reading": "answered", "triage.category.reading": "unavailable", "triage.category.reason": "no_route"}, true},
			{"explicit partial_outage overrides reason", map[string]string{ledger.AnnTriagePartialOutage: "category", "triage.category.reading": "not_asked", "triage.category.reason": "no_route"}, true},
			{"legacy not_asked without reason", map[string]string{"triage.role_fit.reading": "answered", "triage.category.reading": "not_asked"}, true},
			{"dotted slot outage is detected", map[string]string{"triage.role_fit.reading": "answered", "triage.job.category.reading": "unavailable"}, true},
			{"dotted slot structural skip is ignored", map[string]string{"triage.role_fit.reading": "answered", "triage.job.category.reading": "not_asked", "triage.job.category.reason": "no_route"}, false},
			{"shadow unavailable is ignored", map[string]string{"triage.role_fit.reading": "answered", "triage.role_fit.shadow_reading": "unavailable"}, false},
		} {
			if got := PartialOutage(ledger.Record{Annotations: tc.ann}); got != tc.want {
				t.Errorf("%s: PartialOutage = %v, want %v", tc.name, got, tc.want)
			}
		}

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
		p := ghPost(t, "drop-reopen", "onsite engineering role")
		r := ledger.Record{
			Key:     p.Key,
			Status:  posting.Dropped,
			Posting: p,
			Annotations: map[string]string{
				"triage.backend":            "lappi",
				"triage.remote":             "onsite",
				"triage.remote.reading":     "answered",
				"triage.remote.backend":     "lappi",
				"triage.remote.lappi_score": "0.95",
				"triage.category.reading":   "not_asked",
				"triage.category.backend":   "lappi",
				"triage.category.reason":    string(decide.ReasonNoRoute),
				"triage.level.reading":      "not_asked",
				"triage.level.backend":      "lappi",
				"triage.level.reason":       string(decide.ReasonTaskNotTrained),
			},
		}
		ev := keepReadingEvent(l, r, DropPolicy{}, t0.Add(time.Hour))
		if ev.Status != posting.Triaged {
			t.Fatalf("status = %s, want triaged", ev.Status)
		}
		if ev.Annotations[ledger.AnnTriagePartialOutage] != "" {
			t.Fatalf("keepReadingEvent stamped partial_outage = %q", ev.Annotations[ledger.AnnTriagePartialOutage])
		}
	})

	t.Run("all-structural NotAsked is no reading: the posting stays Live and is asked again", func(t *testing.T) {
		// All slots structurally skipped (a chain that serves nothing): no backend
		// read the posting, so noReading is true, Advance returns
		// ErrTriageUnavailable and writes nothing, and nothing is cached for
		// another posting to inherit. Recording it would settle a posting no
		// backend read (status Explained under an empty DropPolicy).
		allStructural := decide.Answer{
			Backend: "lappi",
			Slots: map[string]decide.SlotReading{
				"remote":   {Reading: decide.NotAsked, NotAskedReason: decide.ReasonNotServed, Detail: "not_served;backend=lappi"},
				"category": {Reading: decide.NotAsked, NotAskedReason: decide.ReasonNoRoute, Detail: "no_route;backend=lappi"},
			},
		}
		if !noReading(allStructural) {
			t.Fatal("noReading(allStructural) = false, want true")
		}
		// Mixed structural skip + transient outage with no real reading: still an outage.
		mixedOutage := decide.Answer{
			Backend: "lappi",
			Slots: map[string]decide.SlotReading{
				"remote":   {Reading: decide.Unavailable, Detail: "transport;backend=jev"},
				"category": {Reading: decide.NotAsked, NotAskedReason: decide.ReasonNoRoute, Detail: "no_route;backend=lappi"},
			},
		}
		if !noReading(mixedOutage) {
			t.Fatal("noReading(mixedOutage) = false, want true")
		}

		l := openLedger(t)
		p1 := ghPost(t, "all-struct-1", "identical all-structural jd")
		p2 := ghPost(t, "all-struct-2", "identical all-structural jd")
		p1.Title, p2.Title = "Engineer", "Engineer"
		for _, p := range []posting.Posting{p1, p2} {
			if err := l.Append(ctx, ledger.Event{V: ledger.SchemaVersion, At: t0, Key: p.Key, Status: posting.Live, Posting: &p}); err != nil {
				t.Fatal(err)
			}
		}
		unserved := &fakeDecideBackend{name: "lappi", serves: false}
		rt := &routerTriager{router: decide.NewRouter(unserved)}
		r1 := &Runner{
			Ledger: l, Triager: rt, Policy: DropPolicy{},
			SkipScoring: true, SkipExplain: true,
			Funnel: Funnel{Cache: NewReadCache(), ModelID: "unserved-v1"},
			Now:    func() time.Time { return t0.Add(time.Minute) },
		}
		before := rec(t, l, p1.Key)
		if err := r1.Advance(ctx, p1.Key); !errors.Is(err, ErrTriageUnavailable) {
			t.Fatalf("Advance(all-structural) err = %v, want ErrTriageUnavailable", err)
		}
		if got := rec(t, l, p1.Key); got.Status != posting.Live || !reflect.DeepEqual(got.Annotations, before.Annotations) {
			t.Fatalf("all-structural answer was recorded: status %s, annotations %v", got.Status, got.Annotations)
		}
		// A fresh run asks again: nothing was cached to inherit.
		r2 := &Runner{
			Ledger: l, Triager: rt, Policy: DropPolicy{},
			SkipScoring: true, SkipExplain: true,
			Funnel: Funnel{Cache: NewReadCache(), ModelID: "unserved-v1"},
			Now:    func() time.Time { return t0.Add(2 * time.Minute) },
		}
		if err := r2.Advance(ctx, p2.Key); !errors.Is(err, ErrTriageUnavailable) {
			t.Fatalf("Advance(p2) err = %v, want ErrTriageUnavailable", err)
		}
		if rt.calls != 2 {
			t.Fatalf("rt.calls = %d, want 2 (an unread posting is never inherited)", rt.calls)
		}
		// Unread still returns true for mixed structural + transient outage records.
		mixedRec := ledger.Record{Annotations: map[string]string{
			"triage.remote.reading":   "unavailable",
			"triage.category.reading": "not_asked",
			"triage.category.reason":  string(decide.ReasonNoRoute),
		}}
		if !Unread(mixedRec) {
			t.Fatal("Unread(mixed structural + unavailable) = false, want true")
		}
	})

	t.Run("retriage from structural skip to transient NotAsked clears stale reason", func(t *testing.T) {
		l := openLedger(t)
		p := ghPost(t, "stale-reason", "backend engineer role")
		if err := l.Append(ctx, ledger.Event{
			V: ledger.SchemaVersion, At: t0, Key: p.Key, Status: posting.Live, Posting: &p,
			Annotations: map[string]string{
				"triage.remote.reading":   "answered",
				"triage.category.reading": "not_asked",
				"triage.category.reason":  string(decide.ReasonNoRoute),
			},
		}); err != nil {
			t.Fatal(err)
		}
		budgetBackend := &fakeDecideBackend{
			name: "jev", serves: true,
			fn: func(_ context.Context, _ decide.Question) (decide.Answer, error) {
				return decide.Answer{
					Backend: "jev",
					Slots: map[string]decide.SlotReading{
						"role_fit": {Reading: decide.Answered, Value: "strong_fit", Jev: &decide.JevCalib{Probability: 0.9}},
						"remote":   {Reading: decide.Answered, Value: "remote", Jev: &decide.JevCalib{Probability: 0.9}},
						"category": {Reading: decide.NotAsked, NotAskedReason: decide.ReasonBudget, Detail: string(decide.ReasonBudget)},
						"level":    {Reading: decide.Answered, Value: "senior", Jev: &decide.JevCalib{Probability: 0.9}},
					},
				}, nil
			},
		}
		r := &Runner{
			Ledger: l, Triager: &routerTriager{router: decide.NewRouter(budgetBackend)},
			Policy: policy, SkipScoring: true, SkipExplain: true,
			Now: func() time.Time { return t0.Add(time.Minute) },
		}
		if err := r.Advance(ctx, p.Key); err != nil {
			t.Fatal(err)
		}
		got := rec(t, l, p.Key)
		if got.Annotations["triage.category.reason"] != "" {
			t.Fatalf("stale triage.category.reason = %q, want cleared", got.Annotations["triage.category.reason"])
		}
		if !PartialOutage(got) {
			t.Fatalf("PartialOutage = false, want true after transient budget NotAsked")
		}
	})
}
