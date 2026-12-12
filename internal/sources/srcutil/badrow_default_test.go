package srcutil

import (
	"context"
	"errors"
	"testing"

	"github.com/bharathvbcr/Vani/internal/sources"
)

// A row error marked with MarkBadRow is a bad row by default (DetailStep.BadRow
// nil). It must be skipped within the bound on both the sequential and the
// concurrent path, not read as a terminal error that "did not end the step".
func TestDetailStepDefaultMarkBadRowIsNotTerminal(t *testing.T) {
	for _, conc := range []int{0, 4} {
		ctx := WithBadRowSink(context.Background(), func(sources.Board, int, string) {})
		d, _ := stepOf(20, 20, 0, map[int]error{0: MarkBadRow(errors.New("empty title"))})
		d.Concurrency = conc
		if d.BadRow != nil {
			t.Fatal("precondition: BadRow must be nil so the default applies")
		}
		res, err := d.Run(ctx)
		if err != nil {
			t.Fatalf("concurrency %d: %v", conc, err)
		}
		if res.Bad != 1 || res.Fetched != 19 {
			t.Fatalf("concurrency %d: %+v, want Bad 1 Fetched 19", conc, res)
		}
	}
}
