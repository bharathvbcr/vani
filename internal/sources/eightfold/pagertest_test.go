package eightfold

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"testing"
	"time"

	"github.com/bharathvbcr/Vani/internal/posting"
	"github.com/bharathvbcr/Vani/internal/sources/pagertest"
	"github.com/bharathvbcr/Vani/internal/sources/srctest"
)

func TestFirstPageTotal(t *testing.T) {
	pagertest.Check(t, pagertest.Case{
		List: func(ctx context.Context, payload string) ([]posting.Posting, error) {
			f := fixtureSite(t)
			d := srctest.NewFunc(func(r srctest.Request) (srctest.Reply, bool) {
				if u, err := url.Parse(r.URL); err == nil && u.Path == "/api/pcsx/search" {
					return srctest.Reply{Status: 200, Body: []byte(payload)}, true
				}
				return f.handle(r)
			})
			s := &source{d: d, now: func() time.Time { return fixedNow }, wait: noWait}
			return s.List(ctx, board("x"))
		},
		Payload: func(total int, ids []int) string {
			positions := make([]map[string]any, len(ids))
			for i, id := range ids {
				num := fmt.Sprint(1000 + id)
				positions[i] = map[string]any{"id": json.Number(num), "name": "Role " + num}
			}
			raw, err := json.Marshal(map[string]any{
				"status": 200,
				"error":  map[string]any{"message": "", "body": ""},
				"data":   map[string]any{"count": total, "positions": positions},
			})
			if err != nil {
				t.Fatal(err)
			}
			return string(raw)
		},
		ErrShape: ErrShape,
	})
}
