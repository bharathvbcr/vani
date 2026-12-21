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

func TestApproxPagerHasFinalPage(t *testing.T) {
	t.Run("exact multi-page and empty board succeed", func(t *testing.T) {
		p := ApproxPager{Limit: 100, HasFinalPage: true}
		dec, err := p.Step(PageStep{Page: 1, Total: 0, RawRows: 0, Added: 0, FinalPage: true})
		if err != nil || dec != PageDone || p.Tolerated() != 0 {
			t.Fatalf("empty board: dec=%v err=%v tol=%d", dec, err, p.Tolerated())
		}

		p2 := ApproxPager{Limit: 100, HasFinalPage: true}
		dec, err = p2.Step(PageStep{Page: 1, Total: 2, RawRows: 1, Added: 1, FinalPage: false})
		if err != nil || dec != PageContinue {
			t.Fatalf("page 1: dec=%v err=%v", dec, err)
		}
		dec, err = p2.Step(PageStep{Page: 2, Total: 2, RawRows: 1, Added: 1, FinalPage: true})
		if err != nil || dec != PageDone || p2.Tolerated() != 0 {
			t.Fatalf("page 2: dec=%v err=%v tol=%d", dec, err, p2.Tolerated())
		}
	})

	t.Run("count increase raises target floor and finishes cleanly", func(t *testing.T) {
		p := ApproxPager{Limit: 100, HasFinalPage: true}
		if dec, err := p.Step(PageStep{Page: 1, Total: 2, RawRows: 1, Added: 1, FinalPage: false}); err != nil || dec != PageContinue {
			t.Fatalf("page 1: dec=%v err=%v", dec, err)
		}
		if dec, err := p.Step(PageStep{Page: 2, Total: 3, RawRows: 1, Added: 1, FinalPage: false}); err != nil || dec != PageContinue || p.Target() != 3 {
			t.Fatalf("page 2: dec=%v err=%v target=%d", dec, err, p.Target())
		}
		if dec, err := p.Step(PageStep{Page: 3, Total: 3, RawRows: 1, Added: 1, FinalPage: true}); err != nil || dec != PageDone || p.Tolerated() != 0 {
			t.Fatalf("page 3: dec=%v err=%v tol=%d", dec, err, p.Tolerated())
		}
	})

	t.Run("count decrease within shortfall finishes and records tolerated", func(t *testing.T) {
		p := ApproxPager{Limit: 100, HasFinalPage: true}
		if dec, err := p.Step(PageStep{Page: 1, Total: 3, RawRows: 1, Added: 1, FinalPage: false}); err != nil || dec != PageContinue {
			t.Fatalf("page 1: dec=%v err=%v", dec, err)
		}
		dec, err := p.Step(PageStep{Page: 2, Total: 2, RawRows: 1, Added: 1, FinalPage: true})
		if err != nil || dec != PageDone || p.Target() != 3 || p.Tolerated() != 1 {
			t.Fatalf("page 2: dec=%v err=%v target=%d tol=%d", dec, err, p.Target(), p.Tolerated())
		}
	})

	t.Run("empty and zero-growth final pages within shortfall succeed", func(t *testing.T) {
		for _, tc := range []struct {
			name    string
			rawRows int
		}{
			{"empty final page", 0},
			{"zero-growth final page", 1},
		} {
			t.Run(tc.name, func(t *testing.T) {
				p := ApproxPager{Limit: 100, HasFinalPage: true}
				if dec, err := p.Step(PageStep{Page: 1, Total: 3, RawRows: 2, Added: 2, FinalPage: false}); err != nil || dec != PageContinue {
					t.Fatalf("page 1: dec=%v err=%v", dec, err)
				}
				dec, err := p.Step(PageStep{Page: 2, Total: 2, RawRows: tc.rawRows, Added: 0, FinalPage: true})
				if err != nil || dec != PageDone || p.Tolerated() != 1 {
					t.Fatalf("page 2: dec=%v err=%v tol=%d", dec, err, p.Tolerated())
				}
			})
		}
	})

	t.Run("shortfall beyond bound fails with ErrPageIncomplete", func(t *testing.T) {
		p := ApproxPager{Limit: 100, HasFinalPage: true}
		_, _ = p.Step(PageStep{Page: 1, Total: 10, RawRows: 2, Added: 2, FinalPage: false})
		if _, err := p.Step(PageStep{Page: 2, Total: 4, RawRows: 2, Added: 2, FinalPage: true}); !errors.Is(err, ErrPageIncomplete) {
			t.Fatalf("err = %v, want ErrPageIncomplete", err)
		}
	})

	t.Run("single-page short listing fails with ErrPageIncomplete", func(t *testing.T) {
		p := ApproxPager{Limit: 100, HasFinalPage: true}
		if _, err := p.Step(PageStep{Page: 1, Total: 2, RawRows: 1, Added: 1, FinalPage: true}); !errors.Is(err, ErrPageIncomplete) {
			t.Fatalf("err = %v, want ErrPageIncomplete", err)
		}
	})

	t.Run("reporting more pages when already at total fails", func(t *testing.T) {
		p := ApproxPager{Limit: 100, HasFinalPage: true}
		if _, err := p.Step(PageStep{Page: 1, Total: 1, RawRows: 1, Added: 1, FinalPage: false}); !errors.Is(err, ErrPageIncomplete) {
			t.Fatalf("err = %v, want ErrPageIncomplete", err)
		}
	})

	t.Run("mid-walk empty or zero-growth page fails with ErrPageStalled", func(t *testing.T) {
		p := ApproxPager{Limit: 100, HasFinalPage: true}
		_, _ = p.Step(PageStep{Page: 1, Total: 10, RawRows: 2, Added: 2, FinalPage: false})
		if _, err := p.Step(PageStep{Page: 2, Total: 10, RawRows: 0, Added: 0, FinalPage: false}); !errors.Is(err, ErrPageStalled) {
			t.Fatalf("empty mid-walk: err = %v, want ErrPageStalled", err)
		}
		p2 := ApproxPager{Limit: 100, HasFinalPage: true}
		_, _ = p2.Step(PageStep{Page: 1, Total: 10, RawRows: 2, Added: 2, FinalPage: false})
		if _, err := p2.Step(PageStep{Page: 2, Total: 10, RawRows: 2, Added: 0, FinalPage: false}); !errors.Is(err, ErrPageStalled) {
			t.Fatalf("zero-growth mid-walk: err = %v, want ErrPageStalled", err)
		}
	})
}
