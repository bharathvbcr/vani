package amazon

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/bharathvbcr/Vani/internal/posting"
	"github.com/bharathvbcr/Vani/internal/sources/pagertest"
	"github.com/bharathvbcr/Vani/internal/sources/srctest"
)

func TestFirstPageTotal(t *testing.T) {
	base := fixtureJobs(t)[0]
	pagertest.Check(t, pagertest.Case{
		List: func(ctx context.Context, payload string) ([]posting.Posting, error) {
			s, _ := newSource(func(srctest.Request) (srctest.Reply, bool) {
				return srctest.Reply{Status: 200, Body: []byte(payload)}, true
			})
			return s.List(ctx, board("a"))
		},
		Payload: func(total int, ids []int) string {
			rows := make([]string, len(ids))
			for i, id := range ids {
				j := map[string]any{}
				for k, v := range base {
					j[k] = v
				}
				num := fmt.Sprint(30000000 + id)
				j["id_icims"], j["job_path"] = num, "/en/jobs/"+num+"/role"
				raw, err := json.Marshal(j)
				if err != nil {
					t.Fatal(err)
				}
				rows[i] = string(raw)
			}
			return fmt.Sprintf(`{"error":null,"hits":%d,"facets":{},"jobs":[%s]}`, total, strings.Join(rows, ","))
		},
		ErrShape: ErrShape,
	})
}
