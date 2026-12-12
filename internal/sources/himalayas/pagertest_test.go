package himalayas

import (
	"context"
	"strconv"
	"testing"

	"github.com/bharathvbcr/Vani/internal/posting"
	"github.com/bharathvbcr/Vani/internal/sources/pagertest"
	"github.com/bharathvbcr/Vani/internal/sources/srctest"
)

func TestFirstPageTotal(t *testing.T) {
	pagertest.Check(t, pagertest.Case{
		List: func(ctx context.Context, payload string) ([]posting.Posting, error) {
			return withDoer(srctest.New(map[string]srctest.Reply{page1: {Status: 200, Body: []byte(payload)}})).List(ctx, board)
		},
		Payload: func(total int, ids []int) string {
			rows := make([]string, len(ids))
			for i, id := range ids {
				rows[i] = row(strconv.Itoa(id))
			}
			return page(total, rows)
		},
		ErrShape: ErrShape,
	})
}
