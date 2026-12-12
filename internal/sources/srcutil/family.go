package srcutil

import (
	"context"
	"strings"
	"sync"
	"time"
)

// Rate-limit families. Some ATSs serve every customer from one edge, and that
// edge rate limits the client across all of them, not each tenant host on its
// own. Workday is one: from the run of 2026-12-02 02:11Z on, every
// *.myworkdayjobs.com tenant the run read (wd1, wd3, wd5, wd12 and wd108 alike)
// answered its first searches and then 429, and in the run of 2026-12-03 16:30Z
// about 38 of them recorded their 429 within the same 47 seconds. The run kept
// them apart (a host slot, a pace and a throttle each), so sixteen Workday
// boards listed at once, and their retries spent the whole run's retry budget
// in about a minute, leaving every later 429 on any host to fail at once.
//
// A family is what the run shares across its hosts: how many of its boards
// list at once (cmd/vani's list gate), one retry budget, so no family can
// spend what the run's other hosts need, one request pace (FamilyPace), and
// one HostThrottle cooldown entry.

// rateFamilies maps a family name to the host suffixes that belong to it.
var rateFamilies = []struct {
	name     string
	suffixes []string
}{
	{"Workday", []string{".myworkdayjobs.com", ".myworkdaysite.com"}},
	// Add a family only on evidence that its edge limits across tenants (as
	// above): a family shares one pace, one retry budget, a list cap and one
	// throttle entry, so a wrong one serializes and blocks tenants that are
	// limited on their own.
}

// isKnownFamily reports whether name is a registered rate-limit family.
func isKnownFamily(name string) bool {
	for _, f := range rateFamilies {
		if f.name == name {
			return true
		}
	}
	return false
}

// RateFamily is the name of the rate-limit family host belongs to, or "" for a
// host in none. host is a bare host name; case and a trailing dot are ignored.
func RateFamily(host string) string {
	h := strings.TrimSuffix(strings.ToLower(strings.TrimSpace(host)), ".")
	for _, f := range rateFamilies {
		for _, s := range f.suffixes {
			if len(h) > len(s) && strings.HasSuffix(h, s) {
				return f.name
			}
		}
	}
	return ""
}

// SharedRetryBudget is one retry budget several boards draw on together: a
// rate-limit family's. It nests under the budget of the context it was made
// from (the run's), so a wait is charged to it and to the run, and is refused
// when either cannot cover it. It is safe for concurrent use.
type SharedRetryBudget struct{ b *retryBudget }

// NewSharedRetryBudget returns a budget of total, nested under ctx's budget.
// name is what a refusal says is spent ("the <name>'s retry budget is spent").
func NewSharedRetryBudget(ctx context.Context, total time.Duration, name string) *SharedRetryBudget {
	parent, _ := ctx.Value(budgetKey{}).(*retryBudget)
	return &SharedRetryBudget{b: &retryBudget{left: total, name: name, parent: parent}}
}

// With returns ctx drawing on s. It takes the place of ctx's innermost budget,
// so ctx must be the context s was made from or one under it that adds no
// budget of its own; a board's own budget (WithRetryBudget) goes on top of the
// result. A nil s returns ctx.
func (s *SharedRetryBudget) With(ctx context.Context) context.Context {
	if s == nil {
		return ctx
	}
	return context.WithValue(ctx, budgetKey{}, s.b)
}

// Family pacing. The family cap alone still lets four Workday tenants send at
// the egress pace of one request per second per host, about four a second to
// the one edge. Through 2026-12-01 a run sent about 1150 Workday requests with
// no 429; from 2026-12-02 the edge answered 429 after between 150 and 850 of
// them, and in the run of 2026-12-03 22:46Z every tenant was refused from 91 s
// in (cooldown.json: 22:47:55 to 22:49:22). Whether the edge limits a rate or
// a longer quota is not known: the next run, three idle hours later, was
// refused from its first requests, which a rate limit alone does not explain.
// Pacing is the bet that it is at least partly a rate: a family's requests
// take turns from one schedule, as one host's do, and a 429 from any of its
// hosts slows the whole family, since each is behind the edge that sent it.
// The cost is time: at one request a second a run's Workday requests take
// about 19 minutes, and at the two-second bound about 38, against a listing
// phase of about 24 minutes in that run. Judge it by the Workday boards a run
// reads (13 of 41 tried in the 22:46Z run).
const (
	// FamilyPaceEvery is the gap a family starts the run with: one host's
	// egress pace (egress.Config.PerHostInterval's default), shared.
	FamilyPaceEvery = time.Second
	// maxFamilyPaceEvery bounds the slowing. Its value is a judgement, not a
	// measured limit: at two seconds a run's ~1150 Workday requests would
	// take about 38 minutes, the most a run should spend on one family. A
	// family still limited at this pace is left to the per-host throttle and
	// the family's retry budget, which end its boards as rate limited (and
	// stop sending, so a refused family costs far less than the bound).
	// Consecutive 200s step the gap back down (familyAnswered).
	maxFamilyPaceEvery = 2 * time.Second
	// familyPaceRecoverThreshold is the number of consecutive HTTP 200
	// responses required before AIMD reduces the inter-request gap by
	// familyPaceRecoverStep.
	familyPaceRecoverThreshold = 5
	// familyPaceRecoverStep is the additive decrease applied after
	// familyPaceRecoverThreshold consecutive HTTP 200 responses.
	familyPaceRecoverStep = time.Second
)

// FamilyPace spaces the requests to one rate-limit family's hosts: each
// request reserves the next slot of one shared schedule, every Every apart,
// and waits for it. It uses AIMD pacing: a 429 from a family host doubles the
// gap up to maxFamilyPaceEvery, and consecutive HTTP 200 responses reduce the
// gap additively back toward the starting floor (FamilyPaceEvery). It is safe
// for concurrent use; a nil *FamilyPace paces nothing.
type FamilyPace struct {
	name     string
	mu       sync.Mutex
	minEvery time.Duration
	every    time.Duration
	next     time.Time
	slowed   int
	okStreak int
}

// NewFamilyPace returns the pace of family name, starting at every (at least
// a millisecond, so a zero or negative gap cannot turn the pace off).
func NewFamilyPace(name string, every time.Duration) *FamilyPace {
	floor := max(every, time.Millisecond)
	return &FamilyPace{name: name, minEvery: floor, every: floor}
}

// With returns ctx with requests to p's family's hosts paced by p. A nil p
// returns ctx.
func (p *FamilyPace) With(ctx context.Context) context.Context {
	if p == nil {
		return ctx
	}
	return context.WithValue(ctx, familyPaceKey{}, p)
}

// Every is the gap between the family's requests now, and Slowed how many
// 429s have widened it this run.
func (p *FamilyPace) Every() time.Duration {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.every
}

// Slowed is how many times a 429 widened the gap (one per 429 answered while
// the gap was under its bound).
func (p *FamilyPace) Slowed() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.slowed
}

type familyPaceKey struct{}

// familyPace is ctx's FamilyPace when host belongs to its family, else nil.
// A family board's request to a host outside the family (a vanity careers
// host, robots.txt elsewhere) is not the family's to pace.
func familyPace(ctx context.Context, host string) *FamilyPace {
	p, _ := ctx.Value(familyPaceKey{}).(*FamilyPace)
	if p == nil || RateFamily(host) != p.name {
		return nil
	}
	return p
}

// paceFamily waits for the next slot of host's family schedule, when ctx
// paces that family; ctx ending ends the wait with its error. The wait is
// spacing, not waiting to retry, so no retry budget pays for it.
func paceFamily(ctx context.Context, host string) error {
	p := familyPace(ctx, host)
	if p == nil {
		return nil
	}
	p.mu.Lock()
	at := now()
	slot := at
	if p.next.After(at) {
		slot = p.next
	}
	p.next = slot.Add(p.every)
	p.mu.Unlock()
	return sleep(ctx, slot.Sub(at))
}

// familyLimited widens host's family gap after a 429 from host, when ctx
// paces that family, and resets the consecutive-200 recovery streak.
func familyLimited(ctx context.Context, host string) {
	p := familyPace(ctx, host)
	if p == nil {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	p.okStreak = 0
	if p.every < maxFamilyPaceEvery {
		p.every = min(p.every*2, maxFamilyPaceEvery)
		p.slowed++
	}
}

// familyAnswered records a successful HTTP 200 from host, when ctx paces its
// family. After familyPaceRecoverThreshold consecutive 200s while the gap is
// above its starting floor, the gap steps down additively toward p.minEvery.
func familyAnswered(ctx context.Context, host string) {
	p := familyPace(ctx, host)
	if p == nil {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.every <= p.minEvery {
		p.okStreak = 0
		return
	}
	p.okStreak++
	if p.okStreak >= familyPaceRecoverThreshold {
		p.okStreak = 0
		p.every = max(p.every-familyPaceRecoverStep, p.minEvery)
	}
}
