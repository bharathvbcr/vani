package srcutil

import (
	"context"

	"github.com/bharathvbcr/Vani/internal/sources"
)

type shortfallKey struct{}

// ShortfallSink receives, once per successful listing of board b, how many
// counted rows a paginated adapter tolerated missing (for example, when a
// trailing page ended empty within the adapter's shortfall allowance). Unlike
// BadRowSink, these rows were not unreadable and do not set BadRows; the
// reconciler folds the listing with ReconcileShort rather than
// ReconcileUnreadable.
type ShortfallSink func(b sources.Board, short int)

// WithShortfallSink returns ctx carrying sink. A nil sink is no sink.
func WithShortfallSink(ctx context.Context, sink ShortfallSink) context.Context {
	if sink == nil {
		return ctx
	}
	return context.WithValue(ctx, shortfallKey{}, sink)
}

// ReportShortfall delivers short to the ShortfallSink on ctx, if any. It is a
// no-op when short <= 0, ctx is nil, or no sink is installed. Call it just
// before returning postings from a successful List call, after rows.Done() and
// board limit checks succeed, so a failed board never records a shortfall.
func ReportShortfall(ctx context.Context, b sources.Board, short int) {
	if short <= 0 || ctx == nil {
		return
	}
	sink, _ := ctx.Value(shortfallKey{}).(ShortfallSink)
	if sink == nil {
		return
	}
	sink(b, short)
}
