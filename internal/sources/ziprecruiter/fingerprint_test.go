package ziprecruiter

import (
	"context"
	"testing"
	"time"

	"github.com/bharathvbcr/Vani/internal/posting"
	"github.com/bharathvbcr/Vani/internal/sources"
	"github.com/bharathvbcr/Vani/internal/sources/srctest"
	"github.com/bharathvbcr/Vani/internal/sources/srcutil"
)

func TestZipRecruiterDeduplicatesMalformedRowsAcrossShiftedPagesAndTerms(t *testing.T) {
	malformed := `{"listing_key":"bad","days_ago":"not-a-number"}`
	goodRow := func(id string) string {
		return zrRow(key(id), "Engineer "+id)
	}

	f := &fake{
		t: t,
		call: func(args map[string]any) srctest.Reply {
			kw, _ := args["job_role"].(string)
			offset := offsetOf(args)
			var rows []string
			switch kw {
			case "t1":
				if offset == 0 {
					rows = []string{malformed, goodRow("k1"), goodRow("k2"), goodRow("k3"), goodRow("k4")}
				} else {
					// Shifted page repeats malformed + 4 new rows -> added == 4 < PageSize (5), stops paging!
					rows = []string{malformed, goodRow("k5"), goodRow("k6"), goodRow("k7"), goodRow("k8")}
				}
			case "t2":
				if offset == 0 {
					rows = []string{malformed, goodRow("k7"), goodRow("k8"), goodRow("k9"), goodRow("k10")}
				} else {
					rows = []string{malformed, goodRow("k10")}
				}
			}
			return result(page("OK", 10, rows))
		},
	}

	var st Stats
	s := &source{d: f.doer(), now: func() time.Time { return fixedNow }, wait: func(ctx context.Context, _ time.Duration) error { return ctx.Err() }, report: func(_ sources.Board, got Stats) { st = got }}
	var sinkTotal int
	ctx := srcutil.WithBadRowSink(context.Background(), func(_ sources.Board, skipped int, _ string) {
		sinkTotal += skipped
	})
	b := sources.Board{
		ATS: posting.ZipRecruiter, Token: Token, Company: "ZipRecruiter",
		Search: "t1", Searches: []string{"t2"},
		Filters: map[string][]string{"location": {"Austin, TX"}, "country": {"US"}},
	}
	got, err := s.List(ctx, b)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	// Unique valid postings: k1..k10 = 10.
	if len(got) != 10 {
		t.Fatalf("got %d postings, want 10", len(got))
	}
	// Malformed row repeated across shifted page and second term must charge Rows.Bad once.
	if sinkTotal != 1 {
		t.Fatalf("sinkTotal = %d, want 1", sinkTotal)
	}
	// Listed = 10 valid + 1 deduplicated malformed row = 11 (not 13).
	if st.Listed != 11 {
		t.Fatalf("Stats.Listed = %d, want 11", st.Listed)
	}
}
