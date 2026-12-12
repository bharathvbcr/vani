package jibe

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/bharathvbcr/Vani/internal/posting"
	"github.com/bharathvbcr/Vani/internal/sources/rowstest"
	"github.com/bharathvbcr/Vani/internal/sources/srctest"
)

func TestBadRows(t *testing.T) {
	tmpl := fixtureJobs(t)[1]
	marshal := func(v any) string {
		raw, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		return string(raw)
	}
	bad := func(k string, v any) string {
		j := synth(tmpl, "B"+rowstest.Index)
		j[k] = v
		return marshal(map[string]any{"data": j})
	}
	rowstest.CheckJSON(t, rowstest.Case{
		List: func(ctx context.Context, payload string) ([]posting.Posting, error) {
			s := &source{
				d:    srctest.NewFunc(func(srctest.Request) (srctest.Reply, bool) { return srctest.Reply{Status: 200, Body: []byte(payload)}, true }),
				now:  func() time.Time { return fixedNow },
				wait: func(ctx context.Context, _ time.Duration) error { return ctx.Err() },
			}
			return s.List(ctx, board("x"))
		},
		Payload: func(n int, badRows map[int]string) string {
			rows := make([]string, n)
			for i := range rows {
				rows[i] = marshal(map[string]any{"data": synth(tmpl, fmt.Sprintf("R%d", i))})
				if raw, ok := badRows[i]; ok {
					rows[i] = raw
				}
			}
			return fmt.Sprintf(`{"jobs":[%s],"totalCount":%d,"count":%d}`, strings.Join(rows, ","), n, n)
		},
		BadRows: map[string]string{
			"empty title":       bad("title", " "),
			"bad posted_date":   bad("posted_date", "yesterday"),
			"other client":      bad("client_code", "intel"),
			"offsite canonical": bad("meta_data", map[string]any{"canonical_url": "https://evil.example/jobs/5"}),
			"title a number":    bad("title", 123),
			"data a string":     `{"data":"not-an-object"}`,
		},
	})
}
