package jibe

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"strconv"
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

func TestBadRowsMultiPageMalformedDeduplication(t *testing.T) {
	tmpl := fixtureJobs(t)[1]
	marshal := func(v any) string {
		raw, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		return string(raw)
	}
	goodRow := func(id string) string {
		return marshal(map[string]any{"data": synth(tmpl, id)})
	}
	malformedRow := func(id string) string {
		j := synth(tmpl, id)
		j["category"] = "Engineering" // wrong type: triggers DecodedRow.Err
		return marshal(map[string]any{"data": j})
	}
	makePage := func(total int, rows ...string) []byte {
		return []byte(fmt.Sprintf(`{"jobs":[%s],"totalCount":%d,"count":%d}`, strings.Join(rows, ","), total, total))
	}
	runPages := func(t *testing.T, pages map[int][]byte) ([]posting.Posting, error, int, int, int) {
		t.Helper()
		fetched := 0
		d := srctest.NewFunc(func(r srctest.Request) (srctest.Reply, bool) {
			u, err := url.Parse(r.URL)
			if err != nil {
				t.Errorf("parse url %q: %v", r.URL, err)
				return srctest.Reply{}, false
			}
			page, err := strconv.Atoi(u.Query().Get("page"))
			if err != nil {
				t.Errorf("page param %q: %v", u.Query().Get("page"), err)
				return srctest.Reply{}, false
			}
			fetched++
			body, ok := pages[page]
			if !ok {
				return srctest.Reply{Status: 200, Body: makePage(0)}, true
			}
			return srctest.Reply{Status: 200, Body: body}, true
		})
		s := &source{d: d, now: func() time.Time { return fixedNow }, wait: func(context.Context, time.Duration) error { return nil }}
		var calls, skipped int
		ctx := srcutil.WithBadRowSink(context.Background(), func(_ sources.Board, n int, _ string) {
			calls++
			skipped += n
		})
		got, err := s.List(ctx, board("x"))
		return got, err, calls, skipped, fetched
	}

	t.Run("shifted malformed row does not overcount readCount or bad rows", func(t *testing.T) {
		bad := malformedRow("BAD1")
		pages := map[int][]byte{
			1: makePage(6, goodRow("R0"), goodRow("R1"), bad),
			2: makePage(6, bad, goodRow("R2"), goodRow("R3")),
			3: makePage(6, goodRow("R4")),
		}
		got, err, calls, skipped, fetched := runPages(t, pages)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if len(got) != 5 || calls != 1 || skipped != 1 || fetched != 3 {
			t.Fatalf("got %d postings, calls=%d skipped=%d fetched=%d; want 5 postings, calls=1 skipped=1 fetched=3", len(got), calls, skipped, fetched)
		}
	})

	t.Run("repeated page with malformed row fails with added nothing", func(t *testing.T) {
		bad := malformedRow("BAD1")
		page1 := makePage(6, goodRow("R0"), goodRow("R1"), bad)
		pages := map[int][]byte{
			1: page1,
			2: page1,
		}
		got, err, calls, skipped, fetched := runPages(t, pages)
		if !errors.Is(err, ErrShape) {
			t.Fatalf("got %d postings, err=%v; want ErrShape", len(got), err)
		}
		if calls != 0 || skipped != 0 || fetched != 2 {
			t.Fatalf("calls=%d skipped=%d fetched=%d; want calls=0 skipped=0 fetched=2", calls, skipped, fetched)
		}
	})

	t.Run("two identical malformed rows on same page count separately", func(t *testing.T) {
		rows := make([]string, 20)
		rows[0] = `null`
		rows[1] = `null`
		for i := 2; i < 20; i++ {
			rows[i] = goodRow(fmt.Sprintf("R%d", i))
		}
		pages := map[int][]byte{
			1: makePage(20, rows...),
		}
		got, err, calls, skipped, fetched := runPages(t, pages)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if len(got) != 18 || calls != 1 || skipped != 2 || fetched != 1 {
			t.Fatalf("got %d postings, calls=%d skipped=%d fetched=%d; want 18 postings, calls=1 skipped=2 fetched=1", len(got), calls, skipped, fetched)
		}
	})

	t.Run("three identical malformed rows on twenty-row page fail", func(t *testing.T) {
		rows := make([]string, 20)
		rows[0] = `null`
		rows[1] = `null`
		rows[2] = `null`
		for i := 3; i < 20; i++ {
			rows[i] = goodRow(fmt.Sprintf("R%d", i))
		}
		pages := map[int][]byte{
			1: makePage(20, rows...),
		}
		got, err, calls, skipped, _ := runPages(t, pages)
		if err == nil || calls != 0 || skipped != 0 {
			t.Fatalf("got %d postings, err=%v, calls=%d skipped=%d; want error with no report", len(got), err, calls, skipped)
		}
	})

	t.Run("two identical malformed rows repeated on page 2 fail", func(t *testing.T) {
		rows := make([]string, 20)
		rows[0] = `null`
		rows[1] = `null`
		for i := 2; i < 20; i++ {
			rows[i] = goodRow(fmt.Sprintf("R%d", i))
		}
		page1 := makePage(25, rows...)
		pages := map[int][]byte{
			1: page1,
			2: page1,
		}
		got, err, calls, skipped, fetched := runPages(t, pages)
		if !errors.Is(err, ErrShape) {
			t.Fatalf("got %d postings, err=%v; want ErrShape", len(got), err)
		}
		if calls != 0 || skipped != 0 || fetched != 2 {
			t.Fatalf("calls=%d skipped=%d fetched=%d; want calls=0 skipped=0 fetched=2", calls, skipped, fetched)
		}
	})
}
