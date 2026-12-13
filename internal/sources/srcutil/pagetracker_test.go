package srcutil

import (
	"encoding/json"
	"errors"
	"fmt"
	"testing"

	"github.com/bharathvbcr/Vani/internal/sources"
)

func TestPageTrackerValidAndMalformedDedupAcrossPagesAndTerms(t *testing.T) {
	var s sunk
	ctx := sinkCtx(&s)
	ctx, count := CountBadRows(ctx)
	rows := NewRows(ctx, sources.Board{Token: "pt"}, 0)

	pt := PageTracker[sampleRow]{
		Key:  func(r sampleRow) string { return r.ID },
		Rows: rows,
	}

	// Term 1, Page 1: 20 rows total with:
	// - 18 valid unique rows
	// - 1 malformed object with valid ID "bad-id-1"
	// - 1 malformed non-object (null)
	var page1 DecodedSlice[sampleRow]
	raw1 := `[` +
		`{"id":"bad-id-1","count":"bad"},` +
		`null,` +
		`{"id":"ok-1","count":1},{"id":"ok-2","count":2},{"id":"ok-3","count":3},{"id":"ok-4","count":4},` +
		`{"id":"ok-5","count":5},{"id":"ok-6","count":6},{"id":"ok-7","count":7},{"id":"ok-8","count":8},` +
		`{"id":"ok-9","count":9},{"id":"ok-10","count":10},{"id":"ok-11","count":11},{"id":"ok-12","count":12},` +
		`{"id":"ok-13","count":13},{"id":"ok-14","count":14},{"id":"ok-15","count":15},{"id":"ok-16","count":16},` +
		`{"id":"ok-17","count":17},{"id":"ok-18","count":18}]`
	if err := json.Unmarshal([]byte(raw1), &page1); err != nil {
		t.Fatalf("unmarshal page1: %v", err)
	}
	pt.NewTerm()
	res1, err := pt.Page(page1)
	if err != nil {
		t.Fatalf("page1: %v", err)
	}
	// Batch Rows.Add(20) ran BEFORE Rows.Bad, so 2 early bad rows on a 20-row
	// page (MaxGone(20)=2) both succeeded!
	if res1.Added != 20 || res1.BoardNew != 20 || res1.Repeated != 0 || res1.DecodeBad != 2 || len(res1.Rows) != 18 {
		t.Fatalf("page1 res = %+v", res1)
	}

	// Term 1, Page 2: repeats ok-1, repeats bad-id-1 (with different formatting
	// and even a different bad value), repeats null, plus 1 new valid row ok-19.
	var page2 DecodedSlice[sampleRow]
	raw2 := `[
		{"id":"ok-1","count":1},
		{"id":"bad-id-1","count":"still-bad"},
		null,
		{"id":"ok-19","count":19}
	]`
	if err := json.Unmarshal([]byte(raw2), &page2); err != nil {
		t.Fatalf("unmarshal page2: %v", err)
	}
	res2, err := pt.Page(page2)
	if err != nil {
		t.Fatalf("page2: %v", err)
	}
	if res2.Added != 1 || res2.BoardNew != 1 || res2.Repeated != 3 || res2.DecodeBad != 0 || len(res2.Rows) != 1 || res2.Rows[0].Value.ID != "ok-19" {
		t.Fatalf("page2 res = %+v", res2)
	}

	// Term 2, Page 1: overlaps with Term 1 on ok-2, bad-id-1, and null, plus
	// 1 new valid row ok-20. All 4 count toward Term 2's pagination (Added=4),
	// but only ok-20 is BoardNew=1, and bad-id-1 / null are NOT re-reported!
	pt.NewTerm()
	var term2Page1 DecodedSlice[sampleRow]
	raw3 := `[
		{"id":"ok-2","count":2},
		{"count":"bad","id":"bad-id-1"},
		null,
		{"id":"ok-20","count":20}
	]`
	if err := json.Unmarshal([]byte(raw3), &term2Page1); err != nil {
		t.Fatalf("unmarshal term2: %v", err)
	}
	res3, err := pt.Page(term2Page1)
	if err != nil {
		t.Fatalf("term2 page1: %v", err)
	}
	if res3.Added != 4 || res3.BoardNew != 1 || res3.Repeated != 0 || res3.DecodeBad != 0 || len(res3.Rows) != 1 || res3.Rows[0].Value.ID != "ok-20" {
		t.Fatalf("term2 res = %+v", res3)
	}

	if err := rows.Done(); err != nil {
		t.Fatalf("rows.Done: %v", err)
	}
	if pt.BoardTotal() != 22 {
		t.Fatalf("BoardTotal = %d, want 22", pt.BoardTotal())
	}
	if lc := count(); lc.Total != 22 || lc.Skipped != 2 || !lc.Used {
		t.Fatalf("CountBadRows = %+v, want Total=22 Skipped=2 Used=true", lc)
	}
	if s.calls != 1 || s.skipped != 2 {
		t.Fatalf("sink = %+v, want 1 call with 2 skipped", s)
	}
}

func TestPageTrackerStrictWithinTerm(t *testing.T) {
	var s sunk
	rows := NewRows(sinkCtx(&s), sources.Board{Token: "strict"}, 0)
	pt := PageTracker[sampleRow]{
		Key:              func(r sampleRow) string { return r.ID },
		Rows:             rows,
		StrictWithinTerm: true,
	}

	// Page 1 has ok-1 and a malformed row (null).
	var p1 DecodedSlice[sampleRow]
	if err := json.Unmarshal([]byte(`[{"id":"ok-1","count":1},null]`), &p1); err != nil {
		t.Fatal(err)
	}
	pt.NewTerm()
	if _, err := pt.Page(p1); err != nil {
		t.Fatalf("page1: %v", err)
	}

	// Page 2 repeats null (malformed row is deduplicated, NOT a duplicate-ID error).
	var p2 DecodedSlice[sampleRow]
	if err := json.Unmarshal([]byte(`[null,{"id":"ok-2","count":2}]`), &p2); err != nil {
		t.Fatal(err)
	}
	res2, err := pt.Page(p2)
	if err != nil {
		t.Fatalf("page2 repeated malformed row should deduplicate, got err: %v", err)
	}
	if res2.Repeated != 1 || res2.Added != 1 || res2.DecodeBad != 0 {
		t.Fatalf("page2 res = %+v", res2)
	}

	// Page 3 repeats valid ok-1 within the same term -> must return DuplicateRowError.
	var p3 DecodedSlice[sampleRow]
	if err := json.Unmarshal([]byte(`[{"id":"ok-1","count":1}]`), &p3); err != nil {
		t.Fatal(err)
	}
	_, err = pt.Page(p3)
	var dup *DuplicateRowError
	if !errors.As(err, &dup) || !errors.Is(err, ErrDuplicateRow) || dup.Key != "ok-1" {
		t.Fatalf("expected DuplicateRowError for ok-1, got %v", err)
	}

	// Starting a new term allows ok-1 to appear again without error (deduped at board level).
	pt.NewTerm()
	res4, err := pt.Page(p3)
	if err != nil {
		t.Fatalf("new term ok-1: %v", err)
	}
	if res4.Added != 1 || res4.BoardNew != 0 || len(res4.Rows) != 0 {
		t.Fatalf("new term res = %+v", res4)
	}
}

func TestPageTrackerBatchAddBeforeBadToleratesEarlyMalformedRows(t *testing.T) {
	var s sunk
	rows := NewRows(sinkCtx(&s), sources.Board{Token: "batch"}, 0)
	pt := PageTracker[sampleRow]{
		Key:  func(r sampleRow) string { return r.ID },
		Rows: rows,
		WrapDecodeErr: func(idx int, err error) error {
			return fmt.Errorf("idx %d: %w", idx, err)
		},
	}

	// 100-row page where rows 0 and 1 are malformed (non-objects with distinct payloads).
	// Per-row Add(1) would fail on row 1 (2 > MaxGone(2)=1). Batch Add(100) allows up to 10.
	raw := make([]byte, 0, 2048)
	raw = append(raw, `[null,"not-an-object"`...)
	for i := 2; i < 100; i++ {
		raw = append(raw, fmt.Sprintf(`,{"id":"j-%d","count":%d}`, i, i)...)
	}
	raw = append(raw, ']')

	var page DecodedSlice[sampleRow]
	if err := json.Unmarshal(raw, &page); err != nil {
		t.Fatal(err)
	}
	pt.NewTerm()
	res, err := pt.Page(page)
	if err != nil {
		t.Fatalf("100-row page with 2 early bad rows failed: %v", err)
	}
	if res.BoardNew != 100 || res.DecodeBad != 2 || len(res.Rows) != 98 {
		t.Fatalf("res = %+v", res)
	}
	if err := rows.Done(); err != nil {
		t.Fatalf("Done: %v", err)
	}
	if s.skipped != 2 || s.first != "idx 0: row is not a JSON object" {
		t.Fatalf("sink = %+v", s)
	}
}
