package main

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/bharathvbcr/Vani/internal/config"
	"github.com/bharathvbcr/Vani/internal/decide/jdtriage"
	"github.com/bharathvbcr/Vani/internal/ledger"
	"github.com/bharathvbcr/Vani/internal/pipeline"
	"github.com/bharathvbcr/Vani/internal/posting"
	"github.com/bharathvbcr/decide"
)

// The sample is a pure function of the posting key: the same posting is in
// or out on every run, every=1 takes everything, and the rate is one in every.
func TestShadowSampleIsAStableOneInEvery(t *testing.T) {
	const n, every = 12000, 12
	in := 0
	for i := range n {
		k := fmt.Sprintf("gh:acme:%d", i)
		got := inSample(k, every)
		if got != inSample(k, every) {
			t.Fatalf("%s sampled differently on a second ask", k)
		}
		if got {
			in++
		}
		if !inSample(k, 1) || !inSample(k, 0) {
			t.Fatalf("%s not sampled with every <= 1", k)
		}
	}
	if lo, hi := n/every*8/10, n/every*12/10; in < lo || in > hi {
		t.Fatalf("%d of %d sampled at one in %d, want %d..%d", in, n, every, lo, hi)
	}
}

// A sampled posting enters the bounded async queue without blocking or
// busy-skipping slow postings; only overflow past queueSize is dropped.
func TestShadowQueueBoundsCapacityAndNeverBlocksPrimary(t *testing.T) {
	l := benchLedger(t, 4)
	block := make(chan struct{})
	slow := &blockingShadow{name: "local-slow", gate: block, started: make(chan struct{})}
	rt := decide.NewRouter(&sleepBackend{name: "d1-ultra"})
	r := &pipeline.Runner{Ledger: l, Triager: &jdtriage.Triager{D: rt}, SkipScoring: true, SkipExplain: true}
	// 1 worker, queue capacity 2: 1st job is picked up by the worker (or sits in
	// buffer), next jobs fill the buffer, excess is dropped without blocking.
	sq := attachShadowQueue(r, slow, 1, 1, 2, 50*time.Millisecond, nil)
	if sq == nil {
		t.Fatal("attachShadowQueue returned nil")
	}
	// Offer 1st posting and wait until the worker starts running it so the buffer is empty.
	all := l.All()
	ans := decide.Answer{Backend: "d1-ultra", Slots: map[string]decide.SlotReading{}}
	if !sq.Offer(all[0].Posting, ans) {
		t.Fatal("first sampled posting refused")
	}
	<-slow.started
	// Buffer has capacity 2: next two offers succeed immediately without blocking.
	if !sq.Offer(all[1].Posting, ans) || !sq.Offer(all[2].Posting, ans) {
		t.Fatal("queue refused postings while below capacity")
	}
	// Buffer is now full (1 in flight + 2 buffered): 4th offer is dropped immediately.
	if sq.Offer(all[3].Posting, ans) {
		t.Fatal("queue accepted posting past bounded capacity")
	}
	if sq.enqueued.Load() != 3 || sq.dropped.Load() != 1 || sq.considered.Load() != 4 {
		t.Fatalf("enqueued=%d dropped=%d considered=%d, want 3/1/4", sq.enqueued.Load(), sq.dropped.Load(), sq.considered.Load())
	}
	close(block)
	sq.Drain(context.Background())
	if sq.completed.Load() != 3 || sq.timedOut.Load() != 0 {
		t.Fatalf("completed=%d timedOut=%d, want 3/0", sq.completed.Load(), sq.timedOut.Load())
	}
}

// A stalled shadow server does not hang shutdown: Drain cancels in-flight
// shadow calls after drainTimeout and returns promptly.
func TestShadowQueueDrainTimeoutBoundsShutdown(t *testing.T) {
	l := benchLedger(t, 2)
	slow := &blockingShadow{name: "local-stalled", gate: make(chan struct{}), started: make(chan struct{})}
	rt := decide.NewRouter(&sleepBackend{name: "d1-ultra"})
	r := &pipeline.Runner{Ledger: l, Triager: &jdtriage.Triager{D: rt}, SkipScoring: true, SkipExplain: true}
	sq := attachShadowQueue(r, slow, 1, 1, 4, 40*time.Millisecond, nil)
	all := l.All()
	ans := decide.Answer{Backend: "d1-ultra", Slots: map[string]decide.SlotReading{}}
	sq.Offer(all[0].Posting, ans)
	sq.Offer(all[1].Posting, ans)
	<-slow.started

	start := time.Now()
	sq.Drain(context.Background())
	elapsed := time.Since(start)
	if elapsed > 2*time.Second {
		t.Fatalf("Drain took %v, want bounded by drainTimeout", elapsed)
	}
	if sq.completed.Load() != 0 || sq.timedOut.Load() == 0 {
		t.Fatalf("completed=%d timedOut=%d, want 0 completed and >=1 timedOut", sq.completed.Load(), sq.timedOut.Load())
	}
}

type blockingShadow struct {
	name    string
	gate    chan struct{}
	once    sync.Once
	started chan struct{}
}

func (b *blockingShadow) Name() string       { return b.name }
func (b *blockingShadow) Serves(string) bool { return true }
func (b *blockingShadow) Decide(ctx context.Context, q decide.Question) (decide.Answer, error) {
	b.once.Do(func() {
		if b.started != nil {
			close(b.started)
		}
	})
	select {
	case <-b.gate:
	case <-ctx.Done():
		return decide.Answer{}, ctx.Err()
	}
	a := decide.Answer{Backend: b.name, Slots: map[string]decide.SlotReading{}}
	for _, s := range q.Slots {
		a.Slots[s.Name] = decide.SlotReading{Reading: decide.Answered, Value: s.Options[0]}
	}
	return a, nil
}

func TestShadowInFlight(t *testing.T) {
	for _, tc := range []struct {
		name string
		d    config.Decide
		want int
	}{
		{"no shadow", config.Decide{}, 0},
		{"openrouter shadow", config.Decide{Shadow: "openrouter"}, 0},
		{"lappi shadow", config.Decide{Shadow: "lappi"}, 0},
		{"local endpoint", config.Decide{Shadow: "local", Local: &config.Local{Endpoint: "http://127.0.0.1:1"}}, 2},
		{"local server auto", config.Decide{Shadow: "local", Local: &config.Local{Server: &config.LocalServer{}}}, 2},
		{"local server parallel 3", config.Decide{Shadow: "local", Local: &config.Local{Server: &config.LocalServer{Parallel: 3}}}, 4},
		{"local configured, another shadow", config.Decide{Shadow: "openrouter", Local: &config.Local{Endpoint: "http://127.0.0.1:1"}}, 0},
	} {
		if got := shadowInFlight(tc.d); got != tc.want {
			t.Errorf("%s: %d, want %d", tc.name, got, tc.want)
		}
	}
}

// triageView is what a decision consists of: status and every non-shadow
// triage annotation.
func triageView(l *eventLedger) map[posting.Key]string {
	out := map[posting.Key]string{}
	for _, r := range l.All() {
		var b strings.Builder
		b.WriteString(string(r.Status))
		for _, k := range slices.Sorted(maps.Keys(r.Annotations)) {
			if strings.Contains(k, ".shadow") || strings.HasSuffix(k, ".disagree") {
				continue
			}
			fmt.Fprintf(&b, "|%s=%s", k, r.Annotations[k])
		}
		out[r.Key] = b.String()
	}
	return out
}

// A run with the async shadow queue makes exactly the decisions a run without a
// shadow makes. Every sampled posting completes asynchronously without
// busy-skipping slow postings and carries the shadow's readings tagged with its
// name and shadow_mode=sample; every other posting carries none.
func TestAsyncShadowQueueChangesNoDecisionAndCompletesSlowSampledPostings(t *testing.T) {
	const n, every = 96, 4
	run := func(shadow bool) (*eventLedger, *pipeline.Runner) {
		l := benchLedger(t, n)
		rt := decide.NewRouter(&sleepBackend{name: "d1-ultra", delay: 200 * time.Microsecond})
		r := &pipeline.Runner{Ledger: l, Triager: &jdtriage.Triager{D: rt}, SkipScoring: true, SkipExplain: true}
		if shadow {
			// The shadow disagrees on every slot, so a leak into the decision shows.
			sh := &disagreeing{sleepBackend{name: "local-vllm-d3-mini-combined", delay: 2 * time.Millisecond, serial: true}}
			attachShadowQueue(r, sh, every, 1, defaultShadowQueueSize, 10*time.Second, nil)
		}
		if _, err := advanceAll(context.Background(), l.All(), nil, n, 4, nil, r.Advance, func(string, ...any) {}); err != nil {
			t.Fatal(err)
		}
		if r.Funnel.DrainShadow != nil {
			r.Funnel.DrainShadow(context.Background())
		}
		return l, r
	}
	plain, _ := run(false)
	queued, r := run(true)
	if a, b := triageView(plain), triageView(queued); !maps.Equal(a, b) {
		for k := range a {
			if a[k] != b[k] {
				t.Fatalf("%s decided differently with the shadow:\n without %s\n with    %s", k, a[k], b[k])
			}
		}
		t.Fatal("decisions differ")
	}
	sq := shadowQueueOf(r)
	shadowed := 0
	for _, rec := range queued.All() {
		readings := 0
		for _, s := range jdtriage.Slots {
			pre := ledger.AnnTriagePrefix + s.Name
			if rec.Annotations[pre+ledger.AnnTriageSuffixShadowReading] != "" {
				readings++
				if got := rec.Annotations[pre+ledger.AnnTriageSuffixShadowBackend]; got != "local-vllm-d3-mini-combined" {
					t.Fatalf("%s shadow backend %q", rec.Key, got)
				}
				if got := rec.Annotations[pre+ledger.AnnTriageSuffixShadowMode]; got != config.ShadowModeSample {
					t.Fatalf("%s shadow mode %q, want %q", rec.Key, got, config.ShadowModeSample)
				}
			}
		}
		switch {
		case readings == len(jdtriage.Slots):
			shadowed++
			if !inSample(string(rec.Key), every) {
				t.Fatalf("%s shadowed but not in the sample", rec.Key)
			}
		case readings != 0:
			t.Fatalf("%s has %d of %d shadow readings", rec.Key, readings, len(jdtriage.Slots))
		}
	}
	wantSampled := int64(countSampled(n, every))
	if int64(shadowed) != wantSampled || sq.completed.Load() != wantSampled || sq.enqueued.Load() != wantSampled || sq.dropped.Load() != 0 || sq.considered.Load() != n {
		t.Fatalf("shadowed %d, queue considered %d enqueued %d completed %d dropped %d, want sample %d",
			shadowed, sq.considered.Load(), sq.enqueued.Load(), sq.completed.Load(), sq.dropped.Load(), wantSampled)
	}
	if shadowed == 0 {
		t.Fatal("no posting was shadowed")
	}
	note := shadowSampleNote(r)
	if !strings.Contains(note, fmt.Sprintf("queued %d of %d posting(s) (one in %d sampled), completed %d", shadowed, n, every, shadowed)) {
		t.Fatalf("note %q", note)
	}
}

func countSampled(n, every int) int {
	c := 0
	for i := range n {
		if inSample(fmt.Sprintf("gh:acme:%03d", i), every) {
			c++
		}
	}
	return c
}

// disagreeing answers every slot with its last option.
type disagreeing struct{ sleepBackend }

func (d *disagreeing) Decide(ctx context.Context, q decide.Question) (decide.Answer, error) {
	a, err := d.sleepBackend.Decide(ctx, q)
	for _, s := range q.Slots {
		a.Slots[s.Name] = decide.SlotReading{Reading: decide.Answered, Value: s.Options[len(s.Options)-1]}
	}
	return a, err
}

func TestShadowSampleNoteWithoutAQueue(t *testing.T) {
	if shadowSampleNote(nil) != "" || shadowSampleNote(&pipeline.Runner{}) != "" {
		t.Fatal("note without a router")
	}
	rt := decide.NewRouter(shadowTestPrimary{})
	r := &pipeline.Runner{Triager: &jdtriage.Triager{D: rt}}
	if shadowSampleNote(r) != "" {
		t.Fatal("note without a shadow")
	}
	if attachShadowQueue(r, nil, 12, 1, 16, time.Second, nil) != nil || shadowQueueOf(r) != nil {
		t.Fatal("attached a queue with no shadow")
	}
	attachShadowQueue(r, shadowTestPrimary{}, 12, 1, 16, time.Second, nil)
	if shadowSampleNote(r) != "" {
		t.Fatal("note before any posting was offered")
	}
}
