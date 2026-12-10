package ibm

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/bharathvbcr/Vani/internal/sources/srcutil"
)

func w3cHits(t *testing.T, n int) []map[string]any {
	t.Helper()
	var hits []map[string]any
	for i := 0; i < n; i++ {
		hits = append(hits, numbered(t, 30000+i, fmt.Sprintf("Role %d", i)))
	}
	return hits
}

// A reported total below the distinct rows served on page 0 is not trusted to
// end the walk: before the fix total == 0 returned an empty listing before
// reading hits, and 0 < total < len(out) returned only page 0 with nil error.
func TestW3cTotalBelowRowsFailsTheBoard(t *testing.T) {
	for _, total := range []int{0, 1, 50, 99} {
		t.Run(fmt.Sprint(total), func(t *testing.T) {
			s, d := newSource(handler(t, map[string][]map[string]any{"x": w3cHits(t, 250)}, map[string]int{"x": total}))
			got, err := s.List(context.Background(), ibmBoard("x"))
			if err == nil {
				t.Fatalf("listed %d postings of a search that counts %d and serves 100 rows on page 0", len(got), total)
			}
			if !errors.Is(err, srcutil.ErrTotalBelowRows) || !errors.Is(err, ErrShape) {
				t.Errorf("err %v, want ErrShape wrapping ErrTotalBelowRows", err)
			}
			if got != nil {
				t.Errorf("a failed board returned %d postings", len(got))
			}
			if len(d.Requests()) != 1 {
				t.Errorf("took %d requests, want 1", len(d.Requests()))
			}
		})
	}
}

// A total below the distinct jobs still fails the board when ids repeat: the
// raw rows (4) exceed the total (2) and so do the distinct ids (3).
func TestW3c2TotalBelowDistinctFailsTheBoard(t *testing.T) {
	h := w3cHits(t, 3)
	s, _ := newSource(constant(200, reply(2, "eq", []map[string]any{h[0], h[0], h[1], h[2]})))
	got, err := s.List(context.Background(), ibmBoard("x"))
	if err == nil {
		t.Fatalf("listed %d postings of a search that counts 2 and served 3 distinct", len(got))
	}
	if !errors.Is(err, srcutil.ErrTotalBelowRows) || !errors.Is(err, ErrShape) {
		t.Errorf("err %v, want ErrShape wrapping ErrTotalBelowRows", err)
	}
	if got != nil {
		t.Errorf("a failed board returned %d postings", len(got))
	}
}

// Repeated ids on page 0 do not fail when distinct ids do not exceed total.
func TestW3c2RepeatedIDsWithinTotalSucceed(t *testing.T) {
	h := w3cHits(t, 3)
	s, d := newSource(constant(200, reply(3, "eq", []map[string]any{h[0], h[0], h[1], h[1], h[2]})))
	got, err := s.List(context.Background(), ibmBoard("x"))
	if err != nil || len(got) != 3 || len(d.Requests()) != 1 {
		t.Fatalf("got %d postings, %d requests, err %v; want 3 postings in 1 request", len(got), len(d.Requests()), err)
	}
}

// Zero total with zero hits remains an honest empty listing, and totals at or
// above distinct first-page rows page to completion.
func TestW3cTotalAtOrAboveRows(t *testing.T) {
	for _, n := range []int{0, 100, 101, 250} {
		t.Run(fmt.Sprint(n), func(t *testing.T) {
			s, _ := newSource(handler(t, map[string][]map[string]any{"x": w3cHits(t, n)}, nil))
			got, err := s.List(context.Background(), ibmBoard("x"))
			if err != nil || len(got) != n {
				t.Errorf("%d rows: got %d, err %v", n, len(got), err)
			}
		})
	}
}
