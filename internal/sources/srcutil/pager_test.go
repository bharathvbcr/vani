package srcutil

import (
	"errors"
	"testing"
)

func TestApproxPagerDriftingTotalsAndZeroGrowthFinalPages(t *testing.T) {
	t.Run("exact match finishes on final page", func(t *testing.T) {
		p := ApproxPager{Limit: 100}
		dec, err := p.Step(PageStep{Page: 1, Total: 40, RawRows: 20, Added: 20})
		if err != nil || dec != PageContinue {
			t.Fatalf("page 1: dec=%v err=%v", dec, err)
		}
		dec, err = p.Step(PageStep{Page: 2, Total: 40, RawRows: 20, Added: 20})
		if err != nil || dec != PageDone || p.Tolerated() != 0 {
			t.Fatalf("page 2: dec=%v err=%v tol=%d", dec, err, p.Tolerated())
		}
	})

	t.Run("zero-growth final page within shortfall succeeds", func(t *testing.T) {
		p := ApproxPager{Limit: 500}
		for pg := 1; pg <= 10; pg++ {
			dec, err := p.Step(PageStep{Page: pg, Total: 205, RawRows: 20, Added: 20})
			if err != nil || dec != PageContinue {
				t.Fatalf("page %d: dec=%v err=%v", pg, dec, err)
			}
		}
		dec, err := p.Step(PageStep{Page: 11, Total: 205, RawRows: 3, Added: 3})
		if err != nil || dec != PageContinue {
			t.Fatalf("page 11: dec=%v err=%v", dec, err)
		}
		// Page 12 returns only a duplicate row (RawRows=1, Added=0) with 203 of 205 read (shortfall=2).
		dec, err = p.Step(PageStep{Page: 12, Total: 205, RawRows: 1, Added: 0})
		if err != nil || dec != PageDone || p.Tolerated() != 2 {
			t.Fatalf("page 12: dec=%v err=%v tol=%d", dec, err, p.Tolerated())
		}
	})

	t.Run("zero-growth page past shortfall fails with ErrPageStalled", func(t *testing.T) {
		p := ApproxPager{Limit: 500}
		for pg := 1; pg <= 10; pg++ {
			_, _ = p.Step(PageStep{Page: pg, Total: 205, RawRows: 20, Added: 20})
		}
		_, _ = p.Step(PageStep{Page: 11, Total: 205, RawRows: 2, Added: 2})
		// 202 of 205 read -> 3 missing > shortfall(205)=2.
		_, err := p.Step(PageStep{Page: 12, Total: 205, RawRows: 1, Added: 0})
		if !errors.Is(err, ErrPageStalled) {
			t.Fatalf("err = %v, want ErrPageStalled", err)
		}
	})

	t.Run("drifting lower total uses page 1 floor", func(t *testing.T) {
		p := ApproxPager{Limit: 500}
		_, err := p.Step(PageStep{Page: 1, Total: 100, RawRows: 20, Added: 20})
		if err != nil {
			t.Fatal(err)
		}
		// Page 2 claims total dropped to 20 and returns empty: must fail incomplete, not stop early.
		_, err = p.Step(PageStep{Page: 2, Total: 20, RawRows: 0, Added: 0})
		if !errors.Is(err, ErrPageIncomplete) || p.Target() != 100 {
			t.Fatalf("err = %v target=%d, want ErrPageIncomplete target=100", err, p.Target())
		}
	})

	t.Run("HasTotalPages tolerates shortfall on last page and fails mid-walk", func(t *testing.T) {
		p := ApproxPager{Limit: 500, HasTotalPages: true}
		_, _ = p.Step(PageStep{Page: 1, Total: 201, TotalPages: 3, RawRows: 100, Added: 100})
		_, _ = p.Step(PageStep{Page: 2, Total: 201, TotalPages: 3, RawRows: 100, Added: 100})
		dec, err := p.Step(PageStep{Page: 3, Total: 201, TotalPages: 3, RawRows: 0, Added: 0})
		if err != nil || dec != PageDone || p.Tolerated() != 1 {
			t.Fatalf("last page: dec=%v err=%v tol=%d", dec, err, p.Tolerated())
		}

		p2 := ApproxPager{Limit: 500, HasTotalPages: true}
		_, _ = p2.Step(PageStep{Page: 1, Total: 400, TotalPages: 4, RawRows: 100, Added: 100})
		if _, err := p2.Step(PageStep{Page: 2, Total: 400, TotalPages: 4, RawRows: 0, Added: 0}); !errors.Is(err, ErrPageStalled) {
			t.Fatalf("mid-walk empty: err = %v, want ErrPageStalled", err)
		}
	})

	t.Run("over limit and total below rows fail", func(t *testing.T) {
		p := ApproxPager{Limit: 50}
		if _, err := p.Step(PageStep{Page: 1, Total: 51, RawRows: 50, Added: 50}); !errors.Is(err, ErrTooManyPostings) {
			t.Fatalf("over limit: err = %v", err)
		}
		p2 := ApproxPager{Limit: 50}
		if _, err := p2.Step(PageStep{Page: 1, Total: 5, RawRows: 10, Added: 10}); !errors.Is(err, ErrTotalBelowRows) {
			t.Fatalf("total below rows: err = %v", err)
		}
	})
}

// A total raised mid-walk stays the floor: a later page answering a lower
// total (here back to page 1's) cannot end the walk short of the raise, so the
// postings the raise counted are not silently missing (they would age as
// absent). The empty tail 10 short of 50 is over ApproxShortfall(50) and fails.
func TestApproxPagerMidWalkRaiseStaysTheFloor(t *testing.T) {
	p := ApproxPager{}
	if dec, err := p.Step(PageStep{Page: 1, Total: 40, RawRows: 20, Added: 20}); err != nil || dec != PageContinue {
		t.Fatalf("page 1: %v %v", dec, err)
	}
	if dec, err := p.Step(PageStep{Page: 2, Total: 50, RawRows: 20, Added: 20}); err != nil || dec != PageContinue {
		t.Fatalf("page 2: %v %v", dec, err)
	}
	if p.Target() != 50 {
		t.Fatalf("target after the raise = %d, want 50", p.Target())
	}
	dec, err := p.Step(PageStep{Page: 3, Total: 40, RawRows: 0, Added: 0})
	if !errors.Is(err, ErrPageIncomplete) {
		t.Fatalf("page 3 (total back to 40, empty, 40 of 50 read): dec %v err %v, want ErrPageIncomplete", dec, err)
	}
	if p.Target() != 50 {
		t.Fatalf("target after the drop = %d, want 50", p.Target())
	}
}

func TestApproxPagerStrictMode(t *testing.T) {
	t.Run("empty tail page fails even one short", func(t *testing.T) {
		p := ApproxPager{Limit: 500, Strict: true}
		if dec, err := p.Step(PageStep{Page: 1, Total: 100, RawRows: 99, Added: 99}); err != nil || dec != PageContinue {
			t.Fatalf("page 1: dec=%v err=%v", dec, err)
		}
		if _, err := p.Step(PageStep{Page: 2, Total: 100, RawRows: 0, Added: 0}); !errors.Is(err, ErrPageIncomplete) {
			t.Fatalf("page 2: err = %v, want ErrPageIncomplete", err)
		}
	})

	t.Run("zero-growth page fails even one short", func(t *testing.T) {
		p := ApproxPager{Limit: 500, Strict: true}
		if dec, err := p.Step(PageStep{Page: 1, Total: 100, RawRows: 99, Added: 99}); err != nil || dec != PageContinue {
			t.Fatalf("page 1: dec=%v err=%v", dec, err)
		}
		if _, err := p.Step(PageStep{Page: 2, Total: 100, RawRows: 1, Added: 0}); !errors.Is(err, ErrPageStalled) {
			t.Fatalf("page 2: err = %v, want ErrPageStalled", err)
		}
	})

	t.Run("mid-walk growth extends walk and completes on exact count", func(t *testing.T) {
		p := ApproxPager{Limit: 500, Strict: true}
		if dec, err := p.Step(PageStep{Page: 1, Total: 100, RawRows: 100, Added: 100}); err != nil || dec != PageDone {
			t.Fatalf("exact page 1: dec=%v err=%v", dec, err)
		}
		p2 := ApproxPager{Limit: 500, Strict: true}
		if dec, err := p2.Step(PageStep{Page: 1, Total: 150, RawRows: 100, Added: 100}); err != nil || dec != PageContinue {
			t.Fatalf("page 1: dec=%v err=%v", dec, err)
		}
		if dec, err := p2.Step(PageStep{Page: 2, Total: 220, RawRows: 100, Added: 100}); err != nil || dec != PageContinue {
			t.Fatalf("page 2: dec=%v err=%v", dec, err)
		}
		if p2.Target() != 220 {
			t.Fatalf("target = %d, want 220", p2.Target())
		}
		if dec, err := p2.Step(PageStep{Page: 3, Total: 200, RawRows: 20, Added: 20}); err != nil || dec != PageDone || p2.Tolerated() != 0 {
			t.Fatalf("page 3: dec=%v err=%v tol=%d", dec, err, p2.Tolerated())
		}
		if p2.Target() != 220 {
			t.Fatalf("target after lower page 3 = %d, want 220", p2.Target())
		}
	})

	t.Run("mid-walk total over limit fails", func(t *testing.T) {
		p := ApproxPager{Limit: 200, Strict: true}
		if dec, err := p.Step(PageStep{Page: 1, Total: 150, RawRows: 100, Added: 100}); err != nil || dec != PageContinue {
			t.Fatalf("page 1: dec=%v err=%v", dec, err)
		}
		if _, err := p.Step(PageStep{Page: 2, Total: 201, RawRows: 100, Added: 100}); !errors.Is(err, ErrTooManyPostings) {
			t.Fatalf("page 2: err = %v, want ErrTooManyPostings", err)
		}
	})
}

func TestApproxPagerNextOffsetAndEmptyFirstPage(t *testing.T) {
	t.Run("stops at NextOffset within shortfall", func(t *testing.T) {
		p := ApproxPager{Limit: 500}
		if dec, err := p.Step(PageStep{Page: 1, Total: 150, RawRows: 100, Added: 100, NextOffset: 100}); err != nil || dec != PageContinue {
			t.Fatalf("page 1: dec=%v err=%v", dec, err)
		}
		if dec, err := p.Step(PageStep{Page: 2, Total: 150, RawRows: 50, Added: 49, NextOffset: 150}); err != nil || dec != PageDone || p.Tolerated() != 1 {
			t.Fatalf("page 2: dec=%v err=%v tol=%d", dec, err, p.Tolerated())
		}
	})

	t.Run("fails at NextOffset beyond shortfall", func(t *testing.T) {
		p := ApproxPager{Limit: 500}
		_, _ = p.Step(PageStep{Page: 1, Total: 150, RawRows: 100, Added: 100, NextOffset: 100})
		if _, err := p.Step(PageStep{Page: 2, Total: 150, RawRows: 50, Added: 20, NextOffset: 150}); !errors.Is(err, ErrPageIncomplete) {
			t.Fatalf("page 2: err = %v, want ErrPageIncomplete", err)
		}
	})

	t.Run("continues when mid-walk growth exceeds NextOffset", func(t *testing.T) {
		p := ApproxPager{Limit: 500}
		if dec, err := p.Step(PageStep{Page: 1, Total: 150, RawRows: 100, Added: 100, NextOffset: 100}); err != nil || dec != PageContinue {
			t.Fatalf("page 1: dec=%v err=%v", dec, err)
		}
		if dec, err := p.Step(PageStep{Page: 2, Total: 200, RawRows: 50, Added: 50, NextOffset: 150}); err != nil || dec != PageContinue {
			t.Fatalf("page 2: dec=%v err=%v", dec, err)
		}
		if dec, err := p.Step(PageStep{Page: 3, Total: 200, RawRows: 50, Added: 50, NextOffset: 200}); err != nil || dec != PageDone || p.Tolerated() != 0 {
			t.Fatalf("page 3: dec=%v err=%v tol=%d", dec, err, p.Tolerated())
		}
	})

	t.Run("empty first page with count 1 fails", func(t *testing.T) {
		p := ApproxPager{Limit: 500}
		if _, err := p.Step(PageStep{Page: 1, Total: 1, RawRows: 0, Added: 0, NextOffset: 200}); !errors.Is(err, ErrPageIncomplete) {
			t.Fatalf("page 1 empty with total 1: err = %v, want ErrPageIncomplete", err)
		}
	})
}
