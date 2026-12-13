package jibe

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
	"github.com/bharathvbcr/Vani/internal/sources/srctest"
	"github.com/bharathvbcr/Vani/internal/sources/srcutil"
)

func TestJibeMalformedRowAtIndexZeroSucceedsWithinMaxGone(t *testing.T) {
	tmpl := fixtureJobs(t)[1]
	marshal := func(v any) string {
		raw, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		return string(raw)
	}
	// 20 rows, malformed row at index 0: MaxGone(20) = 2, must succeed when BadRowSink is installed.
	rows := make([]string, 20)
	rows[0] = `"not-an-object"`
	for i := 1; i < 20; i++ {
		rows[i] = marshal(map[string]any{"data": synth(tmpl, fmt.Sprintf("R%d", i))})
	}
	payload := fmt.Sprintf(`{"jobs":[%s],"totalCount":20,"count":20}`, strings.Join(rows, ","))
	d := srctest.NewFunc(func(srctest.Request) (srctest.Reply, bool) {
		return srctest.Reply{Status: 200, Body: []byte(payload)}, true
	})
	s := &source{d: d, now: func() time.Time { return fixedNow }, wait: func(context.Context, time.Duration) error { return nil }}

	var sinkTotal int
	ctx := srcutil.WithBadRowSink(context.Background(), func(_ sources.Board, skipped int, _ string) {
		sinkTotal += skipped
	})
	got, err := s.List(ctx, board("x"))
	if err != nil {
		t.Fatalf("1 malformed row at index 0 of 20 failed: %v", err)
	}
	if len(got) != 19 || sinkTotal != 1 {
		t.Fatalf("got %d postings, sinkTotal=%d; want 19 and 1", len(got), sinkTotal)
	}
}

func TestJibeDeduplicatesMalformedRowsAcrossShiftedPagesAndQueries(t *testing.T) {
	tmpl := fixtureJobs(t)[1]
	marshal := func(v any) string {
		raw, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		return string(raw)
	}
	malformed := `{"data":{"req_id":"BAD1","category":"not-an-array"}}`
	good := func(id string) string {
		return marshal(map[string]any{"data": synth(tmpl, id)})
	}

	d := srctest.NewFunc(func(r srctest.Request) (srctest.Reply, bool) {
		u, _ := url.Parse(r.URL)
		q := u.Query()
		kw := q.Get("keywords")
		page := q.Get("page")
		switch kw {
		case "t1":
			if page == "1" {
				rows := []string{malformed}
				for i := 0; i < 9; i++ {
					rows = append(rows, good(fmt.Sprintf("A%d", i)))
				}
				return srctest.Reply{Status: 200, Body: []byte(fmt.Sprintf(`{"jobs":[%s],"totalCount":12,"count":10}`, strings.Join(rows, ",")))}, true
			}
			// Page 2 shifts and repeats malformed + 2 new rows.
			rows := []string{malformed, good("A9"), good("A10")}
			return srctest.Reply{Status: 200, Body: []byte(fmt.Sprintf(`{"jobs":[%s],"totalCount":12,"count":3}`, strings.Join(rows, ",")))}, true
		case "t2":
			// Overlapping query returns the same malformed row + 9 valid rows (5 overlap, 4 new).
			rows := []string{malformed}
			for i := 6; i < 15; i++ {
				rows = append(rows, good(fmt.Sprintf("A%d", i)))
			}
			return srctest.Reply{Status: 200, Body: []byte(fmt.Sprintf(`{"jobs":[%s],"totalCount":10,"count":10}`, strings.Join(rows, ",")))}, true
		}
		return srctest.Reply{}, false
	})
	s := &source{d: d, now: func() time.Time { return fixedNow }, wait: func(context.Context, time.Duration) error { return nil }}

	var sinkTotal int
	ctx := srcutil.WithBadRowSink(context.Background(), func(_ sources.Board, skipped int, _ string) {
		sinkTotal += skipped
	})
	b := sources.Board{ATS: posting.Jibe, Token: "amd", Host: "careers.amd.com", Company: "AMD", Search: "t1", Searches: []string{"t2"}}
	got, err := s.List(ctx, b)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	// Unique valid postings: A0..A14 = 15.
	if len(got) != 15 {
		t.Fatalf("got %d postings, want 15", len(got))
	}
	// Malformed row repeated across shifted page and second query must charge Rows.Bad once.
	if sinkTotal != 1 {
		t.Fatalf("sinkTotal = %d, want 1", sinkTotal)
	}
}
