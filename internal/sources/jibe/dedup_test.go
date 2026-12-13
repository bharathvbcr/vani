package jibe

import (
	"context"
	"encoding/json"
	"net/url"
	"strconv"
	"testing"
	"time"

	"github.com/bharathvbcr/Vani/internal/sources"
	"github.com/bharathvbcr/Vani/internal/sources/srctest"
	"github.com/bharathvbcr/Vani/internal/sources/srcutil"
)

func TestJibeMalformedFirstRowsDoNotFailPrefixTotal(t *testing.T) {
	tmpl := fixtureJobs(t)[0]
	// 20-row page starting with 2 malformed rows: MaxGone(20) = 2, so adding
	// len(ls.Jobs) before iteration must let both skip without failing on
	// MaxGone(2) = 1.
	jobs := make([]any, 0, 20)
	jobs = append(jobs, "bad-first-row", 12345)
	for i := 0; i < 18; i++ {
		jobs = append(jobs, map[string]any{"data": synth(tmpl, strconv.Itoa(50000+i))})
	}
	raw, _ := json.Marshal(map[string]any{"jobs": jobs, "totalCount": 20, "count": 20})
	s := &source{
		d:    srctest.NewFunc(func(srctest.Request) (srctest.Reply, bool) { return srctest.Reply{Status: 200, Body: raw}, true }),
		now:  func() time.Time { return fixedNow },
		wait: func(ctx context.Context, _ time.Duration) error { return ctx.Err() },
	}

	var sinkSkipped int
	ctx := srcutil.WithBadRowSink(context.Background(), func(_ sources.Board, n int, _ string) {
		sinkSkipped += n
	})
	got, err := s.List(ctx, board("ml"))
	if err != nil {
		t.Fatalf("List failed on malformed first rows of a 20-row page: %v", err)
	}
	if len(got) != 18 {
		t.Fatalf("len(got) = %d, want 18", len(got))
	}
	if sinkSkipped != 2 {
		t.Fatalf("sinkSkipped = %d, want 2", sinkSkipped)
	}
}

func TestJibeShiftedPageAndOverlappingQueriesMalformedDedup(t *testing.T) {
	tmpl := fixtureJobs(t)[0]
	badRow := "corrupt-jibe-row"

	// Query "a" has totalCount=11 across 2 pages:
	// - page 1: 9 valid + badRow (10 distinct)
	// - page 2: badRow (shifted repeat) + 1 new valid (11 distinct total)
	// Query "b" overlaps with "a":
	// - page 1: badRow + valid[0] + 1 new valid (totalCount=3)
	s := &source{
		d: srctest.NewFunc(func(r srctest.Request) (srctest.Reply, bool) {
			u, _ := url.Parse(r.URL)
			q := u.Query()
			kw := q.Get("keywords")
			page, _ := strconv.Atoi(q.Get("page"))
			var jobs []any
			var total int
			switch kw {
			case "a":
				total = 11
				if page == 1 {
					jobs = append(jobs, badRow)
					for i := 0; i < 9; i++ {
						jobs = append(jobs, map[string]any{"data": synth(tmpl, strconv.Itoa(60000+i))})
					}
				} else {
					jobs = append(jobs, badRow, map[string]any{"data": synth(tmpl, strconv.Itoa(60009))})
				}
			case "b":
				total = 3
				jobs = []any{
					badRow,
					map[string]any{"data": synth(tmpl, strconv.Itoa(60000))},
					map[string]any{"data": synth(tmpl, strconv.Itoa(60010))},
				}
			}
			raw, _ := json.Marshal(map[string]any{"jobs": jobs, "totalCount": total, "count": total})
			return srctest.Reply{Status: 200, Body: raw}, true
		}),
		now:  func() time.Time { return fixedNow },
		wait: func(ctx context.Context, _ time.Duration) error { return ctx.Err() },
	}

	var sinkSkipped int
	ctx := srcutil.WithBadRowSink(context.Background(), func(_ sources.Board, n int, _ string) {
		sinkSkipped += n
	})
	got, err := s.List(ctx, board("a", "b"))
	if err != nil {
		t.Fatalf("List failed: %v", err)
	}
	if len(got) != 11 {
		t.Fatalf("len(got) = %d, want 11 unique valid postings", len(got))
	}
	if sinkSkipped != 1 {
		t.Fatalf("sinkSkipped = %d, want 1 (malformed row charged once)", sinkSkipped)
	}
}
