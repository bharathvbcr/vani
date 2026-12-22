package main

import (
	"bytes"
	"context"
	"errors"
	"math"
	"path/filepath"
	"reflect"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/bharathvbcr/Vani/internal/config"
	"github.com/bharathvbcr/Vani/internal/decide/jdtriage"
	"github.com/bharathvbcr/Vani/internal/egress"
	"github.com/bharathvbcr/Vani/internal/ledger"
	"github.com/bharathvbcr/Vani/internal/pipeline"
	"github.com/bharathvbcr/Vani/internal/posting"
	"github.com/bharathvbcr/Vani/internal/sources"
	"github.com/bharathvbcr/decide"
)

// primaryStub is the decide.Decider standing in for the router: it returns ans
// (with its maps copied, as a router builds them fresh per call).
type primaryStub struct {
	ans   decide.Answer
	err   error
	calls atomic.Int64
}

func (p *primaryStub) Decide(context.Context, decide.Question) (decide.Answer, error) {
	p.calls.Add(1)
	return cloneAnswer(p.ans), p.err
}

func cloneAnswer(a decide.Answer) decide.Answer {
	out := a
	out.Slots = make(map[string]decide.SlotReading, len(a.Slots))
	for k, v := range a.Slots {
		out.Slots[k] = v
	}
	if a.Shadow != nil {
		out.Shadow = make(map[string]decide.SlotReading, len(a.Shadow))
		for k, v := range a.Shadow {
			out.Shadow[k] = v
		}
	}
	return out
}

// escFake is a decide.Backend named "escalate": it records the slots of every
// question it is asked and replies with reply (default: each slot's last option).
type escFake struct {
	mu    sync.Mutex
	asked [][]string
	calls atomic.Int64
	reply func(q decide.Question) (decide.Answer, error)
}

func (f *escFake) Name() string       { return escalateName }
func (f *escFake) Serves(string) bool { return true }
func (f *escFake) Decide(_ context.Context, q decide.Question) (decide.Answer, error) {
	f.calls.Add(1)
	names := make([]string, len(q.Slots))
	for i, s := range q.Slots {
		names[i] = s.Name
	}
	f.mu.Lock()
	f.asked = append(f.asked, names)
	f.mu.Unlock()
	if f.reply != nil {
		return f.reply(q)
	}
	a := decide.Answer{Backend: escalateName, Slots: map[string]decide.SlotReading{}}
	for _, s := range q.Slots {
		a.Slots[s.Name] = decide.SlotReading{Reading: decide.Answered, Value: s.Options[len(s.Options)-1]}
	}
	return a, nil
}

// testEscalator is an escalator over primary and an escFake behind the same
// errorLogged + Router stack the wiring builds, with the run's meter.
func testEscalator(t *testing.T, primary decide.Decider, f *escFake, belowP float64, maxPerRun int) (*escalator, *backendErrors, *bytes.Buffer) {
	t.Helper()
	sink := newBackendErrors()
	var warn bytes.Buffer
	var mu sync.Mutex
	warnf := func(format string, a ...any) {
		mu.Lock()
		defer mu.Unlock()
		warn.WriteString(format + "\n")
	}
	ask := decide.NewRouter(logErrors(f, warnf, sink))
	return newEscalator(primary, ask, testTierModel, belowP, maxPerRun, warnf), sink, &warn
}

func triageQuestion(key string) decide.Question {
	return jdtriage.Question(posting.Posting{Key: posting.Key(key), Title: "Engineer", Description: "Build inference systems. Fully remote."})
}

// jevReading is a Liquid D-calibrated answer: the slot's first option at p.
func jevReading(s decide.Slot, p float64) decide.SlotReading {
	return decide.SlotReading{Reading: decide.Answered, Value: s.Options[0], Jev: &decide.JevCalib{Probability: p}, Detail: "backend=d1-ultra"}
}

// primaryFor answers every slot of q with Liquid D at 0.95, except the named ones.
func primaryFor(q decide.Question, ps map[string]float64) decide.Answer {
	a := decide.Answer{Backend: "d1-ultra", CostUSD: 0.002, Slots: map[string]decide.SlotReading{}}
	for _, s := range q.Slots {
		p := 0.95
		if v, ok := ps[s.Name]; ok {
			p = v
		}
		a.Slots[s.Name] = jevReading(s, p)
	}
	return a
}

// A slot read under below_p is asked of the escalation tier, and only that slot
// (a slot at exactly below_p is not low). The tier's reading lands in Shadow,
// tagged with its backend; the primary's slots, their probabilities, backend and
// cost are exactly what the router returned.
func TestEscalatesOnlyTheLowSlotIntoShadow(t *testing.T) {
	q := triageQuestion("k1")
	want := primaryFor(q, map[string]float64{"role_fit": 0.3, "seniority": 0.5})
	p := &primaryStub{ans: want}
	f := &escFake{}
	e, sink, _ := testEscalator(t, p, f, 0.5, 200)

	got, err := e.Decide(context.Background(), q)
	if err != nil {
		t.Fatal(err)
	}
	if f.calls.Load() != 1 || !reflect.DeepEqual(f.asked, [][]string{{"role_fit"}}) {
		t.Fatalf("escalation asked %v in %d call(s), want exactly role_fit once", f.asked, f.calls.Load())
	}
	if !reflect.DeepEqual(got.Slots, want.Slots) || got.Backend != want.Backend || got.CostUSD != want.CostUSD {
		t.Fatalf("the primary changed:\n got %+v\nwant %+v", got, want)
	}
	if got.Slots["role_fit"].Jev.Probability != 0.3 {
		t.Fatalf("p changed: %+v", got.Slots["role_fit"])
	}
	sh, ok := got.Shadow["role_fit"]
	if !ok || len(got.Shadow) != 1 {
		t.Fatalf("shadow %+v, want exactly role_fit", got.Shadow)
	}
	roleOpts := q.Slots[0].Options
	if sh.Reading != decide.Answered || sh.Value != roleOpts[len(roleOpts)-1] || sh.Detail != "backend=escalate;model="+testTierModel {
		t.Fatalf("shadow reading %+v", sh)
	}
	if st := sink.stats()[escalateName]; st.Calls != 1 || st.Readings["answered"] != 1 {
		t.Fatalf("the meter did not count the escalate backend: %+v", sink.stats())
	}
	if e.Escalated() != 1 || e.Skipped() != 0 {
		t.Fatalf("escalated %d skipped %d", e.Escalated(), e.Skipped())
	}
}

// Nothing under below_p: no call, and the answer is the primary's, untouched
// (Shadow stays nil, so no shadow annotation is written for the posting).
func TestNoLowSlotMeansZeroEscalationCalls(t *testing.T) {
	q := triageQuestion("k1")
	want := primaryFor(q, map[string]float64{"role_fit": 0.5, "sponsorship": 0.99, "work_mode": 1})
	f := &escFake{}
	e, _, _ := testEscalator(t, &primaryStub{ans: want}, f, 0.5, 200)
	got, err := e.Decide(context.Background(), q)
	if err != nil || f.calls.Load() != 0 {
		t.Fatalf("err %v, %d escalation calls", err, f.calls.Load())
	}
	if !reflect.DeepEqual(got, want) || got.Shadow != nil {
		t.Fatalf("answer changed:\n got %+v\nwant %+v", got, want)
	}
}

// Only a calibrated Liquid D answer under below_p is low confidence. A slot the LLM
// answered (no calibration), a Lappi answer, an outage reading, an abstention
// and an unusable probability are not escalated, even when other slots are.
func TestOnlyLowJevAnswersAreEscalated(t *testing.T) {
	q := triageQuestion("k1")
	slots := map[string]decide.Slot{}
	for _, s := range q.Slots {
		slots[s.Name] = s
	}
	cases := map[string]decide.SlotReading{
		"llm answered":                {Reading: decide.Answered, Value: slots["role_fit"].Options[0], Detail: "backend=llm"},
		"lappi answered":              {Reading: decide.Answered, Value: slots["role_fit"].Options[0], Lappi: &decide.LappiCalib{Score: 0.01}, Detail: "backend=lappi"},
		"unavailable":                 {Reading: decide.Unavailable, Detail: "deadline;backend=d1-ultra"},
		"failed":                      {Reading: decide.Failed, Detail: "unknown_choice;backend=d1-ultra"},
		"not asked":                   {Reading: decide.NotAsked, Detail: "backend=d1-ultra"},
		"abstained":                   {Reading: decide.Abstained, Detail: "backend=llm"},
		"NaN probability":             {Reading: decide.Answered, Value: slots["role_fit"].Options[0], Jev: &decide.JevCalib{Probability: math.NaN()}},
		"refused":                     {Reading: decide.Refused, Detail: "task_not_trained;backend=lappi"},
		"answered, p exactly below_p": {Reading: decide.Answered, Value: slots["role_fit"].Options[0], Jev: &decide.JevCalib{Probability: 0.5}},
	}
	for name, rd := range cases {
		t.Run(name, func(t *testing.T) {
			want := primaryFor(q, nil)
			want.Slots["role_fit"] = rd
			f := &escFake{}
			e, _, _ := testEscalator(t, &primaryStub{ans: want}, f, 0.5, 200)
			got, err := e.Decide(context.Background(), q)
			if err != nil || f.calls.Load() != 0 || !reflect.DeepEqual(got, want) {
				t.Fatalf("err %v, %d calls, answer %+v", err, f.calls.Load(), got)
			}
		})
	}
}

// An escalation that fails changes nothing in the primary answer: the tier's
// slots read Unavailable in Shadow, and the failure is in the run's meter under
// "escalate" (the meter and breaker are the ones every backend uses).
func TestEscalationFailureNeverTouchesThePrimary(t *testing.T) {
	q := triageQuestion("k1")
	replies := map[string]func(decide.Question) (decide.Answer, error){
		"error": func(decide.Question) (decide.Answer, error) {
			return decide.Answer{}, errors.New("anthropic: 529 overloaded")
		},
		"panic": func(decide.Question) (decide.Answer, error) { panic("boom") },
	}
	for name, reply := range replies {
		t.Run(name, func(t *testing.T) {
			want := primaryFor(q, map[string]float64{"role_fit": 0.2, "work_mode": 0.4})
			f := &escFake{reply: reply}
			e, sink, _ := testEscalator(t, &primaryStub{ans: want}, f, 0.5, 200)
			got, err := e.Decide(context.Background(), q)
			if err != nil {
				t.Fatalf("an escalation failure failed the posting: %v", err)
			}
			if !reflect.DeepEqual(got.Slots, want.Slots) || got.Backend != want.Backend || got.CostUSD != want.CostUSD {
				t.Fatalf("the primary changed: %+v", got)
			}
			if len(got.Shadow) != 2 {
				t.Fatalf("shadow %+v, want the two escalated slots", got.Shadow)
			}
			for _, slot := range []string{"role_fit", "work_mode"} {
				if sh := got.Shadow[slot]; sh.Reading != decide.Unavailable || sh.Detail == "" {
					t.Fatalf("%s shadow %+v, want an unavailable reading with a cause", slot, sh)
				}
			}
			if name == "error" {
				st := sink.stats()[escalateName]
				rep := sink.report()
				if st.Calls != 1 || st.Errors != 1 || rep == nil || len(rep.Causes) != 1 || rep.Causes[0].Backend != escalateName {
					t.Fatalf("the error was not counted: stats %+v report %+v", st, rep)
				}
			}
		})
	}
}

// A tier that answers something unusable (a value not among the options) is a
// Failed shadow reading, courtesy of the router's Rule 7 check, and not a
// primary change either.
func TestUnusableEscalationValueIsRecordedAsFailed(t *testing.T) {
	q := triageQuestion("k1")
	want := primaryFor(q, map[string]float64{"role_fit": 0.1})
	f := &escFake{reply: func(q decide.Question) (decide.Answer, error) {
		return decide.Answer{Backend: escalateName, Slots: map[string]decide.SlotReading{
			"role_fit": {Reading: decide.Answered, Value: "definitely_not_an_option"}}}, nil
	}}
	e, _, _ := testEscalator(t, &primaryStub{ans: want}, f, 0.5, 200)
	got, _ := e.Decide(context.Background(), q)
	if sh := got.Shadow["role_fit"]; sh.Reading != decide.Failed || sh.Value != "" {
		t.Fatalf("shadow %+v", sh)
	}
	if !reflect.DeepEqual(got.Slots, want.Slots) {
		t.Fatal("primary changed")
	}
}

// max_per_run is one budget across the concurrent workers: with a limit of 2
// and ten postings each carrying one low slot, exactly two are escalated and
// eight are counted as skipped. Run under -race.
func TestMaxPerRunHoldsAcrossConcurrentPostings(t *testing.T) {
	const postings = 10
	f := &escFake{}
	q0 := triageQuestion("k")
	e, _, warn := testEscalator(t, &primaryStub{ans: primaryFor(q0, map[string]float64{"role_fit": 0.1})}, f, 0.5, 2)

	var wg sync.WaitGroup
	var withShadow atomic.Int64
	start := make(chan struct{})
	for i := range postings {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			a, err := e.Decide(context.Background(), triageQuestion(string(rune('a'+i))))
			if err != nil {
				t.Error(err)
			}
			if len(a.Shadow) > 0 {
				withShadow.Add(1)
			}
			if a.Slots["role_fit"].Jev.Probability != 0.1 {
				t.Error("primary changed")
			}
		}()
	}
	close(start)
	wg.Wait()
	if f.calls.Load() != 2 || withShadow.Load() != 2 || e.Escalated() != 2 || e.Skipped() != postings-2 {
		t.Fatalf("calls %d, shadows %d, escalated %d, skipped %d; want 2, 2, 2, %d", f.calls.Load(), withShadow.Load(), e.Escalated(), e.Skipped(), postings-2)
	}
	if n := bytes.Count(warn.Bytes(), []byte("max_per_run")); n != 1 {
		t.Fatalf("the exhaustion line was printed %d times, want once:\n%s", n, warn.String())
	}
}

// The limit counts slots: a posting with more low slots than the run has room
// for is escalated for the room that is left, in slot order, and the rest are
// skipped and counted.
func TestMaxPerRunCountsSlotsAndEscalatesThePrefix(t *testing.T) {
	q := triageQuestion("k")
	low := map[string]float64{"role_fit": 0.1, "sponsorship": 0.1, "work_mode": 0.1, "seniority": 0.1}
	f := &escFake{}
	e, _, _ := testEscalator(t, &primaryStub{ans: primaryFor(q, low)}, f, 0.5, 3)
	a1, _ := e.Decide(context.Background(), q)
	a2, _ := e.Decide(context.Background(), q)
	if len(a1.Shadow) != 3 || len(a2.Shadow) != 0 {
		t.Fatalf("shadows %d then %d, want 3 then 0", len(a1.Shadow), len(a2.Shadow))
	}
	if !a1.Uncacheable || !a2.Uncacheable {
		t.Fatalf("cap-exhausted answers must be Uncacheable: a1=%v a2=%v", a1.Uncacheable, a2.Uncacheable)
	}
	if _, ok := a1.Shadow["seniority"]; ok { // the fourth slot in fixture order
		t.Fatalf("escalated past the limit: %+v", a1.Shadow)
	}
	if e.Escalated() != 3 || e.Skipped() != 5 || f.calls.Load() != 1 {
		t.Fatalf("escalated %d skipped %d calls %d", e.Escalated(), e.Skipped(), f.calls.Load())
	}
}

// A shadow reading the primary already carries is kept: the escalation is
// merged into a copy of the map and never overwrites it (and the router's own
// map is not mutated).
func TestEscalationMergesIntoExistingShadow(t *testing.T) {
	q := triageQuestion("k1")
	want := primaryFor(q, map[string]float64{"role_fit": 0.1, "seniority": 0.1})
	existing := decide.SlotReading{Reading: decide.Answered, Value: "senior", Detail: "backend=lappi"}
	want.Shadow = map[string]decide.SlotReading{"seniority": existing}
	f := &escFake{}
	e, _, _ := testEscalator(t, &primaryStub{ans: want}, f, 0.5, 200)
	got, _ := e.Decide(context.Background(), q)
	if !reflect.DeepEqual(f.asked, [][]string{{"role_fit"}}) {
		t.Fatalf("asked %v; a slot with a shadow reading must not be re-asked", f.asked)
	}
	if got.Shadow["seniority"] != existing || got.Shadow["role_fit"].Detail != "backend=escalate;model="+testTierModel || len(got.Shadow) != 2 {
		t.Fatalf("shadow %+v", got.Shadow)
	}
	if len(want.Shadow) != 1 {
		t.Fatalf("the primary's own shadow map was mutated: %+v", want.Shadow)
	}
}

// A failed primary (or a finished context) is returned as it is: nothing is
// escalated for an answer that does not exist.
func TestNoEscalationForAFailedPrimaryOrDoneContext(t *testing.T) {
	q := triageQuestion("k1")
	f := &escFake{}
	boom := errors.New("invalid question")
	e, _, _ := testEscalator(t, &primaryStub{ans: primaryFor(q, map[string]float64{"role_fit": 0.1}), err: boom}, f, 0.5, 200)
	if _, err := e.Decide(context.Background(), q); !errors.Is(err, boom) || f.calls.Load() != 0 {
		t.Fatalf("err %v calls %d", err, f.calls.Load())
	}
	e, _, _ = testEscalator(t, &primaryStub{ans: primaryFor(q, map[string]float64{"role_fit": 0.1})}, f, 0.5, 200)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := e.Decide(ctx, q); err != nil || f.calls.Load() != 0 || e.Escalated() != 0 {
		t.Fatalf("err %v calls %d escalated %d", err, f.calls.Load(), e.Escalated())
	}
}

// A limit of zero (a config that skipped Validate) escalates nothing, and says
// so in Skipped rather than looking like a quiet run.
func TestZeroMaxPerRunEscalatesNothing(t *testing.T) {
	q := triageQuestion("k1")
	f := &escFake{}
	e, _, _ := testEscalator(t, &primaryStub{ans: primaryFor(q, map[string]float64{"role_fit": 0.1})}, f, 0.5, 0)
	got, _ := e.Decide(context.Background(), q)
	if f.calls.Load() != 0 || got.Shadow != nil || e.Skipped() != 1 {
		t.Fatalf("calls %d shadow %v skipped %d", f.calls.Load(), got.Shadow, e.Skipped())
	}
}

// Measure mode: the DropPolicy ignores Shadow, so an escalated disagreement
// (even "mismatch_domain" against a keep) decides nothing, and a drop the
// primary earned stands when the tier disagrees with it.
func TestDropPolicyIgnoresEscalatedReadings(t *testing.T) {
	policy := pipeline.DropPolicy{OpenRouter: "d1-ultra", Rules: []pipeline.DropRule{
		{Slot: "role_fit", Values: []string{"mismatch_domain"}, MinOpenRouterProb: 0.9},
		{Slot: "seniority", Values: []string{"staff_plus"}, MinOpenRouterProb: 0.3},
	}}
	run := func(t *testing.T, primary map[string]decide.SlotReading, tier map[string]string) (plain, escalated decide.Answer) {
		t.Helper()
		q := triageQuestion("k1")
		base := primaryFor(q, map[string]float64{"role_fit": 0.2, "seniority": 0.4})
		for name, rd := range primary {
			base.Slots[name] = rd
		}
		f := &escFake{reply: func(q decide.Question) (decide.Answer, error) {
			a := decide.Answer{Backend: escalateName, Slots: map[string]decide.SlotReading{}}
			for _, s := range q.Slots {
				a.Slots[s.Name] = decide.SlotReading{Reading: decide.Answered, Value: tier[s.Name]}
			}
			return a, nil
		}}
		e, _, _ := testEscalator(t, &primaryStub{ans: base}, f, 0.5, 200)
		got, err := e.Decide(context.Background(), q)
		if err != nil || len(got.Shadow) == 0 {
			t.Fatalf("err %v shadow %+v: the fixture must escalate", err, got.Shadow)
		}
		return base, got
	}
	t.Run("tier says mismatch_domain on a kept posting", func(t *testing.T) {
		plain, esc := run(t, nil, map[string]string{"role_fit": "mismatch_domain", "seniority": "mid"})
		ps, pr := policy.Evaluate(plain)
		es, er := policy.Evaluate(esc)
		if ps != es || pr != er || ps != posting.Triaged {
			t.Fatalf("plain %s (%s), escalated %s (%s)", ps, pr, es, er)
		}
	})
	t.Run("tier disagrees with a drop the primary earned", func(t *testing.T) {
		primary := map[string]decide.SlotReading{"seniority": {Reading: decide.Answered, Value: "staff_plus", Jev: &decide.JevCalib{Probability: 0.4}, Detail: "backend=d1-ultra"}}
		plain, esc := run(t, primary, map[string]string{"role_fit": "strong_fit", "seniority": "mid"})
		ps, pr := policy.Evaluate(plain)
		es, er := policy.Evaluate(esc)
		if ps != es || pr != er || ps != posting.Dropped {
			t.Fatalf("plain %s (%s), escalated %s (%s)", ps, pr, es, er)
		}
	})
}

// Stage 1 triage always uses the plain *decide.Router (never wrapped in an
// inline escalator). With decide.escalate off w.escalator is nil; with it on
// w.escalator is built for Stage 2 post-screening backfill with the configured
// thresholds.
func TestEscalatorIsInstalledOnlyWhenEnabled(t *testing.T) {
	cfg := reasonsConfig(t)
	cfg.LLM = config.LLM{Provider: "anthropic", Model: "claude-opus-5-5", InputNanoUSDPerToken: 4000, OutputNanoUSDPerToken: 20000}
	cfg.Decide.DailyUSD.LLM = 1
	t.Setenv("ANTHROPIC_API_KEY", "test-key-not-real")
	if err := cfg.Validate(); err != nil {
		t.Fatal(err)
	}
	build := func(cfg config.Config) (*wired, *pipeline.Runner) {
		t.Helper()
		d, err := egress.NewLoopback(5*time.Second, 0)
		if err != nil {
			t.Fatal(err)
		}
		w := &wired{cfg: cfg, stateDir: t.TempDir(), warn: &bytes.Buffer{}}
		r, err := w.runner(context.Background(), d)
		if err != nil {
			t.Fatal(err)
		}
		return w, r
	}
	w, r := build(cfg)
	if _, ok := r.Triager.(*jdtriage.Triager).D.(*decide.Router); !ok {
		t.Fatalf("disabled: decider is %T, want the plain *decide.Router", r.Triager.(*jdtriage.Triager).D)
	}
	if w.runEscalator() != nil {
		t.Fatal("disabled: w.escalator was built")
	}

	cfg.Decide.Escalate = &config.Escalate{Enabled: false}
	w, r = build(cfg)
	if _, ok := r.Triager.(*jdtriage.Triager).D.(*decide.Router); !ok {
		t.Fatal("escalate.enabled=false installed a wrapper")
	}
	if w.runEscalator() != nil {
		t.Fatal("escalate.enabled=false built w.escalator")
	}

	cfg.Decide.Escalate = &config.Escalate{Enabled: true}
	if err := cfg.Validate(); err == nil { // no cheaper tier to escalate on
		t.Fatal("escalation enabled without llm.triage_model validated")
	}
	cfg.LLM.TriageModel = "claude-haiku-5-5"
	if err := cfg.Validate(); err != nil {
		t.Fatal(err)
	}
	w, r = build(cfg)
	if _, ok := r.Triager.(*jdtriage.Triager).D.(*decide.Router); !ok {
		t.Fatalf("enabled: Stage 1 decider is %T, want the plain *decide.Router", r.Triager.(*jdtriage.Triager).D)
	}
	esc := w.runEscalator()
	if esc == nil {
		t.Fatal("enabled: w.escalator is nil")
	}
	if esc.belowP != config.DefaultEscalateBelowP || esc.maxRun != config.DefaultEscalateMaxPerRun {
		t.Fatalf("defaults: below_p %v max %d", esc.belowP, esc.maxRun)
	}
	below, max := 0.3, 7
	cfg.Decide.Escalate = &config.Escalate{Enabled: true, BelowP: &below, MaxPerRun: &max}
	w, r = build(cfg)
	if _, ok := r.Triager.(*jdtriage.Triager).D.(*decide.Router); !ok {
		t.Fatalf("configured: Stage 1 decider is %T, want the plain *decide.Router", r.Triager.(*jdtriage.Triager).D)
	}
	esc = w.runEscalator()
	if esc == nil || esc.belowP != 0.3 || esc.maxRun != 7 {
		t.Fatalf("configured: esc %+v", esc)
	}
}

func TestEscalatesDomainFitAndSkipsCategory(t *testing.T) {
	q := triageQuestion("k-df")
	q.Slots = append(q.Slots,
		decide.Slot{Name: "category", Options: []string{"ml", "backend"}},
		jdtriage.DomainFitSlot(),
	)
	want := primaryFor(q, map[string]float64{
		"category":             0.2,
		jdtriage.SlotDomainFit: 0.3,
	})
	p := &primaryStub{ans: want}
	f := &escFake{}
	e, _, _ := testEscalator(t, p, f, 0.5, 200)

	got, err := e.Decide(context.Background(), q)
	if err != nil {
		t.Fatal(err)
	}
	if f.calls.Load() != 1 || !reflect.DeepEqual(f.asked, [][]string{{jdtriage.SlotDomainFit}}) {
		t.Fatalf("escalation asked %v in %d call(s), want [%s] once", f.asked, f.calls.Load(), jdtriage.SlotDomainFit)
	}
	sh, ok := got.Shadow[jdtriage.SlotDomainFit]
	if !ok || sh.Reading != decide.Answered || sh.Value != "mismatch_domain" {
		t.Fatalf("domain_fit shadow = %+v, want answered mismatch_domain", sh)
	}
	if _, hasCat := got.Shadow["category"]; hasCat {
		t.Fatalf("category must not be escalated: %+v", got.Shadow)
	}
}

func TestEscalatorSignalsEscalationCapped(t *testing.T) {
	q := triageQuestion("k-cap")
	low := map[string]float64{"role_fit": 0.1, "sponsorship": 0.1, "work_mode": 0.1, "seniority": 0.1}

	// No candidates: not capped.
	eNone, _, _ := testEscalator(t, &primaryStub{ans: primaryFor(q, nil)}, &escFake{}, 0.5, 0)
	gotNone, err := eNone.Decide(context.Background(), q)
	if err != nil || gotNone.EscalationCapped {
		t.Fatalf("no candidates: err=%v capped=%v", err, gotNone.EscalationCapped)
	}

	// All candidates fit in max_per_run: not capped.
	eFit, _, _ := testEscalator(t, &primaryStub{ans: primaryFor(q, low)}, &escFake{}, 0.5, 4)
	gotFit, err := eFit.Decide(context.Background(), q)
	if err != nil || gotFit.EscalationCapped || len(gotFit.Shadow) != 4 {
		t.Fatalf("all fit: err=%v capped=%v shadows=%d", err, gotFit.EscalationCapped, len(gotFit.Shadow))
	}

	// Partial cap (3 of 4 reserved) and full exhaustion (0 of 4 reserved): both capped.
	eCap, _, _ := testEscalator(t, &primaryStub{ans: primaryFor(q, low)}, &escFake{}, 0.5, 3)
	a1, err := eCap.Decide(context.Background(), q)
	if err != nil || !a1.EscalationCapped || len(a1.Shadow) != 3 {
		t.Fatalf("partial cap: err=%v capped=%v shadows=%d", err, a1.EscalationCapped, len(a1.Shadow))
	}
	a2, err := eCap.Decide(context.Background(), q)
	if err != nil || !a2.EscalationCapped || len(a2.Shadow) != 0 {
		t.Fatalf("exhausted cap: err=%v capped=%v shadows=%d", err, a2.EscalationCapped, len(a2.Shadow))
	}
}

func TestEscalationConfigChangeBypassesOldReadCache(t *testing.T) {
	ctx := context.Background()
	l, err := ledger.Open(filepath.Join(t.TempDir(), "ledger"))
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()

	board := sources.Board{ATS: posting.Greenhouse, Token: "acme"}
	t0 := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	mkPost := func(id string) posting.Posting {
		k, err := posting.GreenhouseKey("acme", id)
		if err != nil {
			t.Fatal(err)
		}
		return posting.Posting{
			Key:         k,
			ATS:         posting.Greenhouse,
			Company:     "Acme",
			Title:       "ML Engineer",
			Location:    "Remote",
			Description: "Build low-latency inference systems in Go and Python.",
		}
	}
	p1, p2, p3 := mkPost("1"), mkPost("2"), mkPost("3")
	if _, err := pipeline.Reconcile(ctx, l, board, []posting.Posting{p1, p2, p3}, t0); err != nil {
		t.Fatal(err)
	}

	q := triageQuestion("k")
	// role_fit is 0.3 (< 0.5), seniority is 0.65 (between 0.5 and 0.8).
	primaryAns := primaryFor(q, map[string]float64{"role_fit": 0.3, "seniority": 0.65})

	baseCfg := config.Default()
	baseCfg.TargetSummary = "ML systems"
	baseCfg.LLM.Provider = "anthropic"
	baseCfg.LLM.Model = "claude-opus-5-5"
	baseCfg.LLM.TriageModel = "claude-haiku-5-5"

	runWith := func(p posting.Posting, cfg config.Config, d decide.Decider) {
		t.Helper()
		triager := &jdtriage.Triager{D: d, TargetSummary: cfg.TargetSummary}
		funnel := buildFunnel(cfg, false, nil, nil)
		if e, ok := d.(*escalator); ok {
			funnel.Escalate = func(ctx context.Context, post posting.Posting, ans decide.Answer) decide.Answer {
				q, err := triager.Question(post)
				if err != nil {
					return ans
				}
				return e.escalate(ctx, q, ans)
			}
		}
		r := &pipeline.Runner{
			Ledger:      l,
			Triager:     triager,
			SkipScoring: true,
			SkipExplain: true,
			Now:         func() time.Time { return t0.Add(time.Minute) },
			Funnel:      funnel,
		}
		if err := r.Advance(ctx, p.Key); err != nil {
			t.Fatal(err)
		}
	}

	// Run 1: escalation off -> unescalated reading persisted in ledger.
	pStub1 := &primaryStub{ans: primaryAns}
	runWith(p1, baseCfg, pStub1)
	if pStub1.calls.Load() != 1 {
		t.Fatalf("run 1 primary calls = %d, want 1", pStub1.calls.Load())
	}

	// Run 2: enable escalation (below_p = 0.5) -> reuses primary from ReadCache
	// (zero primary calls) and escalates role_fit via Escalate hook.
	cfgEsc := baseCfg
	cfgEsc.Decide.Escalate = &config.Escalate{Enabled: true}
	pStub2 := &primaryStub{ans: primaryAns}
	f2 := &escFake{}
	esc2, _, _ := testEscalator(t, pStub2, f2, cfgEsc.Decide.EscalateBelowP(), 10)
	runWith(p2, cfgEsc, esc2)
	if pStub2.calls.Load() != 0 || f2.calls.Load() != 1 {
		t.Fatalf("run 2: primary=%d escalate=%d, want 0, 1 (primary must reuse ReadCache after enabling escalation)", pStub2.calls.Load(), f2.calls.Load())
	}
	r2, ok := l.Get(p2.Key)
	if !ok || r2.Annotations[pipeline.AnnTriageInheritedFrom] != string(p1.Key) {
		t.Fatalf("run 2 did not inherit primary from p1: %v", r2.Annotations)
	}
	if r2.Annotations["triage.role_fit.shadow_backend"] != escalateName || r2.Annotations["triage.seniority.shadow_backend"] != "" {
		t.Fatalf("run 2 shadows unexpected: %v", r2.Annotations)
	}

	// Run 3: raise below_p to 0.8 -> reuses primary from ReadCache (zero primary
	// calls) and escalates newly eligible slots.
	higherP := 0.8
	cfgHigher := baseCfg
	cfgHigher.Decide.Escalate = &config.Escalate{Enabled: true, BelowP: &higherP}
	pStub3 := &primaryStub{ans: primaryAns}
	f3 := &escFake{}
	esc3, _, _ := testEscalator(t, pStub3, f3, cfgHigher.Decide.EscalateBelowP(), 10)
	runWith(p3, cfgHigher, esc3)
	if pStub3.calls.Load() != 0 || f3.calls.Load() != 1 {
		t.Fatalf("run 3: primary=%d escalate=%d, want 0, 1 (primary must reuse ReadCache after raising below_p)", pStub3.calls.Load(), f3.calls.Load())
	}
	r3, ok := l.Get(p3.Key)
	if !ok || r3.Annotations["triage.seniority.shadow_backend"] != escalateName {
		t.Fatalf("run 3 did not escalate seniority under raised below_p: %v", r3.Annotations)
	}
}

func TestEscalationCapExhaustionNeverPoisonsReadCache(t *testing.T) {
	ctx := context.Background()
	l, err := ledger.Open(filepath.Join(t.TempDir(), "ledger"))
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()

	board := sources.Board{ATS: posting.Greenhouse, Token: "acme"}
	t0 := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	mkPost := func(id string) posting.Posting {
		k, err := posting.GreenhouseKey("acme", id)
		if err != nil {
			t.Fatal(err)
		}
		return posting.Posting{
			Key:         k,
			ATS:         posting.Greenhouse,
			Company:     "Acme",
			Title:       "ML Engineer",
			Location:    "Remote",
			Description: "Build low-latency inference systems in Go and Python.",
		}
	}
	p1, p2, p3, p4 := mkPost("1"), mkPost("2"), mkPost("3"), mkPost("4")
	if _, err := pipeline.Reconcile(ctx, l, board, []posting.Posting{p1, p2, p3, p4}, t0); err != nil {
		t.Fatal(err)
	}

	q := triageQuestion("k")
	primaryAns := primaryFor(q, map[string]float64{"role_fit": 0.3})

	cfg := config.Default()
	cfg.TargetSummary = "ML systems"
	cfg.LLM.Provider = "anthropic"
	cfg.LLM.Model = "claude-opus-5-5"
	cfg.LLM.TriageModel = "claude-haiku-5-5"
	cfg.Decide.Escalate = &config.Escalate{Enabled: true}
	modelID := triageModelID(cfg)

	// Run 1: max_per_run = 0 -> both p1 and p2 are cap-suppressed; p2 must NOT inherit p1 in-run.
	pStub1 := &primaryStub{ans: primaryAns}
	f1 := &escFake{}
	esc1, _, _ := testEscalator(t, pStub1, f1, cfg.Decide.EscalateBelowP(), 0)
	r1 := &pipeline.Runner{
		Ledger:      l,
		Triager:     &jdtriage.Triager{D: esc1, TargetSummary: cfg.TargetSummary},
		SkipScoring: true,
		SkipExplain: true,
		Now:         func() time.Time { return t0.Add(time.Minute) },
		Funnel:      pipeline.Funnel{Cache: pipeline.NewReadCache(), ModelID: modelID},
	}
	for _, k := range []posting.Key{p1.Key, p2.Key} {
		if err := r1.Advance(ctx, k); err != nil {
			t.Fatal(err)
		}
	}
	if pStub1.calls.Load() != 2 || f1.calls.Load() != 0 {
		t.Fatalf("run 1: primary=%d escalate=%d, want 2, 0", pStub1.calls.Load(), f1.calls.Load())
	}
	for _, k := range []posting.Key{p1.Key, p2.Key} {
		rec, _ := l.Get(k)
		if rec.Annotations[ledger.AnnTriageEscalationCapped] != "true" {
			t.Fatalf("%s missing %s annotation: %v", k, ledger.AnnTriageEscalationCapped, rec.Annotations)
		}
		if rec.Annotations[pipeline.AnnTriageInheritedFrom] != "" {
			t.Fatalf("%s unexpectedly inherited: %v", k, rec.Annotations)
		}
	}

	// Run 2: fresh ReadCache seeded from ledger, now with max_per_run = 10 ->
	// ReadCache.seed must skip capped p1/p2 so p3 runs live escalation.
	pStub2 := &primaryStub{ans: primaryAns}
	f2 := &escFake{}
	esc2, _, _ := testEscalator(t, pStub2, f2, cfg.Decide.EscalateBelowP(), 10)
	r2 := &pipeline.Runner{
		Ledger:      l,
		Triager:     &jdtriage.Triager{D: esc2, TargetSummary: cfg.TargetSummary},
		SkipScoring: true,
		SkipExplain: true,
		Now:         func() time.Time { return t0.Add(2 * time.Minute) },
		Funnel:      pipeline.Funnel{Cache: pipeline.NewReadCache(), ModelID: modelID},
	}
	if err := r2.Advance(ctx, p3.Key); err != nil {
		t.Fatal(err)
	}
	if pStub2.calls.Load() != 1 || f2.calls.Load() != 1 {
		t.Fatalf("run 2: primary=%d escalate=%d, want 1, 1 (seed must skip capped records)", pStub2.calls.Load(), f2.calls.Load())
	}
	rec3, _ := l.Get(p3.Key)
	if rec3.Annotations[ledger.AnnTriageEscalationCapped] != "" || rec3.Annotations["triage.role_fit.shadow_backend"] != escalateName {
		t.Fatalf("run 2 record unexpected: %v", rec3.Annotations)
	}

	// Run 3: fresh ReadCache seeded from ledger -> p4 inherits the clean escalated reading from p3.
	pStub3 := &primaryStub{ans: primaryAns}
	f3 := &escFake{}
	esc3, _, _ := testEscalator(t, pStub3, f3, cfg.Decide.EscalateBelowP(), 10)
	r3 := &pipeline.Runner{
		Ledger:      l,
		Triager:     &jdtriage.Triager{D: esc3, TargetSummary: cfg.TargetSummary},
		SkipScoring: true,
		SkipExplain: true,
		Now:         func() time.Time { return t0.Add(3 * time.Minute) },
		Funnel: pipeline.Funnel{
			Cache:           pipeline.NewReadCache(),
			ModelID:         modelID,
			EscalateEnabled: true,
			EscalateBelowP:  cfg.Decide.EscalateBelowP(),
			EscalateModel:   esc3.model,
		},
	}
	if err := r3.Advance(ctx, p4.Key); err != nil {
		t.Fatal(err)
	}
	if pStub3.calls.Load() != 0 || f3.calls.Load() != 0 {
		t.Fatalf("run 3: primary=%d escalate=%d, want 0, 0 (should inherit from p3)", pStub3.calls.Load(), f3.calls.Load())
	}
	rec4, _ := l.Get(p4.Key)
	if rec4.Annotations[pipeline.AnnTriageInheritedFrom] != string(p3.Key) || rec4.Annotations["triage.role_fit.shadow_backend"] != escalateName {
		t.Fatalf("run 3 did not inherit escalated reading from p3: %v", rec4.Annotations)
	}
}
