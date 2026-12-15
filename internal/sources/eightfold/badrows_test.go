package eightfold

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

func TestBadRows(t *testing.T) {
	detailFixture := readJSON(t, "detail.json")["data"].(map[string]any)
	rowstest.CheckJSON(t, rowstest.Case{
		List: func(ctx context.Context, payload string) ([]posting.Posting, error) {
			var all []json.RawMessage
			if err := json.Unmarshal([]byte(payload), &all); err != nil {
				return nil, fmt.Errorf("unmarshal payload: %w", err)
			}
			d := srctest.NewFunc(func(r srctest.Request) (srctest.Reply, bool) {
				u, _ := url.Parse(r.URL)
				switch u.Path {
				case "/robots.txt":
					return srctest.Reply{Status: 200, Body: []byte(msRobots)}, true
				case "/api/pcsx/search":
					start := 0
					fmt.Sscan(u.Query().Get("start"), &start)
					end := min(len(all), start+pageSize)
					var page []json.RawMessage
					if start < len(all) {
						page = all[start:end]
					} else {
						page = []json.RawMessage{}
					}
					raw, _ := json.Marshal(map[string]any{
						"status": 200,
						"data": map[string]any{
							"count":     len(all),
							"positions": page,
						},
					})
					return srctest.Reply{Status: 200, Body: raw}, true
				case "/api/pcsx/position_details":
					id := u.Query().Get("position_id")
					det := map[string]any{}
					for k, v := range detailFixture {
						det[k] = v
					}
					det["id"] = json.Number(id)
					det["publicUrl"] = "https://" + host + "/careers/job/" + id
					raw, _ := json.Marshal(map[string]any{"status": 200, "data": det})
					return srctest.Reply{Status: 200, Body: raw}, true
				}
				return srctest.Reply{}, false
			})
			s := &source{d: d, now: func() time.Time { return fixedNow }, wait: func(context.Context, time.Duration) error { return nil }}
			return s.List(ctx, board("ml"))
		},
		Payload: func(n int, bad map[int]string) string {
			parts := make([]string, n)
			for i := range n {
				if raw, ok := bad[i]; ok {
					parts[i] = raw
				} else {
					parts[i] = fmt.Sprintf(`{"id":%d,"name":"Role %d"}`, 1970393556620000+i, i)
				}
			}
			return "[" + strings.Join(parts, ",") + "]"
		},
		BadRows: map[string]string{
			"non-numeric id":  `{"id":"abc` + rowstest.Index + `","name":"Bad"}`,
			"negative id":     `{"id":-1` + rowstest.Index + `,"name":"Bad"}`,
			"wrong type name": `{"id":1970393556629` + rowstest.Index + `,"name":123}`,
		},
	})
}

func TestBadRowsCountSingleTotalAndCombinedCap(t *testing.T) {
	detailFixture := readJSON(t, "detail.json")["data"].(map[string]any)
	all := make([]json.RawMessage, 20)
	for i := range 20 {
		if i == 0 {
			all[i] = json.RawMessage(`{"id":"not-digits","name":"Bad"}`)
		} else {
			all[i] = json.RawMessage(fmt.Sprintf(`{"id":%d,"name":"Role %d"}`, 1970393556620000+i, i))
		}
	}
	badDetails := map[string]bool{"1970393556620001": true}
	makeSource := func() *source {
		d := srctest.NewFunc(func(r srctest.Request) (srctest.Reply, bool) {
			u, _ := url.Parse(r.URL)
			switch u.Path {
			case "/robots.txt":
				return srctest.Reply{Status: 200, Body: []byte(msRobots)}, true
			case "/api/pcsx/search":
				start := 0
				fmt.Sscan(u.Query().Get("start"), &start)
				end := min(len(all), start+pageSize)
				var page []json.RawMessage
				if start < len(all) {
					page = all[start:end]
				} else {
					page = []json.RawMessage{}
				}
				raw, _ := json.Marshal(map[string]any{
					"status": 200,
					"data":   map[string]any{"count": len(all), "positions": page},
				})
				return srctest.Reply{Status: 200, Body: raw}, true
			case "/api/pcsx/position_details":
				id := u.Query().Get("position_id")
				det := map[string]any{}
				for k, v := range detailFixture {
					det[k] = v
				}
				det["id"] = json.Number(id)
				det["publicUrl"] = "https://" + host + "/careers/job/" + id
				if badDetails[id] {
					det["name"] = ""
				}
				raw, _ := json.Marshal(map[string]any{"status": 200, "data": det})
				return srctest.Reply{Status: 200, Body: raw}, true
			}
			return srctest.Reply{}, false
		})
		return &source{d: d, now: func() time.Time { return fixedNow }, wait: func(context.Context, time.Duration) error { return nil }}
	}

	var skipped int
	ctx := srcutil.WithBadRowSink(context.Background(), func(_ sources.Board, n int, _ string) { skipped += n })
	ctx, counted := srcutil.CountBadRows(ctx)
	got, err := makeSource().List(ctx, board("ml"))
	if err != nil {
		t.Fatalf("2/20 combined bad rows failed: %v", err)
	}
	if len(got) != 18 || skipped != 2 {
		t.Fatalf("got %d postings, skipped %d; want 18 and 2", len(got), skipped)
	}
	if c := counted(); c != (srcutil.ListingCount{Total: 20, Skipped: 2, Used: true}) {
		t.Fatalf("CountBadRows = %+v, want Total:20 Skipped:2 Used:true", c)
	}

	badDetails["1970393556620002"] = true
	var calls2 int
	ctx2 := srcutil.WithBadRowSink(context.Background(), func(sources.Board, int, string) { calls2++ })
	if _, err := makeSource().List(ctx2, board("ml")); err == nil {
		t.Fatal("3/20 combined bad rows succeeded, want failure")
	}
	if calls2 != 0 {
		t.Fatalf("failed board reported %d times to sink, want 0", calls2)
	}
}
