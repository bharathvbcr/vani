package adzuna

import (
	"context"
	"testing"

	"github.com/bharathvbcr/Vani/internal/posting"
	"github.com/bharathvbcr/Vani/internal/sources/pagertest"
	"github.com/bharathvbcr/Vani/internal/sources/srctest"
)

func TestFirstPageTotal(t *testing.T) {
	pagertest.Check(t, pagertest.Case{
		List: func(ctx context.Context, payload string) ([]posting.Posting, error) {
			d := srctest.NewFunc(func(r srctest.Request) (srctest.Reply, bool) {
				wire(t, r)
				return srctest.Reply{Status: 200, Body: []byte(payload)}, true
			})
			return newSource(t, d, Options{}).List(ctx, board)
		},
		Payload: func(total int, ids []int) string {
			rows := make([]string, len(ids))
			for i, id := range ids {
				rows[i] = rowJSON(idFor(id))
			}
			return string(pageBody(total, rows))
		},
		ErrShape: ErrShape,
	})
}
