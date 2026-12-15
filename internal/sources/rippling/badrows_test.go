package rippling

import (
	"context"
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

func TestBadRows(t *testing.T) {
	goodRow := func(i int) string {
		id := fmt.Sprintf("job-%d", i)
		return fmt.Sprintf(`{"uuid":%q,"name":"List %s","url":"https://jobs.example/%s","department":{"label":"Eng"},"workLocation":{"label":"Austin, TX"}}`, id, id, id)
	}
	rowstest.CheckJSON(t, rowstest.Case{
		List: func(ctx context.Context, payload string) ([]posting.Posting, error) {
			d := srctest.NewFunc(func(r srctest.Request) (srctest.Reply, bool) {
				if r.URL == listURL {
					return srctest.Reply{Status: 200, Body: []byte(payload)}, true
				}
				if id, ok := strings.CutPrefix(r.URL, listURL+"/"); ok {
					return srctest.Reply{Status: 200, Body: []byte(detailBody(id, ""))}, true
				}
				return srctest.Reply{}, false
			})
			s := &source{d: d, now: func() time.Time { return fixedNow }}
			return s.List(ctx, board)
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
			return "[" + strings.Join(parts, ",") + "]"
		},
		BadRows: map[string]string{
			"empty uuid":      `{"uuid":"","name":"Bad ` + rowstest.Index + `"}`,
			"wrong type uuid": `{"uuid":123,"name":"Bad ` + rowstest.Index + `"}`,
		},
	})
}

func TestBadRowsConflictingDuplicateAndCombinedCap(t *testing.T) {
	// 20 rows: row 1 repeats row 0's uuid with a different title; detail for row 2 has mismatched uuid -> 2/20 combined.
	parts := make([]string, 20)
	for i := range 20 {
		id := fmt.Sprintf("job-%d", i)
		if i == 1 {
			parts[i] = `{"uuid":"job-0","name":"Different Title","url":"https://jobs.example/job-0","department":{"label":"Eng"},"workLocation":{"label":"NYC"}}`
		} else {
			parts[i] = fmt.Sprintf(`{"uuid":%q,"name":"List %s","url":"https://jobs.example/%s","department":{"label":"Eng"},"workLocation":{"label":"Austin, TX"}}`, id, id, id)
		}
	}
	listPayload := "[" + strings.Join(parts, ",") + "]"
	badDetails := map[string]bool{"job-2": true}
	makeSource := func() *source {
		d := srctest.NewFunc(func(r srctest.Request) (srctest.Reply, bool) {
			if r.URL == listURL {
				return srctest.Reply{Status: 200, Body: []byte(listPayload)}, true
			}
			if id, ok := strings.CutPrefix(r.URL, listURL+"/"); ok {
				if badDetails[id] {
					return srctest.Reply{Status: 200, Body: []byte(detailBody("wrong-uuid", ""))}, true
				}
				return srctest.Reply{Status: 200, Body: []byte(detailBody(id, ""))}, true
			}
			return srctest.Reply{}, false
		})
		return &source{d: d, now: func() time.Time { return fixedNow }}
	}

	var skipped int
	ctx := srcutil.WithBadRowSink(context.Background(), func(_ sources.Board, n int, _ string) { skipped += n })
	ctx, counted := srcutil.CountBadRows(ctx)
	got, err := makeSource().List(ctx, board)
	if err != nil {
		t.Fatalf("2/20 combined bad rows failed: %v", err)
	}
	if len(got) != 18 || skipped != 2 {
		t.Fatalf("got %d postings, skipped %d; want 18 and 2", len(got), skipped)
	}
	if c := counted(); c != (srcutil.ListingCount{Total: 20, Skipped: 2, Used: true}) {
		t.Fatalf("CountBadRows = %+v, want Total:20 Skipped:2 Used:true", c)
	}

	badDetails["job-3"] = true
	var calls2 int
	ctx2 := srcutil.WithBadRowSink(context.Background(), func(sources.Board, int, string) { calls2++ })
	if _, err := makeSource().List(ctx2, board); err == nil {
		t.Fatal("3/20 combined bad rows succeeded, want failure")
	}
	if calls2 != 0 {
		t.Fatalf("failed board reported %d times to sink, want 0", calls2)
	}
}
