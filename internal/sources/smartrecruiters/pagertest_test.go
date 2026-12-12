package smartrecruiters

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
			a := board(0)
			a.list = func(string, int) (srctest.Reply, bool) {
				return okReply(payload), true
			}
			return src(t, a.doer(), nil).List(ctx, srBoard())
		},
		Payload: func(total int, ids []int) string {
			strIDs := make([]string, len(ids))
			for i, id := range ids {
				strIDs[i] = idOf(id)
			}
			return page(total, strIDs)
		},
		ErrShape: ErrShape,
	})
}
