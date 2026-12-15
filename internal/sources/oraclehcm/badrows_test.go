package oraclehcm

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"strings"
	"testing"

	"github.com/bharathvbcr/Vani/internal/posting"
	"github.com/bharathvbcr/Vani/internal/sources"
	"github.com/bharathvbcr/Vani/internal/sources/rowstest"
	"github.com/bharathvbcr/Vani/internal/sources/srctest"
	"github.com/bharathvbcr/Vani/internal/sources/srcutil"
)

func TestDetailBadRowIsolation(t *testing.T) {
	allIDs := ids(10)
	badDetail := func(id string) []byte {
		raw, _ := json.Marshal(map[string]any{"items": []any{map[string]any{
			"Id": "999999999", "Title": "Role " + id, "ExternalDescriptionStr": "<p>desc</p>",
			"ExternalPostedStartDate": "2026-10-21T08:36:47+00:00",
			"PrimaryLocation":         "Plano, TX, United States",
		}}})
		return raw
	}

	makeFake := func(badIDs map[string]bool, transportErrID string) *fake {
		return &fake{
			ids: allIDs,
			detail: func(id string) (srctest.Reply, bool) {
				if id == transportErrID {
					return srctest.Reply{Err: errors.New("transport boom")}, true
				}
				if badIDs[id] {
					return ok(badDetail(id)), true
				}
				return srctest.Reply{}, false
			},
		}
	}

	t.Run("one bad row skipped with sink and reported in Stats.Bad", func(t *testing.T) {
		f := makeFake(map[string]bool{allIDs[0]: true}, "")
		var reps []Stats
		s := withStored(t, f.doer(), func(sources.Board) []posting.Posting { return nil }, func(_ sources.Board, st Stats) {
			reps = append(reps, st)
		})
		var reported int
		ctx := srcutil.WithBadRowSink(context.Background(), func(_ sources.Board, n int, _ string) { reported += n })
		got, err := s.List(ctx, jpmc())
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if len(got) != 9 {
			t.Fatalf("got %d postings, want 9", len(got))
		}
		if reported != 1 {
			t.Fatalf("sink reported %d bad rows, want 1", reported)
		}
		if len(reps) != 1 || reps[0].Bad != 1 {
			t.Fatalf("Stats = %+v, want Bad=1", reps)
		}
	})

	t.Run("without sink bad row fails the board", func(t *testing.T) {
		f := makeFake(map[string]bool{allIDs[0]: true}, "")
		s := withStored(t, f.doer(), func(sources.Board) []posting.Posting { return nil }, nil)
		if _, err := s.List(context.Background(), jpmc()); err == nil {
			t.Fatal("expected error without BadRowSink")
		}
	})

	t.Run("exceeding MaxGone fails the board even with sink", func(t *testing.T) {
		f := makeFake(map[string]bool{allIDs[0]: true, allIDs[1]: true}, "")
		s := withStored(t, f.doer(), func(sources.Board) []posting.Posting { return nil }, nil)
		var reported int
		ctx := srcutil.WithBadRowSink(context.Background(), func(_ sources.Board, n int, _ string) { reported += n })
		if _, err := s.List(ctx, jpmc()); err == nil {
			t.Fatal("expected error when bad rows exceed MaxGone(10)=1")
		}
		if reported != 0 {
			t.Fatalf("sink should not fire on abort, got %d", reported)
		}
	})

	t.Run("transport error fails the board even with sink", func(t *testing.T) {
		f := makeFake(nil, allIDs[0])
		s := withStored(t, f.doer(), func(sources.Board) []posting.Posting { return nil }, nil)
		var reported int
		ctx := srcutil.WithBadRowSink(context.Background(), func(_ sources.Board, n int, _ string) { reported += n })
		if _, err := s.List(ctx, jpmc()); err == nil {
			t.Fatal("expected transport error to fail the board")
		}
		if reported != 0 {
			t.Fatalf("sink should not fire on transport error, got %d", reported)
		}
	})
}

func TestBadRows(t *testing.T) {
	rowstest.CheckJSON(t, rowstest.Case{
		List: func(ctx context.Context, payload string) ([]posting.Posting, error) {
			d := srctest.NewFunc(func(r srctest.Request) (srctest.Reply, bool) {
				u, err := url.Parse(r.URL)
				if err != nil {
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
			return New(d).List(ctx, jpmc())
		},
		Payload: func(n int, bad map[int]string) string {
			all := ids(n)
			parts := make([]string, n)
			for i := range n {
				if raw, ok := bad[i]; ok {
					parts[i] = raw
				} else {
					b, _ := json.Marshal(rowJSON(all[i]))
					parts[i] = string(b)
				}
			}
			return fmt.Sprintf(`{"items":[{"TotalJobsCount":%d,"requisitionList":[%s]}]}`, n, strings.Join(parts, ","))
		},
		BadRows: map[string]string{
			"invalid id":       `{"Id":"bad-` + rowstest.Index + `","Title":"Role"}`,
			"wrong type Title": `{"Id":"2100099` + rowstest.Index + `","Title":123}`,
		},
	})
}

func TestCombinedListingAndDetailBadRowCap(t *testing.T) {
	allIDs := ids(20)
	badDetail := func(id string) []byte {
		raw, _ := json.Marshal(map[string]any{"items": []any{map[string]any{
			"Id": "999999999", "Title": "Role " + id, "ExternalDescriptionStr": "<p>desc</p>",
			"ExternalPostedStartDate": "2026-10-21T08:36:47+00:00",
			"PrimaryLocation":         "Plano, TX, United States",
		}}})
		return raw
	}

	build := func(detailBad int) sources.Source {
		badIDs := map[string]bool{}
		for i := 1; i <= detailBad; i++ {
			badIDs[allIDs[i]] = true
		}
		parts := make([]string, 20)
		for i := range 20 {
			if i == 0 {
				parts[i] = `{"Id":"bad-req","Title":"Bad"}`
			} else {
				b, _ := json.Marshal(rowJSON(allIDs[i]))
				parts[i] = string(b)
			}
		}
		listPayload := fmt.Sprintf(`{"items":[{"TotalJobsCount":20,"requisitionList":[%s]}]}`, strings.Join(parts, ","))
		d := srctest.NewFunc(func(r srctest.Request) (srctest.Reply, bool) {
			u, err := url.Parse(r.URL)
			if err != nil {
				return srctest.Reply{}, false
			}
			switch u.Path {
			case listPath:
				return ok([]byte(listPayload)), true
			case detailPath:
				id := idParamRE.FindStringSubmatch(u.Query().Get("finder"))[1]
				if badIDs[id] {
					return ok(badDetail(id)), true
				}
				return ok(detailJSON(id)), true
			}
			return srctest.Reply{}, false
		})
		return New(d)
	}

	t.Run("within combined cap reports single-counted total", func(t *testing.T) {
		var skipped int
		ctx := srcutil.WithBadRowSink(context.Background(), func(_ sources.Board, n int, _ string) { skipped += n })
		ctx, counted := srcutil.CountBadRows(ctx)
		got, err := build(1).List(ctx, jpmc())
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
		if _, err := build(2).List(ctx, jpmc()); err == nil {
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
