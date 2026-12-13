package srcutil

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/bharathvbcr/Vani/internal/posting"
	"github.com/bharathvbcr/Vani/internal/sources"
)

const defaultDetailDrainWindow = 5 * time.Second

// detailDrainWindow bounds how long in-flight earlier workers (n < limitedN)
// may finish after an out-of-order ErrRateLimited while the host is cooling.
// Tests may override it to exercise drain timeout without waiting in real time.
var detailDrainWindow = defaultDetailDrainWindow

// heldWhy is the reason a listing reports when it leaves out stored postings
// whose unusable text was not re-read (Rows.Hold).
const heldWhy = "stored posting text unreadable and not re-read this run; held for a later run"

// ErrCannotHold is a detail step that must leave out stored postings it could
// not re-read (unusable text past the request limit) with no BadRowSink to
// report them as a shortfall: listing them unread would store an empty text,
// and omitting them quietly would age them as absent.
var ErrCannotHold = errors.New("stored postings with unreadable text could not be re-read within the detail limit, and the caller cannot hold a short listing")

// DetailStep is the loop every bounded-detail adapter runs over a DetailPlan:
// reuse the stored rows, request each row of Plan.Fetch in order, bound the
// requests that came back gone (MaxGone, and a board whose every request was
// gone with nothing reused), bound the ones that missed transiently
// (DetailMisses), stop at a rate limit (below), and keep the postings in
// listing order.
//
// A detail request the host rate limited (ErrRateLimited, after the retries the
// budgets allowed) ends the step's requests: every later request would go to
// the same host, which the run's HostThrottle now holds as limited. The listing
// itself was read, so it is kept rather than thrown away with the board (before
// 2026-12-03 one detail 429 failed NVIDIA's board with 1134 rows listed and 871
// reused). The rows not answered are left for a later run under the guards a
// transient miss has: a stored row is returned as stored, a new row is left out
// only where CanDefer (and LeftOut) allow, and an unusable stored row is held
// only where a BadRowSink can report it. Each counts as Unanswered, so the board
// reads as partial in the run report, never as a clean read. Where a guard
// refuses, or nothing was answered or reused at all, the board fails with the
// rate limit as before. What differs between
// adapters (the request, what "gone" is, how a stored row is returned, what an
// accepted posting must also satisfy, and how errors read) stays in the
// adapter, behind these fields.
type DetailStep struct {
	// Board is the board being listed: where the step reports the stored
	// postings it holds (Rows.Hold).
	Board sources.Board
	// Rows is how many rows were listed; Plan indexes into them.
	Rows int
	Plan DetailPlan
	// PriorTotal, when > 0, is the number of rows already counted by an earlier
	// stage of this listing (such as a search stage using srcutil.Rows). When
	// PriorTotal > 0 or PriorSkipped > 0, DetailStep bounds combined prior and
	// detail bad rows against the full listing total via NewRowsAfter and does
	// not re-add already-counted rows to CountBadRows. When both are zero,
	// single-stage adapters keep their existing len(Plan.Fetch) bound and
	// CountBadRows accounting unchanged.
	PriorTotal int
	// PriorSkipped is the number of bad rows the earlier stage already skipped.
	PriorSkipped int
	// CanDefer is whether a new row may be left out when its request misses
	// (see DetailMisses).
	CanDefer bool
	// Concurrency bounds how many Fetch calls may be in flight at once.
	// Values <= 1 (the zero-value default) run the sequential loop unchanged.
	// Callers enabling Concurrency > 1 must provide a concurrency-safe Fetch
	// function; all other hooks (Reuse, LeftOut, Accepted, GoneErr, FetchErr,
	// DoneErr) and DetailResult mutations still run on the coordinator
	// goroutine in Plan.Fetch order.
	Concurrency int
	// Host, when set, names the detail host to watch in ctx's HostThrottle so
	// runConcurrent stops dispatching and cancels in-flight workers immediately
	// if another board blocks the host. When empty, the host is inferred from
	// the first *RateLimitedError returned by Fetch.
	Host string

	// Fetch requests row i's detail and builds its posting. A nil posting with
	// a nil error is an answered row the board does not list (Skipped).
	Fetch func(ctx context.Context, i int) (*posting.Posting, error)
	// Reuse returns the stored posting of row i, ready to list (seen time,
	// relocated place). It is called for every Plan.Reuse row and for a stored
	// row whose request missed; the adapter counts what it needs inside it.
	Reuse func(i int) posting.Posting

	// Gone is the error Fetch returns for a row closed since the listing. Nil
	// when no row can be gone. A gone row is left out, within the bound.
	Gone error
	// GoneErr is the board's error when more rows are gone than MaxGone allows,
	// or all of them are with nothing reused. Required with Gone.
	GoneErr func(gone, fetch int) error
	// BadRow, when set, reports whether a non-rate-limit, non-Gone error from
	// Fetch is a malformed detail row (such as an empty title, invalid URL, or
	// unparseable date) rather than a board or transport failure. When nil,
	// Run checks IsBadRow(err) by default. Matching errors are passed to the
	// step's Rows.Bad (requiring a BadRowSink and bounded by
	// MaxGone(len(Plan.Fetch))); a rejection, or every fetched row being bad
	// with nothing reused, fails the board through FetchErr.
	BadRow func(error) bool
	// FetchErr words the error for a failed request of row i that fails the
	// board. Nil leaves the error as it is. It receives, when the miss bound
	// was what refused, an error wrapping ErrTooManyMisses.
	FetchErr func(i int, err error) error
	// DoneErr words the error of a step whose requests were all missed, gone,
	// or bad, with nothing reused (ErrNothingAnswered). Nil leaves it as it is.
	DoneErr func(err error) error
	// LeftOut, when set, is asked before a missed new row is left out; an
	// error fails the board. It is for a caller that knows the row may be one
	// whose posting is stored, which leaving out would age as absent.
	LeftOut func(i int, err error) error
	// Accepted, when set, sees each posting a request returned, after it is
	// counted; an error fails the board.
	Accepted func(n, i int, p posting.Posting) error
}

// DetailResult is what a DetailStep did. It is returned with an error too, so a
// caller's report counts what ran before the failure.
type DetailResult struct {
	// Slots holds each row's posting, nil for a row that is not listed.
	Slots []*posting.Posting
	// Reused rows were returned as stored with no request. Fetched rows were
	// new and answered; Refreshed ones were stored and re-read; Skipped ones
	// answered but are not listed; Gone ones were closed since the listing.
	Reused, Fetched, Refreshed, Skipped, Gone int
	// Unanswered rows missed transiently, or were not requested after the
	// host rate limited the step; LeftOut of them were new rows (not listed),
	// the rest stored rows returned as stored or held.
	Unanswered, LeftOut int
	// Held unusable stored rows were not listed, being past the request limit
	// (Plan.Held) or missed on their re-read. They were reported to the
	// BadRowSink as a shortfall, so the listing reads as short and their stored
	// postings are kept, not aged.
	Held int
	// Bad rows returned a detail error matched by DetailStep.BadRow and were
	// skipped via Rows.Bad (reported to the BadRowSink as a shortfall).
	Bad int
}

// DetailStats counts what one bounded-detail List did. Every listed row is
// counted once across Reused, Fetched, Refreshed, Skipped, Prefiltered,
// Deferred, Gone, Unanswered, Held, and Bad.
type DetailStats struct {
	Listed      int `json:"listed"`
	Reused      int `json:"reused"`
	Fetched     int `json:"fetched"`
	Refreshed   int `json:"refreshed,omitempty"`
	Skipped     int `json:"skipped,omitempty"`
	Prefiltered int `json:"prefiltered,omitempty"`
	Deferred    int `json:"deferred,omitempty"`
	Gone        int `json:"gone,omitempty"`
	Unanswered  int `json:"unanswered,omitempty"`
	Held        int `json:"held,omitempty"`
	Bad         int `json:"bad,omitempty"`
}

// Stats summarizes a DetailResult alongside the listing and plan counts.
func (r DetailResult) Stats(listed, deferred, prefiltered int) DetailStats {
	return DetailStats{
		Listed:      listed,
		Reused:      r.Reused,
		Fetched:     r.Fetched,
		Refreshed:   r.Refreshed,
		Skipped:     r.Skipped,
		Prefiltered: prefiltered,
		Deferred:    deferred,
		Gone:        r.Gone,
		Unanswered:  r.Unanswered,
		Held:        r.Held,
		Bad:         r.Bad,
	}
}

// Run does the step. ctx is checked before every request. The error is the
// board's failure: ctx's, GoneErr's, FetchErr's, LeftOut's or Accepted's, or
// the miss bound's (ErrNothingAnswered, from DetailMisses.Done).
func (d DetailStep) Run(ctx context.Context) (DetailResult, error) {
	res := DetailResult{Slots: make([]*posting.Posting, d.Rows)}
	reuse := func(i int) {
		p := d.Reuse(i)
		res.Slots[i] = &p
	}
	for _, i := range d.Plan.Reuse {
		reuse(i)
		res.Reused++
	}
	// The bad-row bound of this step is on the rows it fetches (a tenth of
	// len(Plan.Fetch)) for single-stage adapters, while the listing's counter
	// (CountBadRows) must see every listed row so the run bounds this step and
	// storableListing together out of the whole listing. When an earlier stage
	// already counted rows and/or skipped bad rows (PriorTotal / PriorSkipped),
	// NewRowsAfter bounds the combined skips against the whole listing total
	// without re-adding already-counted rows to listingCounter.total.
	var bad *Rows
	if d.PriorTotal > 0 || d.PriorSkipped > 0 {
		priorSkipped := max(d.PriorSkipped, 0)
		total := max(d.PriorTotal, d.Rows+priorSkipped)
		bad = NewRowsAfter(ctx, d.Board, 0, priorSkipped)
		bad.total = total
		if extra := total - max(d.PriorTotal, 0); extra > 0 {
			if c, _ := ctx.Value(countKey{}).(*listingCounter); c != nil {
				c.total.Add(int64(extra))
			}
		}
	} else {
		bad = NewRows(ctx, d.Board, len(d.Plan.Fetch))
		if rest := d.Rows - len(d.Plan.Fetch); rest > 0 {
			if c, _ := ctx.Value(countKey{}).(*listingCounter); c != nil {
				c.total.Add(int64(rest))
			}
		}
	}
	if len(d.Plan.Held) > 0 && !bad.CanHold() {
		return res, fmt.Errorf("%w (%d held)", ErrCannotHold, len(d.Plan.Held))
	}
	res.Held = len(d.Plan.Held)
	misses := NewDetailMisses(d.Plan, d.CanDefer)
	misses.canHold = bad.CanHold()
	allowed := MaxGone(len(d.Plan.Fetch))
	limitedAt := -1 // the Plan.Fetch index whose request was rate limited
	var limited error
	cutStored := 0 // stored rows returned as stored after it
	commit := func(n, i int, p *posting.Posting, err error) (stop bool, ferr error) {
		switch {
		case err != nil && ctx.Err() == nil && errors.Is(err, ErrRateLimited):
			stored, lerr := d.leaveRest(&res, reuse, bad.CanHold(), n, err)
			if lerr != nil {
				return false, lerr
			}
			limitedAt, limited, cutStored = n, err, stored
			return true, nil
		case err != nil && d.Gone != nil && errors.Is(err, d.Gone):
			// Closed between the listing and its detail; leaving it out is the
			// truth. Many at once is the detail endpoint failing, not postings
			// closing, and would empty a healthy board.
			if res.Gone++; res.Gone > allowed || (res.Gone == len(d.Plan.Fetch) && res.Reused == 0) {
				return false, d.GoneErr(res.Gone, len(d.Plan.Fetch))
			}
			return false, nil
		case err != nil && ctx.Err() == nil && d.isBadRow(err):
			if ferr := bad.Bad(err); ferr != nil {
				return false, d.fetchErr(i, ferr)
			}
			res.Bad++
			if res.Bad == len(d.Plan.Fetch) && res.Reused == 0 {
				return false, d.fetchErr(i, err)
			}
			return false, nil
		case err != nil:
			// A partial listing would age healthy postings as absent, so only a
			// transient miss the plan can absorb is left for a later run.
			if !misses.Take(ctx, n, err) {
				err = misses.Refusal(ctx, n, err)
				if d.FetchErr != nil {
					err = d.FetchErr(i, err)
				}
				return false, err
			}
			if d.Plan.unusableAt(n) {
				res.Held++
			} else if n >= d.Plan.New {
				reuse(i)
			} else {
				res.LeftOut++
				if d.LeftOut != nil {
					if err := d.LeftOut(i, err); err != nil {
						return false, err
					}
				}
			}
			res.Unanswered++
			return false, nil
		case p == nil:
			res.Skipped++
			return false, nil
		case n >= d.Plan.New:
			res.Refreshed++
		default:
			res.Fetched++
		}
		if d.Accepted != nil {
			if err := d.Accepted(n, i, *p); err != nil {
				return false, err
			}
		}
		res.Slots[i] = p
		return false, nil
	}
	if d.Concurrency <= 1 || len(d.Plan.Fetch) <= 1 {
		for n, i := range d.Plan.Fetch {
			if err := ctx.Err(); err != nil {
				return res, err
			}
			p, err := d.Fetch(ctx, i)
			stop, ferr := commit(n, i, p, err)
			if ferr != nil {
				return res, ferr
			}
			if stop {
				break
			}
		}
	} else {
		if err := d.runConcurrent(ctx, commit); err != nil {
			return res, err
		}
	}
	if limited != nil && res.Fetched+res.Refreshed+res.Skipped+res.Reused+cutStored == 0 {
		// Nothing answered and nothing stored to show: the board has no
		// listing but the rate limit's, so it is rate limited as before.
		return res, d.fetchErr(d.Plan.Fetch[limitedAt], limited)
	}
	err := misses.Done(res.Fetched + res.Refreshed + res.Skipped)
	if err == nil && res.Bad > 0 && res.Fetched+res.Refreshed+res.Skipped+res.Reused+cutStored == 0 {
		err = fmt.Errorf("%w (%d bad)", ErrNothingAnswered, res.Bad)
	}
	if err != nil && d.DoneErr != nil {
		err = d.DoneErr(err)
	}
	if err == nil {
		// Reported last, so a step that fails reports nothing (Rows.Done).
		bad.Hold(res.Held, heldWhy)
		err = bad.Done()
	}
	return res, err
}

type detailFetchOut struct {
	n   int
	p   *posting.Posting
	err error
}

// adaptiveRampStreak is the number of consecutive HTTP 200 responses required
// before concurrencyGate increases its active permit limit by 1.
const adaptiveRampStreak = 4

// concurrencyGate is a stdlib-only AIMD adaptive concurrency controller for
// DetailStep. It starts at maxLimit, halves the active permit ceiling on HTTP
// 429 down to a floor of 1, increments by 1 up to maxLimit after
// adaptiveRampStreak consecutive HTTP 200 responses, and drops to 0 on a
// terminal error so no further work is dispatched. Every blocking wait selects
// on ctx.Done() to avoid goroutine leaks.
type concurrencyGate struct {
	mu       sync.Mutex
	maxLimit int
	limit    int
	inFlight int
	streak   int
	stopped  bool
	notify   chan struct{}
}

func newConcurrencyGate(maxLimit int) *concurrencyGate {
	if maxLimit < 1 {
		maxLimit = 1
	}
	return &concurrencyGate{
		maxLimit: maxLimit,
		limit:    maxLimit,
		notify:   make(chan struct{}),
	}
}

func (g *concurrencyGate) wakeLocked() {
	close(g.notify)
	g.notify = make(chan struct{})
}

// Acquire blocks until an active permit is available, the gate is stopped
// (limit dropped to 0), or ctx is canceled. It returns true when a permit was
// acquired.
func (g *concurrencyGate) Acquire(ctx context.Context) bool {
	for {
		if ctx.Err() != nil {
			return false
		}
		g.mu.Lock()
		if g.stopped || g.limit <= 0 {
			g.mu.Unlock()
			return false
		}
		if g.inFlight < g.limit {
			g.inFlight++
			g.mu.Unlock()
			return true
		}
		wait := g.notify
		g.mu.Unlock()
		select {
		case <-wait:
		case <-ctx.Done():
			return false
		}
	}
}

// Release returns an acquired permit and wakes waiting Acquire callers when
// capacity is available.
func (g *concurrencyGate) Release() {
	g.mu.Lock()
	if g.inFlight > 0 {
		g.inFlight--
	}
	if !g.stopped && g.inFlight < g.limit {
		g.wakeLocked()
	}
	g.mu.Unlock()
}

// OnStatus adjusts the active permit limit from an observed HTTP status code.
func (g *concurrencyGate) OnStatus(status int) {
	switch status {
	case http.StatusTooManyRequests:
		g.OnRateLimit()
	case http.StatusOK:
		g.OnSuccess()
	}
}

// OnRateLimit performs multiplicative decrease: halves the active permit limit
// down to 1 (unless already stopped at 0) and resets the success streak.
func (g *concurrencyGate) OnRateLimit() {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.stopped {
		return
	}
	g.streak = 0
	if next := max(1, g.limit/2); next < g.limit {
		g.limit = next
	}
}

// OnSuccess records an HTTP 200 and performs additive increase (+1 up to
// maxLimit) after adaptiveRampStreak consecutive successes.
func (g *concurrencyGate) OnSuccess() {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.stopped {
		return
	}
	if g.limit >= g.maxLimit {
		g.streak = 0
		return
	}
	g.streak++
	if g.streak >= adaptiveRampStreak {
		g.streak = 0
		g.limit++
		if g.inFlight < g.limit {
			g.wakeLocked()
		}
	}
}

// Stop drops the permit limit to 0 and wakes all waiting Acquire callers.
func (g *concurrencyGate) Stop() {
	g.mu.Lock()
	if !g.stopped {
		g.stopped = true
		g.limit = 0
		g.streak = 0
		g.wakeLocked()
	}
	g.mu.Unlock()
}

// Limit returns the current active permit limit.
func (g *concurrencyGate) Limit() int {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.limit
}

// isTerminalErr reports whether err from Fetch ends the step immediately
// (ErrRateLimited or any non-Gone, non-BadRow, non-Transient error) rather
// than being absorbable in commit order.
func (d DetailStep) isTerminalErr(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, ErrRateLimited) {
		return true
	}
	if d.Gone != nil && errors.Is(err, d.Gone) {
		return false
	}
	if d.isBadRow(err) {
		return false
	}
	return !Transient(err)
}

// runConcurrent fans Fetch calls across min(d.Concurrency, len(d.Plan.Fetch))
// workers and delivers their answers to commit on the coordinator goroutine in
// exact Plan.Fetch order. At most workers fetches are dispatched ahead of the
// next uncommitted index.
//
// A terminal error (isTerminalErr) from row N stops the step early, but only
// past N: no request after N is started, and the requests after N already in
// flight are canceled. The requests before N run to their own end and are
// committed, so the answers in flight or already received before the terminal
// row are kept, and the outcome is the sequential loop's whatever the order
// the answers arrive in. A terminal answer from an earlier row moves the cut
// down to it. For ErrRateLimited, in-flight earlier workers (n < limitedN) are
// bounded by detailDrainWindow and canceled immediately if HostThrottle
// transitions the host to hostBlocked. A stop or error from commit cancels
// every request still in flight and waits for all workers to finish before
// returning.
func (d DetailStep) runConcurrent(ctx context.Context, commit func(n, i int, p *posting.Posting, err error) (bool, error)) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	total := len(d.Plan.Fetch)
	workers := min(d.Concurrency, total)
	// gate adapts how many of the workers may have a request out at once
	// (AIMD on the 200s and 429s the step's requests see); it never exceeds
	// workers.
	gate := newConcurrencyGate(workers)
	workCtx, cancelWork := context.WithCancel(withStatusHook(ctx, gate.OnStatus))
	dispatchCtx, cancelDispatch := context.WithCancel(workCtx)
	done := make(chan struct{})
	slots := make(chan struct{}, workers)
	for range workers {
		slots <- struct{}{}
	}
	jobs := make(chan int)
	results := make(chan detailFetchOut, workers)

	// cut is the first Plan.Fetch index no request may start for: one past the
	// earliest terminal answer seen, total until there is one. inflight holds
	// the cancel of each request running, so a cut cancels only those past it.
	var (
		cutMu           sync.Mutex
		cut             = total
		inflight        = make(map[int]context.CancelFunc, workers)
		earlierCanceled bool

		feederWG, workerWG sync.WaitGroup
		panicMu            sync.Mutex
		panicVal           any
		panicked           bool
	)
	begin := func(n int) (fctx context.Context, ok bool, canceledEarly bool) {
		cutMu.Lock()
		defer cutMu.Unlock()
		if workCtx.Err() != nil {
			return nil, false, false
		}
		if earlierCanceled && n < cut {
			return nil, false, true
		}
		if n >= cut {
			return nil, false, false
		}
		fctx, fcancel := context.WithCancel(workCtx)
		inflight[n] = fcancel
		return fctx, true, false
	}
	end := func(n int) {
		cutMu.Lock()
		fcancel := inflight[n]
		delete(inflight, n)
		cutMu.Unlock()
		if fcancel != nil {
			fcancel()
		}
	}
	cutAfter := func(n int) {
		cutMu.Lock()
		defer cutMu.Unlock()
		if n+1 >= cut {
			return
		}
		cut = n + 1
		for k, fcancel := range inflight {
			if k > n {
				fcancel()
			}
		}
	}
	dispatchable := func(n int) bool {
		cutMu.Lock()
		defer cutMu.Unlock()
		return !earlierCanceled && n < cut
	}

	var (
		drainCtx    context.Context
		cancelDrain context.CancelFunc
		drainTimer  *time.Timer
		drainC      <-chan time.Time
		blockedCh   <-chan struct{}
		watchedHost string
	)
	stopDrain := func() {
		if drainTimer != nil {
			drainTimer.Stop()
			drainTimer = nil
			drainC = nil
		}
		if cancelDrain != nil {
			cancelDrain()
			cancelDrain = nil
		}
		blockedCh = nil
	}

	cleaned := false
	cleanup := func() {
		if cleaned {
			return
		}
		cleaned = true
		stopDrain()
		cancelWork()
		close(done)
		workerWG.Wait()
		feederWG.Wait()
	}
	defer cleanup()

	feederWG.Add(1)
	go func() {
		defer feederWG.Done()
		defer close(jobs)
		for n := range total {
			select {
			case <-slots:
			case <-dispatchCtx.Done():
				return
			}
			if !dispatchable(n) {
				return
			}
			if !gate.Acquire(dispatchCtx) {
				return
			}
			if !dispatchable(n) {
				gate.Release()
				return
			}
			select {
			case jobs <- n:
			case <-dispatchCtx.Done():
				gate.Release()
				return
			}
		}
	}()

	for range workers {
		workerWG.Add(1)
		go func() {
			defer func() {
				if r := recover(); r != nil {
					panicMu.Lock()
					if !panicked {
						panicVal = r
						panicked = true
					}
					panicMu.Unlock()
					cancelWork()
				}
				workerWG.Done()
			}()
			for n := range jobs {
				fctx, ok, canceledEarly := begin(n)
				if !ok {
					gate.Release()
					if canceledEarly {
						select {
						case results <- detailFetchOut{n: n, err: context.Canceled}:
						case <-done:
							return
						}
					}
					continue
				}
				p, err := func() (*posting.Posting, error) {
					defer gate.Release()
					defer end(n)
					return d.Fetch(fctx, d.Plan.Fetch[n])
				}()
				if err != nil && ctx.Err() == nil && errors.Is(err, ErrRateLimited) {
					cancelDispatch()
					cutAfter(n)
				}
				select {
				case results <- detailFetchOut{n: n, p: p, err: err}:
				case <-done:
					return
				}
			}
		}()
	}

	go func() {
		workerWG.Wait()
		close(results)
	}()

	var (
		retErr       error
		stopAt       = total // the earliest terminal row seen; rows past it are never committed
		pending      = make(map[int]detailFetchOut)
		limitedN     = -1
		limitedErr   error
		drainedEarly bool
	)

	watchHost := func(host string) {
		host = strings.ToLower(host)
		if host == "" || watchedHost != "" || drainedEarly {
			return
		}
		watchedHost = host
		if drainCtx == nil {
			drainCtx, cancelDrain = context.WithCancel(ctx)
		}
		blockedCh = WatchHost(drainCtx, watchedHost)
	}

	cancelEarlier := func() {
		if drainedEarly {
			return
		}
		drainedEarly = true
		stopDrain()
		cancelDispatch()
		cutMu.Lock()
		earlierCanceled = true
		for k, fcancel := range inflight {
			if limitedN < 0 || k < limitedN {
				fcancel()
			}
		}
		cutMu.Unlock()
	}

	cancelOnExternalBlock := func() {
		if limitedErr == nil && watchedHost != "" {
			if err := HostBlocked(ctx, watchedHost, http.MethodGet, "https://"+watchedHost+"/"); err != nil {
				limitedErr = err
			}
		}
		cancelEarlier()
	}

	onRateLimited := func(n int, err error) {
		if limitedN < 0 || n < limitedN {
			limitedN = n
			limitedErr = err
		}
		cancelDispatch()
		cutAfter(limitedN)

		if !drainedEarly {
			var rl *RateLimitedError
			if errors.As(err, &rl) && rl.Host != "" {
				watchHost(rl.Host)
			}
			if blockedCh != nil {
				select {
				case <-blockedCh:
					cancelEarlier()
					return
				default:
				}
			}
			if drainTimer == nil {
				drainTimer = time.NewTimer(detailDrainWindow)
				drainC = drainTimer.C
			}
		}
	}

	if d.Host != "" {
		watchHost(d.Host)
		if blockedCh != nil {
			select {
			case <-blockedCh:
				cancelOnExternalBlock()
			default:
			}
		}
	}

loop:
	for next := 0; next < total; {
		if next > stopAt {
			// commit of the terminal row returned neither a stop nor an error:
			// the rows past it were canceled, so they have no answer to commit.
			retErr = d.fetchErr(d.Plan.Fetch[stopAt], fmt.Errorf("detail step: terminal error at row %d did not end the step", stopAt))
			break
		}
		r, ok := pending[next]
		if !ok {
			select {
			case got, open := <-results:
				if !open {
					if drainedEarly && limitedErr != nil && ctx.Err() == nil {
						_, ferr := commit(next, d.Plan.Fetch[next], nil, limitedErr)
						retErr = ferr
					} else if err := ctx.Err(); err != nil {
						retErr = err
					} else if !panicked {
						retErr = fmt.Errorf("detail step: requests ended with row %d of %d unanswered", next, total)
					}
					break loop
				}
				if got.n > stopAt {
					continue // canceled by the cut; never committed
				}
				pending[got.n] = got
				if ctx.Err() == nil && d.isTerminalErr(got.err) {
					if got.n < stopAt {
						stopAt = got.n
						cutAfter(got.n)
						gate.Stop()
					}
					if errors.Is(got.err, ErrRateLimited) {
						onRateLimited(got.n, got.err)
					}
				}
				continue
			case <-blockedCh:
				if limitedN >= 0 {
					cancelEarlier()
				} else {
					cancelOnExternalBlock()
				}
				continue
			case <-drainC:
				cancelEarlier()
				continue
			}
		}
		delete(pending, next)
		if err := ctx.Err(); err != nil {
			retErr = err
			break
		}
		if drainedEarly && limitedErr != nil && r.err != nil && errors.Is(r.err, context.Canceled) {
			r.p = nil
			r.err = limitedErr
		}
		stop, ferr := commit(next, d.Plan.Fetch[next], r.p, r.err)
		if ferr != nil {
			retErr = ferr
			break
		}
		if stop {
			break
		}
		next++
		slots <- struct{}{}
	}
	cleanup()
	if panicked {
		panic(panicVal)
	}
	return retErr
}

// leaveRest leaves Plan.Fetch[n:] for a later run after the request for
// Plan.Fetch[n] was rate limited (err), under a transient miss's guards (see
// DetailStep). It returns how many stored rows it returned as stored, or the
// board's error when a row may not be left out.
func (d DetailStep) leaveRest(res *DetailResult, reuse func(int), canHold bool, n int, err error) (int, error) {
	stored := 0
	for k := n; k < len(d.Plan.Fetch); k++ {
		i := d.Plan.Fetch[k]
		switch {
		case d.Plan.unusableAt(k):
			if !canHold {
				return 0, d.fetchErr(d.Plan.Fetch[n], err)
			}
			res.Held++
		case k >= d.Plan.New:
			reuse(i)
			stored++
		default:
			if !d.CanDefer {
				return 0, d.fetchErr(d.Plan.Fetch[n], err)
			}
			if d.LeftOut != nil {
				if lerr := d.LeftOut(i, err); lerr != nil {
					return 0, lerr
				}
			}
			res.LeftOut++
		}
		res.Unanswered++
	}
	return stored, nil
}

// isBadRow reports whether err is a row-level detail validation failure using
// d.BadRow when set, or IsBadRow by default.
func (d DetailStep) isBadRow(err error) bool {
	if d.BadRow != nil {
		return d.BadRow(err)
	}
	return IsBadRow(err)
}

// fetchErr is FetchErr's wording of err for row i, or err itself.
func (d DetailStep) fetchErr(i int, err error) error {
	if d.FetchErr != nil {
		return d.FetchErr(i, err)
	}
	return err
}

// Postings is the listed postings of slots, in order.
func Postings(slots []*posting.Posting) []posting.Posting {
	out := make([]posting.Posting, 0, len(slots))
	for _, p := range slots {
		if p != nil {
			out = append(out, *p)
		}
	}
	return out
}

// UniquePostings is Postings keeping the first posting of each key, for a
// source whose rows may name one posting twice.
func UniquePostings(slots []*posting.Posting) []posting.Posting {
	out := make([]posting.Posting, 0, len(slots))
	seen := make(map[posting.Key]bool, len(slots))
	for _, p := range slots {
		if p == nil || seen[p.Key] {
			continue
		}
		seen[p.Key] = true
		out = append(out, *p)
	}
	return out
}
