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
	"github.com/bharathvbcr/Vani/internal/sources/rowstest"
	"github.com/bharathvbcr/Vani/internal/sources/srctest"
	"github.com/bharathvbcr/Vani/internal/sources/srcutil"
)

func TestBadRows(t *testing.T) {
	tmpl := fixtureJobs(t)[1]
	marshal := func(v any) string {
		raw, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		return string(raw)
	}
	bad := func(k string, v any) string {
		j := synth(tmpl, "B"+rowstest.Index)
		j[k] = v
		return marshal(map[string]any{"data": j})
	}
	rowstest.CheckJSON(t, rowstest.Case{
		List: func(ctx context.Context, payload string) ([]posting.Posting, error) {
			d := srctest.NewFunc(func(srctest.Request) (srctest.Reply, bool) {
				return srctest.Reply{Status: 200, Body: []byte(payload)}, true
			})
			s := &source{d: d, now: func() time.Time { return fixedNow }, wait: func(context.Context, time.Duration) error { return nil }}
			return s.List(ctx, board("x"))
		},
		Payload: func(n int, badRows map[int]string) string {
			rows := make([]string, n)
			for i := range rows {
				rows[i] = marshal(map[string]any{"data": synth(tmpl, fmt.Sprintf("R%d", i))})
				if raw, ok := badRows[i]; ok {
					rows[i] = raw
				}
			}
			return fmt.Sprintf(`{"jobs":[%s],"totalCount":%d,"count":%d}`, strings.Join(rows, ","), n, n)
		},
		BadRows: map[string]string{
			"empty title":       bad("title", " "),
			"bad posted_date":   bad("posted_date", "yesterday"),
			"other client":      bad("client_code", "intel"),
			"offsite canonical": bad("meta_data", map[string]any{"canonical_url": "https://evil.example/jobs/5"}),
			"category a string": bad("category", "Engineering"),
		},
	})
}

func TestJibeEarlyMalformedRowsOnFullPage(t *testing.T) {
	tmpl := fixtureJobs(t)[1]
	marshal := func(v any) string {
		raw, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		return string(raw)
	}
	rows := make([]string, 100)
	// Two distinct malformed rows at indices 0 and 1 of a 100-row page.
	rows[0] = `{"data":{"req_id":"B0","category":"Engineering"}}`
	rows[1] = `{"data":{"req_id":"B1","category":"Operations"}}`
	for i := 2; i < 100; i++ {
		rows[i] = marshal(map[string]any{"data": synth(tmpl, fmt.Sprintf("R%d", i))})
	}
	payload := fmt.Sprintf(`{"jobs":[%s],"totalCount":100,"count":100}`, strings.Join(rows, ","))
	d := srctest.NewFunc(func(srctest.Request) (srctest.Reply, bool) {
		return srctest.Reply{Status: 200, Body: []byte(payload)}, true
	})
	s := &source{d: d, now: func() time.Time { return fixedNow }, wait: func(context.Context, time.Duration) error { return nil }}
	skipped := 0
	ctx := srcutil.WithBadRowSink(context.Background(), func(_ sources.Board, n int, _ string) { skipped += n })
	got, err := s.List(ctx, board("x"))
	if err != nil {
		t.Fatalf("List failed with 2 early malformed rows on 100-row page: %v", err)
	}
	if len(got) != 98 {
		t.Fatalf("got %d postings, want 98", len(got))
	}
	if skipped != 2 {
		t.Errorf("skipped = %d, want 2", skipped)
	}
}

func TestBadRowDeduplicationAcrossPagesAndQueries(t *testing.T) {
	tmpl := fixtureJobs(t)[1]
	marshal := func(v any) string {
		raw, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		return string(raw)
	}
	good := func(id string) string {
		return marshal(map[string]any{"data": synth(tmpl, id)})
	}
	const badCompact = `{"data":{"req_id":"BAD1","category":"Engineering"}}`
	const badSpaced = `{ "data" : { "req_id" : "BAD1" , "category" : "Engineering" } }`

	t.Run("repeated malformed row across pages counted once", func(t *testing.T) {
		p1 := []string{good("R1"), good("R2"), good("R3"), good("R4"), badCompact}
		p2 := []string{badSpaced, good("R5"), good("R6"), good("R7"), good("R8"), good("R9")}
		const total = 10

		d := srctest.NewFunc(func(r srctest.Request) (srctest.Reply, bool) {
			u, _ := url.Parse(r.URL)
			switch u.Query().Get("page") {
			case "1":
				body := fmt.Sprintf(`{"jobs":[%s],"totalCount":%d,"count":%d}`, strings.Join(p1, ","), total, len(p1))
				return srctest.Reply{Status: 200, Body: []byte(body)}, true
			case "2":
				body := fmt.Sprintf(`{"jobs":[%s],"totalCount":%d,"count":%d}`, strings.Join(p2, ","), total, len(p2))
				return srctest.Reply{Status: 200, Body: []byte(body)}, true
			default:
				t.Errorf("unexpected page %s", u.Query().Get("page"))
				return srctest.Reply{}, false
			}
		})
		s := &source{d: d, now: func() time.Time { return fixedNow }, wait: func(context.Context, time.Duration) error { return nil }}
		skipped := 0
		ctx := srcutil.WithBadRowSink(context.Background(), func(_ sources.Board, n int, _ string) { skipped += n })
		got, err := s.List(ctx, board("x"))
		if err != nil {
			t.Fatalf("List: %v", err)
		}
		if len(got) != 9 {
			t.Fatalf("got %d postings, want 9", len(got))
		}
		if skipped != 1 {
			t.Errorf("skipped = %d, want 1", skipped)
		}
	})

	t.Run("repeated malformed row across overlapping queries counted once", func(t *testing.T) {
		b := board("")
		b.Search = ""
		b.Searches = []string{"ml", "ai"}
		d := srctest.NewFunc(func(r srctest.Request) (srctest.Reply, bool) {
			u, _ := url.Parse(r.URL)
			kw := u.Query().Get("keywords")
			rows := make([]string, 10)
			for i := 0; i < 9; i++ {
				rows[i] = good(fmt.Sprintf("%s%d", kw, i))
			}
			if kw == "ml" {
				rows[9] = badCompact
			} else {
				rows[9] = badSpaced
			}
			body := fmt.Sprintf(`{"jobs":[%s],"totalCount":10,"count":10}`, strings.Join(rows, ","))
			return srctest.Reply{Status: 200, Body: []byte(body)}, true
		})
		s := &source{d: d, now: func() time.Time { return fixedNow }, wait: func(context.Context, time.Duration) error { return nil }}
		skipped := 0
		ctx := srcutil.WithBadRowSink(context.Background(), func(_ sources.Board, n int, _ string) { skipped += n })
		got, err := s.List(ctx, b)
		if err != nil {
			t.Fatalf("List: %v", err)
		}
		if len(got) != 18 {
			t.Fatalf("got %d postings, want 18", len(got))
		}
		if skipped != 1 {
			t.Errorf("skipped = %d, want 1", skipped)
		}
	})
}
