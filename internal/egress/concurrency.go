package egress

import (
	"context"
	"errors"
	"net"
	"sync"
)

const (
	// defaultInitHostConcurrency is the starting in-flight limit for each host.
	defaultInitHostConcurrency = 2
	// defaultMaxHostConcurrency is the default AIMD ceiling per host.
	defaultMaxHostConcurrency = 8
	// maxMaxHostConcurrency bounds Config.MaxHostConcurrency.
	maxMaxHostConcurrency = 32
	// defaultConcurrencyRampStreak is the default number of consecutive HTTP 2xx
	// responses required to increase a host's concurrency limit by 1.
	defaultConcurrencyRampStreak = 4
	// maxConcurrencyRampStreak bounds Config.ConcurrencyRampStreak.
	maxConcurrencyRampStreak = 100
	// maxConcurrencyHosts bounds per-host AIMD entries retained in memory.
	maxConcurrencyHosts = 256
)

type maxHostConcurrencyKey struct{}

// WithMaxHostConcurrency returns a context that clamps the effective per-host
// concurrency limit for requests made with ctx to at most n (when n >= 1).
// It never raises a host's adaptive concurrency window above its current limit.
func WithMaxHostConcurrency(ctx context.Context, n int) context.Context {
	if n < 1 {
		n = 1
	}
	if prev, ok := ctx.Value(maxHostConcurrencyKey{}).(int); ok && prev > 0 && prev <= n {
		return ctx
	}
	return context.WithValue(ctx, maxHostConcurrencyKey{}, n)
}

func maxHostConcurrencyFromContext(ctx context.Context) int {
	if ctx == nil {
		return 0
	}
	n, _ := ctx.Value(maxHostConcurrencyKey{}).(int)
	return n
}

type hostOutcome int

const (
	outcomeNeutral hostOutcome = iota
	outcomeSuccess
	outcomeBackoff
)

type hostWindow struct {
	limit    int
	inFlight int
	streak   int
	changed  chan struct{}
	lastUsed uint64
}

// hostLimiter enforces an AIMD per-host concurrency window bounded in memory.
type hostLimiter struct {
	initLimit  int
	maxLimit   int
	rampStreak int
	maxHosts   int

	mu    sync.Mutex
	seq   uint64
	hosts map[string]*hostWindow
}

func newHostLimiter(initLimit, maxLimit, rampStreak, maxHosts int) *hostLimiter {
	if maxLimit < 1 {
		maxLimit = defaultMaxHostConcurrency
	}
	if initLimit < 1 {
		initLimit = defaultInitHostConcurrency
	}
	if initLimit > maxLimit {
		initLimit = maxLimit
	}
	if rampStreak < 1 {
		rampStreak = defaultConcurrencyRampStreak
	}
	if maxHosts < 1 {
		maxHosts = maxConcurrencyHosts
	}
	return &hostLimiter{
		initLimit:  initLimit,
		maxLimit:   maxLimit,
		rampStreak: rampStreak,
		maxHosts:   maxHosts,
		hosts:      map[string]*hostWindow{},
	}
}

func (l *hostLimiter) getOrCreateLocked(host string) *hostWindow {
	if w, ok := l.hosts[host]; ok {
		return w
	}
	if len(l.hosts) >= l.maxHosts {
		l.evictIdleLocked()
	}
	w := &hostWindow{limit: l.initLimit}
	l.hosts[host] = w
	return w
}

func (l *hostLimiter) evictIdleLocked() {
	var (
		victim   string
		minSeq   uint64
		hasFound bool
	)
	for h, w := range l.hosts {
		if w.inFlight > 0 || w.changed != nil {
			continue
		}
		if !hasFound || w.lastUsed < minSeq {
			victim = h
			minSeq = w.lastUsed
			hasFound = true
		}
	}
	if hasFound {
		delete(l.hosts, victim)
	}
}

func (l *hostLimiter) notifyLocked(w *hostWindow) {
	if w.changed != nil {
		close(w.changed)
		w.changed = nil
	}
}

// acquire waits for an in-flight permit for normalized host, respecting ctx and
// optional maxCap (when > 0). The returned release function is idempotent and
// must be called exactly once logically (guarded by sync.Once).
func (l *hostLimiter) acquire(ctx context.Context, host string, maxCap int) (func(hostOutcome), error) {
	for {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		l.mu.Lock()
		if err := ctx.Err(); err != nil {
			l.mu.Unlock()
			return nil, err
		}
		w := l.getOrCreateLocked(host)
		eff := w.limit
		clamped := maxCap > 0 && maxCap <= 1
		if maxCap > 0 && maxCap < eff {
			eff = maxCap
		}
		if w.inFlight < eff {
			w.inFlight++
			l.seq++
			w.lastUsed = l.seq
			l.mu.Unlock()
			var once sync.Once
			return func(outcome hostOutcome) {
				once.Do(func() {
					l.release(host, w, outcome, clamped)
				})
			}, nil
		}
		if w.changed == nil {
			w.changed = make(chan struct{})
		}
		ch := w.changed
		l.mu.Unlock()

		select {
		case <-ch:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
}

// clamp immediately drops host's adaptive concurrency window to 1.
func (l *hostLimiter) clamp(host string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	w := l.getOrCreateLocked(host)
	w.limit = 1
	w.streak = 0
	l.seq++
	w.lastUsed = l.seq
}

func (l *hostLimiter) release(host string, w *hostWindow, outcome hostOutcome, clamped bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if w.inFlight > 0 {
		w.inFlight--
	}
	l.seq++
	w.lastUsed = l.seq
	switch outcome {
	case outcomeBackoff:
		w.limit = 1
		w.streak = 0
	case outcomeSuccess:
		if !clamped && w.limit < l.maxLimit {
			w.streak++
			if w.streak >= l.rampStreak {
				w.limit++
				w.streak = 0
			}
		}
	}
	l.notifyLocked(w)
	if w.inFlight == 0 && len(l.hosts) > l.maxHosts {
		if cur, ok := l.hosts[host]; ok && cur == w {
			delete(l.hosts, host)
		}
	}
}

func (l *hostLimiter) limit(host string) int {
	l.mu.Lock()
	defer l.mu.Unlock()
	if w, ok := l.hosts[host]; ok {
		return w.limit
	}
	return l.initLimit
}

func (l *hostLimiter) inFlight(host string) int {
	l.mu.Lock()
	defer l.mu.Unlock()
	if w, ok := l.hosts[host]; ok {
		return w.inFlight
	}
	return 0
}

func (l *hostLimiter) hostCount() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return len(l.hosts)
}

func classifyStatus(code int) hostOutcome {
	switch {
	case code >= 200 && code < 300:
		return outcomeSuccess
	case code == 429 || code >= 500:
		return outcomeBackoff
	default:
		return outcomeNeutral
	}
}

func isTimeoutErr(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return true
	}
	var ne net.Error
	return errors.As(err, &ne) && ne.Timeout()
}

// ClampHost drops host's adaptive concurrency limit to 1 and resets its ramp
// streak. Safe for concurrent use.
func (c *Client) ClampHost(host string) {
	if c == nil || c.limiter == nil {
		return
	}
	if h := normHost(host); h != "" {
		c.limiter.clamp(h)
	}
}

// HostConcurrencyLimit returns the current adaptive concurrency limit for host.
func (c *Client) HostConcurrencyLimit(host string) int {
	if c == nil || c.limiter == nil {
		return 0
	}
	return c.limiter.limit(normHost(host))
}
