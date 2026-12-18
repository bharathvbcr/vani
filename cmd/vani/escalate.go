package main

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/bharathvbcr/Manvi/manvi/llm"
	"github.com/bharathvbcr/Vani/internal/decide/jdtriage"
	"github.com/bharathvbcr/Vani/internal/decide/llmbackend"
	"github.com/bharathvbcr/Vani/internal/jobinsight"
	"github.com/bharathvbcr/Vani/internal/pipeline"
	"github.com/bharathvbcr/Vani/internal/posting"
	"github.com/bharathvbcr/decide"
)

// escalateName is the backend name escalated readings are recorded under:
// triage.<slot>.shadow_backend carries it. llmbackend.Config.Name refuses the
// names other backends answer under, so no other backend can claim it. The
// ranker owns the name (jobinsight.ShadowEscalate): it keys the confidence it
// gives an escalation's disagreement on it, so the two cannot drift.
const escalateName = jobinsight.ShadowEscalate

// escalateBackend is the escalation tier's backend: the Claude model
// llm.triage_model (llm.model when empty) behind errorLogged, so its calls,
// readings and errors land in the run's backend_stats under "escalate" and a
// dead tier trips the same breaker as any backend.
//
// It is built on p, the metered provider the triage fallback already uses, never
// a second w.provider(): that opens the day's budget ledger again, and two
// ledgers on one file would each bound only themselves. With one provider the
// llm daily_usd cap bounds every LLM token this run spends. It returns nil when
// decide.escalate is off.
func (w *wired) escalateBackend(p llm.Provider) (decide.Backend, error) {
	if !w.cfg.Decide.EscalateEnabled() {
		return nil, nil
	}
	lb, err := llmbackend.New(p, llmbackend.Config{Model: w.escalateModel(), Name: escalateName})
	if err != nil {
		return nil, fmt.Errorf("escalate backend: %w", err)
	}
	return logErrors(lb, w.warnf, w.backendErrs), nil
}

// escalating builds the run's post-cache escalator, or nil when decide.escalate
// is off or the LLM is disabled this run.
func (w *wired) escalating(esc decide.Backend) pipeline.Escalator {
	if !w.cfg.Decide.EscalateEnabled() {
		return nil
	}
	if esc == nil {
		msg := "decide.escalate is on but the llm is disabled this run; no slot is escalated"
		w.warnf("%s", msg)
		w.noteShadow(msg)
		return nil
	}
	e := newEscalator(nil, decide.NewRouter(esc), w.escalateModel(), w.cfg.Decide.EscalateBelowP(), w.cfg.Decide.EscalateMaxPerRun(), w.warnf)
	e.targetSummary = w.cfg.TargetSummary
	e.extraSlots = triageExtraSlots(w.cfg.Decide)
	return e
}

// escalateModel is the model the escalation tier asks: llm.triage_model, or
// llm.model when that is empty. One definition, so the backend asks the model
// the readings are tagged with.
func (w *wired) escalateModel() string { return w.cfg.LLM.EffectiveTriageModel() }

// escalator is the decide.Decider that measures a cheaper Claude tier against
// the primary's low-confidence readings (decide.escalate). MEASURE MODE: it only
// ever adds to Answer.Shadow, which decide/types.go defines as "informational
// and never authoritative: nothing may act on them, and DropPolicy must ignore
// them". The primary Slots, their decision-model calibration (the .p annotation) and the
// error return are the primary's, untouched; whatever goes wrong on the
// escalation side is recorded in the shadow reading and the backend meter, never
// in the answer.
//
// Which slots: those the primary chain Answered with a decision-model
// calibration whose probability is below belowP. An outage reading (Unavailable,
// Failed, NotAsked) is not a low-confidence answer, and the posting is read again
// on a later run; a slot the LLM answered itself carries no such calibration; Lappi readings
// carry a Lappi one. Neither is a candidate.
//
// DROPS AND RANKING: DropPolicy ignores Shadow, so escalation never changes what
// is dropped (Rule 7). The ranking does read it: where the primary's p is under
// below_p and this tier answered with a listed option, jobinsight.RankContext.SlotFor
// ranks the slot on the tier's value (backend "escalate"). That only orders.
// triageAnnotations still writes triage.<slot>.disagree=true whenever an
// Answered shadow value differs from the primary's, on purpose: `vani eval`'s
// Promotion report reads that key to measure the cheap tier against the primary.
// Postings triaged before escalation was on get the same readings from the
// backfill (escalatebackfill.go), which asks through askSlots and shares maxRun.
//
// decide.escalate and decide.shadow are exclusive in the config because both
// write Answer.Shadow for the same slots (one slot has one shadow reading).
//
// Bounds: maxPerRun slots per run (one escalator per run, so the counter resets
// with the run), and the escalate backend is on the metered provider, so the llm
// daily cap bounds the spend as well.
type escalator struct {
	primary decide.Decider
	// ask is a Router over the escalate backend alone. The Router, not the bare
	// backend, because it checks every value against the slot's options (Rule 7),
	// contains a panic, and tags each reading "backend=escalate", which is what
	// triageAnnotations reads shadow_backend from.
	ask decide.Decider
	// model is the model id ask's backend asks (escalateModel): each reading is
	// tagged with it (pipeline.TagModel), so the ledger records which model made
	// every shadow reading as triage.<slot>.shadow_model.
	model         string
	targetSummary string
	extraSlots    []decide.Slot
	belowP        float64
	maxRun        int64
	warnf         func(format string, a ...any)
	used          atomic.Int64 // slots reserved for escalation this run
	skipped       atomic.Int64 // candidate slots not escalated because maxRun was reached
	once          sync.Once    // prints the exhaustion line once
}

var (
	_ decide.Decider     = (*escalator)(nil)
	_ pipeline.Escalator = (*escalator)(nil)
)

func newEscalator(primary, ask decide.Decider, model string, belowP float64, maxPerRun int, warnf func(string, ...any)) *escalator {
	if warnf == nil {
		warnf = func(string, ...any) {}
	}
	return &escalator{primary: primary, ask: ask, model: model, belowP: belowP, maxRun: int64(maxPerRun), warnf: warnf}
}

// Escalated is how many slots this run has sent to the escalation tier.
func (e *escalator) Escalated() int64 { return e.used.Load() }

// Skipped is how many candidate slots this run left alone for lack of budget in
// max_per_run.
func (e *escalator) Skipped() int64 { return e.skipped.Load() }

// Decide implements decide.Decider.
func (e *escalator) Decide(ctx context.Context, q decide.Question) (decide.Answer, error) {
	if e.primary == nil {
		return decide.Answer{}, errors.New("escalator: no primary decider")
	}
	a, err := e.primary.Decide(ctx, q)
	if err != nil || ctx.Err() != nil {
		return a, err
	}
	return e.escalateQuestion(ctx, q, a), nil
}

// Escalate implements pipeline.Escalator: it runs the escalation tier over an
// already-obtained primary answer (either from ReadCache or a live triage) for
// any low-confidence triage slot missing a valid escalate shadow for e.model.
func (e *escalator) Escalate(ctx context.Context, p posting.Posting, a decide.Answer) decide.Answer {
	if ctx.Err() != nil {
		return a
	}
	var q decide.Question
	var built bool
	d := askFunc(func(_ context.Context, got decide.Question) (decide.Answer, error) {
		q, built = got, true
		return decide.Answer{}, nil
	})
	if _, err := (jdtriage.Triager{D: d, TargetSummary: e.targetSummary, ExtraSlots: e.extraSlots}).Triage(ctx, p); err != nil || !built {
		return a
	}
	return e.escalateQuestion(ctx, q, a)
}

func (e *escalator) escalateQuestion(ctx context.Context, q decide.Question, a decide.Answer) decide.Answer {
	if ctx.Err() != nil {
		return a
	}
	slots := e.reserve(e.candidates(q, a))
	if len(slots) == 0 {
		return a
	}
	got := e.askSlots(ctx, q, slots)

	// a is the primary's answer by value; its Slots map is shared and left
	// alone, and Shadow is copied before it is written.
	shadow := make(map[string]decide.SlotReading, len(a.Shadow)+len(slots))
	for name, rd := range a.Shadow {
		shadow[name] = rd
	}
	for name, rd := range got {
		shadow[name] = rd
	}
	a.Shadow = shadow
	return a
}

// askSlots asks the escalation tier slots of q (already reserved from max_per_run)
// and returns its reading of every one of them by name: a slot the tier left out
// reads Unavailable. It is the one way the tier is asked, for a posting being
// triaged (Decide) and for one already triaged (the backfill).
func (e *escalator) askSlots(ctx context.Context, q decide.Question, slots []decide.Slot) map[string]decide.SlotReading {
	sub := q
	sub.Slots = slots
	got := e.askSafely(ctx, sub)
	out := make(map[string]decide.SlotReading, len(slots))
	for _, s := range slots {
		rd, ok := got[s.Name]
		if !ok {
			rd = decide.SlotReading{Reading: decide.Unavailable, Detail: "missing_slot;backend=" + escalateName}
		}
		// Every reading, an outage too, names the model that was asked.
		rd.Detail = pipeline.TagModel(rd.Detail, e.model)
		out[s.Name] = rd
	}
	return out
}

// candidates are the triage slots of q whose primary reading is a calibrated
// answer under belowP and has no shadow reading yet, in q's slot order. Only
// jdtriage.IsTriageSlot slots (the four fixture slots plus domain_fit when
// attached) escalate: they are what `vani eval` measures for promotion, so an
// appended non-triage slot (the job category) would spend max_per_run on
// readings no report reads.
func (e *escalator) candidates(q decide.Question, a decide.Answer) []decide.Slot {
	var out []decide.Slot
	for _, s := range q.Slots {
		if !jdtriage.IsTriageSlot(s.Name) {
			continue
		}
		sr, ok := a.Slots[s.Name]
		if !ok || sr.Reading != decide.Answered || sr.Jev == nil {
			continue
		}
		// NaN fails the comparison and is not escalated: an unusable probability
		// is not a low one.
		if !(sr.Jev.Probability < e.belowP) {
			continue
		}
		if sh, has := a.Shadow[s.Name]; has && hasValidShadow(sh, e.model) {
			continue
		}
		out = append(out, s)
	}
	return out
}

// hasValidShadow reports whether sh already satisfies a slot's shadow reading
// and should not be re-escalated: non-escalation shadows are preserved, and an
// escalate shadow is valid only when it is a non-outage reading tagged with the
// active escalation model.
func hasValidShadow(sh decide.SlotReading, model string) bool {
	if shadowBackend(sh) != escalateName {
		return true
	}
	if sh.Reading == "" || sh.Reading == decide.Unavailable || sh.Reading == decide.NotAsked {
		return false
	}
	if model != "" && pipeline.SlotModel(sh) != model {
		return false
	}
	return true
}

func shadowBackend(sr decide.SlotReading) string {
	for _, part := range strings.Split(sr.Detail, ";") {
		if b, ok := strings.CutPrefix(strings.TrimSpace(part), "backend="); ok {
			return b
		}
	}
	return ""
}

// reserve takes up to len(slots) of the run's remaining max_per_run, atomically
// across the concurrent workers, and returns the slots it took. The rest are
// counted in Skipped.
func (e *escalator) reserve(slots []decide.Slot) []decide.Slot {
	if len(slots) == 0 {
		return nil
	}
	for {
		used := e.used.Load()
		room := e.maxRun - used
		if room <= 0 {
			e.skip(int64(len(slots)))
			return nil
		}
		n := min(int64(len(slots)), room)
		if e.used.CompareAndSwap(used, used+n) {
			if n < int64(len(slots)) {
				e.skip(int64(len(slots)) - n)
			}
			return slots[:n]
		}
	}
}

func (e *escalator) skip(n int64) {
	e.skipped.Add(n)
	e.once.Do(func() {
		e.warnf("escalate: max_per_run %d reached; further low-confidence slots are not escalated this run", e.maxRun)
	})
}

// askSafely asks the escalation tier and returns its readings by slot. Any
// failure (an error, a panic) reads Unavailable on every slot: the escalation
// side can never fail the posting.
func (e *escalator) askSafely(ctx context.Context, sub decide.Question) (readings map[string]decide.SlotReading) {
	fail := func(detail string) map[string]decide.SlotReading {
		m := make(map[string]decide.SlotReading, len(sub.Slots))
		for _, s := range sub.Slots {
			m[s.Name] = decide.SlotReading{Reading: decide.Unavailable, Detail: detail + ";backend=" + escalateName}
		}
		return m
	}
	defer func() {
		if recover() != nil {
			readings = fail("panic")
		}
	}()
	ans, err := e.ask.Decide(ctx, sub)
	if err != nil {
		return fail("error")
	}
	return ans.Slots
}
