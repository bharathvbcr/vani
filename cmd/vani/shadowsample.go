package main

import (
	"context"
	"fmt"
	"hash/fnv"
	"sync"
	"sync/atomic"
	"time"

	"github.com/bharathvbcr/Vani/internal/config"
	"github.com/bharathvbcr/Vani/internal/decide/jdtriage"
	"github.com/bharathvbcr/Vani/internal/pipeline"
	"github.com/bharathvbcr/Vani/internal/posting"
	"github.com/bharathvbcr/decide"
)

const (
	// defaultShadowQueueSize bounds how many sampled postings may wait for the
	// shadow worker pool so a stalled local server cannot exhaust memory.
	defaultShadowQueueSize = 256
	// defaultShadowDrainTimeout bounds how long run shutdown waits for queued
	// shadow samples to finish draining before cancelling in-flight shadow calls.
	defaultShadowDrainTimeout = 30 * time.Second
)

type shadowJob struct {
	posting posting.Posting
	primary decide.Answer
}

// shadowQueue decouples uniform shadow sampling from primary triage. Hash-sampled
// postings enter a bounded channel after primary triage finishes and are drained
// asynchronously by a fixed pool of worker goroutines that record shadow readings
// onto the ledger without blocking primary triage or busy-skipping slow postings.
type shadowQueue struct {
	shadow       decide.Backend
	ask          *decide.Router // Router over shadow alone (Rule 7 checks, panic containment, backend tag)
	triager      *jdtriage.Triager
	runner       *pipeline.Runner
	every        int
	concurrency  int
	queueSize    int
	drainTimeout time.Duration
	warnf        func(string, ...any)

	jobs      chan shadowJob
	workerCtx context.Context
	cancel    context.CancelFunc

	mu        sync.Mutex
	started   bool
	closed    bool
	drainOnce sync.Once
	wg        sync.WaitGroup

	considered atomic.Int64 // triaged postings offered to the sampler
	enqueued   atomic.Int64 // sampled and accepted into the async queue
	completed  atomic.Int64 // drained and recorded onto the ledger
	dropped    atomic.Int64 // sampled but dropped because the bounded queue was full or closed
	timedOut   atomic.Int64 // queued postings not finished before shutdown drain timeout
	errors     atomic.Int64 // shadow calls or slots that errored/unavailable
}

func newShadowQueue(shadow decide.Backend, triager *jdtriage.Triager, runner *pipeline.Runner, every, concurrency, queueSize int, drainTimeout time.Duration, warnf func(string, ...any)) *shadowQueue {
	if concurrency <= 0 {
		concurrency = 2
	}
	if queueSize <= 0 {
		queueSize = defaultShadowQueueSize
	}
	if drainTimeout <= 0 {
		drainTimeout = defaultShadowDrainTimeout
	}
	if warnf == nil {
		warnf = func(string, ...any) {}
	}
	workerCtx, cancel := context.WithCancel(context.Background())
	return &shadowQueue{
		shadow:       shadow,
		ask:          decide.NewRouter(shadow),
		triager:      triager,
		runner:       runner,
		every:        max(every, 1),
		concurrency:  concurrency,
		queueSize:    queueSize,
		drainTimeout: drainTimeout,
		warnf:        warnf,
		jobs:         make(chan shadowJob, queueSize),
		workerCtx:    workerCtx,
		cancel:       cancel,
	}
}

// inSample reports whether recordID is in a one-in-every sample.
func inSample(recordID string, every int) bool {
	if every <= 1 {
		return true
	}
	h := fnv.New64a()
	_, _ = h.Write([]byte(recordID))
	return h.Sum64()%uint64(every) == 0
}

// Offer considers a freshly triaged posting for uniform shadow sampling. It
// never blocks primary triage: sampled postings enter the bounded async queue,
// and only overflow past queueSize (e.g. a stalled server) is dropped.
func (q *shadowQueue) Offer(p posting.Posting, primary decide.Answer) bool {
	q.considered.Add(1)
	if !inSample(string(p.Key), q.every) {
		return false
	}
	q.mu.Lock()
	if q.closed {
		q.mu.Unlock()
		q.dropped.Add(1)
		return false
	}
	if !q.started {
		q.started = true
		q.wg.Add(q.concurrency)
		for range q.concurrency {
			go q.runWorker()
		}
	}
	select {
	case q.jobs <- shadowJob{posting: p, primary: primary}:
		q.enqueued.Add(1)
		q.mu.Unlock()
		return true
	default:
		q.mu.Unlock()
		q.dropped.Add(1)
		return false
	}
}

func (q *shadowQueue) runWorker() {
	defer q.wg.Done()
	for job := range q.jobs {
		if q.workerCtx.Err() != nil {
			q.timedOut.Add(1)
			continue
		}
		q.processJob(job)
	}
}

func (q *shadowQueue) processJob(job shadowJob) {
	question, err := q.triager.Question(job.posting)
	if err != nil {
		q.errors.Add(1)
		return
	}
	if !q.shadow.Serves(question.Task) {
		return
	}
	got := q.askSafely(question)
	if q.workerCtx.Err() != nil {
		q.timedOut.Add(1)
		return
	}
	shadows := make(map[string]decide.SlotReading, len(question.Slots))
	hadErr := false
	for _, s := range question.Slots {
		rd, ok := got[s.Name]
		if !ok {
			rd = decide.SlotReading{Reading: decide.Unavailable, Detail: "missing_slot;backend=" + q.shadow.Name()}
			hadErr = true
		} else if rd.Reading == decide.Unavailable || rd.Reading == decide.Failed {
			hadErr = true
		}
		rd.Detail = pipeline.TagShadowMode(rd.Detail, config.ShadowModeSample)
		shadows[s.Name] = rd
	}
	if hadErr {
		q.errors.Add(1)
	}
	if _, err := q.runner.RecordAsyncShadow(q.workerCtx, job.posting, q.shadow.Name(), job.primary, shadows); err != nil {
		if q.workerCtx.Err() != nil {
			q.timedOut.Add(1)
		} else {
			q.errors.Add(1)
		}
		return
	}
	q.completed.Add(1)
}

func (q *shadowQueue) askSafely(question decide.Question) (readings map[string]decide.SlotReading) {
	fail := func(detail string) map[string]decide.SlotReading {
		m := make(map[string]decide.SlotReading, len(question.Slots))
		for _, s := range question.Slots {
			m[s.Name] = decide.SlotReading{Reading: decide.Unavailable, Detail: detail + ";backend=" + q.shadow.Name()}
		}
		return m
	}
	defer func() {
		if recover() != nil {
			readings = fail("panic")
		}
	}()
	ans, err := q.ask.Decide(q.workerCtx, question)
	if err != nil {
		return fail("error")
	}
	return ans.Slots
}

// Drain closes the queue and waits up to drainTimeout (or ctx cancellation) for
// queued shadow samples to finish draining onto the ledger. Safe to call
// multiple times; subsequent calls are no-ops.
func (q *shadowQueue) Drain(ctx context.Context) {
	q.drainOnce.Do(func() {
		q.mu.Lock()
		q.closed = true
		started := q.started
		close(q.jobs)
		q.mu.Unlock()

		if !started {
			q.cancel()
			return
		}

		done := make(chan struct{})
		go func() {
			q.wg.Wait()
			close(done)
		}()

		timer := time.NewTimer(q.drainTimeout)
		defer timer.Stop()

		select {
		case <-done:
			q.cancel()
		case <-timer.C:
			q.cancel()
			grace := time.NewTimer(250 * time.Millisecond)
			defer grace.Stop()
			select {
			case <-done:
			case <-grace.C:
			}
		case <-ctx.Done():
			q.cancel()
			grace := time.NewTimer(250 * time.Millisecond)
			defer grace.Stop()
			select {
			case <-done:
			case <-grace.C:
			}
		}
	})
}

// shadowInFlight is how many shadow calls may be out at once. A local
// llama-server serves its parallel setting (zero, llama.cpp's auto, and an
// endpoint Vani does not run are read as one), and one more call may wait
// behind those. Any other shadow is not limited here.
func shadowInFlight(d config.Decide) int {
	if d.Shadow != "local" || d.Local == nil {
		return 0
	}
	if s := d.Local.Server; s != nil && s.Parallel > 0 {
		return s.Parallel + 1
	}
	return 2
}

// attachShadowQueue wires an asynchronous bounded shadow worker queue onto r
// for uniform shadow sampling. A nil shadow leaves r unchanged.
func attachShadowQueue(r *pipeline.Runner, shadow decide.Backend, every, concurrency, queueSize int, drainTimeout time.Duration, warnf func(string, ...any)) *shadowQueue {
	if r == nil || shadow == nil {
		return nil
	}
	t, ok := r.Triager.(*jdtriage.Triager)
	if !ok || t == nil {
		return nil
	}
	sq := newShadowQueue(shadow, t, r, every, concurrency, queueSize, drainTimeout, warnf)
	r.Funnel.OnTriaged = func(p posting.Posting, ans decide.Answer) { sq.Offer(p, ans) }
	r.Funnel.DrainShadow = sq.Drain
	r.Funnel.ShadowSampler = sq
	return sq
}

func shadowQueueOf(r *pipeline.Runner) *shadowQueue {
	if r == nil {
		return nil
	}
	sq, _ := r.Funnel.ShadowSampler.(*shadowQueue)
	return sq
}

// wiredShadow returns the uniform shadow backend wired onto r, whether it runs
// via the async shadowQueue or directly on the router.
func wiredShadow(r *pipeline.Runner) decide.Backend {
	if sq := shadowQueueOf(r); sq != nil {
		return sq.shadow
	}
	if rt := routerOf(r); rt != nil {
		return rt.Shadow
	}
	return nil
}

// warnShadowNotes is what an advance phase says about the shadow after it ends:
// the failed calls and the sampled share. The run and the inbox poll both end
// with it, so a shadow that failed reads the same in either.
func (w *wired) warnShadowNotes(r *pipeline.Runner) {
	w.warnShadowErrors(r)
	w.warnShadowSample(r)
	errs, busy := shadowMissCounts(r)
	w.noteShadowMiss(errs, busy)
}

// warnShadowSample prints shadowSampleNote to the run's warnings when there is one.
func (w *wired) warnShadowSample(r *pipeline.Runner) {
	if note := shadowSampleNote(r); note != "" {
		w.warnf("%s", note)
	}
	if note := dropShadowNote(r); note != "" {
		w.warnf("%s", note)
	}
}

// shadowSampleNote says how much of the run the shadow read, or "" with no
// shadow sampler or nothing asked of it.
func shadowSampleNote(r *pipeline.Runner) string {
	sq := shadowQueueOf(r)
	if sq == nil {
		return ""
	}
	n := sq.considered.Load()
	if n == 0 {
		return ""
	}
	note := fmt.Sprintf("shadow %q: queued %d of %d posting(s) (one in %d sampled), completed %d",
		sq.shadow.Name(), sq.enqueued.Load(), n, sq.every, sq.completed.Load())
	if d := sq.dropped.Load(); d > 0 {
		note += fmt.Sprintf("; %d sampled posting(s) dropped (queue full)", d)
	}
	if to := sq.timedOut.Load(); to > 0 {
		note += fmt.Sprintf("; %d queued posting(s) timed out at shutdown", to)
	}
	return note
}
