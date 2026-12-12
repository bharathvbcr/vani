package srcutil

import (
	"errors"
	"testing"
)

var errTestShape = errors.New("test: unexpected shape")

func TestShortfallPolicies(t *testing.T) {
	t.Run("ExactShortfall", func(t *testing.T) {
		for _, tc := range []struct{ target, want int }{
			{0, 1},
			{1, 1},
			{99, 1},
			{100, 1},
			{199, 1},
			{200, 2},
			{500, 5},
			{1000, 10},
		} {
			if got := ExactShortfall(tc.target); got != tc.want {
				t.Errorf("ExactShortfall(%d) = %d, want %d", tc.target, got, tc.want)
			}
		}
	})

	t.Run("ApproxShortfall", func(t *testing.T) {
		for _, tc := range []struct{ target, want int }{
			{0, 1},
			{1, 1},
			{20, 1},
			{40, 2},
			{100, 5},
			{205, 10},
			{1000, 50},
			{5000, 50}, // capped
		} {
			if got := ApproxShortfall(tc.target); got != tc.want {
				t.Errorf("ApproxShortfall(%d) = %d, want %d", tc.target, got, tc.want)
			}
		}
	})
}

func TestPagerExactWalkAndMonotonicFloor(t *testing.T) {
	t.Run("shrinking later totals do not lower target floor", func(t *testing.T) {
		p := NewPager(PagerConfig{Limit: 100, MaxPages: 10, ErrShape: errTestShape})
		// Page 1: total=25, 10 rows.
		if err := p.CheckTotal(25); err != nil {
			t.Fatal(err)
		}
		if err := p.RecordPage(10, 10); err != nil {
			t.Fatal(err)
		}
		if !p.More() || p.Target() != 25 || p.Cursor() != 10 || p.Distinct() != 10 {
			t.Fatalf("after page 1: more=%v target=%d cursor=%d distinct=%d", p.More(), p.Target(), p.Cursor(), p.Distinct())
		}
		// Page 2: total shrinks to 10, 10 new rows. Must keep walking to floor 25.
		if err := p.CheckTotal(10); err != nil {
			t.Fatal(err)
		}
		if err := p.RecordPage(10, 10); err != nil {
			t.Fatal(err)
		}
		if !p.More() || p.Target() != 25 || p.Cursor() != 20 || p.Distinct() != 20 {
			t.Fatalf("after page 2: more=%v target=%d cursor=%d distinct=%d", p.More(), p.Target(), p.Cursor(), p.Distinct())
		}
		// Page 3: total shrinks to 0, 5 new rows -> reaches target 25 cleanly.
		if err := p.CheckTotal(0); err != nil {
			t.Fatal(err)
		}
		if err := p.RecordPage(5, 5); err != nil {
			t.Fatal(err)
		}
		if p.More() || p.Short() != 0 {
			t.Fatalf("after page 3: more=%v short=%d", p.More(), p.Short())
		}
		if err := p.Finish(); err != nil {
			t.Fatal(err)
		}
	})

	t.Run("mid-walk total increase extends walk", func(t *testing.T) {
		p := NewPager(PagerConfig{Limit: 100, MaxPages: 10, ErrShape: errTestShape})
		if err := p.CheckTotal(20); err != nil {
			t.Fatal(err)
		}
		if err := p.RecordPage(10, 10); err != nil {
			t.Fatal(err)
		}
		if err := p.CheckTotal(25); err != nil {
			t.Fatal(err)
		}
		if err := p.RecordPage(10, 10); err != nil {
			t.Fatal(err)
		}
		if !p.More() || p.Target() != 25 {
			t.Fatalf("expected walk to continue to 25: more=%v target=%d", p.More(), p.Target())
		}
		if err := p.CheckTotal(25); err != nil {
			t.Fatal(err)
		}
		if err := p.RecordPage(5, 5); err != nil {
			t.Fatal(err)
		}
		if p.More() || p.Short() != 0 || p.Finish() != nil {
			t.Fatalf("expected clean finish: more=%v short=%d", p.More(), p.Short())
		}
	})
}

func TestPagerCursorSeparatedFromDistinctProgress(t *testing.T) {
	p := NewPager(PagerConfig{Limit: 100, MaxPages: 10, ErrShape: errTestShape})
	// Page 1: 10 distinct of 20.
	if err := p.CheckTotal(20); err != nil {
		t.Fatal(err)
	}
	if err := p.RecordPage(10, 10); err != nil {
		t.Fatal(err)
	}
	// Page 2: 10 raw rows, 1 duplicate + 9 new -> cursor=20, distinct=19 < 20.
	// Must NOT terminate early just because cursor >= target.
	if err := p.CheckTotal(20); err != nil {
		t.Fatal(err)
	}
	if err := p.RecordPage(10, 9); err != nil {
		t.Fatal(err)
	}
	if !p.More() || p.Cursor() != 20 || p.Distinct() != 19 {
		t.Fatalf("after shifted page: more=%v cursor=%d distinct=%d; want more=true cursor=20 distinct=19",
			p.More(), p.Cursor(), p.Distinct())
	}
	// Page 3: 1 new row -> reaches distinct=20, Short=0.
	if err := p.CheckTotal(20); err != nil {
		t.Fatal(err)
	}
	if err := p.RecordPage(1, 1); err != nil {
		t.Fatal(err)
	}
	if p.More() || p.Cursor() != 21 || p.Distinct() != 20 || p.Short() != 0 {
		t.Fatalf("after page 3: more=%v cursor=%d distinct=%d short=%d", p.More(), p.Cursor(), p.Distinct(), p.Short())
	}
}

func TestPagerShortfallPoliciesAndEmptyTail(t *testing.T) {
	t.Run("exact policy accepts 2 of 205 and rejects 3 of 205", func(t *testing.T) {
		run := func(served int) (int, error) {
			p := NewPager(PagerConfig{Limit: 500, MaxPages: 30, ErrShape: errTestShape, Shortfall: ExactShortfall})
			if err := p.CheckTotal(205); err != nil {
				return 0, err
			}
			if err := p.RecordPage(served, served); err != nil {
				return 0, err
			}
			if err := p.CheckTotal(205); err != nil {
				return 0, err
			}
			if err := p.RecordPage(0, 0); err != nil {
				return 0, err
			}
			return p.Short(), p.Finish()
		}
		short, err := run(203)
		if err != nil || short != 2 {
			t.Fatalf("203/205 exact: short=%d err=%v, want 2, nil", short, err)
		}
		if _, err := run(202); !errors.Is(err, errTestShape) {
			t.Fatalf("202/205 exact: err=%v, want errTestShape", err)
		}
	})

	t.Run("approx policy accepts 10 of 205 and rejects 11 of 205", func(t *testing.T) {
		run := func(served int) (int, error) {
			p := NewPager(PagerConfig{Limit: 500, MaxPages: 30, ErrShape: errTestShape, Shortfall: ApproxShortfall})
			if err := p.CheckTotal(205); err != nil {
				return 0, err
			}
			if err := p.RecordPage(served, served); err != nil {
				return 0, err
			}
			if err := p.CheckTotal(205); err != nil {
				return 0, err
			}
			if err := p.RecordPage(0, 0); err != nil {
				return 0, err
			}
			return p.Short(), p.Finish()
		}
		short, err := run(195)
		if err != nil || short != 10 {
			t.Fatalf("195/205 approx: short=%d err=%v, want 10, nil", short, err)
		}
		if _, err := run(194); !errors.Is(err, errTestShape) {
			t.Fatalf("194/205 approx: err=%v, want errTestShape", err)
		}
	})
}

func TestPagerFailClosedCases(t *testing.T) {
	t.Run("empty listing with zero total succeeds", func(t *testing.T) {
		p := NewPager(PagerConfig{Limit: 100, MaxPages: 5, ErrShape: errTestShape})
		if err := p.CheckTotal(0); err != nil {
			t.Fatal(err)
		}
		if err := p.RecordPage(0, 0); err != nil {
			t.Fatal(err)
		}
		if p.More() || p.Short() != 0 || p.Finish() != nil {
			t.Fatalf("more=%v short=%d", p.More(), p.Short())
		}
	})

	t.Run("empty first page with positive total fails closed", func(t *testing.T) {
		p := NewPager(PagerConfig{Limit: 100, MaxPages: 5, ErrShape: errTestShape})
		if err := p.CheckTotal(1); err != nil {
			t.Fatal(err)
		}
		if err := p.RecordPage(0, 0); !errors.Is(err, errTestShape) {
			t.Fatalf("err=%v, want errTestShape", err)
		}
	})

	t.Run("first page total below distinct rows wraps ErrTotalBelowRows", func(t *testing.T) {
		p := NewPager(PagerConfig{Limit: 100, MaxPages: 5, ErrShape: errTestShape})
		if err := p.CheckTotal(2); err != nil {
			t.Fatal(err)
		}
		err := p.RecordPage(3, 3)
		if !errors.Is(err, errTestShape) || !errors.Is(err, ErrTotalBelowRows) {
			t.Fatalf("err=%v, want errTestShape wrapping ErrTotalBelowRows", err)
		}
	})

	t.Run("negative total fails closed", func(t *testing.T) {
		p := NewPager(PagerConfig{Limit: 100, MaxPages: 5, ErrShape: errTestShape})
		err := p.CheckTotal(-1)
		if !errors.Is(err, errTestShape) || !errors.Is(err, ErrTotalBelowRows) {
			t.Fatalf("err=%v, want errTestShape wrapping ErrTotalBelowRows", err)
		}
	})

	t.Run("reported total over limit returns ErrTooManyPostings", func(t *testing.T) {
		p := NewPager(PagerConfig{Limit: 50, MaxPages: 5, ErrShape: errTestShape, LimitHint: "narrow it"})
		err := p.CheckTotal(51)
		if !errors.Is(err, ErrTooManyPostings) {
			t.Fatalf("err=%v, want ErrTooManyPostings", err)
		}
	})

	t.Run("distinct rows over limit returns ErrTooManyPostings", func(t *testing.T) {
		p := NewPager(PagerConfig{Limit: 15, MaxPages: 5, ErrShape: errTestShape})
		if err := p.CheckTotal(15); err != nil {
			t.Fatal(err)
		}
		if err := p.RecordPage(10, 10); err != nil {
			t.Fatal(err)
		}
		if err := p.CheckTotal(15); err != nil {
			t.Fatal(err)
		}
		if err := p.RecordPage(10, 6); !errors.Is(err, ErrTooManyPostings) {
			t.Fatalf("err=%v, want ErrTooManyPostings", err)
		}
	})

	t.Run("non-empty stall page before target fails closed", func(t *testing.T) {
		p := NewPager(PagerConfig{Limit: 100, MaxPages: 5, ErrShape: errTestShape, Shortfall: ApproxShortfall})
		if err := p.CheckTotal(20); err != nil {
			t.Fatal(err)
		}
		if err := p.RecordPage(19, 19); err != nil {
			t.Fatal(err)
		}
		if err := p.CheckTotal(20); err != nil {
			t.Fatal(err)
		}
		// Non-empty page adds 0 new distinct rows even though gap is 1 (within shortfall).
		if err := p.RecordPage(5, 0); !errors.Is(err, errTestShape) {
			t.Fatalf("err=%v, want errTestShape", err)
		}
	})

	t.Run("exceeding MaxPages fails closed on Finish", func(t *testing.T) {
		p := NewPager(PagerConfig{Limit: 100, MaxPages: 2, ErrShape: errTestShape})
		for p.More() {
			if err := p.CheckTotal(50); err != nil {
				t.Fatal(err)
			}
			if err := p.RecordPage(10, 10); err != nil {
				t.Fatal(err)
			}
		}
		if err := p.Finish(); !errors.Is(err, errTestShape) {
			t.Fatalf("Finish err=%v, want errTestShape", err)
		}
	})
}
