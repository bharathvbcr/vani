package srcutil

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/bharathvbcr/Vani/internal/egress"
)

// A host that answers 429 to everything (an IP block, a long rate limit) would
// otherwise be asked again, with a full retry budget, by every board that uses
// it and on every run. HostThrottle is a run's memory of such hosts, seeded from
// the last run's and written back at the end (cooldownfile.go).
//
// Per host it is a small state machine:
//
//   - open: no memory of the host, or it has answered since. Requests go out
//     with the usual retries.
//   - probe: a request ended rate limited (this run), or the last run's
//     cooldown names the host. The next request is the probe: sent once, with
//     no retries. Requests that arrive while it is out wait for its answer.
//   - blocked: the probe of a host that was already in cooldown was answered
//     429 again, a cooldown's backoff window has not passed, or the host kept
//     answering 429 through the in-run probes below. No further request is sent
//     to the host this run; each one fails as rate limited at once, and says so.
//
// A host that is first rate limited in this run is not blocked for the rest of
// it, which would leave every later board on a shared host (a Greenhouse or
// Lever API serves hundreds) unread because of one 429. It cools: the probe
// waits out the server's Retry-After when the 429 gave one (a request is
// retried for at most maxRetryWait, so it is bounded by maxInRunCool), else
// inRunDefaultCool, charged to the board's and the run's retry budgets. A probe
// that is answered 429 again lengthens the wait (doubling, up to maxInRunCool)
// and, after maxInRunProbeFailures of them, blocks the host for the run. A host
// that asks for more than maxInRunCool is blocked at once. The probe is always
// one attempt, so a host that keeps refusing is asked at most
// maxInRunProbeFailures+1 more times, each after a longer wait.
//
// A 429 whose Retry-After asks for longer than maxInRunCool names when the host
// reopens (a daily quota: Himalayas answered Retry-After 22874 at 17:38Z, until
// midnight). That time is kept with the host's cooldown (HostCooldown.Until) and
// no request goes to the host before it, in this run or a later one, so a run
// does not spend its one probe on a host that has said when to come back. It is
// bounded by maxStatedQuiet (maxProbeGap) from the 429, whatever the header
// said, and is ignored when it is past or the clock was set back. Invariant: a
// host is always probed again within maxProbeGap of its last 429 (and of now),
// so a daily run always probes it: a bad clock, a corrupt file or an absurd or
// bogus header on a shared host (one Greenhouse or Ashby API serves hundreds of
// boards) can never leave it unread for longer. A 429
// with no Retry-After, or a short one, states nothing and keeps the schedule
// above.
//
// A 200 from the host reopens it and clears its cooldown. Nothing here touches
// a board's postings: a throttled board fails as it always did, only sooner.
//
// The memory is per host and says nothing about a posting, so a cooldown can
// never age or kill one.

const (
	// MaxCooldownRuns bounds how many consecutive rate-limited runs a host's
	// cooldown counts.
	MaxCooldownRuns = 99
	// maxThrottleHosts bounds the hosts remembered at once, in a run and on disk.
	maxThrottleHosts = 64
	// maxProbeGap is the longest backoff window: a host is probed at least this
	// often, so one that recovers is found again within it, and a daily run
	// always probes.
	maxProbeGap = 6 * time.Hour
	// probeGapBase is the window after a host's second consecutive rate-limited
	// run; it doubles with each further one up to maxProbeGap.
	probeGapBase = 15 * time.Minute

	// inRunDefaultCool is how long a host first rate limited in this run
	// cools when its 429 named no Retry-After; inRunMinCool is the shortest a
	// Retry-After is waited out (Retry-After: 0 is no reason to ask again at
	// once).
	inRunDefaultCool = 30 * time.Second
	inRunMinCool     = 5 * time.Second
	// maxInRunCool bounds one in-run cooldown. A host that asks for longer is
	// blocked for the run.
	maxInRunCool = 2 * time.Minute
	// maxInRunProbeFailures is how many probes of one in-run cooldown may be
	// answered 429 before the host is blocked for the run.
	maxInRunProbeFailures = 3
	// maxStatedQuiet bounds how long after a 429 a host's own Retry-After keeps
	// it unasked (HostCooldown.Until). A longer or absurd value is clamped to
	// it, never trusted. It is deliberately maxProbeGap, the longest backoff
	// window, so "a host is probed at least every maxProbeGap, and a daily run
	// always probes" still holds: a server's say-so never leaves a host unasked
	// longer than its own repeated 429s would.
	maxStatedQuiet = maxProbeGap
)

// probeGap is how long after its last rate-limited run a host with runs
// consecutive rate-limited runs is left alone. The first rate-limited run
// earns no window, so the next run always sends its one probe.
func probeGap(runs int) time.Duration {
	if runs <= 1 {
		return 0
	}
	if runs > 12 {
		return maxProbeGap
	}
	return min(probeGapBase<<(runs-2), maxProbeGap)
}

// HostCooldown is what one run leaves for the next about a throttled host.
type HostCooldown struct {
	// Runs is how many consecutive runs ended with the host rate limited.
	Runs int
	// Last is when the latest of them last saw a 429.
	Last time.Time
	// Until is when the host's latest 429 said it reopens (its Retry-After,
	// when longer than a run waits), at most maxStatedQuiet after Last; zero
	// when it named no such time. No request goes to the host before it.
	Until time.Time
}

// boundStated is a stated reopening time until, of a host last rate limited at
// last, as far as it may be trusted at at: zero when it is zero or past, when
// last is after at (the clock was set back, so the 429's age cannot be told),
// and never later than last+maxStatedQuiet (which, last not being after at, is
// also within maxStatedQuiet of at).
func boundStated(until, last, at time.Time) time.Time {
	if until.IsZero() || last.IsZero() || last.After(at) {
		return time.Time{}
	}
	if limit := last.Add(maxStatedQuiet); until.After(limit) {
		until = limit
	}
	if !until.After(at) {
		return time.Time{}
	}
	return until.UTC()
}

// statedUntil is the reopening time a 429 at at names: at plus its Retry-After
// (bounded by maxStatedQuiet) when that is longer than a run waits, else zero.
func statedUntil(at time.Time, rl *RateLimitedError) time.Time {
	if rl == nil || !rl.hasRA || rl.ra <= maxInRunCool {
		return time.Time{}
	}
	return at.Add(min(rl.ra, maxStatedQuiet)).UTC()
}

type throttleKey struct{}

type hostPhase int

const (
	hostOpen hostPhase = iota
	hostProbe
	hostBlocked
)

type hostEntry struct {
	phase hostPhase
	// epoch increments each time the entry returns to hostOpen, so a stale
	// non-probe 429 from an earlier open epoch cannot re-throttle a reopened
	// host.
	epoch uint64
	// prior and last are the cooldown loaded for the host (prior 0: none).
	prior int
	last  time.Time
	// until is the earliest a probe may go out: for a loaded cooldown, the end
	// of its backoff window; for an in-run one (cooling), the end of the wait.
	until time.Time
	// stated is the host's own reopening time (HostCooldown.Until): loaded, or
	// named by this run's latest 429; zero when none. It never moves until
	// except when a cooldown is loaded.
	stated time.Time
	// cooling is set when until is an in-run cooldown, which a request waits
	// out (within its budgets) instead of being refused. A loaded cooldown's
	// window is hours long and is never waited on.
	cooling bool
	// coolingWait is non-nil while one caller is waiting out the in-run
	// cooldown; other concurrent callers wait on it without spending their
	// retry budgets. It is closed when the wait ends, is abandoned, the host
	// blocks, or the host answers 200.
	coolingWait chan struct{}
	// coolingCancel cancels the derived sleep context of the active coolWait
	// leader when the host transitions to hostBlocked.
	coolingCancel context.CancelFunc
	// fails counts the in-run probes answered 429.
	fails int
	// probing is non-nil while the probe is out; it is closed when it is
	// answered or abandoned.
	probing chan struct{}
	// why is what a blocked host's requests fail with.
	why string
	// seen is the latest evidence of this run: 429 (limited) or a 200 (answered).
	seen      evidence
	limitedAt time.Time // when the latest 429 was seen
}

// admitTicket is returned by HostThrottle.admit and threaded back to
// limitedBy/inconclusive so HostThrottle can distinguish probes from non-probes
// and ignore stale non-probe 429s from an earlier open epoch.
type admitTicket struct {
	probeWhy string
	epoch    uint64
}

type evidence int

const (
	noEvidence evidence = iota
	sawLimit
	sawAnswer
)

var (
	closedCh      = func() chan struct{} { ch := make(chan struct{}); close(ch); return ch }()
	neverClosedCh = make(chan struct{})
)

type hostWatcher struct {
	ch   chan struct{}
	stop func() bool
}

// HostThrottle is the memory of throttled hosts and rate-limit families for one
// run. Hosts belonging to a registered RateFamily share one entry in families;
// all other hosts are tracked by lowercase hostname in hosts up to
// maxThrottleHosts. It is safe for concurrent use.
type HostThrottle struct {
	mu       sync.Mutex
	clock    func() time.Time
	hosts    map[string]*hostEntry
	families map[string]*hostEntry
	// watchers holds channels closed when an entry transitions to
	// hostBlocked, keyed by watchKey (the host, or its rate-limit family, so a
	// family's block wakes the watchers of every host in it). Entries are
	// removed on block or when the watcher's context ends.
	watchers map[string]map[*hostWatcher]struct{}
	// silent is the hosts whose request failed transiently again after its
	// transport retry (Transient, no answer twice): later requests to them are
	// sent once, with no transport retry, until one is answered. It says nothing
	// of a rate limit, so it never refuses or delays a request. Bounded by
	// maxThrottleHosts; past it a host keeps the usual retry.
	silent map[string]struct{}
}

// watchKey is the key host's throttle entry is kept under: its rate-limit
// family's (prefixed, so no host name can collide with it) or the host's own.
func watchKey(host string) string {
	host = strings.ToLower(host)
	if fam := RateFamily(host); fam != "" {
		return "family:" + fam
	}
	return host
}

// entryLocked returns the throttle entry for host, resolving registered
// rate-limit families before falling back to per-host state. Caller holds t.mu.
func (t *HostThrottle) entryLocked(host string) *hostEntry {
	host = strings.ToLower(host)
	if fam := RateFamily(host); fam != "" {
		return t.families[fam]
	}
	return t.hosts[host]
}

// getOrCreateLocked returns the throttle entry for host, creating one if
// absent. Family entries live in t.families and do not count toward
// maxThrottleHosts; non-family hosts return nil once t.hosts reaches
// maxThrottleHosts. Caller holds t.mu.
func (t *HostThrottle) getOrCreateLocked(host string) *hostEntry {
	host = strings.ToLower(host)
	if fam := RateFamily(host); fam != "" {
		e := t.families[fam]
		if e == nil {
			e = &hostEntry{}
			t.families[fam] = e
		}
		return e
	}
	e := t.hosts[host]
	if e == nil {
		if len(t.hosts) >= maxThrottleHosts {
			return nil // too many hosts to track: the rest keep the usual retries
		}
		e = &hostEntry{}
		t.hosts[host] = e
	}
	return e
}

// makeHostEntry builds a loaded hostEntry from a persisted cooldown at at.
func makeHostEntry(c HostCooldown, at time.Time) *hostEntry {
	e := &hostEntry{phase: hostProbe, prior: min(c.Runs, MaxCooldownRuns), last: c.Last}
	e.stated = boundStated(c.Until, c.Last, at)
	if !c.Last.After(at) {
		e.until = c.Last.Add(probeGap(e.prior))
		if e.stated.After(e.until) {
			e.until = e.stated
		}
	}
	return e
}

// NewHostThrottle returns a throttle seeded with the cooldowns of earlier runs
// (LoadCooldowns). clock reads the time and defaults to time.Now. A host's
// first probe is due at the later of its backoff window's end and the time its
// last 429 stated (boundStated). A cooldown stamped in the future (a clock set
// back) is probed at once, stated time or not, since the window it asks for
// cannot be told.
func NewHostThrottle(prior map[string]HostCooldown, clock func() time.Time) *HostThrottle {
	t := &HostThrottle{
		clock:    clock,
		hosts:    map[string]*hostEntry{},
		families: map[string]*hostEntry{},
	}
	if t.clock == nil {
		t.clock = func() time.Time { return now() }
	}
	at := t.clock()
	// First pass: load explicit family cooldown entries so they always take
	// precedence over any legacy per-tenant host records for the same family.
	for k, c := range prior {
		if c.Runs < 1 || !isKnownFamily(k) {
			continue
		}
		t.families[k] = makeHostEntry(c, at)
	}
	// Second pass: load non-family hosts (bounded by maxThrottleHosts) and
	// fold any legacy family-member hostnames into t.families.
	legacyFam := map[string]HostCooldown{}
	// legacyUntil is the latest unexpired stated reopening time among a
	// family's legacy records, whichever record's Last wins: a tenant that
	// named a time keeps it when a later-limited tenant named none.
	legacyUntil := map[string]time.Time{}
	for k, c := range prior {
		if c.Runs < 1 || isKnownFamily(k) {
			continue
		}
		if fam := RateFamily(k); fam != "" {
			if _, ok := t.families[fam]; ok {
				continue
			}
			if u := boundStated(c.Until, c.Last, at); u.After(legacyUntil[fam]) {
				legacyUntil[fam] = u
			}
			prev, seen := legacyFam[fam]
			if !seen || c.Last.After(prev.Last) || (c.Last.Equal(prev.Last) && c.Runs > prev.Runs) {
				legacyFam[fam] = c
			}
			continue
		}
		if len(t.hosts) >= maxThrottleHosts {
			continue
		}
		t.hosts[strings.ToLower(k)] = makeHostEntry(c, at)
	}
	for fam, c := range legacyFam {
		e := makeHostEntry(c, at)
		if u := legacyUntil[fam]; u.After(e.stated) {
			e.stated = u
			if u.After(e.until) {
				e.until = u
			}
		}
		t.families[fam] = e
	}
	return t
}

// WithHostThrottle returns ctx carrying t: requests made with it consult and
// feed t.
func WithHostThrottle(ctx context.Context, t *HostThrottle) context.Context {
	return context.WithValue(ctx, throttleKey{}, t)
}

// Cooldowns is what to leave for the next run: each host or family whose latest
// answer this run was a 429, counted once more than the run before; hosts and
// families the run never reached keep the cooldown they had; one that answered
// is dropped.
func (t *HostThrottle) Cooldowns() map[string]HostCooldown {
	t.mu.Lock()
	defer t.mu.Unlock()
	out := map[string]HostCooldown{}
	add := func(k string, e *hostEntry) {
		switch {
		case e.seen == sawLimit:
			out[k] = HostCooldown{Runs: min(e.prior+1, MaxCooldownRuns), Last: e.limitedAt, Until: e.stated}
		case e.seen == noEvidence && e.prior > 0:
			out[k] = HostCooldown{Runs: e.prior, Last: e.last, Until: e.stated}
		}
	}
	for h, e := range t.hosts {
		add(h, e)
	}
	for fam, e := range t.families {
		add(fam, e)
	}
	return out
}

// blockedWhy is what a blocked host's requests say: the host was probed once.
func (e *hostEntry) blockedWhy() string {
	if e.prior > 0 {
		return fmt.Sprintf("host in cooldown after %d rate-limited runs; probed once", min(e.prior+1, MaxCooldownRuns))
	}
	return "host rate limited earlier this run; probed once"
}

// coolFor is the in-run cooldown after the host's fails-th consecutive 429
// (0 for the first), and false when the host asked for more than a run waits.
// rl is the 429 that ended the request, nil when none is known.
func coolFor(rl *RateLimitedError, fails int) (time.Duration, bool) {
	base := inRunDefaultCool
	if rl != nil && rl.hasRA {
		base = max(rl.ra, inRunMinCool)
	}
	if base > maxInRunCool {
		return 0, false
	}
	return min(base<<min(fails, 8), maxInRunCool), true
}

// coolingWhy is what a request says when a loaded cooldown's window has not
// passed: the host's own time when that is what holds it.
func (e *hostEntry) coolingWhy() string {
	if !e.stated.IsZero() && !e.stated.Before(e.until) {
		return fmt.Sprintf("the host asked not to be asked before %s (its Retry-After); in cooldown after %d rate-limited runs, not probed until then", e.stated.UTC().Format("2006-01-02 15:04:05 UTC"), e.prior)
	}
	return fmt.Sprintf("host in cooldown after %d rate-limited runs; not probed until %s", e.prior, e.until.UTC().Format("2006-01-02 15:04 UTC"))
}

// refusal is the error of a request the host's memory refused: none was sent.
func refusal(host, method, path, why string) *RateLimitedError {
	return &RateLimitedError{Host: host, Method: method, Path: path, Why: why, noRequest: true,
		Status: &egress.StatusError{Code: http.StatusTooManyRequests, Method: method, Host: host}}
}

// HostBlocked returns the *RateLimitedError that a request to host would be
// refused with by ctx's HostThrottle, and nil when it would be sent: the host is
// open, a probe is due or out, or ctx carries no throttle. A host cooling in
// this run is waited for first (coolWait), so the caller then sends. It sends
// and reserves nothing, so a request made outside DoJSON (a robots.txt read)
// can keep the rule that a blocked host is asked for nothing more this run.
func HostBlocked(ctx context.Context, host, method, rawURL string) error {
	return admitHost(ctx, host, method, rawURL, false)
}

// AdmitHost is HostBlocked with probe awareness: it refuses blocked hosts and
// hosts inside a loaded cooldown window with *RateLimitedError, waits out
// in-run cooling within retry budgets, and waits on any active probe channel
// until the probe settles (exiting immediately on ctx.Done()). It sends and
// reserves nothing, making it the unified admission gate for non-DoJSON callers
// such as cached robots.txt reads and paced browser navigations.
func AdmitHost(ctx context.Context, host, method, rawURL string) error {
	return admitHost(ctx, host, method, rawURL, true)
}

func admitHost(ctx context.Context, host, method, rawURL string, waitProbe bool) error {
	t, _ := ctx.Value(throttleKey{}).(*HostThrottle)
	if t == nil {
		return nil
	}
	host = strings.ToLower(host)
	path := rawURL
	if u, err := url.Parse(rawURL); err == nil {
		path = u.Path
	}
	for {
		t.mu.Lock()
		e := t.entryLocked(host)
		switch {
		case e == nil || e.phase == hostOpen:
			t.mu.Unlock()
			return nil
		case e.phase == hostBlocked:
			why := e.why
			t.mu.Unlock()
			return refusal(host, method, path, why)
		case waitProbe && e.probing != nil:
			wait := e.probing
			t.mu.Unlock()
			if err := ctx.Err(); err != nil {
				return fmt.Errorf("sources: %s %s: waiting for the probe of %s: %w", method, path, host, err)
			}
			select {
			case <-wait:
				continue
			case <-ctx.Done():
				return fmt.Errorf("sources: %s %s: waiting for the probe of %s: %w", method, path, host, ctx.Err())
			}
		case e.probing == nil && e.cooling && t.clock().Before(e.until):
			if e.coolingWait != nil {
				wait := e.coolingWait
				t.mu.Unlock()
				select {
				case <-wait:
					continue
				case <-ctx.Done():
					return fmt.Errorf("sources: %s %s: waiting for %s to cool: %w", method, path, host, ctx.Err())
				}
			}
			// A host cooling in this run is waited for, as a request through
			// admit waits: a board that reads robots.txt first would otherwise
			// be refused here, never send the probe, and leave the host cooling
			// for every board after it. The next request through is the probe.
			wait, deadline := e.until.Sub(t.clock()), e.until
			ch := make(chan struct{})
			sleepCtx, cancelSleep := context.WithCancel(ctx)
			e.coolingWait = ch
			e.coolingCancel = cancelSleep
			t.mu.Unlock()
			if err := t.coolWait(ctx, sleepCtx, cancelSleep, host, method, path, e, wait, deadline, ch); err != nil {
				return err
			}
			continue
		case e.probing == nil && t.clock().Before(e.until):
			why := e.coolingWhy()
			t.mu.Unlock()
			return refusal(host, method, path, why)
		}
		t.mu.Unlock()
		return nil
	}
}

// WatchHost returns a channel that is closed when host enters hostBlocked in t
// (or is already closed if host is currently blocked). Watcher registration is
// automatically removed when ctx is canceled, leaking no goroutines or entries.
func (t *HostThrottle) WatchHost(ctx context.Context, host string) <-chan struct{} {
	if t == nil || host == "" {
		return neverClosedCh
	}
	host = strings.ToLower(host)
	key := watchKey(host)
	t.mu.Lock()
	defer t.mu.Unlock()
	if e := t.entryLocked(host); e != nil && e.phase == hostBlocked {
		return closedCh
	}
	if ctx.Err() != nil {
		return neverClosedCh
	}
	w := &hostWatcher{ch: make(chan struct{})}
	if t.watchers == nil {
		t.watchers = map[string]map[*hostWatcher]struct{}{}
	}
	ws := t.watchers[key]
	if ws == nil {
		ws = map[*hostWatcher]struct{}{}
		t.watchers[key] = ws
	}
	ws[w] = struct{}{}
	w.stop = context.AfterFunc(ctx, func() {
		t.removeWatcher(key, w)
	})
	return w.ch
}

// WatchHost returns a channel that is closed when host enters hostBlocked in
// ctx's HostThrottle, or a never-closing channel when ctx carries no throttle.
func WatchHost(ctx context.Context, host string) <-chan struct{} {
	t, _ := ctx.Value(throttleKey{}).(*HostThrottle)
	return t.WatchHost(ctx, host)
}

func (t *HostThrottle) removeWatcher(key string, w *hostWatcher) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if ws := t.watchers[key]; ws != nil {
		delete(ws, w)
		if len(ws) == 0 {
			delete(t.watchers, key)
		}
	}
}

// notifyBlockedLocked wakes the watchers of host's entry (every host of its
// rate-limit family when it has one). Caller holds t.mu.
func (t *HostThrottle) notifyBlockedLocked(host string) {
	key := watchKey(host)
	ws := t.watchers[key]
	if len(ws) == 0 {
		return
	}
	delete(t.watchers, key)
	for w := range ws {
		if w.stop != nil {
			w.stop()
		}
		close(w.ch)
	}
}

// blockLocked wakes all waiters (probing, coolWait leader and followers, and
// WatchHost watchers) when e transitions to hostBlocked. Caller holds t.mu.
func (t *HostThrottle) blockLocked(host string, e *hostEntry) {
	e.settle()
	if e.coolingCancel != nil {
		e.coolingCancel()
		e.coolingCancel = nil
	}
	if e.coolingWait != nil {
		close(e.coolingWait)
		e.coolingWait = nil
	}
	t.notifyBlockedLocked(host)
}

// coolWait waits out the in-run cooldown e had (until deadline, wait from now
// when the caller looked, with t.mu released), charged to ctx's retry budgets,
// and then opens the host to a probe: the next request through admit is it. A
// wait the budgets or ctx's deadline cannot cover is refused as rate limited
// without spending budget, and the host stays cooling; ctx ending ends the
// wait with its error. If a concurrent 429 blocks the host while sleeping,
// sleepCtx is canceled immediately and coolWait returns a rate-limit refusal.
// ch is the e.coolingWait channel the caller claimed; closing it wakes any
// concurrent callers waiting on the same cooldown.
func (t *HostThrottle) coolWait(ctx, sleepCtx context.Context, cancelSleep context.CancelFunc, host, method, path string, e *hostEntry, wait time.Duration, deadline time.Time, ch chan struct{}) error {
	waited := false
	defer func() {
		cancelSleep()
		t.mu.Lock()
		if waited {
			if cur := t.entryLocked(host); cur == e && e.until.Equal(deadline) {
				e.until = time.Time{} // waited: the next request through is the probe
			}
		}
		if e.coolingWait == ch {
			close(ch)
			e.coolingWait = nil
			e.coolingCancel = nil
		}
		t.mu.Unlock()
	}()
	if sleepCtx.Err() != nil && ctx.Err() == nil {
		t.mu.Lock()
		blocked, why := e.phase == hostBlocked, e.why
		t.mu.Unlock()
		if blocked {
			return refusal(host, method, path, why)
		}
		return nil
	}
	if dl, ok := ctx.Deadline(); ok {
		if rem := dl.Sub(now()); rem < wait {
			return refusal(host, method, path, fmt.Sprintf("host rate limited earlier this run; cooling for %s more, over the request's %s deadline", wait.Round(time.Second), max(rem, 0).Round(time.Second)))
		}
	}
	if ok, spent := spend(ctx, wait); !ok {
		return refusal(host, method, path, fmt.Sprintf("host rate limited earlier this run; cooling for %s more, and the %s's retry budget is spent", wait.Round(time.Second), spent))
	}
	if err := sleep(sleepCtx, wait); err != nil {
		if ctx.Err() == nil && sleepCtx.Err() != nil {
			t.mu.Lock()
			blocked, why := e.phase == hostBlocked, e.why
			t.mu.Unlock()
			if blocked {
				return refusal(host, method, path, why)
			}
			return nil
		}
		return fmt.Errorf("sources: %s %s: waiting for %s to cool: %w", method, path, host, err)
	}
	waited = true
	return nil
}

// admit decides whether a request to host may go out. A non-empty
// ticket.probeWhy says it is the host's probe; ticket.epoch records the entry's
// open epoch when admitted. An error is a *RateLimitedError for a request that
// must not be sent. It waits for a probe already out, ending with ctx.
func (t *HostThrottle) admit(ctx context.Context, host, method, rawURL string) (ticket admitTicket, err error) {
	path := rawURL
	if u, perr := url.Parse(rawURL); perr == nil {
		path = u.Path
	}
	refuse := func(why string) error { return refusal(host, method, path, why) }
	for {
		t.mu.Lock()
		e := t.entryLocked(host)
		if e == nil || e.phase == hostOpen {
			var epoch uint64
			if e != nil {
				epoch = e.epoch
			}
			t.mu.Unlock()
			return admitTicket{epoch: epoch}, nil
		}
		switch {
		case e.phase == hostBlocked:
			why := e.why
			t.mu.Unlock()
			return admitTicket{}, refuse(why)
		case e.probing != nil:
			wait := e.probing
			t.mu.Unlock()
			select {
			case <-wait:
				continue
			case <-ctx.Done():
				return admitTicket{}, fmt.Errorf("sources: %s %s: waiting for the probe of %s: %w", method, path, host, ctx.Err())
			}
		case e.cooling && t.clock().Before(e.until):
			if e.coolingWait != nil {
				wait := e.coolingWait
				t.mu.Unlock()
				select {
				case <-wait:
					continue
				case <-ctx.Done():
					return admitTicket{}, fmt.Errorf("sources: %s %s: waiting for %s to cool: %w", method, path, host, ctx.Err())
				}
			}
			// An in-run cooldown is short: wait it out, charged to the
			// retry budgets, and let this request be the probe. A request the
			// budgets cannot cover is refused and the host stays cooling.
			wait, deadline := e.until.Sub(t.clock()), e.until
			ch := make(chan struct{})
			sleepCtx, cancelSleep := context.WithCancel(ctx)
			e.coolingWait = ch
			e.coolingCancel = cancelSleep
			t.mu.Unlock()
			if err := t.coolWait(ctx, sleepCtx, cancelSleep, host, method, path, e, wait, deadline, ch); err != nil {
				return admitTicket{}, err
			}
			continue
		case t.clock().Before(e.until):
			e.phase = hostBlocked
			e.why = e.coolingWhy()
			t.blockLocked(host, e)
			why := e.why
			t.mu.Unlock()
			return admitTicket{}, refuse(why)
		}
		e.probing = make(chan struct{})
		why := e.blockedWhy()
		epoch := e.epoch
		t.mu.Unlock()
		return admitTicket{probeWhy: why, epoch: epoch}, nil
	}
}

// settle ends the probe of e, waking the requests that waited for it.
func (e *hostEntry) settle() {
	if e.probing != nil {
		close(e.probing)
		e.probing = nil
	}
}

// answered records a 200 from host: it is open again and its cooldown is gone.
func (t *HostThrottle) answered(host string) {
	host = strings.ToLower(host)
	t.mu.Lock()
	defer t.mu.Unlock()
	delete(t.silent, host)
	if e := t.entryLocked(host); e != nil {
		if e.phase != hostOpen {
			e.epoch++
		}
		e.settle()
		if e.coolingWait != nil {
			close(e.coolingWait)
			e.coolingWait = nil
			e.coolingCancel = nil
		}
		e.phase, e.seen, e.prior = hostOpen, sawAnswer, 0
		e.cooling, e.fails, e.until, e.stated = false, 0, time.Time{}, time.Time{}
	}
}

// markSilent records that host did not answer a request or its transport retry.
// heard records an HTTP answer from host that was not a 200 (a 404, a 500, a
// 429): the host is answering, so it is no longer silent. Unlike answered it
// leaves a rate-limit memory as it is.
func (t *HostThrottle) heard(host string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	delete(t.silent, host)
}

func (t *HostThrottle) markSilent(host string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if _, ok := t.silent[host]; ok || len(t.silent) >= maxThrottleHosts {
		return
	}
	if t.silent == nil {
		t.silent = map[string]struct{}{}
	}
	t.silent[host] = struct{}{}
}

// hostSilent reports whether ctx's throttle has host as one that did not answer
// a request and its retry earlier this run.
func hostSilent(ctx context.Context, host string) bool {
	t, _ := ctx.Value(throttleKey{}).(*HostThrottle)
	if t == nil {
		return false
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	_, ok := t.silent[host]
	return ok
}

// noteSilent is markSilent on ctx's throttle, if it carries one.
func noteSilent(ctx context.Context, host string) {
	if t, _ := ctx.Value(throttleKey{}).(*HostThrottle); t != nil {
		t.markSilent(host)
	}
}

// limited records a request to host that ended in a 429 after the retries the
// bounds allow. A host with no memory is now in the probe state; a probe that
// was answered 429 blocks the host for the rest of the run.
func (t *HostThrottle) limited(host string, probe bool) {
	var ticket admitTicket
	if probe {
		ticket.probeWhy = "probe"
	}
	t.limitedBy(host, ticket, nil)
}

// limitedBy is limited with the 429 that ended the request, whose Retry-After
// sets the host's in-run cooldown (coolFor). A host that was already in
// cooldown when this run began is not given one: it has been rate limited run
// after run, so a probe answered 429 blocks it for the run.
func (t *HostThrottle) limitedBy(host string, ticket admitTicket, rl *RateLimitedError) {
	t.mu.Lock()
	defer t.mu.Unlock()
	e := t.getOrCreateLocked(host)
	if e == nil {
		return // too many hosts to track: the rest keep the usual retries
	}
	probe := ticket.probeWhy != ""
	if !probe && ticket.epoch < e.epoch {
		return
	}
	at := t.clock()
	e.seen, e.limitedAt = sawLimit, at
	// A long Retry-After states when the host reopens, and the latest one is
	// the host's word. A 429 with none (or a short one) states nothing, so it
	// leaves a time an earlier 429 stated in place while that time is still
	// ahead: requests in flight together end in either order, and the one that
	// names no time must not erase the other's. Only a 200 withdraws it
	// (answered). Recorded for a host already in cooldown too, whose probe this
	// may be. The kept time is within maxStatedQuiet of its own 429, so of this
	// later one as well.
	if s := statedUntil(at, rl); !s.IsZero() {
		e.stated = s
	} else if !e.stated.After(at) {
		e.stated = time.Time{}
	}
	if probe {
		e.settle()
		e.cool(at, rl)
		if e.phase == hostBlocked {
			t.blockLocked(host, e)
		}
		return
	}
	switch e.phase {
	case hostOpen:
		e.phase = hostProbe
		e.until, e.cooling, e.fails = time.Time{}, false, 0
		e.cool(at, rl)
		if e.phase == hostBlocked {
			t.blockLocked(host, e)
		}
	case hostProbe:
		if rl != nil && rl.hasRA {
			d, ok := coolFor(rl, 0)
			if !ok {
				e.phase, e.cooling = hostBlocked, false
				e.why = e.blockedWhy()
				if e.prior == 0 {
					e.why = fmt.Sprintf("host asked to retry after %s, over the %s a run waits; probed once", rl.ra.Round(time.Second), maxInRunCool)
				}
				t.blockLocked(host, e)
			} else if e.cooling {
				if until := at.Add(d); until.After(e.until) {
					e.until = until
				}
			}
		}
	}
}

// cool sets the host's cooldown after a 429 at at: an in-run one, or the
// block for the rest of the run when the host was in cooldown before the run,
// asked for more than maxInRunCool, or has answered maxInRunProbeFailures
// probes with 429.
func (e *hostEntry) cool(at time.Time, rl *RateLimitedError) {
	d, ok := coolFor(rl, e.fails)
	switch {
	case e.prior > 0 || !ok || e.fails >= maxInRunProbeFailures:
		e.phase, e.cooling = hostBlocked, false
		e.why = e.blockedWhy()
		if e.prior == 0 && !ok {
			e.why = fmt.Sprintf("host asked to retry after %s, over the %s a run waits; probed once", rl.ra.Round(time.Second), maxInRunCool)
		}
	default:
		e.phase, e.cooling = hostProbe, true
		e.until = at.Add(d)
		e.fails++
	}
}

// inconclusive ends the probe of host, if probe says one was out, without a
// verdict (the request failed, was cancelled, or got a status that says nothing
// of a rate limit): the host stays in the probe state for the next request.
func (t *HostThrottle) inconclusive(host string, probe bool) {
	if !probe {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if e := t.entryLocked(host); e != nil {
		e.settle()
	}
}

// hostLimitedWhy reports whether ctx's throttle has host out of the open state,
// and what a request retrying on it should say.
func hostLimitedWhy(ctx context.Context, host string) (string, bool) {
	t, _ := ctx.Value(throttleKey{}).(*HostThrottle)
	if t == nil {
		return "", false
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	e := t.entryLocked(host)
	if e == nil || e.phase == hostOpen {
		return "", false
	}
	return "host rate limited earlier this run", true
}
