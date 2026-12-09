package srcutil

import (
	"context"
	"errors"
	"fmt"
	"sync"

	"github.com/bharathvbcr/Vani/internal/posting"
	"github.com/bharathvbcr/Vani/internal/sources"
)

// defaultDetailConcurrency is the worker count DetailStep.Run uses when
// Concurrency is unset (<= 0).
const defaultDetailConcurrency = 4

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
	// CanDefer is whether a new row may be left out when its request misses
	// (see DetailMisses).
	CanDefer bool
	// Concurrency bounds how many Fetch calls run at once. Values <= 0 default
	// to defaultDetailConcurrency (4); 1 runs strictly sequentially.
	Concurrency int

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
	// FetchErr words the error for a failed request of row i that fails the
	// board. Nil leaves the error as it is. It receives, when the miss bound
	// was what refused, an error wrapping ErrTooManyMisses.
	FetchErr func(i int, err error) error
	// DoneErr words the error of a step whose requests were all missed or
	// gone, with nothing reused (ErrNothingAnswered). Nil leaves it as it is.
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
	bad := NewRows(ctx, d.Board, d.Rows)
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

	commit := func(n int, p *posting.Posting, err error) (stop bool, ferr error) {
		i := d.Plan.Fetch[n]
		switch {
		case err != nil && ctx.Err() == nil && errors.Is(err, ErrRateLimited):
			stored, lerr := d.leaveRest(&res, reuse, bad.CanHold(), n, err)
			if lerr != nil {
				return true, lerr
			}
			limitedAt, limited, cutStored = n, err, stored
			return true, nil
		case err != nil && d.Gone != nil && errors.Is(err, d.Gone):
			// Closed between the listing and its detail; leaving it out is the
			// truth. Many at once is the detail endpoint failing, not postings
			// closing, and would empty a healthy board.
			if res.Gone++; res.Gone > allowed || (res.Gone == len(d.Plan.Fetch) && res.Reused == 0) {
				return true, d.GoneErr(res.Gone, len(d.Plan.Fetch))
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
				return true, err
			}
			if d.Plan.unusableAt(n) {
				res.Held++
			} else if n >= d.Plan.New {
				reuse(i)
			} else {
				res.LeftOut++
				if d.LeftOut != nil {
					if err := d.LeftOut(i, err); err != nil {
						return true, err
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
				return true, err
			}
		}
		res.Slots[i] = p
		return false, nil
	}

	if total := len(d.Plan.Fetch); total > 0 {
		concurrency := d.Concurrency
		if concurrency <= 0 {
			concurrency = defaultDetailConcurrency
		}
		if concurrency == 1 {
			for n, i := range d.Plan.Fetch {
				if err := ctx.Err(); err != nil {
					return res, err
				}
				p, err := d.Fetch(ctx, i)
				stop, ferr := commit(n, p, err)
				if ferr != nil {
					return res, ferr
				}
				if stop {
					break
				}
			}
		} else {
			if err := ctx.Err(); err != nil {
				return res, err
			}
			workers := min(concurrency, total)
			type fetchOutcome struct {
				n        int
				p        *posting.Posting
				err      error
				panicked bool
				panicVal any
			}
			workCtx, cancel := context.WithCancel(ctx)
			jobs := make(chan int, workers)
			results := make(chan fetchOutcome, workers)
			var wg sync.WaitGroup
			for range workers {
				wg.Add(1)
				go func() {
					defer wg.Done()
					for n := range jobs {
						if workCtx.Err() != nil {
							return
						}
						out := fetchOutcome{n: n}
						func() {
							defer func() {
								if r := recover(); r != nil {
									out.panicked = true
									out.panicVal = r
								}
							}()
							out.p, out.err = d.Fetch(workCtx, d.Plan.Fetch[n])
						}()
						select {
						case results <- out:
						case <-workCtx.Done():
							return
						}
					}
				}()
			}
			var (
				stopErr  error
				panicked bool
				panicVal any
			)
			func() {
				defer func() {
					cancel()
					close(jobs)
					wg.Wait()
				}()
				pending := make(map[int]fetchOutcome, workers)
				nextDispatch := 0
				nextCommit := 0
				for nextCommit < total {
					for nextDispatch < total && nextDispatch-nextCommit < workers {
						jobs <- nextDispatch
						nextDispatch++
					}
					out, ok := pending[nextCommit]
					if !ok {
						select {
						case got := <-results:
							if got.panicked {
								panicked = true
								panicVal = got.panicVal
								cancel()
								return
							}
							pending[got.n] = got
							continue
						case <-ctx.Done():
							stopErr = ctx.Err()
							return
						}
					}
					delete(pending, nextCommit)
					if err := ctx.Err(); err != nil {
						stopErr = err
						return
					}
					stop, ferr := commit(nextCommit, out.p, out.err)
					if ferr != nil {
						cancel()
						stopErr = ferr
						return
					}
					if stop {
						cancel()
						return
					}
					nextCommit++
				}
			}()
			if panicked {
				panic(panicVal)
			}
			if stopErr != nil {
				return res, stopErr
			}
		}
	}
	if limited != nil && res.Fetched+res.Refreshed+res.Skipped+res.Reused+cutStored == 0 {
		// Nothing answered and nothing stored to show: the board has no
		// listing but the rate limit's, so it is rate limited as before.
		return res, d.fetchErr(d.Plan.Fetch[limitedAt], limited)
	}
	err := misses.Done(res.Fetched + res.Refreshed + res.Skipped)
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
