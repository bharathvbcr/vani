package google

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/bharathvbcr/Vani/internal/posting"
	"github.com/bharathvbcr/Vani/internal/sources/pagertest"
)

func TestFirstPageTotal(t *testing.T) {
	pagertest.Check(t, pagertest.Case{
		List: func(ctx context.Context, payload string) ([]posting.Posting, error) {
			s, _ := newSource(map[string]string{searchURL("x", nil): wrap(payload)})
			return s.List(ctx, board("x"))
		},
		Payload: func(total int, ids []int) string {
			rows := make([]string, len(ids))
			for i, id := range ids {
				rows[i] = one(fmt.Sprint(1000+id), "Role")
			}
			return fmt.Sprintf(`[[%s], null, %d, 20]`, strings.Join(rows, ","), total)
		},
		ErrShape: ErrShape,
	})
}
