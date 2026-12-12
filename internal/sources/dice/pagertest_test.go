package dice

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/bharathvbcr/Vani/internal/posting"
	"github.com/bharathvbcr/Vani/internal/sources/pagertest"
)

func TestFirstPageTotal(t *testing.T) {
	pagertest.Check(t, pagertest.Case{
		List: func(ctx context.Context, payload string) ([]posting.Posting, error) {
			var sc map[string]any
			if err := json.Unmarshal([]byte(payload), &sc); err != nil {
				t.Fatal(err)
			}
			f := newFake(t, nil)
			f.search = func(map[string]any) (answer, bool) {
				return answer{sc: sc}, true
			}
			return src(f.doer(), &Options{}).List(ctx, diceBoard("ml"))
		},
		Payload: func(total int, ids []int) string {
			data := make([]any, len(ids))
			for i, id := range ids {
				data[i] = rowObject(guidOf(id))
			}
			pages := 0
			if total > 0 {
				pages = (total + pageSize - 1) / pageSize
			}
			raw, err := json.Marshal(map[string]any{
				"data": data,
				"metadata": map[string]any{
					"page":       1,
					"pageSize":   pageSize,
					"total":      total,
					"totalPages": pages,
				},
			})
			if err != nil {
				t.Fatal(err)
			}
			return string(raw)
		},
		ErrShape: ErrShape,
	})
}
