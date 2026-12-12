package srcutil

import (
	"context"
	"testing"

	"github.com/bharathvbcr/Vani/internal/posting"
	"github.com/bharathvbcr/Vani/internal/sources"
)

func TestShortfallSinkDeliversPositiveCounts(t *testing.T) {
	wantBoard := sources.Board{ATS: posting.Himalayas, Token: "himalayas", Company: "Himalayas"}
	var calls int
	var gotBoard sources.Board
	var gotShort int
	ctx := WithShortfallSink(context.Background(), func(b sources.Board, short int) {
		calls++
		gotBoard = b
		gotShort += short
	})
	ReportShortfall(ctx, wantBoard, 3)
	if calls != 1 || gotBoard.ATS != wantBoard.ATS || gotBoard.Token != wantBoard.Token || gotBoard.Company != wantBoard.Company || gotShort != 3 {
		t.Fatalf("sink got calls=%d board=%+v short=%d, want 1, %+v, 3", calls, gotBoard, gotShort, wantBoard)
	}
}

func TestShortfallSinkIgnoresZeroNegativeAndMissing(t *testing.T) {
	b := sources.Board{ATS: posting.Adzuna, Token: "gb"}
	var calls int
	ctx := WithShortfallSink(context.Background(), func(sources.Board, int) {
		calls++
	})
	ReportShortfall(ctx, b, 0)
	ReportShortfall(ctx, b, -2)
	if calls != 0 {
		t.Fatalf("sink called %d times for non-positive shortfalls, want 0", calls)
	}

	// Missing sink and nil sink are no-ops.
	ReportShortfall(context.Background(), b, 5)
	ReportShortfall(WithShortfallSink(context.Background(), nil), b, 5)
	ReportShortfall(nil, b, 5) //nolint:staticcheck // explicitly testing nil context guard
}
