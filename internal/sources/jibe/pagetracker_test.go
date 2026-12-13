package jibe

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/bharathvbcr/Vani/internal/sources"
	"github.com/bharathvbcr/Vani/internal/sources/srctest"
	"github.com/bharathvbcr/Vani/internal/sources/srcutil"
)

func TestJibeToleratesTwoEarlyMalformedRowsOn100RowPageAndDeduplicatesAcrossQueries(t *testing.T) {
	tmpl := fixtureJobs(t)[0]
	var page1Rows []string
	// Two distinct malformed rows at indices 0 and 1 of a 100-row page.
	// Per-row l.bad.Add(1) used to fail at row 1 (2 > MaxGone(2)=1).
	bad0 := `null`
	bad1 := `{"data":{"req_id":"REQ-BAD","title":12345}}`
	page1Rows = append(page1Rows, bad0, bad1)
	for i := 2; i < 100; i++ {
		raw, err := json.Marshal(map[string]any{"data": synth(tmpl, fmt.Sprintf("REQ-%03d", i))})
		if err != nil {
			t.Fatal(err)
		}
		page1Rows = append(page1Rows, string(raw))
	}
	// Second query repeats both malformed rows plus one valid row from query 1.
	validRepeat, _ := json.Marshal(map[string]any{"data": synth(tmpl, "REQ-002")})
	query2Rows := []string{bad0, bad1, string(validRepeat)}

	d := srctest.NewFunc(func(r srctest.Request) (srctest.Reply, bool) {
		u, _ := url.Parse(r.URL)
		kw := u.Query().Get("keywords")
		if kw == "ml" {
			return srctest.Reply{Status: 200, Body: []byte(`{"totalCount":100,"jobs":[` + strings.Join(page1Rows, ",") + `]}`)}, true
		}
		return srctest.Reply{Status: 200, Body: []byte(`{"totalCount":3,"jobs":[` + strings.Join(query2Rows, ",") + `]}`)}, true
	})
	s := &source{d: d, now: func() time.Time { return fixedNow }, wait: func(context.Context, time.Duration) error { return nil }}

	var skipped int
	ctx := srcutil.WithBadRowSink(context.Background(), func(_ sources.Board, n int, _ string) {
		skipped += n
	})
	ctx, counted := srcutil.CountBadRows(ctx)
	got, err := s.List(ctx, board("ml", "ai"))
	if err != nil {
		t.Fatalf("List failed on 100-row page with 2 early malformed rows: %v", err)
	}
	if len(got) != 98 {
		t.Fatalf("got %d postings, want 98", len(got))
	}
	if skipped != 2 {
		t.Fatalf("sink skipped = %d, want 2 (deduplicated across queries)", skipped)
	}
	if lc := counted(); lc.Total != 100 || lc.Skipped != 2 {
		t.Fatalf("CountBadRows = %+v, want Total=100 Skipped=2", lc)
	}
}
