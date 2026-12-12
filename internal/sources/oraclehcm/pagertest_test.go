package oraclehcm

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"strconv"
	"testing"

	"github.com/bharathvbcr/Vani/internal/posting"
	"github.com/bharathvbcr/Vani/internal/sources/pagertest"
	"github.com/bharathvbcr/Vani/internal/sources/srctest"
)

func TestFirstPageTotal(t *testing.T) {
	pagertest.Check(t, pagertest.Case{
		List: func(ctx context.Context, payload string) ([]posting.Posting, error) {
			d := srctest.NewFunc(func(r srctest.Request) (srctest.Reply, bool) {
				u, err := url.Parse(r.URL)
				if err != nil || u.Host != jpmcHost || r.Method != http.MethodGet {
					return srctest.Reply{}, false
				}
				switch u.Path {
				case listPath:
					return ok([]byte(payload)), true
				case detailPath:
					id := idParamRE.FindStringSubmatch(u.Query().Get("finder"))[1]
					return ok(detailJSON(id)), true
				}
				return srctest.Reply{}, false
			})
			return withStored(t, d, storedAll(nil), nil).List(ctx, jpmc())
		},
		Payload: func(total int, ids []int) string {
			list := make([]any, len(ids))
			for i, id := range ids {
				list[i] = rowJSON(strconv.Itoa(210000000 + id))
			}
			raw, err := json.Marshal(map[string]any{
				"items":   []any{map[string]any{"TotalJobsCount": total, "requisitionList": list}},
				"count":   1,
				"hasMore": false,
				"limit":   200,
				"offset":  0,
			})
			if err != nil {
				t.Fatal(err)
			}
			return string(raw)
		},
		ErrShape: errShape,
	})
}
