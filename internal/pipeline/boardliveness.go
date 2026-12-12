package pipeline

import (
	"context"
	"fmt"
	"slices"
	"sort"
	"time"

	"github.com/bharathvbcr/Vani/internal/ledger"
	"github.com/bharathvbcr/Vani/internal/posting"
	"github.com/bharathvbcr/Vani/internal/sources"
)

// BoardState is the unified lifecycle state of a watched board.
type BoardState string

const (
	// BoardHealthy means the board is being read normally and listing jobs.
	BoardHealthy BoardState = "healthy"
	// BoardStale means the board has gone past StaleAfter without a good read.
	BoardStale BoardState = "stale"
	// BoardGone404 means the board has returned consecutive ErrBoardNotFound
	// (HTTP 404) responses across at least Gone404MinRuns attempts spanning
	// at least Gone404Span.
	BoardGone404 BoardState = "gone_404"
	// BoardEmptySuspect means the board has returned 0 postings across at least
	// ZeroListingMinRuns good reads spanning at least ZeroListingSpan.
	BoardEmptySuspect BoardState = "empty_suspect"
	// BoardWindowed means the board's last good read was a windowed listing by
	// design (e.g. Remote OK, ZipRecruiter, Dice, Adzuna).
	BoardWindowed BoardState = "windowed"
)

// Default thresholds for BoardLivenessPolicy.
const (
	// BoardHealthVersion is the current persistence schema version for
	// <state>/boards/health.json. Version 1 files upgrade seamlessly in memory.
	BoardHealthVersion = 2
	// DefaultBoardStaleAfter is how long a board may go without a good read
	// before entering BoardStale.
	DefaultBoardStaleAfter = 36 * time.Hour
	// DefaultGone404Span is the minimum sustained span of consecutive
	// ErrBoardNotFound failures before a board transitions to BoardGone404.
	DefaultGone404Span = 7 * 24 * time.Hour
	// MinGone404Span bounds Gone404Span from below.
	MinGone404Span = 24 * time.Hour
	// MaxGone404Span bounds Gone404Span from above.
	MaxGone404Span = 365 * 24 * time.Hour
	// DefaultGone404MinRuns is the minimum consecutive ErrBoardNotFound runs
	// before a board transitions to BoardGone404.
	DefaultGone404MinRuns = 3
	// MaxGone404MinRuns bounds Gone404MinRuns from above.
	MaxGone404MinRuns = 1000
	// DefaultZeroListingSpan is the minimum span of consecutive zero-listing
	// good reads before a board enters BoardEmptySuspect.
	DefaultZeroListingSpan = 7 * 24 * time.Hour
	// DefaultZeroListingMinRuns is the minimum consecutive zero-listing good
	// reads before a board enters BoardEmptySuspect.
	DefaultZeroListingMinRuns = 3
	// maxBoardCounter bounds persisted per-board attempt counters.
	maxBoardCounter = 1_000_000
)

// BoardLivenessPolicy configures the BoardLiveness state machine thresholds.
// Zero fields use their documented defaults.
type BoardLivenessPolicy struct {
	StaleAfter         time.Duration
	Gone404Span        time.Duration
	Gone404MinRuns     int
	ZeroListingSpan    time.Duration
	ZeroListingMinRuns int
}

// DefaultBoardLivenessPolicy returns the documented defaults.
func DefaultBoardLivenessPolicy() BoardLivenessPolicy {
	return BoardLivenessPolicy{
		StaleAfter:         DefaultBoardStaleAfter,
		Gone404Span:        DefaultGone404Span,
		Gone404MinRuns:     DefaultGone404MinRuns,
		ZeroListingSpan:    DefaultZeroListingSpan,
		ZeroListingMinRuns: DefaultZeroListingMinRuns,
	}
}

func (p BoardLivenessPolicy) resolved() BoardLivenessPolicy {
	d := DefaultBoardLivenessPolicy()
	if p.StaleAfter > 0 {
		d.StaleAfter = p.StaleAfter
	}
	if p.Gone404Span > 0 {
		d.Gone404Span = p.Gone404Span
	}
	if p.Gone404MinRuns > 0 {
		d.Gone404MinRuns = p.Gone404MinRuns
	}
	if p.ZeroListingSpan > 0 {
		d.ZeroListingSpan = p.ZeroListingSpan
	}
	if p.ZeroListingMinRuns > 0 {
		d.ZeroListingMinRuns = p.ZeroListingMinRuns
	}
	return d
}

// BoardHealthRecord is one watched board's persisted liveness state.
// JSON tags preserve full backward compatibility with boardHealthVersion = 1.
type BoardHealthRecord struct {
	// LastOK is the last good read; zero when none is known.
	LastOK time.Time `json:"last_ok,omitzero"`
	// FailSince is the first attempt since LastOK that was not good; zero
	// while the board reads well.
	FailSince time.Time `json:"fail_since,omitzero"`
	// Fails counts attempts since LastOK that were not good.
	Fails     int       `json:"fails,omitempty"`
	LastTried time.Time `json:"last_tried,omitzero"`
	// Outcome is the last attempt's: read, failed, rate_limited or skipped.
	// LastError is its one-line reason when it was not good.
	Outcome   string `json:"outcome,omitempty"`
	LastError string `json:"last_error,omitempty"`
	// Seeded says the record was rebuilt from kept run history.
	Seeded bool `json:"seeded,omitempty"`
	// DeferredSince, ShortSince, UnansweredSince track ongoing good-read
	// backlog streaks.
	DeferredSince   time.Time `json:"deferred_since,omitzero"`
	ShortSince      time.Time `json:"short_since,omitzero"`
	UnansweredSince time.Time `json:"unanswered_since,omitzero"`
	// ZeroSince and ZeroReads track consecutive good reads listing 0 postings.
	ZeroSince time.Time `json:"zero_since,omitzero"`
	ZeroReads int       `json:"zero_reads,omitempty"`
	// NotFoundSince and NotFoundRuns track consecutive ErrBoardNotFound (404)
	// attempts. Any good read or non-404 error resets both so transient errors
	// never accumulate into gone_404.
	NotFoundSince time.Time `json:"not_found_since,omitzero"`
	NotFoundRuns  int       `json:"not_found_runs,omitempty"`
	// Windowed records whether the last good read was a windowed listing.
	Windowed bool `json:"windowed,omitempty"`
	// State is the last evaluated BoardState at update time.
	State BoardState `json:"state,omitempty"`
}

// BoardAttempt describes one board's attempt outcome folded into its record.
type BoardAttempt struct {
	GoodRead   bool
	Outcome    string
	LastError  string
	NotFound   bool
	Seeded     bool
	Windowed   bool
	Deferred   bool
	Short      bool
	Unanswered bool
	// ListedKnown says ListedCount was reported by the adapter.
	ListedKnown bool
	ListedCount int
}

// Sane returns r with any timestamp more than MaxStampAhead past at sanitized
// so a jumped clock cannot hold a board fresh or trigger premature expiry.
func (r BoardHealthRecord) Sane(at time.Time) BoardHealthRecord {
	ahead := func(t time.Time) bool { return !t.IsZero() && t.After(at.Add(MaxStampAhead)) }
	if ahead(r.LastOK) {
		r.LastOK = time.Time{}
	}
	if ahead(r.FailSince) {
		r.FailSince = at
	}
	if ahead(r.LastTried) {
		r.LastTried = time.Time{}
	}
	if ahead(r.DeferredSince) {
		r.DeferredSince = at
	}
	if ahead(r.ShortSince) {
		r.ShortSince = at
	}
	if ahead(r.UnansweredSince) {
		r.UnansweredSince = at
	}
	if ahead(r.ZeroSince) {
		r.ZeroSince, r.ZeroReads = time.Time{}, 0
	}
	if ahead(r.NotFoundSince) {
		r.NotFoundSince, r.NotFoundRuns = time.Time{}, 0
	}
	return r
}

// IsStale reports whether r has gone more than policy.StaleAfter without a good
// read. since is LastOK, else FailSince.
func (r BoardHealthRecord) IsStale(at time.Time, policy BoardLivenessPolicy) (since time.Time, stale bool) {
	p := policy.resolved()
	r = r.Sane(at)
	since = r.LastOK
	if since.IsZero() {
		since = r.FailSince
	}
	if since.IsZero() || since.After(at) {
		return since, false
	}
	return since, at.Sub(since) > p.StaleAfter
}

// IsGone404 reports whether r has sustained consecutive ErrBoardNotFound
// failures across at least policy.Gone404MinRuns runs spanning at least
// policy.Gone404Span at at.
func (r BoardHealthRecord) IsGone404(at time.Time, policy BoardLivenessPolicy) bool {
	p := policy.resolved()
	r = r.Sane(at)
	if r.Fails <= 0 || r.NotFoundRuns < p.Gone404MinRuns || r.NotFoundSince.IsZero() || r.NotFoundSince.After(at) {
		return false
	}
	return !at.Before(r.NotFoundSince.Add(p.Gone404Span))
}

// ListsNothing reports whether r's good reads have listed 0 postings across at
// least policy.ZeroListingMinRuns reads spanning at least policy.ZeroListingSpan.
func (r BoardHealthRecord) ListsNothing(at time.Time, policy BoardLivenessPolicy) (reads int, since time.Time, ok bool) {
	p := policy.resolved()
	r = r.Sane(at)
	if r.ZeroSince.IsZero() || r.ZeroReads < p.ZeroListingMinRuns || r.LastOK.IsZero() {
		return 0, time.Time{}, false
	}
	if r.LastOK.Sub(r.ZeroSince) < p.ZeroListingSpan {
		return 0, time.Time{}, false
	}
	return r.ZeroReads, r.ZeroSince, true
}

// Evaluate computes the board's current BoardState at at under policy.
func (r BoardHealthRecord) Evaluate(at time.Time, policy BoardLivenessPolicy) BoardState {
	if r.IsGone404(at, policy) {
		return BoardGone404
	}
	if _, stale := r.IsStale(at, policy); stale {
		return BoardStale
	}
	if _, _, empty := r.ListsNothing(at, policy); empty {
		return BoardEmptySuspect
	}
	if r.Windowed && r.Fails == 0 && !r.LastOK.IsZero() {
		return BoardWindowed
	}
	return BoardHealthy
}

// ApplyAttempt folds one board attempt into r and updates its evaluated State.
func (r BoardHealthRecord) ApplyAttempt(a BoardAttempt, at time.Time, policy BoardLivenessPolicy) BoardHealthRecord {
	r = r.Sane(at)
	if a.GoodRead {
		next := BoardHealthRecord{
			LastOK:          at,
			LastTried:       at,
			Outcome:         a.Outcome,
			Windowed:        a.Windowed,
			DeferredSince:   streakStart(r.DeferredSince, a.Deferred, at),
			ShortSince:      streakStart(r.ShortSince, a.Short && !a.Windowed, at),
			UnansweredSince: streakStart(r.UnansweredSince, a.Unanswered, at),
			ZeroSince:       r.ZeroSince,
			ZeroReads:       r.ZeroReads,
		}
		if !a.ListedKnown || a.ListedCount != 0 {
			next.ZeroSince, next.ZeroReads = time.Time{}, 0
		} else {
			if next.ZeroSince.IsZero() {
				next.ZeroSince, next.ZeroReads = at, 0
			}
			next.ZeroReads = min(next.ZeroReads+1, maxBoardCounter)
		}
		next.State = next.Evaluate(at, policy)
		return next
	}
	r.LastTried = at
	r.Outcome = a.Outcome
	if r.Fails == 0 || r.FailSince.IsZero() {
		r.FailSince = at
	}
	r.Fails = min(r.Fails+1, maxBoardCounter)
	r.LastError = a.LastError
	r.Seeded = r.Seeded || a.Seeded
	if a.NotFound {
		if r.NotFoundSince.IsZero() || r.NotFoundRuns == 0 {
			r.NotFoundSince = at
			r.NotFoundRuns = 0
		}
		r.NotFoundRuns = min(r.NotFoundRuns+1, maxBoardCounter)
	} else {
		// Non-404 errors (5xx, 429, timeout, skipped) reset the consecutive
		// 404 streak so transient failures cannot combine into gone_404.
		r.NotFoundSince = time.Time{}
		r.NotFoundRuns = 0
	}
	r.State = r.Evaluate(at, policy)
	return r
}

func streakStart(since time.Time, on bool, at time.Time) time.Time {
	switch {
	case !on:
		return time.Time{}
	case since.IsZero():
		return at
	}
	return since
}

// BoardStateSnapshot is an immutable, point-in-time view of watched board
// liveness states. Present distinguishes an authoritative snapshot (even when
// every board is healthy and Stale/Gone404 are empty) from an absent snapshot,
// eliminating nil-map fallback ambiguity.
type BoardStateSnapshot struct {
	Present      bool
	At           time.Time
	States       map[string]BoardState
	Stale        map[string]bool
	Gone404      map[string]bool
	EmptySuspect map[string]bool
	Windowed     map[string]bool
}

// SnapshotBoardStates evaluates records against watchlist at at under policy
// and returns a typed BoardStateSnapshot with Present=true.
func SnapshotBoardStates(records map[string]BoardHealthRecord, watchlist []sources.Board, keyFn func(ats, token string) string, at time.Time, policy BoardLivenessPolicy) BoardStateSnapshot {
	snap := BoardStateSnapshot{
		Present:      true,
		At:           at,
		States:       make(map[string]BoardState, len(watchlist)),
		Stale:        map[string]bool{},
		Gone404:      map[string]bool{},
		EmptySuspect: map[string]bool{},
		Windowed:     map[string]bool{},
	}
	for _, b := range watchlist {
		prefix := b.KeyPrefix()
		if prefix == "" {
			continue
		}
		k := keyFn(string(b.ATS), b.Token)
		r, ok := records[k]
		if !ok {
			continue
		}
		st := r.Evaluate(at, policy)
		snap.States[prefix] = st
		switch st {
		case BoardGone404:
			snap.Gone404[prefix] = true
			snap.Stale[prefix] = true
		case BoardStale:
			snap.Stale[prefix] = true
		case BoardEmptySuspect:
			snap.EmptySuspect[prefix] = true
		case BoardWindowed:
			snap.Windowed[prefix] = true
		}
	}
	return snap
}

// GoneExpiryOptions configures ExpireGoneBoards.
type GoneExpiryOptions struct {
	// Enabled must be true for ExpireGoneBoards to close postings. Default
	// false keeps auto-close opt-in.
	Enabled bool
	// Protected names postings the user marked; never auto-closed.
	Protected func(posting.Key) bool
	// WorkedOn names postings the user worked on; never auto-closed.
	WorkedOn func(posting.Key) bool
}

// GoneExpiryReport summarizes one ExpireGoneBoards pass.
type GoneExpiryReport struct {
	Open         int
	Closed       int
	Protected    int
	ClockBehind  bool
	ClockSetBack bool
	ClockAhead   time.Time
}

// goneClockEvidence checks the ledger for clock-behind evidence before closing
// postings on gone_404 boards, matching scrapeClockEvidence / clockEvidence.
func goneClockEvidence(all []ledger.Record, gonePrefixes map[string]bool, now time.Time) clockEvidence {
	lo, hi, capHi := now.Add(MaxStampAhead), now.Add(ClockWindow), now.Add(SetBackCap)
	events := make([]time.Time, 0, len(all))
	for _, r := range all {
		if !r.LastEvent.IsZero() {
			events = append(events, r.LastEvent)
		}
	}
	slices.SortFunc(events, time.Time.Compare)
	i := sort.Search(len(events), func(i int) bool { return events[i].After(lo) })
	if i == len(events) {
		return clockEvidence{}
	}
	var c clockEvidence
	if j := sort.Search(len(events), func(j int) bool { return events[j].After(hi) }); j-i >= ClockQuorum {
		c = clockEvidence{behind: true, ahead: events[j-1]}
	}
	var far int
	var farNewest time.Time
	for _, r := range all {
		if !gonePrefixes[BoardPrefix(r.Key)] {
			continue
		}
		t := r.LastEvent
		switch {
		case t.After(lo) && !t.After(hi):
			if t.After(c.ahead) {
				c = clockEvidence{behind: true, ahead: t}
			}
		case t.After(hi) && !t.After(capHi):
			far++
			if t.After(farNewest) {
				farNewest = t
			}
		}
	}
	if far >= ClockQuorum && !c.behind {
		c = clockEvidence{behind: true, ahead: farNewest, setBack: true}
	} else if far >= ClockQuorum && farNewest.After(c.ahead) {
		c.ahead = farNewest
	}
	return c
}

// ExpireGoneBoards closes open, unmarked, unworked-on postings whose board
// prefix is in gonePrefixes when opt.Enabled is true. It applies clock-skew
// guards and never closes Protected or WorkedOn postings.
func ExpireGoneBoards(ctx context.Context, l ledger.Ledger, gonePrefixes map[string]bool, now time.Time, opt GoneExpiryOptions) (GoneExpiryReport, error) {
	var rep GoneExpiryReport
	if !opt.Enabled || len(gonePrefixes) == 0 {
		return rep, nil
	}
	if err := ctx.Err(); err != nil {
		return rep, err
	}
	all := l.All()
	var open []ledger.Record
	for _, r := range all {
		if !closed(r.Status) && gonePrefixes[BoardPrefix(r.Key)] {
			open = append(open, r)
		}
	}
	rep.Open = len(open)
	if len(open) == 0 {
		return rep, nil
	}
	if clock := goneClockEvidence(all, gonePrefixes, now); clock.behind {
		rep.ClockBehind, rep.ClockSetBack, rep.ClockAhead = true, clock.setBack, clock.ahead
		return rep, nil
	}
	var evs []ledger.Event
	for _, r := range open {
		if err := ctx.Err(); err != nil {
			return rep, err
		}
		if (opt.Protected != nil && opt.Protected(r.Key)) || (opt.WorkedOn != nil && opt.WorkedOn(r.Key)) {
			rep.Protected++
			continue
		}
		ann := clearMissMarks(map[string]string{
			DiedFromKey:          string(r.Status),
			ledger.MissedRunsKey: "0",
		})
		evs = append(evs, ledger.Event{
			V:           ledger.SchemaVersion,
			At:          now,
			Key:         r.Key,
			Status:      posting.Dead,
			Annotations: ann,
			Reason:      fmt.Sprintf("board returned 404 past grace window (%s)", BoardGone404),
		})
	}
	if len(evs) == 0 {
		return rep, nil
	}
	if _, err := appendBatched(ctx, l, evs); err != nil {
		return rep, err
	}
	rep.Closed = len(evs)
	return rep, nil
}
