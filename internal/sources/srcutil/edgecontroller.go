package srcutil

import (
	"context"
	"sort"
	"strings"
	"sync"
	"time"
)

// FamilyState is what one run leaves for the next about a rate-limit family:
// its circuit-breaker cooldown (Runs, Last, Until) and its learned AIMD pace.
// A family may persist a learned Pace (> FamilyPaceEvery) even after its
// circuit breaker has reopened (Runs == 0) so the next run starts from the last
// known safe pace instead of triggering a cold-start 429 storm.
type FamilyState struct {
	Runs  int
	Last  time.Time
	Until time.Time
	Pace  time.Duration
}

// EdgeState is the unified cross-run state persisted in cooldown.json v2:
// independent host cooldowns and rate-limit family states.
type EdgeState struct {
	Hosts    map[string]HostCooldown
	Families map[string]FamilyState
}

// FamilyPaceSummary describes a family whose AIMD pace was widened during a run.
type FamilyPaceSummary struct {
	Name   string
	Every  time.Duration
	Slowed int
}

type edgeControllerKey struct{}

// EdgeController consolidates independent-host throttling, family-keyed
// circuit-breaker state, AIMD family pacing, and dynamic concurrency hints for
// listGate. Hosts belonging to a RateFamily share one family entry rather than
// consuming per-host slots in the 64-host table, so multi-tenant storms never
// evict independent hosts. It is safe for concurrent use.
type EdgeController struct {
	clock    func() time.Time
	hosts    *HostThrottle
	families *HostThrottle

	mu     sync.Mutex
	paces  map[string]*FamilyPace
	paceAt map[string]time.Time
}

// NewEdgeController returns an EdgeController seeded from prior (LoadEdgeState).
// clock reads the current time and defaults to now().
func NewEdgeController(prior EdgeState, clock func() time.Time) *EdgeController {
	if clock == nil {
		clock = func() time.Time { return now() }
	}
	hostPrior := make(map[string]HostCooldown, len(prior.Hosts))
	famPrior := make(map[string]HostCooldown, len(prior.Families))
	paces := make(map[string]*FamilyPace, len(prior.Families))
	paceAt := make(map[string]time.Time, len(prior.Families))

	// Any family host that was somehow passed in prior.Hosts is routed into
	// famPrior so independent host slots stay reserved for independent hosts.
	for h, c := range prior.Hosts {
		if fam := RateFamily(h); fam != "" {
			famPrior[fam] = mergeHostCooldown(famPrior[fam], c)
			continue
		}
		hostPrior[h] = c
	}
	for fam, fs := range prior.Families {
		if !isKnownFamily(fam) {
			continue
		}
		if fs.Runs >= 1 {
			famPrior[fam] = mergeHostCooldown(famPrior[fam], HostCooldown{
				Runs:  fs.Runs,
				Last:  fs.Last,
				Until: fs.Until,
			})
		}
		if fs.Pace > FamilyPaceEvery {
			p := NewFamilyPace(fam, min(fs.Pace, maxFamilyPaceEvery))
			p.markDegraded()
			paces[fam] = p
			if !fs.Last.IsZero() {
				paceAt[fam] = fs.Last.UTC()
			}
		}
	}

	return &EdgeController{
		clock:    clock,
		hosts:    NewHostThrottle(hostPrior, clock),
		families: NewHostThrottle(famPrior, clock),
		paces:    paces,
		paceAt:   paceAt,
	}
}

func mergeHostCooldown(a, b HostCooldown) HostCooldown {
	out := a
	if b.Runs > out.Runs {
		out.Runs = b.Runs
	}
	if b.Last.After(out.Last) {
		out.Last = b.Last
	}
	if b.Until.After(out.Until) {
		out.Until = b.Until
	}
	return out
}

// WithEdgeController returns ctx carrying ec: requests made with it consult and
// feed ec for both host/family throttling and AIMD family pacing.
func WithEdgeController(ctx context.Context, ec *EdgeController) context.Context {
	if ec == nil {
		return ctx
	}
	return context.WithValue(ctx, edgeControllerKey{}, ec)
}

func edgeController(ctx context.Context) *EdgeController {
	ec, _ := ctx.Value(edgeControllerKey{}).(*EdgeController)
	return ec
}

// paceFor returns the FamilyPace for family, creating it at FamilyPaceEvery on
// first use.
func (ec *EdgeController) paceFor(family string) *FamilyPace {
	ec.mu.Lock()
	defer ec.mu.Unlock()
	p := ec.paces[family]
	if p == nil {
		p = NewFamilyPace(family, FamilyPaceEvery)
		ec.paces[family] = p
	}
	return p
}

// FamilyConcurrency returns the dynamic concurrency limit for family: 1 when
// the family is in probe/blocked state or actively slowed without sustained
// recovery, and maxParallel otherwise.
func (ec *EdgeController) FamilyConcurrency(family string, maxParallel int) int {
	if maxParallel < 1 {
		maxParallel = 1
	}
	if ec == nil || family == "" {
		return maxParallel
	}
	if ec.families.phaseOf(family) != hostOpen {
		return 1
	}
	ec.mu.Lock()
	p := ec.paces[family]
	ec.mu.Unlock()
	if p != nil && p.Degraded() {
		return 1
	}
	return maxParallel
}

// SlowedFamilies returns summaries for every family whose pace was widened by a
// 429 during this run, sorted by family name.
func (ec *EdgeController) SlowedFamilies() []FamilyPaceSummary {
	if ec == nil {
		return nil
	}
	ec.mu.Lock()
	names := make([]string, 0, len(ec.paces))
	for name := range ec.paces {
		names = append(names, name)
	}
	sort.Strings(names)
	var out []FamilyPaceSummary
	for _, name := range names {
		p := ec.paces[name]
		if n := p.Slowed(); n > 0 {
			out = append(out, FamilyPaceSummary{Name: name, Every: p.Every(), Slowed: n})
		}
	}
	ec.mu.Unlock()
	return out
}

// State returns the EdgeState to persist for the next run.
func (ec *EdgeController) State() EdgeState {
	hosts := ec.hosts.Cooldowns()
	famCooldowns := ec.families.Cooldowns()
	families := make(map[string]FamilyState, len(famCooldowns))
	for fam, c := range famCooldowns {
		families[fam] = FamilyState{
			Runs:  c.Runs,
			Last:  c.Last,
			Until: c.Until,
		}
	}
	ec.mu.Lock()
	for fam, p := range ec.paces {
		every := p.Every()
		if every <= FamilyPaceEvery {
			continue
		}
		fs := families[fam]
		fs.Pace = every
		if t := ec.paceAt[fam]; !t.IsZero() && t.After(fs.Last) {
			fs.Last = t
		}
		if fs.Last.IsZero() {
			fs.Last = ec.clock().UTC()
		}
		families[fam] = fs
	}
	ec.mu.Unlock()
	return EdgeState{Hosts: hosts, Families: families}
}

func (ec *EdgeController) admit(ctx context.Context, host, method, rawURL string) (string, error) {
	if fam := RateFamily(host); fam != "" {
		return ec.families.admitKey(ctx, fam, host, method, rawURL)
	}
	return ec.hosts.admit(ctx, host, method, rawURL)
}

func (ec *EdgeController) blocked(ctx context.Context, host, method, rawURL string) error {
	host = strings.ToLower(host)
	if fam := RateFamily(host); fam != "" {
		return ec.families.blockedKey(ctx, fam, host, method, rawURL)
	}
	return ec.hosts.blockedKey(ctx, host, host, method, rawURL)
}

func (ec *EdgeController) answered(host string) {
	ec.hosts.heard(host)
	if fam := RateFamily(host); fam != "" {
		ec.families.answered(fam)
		ec.mu.Lock()
		p := ec.paces[fam]
		ec.mu.Unlock()
		if p != nil {
			p.Answered()
		}
		return
	}
	ec.hosts.answered(host)
}

func (ec *EdgeController) heard(host string) {
	ec.hosts.heard(host)
}

func (ec *EdgeController) markSilent(host string) {
	ec.hosts.markSilent(host)
}

func (ec *EdgeController) isSilent(host string) bool {
	ec.hosts.mu.Lock()
	defer ec.hosts.mu.Unlock()
	_, ok := ec.hosts.silent[host]
	return ok
}

func (ec *EdgeController) limitedBy(host string, probe bool, rl *RateLimitedError) {
	if fam := RateFamily(host); fam != "" {
		ec.families.limitedBy(fam, probe, rl)
		return
	}
	ec.hosts.limitedBy(host, probe, rl)
}

func (ec *EdgeController) inconclusive(host string, probe bool) {
	if fam := RateFamily(host); fam != "" {
		ec.families.inconclusive(fam, probe)
		return
	}
	ec.hosts.inconclusive(host, probe)
}

func (ec *EdgeController) limitedWhy(host string) (string, bool) {
	host = strings.ToLower(host)
	if fam := RateFamily(host); fam != "" {
		return ec.families.limitedWhyKey(fam, fam+" family rate limited earlier this run")
	}
	return ec.hosts.limitedWhyKey(host, "host rate limited earlier this run")
}

func (ec *EdgeController) pace(ctx context.Context, host string) error {
	fam := RateFamily(host)
	if fam == "" {
		return nil
	}
	return ec.paceFor(fam).wait(ctx)
}

func (ec *EdgeController) noteFamilyLimit(host string) {
	fam := RateFamily(host)
	if fam == "" {
		return
	}
	p := ec.paceFor(fam)
	p.Limited()
	ec.mu.Lock()
	ec.paceAt[fam] = ec.clock().UTC()
	ec.mu.Unlock()
}
