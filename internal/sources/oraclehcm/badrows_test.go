package oraclehcm

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/bharathvbcr/Vani/internal/posting"
	"github.com/bharathvbcr/Vani/internal/sources"
	"github.com/bharathvbcr/Vani/internal/sources/rowstest"
	"github.com/bharathvbcr/Vani/internal/sources/srctest"
	"github.com/bharathvbcr/Vani/internal/sources/srcutil"
)

func detailIDFromURL(rawURL string) (string, bool) {
	u, err := url.Parse(rawURL)
	if err != nil {
		return "", false
	}
	m := idParamRE.FindStringSubmatch(u.Query().Get("finder"))
	if len(m) != 2 {
		return "", false
	}
	return m[1], true
}

func TestBadRows(t *testing.T) {
	goodRow := func(i int) string {
		id := fmt.Sprintf("%d", 210000000+i)
		raw, _ := json.Marshal(rowJSON(id))
		return string(raw)
	}
	rowstest.CheckJSON(t, rowstest.Case{
		List: func(ctx context.Context, payload string) ([]posting.Posting, error) {
			d := srctest.NewFunc(func(r srctest.Request) (srctest.Reply, bool) {
				if strings.Contains(r.URL, listPath) {
					return ok([]byte(payload)), true
				}
				if strings.Contains(r.URL, detailPath) {
					if id, hit := detailIDFromURL(r.URL); hit {
						return ok(detailJSON(id)), true
					}
				}
				return srctest.Reply{}, false
			})
			s := &source{d: d, now: func() time.Time { return time.Date(2026, 10, 22, 9, 0, 0, 0, time.UTC) }}
			return s.List(ctx, jpmc())
		},
		Payload: func(n int, bad map[int]string) string {
			parts := make([]string, n)
			for i := range n {
				if raw, ok := bad[i]; ok {
					parts[i] = raw
				} else {
					parts[i] = goodRow(i)
				}
			}
			return fmt.Sprintf(`{"items":[{"TotalJobsCount":%d,"requisitionList":[%s]}]}`, n, strings.Join(parts, ","))
		},
		BadRows: map[string]string{
			"non-numeric id":   `{"Id":"bad-id-` + rowstest.Index + `","Title":"Role"}`,
			"wrong type title": `{"Id":"2100099` + rowstest.Index + `","Title":123}`,
		},
	})
}

func TestBadRowsCountSingleTotalAndCombinedCap(t *testing.T) {
	// 20 rows: row 0 has invalid Id; detail for row 1 has mismatched Id -> 2/20 combined.
	parts := make([]string, 20)
	for i := range 20 {
		if i == 0 {
			parts[i] = `{"Id":"not-a-req","Title":"Bad"}`
		} else {
			raw, _ := json.Marshal(rowJSON(fmt.Sprintf("%d", 210000000+i)))
			parts[i] = string(raw)
		}
	}
	listBody := fmt.Sprintf(`{"items":[{"TotalJobsCount":20,"requisitionList":[%s]}]}`, strings.Join(parts, ","))
	badDetails := map[string]bool{"210000001": true}
	makeSource := func() *source {
		d := srctest.NewFunc(func(r srctest.Request) (srctest.Reply, bool) {
			if strings.Contains(r.URL, listPath) {
				return ok([]byte(listBody)), true
			}
			if strings.Contains(r.URL, detailPath) {
				if id, hit := detailIDFromURL(r.URL); hit {
					if badDetails[id] {
						return ok(detailJSON("999999999")), true
					}
					return ok(detailJSON(id)), true
				}
			}
			return srctest.Reply{}, false
		})
		return &source{d: d, now: func() time.Time { return time.Date(2026, 10, 22, 9, 0, 0, 0, time.UTC) }}
	}

	var skipped int
	ctx := srcutil.WithBadRowSink(context.Background(), func(_ sources.Board, n int, _ string) { skipped += n })
	ctx, counted := srcutil.CountBadRows(ctx)
	got, err := makeSource().List(ctx, jpmc())
	if err != nil {
		t.Fatalf("2/20 combined bad rows failed: %v", err)
	}
	if len(got) != 18 || skipped != 2 {
		t.Fatalf("got %d postings, skipped %d; want 18 and 2", len(got), skipped)
	}
	if c := counted(); c != (srcutil.ListingCount{Total: 20, Skipped: 2, Used: true}) {
		t.Fatalf("CountBadRows = %+v, want Total:20 Skipped:2 Used:true", c)
	}

	badDetails["210000002"] = true
	var calls2 int
	ctx2 := srcutil.WithBadRowSink(context.Background(), func(sources.Board, int, string) { calls2++ })
	if _, err := makeSource().List(ctx2, jpmc()); err == nil {
		t.Fatal("3/20 combined bad rows succeeded, want failure")
	}
	if calls2 != 0 {
		t.Fatalf("failed board reported %d times to sink, want 0", calls2)
	}
}
