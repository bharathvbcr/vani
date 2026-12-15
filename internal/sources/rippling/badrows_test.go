package rippling

import (
	"context"
	"errors"
	"fmt"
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
	allIDs := make([]string, 10)
	for i := range allIDs {
		allIDs[i] = fmt.Sprintf("job%02d", i)
	}

	makeBounded := func(badCount int, transportErrID string) (*source, *[]Stats) {
		r := replies(allIDs...)
		for i := range badCount {
			id := allIDs[i]
			r[detailURL(id)] = srctest.Reply{
				Status: 200,
				Body:   []byte(fmt.Sprintf(`{"uuid":%q,"name":"Engineer","url":"https://jobs.example/%s","createdOn":"not-a-date"}`, id, id)),
			}
		}
		if transportErrID != "" {
			r[detailURL(transportErrID)] = srctest.Reply{Err: errors.New("transport boom")}
		}
		var reps []Stats
		s, err := NewWith(srctest.New(r), Options{
			Stored: func(sources.Board) []posting.Posting { return nil },
			Report: func(_ sources.Board, st Stats) { reps = append(reps, st) },
		})
		if err != nil {
			t.Fatal(err)
		}
		src := s.(*source)
		src.now = func() time.Time { return fixedNow }
		return src, &reps
	}

	t.Run("one bad row skipped with sink and reported in Stats.Bad", func(t *testing.T) {
		src, reps := makeBounded(1, "")
		var reported int
		ctx := srcutil.WithBadRowSink(context.Background(), func(_ sources.Board, n int, _ string) { reported += n })
		got, err := src.List(ctx, board)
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
		src, _ := makeBounded(1, "")
		if _, err := src.List(context.Background(), board); err == nil {
			t.Fatal("expected error without BadRowSink")
		}
	})

	t.Run("exceeding MaxGone fails the board even with sink", func(t *testing.T) {
		src, _ := makeBounded(2, "")
		var reported int
		ctx := srcutil.WithBadRowSink(context.Background(), func(_ sources.Board, n int, _ string) { reported += n })
		if _, err := src.List(ctx, board); err == nil {
			t.Fatal("expected error when bad rows exceed MaxGone(10)=1")
		}
		if reported != 0 {
			t.Fatalf("sink should not fire on abort, got %d", reported)
		}
	})

	t.Run("transport error fails the board even with sink", func(t *testing.T) {
		src, _ := makeBounded(0, allIDs[0])
		var reported int
		ctx := srcutil.WithBadRowSink(context.Background(), func(_ sources.Board, n int, _ string) { reported += n })
		if _, err := src.List(ctx, board); err == nil {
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
			r := map[string]srctest.Reply{listURL: {Status: 200, Body: []byte(payload)}}
			for i := range 30 {
				id := fmt.Sprintf("job%02d", i)
				r[detailURL(id)] = srctest.Reply{Status: 200, Body: []byte(detailBody(id, ""))}
			}
			s, _ := newSource(r)
			return s.List(ctx, board)
		},
		Payload: func(n int, bad map[int]string) string {
			parts := make([]string, n)
			for i := range n {
				if raw, ok := bad[i]; ok {
					parts[i] = raw
				} else {
					id := fmt.Sprintf("job%02d", i)
					parts[i] = fmt.Sprintf(`{"uuid":%q,"name":"List %s","url":"https://jobs.example/%s","department":{"label":"List dept"},"workLocation":{"label":"List place"}}`, id, id, id)
				}
			}
			return "[" + strings.Join(parts, ",") + "]"
		},
		BadRows: map[string]string{
			"empty uuid":      `{"uuid":"","name":"List","url":"https://jobs.example/x"}`,
			"wrong type uuid": `{"uuid":123,"name":"List"}`,
		},
	})

	t.Run("conflicting duplicate uuid skipped with sink and fails without sink", func(t *testing.T) {
		r := map[string]srctest.Reply{}
		parts := make([]string, 12)
		for i := range 12 {
			id := fmt.Sprintf("job%02d", i)
			r[detailURL(id)] = srctest.Reply{Status: 200, Body: []byte(detailBody(id, ""))}
			if i == 3 {
				parts[i] = `{"uuid":"job00","name":"Different Title","url":"https://jobs.example/job00","department":{"label":"List dept"},"workLocation":{"label":"List place"}}`
			} else {
				parts[i] = fmt.Sprintf(`{"uuid":%q,"name":"List %s","url":"https://jobs.example/%s","department":{"label":"List dept"},"workLocation":{"label":"List place"}}`, id, id, id)
			}
		}
		r[listURL] = srctest.Reply{Status: 200, Body: []byte("[" + strings.Join(parts, ",") + "]")}
		var skipped int
		ctx := srcutil.WithBadRowSink(context.Background(), func(_ sources.Board, n int, _ string) { skipped += n })
		s, _ := newSource(r)
		got, err := s.List(ctx, board)
		if err != nil {
			t.Fatalf("conflicting duplicate with sink failed: %v", err)
		}
		if len(got) != 11 || skipped != 1 {
			t.Fatalf("got %d postings, skipped %d; want 11 and 1", len(got), skipped)
		}
		s2, _ := newSource(r)
		if _, err := s2.List(context.Background(), board); err == nil {
			t.Fatal("conflicting duplicate without sink should fail")
		}
	})
}

func TestCombinedListingAndDetailBadRowCap(t *testing.T) {
	build := func(detailBad int) *source {
		r := map[string]srctest.Reply{}
		parts := make([]string, 20)
		for i := range 20 {
			id := fmt.Sprintf("job%02d", i)
			if i == 0 {
				parts[i] = `{"uuid":"","name":"Bad"}`
			} else {
				parts[i] = fmt.Sprintf(`{"uuid":%q,"name":"List %s","url":"https://jobs.example/%s","department":{"label":"List dept"},"workLocation":{"label":"List place"}}`, id, id, id)
				if i <= detailBad {
					r[detailURL(id)] = srctest.Reply{Status: 200, Body: []byte(fmt.Sprintf(`{"uuid":%q,"name":"Engineer","url":"https://jobs.example/%s","createdOn":"not-a-date"}`, id, id))}
				} else {
					r[detailURL(id)] = srctest.Reply{Status: 200, Body: []byte(detailBody(id, ""))}
				}
			}
		}
		r[listURL] = srctest.Reply{Status: 200, Body: []byte("[" + strings.Join(parts, ",") + "]")}
		s, _ := newSource(r)
		return s
	}

	t.Run("within combined cap reports single-counted total", func(t *testing.T) {
		var skipped int
		ctx := srcutil.WithBadRowSink(context.Background(), func(_ sources.Board, n int, _ string) { skipped += n })
		ctx, counted := srcutil.CountBadRows(ctx)
		got, err := build(1).List(ctx, board)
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
		if _, err := build(2).List(ctx, board); err == nil {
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
