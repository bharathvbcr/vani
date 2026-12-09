package srcutil

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"testing"

	"github.com/bharathvbcr/Vani/internal/egress"
	"github.com/bharathvbcr/Vani/internal/posting"
	"github.com/bharathvbcr/Vani/internal/sources"
)

// stepLimited is a detail request the host still answered 429 after its retries.
func stepLimited() error {
	return &RateLimitedError{Host: "acme.wd5.myworkdayjobs.com", Method: http.MethodGet, Path: "/job/x", Attempts: 1, Why: "gave up",
		Status: &egress.StatusError{Code: http.StatusTooManyRequests, Method: http.MethodGet, Host: "acme.wd5.myworkdayjobs.com"}}
}

// A 429 on one detail request used to fail a board whose listing was read
// (NVIDIA, 2026-12-03: 1134 listed, 871 reused, failed on one detail). Now the
// step sends nothing more, keeps what it has, returns the stored re-reads as
// stored and leaves the new rows out, and counts every row it did not read as
// Unanswered, so the board reads as partial.
func TestDetailStepRateLimitStopsRequestsAndKeepsTheListing(t *testing.T) {
	// Rows 0-2 new, 3-5 re-reads, 6-9 reused. Row 1's request is rate limited.
	d, asked := stepOf(10, 3, 3, map[int]error{1: stepLimited()})
	left := 0
	d.LeftOut = func(int, error) error { left++; return nil }
	res, err := d.Run(context.Background())
	if err != nil {
		t.Fatalf("a detail 429 failed a board whose listing was read: %v", err)
	}
	if !slices.Equal(*asked, []int{0, 1}) {
		t.Fatalf("requests %v: nothing may be sent after the 429", *asked)
	}
	if res.Fetched != 1 || res.Refreshed != 0 || res.Reused != 4 || res.Unanswered != 5 || res.LeftOut != 2 || left != 2 {
		t.Fatalf("result %+v, LeftOut hook ran %d times", res, left)
	}
	if got := keysOf(res.Slots); got != "fetched-0 - - stored-3 stored-4 stored-5 stored-6 stored-7 stored-8 stored-9" {
		t.Fatalf("slots %s", got)
	}
}

// A new row may be left out only where a deferred one may: without CanDefer the
// board fails rate limited, as it did before.
func TestDetailStepRateLimitOnAnUndeferrableNewRowFailsRateLimited(t *testing.T) {
	d, _ := stepOf(10, 3, 3, map[int]error{1: stepLimited()})
	d.CanDefer = false
	_, err := d.Run(context.Background())
	if !errors.Is(err, ErrRateLimited) {
		t.Fatalf("err = %v, want the rate limit", err)
	}
	// A 429 among the re-reads leaves no new row out, so it needs no CanDefer.
	d, asked := stepOf(10, 3, 3, map[int]error{4: stepLimited()})
	d.CanDefer = false
	res, err := d.Run(context.Background())
	if err != nil || res.Fetched != 3 || res.Refreshed != 1 || res.Unanswered != 2 || res.LeftOut != 0 || len(*asked) != 5 {
		t.Fatalf("429 on a re-read: %+v, asked %v, %v", res, *asked, err)
	}
}

// The LeftOut hook still guards each new row the rate limit leaves out.
func TestDetailStepRateLimitAsksLeftOutForEveryNewRow(t *testing.T) {
	d, _ := stepOf(10, 3, 0, map[int]error{0: stepLimited()})
	refusal := errors.New("may be stored")
	d.LeftOut = func(i int, err error) error {
		if i == 2 {
			return fmt.Errorf("row %d: %w: %w", i, refusal, err)
		}
		return nil
	}
	_, err := d.Run(context.Background())
	if !errors.Is(err, refusal) || !errors.Is(err, ErrRateLimited) {
		t.Fatalf("err = %v, want the hook's refusal wrapping the rate limit", err)
	}
}

// A step that answered nothing and reused nothing has no listing to keep: the
// board is rate limited, named by the row that was refused.
func TestDetailStepRateLimitWithNothingToShowIsRateLimited(t *testing.T) {
	d, _ := stepOf(3, 3, 0, map[int]error{0: stepLimited()})
	_, err := d.Run(context.Background())
	if !errors.Is(err, ErrRateLimited) {
		t.Fatalf("err = %v, want the rate limit", err)
	}
	if want := "row 0: "; len(err.Error()) < len(want) || err.Error()[:len(want)] != want {
		t.Fatalf("err = %q, want it worded by FetchErr for row 0", err)
	}
}

// Stored re-reads alone are something to show: the listing named them and the
// ledger holds them.
func TestDetailStepRateLimitOnTheFirstReReadKeepsStoredRows(t *testing.T) {
	d, _ := stepOf(3, 0, 3, map[int]error{0: stepLimited()})
	res, err := d.Run(context.Background())
	if err != nil || res.Unanswered != 3 || keysOf(res.Slots) != "stored-0 stored-1 stored-2" {
		t.Fatalf("%+v %s, %v", res, keysOf(res.Slots), err)
	}
}

// An unusable stored row the rate limit leaves unread is held when a sink can
// report it, and fails the board (rate limited) when none can.
func TestDetailStepRateLimitHoldsUnusableRowsOnlyWithASink(t *testing.T) {
	run := func(ctx context.Context) (DetailResult, error) {
		rows := []DetailRow{{ID: "b", Stored: true, Unusable: true}, {ID: "c", Stored: true, Unusable: true}}
		pl := PlanDetails(rows, 0, 10)
		calls := 0
		return DetailStep{
			Board: sources.Board{ATS: posting.Workday, Token: "t"}, Rows: len(rows), Plan: pl, Concurrency: 1,
			Fetch: func(context.Context, int) (*posting.Posting, error) {
				if calls++; calls == 2 {
					return nil, stepLimited()
				}
				return &posting.Posting{Description: "read"}, nil
			},
			Reuse: func(int) posting.Posting { return posting.Posting{Description: "stored"} },
		}.Run(ctx)
	}
	var sk w1dSink
	res, err := run(sk.ctx())
	if err != nil || res.Held != 1 || res.Refreshed != 1 || res.Unanswered != 1 || !slices.Equal(sk.skipped, []int{1}) {
		t.Fatalf("with a sink: %+v, sink %v, %v", res, sk.skipped, err)
	}
	if _, err := run(context.Background()); !errors.Is(err, ErrRateLimited) {
		t.Fatalf("without a sink: err = %v, want the rate limit", err)
	}
}
