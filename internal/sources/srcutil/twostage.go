package srcutil

import (
	"context"
	"errors"
	"fmt"

	"github.com/bharathvbcr/Vani/internal/sources"
)

// TwoStage describes a two-stage ATS listing: a listing stage that records
// malformed listing rows on a shared *Rows, followed by a DetailStep whose
// ParentRows is automatically wired to that *Rows.
type TwoStage struct {
	// Board is the board being listed. Passed to NewRows and applied to the
	// returned DetailStep when its Board is zero.
	Board sources.Board
	// List runs the listing stage (recording malformed listing rows on bad)
	// and builds the DetailStep for the surviving rows. Returning a non-nil
	// error aborts the board without running DetailStep or calling bad.Done.
	List func(ctx context.Context, bad *Rows) (DetailStep, error)
	// DoneErr, when set, wraps an error returned by bad.Done().
	DoneErr func(error) error
}

// RunTwoStage runs a two-stage listing with guaranteed bad-row lifecycle
// wiring: it creates *Rows via NewRows(ctx, ts.Board, 0), invokes ts.List with
// that *Rows, injects step.ParentRows = bad before calling step.Run(ctx), and
// calls bad.Done() only when step.Run returns a nil error.
//
// On a DetailStep failure, RunTwoStage returns the partial DetailResult alongside
// the error so the adapter's Report hook can still record partial counts, while
// suppressing bad.Done so no shortfall is reported for a failed board.
func RunTwoStage(ctx context.Context, ts TwoStage) (DetailResult, error) {
	bad := NewRows(ctx, ts.Board, 0)
	step, err := ts.List(ctx, bad)
	if err != nil {
		return DetailResult{}, err
	}
	if step.Board.ATS == "" && step.Board.Token == "" {
		step.Board = ts.Board
	}
	step.ParentRows = bad
	res, err := step.Run(ctx)
	if err != nil {
		return res, err
	}
	if err := bad.Done(); err != nil {
		if ts.DoneErr != nil {
			err = ts.DoneErr(err)
		}
		return res, err
	}
	return res, nil
}

// EachDecoded processes one DecodedSlice[T] page against bad. It counts all
// rows on the page up front (bad.Add(len(rows))) so MaxGone sees the full page
// size before any early row fails, routes per-row JSON decode errors
// (DecodedRow.Err, except ErrTooManyPostings which remains a hard error) to
// bad.Bad, and invokes fn for each decoded row.
//
// If fn returns an error marked with MarkBadRow, EachDecoded routes it to
// bad.Bad and continues when bad.Bad accepts it. Any unmarked error from fn is
// returned immediately as a hard board error. badOnPage is the number of rows
// on this page that were recorded via bad.Bad.
func EachDecoded[T any](rows DecodedSlice[T], bad *Rows, fn func(i int, v T) error) (badOnPage int, err error) {
	if bad == nil {
		bad = &Rows{}
	}
	bad.Add(len(rows))
	for i, dr := range rows {
		if dr.Err != nil {
			if errors.Is(dr.Err, ErrTooManyPostings) {
				return badOnPage, dr.Err
			}
			badOnPage++
			if ferr := bad.Bad(fmt.Errorf("row %d: %w", i, dr.Err)); ferr != nil {
				return badOnPage, ferr
			}
			continue
		}
		if ferr := fn(i, dr.Value); ferr != nil {
			if IsBadRow(ferr) {
				badOnPage++
				if berr := bad.Bad(ferr); berr != nil {
					return badOnPage, berr
				}
				continue
			}
			return badOnPage, ferr
		}
	}
	return badOnPage, nil
}
