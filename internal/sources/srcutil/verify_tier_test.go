package srcutil

import (
	"context"
	"errors"
	"slices"
	"testing"

	"github.com/bharathvbcr/Vani/internal/posting"
	"github.com/bharathvbcr/Vani/internal/sources"
)

func TestPlanDetailsVerifyTierPriorityAndAccounting(t *testing.T) {
	const day = 10
	// Pick a stored ID whose RefreshTurn is true on day, and one false.
	var dueID, idleID string
	for i := 0; i < 1000 && (dueID == "" || idleID == ""); i++ {
		id := string(rune('a'+i%26)) + string(rune('0'+i/26))
		if RefreshTurn(id, day) && dueID == "" {
			dueID = id
		} else if !RefreshTurn(id, day) && idleID == "" {
			idleID = id
		}
	}

	rows := []DetailRow{
		{ID: "verify-0", Verify: true},                   // 0: verify
		{ID: "fresh-1"},                                  // 1: fresh
		{ID: "drop-2", Drop: true},                       // 2: prefiltered
		{ID: "drop-verify-3", Drop: true, Verify: true},  // 3: Drop wins over Verify
		{ID: "stored-verify-4", Stored: true, Verify: true}, // 4: Stored ignores Verify (idle or due)
		{ID: "unusable-5", Stored: true, Unusable: true}, // 5: unusable
		{ID: "changed-6", Stored: true, Changed: true},   // 6: changed
		{ID: dueID, Stored: true},                        // 7: scheduled
		{ID: idleID, Stored: true},                       // 8: reuse
		{ID: "verify-9", Verify: true},                   // 9: verify
		{ID: "fresh-10"},                                 // 10: fresh
	}
	// Make row 4 definitely idle so accounting is deterministic.
	rows[4].ID = idleID

	assertAccounting := func(t *testing.T, p DetailPlan, limit int) {
		t.Helper()
		total := len(p.Fetch) + len(p.Reuse) + len(p.Held) + p.Deferred + p.Prefiltered
		if total != len(rows) {
			t.Fatalf("accounting mismatch: fetch=%d reuse=%d held=%d deferred=%d prefiltered=%d sum=%d want=%d",
				len(p.Fetch), len(p.Reuse), len(p.Held), p.Deferred, p.Prefiltered, total, len(rows))
		}
		if len(p.Fetch) > max(limit, 0) {
			t.Fatalf("len(Fetch)=%d exceeds limit=%d", len(p.Fetch), limit)
		}
	}

	// Limit 1: only unusable fits; both fresh and both verify deferred; changed+scheduled reused.
	p := PlanDetails(rows, day, 1)
	assertAccounting(t, p, 1)
	if !slices.Equal(p.Fetch, []int{5}) || p.New != 0 || p.Verify != 0 || p.Unusable != 1 || p.Deferred != 4 || p.Prefiltered != 2 {
		t.Fatalf("limit=1: %+v", p)
	}

	// Limit 3: unusable (1) + both fresh (2) fit; both verify deferred.
	p = PlanDetails(rows, day, 3)
	assertAccounting(t, p, 3)
	if !slices.Equal(p.Fetch, []int{1, 10, 5}) || p.New != 2 || p.Verify != 0 || p.Unusable != 1 || p.Deferred != 2 {
		t.Fatalf("limit=3: %+v", p)
	}

	// Limit 4: unusable (1) + both fresh (2) + 1 verify; 1 verify deferred.
	p = PlanDetails(rows, day, 4)
	assertAccounting(t, p, 4)
	if !slices.Equal(p.Fetch, []int{1, 10, 0, 5}) || p.New != 3 || p.Verify != 1 || p.Unusable != 1 || p.Deferred != 1 {
		t.Fatalf("limit=4: %+v", p)
	}

	// Limit 6: unusable (1) + fresh (2) + verify (2) + changed (1); scheduled reused.
	p = PlanDetails(rows, day, 6)
	assertAccounting(t, p, 6)
	if !slices.Equal(p.Fetch, []int{1, 10, 0, 9, 5, 6}) || p.New != 4 || p.Verify != 2 || p.Unusable != 1 || p.Deferred != 0 {
		t.Fatalf("limit=6: %+v", p)
	}

	// Limit 7: all fetchable rows fit in order: fresh, verify, unusable, changed, scheduled.
	p = PlanDetails(rows, day, 7)
	assertAccounting(t, p, 7)
	if !slices.Equal(p.Fetch, []int{1, 10, 0, 9, 5, 6, 7}) || p.New != 4 || p.Verify != 2 || p.Unusable != 1 || p.Deferred != 0 {
		t.Fatalf("limit=7: %+v", p)
	}

	// Limit 0 and negative: unusable is Held, fresh+verify Deferred.
	for _, lim := range []int{0, -5} {
		p = PlanDetails(rows, day, lim)
		assertAccounting(t, p, lim)
		if len(p.Fetch) != 0 || !slices.Equal(p.Held, []int{5}) || p.Deferred != 4 || p.Prefiltered != 2 {
			t.Fatalf("limit=%d: %+v", lim, p)
		}
	}
}

func TestPlanDetailsStaffFloodNeverStarvesFreshRows(t *testing.T) {
	// 500 staff_plus Verify rows listed BEFORE 20 regular fresh rows, limit=50.
	rows := make([]DetailRow, 0, 520)
	for i := 0; i < 500; i++ {
		rows = append(rows, DetailRow{ID: "staff", Verify: true})
	}
	for i := 0; i < 20; i++ {
		rows = append(rows, DetailRow{ID: "fresh"})
	}
	p := PlanDetails(rows, 0, 50)
	if len(p.Fetch) != 50 || p.New != 50 || p.Verify != 30 || p.Deferred != 470 {
		t.Fatalf("flood plan: len(Fetch)=%d New=%d Verify=%d Deferred=%d", len(p.Fetch), p.New, p.Verify, p.Deferred)
	}
	// First 20 fetched rows must be all 20 regular fresh rows (indexes 500..519).
	for k := 0; k < 20; k++ {
		if p.Fetch[k] != 500+k {
			t.Fatalf("Fetch[%d] = %d, want fresh row %d", k, p.Fetch[k], 500+k)
		}
	}
	// Remaining 30 are the first 30 Verify rows (indexes 0..29).
	for k := 0; k < 30; k++ {
		if p.Fetch[20+k] != k {
			t.Fatalf("Fetch[%d] = %d, want verify row %d", 20+k, p.Fetch[20+k], k)
		}
	}
}

func TestDetailStepVerifyRowTimeoutIsDeferredAsNewRow(t *testing.T) {
	rows := []DetailRow{
		{ID: "fresh-0"},
		{ID: "verify-1", Verify: true},
	}
	pl := PlanDetails(rows, 0, 10)
	timeoutErr := context.DeadlineExceeded
	res, err := DetailStep{
		Board:    sources.Board{ATS: posting.Workday, Token: "acme"},
		Rows:     len(rows),
		Plan:     pl,
		CanDefer: true,
		Fetch: func(_ context.Context, i int) (*posting.Posting, error) {
			if i == 1 {
				return nil, timeoutErr
			}
			p := posting.Posting{Key: "wd:acme:0", Title: "Software Engineer"}
			return &p, nil
		},
		Reuse: func(int) posting.Posting {
			t.Fatal("verify row must not be reused")
			return posting.Posting{}
		},
	}.Run(context.Background())
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if res.Fetched != 1 || res.Unanswered != 1 || res.LeftOut != 1 {
		t.Fatalf("res: %+v", res)
	}
	// Non-transient error on a Verify row still fails the board.
	fatalErr := errors.New("bad json")
	_, err = DetailStep{
		Board:    sources.Board{ATS: posting.Workday, Token: "acme"},
		Rows:     len(rows),
		Plan:     pl,
		CanDefer: true,
		Fetch: func(_ context.Context, i int) (*posting.Posting, error) {
			if i == 1 {
				return nil, fatalErr
			}
			p := posting.Posting{Key: "wd:acme:0", Title: "Software Engineer"}
			return &p, nil
		},
	}.Run(context.Background())
	if !errors.Is(err, fatalErr) {
		t.Fatalf("err = %v, want %v", err, fatalErr)
	}
}
