package jibe

import (
	"context"
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"github.com/bharathvbcr/Vani/internal/posting"
	"github.com/bharathvbcr/Vani/internal/sources/pagertest"
	"github.com/bharathvbcr/Vani/internal/sources/srctest"
)

func TestFirstPageTotal(t *testing.T) {
	tmpl := fixtureJobs(t)[1]
	pagertest.Check(t, pagertest.Case{
		List: func(ctx context.Context, payload string) ([]posting.Posting, error) {
			s := &source{
				d: srctest.NewFunc(func(srctest.Request) (srctest.Reply, bool) {
					return srctest.Reply{Status: 200, Body: []byte(payload)}, true
				}),
				now:  func() time.Time { return fixedNow },
				wait: func(ctx context.Context, _ time.Duration) error { return ctx.Err() },
			}
			return s.List(ctx, board("x"))
		},
		Payload: func(total int, ids []int) string {
			jobs := make([]map[string]any, len(ids))
			for i, id := range ids {
				jobs[i] = map[string]any{"data": synth(tmpl, fmt.Sprint(20000+id))}
			}
			raw, err := json.Marshal(map[string]any{"jobs": jobs, "totalCount": total, "count": total})
			if err != nil {
				t.Fatal(err)
			}
			return string(raw)
		},
		ErrShape: ErrShape,
	})
}
