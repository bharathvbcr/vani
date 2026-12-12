package ibm

import (
	"context"
	"testing"

	"github.com/bharathvbcr/Vani/internal/posting"
	"github.com/bharathvbcr/Vani/internal/sources/pagertest"
)

func TestFirstPageTotal(t *testing.T) {
	pagertest.Check(t, pagertest.Case{
		List: func(ctx context.Context, payload string) ([]posting.Posting, error) {
			s, _ := newSource(constant(200, payload))
			return s.List(ctx, ibmBoard("x"))
		},
		Payload: func(total int, ids []int) string {
			hits := make([]map[string]any, len(ids))
			for i, id := range ids {
				hits[i] = numbered(t, 100+id, "Role")
			}
			return reply(total, "eq", hits)
		},
		ErrShape: ErrShape,
	})
}
