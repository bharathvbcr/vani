package pipeline

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/bharathvbcr/Vani/internal/ledger"
	"github.com/bharathvbcr/Vani/internal/posting"
	"github.com/bharathvbcr/decide"
)

// slotRecordingTriager records the requested slots on each Triage call and
// returns answers from a scripted sequence.
type slotRecordingTriager struct {
	answers   []decide.Answer
	requested [][]string
	calls     int
}

func (s *slotRecordingTriager) Triage(_ context.Context, _ posting.Posting, slots ...string) (decide.Answer, error) {
	s.requested = append(s.requested, append([]string(nil), slots...))
	i := s.calls
	s.calls++
	if i >= len(s.answers) {
		i = len(s.answers) - 1
	}
	return s.answers[i], nil
}

// partialCountingLedger counts Append calls to verify bounded ledger growth.
type partialCountingLedger struct {
	ledger.Ledger
	appends int
}

func (c *partialCountingLedger) Append(ctx context.Context, e ledger.Event) error {
	c.appends++
	return c.Ledger.Append(ctx, e)
}

func TestPartialOutageBackfillsOnlyMissingSlots(t *testing.T) {
	l := openLedger(t)
	p := ghPost(t, "1", "Build ML inference systems. Remote role.")
	p.Title, p.Location = "Senior ML Engineer", "Remote"
	if err := l.Append(ctx, ledger.Event{V: ledger.SchemaVersion, At: t0, Key: p.Key, Status: posting.Live, Posting: &p}); err != nil {
		t.Fatal(err)
	}

	tr := &slotRecordingTriager{
		answers: []decide.Answer{
			{
				Backend: "lappi+d1-ultra",
				Slots: map[string]decide.SlotReading{
					"work_mode": tagged(decide.SlotReading{
						Reading: decide.Answered,
						Value:   "remote",
						Lappi:   &decide.LappiCalib{Score: 0.92},
					}, "lappi"),
					"role_fit":  {Reading: decide.Unavailable, Detail: "error"},
					"seniority": {Reading: decide.NotAsked, Detail: "budget"},
				},
			},
			{
				Backend: "d1-ultra",
				Slots: map[string]decide.SlotReading{
					"role_fit":  jev("strong_fit", 0.96),
					"seniority": jev("senior", 0.91),
				},
			},
		},
	}

	pol := DropPolicy{
		OpenRouter: "d1-ultra",
		Rules: []DropRule{
			{Slot: "work_mode", Values: []string{"onsite"}, MinLappiScore: 0.8},
			{Slot: "seniority", Values: []string{"intern_or_new_grad"}, MinOpenRouterProb: 0.9},
		},
	}
	r := &Runner{
		Ledger:      l,
		Triager:     tr,
		Policy:      pol,
		SkipScoring: true,
		SkipExplain: true,
		Funnel:      Funnel{ModelID: "m1"},
		Now:         func() time.Time { return t0.Add(time.Minute) },
	}

	// Run 1: partial outage stays Live, persists answered slot + bindings, returns ErrTriageUnavailable.
	if err := r.Advance(ctx, p.Key); !errors.Is(err, ErrTriageUnavailable) {
		t.Fatalf("run 1 err = %v, want ErrTriageUnavailable", err)
	}
	got := rec(t, l, p.Key)
	if got.Status != posting.Live {
		t.Fatalf("run 1 status = %s, want live", got.Status)
	}
	if got.Annotations["triage.work_mode"] != "remote" ||
		got.Annotations["triage.work_mode.reading"] != "answered" ||
		got.Annotations["triage.work_mode.backend"] != "lappi" ||
		got.Annotations["triage.work_mode.lappi_score"] != "0.9200" {
		t.Fatalf("saved slot annotations wrong: %v", got.Annotations)
	}
	if got.Annotations[AnnTriageModel] != "m1" ||
		got.Annotations[ledger.AnnTriageDescSHA256] != posting.RawSHA256(p.Description) ||
		got.Annotations[ledger.AnnTriageTitleSHA256] != posting.RawSHA256(p.Title) ||
		got.Annotations[ledger.AnnTriageLocationSHA256] != posting.RawSHA256(p.Location) {
		t.Fatalf("missing model or text bindings on partial save: %v", got.Annotations)
	}
	if len(tr.requested[0]) != 0 {
		t.Fatalf("run 1 requested slots = %v, want all (nil/empty)", tr.requested[0])
	}

	// Run 2: outage clears; only missing slots are requested, merged with saved slot, and posting advances.
	if err := r.Advance(ctx, p.Key); err != nil {
		t.Fatalf("run 2 err = %v", err)
	}
	wantMissing := []string{"role_fit", "seniority"}
	if !reflect.DeepEqual(tr.requested[1], wantMissing) {
		t.Fatalf("run 2 requested slots = %v, want %v", tr.requested[1], wantMissing)
	}
	got = rec(t, l, p.Key)
	if got.Status != posting.Explained {
		t.Fatalf("run 2 status = %s, want explained", got.Status)
	}
	if got.Annotations["triage.work_mode"] != "remote" || got.Annotations["triage.work_mode.backend"] != "lappi" {
		t.Fatalf("saved work_mode lost after merge: %v", got.Annotations)
	}
	if got.Annotations["triage.role_fit"] != "strong_fit" || got.Annotations["triage.role_fit.backend"] != "d1-ultra" {
		t.Fatalf("merged role_fit missing: %v", got.Annotations)
	}
	if got.Annotations["triage.seniority"] != "senior" || got.Annotations["triage.seniority.backend"] != "d1-ultra" {
		t.Fatalf("merged seniority missing: %v", got.Annotations)
	}
}

// Rule 7: a partial outage never drops a posting even if an already-answered
// slot matches a calibrated drop rule; it drops only once all slots resolve.
func TestPartialOutageDropRuleFiresOnlyWhenComplete(t *testing.T) {
	l := openLedger(t)
	p := ghPost(t, "1", "Onsite only role.")
	if err := l.Append(ctx, ledger.Event{V: ledger.SchemaVersion, At: t0, Key: p.Key, Status: posting.Live, Posting: &p}); err != nil {
		t.Fatal(err)
	}
	tr := &slotRecordingTriager{
		answers: []decide.Answer{
			{
				Backend: "lappi",
				Slots: map[string]decide.SlotReading{
					"remote": tagged(decide.SlotReading{
						Reading: decide.Answered,
						Value:   "onsite",
						Lappi:   &decide.LappiCalib{Score: 0.95},
					}, "lappi"),
					"level": {Reading: decide.Unavailable, Detail: "error"},
				},
			},
			{
				Backend: "d1-ultra",
				Slots: map[string]decide.SlotReading{
					"level": jev("senior", 0.95),
				},
			},
		},
	}
	pol := DropPolicy{
		OpenRouter: "d1-ultra",
		Rules:      []DropRule{{Slot: "remote", Values: []string{"onsite"}, MinLappiScore: 0.8}},
	}
	r := &Runner{Ledger: l, Triager: tr, Policy: pol, SkipScoring: true, SkipExplain: true, Now: func() time.Time { return t0 }}

	if err := r.Advance(ctx, p.Key); !errors.Is(err, ErrTriageUnavailable) {
		t.Fatalf("run 1 err = %v, want ErrTriageUnavailable", err)
	}
	if st := rec(t, l, p.Key).Status; st != posting.Live {
		t.Fatalf("partial outage dropped early: status = %s, want live", st)
	}

	if err := r.Advance(ctx, p.Key); err != nil {
		t.Fatalf("run 2 err = %v", err)
	}
	if st := rec(t, l, p.Key).Status; st != posting.Dropped {
		t.Fatalf("run 2 status = %s, want dropped (calibrated saved lappi slot)", st)
	}
}

func TestPartialOutageIdempotentRetriesBoundLedgerGrowth(t *testing.T) {
	base := openLedger(t)
	cl := &partialCountingLedger{Ledger: base}
	p := ghPost(t, "1", "Distributed systems role.")
	if err := cl.Append(ctx, ledger.Event{V: ledger.SchemaVersion, At: t0, Key: p.Key, Status: posting.Live, Posting: &p}); err != nil {
		t.Fatal(err)
	}
	cl.appends = 0

	tr := &slotRecordingTriager{
		answers: []decide.Answer{
			// Run 1: slot a answered; b and c unavailable -> 1 partial-save event.
			{Backend: "llm", Slots: map[string]decide.SlotReading{
				"a": {Reading: decide.Answered, Value: "v1"},
				"b": {Reading: decide.Unavailable},
				"c": {Reading: decide.Unavailable},
			}},
			// Runs 2, 3: b and c still unavailable -> 0 events.
			{Backend: "llm", Slots: map[string]decide.SlotReading{
				"b": {Reading: decide.Unavailable},
				"c": {Reading: decide.Unavailable},
			}},
			{Backend: "llm", Slots: map[string]decide.SlotReading{
				"b": {Reading: decide.Unavailable},
				"c": {Reading: decide.NotAsked},
			}},
			// Run 4: b answered, c still unavailable -> 1 partial-save event.
			{Backend: "llm", Slots: map[string]decide.SlotReading{
				"b": {Reading: decide.Answered, Value: "v2"},
				"c": {Reading: decide.Unavailable},
			}},
			// Run 5: c still unavailable -> 0 events.
			{Backend: "llm", Slots: map[string]decide.SlotReading{
				"c": {Reading: decide.Unavailable},
			}},
			// Run 6: c answered -> advances.
			{Backend: "llm", Slots: map[string]decide.SlotReading{
				"c": {Reading: decide.Answered, Value: "v3"},
			}},
		},
	}
	r := &Runner{Ledger: cl, Triager: tr, SkipScoring: true, SkipExplain: true, Funnel: Funnel{ModelID: "m1"}, Now: func() time.Time { return t0 }}

	for run := 1; run <= 5; run++ {
		if err := r.Advance(ctx, p.Key); !errors.Is(err, ErrTriageUnavailable) {
			t.Fatalf("run %d err = %v, want ErrTriageUnavailable", run, err)
		}
		wantAppends := 1
		if run >= 4 {
			wantAppends = 2
		}
		if cl.appends != wantAppends {
			t.Fatalf("after run %d: appends = %d, want %d", run, cl.appends, wantAppends)
		}
	}
	if !reflect.DeepEqual(tr.requested[4], []string{"c"}) {
		t.Fatalf("run 5 requested = %v, want [c]", tr.requested[4])
	}
	if err := r.Advance(ctx, p.Key); err != nil {
		t.Fatalf("run 6 err = %v", err)
	}
	if got := rec(t, cl, p.Key); got.Status != posting.Explained ||
		got.Annotations["triage.a"] != "v1" || got.Annotations["triage.b"] != "v2" || got.Annotations["triage.c"] != "v3" {
		t.Fatalf("final record = %s %v", got.Status, got.Annotations)
	}
}

func TestPartialOutageInvalidatedByTextOrModelChange(t *testing.T) {
	cases := []struct {
		name   string
		mutate func(p *posting.Posting, r *Runner)
	}{
		{"description changed", func(p *posting.Posting, _ *Runner) { p.Description += " updated" }},
		{"title changed", func(p *posting.Posting, _ *Runner) { p.Title = "Staff ML Engineer" }},
		{"location changed", func(p *posting.Posting, _ *Runner) { p.Location = "New York, NY" }},
		{"model id changed", func(_ *posting.Posting, r *Runner) { r.ModelID = "m2" }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			l := openLedger(t)
			p := ghPost(t, "1", "Initial job description.")
			p.Title, p.Location = "ML Engineer", "Remote"
			if err := l.Append(ctx, ledger.Event{V: ledger.SchemaVersion, At: t0, Key: p.Key, Status: posting.Live, Posting: &p}); err != nil {
				t.Fatal(err)
			}
			tr := &slotRecordingTriager{
				answers: []decide.Answer{
					{Backend: "llm", Slots: map[string]decide.SlotReading{
						"work_mode": {Reading: decide.Answered, Value: "remote"},
						"role_fit":  {Reading: decide.Unavailable},
					}},
					{Backend: "llm", Slots: map[string]decide.SlotReading{
						"work_mode": {Reading: decide.Answered, Value: "hybrid"},
						"role_fit":  {Reading: decide.Answered, Value: "strong_fit"},
					}},
				},
			}
			r := &Runner{Ledger: l, Triager: tr, SkipScoring: true, SkipExplain: true, Funnel: Funnel{ModelID: "m1"}, Now: func() time.Time { return t0 }}

			if err := r.Advance(ctx, p.Key); !errors.Is(err, ErrTriageUnavailable) {
				t.Fatalf("run 1 err = %v", err)
			}
			// Mutate posting text or ModelID before retry.
			tc.mutate(&p, r)
			if err := l.Append(ctx, ledger.Event{V: ledger.SchemaVersion, At: t0.Add(time.Minute), Key: p.Key, Status: posting.Live, Posting: &p}); err != nil {
				t.Fatal(err)
			}
			if err := r.Advance(ctx, p.Key); err != nil {
				t.Fatalf("run 2 err = %v", err)
			}
			// Saved partial must have been discarded: all slots requested fresh.
			if len(tr.requested[1]) != 0 {
				t.Fatalf("run 2 requested %v, want all slots fresh (nil/empty)", tr.requested[1])
			}
			got := rec(t, l, p.Key)
			if got.Annotations["triage.work_mode"] != "hybrid" {
				t.Fatalf("triage.work_mode = %q, want fresh value \"hybrid\"", got.Annotations["triage.work_mode"])
			}
		})
	}
}

func TestPartialOutageShadowIntegrity(t *testing.T) {
	l := openLedger(t)
	p := ghPost(t, "1", "Systems engineering role.")
	if err := l.Append(ctx, ledger.Event{
		V: ledger.SchemaVersion, At: t0, Key: p.Key, Status: posting.Live, Posting: &p,
		// Seed a stale shadow annotation to confirm partial save and merge clear it.
		Annotations: map[string]string{
			"triage.level.shadow":         "junior",
			"triage.level.shadow_reading": "answered",
			"triage.level.disagree":       "true",
		},
	}); err != nil {
		t.Fatal(err)
	}
	tr := &slotRecordingTriager{
		answers: []decide.Answer{
			{
				Backend: "d1-ultra",
				Slots: map[string]decide.SlotReading{
					"level":  jev("senior", 0.95),
					"remote": {Reading: decide.Unavailable},
				},
				Shadow: map[string]decide.SlotReading{
					"level": {Reading: decide.Answered, Value: "mid", Detail: "backend=lappi"},
				},
			},
			{
				Backend: "d1-ultra",
				Slots: map[string]decide.SlotReading{
					"remote": jev("remote", 0.95),
				},
				Shadow: map[string]decide.SlotReading{
					"remote": {Reading: decide.Answered, Value: "onsite", Detail: "backend=lappi"},
				},
			},
		},
	}
	r := &Runner{Ledger: l, Triager: tr, SkipScoring: true, SkipExplain: true, Now: func() time.Time { return t0 }}

	if err := r.Advance(ctx, p.Key); !errors.Is(err, ErrTriageUnavailable) {
		t.Fatalf("run 1 err = %v", err)
	}
	got := rec(t, l, p.Key)
	for k := range got.Annotations {
		if strings.Contains(k, "shadow") || strings.HasSuffix(k, ".disagree") {
			t.Errorf("partial save kept shadow annotation %s=%q", k, got.Annotations[k])
		}
	}

	if err := r.Advance(ctx, p.Key); err != nil {
		t.Fatalf("run 2 err = %v", err)
	}
	got = rec(t, l, p.Key)
	for k := range got.Annotations {
		if strings.Contains(k, "shadow") || strings.HasSuffix(k, ".disagree") {
			t.Errorf("merged retry kept shadow annotation %s=%q", k, got.Annotations[k])
		}
	}
}

func TestPartialOutageDoesNotPopulateReadCache(t *testing.T) {
	l := openLedger(t)
	cache := NewReadCache()
	p1 := ghPost(t, "1", "Identical job description for cache test.")
	p2 := ghPost(t, "2", "Identical job description for cache test.")
	p3 := ghPost(t, "3", "Identical job description for cache test.")
	p1.Title, p2.Title, p3.Title = "ML Engineer", "ML Engineer", "ML Engineer"
	p1.Location, p2.Location, p3.Location = "Remote", "Remote", "Remote"
	for _, p := range []posting.Posting{p1, p2, p3} {
		if err := l.Append(ctx, ledger.Event{V: ledger.SchemaVersion, At: t0, Key: p.Key, Status: posting.Live, Posting: &p}); err != nil {
			t.Fatal(err)
		}
	}

	tr := &slotRecordingTriager{
		answers: []decide.Answer{
			// p1 run 1: partial outage
			{Backend: "d1-ultra", Slots: map[string]decide.SlotReading{
				"remote": jev("remote", 0.95),
				"level":  {Reading: decide.Unavailable},
			}},
			// p2 run 1: also partial outage (must NOT inherit from p1)
			{Backend: "d1-ultra", Slots: map[string]decide.SlotReading{
				"remote": jev("remote", 0.95),
				"level":  {Reading: decide.Unavailable},
			}},
			// p1 run 2: outage clears
			{Backend: "d1-ultra", Slots: map[string]decide.SlotReading{
				"level": jev("senior", 0.95),
			}},
		},
	}
	r := &Runner{
		Ledger: l, Triager: tr, Policy: policy, SkipScoring: true, SkipExplain: true,
		Funnel: Funnel{Cache: cache, ModelID: "m1"},
		Now:    func() time.Time { return t0 },
	}

	if err := r.Advance(ctx, p1.Key); !errors.Is(err, ErrTriageUnavailable) {
		t.Fatalf("p1 run 1 err = %v", err)
	}
	if err := r.Advance(ctx, p2.Key); !errors.Is(err, ErrTriageUnavailable) {
		t.Fatalf("p2 run 1 err = %v", err)
	}
	if tr.calls != 2 {
		t.Fatalf("calls = %d, want 2 (p2 must not inherit p1's incomplete answer)", tr.calls)
	}
	// Complete p1; now ReadCache holds a complete answer and p3 inherits it with 0 extra calls.
	if err := r.Advance(ctx, p1.Key); err != nil {
		t.Fatalf("p1 run 2 err = %v", err)
	}
	if err := r.Advance(ctx, p3.Key); err != nil {
		t.Fatalf("p3 err = %v", err)
	}
	if tr.calls != 3 {
		t.Fatalf("calls = %d, want 3 (p3 should inherit p1's complete answer)", tr.calls)
	}
	if got := rec(t, l, p3.Key); got.Annotations[AnnTriageInheritedFrom] != string(p1.Key) {
		t.Fatalf("p3 inherited_from = %q, want %q", got.Annotations[AnnTriageInheritedFrom], p1.Key)
	}
}

func TestPartialOutageWithFailedSlotAdvancesToUnsureAfterRecovery(t *testing.T) {
	l := openLedger(t)
	p := ghPost(t, "1", "Ambiguous posting.")
	if err := l.Append(ctx, ledger.Event{V: ledger.SchemaVersion, At: t0, Key: p.Key, Status: posting.Live, Posting: &p}); err != nil {
		t.Fatal(err)
	}
	tr := &slotRecordingTriager{
		answers: []decide.Answer{
			{Backend: "llm", Slots: map[string]decide.SlotReading{
				"remote": {Reading: decide.Failed, Detail: "invalid_value"},
				"level":  {Reading: decide.Unavailable, Detail: "error"},
			}},
			{Backend: "llm", Slots: map[string]decide.SlotReading{
				"level": {Reading: decide.Answered, Value: "senior"},
			}},
		},
	}
	r := &Runner{Ledger: l, Triager: tr, Policy: policy, SkipScoring: true, SkipExplain: true, Now: func() time.Time { return t0 }}

	if err := r.Advance(ctx, p.Key); !errors.Is(err, ErrTriageUnavailable) {
		t.Fatalf("run 1 err = %v, want ErrTriageUnavailable", err)
	}
	if err := r.Advance(ctx, p.Key); err != nil {
		t.Fatalf("run 2 err = %v", err)
	}
	if !reflect.DeepEqual(tr.requested[1], []string{"level"}) {
		t.Fatalf("run 2 requested = %v, want [level]", tr.requested[1])
	}
	got := rec(t, l, p.Key)
	if got.Annotations["triage.unsure"] != `slot "remote" failed` {
		t.Fatalf("triage.unsure = %q, want failed reason", got.Annotations["triage.unsure"])
	}
	if got.Annotations["triage.level"] != "senior" {
		t.Fatalf("triage.level = %q, want senior", got.Annotations["triage.level"])
	}
}

func TestPartialOutageTripsStopUnreadStreak(t *testing.T) {
	l := openLedger(t)
	for i := range MaxConsecutiveUnread + 5 {
		p := ghPost(t, fmt.Sprintf("%d", i), fmt.Sprintf("Job description %d", i))
		if err := l.Append(ctx, ledger.Event{V: ledger.SchemaVersion, At: t0, Key: p.Key, Status: posting.Live, Posting: &p}); err != nil {
			t.Fatal(err)
		}
	}
	partial := decide.Answer{Backend: "lappi+d1-ultra", Slots: map[string]decide.SlotReading{
		"work_mode": {Reading: decide.Answered, Value: "remote"},
		"role_fit":  {Reading: decide.Unavailable, Detail: "budget"},
	}}
	r := &Runner{Ledger: l, Triager: &fakeTriager{ans: partial}, SkipScoring: true, SkipExplain: true, Now: func() time.Time { return t0 }}

	rep, err := Advance(ctx, AdvancePlan{Limit: 100, Workers: 1}, AdvanceDeps{
		Records: l.All(),
		Advance: r.Advance,
		Runner:  r,
	})
	if !errors.Is(err, ErrTriageUnavailable) {
		t.Fatalf("err = %v, want ErrTriageUnavailable", err)
	}
	if rep.Stopped != StopUnreadStreak || rep.Unread != MaxConsecutiveUnread {
		t.Fatalf("report = %+v, want stopped=%q unread=%d", rep, StopUnreadStreak, MaxConsecutiveUnread)
	}
}

func TestRetriageUnreadLeavesLivePartialSaveAlone(t *testing.T) {
	l := openLedger(t)
	pLive := ghPost(t, "live-partial", "Job 1")
	pTrapped := ghPost(t, "trapped-partial", "Job 2")
	for _, p := range []posting.Posting{pLive, pTrapped} {
		if err := l.Append(ctx, ledger.Event{V: ledger.SchemaVersion, At: t0, Key: p.Key, Status: posting.Live, Posting: &p}); err != nil {
			t.Fatal(err)
		}
	}
	partial := decide.Answer{Backend: "llm", Slots: map[string]decide.SlotReading{
		"remote": {Reading: decide.Unavailable, Detail: "error"},
		"level":  {Reading: decide.Answered, Value: "senior"},
	}}
	r := &Runner{Ledger: l, Triager: &fakeTriager{ans: partial}, Policy: policy, Now: func() time.Time { return t0.Add(time.Minute) }}
	// pLive gets a partial save on Live.
	if err := r.Advance(ctx, pLive.Key); !errors.Is(err, ErrTriageUnavailable) {
		t.Fatalf("pLive err = %v", err)
	}
	// pTrapped simulates a historically trapped Unsure -> Scored record.
	parkAsUnsure(t, r, pTrapped.Key, partial)

	keys, err := RetriageUnread(ctx, l, t0.Add(time.Hour), false)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(keys, []posting.Key{pTrapped.Key}) {
		t.Fatalf("RetriageUnread keys = %v, want [%s]", keys, pTrapped.Key)
	}
	// pLive kept its saved partial slot; pTrapped was reopened cleanly to Live.
	if got := rec(t, l, pLive.Key); got.Status != posting.Live || got.Annotations["triage.level"] != "senior" {
		t.Fatalf("pLive partial save was disturbed: %s %v", got.Status, got.Annotations)
	}
	if got := rec(t, l, pTrapped.Key); got.Status != posting.Live || got.Annotations["triage.remote.reading"] != "" {
		t.Fatalf("pTrapped not reopened cleanly: %s %v", got.Status, got.Annotations)
	}
}
