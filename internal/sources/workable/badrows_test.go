package workable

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
	const detailPrefix = "https://apply.workable.com/api/v2/accounts/hf/jobs/"
	rowstest.CheckJSON(t, rowstest.Case{
		List: func(ctx context.Context, payload string) ([]posting.Posting, error) {
			d := srctest.NewFunc(func(r srctest.Request) (srctest.Reply, bool) {
				if r.URL == listURL {
					return srctest.Reply{Status: 200, Body: []byte(payload)}, true
				}
				if id, ok := strings.CutPrefix(r.URL, detailPrefix); ok {
					return srctest.Reply{Status: 200, Body: []byte(detailJSON(id, ""))}, true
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
					parts[i] = job(fmt.Sprintf("CODE%03d", i))
				}
			}
			return widget(strings.Join(parts, ","))
		},
		BadRows: map[string]string{
			"empty shortcode":         `{"title":"Bad ` + rowstest.Index + `","shortcode":""}`,
			"wrong type shortcode":    `{"title":"Bad ` + rowstest.Index + `","shortcode":12345}`,
			"wrong type telecommute":  `{"title":"Bad","shortcode":"BAD` + rowstest.Index + `","telecommuting":"yes"}`,
		},
	})
}

func TestBadRowsConflictingDuplicateAndCombinedCap(t *testing.T) {
	const detailPrefix = "https://apply.workable.com/api/v2/accounts/hf/jobs/"
	// 20 rows: row 1 repeats row 0's shortcode with a different title; detail for row 2 has mismatched shortcode -> 2/20 combined.
	parts := make([]string, 20)
	for i := range 20 {
		id := fmt.Sprintf("CODE%03d", i)
		if i == 1 {
			parts[i] = `{"title":"Different Title","shortcode":"CODE000","url":"https://apply.workable.com/j/CODE000","department":"Widget","city":"Lyon","country":"France"}`
		} else {
			parts[i] = job(id)
		}
	}
	listPayload := widget(strings.Join(parts, ","))
	badDetails := map[string]bool{"CODE002": true}
	makeSource := func() *source {
		d := srctest.NewFunc(func(r srctest.Request) (srctest.Reply, bool) {
			if r.URL == listURL {
				return srctest.Reply{Status: 200, Body: []byte(listPayload)}, true
			}
			if id, ok := strings.CutPrefix(r.URL, detailPrefix); ok {
				if badDetails[id] {
					return srctest.Reply{Status: 200, Body: []byte(detailJSON("WRONG", ""))}, true
				}
				return srctest.Reply{Status: 200, Body: []byte(detailJSON(id, ""))}, true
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

	badDetails["CODE003"] = true
	var calls2 int
	ctx2 := srcutil.WithBadRowSink(context.Background(), func(sources.Board, int, string) { calls2++ })
	if _, err := makeSource().List(ctx2, board); err == nil {
		t.Fatal("3/20 combined bad rows succeeded, want failure")
	}
	if calls2 != 0 {
		t.Fatalf("failed board reported %d times to sink, want 0", calls2)
	}
}
