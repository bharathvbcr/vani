package srcutil

import (
	"context"
	"errors"
	"fmt"
	"sync"

	"github.com/bharathvbcr/Vani/internal/sources"
)

type badRowError struct{ err error }

func (e badRowError) Error() string { return e.err.Error() }
func (e badRowError) Unwrap() error { return e.err }

// MarkBadRow marks err as a row-level validation failure (such as an empty
// title, invalid URL, unparseable date, or mismatched detail ID) that
// DetailStep may skip via Rows.Bad when a BadRowSink is installed. A nil error
// stays nil.
func MarkBadRow(err error) error {
	if err == nil || IsBadRow(err) {
		return err
	}
	return badRowError{err: err}
}

// IsBadRow reports whether err (or any error in its unwrap chain) was marked
// with MarkBadRow.
func IsBadRow(err error) bool {
	var br badRowError
	return errors.As(err, &br)
}

// Bad rows. A listing is a list of rows an adapter turns into postings, and
// one row that cannot become a posting (an empty title, a URL with a bad
// scheme, a date that does not parse) used to fail the whole board, so a board
// with one such row went unread, and its stored postings unreconciled, until
// the ATS fixed the row.
//
// A caller that can fold a short listing (the run: a listing that is short of
// what its board holds reconciles as a short one, whose stored postings it
// leaves out are held, not aged) installs a BadRowSink on the context. An
// adapter then skips a bad row, counts it, and the sink receives the count to
// report as the listing's shortfall. Without a sink an adapter fails on the
// first bad row as it always did: a caller that cannot hold what the listing
// leaves out must not be handed a listing that quietly leaves it out.
//
// More than a tenth of the rows bad (MaxGone, at least one) is the payload
// changing shape, not a few bad rows, and fails the board as before.

type badRowsKey struct{}

// BadRowSink receives, once per successful listing of board b, how many rows
// the adapter skipped and the first skipped row's error. The error text may
// hold the row's own content, which is untrusted: a sink that logs it bounds
// it and keeps it to one line.
type BadRowSink func(b sources.Board, skipped int, first string)

// WithBadRowSink returns ctx carrying sink. A nil sink is no sink.
func WithBadRowSink(ctx context.Context, sink BadRowSink) context.Context {
	if sink == nil {
		return ctx
	}
	return context.WithValue(ctx, badRowsKey{}, sink)
}

// Rows tracks the rows one listing stage skipped. It belongs to one stage of a
// List call and is not safe for concurrent use on its own, though multiple
// stages share a thread-safe listingCoordinator through ctx.
type Rows struct {
	sink       BadRowSink
	count      *listingCoordinator // the listing's coordinator (CountBadRows), or nil
	b          sources.Board
	total      int
	prior      int // rows an earlier stage of this listing skipped; counted against the bound, not reported
	skipped    int
	held       int
	first      string
	refinement bool // true when joined as a refinement stage (DetailStep.Run, storableListing)
}

// NewRows starts counting for an initial row-count stage of a listing of total
// rows on b. A paged listing that does not know its total yet passes 0 and
// calls Add as each page lands.
func NewRows(ctx context.Context, b sources.Board, total int) *Rows {
	sink, _ := ctx.Value(badRowsKey{}).(BadRowSink)
	count, _ := ctx.Value(countKey{}).(*listingCoordinator)
	if count != nil {
		count.registerInitial(total)
	}
	return &Rows{sink: sink, count: count, b: b, total: total}
}

// NewRowsAfter starts counting for a refinement stage of a listing of total
// rows on b, of which an earlier stage already skipped already. The bound is on
// both together, so two stages that each stay inside it cannot together leave
// out more than it allows; Done reports only the rows this Rows skipped, so the
// sum a sink receives across the stages stays exact. When ctx carries an active
// CountBadRows coordinator, NewRowsAfter joins it as a refinement stage without
// duplicating an earlier stage's row total and inherits any prior skips recorded
// on the coordinator.
func NewRowsAfter(ctx context.Context, b sources.Board, total, already int) *Rows {
	r := newRefinementRows(ctx, b, total, total)
	if a := max(already, 0); a > r.prior {
		r.prior = a
	}
	return r
}

// newRefinementRows starts a refinement stage (DetailStep.Run or
// storableListing) whose own local bound is stageTotal, while the listing-level
// coordinator tracks listingTotal once if no earlier stage already counted the
// listed rows.
func newRefinementRows(ctx context.Context, b sources.Board, stageTotal, listingTotal int) *Rows {
	sink, _ := ctx.Value(badRowsKey{}).(BadRowSink)
	count, _ := ctx.Value(countKey{}).(*listingCoordinator)
	r := &Rows{sink: sink, count: count, b: b, total: stageTotal}
	if count != nil {
		_, priorSkipped, _ := count.joinRefinement(listingTotal)
		r.prior = priorSkipped
		r.refinement = true
	}
	return r
}

// ListingCount is what every Rows an adapter started during one List call saw:
// the non-duplicated listing total, cumulative bad rows skipped, and held rows.
// Used says whether the adapter used Rows at all; 11 adapters do not, and their
// counts are zero.
type ListingCount struct {
	Total, Skipped int
	Held           int // stored postings the listing left out on purpose (Rows.Hold); not bad rows, never counted toward the bound
	Used           bool
}

// listingCoordinator coordinates row totals, skips, and holds across all stages
// of a single listing (initial search/page stages and refinement stages such as
// DetailStep.Run and storableListing). It holds only integer counters (never
// untrusted row payload content) and is safe for concurrent use.
type listingCoordinator struct {
	mu      sync.Mutex
	total   int
	skipped int
	held    int
	used    bool
}

func (c *listingCoordinator) registerInitial(n int) {
	c.mu.Lock()
	c.used = true
	c.total += max(n, 0)
	c.mu.Unlock()
}

func (c *listingCoordinator) addTotal(n int) {
	c.mu.Lock()
	c.total += n
	c.mu.Unlock()
}

func (c *listingCoordinator) joinRefinement(fallbackTotal int) (coordTotal, priorSkipped int, hadEarlier bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.used {
		return c.total, c.skipped, true
	}
	c.used = true
	c.total = max(fallbackTotal, 0)
	return c.total, c.skipped, false
}

func (c *listingCoordinator) addSkipped(n int) (total, skipped int) {
	c.mu.Lock()
	c.skipped += n
	t, s := c.total, c.skipped
	c.mu.Unlock()
	return t, s
}

func (c *listingCoordinator) addHeld(n int) {
	c.mu.Lock()
	c.held += n
	c.mu.Unlock()
}

func (c *listingCoordinator) snapshot() ListingCount {
	c.mu.Lock()
	defer c.mu.Unlock()
	return ListingCount{
		Total:   c.total,
		Skipped: c.skipped,
		Held:    c.held,
		Used:    c.used,
	}
}

type countKey struct{}

// CountBadRows returns ctx carrying an isolated per-listing coordinator, and
// the function that reads its snapshot. Initial stages (NewRows/Add) record the
// listing total, while refinement stages (DetailStep.Run and storableListing)
// join the coordinator without duplicating the total and automatically inherit
// prior-stage skips so every stage shares one listing-level 10% skip budget.
// The sink is untouched: each Rows still reports only its own skips, so the
// sums a sink receives stay exact. The coordinator belongs to this ctx: another
// List call has its own.
func CountBadRows(ctx context.Context) (context.Context, func() ListingCount) {
	c := &listingCoordinator{}
	return context.WithValue(ctx, countKey{}, c), c.snapshot
}

// EnsureBadRowCoordinator returns ctx unchanged if it already carries an active
// CountBadRows coordinator, or attaches a fresh coordinator scoped to this
// listing otherwise. Multi-stage adapters use this so direct List calls outside
// listOneBoard still enforce a single combined skip budget across stages.
func EnsureBadRowCoordinator(ctx context.Context) context.Context {
	if _, ok := ctx.Value(countKey{}).(*listingCoordinator); ok {
		return ctx
	}
	cctx, _ := CountBadRows(ctx)
	return cctx
}

// Add counts n more rows of the listing. Refinement stages do not add to the
// coordinator's listing total.
func (r *Rows) Add(n int) {
	r.total += n
	if r.count != nil && !r.refinement {
		r.count.addTotal(n)
	}
}

// Skipped is how many rows Bad has skipped so far. An adapter whose board
// counts its own rows adds it to the postings it kept, so a skipped row still
// counts as a row the board sent.
func (r *Rows) Skipped() int { return r.skipped }

// Bad is called with the error that made one row unusable. A nil return means
// the row is skipped and counted: the caller moves on to the next row. A
// non-nil return is the error to fail the board with, because no sink is
// installed or the skipped rows are already over the bound; it is err itself
// when there is no sink, so the failure reads as it always did.
func (r *Rows) Bad(err error) error {
	if r.sink == nil {
		return err
	}
	r.skipped++
	if r.first == "" || r.skipped == 1 {
		r.first = err.Error() // a bad row's error outranks a hold's constant reason
	}
	if r.count != nil {
		coordTotal, coordSkipped := r.count.addSkipped(1)
		if r.refinement {
			if r.skipped > MaxGone(r.total) {
				return r.overCounts(err, r.skipped, r.total)
			}
			effTotal := max(coordTotal, r.total)
			effSkipped := max(coordSkipped, r.skipped+r.prior)
			if effSkipped > MaxGone(effTotal) {
				return r.overCounts(err, effSkipped, effTotal)
			}
			return nil
		}
	}
	if r.skipped+r.prior > MaxGone(r.total) {
		return r.over(err)
	}
	return nil
}

// CanHold is whether a caller that can hold what a listing leaves out installed
// a sink, so Hold and Bad can report a shortfall rather than fail the board.
func (r *Rows) CanHold() bool { return r.sink != nil }

// Hold counts n stored postings the listing leaves out on purpose and must not
// age (their re-read was not made or did not answer), so the listing reads as
// short: the caller holds them. Unlike Bad it has no bound of its own: how many
// may be held is the caller's (the detail step's miss bound and request cap), and
// held rows do not count toward the bad-row bound. why is the one-line reason the
// sink receives when no row was skipped by Bad; it is constant text, never row
// content. Without a sink it holds nothing and returns false, and the caller must
// fail the board.
func (r *Rows) Hold(n int, why string) bool {
	if r.sink == nil {
		return false
	}
	if n > 0 {
		r.held += n
		if r.count != nil {
			r.count.addHeld(n)
		}
		if r.first == "" {
			r.first = why
		}
	}
	return true
}

func (r *Rows) over(err error) error {
	return r.overCounts(err, r.skipped+r.prior, r.total)
}

func (r *Rows) overCounts(err error, bad, total int) error {
	return fmt.Errorf("%w (%d bad rows of %d, over the %d the board may leave out)", err, bad, total, MaxGone(total))
}

// Done ends the listing. It returns an error when the rows skipped turn out to
// be over the bound (a paged listing learns its total only at the end), and
// otherwise reports the shortfall to the sink. Call it just before returning
// the postings, so a board that then fails reports nothing.
func (r *Rows) Done() error {
	if r.sink == nil {
		return nil
	}
	if r.refinement && r.count != nil {
		if r.skipped > MaxGone(r.total) {
			return r.overCounts(fmt.Errorf("rows could not be read: %s", r.first), r.skipped, r.total)
		}
		snap := r.count.snapshot()
		effTotal := max(snap.Total, r.total)
		effSkipped := max(snap.Skipped, r.skipped+r.prior)
		if effSkipped > MaxGone(effTotal) {
			return r.overCounts(fmt.Errorf("rows could not be read: %s", r.first), effSkipped, effTotal)
		}
	} else if r.skipped+r.prior > MaxGone(r.total) {
		return r.over(fmt.Errorf("rows could not be read: %s", r.first))
	}
	if r.skipped+r.held == 0 {
		return nil
	}
	r.sink(r.b, r.skipped+r.held, r.first)
	return nil
}
