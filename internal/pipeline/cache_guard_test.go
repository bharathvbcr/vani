package pipeline

import (
	"context"
	"sync/atomic"
	"testing"

	"github.com/bharathvbcr/Vani/internal/ledger"
	"github.com/bharathvbcr/Vani/internal/posting"
	"github.com/bharathvbcr/decide"
)

type uncacheableTriager struct {
	calls       atomic.Int64
	uncacheable func(call int64) bool
	value       string
	prob        float64
}

func (u *uncacheableTriager) Triage(_ context.Context, _ posting.Posting) (decide.Answer, error) {
	n := u.calls.Add(1)
	val := u.value
	if val == "" {
		val = "strong_fit"
	}
	p := u.prob
	if p == 0 {
		p = 0.95
	}
	return decide.Answer{
		Backend:     "d1-ultra",
		Uncacheable: u.uncacheable != nil && u.uncacheable(n),
		Slots: map[string]decide.SlotReading{
			"role_fit": {
				Reading: decide.Answered,
				Value:   val,
				Jev:     &decide.JevCalib{Probability: p},
				Detail:  "backend=d1-ultra",
			},
		},
	}, nil
}

// When an answer is marked Uncacheable (e.g. escalation max_per_run exhausted),
// Runner.read skips ReadCache insertion in-run, writes triage.cache_skip, and a
// fresh ReadCache seeded from the ledger on a subsequent run does not inherit it.
func TestUncacheableAnswerSkipsReadCacheInRunAndAcrossRuns(t *testing.T) {
	const desc = "Build distributed inference infrastructure in Go and CUDA. Fully remote US."
	p1 := dupPost(t, "1", "Remote", desc)
	p2 := dupPost(t, "2", "Remote", desc)

	l := openLedger(t)
	reconcileFunnel(t, l, p1, p2)
	triager := &uncacheableTriager{
		uncacheable: func(call int64) bool { return call == 1 },
	}
	cache := NewReadCache()
	r := &Runner{
		Ledger:      l,
		Triager:     triager,
		SkipScoring: true,
		SkipExplain: true,
		Funnel:      Funnel{Cache: cache, ModelID: "m1"},
	}

	// 1st posting returns Uncacheable=true -> must not populate ReadCache and must write AnnTriageCacheSkip.
	if err := r.Advance(context.Background(), p1.Key); err != nil {
		t.Fatal(err)
	}
	rec1, _ := l.Get(p1.Key)
	if rec1.Annotations[ledger.AnnTriageCacheSkip] != "true" {
		t.Fatalf("expected %s=true on p1, got %q", ledger.AnnTriageCacheSkip, rec1.Annotations[ledger.AnnTriageCacheSkip])
	}

	// 2nd posting with identical text in the same run must NOT hit ReadCache (triager called again).
	if err := r.Advance(context.Background(), p2.Key); err != nil {
		t.Fatal(err)
	}
	if triager.calls.Load() != 2 {
		t.Fatalf("triager calls = %d, want 2 (p2 must not inherit p1's uncacheable answer)", triager.calls.Load())
	}
	rec2, _ := l.Get(p2.Key)
	if rec2.Annotations[ledger.AnnTriageInheritedFrom] != "" {
		t.Fatalf("p2 inherited from %q, want fresh triage", rec2.Annotations[ledger.AnnTriageInheritedFrom])
	}
	if rec2.Annotations[ledger.AnnTriageCacheSkip] != "" {
		t.Fatalf("p2 was cacheable, should not carry %s", ledger.AnnTriageCacheSkip)
	}

	// On a subsequent run, a fresh ReadCache seeded from a ledger whose only
	// triaged copy has triage.cache_skip=true must NOT inherit it.
	l2 := openLedger(t)
	pA := dupPost(t, "a", "Remote", desc)
	pB := dupPost(t, "b", "Remote", desc)
	reconcileFunnel(t, l2, pA, pB)
	t1 := &uncacheableTriager{uncacheable: func(int64) bool { return true }}
	r1 := &Runner{
		Ledger:      l2,
		Triager:     t1,
		SkipScoring: true,
		SkipExplain: true,
		Funnel:      Funnel{Cache: NewReadCache(), ModelID: "m1"},
	}
	if err := r1.Advance(context.Background(), pA.Key); err != nil {
		t.Fatal(err)
	}
	// New run with a brand-new ReadCache seeded from l2: pB must NOT inherit pA.
	t2 := &uncacheableTriager{}
	r2 := &Runner{
		Ledger:      l2,
		Triager:     t2,
		SkipScoring: true,
		SkipExplain: true,
		Funnel:      Funnel{Cache: NewReadCache(), ModelID: "m1"},
	}
	if err := r2.Advance(context.Background(), pB.Key); err != nil {
		t.Fatal(err)
	}
	if t2.calls.Load() != 1 {
		t.Fatalf("next-run triager calls = %d, want 1 (seeded cache must skip triage.cache_skip record)", t2.calls.Load())
	}
	recB, _ := l2.Get(pB.Key)
	if recB.Annotations[ledger.AnnTriageInheritedFrom] != "" {
		t.Fatalf("pB inherited from %q across runs, want fresh triage", recB.Annotations[ledger.AnnTriageInheritedFrom])
	}
}

// On a ReadCache hit for a drop candidate, Funnel.DropShadow still runs against
// the inherited primary answer without re-asking the primary backend or altering
// the drop decision.
func TestReadCacheHitStillRunsDropShadowWithoutAlteringDrop(t *testing.T) {
	const desc = "Enterprise sales account executive managing territory quotas. Fully remote."
	p1 := dupPost(t, "drop1", "Remote", desc)
	p2 := dupPost(t, "drop2", "Remote", desc)

	l := openLedger(t)
	reconcileFunnel(t, l, p1, p2)
	triager := &uncacheableTriager{value: "mismatch_domain", prob: 0.96}
	var dropShadowCalls atomic.Int64
	pol := DropPolicy{
		OpenRouter: "d1-ultra",
		Rules:      []DropRule{{Slot: "role_fit", Values: []string{"mismatch_domain"}, MinOpenRouterProb: 0.9}},
	}
	r := &Runner{
		Ledger:      l,
		Triager:     triager,
		Policy:      pol,
		SkipScoring: true,
		SkipExplain: true,
		Funnel: Funnel{
			Cache:   NewReadCache(),
			ModelID: "m1",
			DropShadow: func(_ context.Context, _ posting.Posting, ans decide.Answer) decide.Answer {
				dropShadowCalls.Add(1)
				ans.Shadow = map[string]decide.SlotReading{
					"role_fit": {
						Reading: decide.Answered,
						Value:   "strong_fit", // disagrees with primary mismatch_domain
						Detail:  TagShadowMode("backend=local-d3", "drop_candidates"),
					},
				}
				return ans
			},
		},
	}

	if err := r.Advance(context.Background(), p1.Key); err != nil {
		t.Fatal(err)
	}
	if err := r.Advance(context.Background(), p2.Key); err != nil {
		t.Fatal(err)
	}
	if triager.calls.Load() != 1 {
		t.Fatalf("primary triager calls = %d, want 1 (p2 should hit ReadCache)", triager.calls.Load())
	}
	if dropShadowCalls.Load() != 1 {
		t.Fatalf("DropShadow calls on ReadCache hit = %d, want 1", dropShadowCalls.Load())
	}
	rec2, _ := l.Get(p2.Key)
	if rec2.Status != posting.Dropped {
		t.Fatalf("p2 status = %s, want dropped (shadow disagreement must not alter drop)", rec2.Status)
	}
	if rec2.Annotations[ledger.AnnTriageInheritedFrom] != string(p1.Key) {
		t.Fatalf("p2 inherited_from = %q, want %q", rec2.Annotations[ledger.AnnTriageInheritedFrom], p1.Key)
	}
	pre := ledger.AnnTriagePrefix + "role_fit"
	if rec2.Annotations[pre+ledger.AnnTriageSuffixShadow] != "strong_fit" ||
		rec2.Annotations[pre+ledger.AnnTriageSuffixShadowBackend] != "local-d3" ||
		rec2.Annotations[pre+ledger.AnnTriageSuffixShadowMode] != "drop_candidates" ||
		rec2.Annotations[pre+ledger.AnnTriageSuffixDisagree] != "true" {
		t.Fatalf("p2 missing drop-candidate shadow annotations: %+v", rec2.Annotations)
	}
}
