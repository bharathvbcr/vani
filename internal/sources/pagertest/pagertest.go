// Package pagertest is the shared contract test for a total-counted paged
// adapter's first-page total invariant (srcutil.TotalCoversRows): a first page
// cannot list more distinct jobs than the search counts, an honest empty
// listing (zero total and zero rows) succeeds, and duplicate IDs on page one
// are deduplicated before comparing against the reported total.
package pagertest

import (
	"context"
	"errors"
	"testing"

	"github.com/bharathvbcr/Vani/internal/posting"
	"github.com/bharathvbcr/Vani/internal/sources/srcutil"
)

// Case describes one total-counted paged adapter.
type Case struct {
	// List runs the adapter's List over a first-page payload, with ctx.
	List func(ctx context.Context, payload string) ([]posting.Posting, error)
	// Payload builds a first-page listing reporting total and containing one
	// valid row per entry in ids (which may repeat to test deduplication).
	Payload func(total int, ids []int) string
	// ErrShape is the adapter's shape error that must wrap
	// srcutil.ErrTotalBelowRows when total is below the distinct rows served.
	ErrShape error
}

// Check runs the first-page total contract against one adapter.
func Check(t *testing.T, c Case) {
	t.Helper()
	if c.List == nil || c.Payload == nil || c.ErrShape == nil {
		t.Fatal("pagertest.Case requires List, Payload, and ErrShape")
	}

	assertReject := func(t *testing.T, total int, ids []int) {
		t.Helper()
		got, err := c.List(context.Background(), c.Payload(total, ids))
		if err == nil {
			t.Fatalf("total=%d ids=%v: accepted and returned %d postings; want ErrShape wrapping ErrTotalBelowRows", total, ids, len(got))
		}
		if !errors.Is(err, c.ErrShape) || !errors.Is(err, srcutil.ErrTotalBelowRows) {
			t.Errorf("total=%d ids=%v: err = %v; want %v wrapping %v", total, ids, err, c.ErrShape, srcutil.ErrTotalBelowRows)
		}
		if got != nil {
			t.Errorf("total=%d ids=%v: failed listing returned %d postings, want nil", total, ids, len(got))
		}
	}

	t.Run("zero total with zero rows", func(t *testing.T) {
		got, err := c.List(context.Background(), c.Payload(0, nil))
		if err != nil {
			t.Fatalf("total=0 ids=nil: unexpected error: %v", err)
		}
		if len(got) != 0 {
			t.Fatalf("total=0 ids=nil: got %d postings, want 0", len(got))
		}
	})

	t.Run("zero total with non-empty rows", func(t *testing.T) {
		assertReject(t, 0, []int{1, 2})
	})

	t.Run("positive total below distinct rows", func(t *testing.T) {
		assertReject(t, 2, []int{1, 2, 3})
	})

	t.Run("duplicate IDs with distinct count equal to total", func(t *testing.T) {
		got, err := c.List(context.Background(), c.Payload(2, []int{1, 1, 2}))
		if err != nil {
			t.Fatalf("total=2 ids=[1 1 2]: unexpected error: %v", err)
		}
		if len(got) != 2 {
			t.Fatalf("total=2 ids=[1 1 2]: got %d postings, want 2 distinct postings", len(got))
		}
	})

	t.Run("duplicate IDs with distinct count above total", func(t *testing.T) {
		assertReject(t, 2, []int{1, 1, 2, 3})
	})
}
