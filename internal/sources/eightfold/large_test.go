package eightfold

import (
	"context"
	"errors"
	"net/url"
	"testing"
	"time"

	"github.com/bharathvbcr/Vani/internal/posting"
	"github.com/bharathvbcr/Vani/internal/sources"
	"github.com/bharathvbcr/Vani/internal/sources/srctest"
	"github.com/bharathvbcr/Vani/internal/sources/srcutil"
)

// sized is a pcsx site whose search serves the ids it has but reports count as
// its total, with the bounded detail step on (stored are the postings an
// earlier run stored; stats collects each report).
func sized(t *testing.T, ids []string, count int, stored []posting.Posting) (*source, *site, *[]Stats) {
	t.Helper()
	f := fixtureSite(t)
	f.positions = map[string][]string{"t": ids}
	f.count = map[string]int{"t": count}
	var stats []Stats
	s := &source{d: srctest.NewFunc(f.handle), now: func() time.Time { return fixedNow }, wait: noWait,
		opt: &Options{Stored: func(sources.Board) []posting.Posting { return stored },
			Report: func(_ sources.Board, st Stats) { stats = append(stats, st) }}}
	return s, f, &stats
}

func ids(n int) []string {
	out := make([]string, n)
	for i := range out {
		out[i] = id(i)
	}
	return out
}

// A board over the old 200-posting cap is listed, page by page to its count,
// and its new positions are fetched only up to MaxDetails a run: the rest are
// deferred (not returned, so nothing stored is lost) and fetched on later runs.
func TestLargeBoardIsListedAndNewDetailsAreBounded(t *testing.T) {
	n := 200 + MaxDetails
	if n > MaxPostings {
		t.Fatalf("fixture: %d positions is over MaxPostings %d", n, MaxPostings)
	}
	s, _, stats := sized(t, ids(n), n, nil)
	asked := detailCounter(s)
	got, err := s.List(context.Background(), board("t"))
	if err != nil {
		t.Fatalf("a board over the old cap failed: %v", err)
	}
	st := (*stats)[0]
	if st.Listed != n || st.Fetched != MaxDetails || st.Deferred != n-MaxDetails || len(*asked) != MaxDetails || len(got) != MaxDetails {
		t.Fatalf("stats %+v, %d details asked, %d postings returned; want %d listed, %d fetched, %d deferred", st, len(*asked), len(got), n, MaxDetails, n-MaxDetails)
	}
	if !accounted(st) {
		t.Errorf("every listed position must be counted once: %+v", st)
	}
}

// Stored positions are always returned, whatever is deferred: a deferred new
// position is not stored, so its absence ages nothing, but a stored one left
// out would die.
func TestDeferralNeverDropsStoredPositions(t *testing.T) {
	const stored = 120
	n := stored + MaxDetails + 30
	var have []posting.Posting
	for i := range stored {
		have = append(have, storedPosting(t, "microsoft.com", id(i)))
	}
	s, _, stats := sized(t, ids(n), n, have)
	got, err := s.List(context.Background(), board("t"))
	if err != nil {
		t.Fatal(err)
	}
	st := (*stats)[0]
	if st.Deferred != 30 || st.Fetched != MaxDetails {
		t.Fatalf("stats %+v, want %d fetched and 30 deferred", st, MaxDetails)
	}
	returned := map[string]bool{}
	for _, p := range got {
		returned[string(p.Key)] = true
	}
	for i := range stored {
		if k := "ef:microsoft.com:" + id(i); !returned[k] {
			t.Fatalf("stored position %s was left out of the listing", k)
		}
	}
	if !accounted(st) {
		t.Errorf("unaccounted: %+v", st)
	}
}

// Without the stored postings a deferred position cannot be told from a stored
// one left out, so a board that would need deferral fails rather than lists
// partially. Exactly MaxDetails positions fit.
func TestNoDeferralWithoutStoredPostings(t *testing.T) {
	for _, tc := range []struct {
		n       int
		wantErr bool
	}{{MaxDetails, false}, {MaxDetails + 1, true}} {
		s := goneSite(t, tc.n, nil) // no Options: Stored is nil
		_, err := s.List(context.Background(), board("t"))
		if got := errors.Is(err, srcutil.ErrTooManyPostings); got != tc.wantErr || (err != nil) != tc.wantErr {
			t.Errorf("%d positions without Stored: %v", tc.n, err)
		}
	}
}

// The count is still bounded: over MaxPostings fails the board before any
// detail, as it did over 200.
func TestBoardOverMaxPostingsStillFails(t *testing.T) {
	s, _, _ := sized(t, ids(20), MaxPostings+1, nil)
	asked := detailCounter(s)
	if _, err := s.List(context.Background(), board("t")); !errors.Is(err, srcutil.ErrTooManyPostings) {
		t.Fatalf("over the cap: %v", err)
	}
	if len(*asked) != 0 {
		t.Errorf("%d details asked for a board over the cap", len(*asked))
	}
}

// A listing that cannot reach its count fails closed whatever the cause: the
// server stops serving rows partway, serves the same rows again on a later
// page, or the run ends in the middle of the paging. No partial listing is
// returned, so nothing ages.
func TestLargeListingFailsClosed(t *testing.T) {
	t.Run("the server runs out of rows short of its count", func(t *testing.T) {
		s, _, _ := sized(t, ids(135), 260, nil) // 13 full pages, a page of 5, then none
		ps, err := s.List(context.Background(), board("t"))
		if !errors.Is(err, ErrShape) || ps != nil {
			t.Fatalf("got %d postings, err %v; want ErrShape and no postings", len(ps), err)
		}
	})
	t.Run("the same rows again on a later page", func(t *testing.T) {
		// 25 ids with 5 repeated: 20 distinct against a count of 25.
		dup := append(ids(20), id(3), id(4), id(5), id(6), id(7))
		s, _, _ := sized(t, dup, 25, nil)
		if ps, err := s.List(context.Background(), board("t")); !errors.Is(err, ErrShape) || ps != nil {
			t.Fatalf("got %d postings, err %v; want ErrShape", len(ps), err)
		}
	})
	t.Run("the run ends in the middle of the paging", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		s, f, _ := sized(t, ids(130), 130, nil)
		searches := 0
		s.d = srctest.NewFunc(func(r srctest.Request) (srctest.Reply, bool) {
			if u, err := url.Parse(r.URL); err == nil && u.Path == "/api/pcsx/search" {
				if searches++; searches == 4 {
					cancel()
				}
			}
			return f.handle(r)
		})
		ps, err := s.List(ctx, board("t"))
		if !errors.Is(err, context.Canceled) || ps != nil {
			t.Fatalf("got %d postings, err %v; want the cancellation", len(ps), err)
		}
	})
	t.Run("a total that is missing", func(t *testing.T) {
		s, f, _ := sized(t, ids(12), 12, nil)
		s.d = srctest.NewFunc(func(r srctest.Request) (srctest.Reply, bool) {
			rep, ok := f.handle(r)
			if u, err := url.Parse(r.URL); err == nil && u.Path == "/api/pcsx/search" {
				rep.Body = []byte(`{"status":200,"error":{"message":"","body":""},"data":{"positions":[]}}`)
			}
			return rep, ok
		})
		if ps, err := s.List(context.Background(), board("t")); !errors.Is(err, ErrShape) || ps != nil {
			t.Fatalf("got %d postings, err %v; want ErrShape", len(ps), err)
		}
	})
	t.Run("an empty board lists nothing and is not an error", func(t *testing.T) {
		s, _, stats := sized(t, nil, 0, nil)
		ps, err := s.List(context.Background(), board("t"))
		if err != nil || len(ps) != 0 || (*stats)[0].Listed != 0 {
			t.Fatalf("got %d postings, err %v", len(ps), err)
		}
	})
	t.Run("empty first page with positive count fails even within shortfall", func(t *testing.T) {
		s, _, _ := sized(t, nil, 1, nil)
		ps, err := s.List(context.Background(), board("t"))
		if !errors.Is(err, ErrShape) || ps != nil {
			t.Fatalf("got %d postings, err %v; want ErrShape and no postings", len(ps), err)
		}
	})
}

// Cross-page duplicate overlap (a row from page 0 repeated on page 1) advances
// the raw start cursor by len(positions) rather than len(ids), finishes the
// walk without getting stuck, and reports the missing row in Stats.Short.
func TestCrossPageDuplicateOverlapAdvancesRawCursor(t *testing.T) {
	all := ids(25)
	// Position 10 is replaced by a repeat of position 9 on page 1 (start=10),
	// so page 1 yields 9 new ids + 1 duplicate out of 10 raw rows.
	rows := append([]string{}, all...)
	rows[10] = all[9]
	s, f, stats := sized(t, rows, 25, nil)
	var starts []string
	s.d = srctest.NewFunc(func(r srctest.Request) (srctest.Reply, bool) {
		if u, err := url.Parse(r.URL); err == nil && u.Path == "/api/pcsx/search" {
			starts = append(starts, u.Query().Get("start"))
		}
		return f.handle(r)
	})
	ps, err := s.List(context.Background(), board("t"))
	if err != nil {
		t.Fatalf("overlap failed: %v", err)
	}
	wantStarts := []string{"0", "10", "20"}
	if len(starts) != len(wantStarts) {
		t.Fatalf("search starts %v, want %v", starts, wantStarts)
	}
	for i := range wantStarts {
		if starts[i] != wantStarts[i] {
			t.Fatalf("search starts %v, want %v", starts, wantStarts)
		}
	}
	st := (*stats)[0]
	if len(ps) != 24 || st.Listed != 24 || st.Short != 1 {
		t.Fatalf("got %d postings, stats %+v; want 24 listed and Short 1", len(ps), st)
	}
	if !accounted(st) {
		t.Errorf("unaccounted: %+v", st)
	}
}

// Mid-walk additions grow the live count: paging continues to the updated
// total, and growth past MaxPostings fails with ErrTooManyPostings.
func TestMidWalkAdditionsUpdateLiveTotal(t *testing.T) {
	t.Run("growth within MaxPostings is listed", func(t *testing.T) {
		s, f, stats := sized(t, ids(20), 20, nil)
		page := 0
		s.d = srctest.NewFunc(func(r srctest.Request) (srctest.Reply, bool) {
			if u, err := url.Parse(r.URL); err == nil && u.Path == "/api/pcsx/search" {
				if page == 1 {
					// Five postings arrive before page 1 is read.
					f.positions["t"] = ids(25)
					f.count["t"] = 25
				}
				page++
			}
			return f.handle(r)
		})
		ps, err := s.List(context.Background(), board("t"))
		if err != nil {
			t.Fatalf("mid-walk addition failed: %v", err)
		}
		st := (*stats)[0]
		if len(ps) != 25 || st.Listed != 25 || st.Short != 0 {
			t.Fatalf("got %d postings, stats %+v; want 25 listed and Short 0", len(ps), st)
		}
	})
	t.Run("growth past MaxPostings fails with ErrTooManyPostings", func(t *testing.T) {
		s, f, _ := sized(t, ids(MaxPostings), MaxPostings, nil)
		asked := detailCounter(s)
		inner := s.d.(*srctest.Doer).Handler
		page := 0
		s.d = srctest.NewFunc(func(r srctest.Request) (srctest.Reply, bool) {
			if u, err := url.Parse(r.URL); err == nil && u.Path == "/api/pcsx/search" {
				if page == 1 {
					f.count["t"] = MaxPostings + 1
				}
				page++
			}
			return inner(r)
		})
		ps, err := s.List(context.Background(), board("t"))
		if !errors.Is(err, srcutil.ErrTooManyPostings) || ps != nil {
			t.Fatalf("got %d postings, err %v; want ErrTooManyPostings", len(ps), err)
		}
		if len(*asked) != 0 {
			t.Errorf("%d details asked after cap exceeded mid-walk", len(*asked))
		}
	})
}

// A later page reporting a smaller or zero count never lowers the count floor:
// full rows still finish the walk, truncation past shortfall(count) fails
// closed with ErrShape, and a shrink within shortfall(count) reports non-zero
// Stats.Short across both PCSX and v2 paths.
func TestCountFloorOnLaterPageShrink(t *testing.T) {
	t.Run("shrunken count whose rows still arrive in full", func(t *testing.T) {
		s, f, stats := sized(t, ids(25), 25, nil)
		page := 0
		s.d = srctest.NewFunc(func(r srctest.Request) (srctest.Reply, bool) {
			if u, err := url.Parse(r.URL); err == nil && u.Path == "/api/pcsx/search" {
				if page >= 1 {
					f.count["t"] = 10
				}
				page++
			}
			return f.handle(r)
		})
		ps, err := s.List(context.Background(), board("t"))
		if err != nil {
			t.Fatalf("shrunken count with full rows failed: %v", err)
		}
		st := (*stats)[0]
		if len(ps) != 25 || st.Listed != 25 || st.Short != 0 || page != 3 {
			t.Fatalf("got %d postings, %d search pages, stats %+v; want 25 listed, 3 pages, Short 0", len(ps), page, st)
		}
		if !accounted(st) {
			t.Errorf("unaccounted: %+v", st)
		}
	})

	t.Run("shrunken count ending short above shortfall fails with ErrShape", func(t *testing.T) {
		for _, tc := range []struct {
			name       string
			laterCount int
			rowsServed int
		}{
			{name: "lower non-zero count", laterCount: 15, rowsServed: 15},
			{name: "zero count", laterCount: 0, rowsServed: 10},
		} {
			t.Run(tc.name, func(t *testing.T) {
				// Page 0 reports count=30 (shortfall=1); later pages shrink count
				// and stop short well above shortfall(30).
				s, f, _ := sized(t, ids(tc.rowsServed), 30, nil)
				page := 0
				s.d = srctest.NewFunc(func(r srctest.Request) (srctest.Reply, bool) {
					if u, err := url.Parse(r.URL); err == nil && u.Path == "/api/pcsx/search" {
						if page >= 1 {
							f.count["t"] = tc.laterCount
						}
						page++
					}
					return f.handle(r)
				})
				ps, err := s.List(context.Background(), board("t"))
				if !errors.Is(err, ErrShape) || ps != nil {
					t.Fatalf("got %d postings, err %v; want ErrShape and no postings", len(ps), err)
				}
			})
		}
	})

	t.Run("shrink within shortfall reports non-zero Short on PCSX", func(t *testing.T) {
		// Page 0 reports count=25 (shortfall=1); 24 rows exist and later pages
		// report count=24.
		s, f, stats := sized(t, ids(24), 25, nil)
		page := 0
		s.d = srctest.NewFunc(func(r srctest.Request) (srctest.Reply, bool) {
			if u, err := url.Parse(r.URL); err == nil && u.Path == "/api/pcsx/search" {
				if page >= 1 {
					f.count["t"] = 24
				}
				page++
			}
			return f.handle(r)
		})
		ps, err := s.List(context.Background(), board("t"))
		if err != nil {
			t.Fatalf("shrink within shortfall failed on PCSX: %v", err)
		}
		st := (*stats)[0]
		if len(ps) != 24 || st.Listed != 24 || st.Short != 1 {
			t.Fatalf("got %d postings, stats %+v; want 24 listed and Short 1", len(ps), st)
		}
		if !accounted(st) {
			t.Errorf("unaccounted: %+v", st)
		}
	})

	t.Run("shrink within shortfall reports non-zero Short on v2", func(t *testing.T) {
		// Page 0 reports count=25 (shortfall=1); 24 rows exist and later pages
		// report count=24 through /api/apply/v2/jobs.
		f := synthV2(t, 24)
		count := 25
		f.count = &count
		var stats []Stats
		s := f.source()
		s.opt = &Options{
			Report: func(_ sources.Board, st Stats) { stats = append(stats, st) },
		}
		inner := s.d.(*srctest.Doer).Handler
		page := 0
		s.d = srctest.NewFunc(func(r srctest.Request) (srctest.Reply, bool) {
			if u, err := url.Parse(r.URL); err == nil && u.Path == "/api/apply/v2/jobs" {
				if page >= 1 {
					count = 24
				}
				page++
			}
			return inner(r)
		})
		ps, err := s.List(context.Background(), nfBoard("t"))
		if err != nil {
			t.Fatalf("shrink within shortfall failed on v2: %v", err)
		}
		if len(stats) != 1 {
			t.Fatalf("got %d stats reports, want 1", len(stats))
		}
		st := stats[0]
		if len(ps) != 24 || st.Listed != 24 || st.Short != 1 {
			t.Fatalf("got %d postings, stats %+v; want 24 listed and Short 1", len(ps), st)
		}
		if !accounted(st) {
			t.Errorf("unaccounted: %+v", st)
		}
	})
}

// Closures within shortfall(count) keep the listing and report Stats.Short;
// closures above shortfall(count) fail closed with ErrShape.
func TestShortfallAllowance(t *testing.T) {
	t.Run("within shortfall keeps listing and reports Short", func(t *testing.T) {
		// count=200 => shortfall(200)=2; 198 rows served (2 missing).
		s, _, stats := sized(t, ids(198), 200, nil)
		ps, err := s.List(context.Background(), board("t"))
		if err != nil {
			t.Fatalf("within shortfall failed: %v", err)
		}
		st := (*stats)[0]
		if len(ps) != MaxDetails || st.Listed != 198 || st.Short != 2 {
			t.Fatalf("got %d postings, stats %+v; want %d returned, 198 listed, Short 2", len(ps), st, MaxDetails)
		}
		if !accounted(st) {
			t.Errorf("unaccounted: %+v", st)
		}
	})
	t.Run("above shortfall fails closed with ErrShape", func(t *testing.T) {
		// count=200 => shortfall(200)=2; 197 rows served (3 missing).
		s, _, _ := sized(t, ids(197), 200, nil)
		ps, err := s.List(context.Background(), board("t"))
		if !errors.Is(err, ErrShape) || ps != nil {
			t.Fatalf("got %d postings, err %v; want ErrShape and no postings", len(ps), err)
		}
	})
}

// A board whose detail step fails reports Short == 0: a failed board is not
// reconciled, so its unlisted rows age nothing.
func TestShortIsZeroWhenDetailFails(t *testing.T) {
	// count=20, 19 rows served => tolerated shortfall of 1.
	s, f, stats := sized(t, ids(19), 20, nil)
	s.d = srctest.NewFunc(func(r srctest.Request) (srctest.Reply, bool) {
		if u, err := url.Parse(r.URL); err == nil && u.Path == "/api/pcsx/position_details" {
			return srctest.Reply{Status: 500, Body: []byte("boom")}, true
		}
		return f.handle(r)
	})
	ps, err := s.List(context.Background(), board("t"))
	if err == nil || ps != nil {
		t.Fatalf("got %d postings, err %v; want detail failure", len(ps), err)
	}
	if len(*stats) != 1 || (*stats)[0].Short != 0 {
		t.Fatalf("stats %+v; want 1 report with Short == 0 on detail failure", *stats)
	}
}

// Later pages reporting a lower count never shrink the pagination floor:
// a zero count on pg > 0 still reads every served row, truncation past
// shortfall(count) fails closed before any detail request, and a drop within
// shortfall(count) succeeds with positive Stats.Short.
func TestShrinkingCountFloor(t *testing.T) {
	t.Run("count drops to zero on later pages while rows continue", func(t *testing.T) {
		s, f, stats := sized(t, ids(25), 25, nil)
		page := 0
		s.d = srctest.NewFunc(func(r srctest.Request) (srctest.Reply, bool) {
			if u, err := url.Parse(r.URL); err == nil && u.Path == "/api/pcsx/search" {
				if page > 0 {
					f.count["t"] = 0
				}
				page++
			}
			return f.handle(r)
		})
		ps, err := s.List(context.Background(), board("t"))
		if err != nil {
			t.Fatalf("zero count on later page failed: %v", err)
		}
		st := (*stats)[0]
		if len(ps) != 25 || st.Listed != 25 || st.Short != 0 {
			t.Fatalf("got %d postings, stats %+v; want 25 listed and Short 0", len(ps), st)
		}
		if !accounted(st) {
			t.Errorf("unaccounted: %+v", st)
		}
	})
	t.Run("count shrinks with rows truncated past shortfall fails closed", func(t *testing.T) {
		// Initial count=25 => shortfall(25)=1; page 1 shrinks count and rows to 15 (10 missing).
		s, f, _ := sized(t, ids(25), 25, nil)
		asked := detailCounter(s)
		inner := s.d.(*srctest.Doer).Handler
		page := 0
		s.d = srctest.NewFunc(func(r srctest.Request) (srctest.Reply, bool) {
			if u, err := url.Parse(r.URL); err == nil && u.Path == "/api/pcsx/search" {
				if page == 1 {
					f.positions["t"] = ids(15)
					f.count["t"] = 15
				}
				page++
			}
			return inner(r)
		})
		ps, err := s.List(context.Background(), board("t"))
		if !errors.Is(err, ErrShape) || ps != nil {
			t.Fatalf("got %d postings, err %v; want ErrShape and no postings", len(ps), err)
		}
		if len(*asked) != 0 {
			t.Errorf("%d details asked after truncated shrinking count", len(*asked))
		}
	})
	t.Run("count shrinks within shortfall with matching fewer rows reports Short", func(t *testing.T) {
		for _, tc := range []struct {
			name      string
			initial   int
			shrunk    int
			wantShort int
			wantRet   int
		}{
			{name: "shrink by 1", initial: 25, shrunk: 24, wantShort: 1, wantRet: 24},
			{name: "shrink by 2", initial: 200, shrunk: 198, wantShort: 2, wantRet: MaxDetails},
		} {
			t.Run(tc.name, func(t *testing.T) {
				s, f, stats := sized(t, ids(tc.initial), tc.initial, nil)
				page := 0
				s.d = srctest.NewFunc(func(r srctest.Request) (srctest.Reply, bool) {
					if u, err := url.Parse(r.URL); err == nil && u.Path == "/api/pcsx/search" {
						if page == 1 {
							f.positions["t"] = ids(tc.shrunk)
							f.count["t"] = tc.shrunk
						}
						page++
					}
					return f.handle(r)
				})
				ps, err := s.List(context.Background(), board("t"))
				if err != nil {
					t.Fatalf("shrink within shortfall failed: %v", err)
				}
				st := (*stats)[0]
				if len(ps) != tc.wantRet || st.Listed != tc.shrunk || st.Short != tc.wantShort {
					t.Fatalf("got %d postings, stats %+v; want %d returned, %d listed, Short %d",
						len(ps), st, tc.wantRet, tc.shrunk, tc.wantShort)
				}
				if !accounted(st) {
					t.Errorf("unaccounted: %+v", st)
				}
			})
		}
	})
}
