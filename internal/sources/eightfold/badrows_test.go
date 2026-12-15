package eightfold

import (
	"context"
	"encoding/json"
	"errors"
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

func TestDetailBadRowIsolation(t *testing.T) {
	detailFixture := readJSON(t, "detail.json")["data"].(map[string]any)
	var allIDs []string
	for i := range 10 {
		allIDs = append(allIDs, fmt.Sprintf("197039355665%04d", i))
	}

	makeSource := func(badCount int, transportErrID string) (*source, *[]Stats) {
		overrides := map[string]func(map[string]any){}
		for i := range badCount {
			overrides[allIDs[i]] = func(d map[string]any) { d["name"] = "" }
		}
		f := &site{
			t:         t,
			positions: map[string][]string{"ml": allIDs},
			detail:    detailFixture,
			override:  overrides,
		}
		d := srctest.NewFunc(func(r srctest.Request) (srctest.Reply, bool) {
			if transportErrID != "" {
				if u, err := url.Parse(r.URL); err == nil && u.Path == "/api/pcsx/position_details" && u.Query().Get("position_id") == transportErrID {
					return srctest.Reply{Err: errors.New("transport boom")}, true
				}
			}
			return f.handle(r)
		})
		var reps []Stats
		s := NewWith(d, Options{
			Stored: func(sources.Board) []posting.Posting { return nil },
			Report: func(_ sources.Board, st Stats) { reps = append(reps, st) },
			Wait:   noWait,
		})
		src := s.(*source)
		src.now = func() time.Time { return fixedNow }
		return src, &reps
	}

	t.Run("one bad row skipped with sink and reported in Stats.Bad", func(t *testing.T) {
		src, reps := makeSource(1, "")
		var reported int
		ctx := srcutil.WithBadRowSink(context.Background(), func(_ sources.Board, n int, _ string) { reported += n })
		got, err := src.List(ctx, board("ml"))
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if len(got) != 9 {
			t.Fatalf("got %d postings, want 9", len(got))
		}
		if reported != 1 {
			t.Fatalf("sink reported %d bad rows, want 1", reported)
		}
		if len(*reps) != 1 || (*reps)[0].Bad != 1 {
			t.Fatalf("Stats = %+v, want Bad=1", *reps)
		}
	})

	t.Run("without sink bad row fails the board", func(t *testing.T) {
		src, _ := makeSource(1, "")
		if _, err := src.List(context.Background(), board("ml")); err == nil {
			t.Fatal("expected error without BadRowSink")
		}
	})

	t.Run("exceeding MaxGone fails the board even with sink", func(t *testing.T) {
		src, _ := makeSource(2, "")
		var reported int
		ctx := srcutil.WithBadRowSink(context.Background(), func(_ sources.Board, n int, _ string) { reported += n })
		if _, err := src.List(ctx, board("ml")); err == nil {
			t.Fatal("expected error when bad rows exceed MaxGone(10)=1")
		}
		if reported != 0 {
			t.Fatalf("sink should not fire on abort, got %d", reported)
		}
	})

	t.Run("transport error fails the board even with sink", func(t *testing.T) {
		src, _ := makeSource(0, allIDs[0])
		var reported int
		ctx := srcutil.WithBadRowSink(context.Background(), func(_ sources.Board, n int, _ string) { reported += n })
		if _, err := src.List(ctx, board("ml")); err == nil {
			t.Fatal("expected transport error to fail the board")
		}
		if reported != 0 {
			t.Fatalf("sink should not fire on transport error, got %d", reported)
		}
	})
}

func TestBadRows(t *testing.T) {
	detailFixture := readJSON(t, "detail.json")["data"].(map[string]any)
	rowstest.CheckJSON(t, rowstest.Case{
		List: func(ctx context.Context, payload string) ([]posting.Posting, error) {
			var all []json.RawMessage
			if err := json.Unmarshal([]byte(payload), &all); err != nil {
				t.Fatal(err)
			}
			f := &site{t: t, detail: detailFixture}
			d := srctest.NewFunc(func(r srctest.Request) (srctest.Reply, bool) {
				u, err := url.Parse(r.URL)
				if err == nil && u.Path == "/api/pcsx/search" {
					start := 0
					fmt.Sscan(u.Query().Get("start"), &start)
					end := min(len(all), start+pageSize)
					var page []json.RawMessage
					if start < len(all) {
						page = all[start:end]
					}
					if page == nil {
						page = []json.RawMessage{}
					}
					body, _ := json.Marshal(map[string]any{
						"status": 200,
						"data":   map[string]any{"count": len(all), "positions": page},
					})
					return srctest.Reply{Status: 200, Body: body}, true
				}
				return f.handle(r)
			})
			s := NewWith(d, Options{Wait: noWait}).(*source)
			s.now = func() time.Time { return fixedNow }
			return s.List(ctx, board("ml"))
		},
		Payload: func(n int, bad map[int]string) string {
			parts := make([]string, n)
			for i := range n {
				if raw, ok := bad[i]; ok {
					parts[i] = raw
				} else {
					id := fmt.Sprintf("197039355665%04d", i)
					parts[i] = fmt.Sprintf(`{"id":%s,"name":"Role %s"}`, id, id)
				}
			}
			return "[" + strings.Join(parts, ",") + "]"
		},
		BadRows: map[string]string{
			"non-numeric id":  `{"id":"abc-` + rowstest.Index + `","name":"Role"}`,
			"wrong type name": `{"id":197039355669000` + rowstest.Index + `,"name":123}`,
		},
	})
}

func TestCombinedListingAndDetailBadRowCap(t *testing.T) {
	detailFixture := readJSON(t, "detail.json")["data"].(map[string]any)
	allIDs := make([]string, 20)
	for i := range allIDs {
		allIDs[i] = fmt.Sprintf("197039355665%04d", i)
	}

	build := func(detailBad int) *source {
		overrides := map[string]func(map[string]any){}
		for i := 1; i <= detailBad; i++ {
			overrides[allIDs[i]] = func(d map[string]any) { d["name"] = "" }
		}
		f := &site{t: t, detail: detailFixture, override: overrides}
		rows := make([]json.RawMessage, 20)
		for i := range 20 {
			if i == 0 {
				rows[i] = json.RawMessage(`{"id":"not-a-number","name":"Bad"}`)
			} else {
				rows[i] = json.RawMessage(fmt.Sprintf(`{"id":%s,"name":"Role %s"}`, allIDs[i], allIDs[i]))
			}
		}
		d := srctest.NewFunc(func(r srctest.Request) (srctest.Reply, bool) {
			u, err := url.Parse(r.URL)
			if err == nil && u.Path == "/api/pcsx/search" {
				start := 0
				fmt.Sscan(u.Query().Get("start"), &start)
				end := min(len(rows), start+pageSize)
				var page []json.RawMessage
				if start < len(rows) {
					page = rows[start:end]
				}
				body, _ := json.Marshal(map[string]any{
					"status": 200,
					"data":   map[string]any{"count": len(rows), "positions": page},
				})
				return srctest.Reply{Status: 200, Body: body}, true
			}
			return f.handle(r)
		})
		s := NewWith(d, Options{Wait: noWait}).(*source)
		s.now = func() time.Time { return fixedNow }
		return s
	}

	t.Run("within combined cap reports single-counted total", func(t *testing.T) {
		var skipped int
		ctx := srcutil.WithBadRowSink(context.Background(), func(_ sources.Board, n int, _ string) { skipped += n })
		ctx, counted := srcutil.CountBadRows(ctx)
		got, err := build(1).List(ctx, board("ml"))
		if err != nil {
			t.Fatalf("unexpected error at 2/20 combined bad rows: %v", err)
		}
		if len(got) != 18 {
			t.Fatalf("len(got) = %d, want 18", len(got))
		}
		if skipped != 2 {
			t.Fatalf("sink skipped = %d, want 2", skipped)
		}
		if lc := counted(); lc != (srcutil.ListingCount{Total: 20, Skipped: 2, Used: true}) {
			t.Fatalf("CountBadRows = %+v, want {Total:20 Skipped:2 Used:true}", lc)
		}
	})

	t.Run("over combined cap fails closed with zero sink calls", func(t *testing.T) {
		var calls int
		ctx := srcutil.WithBadRowSink(context.Background(), func(sources.Board, int, string) { calls++ })
		ctx, counted := srcutil.CountBadRows(ctx)
		if _, err := build(2).List(ctx, board("ml")); err == nil {
			t.Fatal("expected failure at 3/20 combined bad rows")
		}
		if calls != 0 {
			t.Fatalf("sink calls = %d, want 0", calls)
		}
		if lc := counted(); lc.Total != 20 {
			t.Fatalf("CountBadRows.Total = %d, want 20", lc.Total)
		}
	})
}
