package page

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/bharathvbcr/Vani/internal/egress"
	"github.com/bharathvbcr/Vani/internal/sources/srcutil"
)

// MaxInterval is the longest per-host wait Paced accepts. One board makes up
// to MaxLinks+2 visits to its host in sequence within BoardTimeout (15 min):
// the robots.txt read, the listing and MaxLinks postings. A 10 s gap leaves
// those 52 visits 8.5 min of waiting, with room for the loads themselves. A
// longer gap would time large boards out.
const MaxInterval = 10 * time.Second

// Paced is a Browser that spaces page loads per host: a load from a host
// starts only once the previous visit to that host has ended and the host's
// interval has passed since. Loads from different hosts do not wait on each
// other.
//
// A host's interval is the longer of the configured floor and the
// Crawl-delay its robots.txt sets for Vani, which Paced reads itself, through
// egress, once per host for its own life (one run). That read is a visit too:
// the first load from the host waits the interval after it. A host whose
// robots.txt cannot be read, or whose Crawl-delay is above MaxInterval, gets
// no load: the error fails its board rather than pacing it faster than the
// site asked. lightpanda's own robots.txt read happens inside each process's
// first load from the host, so it is paced with that load.
//
// The wait happens here, before the navigation, rather than in the egress
// proxy's CONNECT: lightpanda gives up on a first response that takes longer
// than its goto timeout (5 s) and reports an empty page (ErrEmptyDocument),
// so the proxy's own pacing cannot honour a gap as long as a robots
// Crawl-delay of 5 s. A long-lived process also opens one CONNECT per host
// and reuses it, so the proxy sees far fewer CONNECTs than visits.
//
// A URL that is not https with a host is an error: the load is never made
// unpaced.
type Paced struct {
	next     Browser
	interval time.Duration // the floor under Crawl-delay
	now      func() time.Time

	robots        egress.Doer
	robotsTimeout time.Duration

	mu        sync.Mutex
	hosts     map[string]*hostSlot
	intervals map[string]time.Duration // per host, once its robots.txt is read
}

// hostSlot is one host's schedule. token holds one value while a visit to the
// host is waiting or in flight; free is when the next visit may start.
type hostSlot struct {
	token chan struct{}
	free  time.Time
	users int // callers holding or queued for token; guarded by Paced.mu
}

// NewRobotsPaced wraps next so loads from one host are spaced by the longer of
// floor and the host's robots.txt Crawl-delay, which is fetched through d.
// floor must be within [0, MaxInterval]; zero leaves Crawl-delay alone.
func NewRobotsPaced(next Browser, d egress.Doer, floor time.Duration) (*Paced, error) {
	if next == nil {
		return nil, errors.New("page: NewRobotsPaced needs a browser")
	}
	if d == nil {
		return nil, errors.New("page: NewRobotsPaced needs an egress doer")
	}
	if floor < 0 || floor > MaxInterval {
		return nil, fmt.Errorf("page: per-host interval %s must be within [0, %s]", floor, MaxInterval)
	}
	return &Paced{next: next, interval: floor, now: time.Now, hosts: map[string]*hostSlot{},
		robots: d, robotsTimeout: robotsTimeout, intervals: map[string]time.Duration{}}, nil
}

var _ RichBrowser = (*Paced)(nil)

// Load waits for rawURL's host's turn, then loads it through next. A context
// cancelled while waiting returns its error without starting a load and
// without delaying the callers behind it.
func (p *Paced) Load(ctx context.Context, rawURL string) ([]byte, error) {
	var out []byte
	if err := p.withHost(ctx, rawURL, func() error {
		var err error
		out, err = p.next.Load(ctx, rawURL)
		return err
	}); err != nil {
		return nil, err
	}
	return out, nil
}

// LoadPage waits for rawURL's host's turn, then loads it through next's
// RichBrowser implementation (or falls back to Browser.Load when next is a
// plain Browser).
func (p *Paced) LoadPage(ctx context.Context, rawURL string, opts LoadOptions) (PageDoc, error) {
	var out PageDoc
	if err := p.withHost(ctx, rawURL, func() error {
		if rb, ok := p.next.(RichBrowser); ok {
			var err error
			out, err = rb.LoadPage(ctx, rawURL, opts)
			return err
		}
		raw, err := p.next.Load(ctx, rawURL)
		if err != nil {
			return err
		}
		out = PageDoc{HTML: raw}
		return nil
	}); err != nil {
		return PageDoc{}, err
	}
	return out, nil
}

func (p *Paced) withHost(ctx context.Context, rawURL string, run func() error) error {
	host, err := targetHost(rawURL)
	if err != nil {
		return err
	}
	if err := srcutil.AdmitHost(ctx, host, http.MethodGet, rawURL); err != nil {
		return err
	}
	slot := p.join(host)
	defer p.leave(slot)

	select {
	case slot.token <- struct{}{}:
	case <-ctx.Done():
		return ctx.Err()
	}
	defer func() { <-slot.token }()

	// Under the token, so one host's robots.txt is read by one caller, and
	// only after the host's rest from the last visit, a failed read included.
	if err := p.rest(ctx, slot); err != nil {
		return err
	}
	interval, err := p.intervalFor(ctx, slot, host)
	if err != nil {
		return err
	}
	if err := p.rest(ctx, slot); err != nil {
		return err
	}
	finish, err := srcutil.AdmitHostAttempt(ctx, host, http.MethodGet, rawURL)
	if err != nil {
		return err
	}
	attemptErr := errNavigationIncomplete
	defer func() {
		finish(attemptErr)
	}()

	attemptErr = run()
	// Ended, successfully or not: the host gets its rest either way.
	p.visited(slot, interval)
	return attemptErr
}

// errNavigationIncomplete is the default error passed to HostThrottle if run()
// panics before returning, so an active probe settles as inconclusive rather
// than answered.
var errNavigationIncomplete = errors.New("page: navigation did not complete")

// Reset resets next. The per-host schedule and Crawl-delays are kept: they
// belong to the run, not to a browser process.
func (p *Paced) Reset() error { return p.next.Reset() }

// rest waits until slot is free or ctx ends.
func (p *Paced) rest(ctx context.Context, slot *hostSlot) error {
	p.mu.Lock()
	wait := slot.free.Sub(p.now())
	p.mu.Unlock()
	if wait <= 0 {
		return nil
	}
	t := time.NewTimer(wait)
	defer t.Stop()
	select {
	case <-t.C:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// visited marks a visit to slot's host as just ended.
func (p *Paced) visited(slot *hostSlot, interval time.Duration) {
	p.mu.Lock()
	slot.free = p.now().Add(interval)
	p.mu.Unlock()
}

// intervalFor is host's interval, the longer of the floor and the host's
// Crawl-delay. A successful read is kept apart from the host's slot, which
// join may drop between runs; a failed one is not kept. A read is a visit:
// the host rests after it (by the floor, when the read failed).
func (p *Paced) intervalFor(ctx context.Context, slot *hostSlot, host string) (time.Duration, error) {
	p.mu.Lock()
	iv, ok := p.intervals[host]
	p.mu.Unlock()
	if ok {
		return iv, nil
	}
	secs, err := crawlDelay(ctx, p.robots, host, p.robotsTimeout)
	if err != nil {
		p.visited(slot, p.interval)
		if cerr := ctx.Err(); cerr != nil {
			return 0, cerr
		}
		return 0, err
	}
	if secs > MaxInterval.Seconds() {
		p.visited(slot, MaxInterval)
		return 0, fmt.Errorf("%w: %s asks %gs, the cap is %s; its pages are not fetched", ErrCrawlDelayTooLong, host, secs, MaxInterval)
	}
	iv = max(p.interval, delayDuration(secs))
	p.visited(slot, iv)
	p.mu.Lock()
	p.intervals[host] = iv
	p.mu.Unlock()
	return iv, nil
}

// join returns host's slot, creating it if needed, and counts the caller.
// Slots that nobody holds and whose rest has passed are dropped first, so the
// map stays as small as the set of recently fetched hosts.
func (p *Paced) join(host string) *hostSlot {
	p.mu.Lock()
	defer p.mu.Unlock()
	now := p.now()
	for h, s := range p.hosts {
		if h != host && s.users == 0 && !now.Before(s.free) {
			delete(p.hosts, h)
		}
	}
	s := p.hosts[host]
	if s == nil {
		s = &hostSlot{token: make(chan struct{}, 1)}
		p.hosts[host] = s
	}
	s.users++
	return s
}

func (p *Paced) leave(s *hostSlot) {
	p.mu.Lock()
	defer p.mu.Unlock()
	s.users--
}

// targetHost is the lower-cased host of rawURL.
func targetHost(rawURL string) (string, error) {
	u, err := url.Parse(rawURL)
	if err != nil || !strings.EqualFold(u.Scheme, "https") || u.Hostname() == "" {
		return "", errors.New("page: paced load's url is not an https url")
	}
	return strings.ToLower(u.Hostname()), nil
}
