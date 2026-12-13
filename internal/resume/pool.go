package resume

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"
)

// PoolWorker is a single DevPrism client managed by a Pool. *Client implements
// it.
type PoolWorker interface {
	Scorer
	Close() error
}

type toolsHasher interface {
	ToolsHash() string
}

// PoolConfig configures NewPool. Zero values take the documented defaults.
type PoolConfig struct {
	Client Config
	// MaxWorkers bounds the number of concurrent DevPrism processes. Values <= 0
	// default to 1.
	MaxWorkers int
	// RetryBackoff is how long a startup failure or repeated worker crash
	// suppresses further spawns. Zero disables cooldown.
	RetryBackoff time.Duration
	// Start overrides resume.Start when non-nil (for tests or wrappers).
	Start func(context.Context, Config) (PoolWorker, error)
	// Now overrides time.Now when non-nil (for tests).
	Now func() time.Time
}

// Pool is a bounded, lazily spawned pool of DevPrism worker processes. It
// implements Scorer by leasing one idle worker per Gap or Score call and
// returning it immediately when the call completes.
type Pool struct {
	cfg          Config
	maxWorkers   int
	retryBackoff time.Duration
	start        func(context.Context, Config) (PoolWorker, error)
	now          func() time.Time

	closeCtx    context.Context
	closeCancel context.CancelFunc

	mu         sync.Mutex
	spawnCond  *sync.Cond
	closed     bool
	idle       []PoolWorker
	active     map[PoolWorker]struct{}
	spawning   int
	pinnedHash string
	waiters    []chan PoolWorker

	// Backoff state shared across spawns.
	startErr    error
	failedAt    time.Time
	gone        bool
	restartedAt time.Time
}

var _ Scorer = (*Pool)(nil)

// NewPool creates a bounded DevPrism process pool. No subprocess is spawned
// until the first Gap or Score call.
func NewPool(cfg PoolConfig) *Pool {
	maxW := cfg.MaxWorkers
	if maxW <= 0 {
		maxW = 1
	}
	startFn := cfg.Start
	if startFn == nil {
		startFn = func(ctx context.Context, c Config) (PoolWorker, error) {
			return Start(ctx, c)
		}
	}
	nowFn := cfg.Now
	if nowFn == nil {
		nowFn = time.Now
	}
	cctx, ccancel := context.WithCancel(context.Background())
	p := &Pool{
		cfg:          cfg.Client,
		maxWorkers:   maxW,
		retryBackoff: cfg.RetryBackoff,
		start:        startFn,
		now:          nowFn,
		closeCtx:     cctx,
		closeCancel:  ccancel,
		active:       make(map[PoolWorker]struct{}, maxW),
		pinnedHash:   cfg.Client.PinnedToolsHash,
	}
	p.spawnCond = sync.NewCond(&p.mu)
	return p
}

// ToolsHash returns the pinned tool-list hash once known (either configured
// via PinnedToolsHash or observed from the first healthy worker).
func (p *Pool) ToolsHash() string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.pinnedHash
}

// Gap leases one worker, runs resume_gap_analysis, and returns the worker.
func (p *Pool) Gap(ctx context.Context, jd, personaID string) (Gap, error) {
	return p.GapWithOptions(ctx, jd, personaID, CallOptions{})
}

// GapWithOptions leases one worker, runs resume_gap_analysis with options, and returns the worker.
func (p *Pool) GapWithOptions(ctx context.Context, jd, personaID string, opts CallOptions) (Gap, error) {
	w, err := p.acquire(ctx)
	if err != nil {
		return Gap{}, err
	}
	var callErr error
	defer func() { p.release(ctx, w, callErr) }()
	var g Gap
	if opts != (CallOptions{}) {
		if ow, ok := w.(OptionsScorer); ok {
			g, err = ow.GapWithOptions(ctx, jd, personaID, opts)
			callErr = err
			return g, err
		}
	}
	g, err = w.Gap(ctx, jd, personaID)
	callErr = err
	return g, err
}

// Score leases one worker, runs resume_score_and_select, and returns the worker.
func (p *Pool) Score(ctx context.Context, jd, personaID string) (Score, error) {
	return p.ScoreWithOptions(ctx, jd, personaID, CallOptions{})
}

// ScoreWithOptions leases one worker, runs resume_score_and_select with options, and returns the worker.
func (p *Pool) ScoreWithOptions(ctx context.Context, jd, personaID string, opts CallOptions) (Score, error) {
	w, err := p.acquire(ctx)
	if err != nil {
		return Score{}, err
	}
	var callErr error
	defer func() { p.release(ctx, w, callErr) }()
	var sc Score
	if opts != (CallOptions{}) {
		if ow, ok := w.(OptionsScorer); ok {
			sc, err = ow.ScoreWithOptions(ctx, jd, personaID, opts)
			callErr = err
			return sc, err
		}
	}
	sc, err = w.Score(ctx, jd, personaID)
	callErr = err
	return sc, err
}

func (p *Pool) acquire(ctx context.Context) (PoolWorker, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	for {
		p.mu.Lock()
		if p.closed {
			p.mu.Unlock()
			return nil, ErrServerGone
		}
		if n := len(p.idle); n > 0 {
			w := p.idle[n-1]
			p.idle[n-1] = nil
			p.idle = p.idle[:n-1]
			p.active[w] = struct{}{}
			p.mu.Unlock()
			return w, nil
		}

		live := len(p.active) + p.spawning
		if live < p.maxWorkers {
			if err := p.spawnBlockedErrLocked(); err != nil {
				// If healthy workers are still active or spawning, wait for one
				// rather than failing while the pool still has live capacity.
				if live == 0 {
					p.mu.Unlock()
					return nil, err
				}
				// Fall through to wait for an active worker.
			} else {
				p.spawning++
				cfg := p.cfg
				if p.pinnedHash != "" {
					cfg.PinnedToolsHash = p.pinnedHash
				}
				p.mu.Unlock()
				return p.spawnWorker(ctx, cfg)
			}
		}

		// Pool is at ceiling (or spawn is backed off while healthy workers exist):
		// wait for a worker or freed slot, respecting ctx cancellation.
		ch := make(chan PoolWorker, 1)
		p.waiters = append(p.waiters, ch)
		p.mu.Unlock()

		select {
		case w := <-ch:
			if w != nil {
				return w, nil
			}
			// Woken by Close, eviction, or failed spawn; loop and re-check.
		case <-ctx.Done():
			p.mu.Lock()
			select {
			case w := <-ch:
				if w != nil {
					p.returnIdleLocked(w)
				}
			default:
				p.removeWaiterLocked(ch)
			}
			p.mu.Unlock()
			return nil, ctx.Err()
		}
	}
}

func (p *Pool) spawnBlockedErrLocked() error {
	if p.retryBackoff <= 0 {
		return nil
	}
	now := p.now()
	if p.startErr != nil && now.Sub(p.failedAt) < p.retryBackoff {
		return p.startErr
	}
	if p.gone && !p.restartedAt.IsZero() && now.Sub(p.restartedAt) < p.retryBackoff {
		return ErrServerGone
	}
	return nil
}

func (p *Pool) spawnWorker(ctx context.Context, cfg Config) (PoolWorker, error) {
	startCtx, cancel := context.WithCancel(ctx)
	stop := context.AfterFunc(p.closeCtx, cancel)
	w, err := p.start(startCtx, cfg)
	stop()
	cancel()

	if err != nil {
		p.mu.Lock()
		p.spawning--
		if p.spawning == 0 {
			p.spawnCond.Broadcast()
		}
		if p.closed {
			p.mu.Unlock()
			return nil, ErrServerGone
		}
		if ctx.Err() == nil && p.retryBackoff > 0 {
			p.startErr = err
			p.failedAt = p.now()
			// Wake all waiters so they observe the backoff error if no live workers remain.
			p.wakeAllWaitersLocked()
		} else {
			p.wakeOneWaiterLocked()
		}
		p.mu.Unlock()
		return nil, err
	}

	// Verify or pin the tool-list hash under lock.
	var hash string
	if h, ok := w.(toolsHasher); ok {
		hash = h.ToolsHash()
	}

	p.mu.Lock()
	if p.closed {
		p.mu.Unlock()
		_ = w.Close()
		p.mu.Lock()
		p.spawning--
		if p.spawning == 0 {
			p.spawnCond.Broadcast()
		}
		p.mu.Unlock()
		return nil, ErrServerGone
	}

	if p.pinnedHash != "" && hash != "" && hash != p.pinnedHash {
		mismatchErr := fmt.Errorf("%w: pinned %s, server reports %s", ErrToolsChanged, p.pinnedHash, hash)
		p.mu.Unlock()
		_ = w.Close()
		p.mu.Lock()
		p.spawning--
		if p.spawning == 0 {
			p.spawnCond.Broadcast()
		}
		if p.retryBackoff > 0 {
			p.startErr = mismatchErr
			p.failedAt = p.now()
			p.wakeAllWaitersLocked()
		} else {
			p.wakeOneWaiterLocked()
		}
		p.mu.Unlock()
		return nil, mismatchErr
	}
	if p.pinnedHash == "" && hash != "" {
		p.pinnedHash = hash
	}

	p.spawning--
	if p.spawning == 0 {
		p.spawnCond.Broadcast()
	}
	p.startErr = nil
	if p.gone {
		p.gone = false
		p.restartedAt = p.now()
	}
	p.active[w] = struct{}{}
	p.mu.Unlock()
	return w, nil
}

func (p *Pool) release(ctx context.Context, w PoolWorker, callErr error) {
	isGone := callErr != nil && ctx.Err() == nil && errors.Is(callErr, ErrServerGone)

	p.mu.Lock()
	if _, ok := p.active[w]; !ok {
		// Already removed and closed by Close().
		p.mu.Unlock()
		return
	}
	if isGone {
		delete(p.active, w)
		p.gone = true
		p.wakeOneWaiterLocked()
		p.mu.Unlock()
		_ = w.Close() // process is already gone; reap outside lock
		return
	}
	p.returnIdleLocked(w)
	p.mu.Unlock()
}

// returnIdleLocked hands an active healthy worker to the next waiter, or puts
// it back in the idle slice. Caller must hold p.mu.
func (p *Pool) returnIdleLocked(w PoolWorker) {
	if _, ok := p.active[w]; !ok {
		return
	}
	if len(p.waiters) > 0 {
		ch := p.waiters[0]
		p.waiters[0] = nil
		p.waiters = p.waiters[1:]
		// w remains in p.active; ownership transfers to the waiter.
		ch <- w
		return
	}
	delete(p.active, w)
	p.idle = append(p.idle, w)
}

func (p *Pool) wakeOneWaiterLocked() {
	if len(p.waiters) == 0 {
		return
	}
	ch := p.waiters[0]
	p.waiters[0] = nil
	p.waiters = p.waiters[1:]
	ch <- nil
}

func (p *Pool) wakeAllWaitersLocked() {
	for i, ch := range p.waiters {
		ch <- nil
		p.waiters[i] = nil
	}
	p.waiters = nil
}

func (p *Pool) removeWaiterLocked(target chan PoolWorker) {
	for i, ch := range p.waiters {
		if ch == target {
			copy(p.waiters[i:], p.waiters[i+1:])
			p.waiters[len(p.waiters)-1] = nil
			p.waiters = p.waiters[:len(p.waiters)-1]
			return
		}
	}
}

// Close terminates every idle and active DevPrism worker process and cancels
// any in-flight spawns. Safe to call more than once.
func (p *Pool) Close() error {
	p.mu.Lock()
	if p.closed {
		p.mu.Unlock()
		return nil
	}
	p.closed = true
	p.closeCancel()
	p.wakeAllWaitersLocked()

	toClose := make([]PoolWorker, 0, len(p.idle)+len(p.active))
	toClose = append(toClose, p.idle...)
	p.idle = nil
	for w := range p.active {
		toClose = append(toClose, w)
		delete(p.active, w)
	}
	for p.spawning > 0 {
		p.spawnCond.Wait()
	}
	p.mu.Unlock()

	if len(toClose) == 0 {
		return nil
	}
	if len(toClose) == 1 {
		return toClose[0].Close()
	}
	var (
		wg   sync.WaitGroup
		emu  sync.Mutex
		errs []error
	)
	for _, w := range toClose {
		wg.Add(1)
		go func(worker PoolWorker) {
			defer wg.Done()
			if err := worker.Close(); err != nil {
				emu.Lock()
				errs = append(errs, err)
				emu.Unlock()
			}
		}(w)
	}
	wg.Wait()
	return errors.Join(errs...)
}
