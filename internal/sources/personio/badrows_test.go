package personio

import (
	"context"
	"strconv"
	"strings"
	"testing"

	"github.com/bharathvbcr/Vani/internal/posting"
	"github.com/bharathvbcr/Vani/internal/sources/rowstest"
	"github.com/bharathvbcr/Vani/internal/sources/srctest"
)

func TestBadRows(t *testing.T) {
	rowstest.CheckJSON(t, rowstest.Case{
		List: func(ctx context.Context, payload string) ([]posting.Posting, error) {
			d := srctest.NewFunc(func(r srctest.Request) (srctest.Reply, bool) {
				if r.URL == listEndpoint {
					return ok(payload), true
				}
				if id, okPrefix := strings.CutPrefix(r.URL, detailBase); okPrefix && id != "" {
					return ok(detailJSONLD(id, `<p>Body `+id+`</p>`, "")), true
				}
				return srctest.Reply{}, false
			})
			s, _ := newSource(d)
			return s.List(ctx, board)
		},
		Payload: func(n int, bad map[int]string) string {
			rows := make([]string, n)
			for i := range rows {
				rows[i] = searchRow(strconv.Itoa(5000+i), "")
				if raw, ok := bad[i]; ok {
					rows[i] = raw
				}
			}
			return `[` + strings.Join(rows, ",") + `]`
		},
		BadRows: map[string]string{
			"empty name":      `{"id":7,"office":"Berlin","name":"  "}`,
			"id not numeric":  `{"id":"abc","office":"Berlin","name":"T"}`,
			"wrong type name": `{"id":9,"office":"Berlin","name":123}`,
			"bad date":        `{"id":8,"office":"Berlin","name":"T","created_at":"soon"}`,
		},
	})
}
