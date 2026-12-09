package srcutil

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/bharathvbcr/Vani/internal/posting"
)

// TestDetailStepConcurrentOverlap verifies that DetailStep.Run overlaps Fetch
// calls in flight up to the default concurrency cap (4) and fails if execution
// reverts to sequential.
func TestDetailStepConcurrentOverlap(t *testing.T) {
	const total = 8
	pl := DetailPlan{New: total}
	for i := range total {
		pl.Fetch = append(pl.Fetch, i)
	}

	var inFlight, maxInFlight atomic.Int32
	allEntered := make(chan struct{})
	var closeOnce sync.Once

	res, err := DetailStep{
		Rows: total, Plan: pl, CanDefer: true,
		Fetch: func(ctx context.Context, i int) (*posting.Posting, error) {
			cur := inFlight.Add(1)
			defer inFlight.Add(-1)
			for {
				prev := maxInFlight.Load()
				if cur <= prev || maxInFlight.CompareAndSwap(prev, cur) {
					break
				}
			}
			if cur >= defaultDetailConcurrency {
				closeOnce.Do(func() { close(allEntered) })
			}
			select {
			case <-allEntered:
			case <-time.After(2 * time.Second):
				return nil, errors.New("Fetch calls did not overlap concurrently")
			case <-ctx.Done():
				return nil, ctx.Err()
			}
			return &posting.Posting{Key: posting.Key(fmt.Sprintf("k-%d", i))}, nil
		},
		Reuse: func(i int) posting.Posting { return posting.Posting{} },
	}.Run(context.Background())
	if err != nil {
		t.Fatalf("Run failed: %v", err)
	}
	if got := maxInFlight.Load(); got < 2 || got > defaultDetailConcurrency {
		t.Fatalf("maxInFlight = %d, want 2..%d", got, defaultDetailConcurrency)
	}
	if res.Fetched != total {
		t.Fatalf("Fetched = %d, want %d", res.Fetched, total)
	}
	for i := range total {
		want := posting.Key(fmt.Sprintf("k-%d", i))
		if res.Slots[i] == nil || res.Slots[i].Key != want {
			t.Fatalf("slot %d = %v, want %s", i, res.Slots[i], want)
		}
	}
}

// TestDetailStepOrderedCommitOutOfOrder verifies that when Fetch calls finish
// out of order, Accepted, LeftOut, Reuse, DetailMisses, and Slots are committed
// in exact Plan.Fetch order on the coordinator goroutine.
func TestDetailStepOrderedCommitOutOfOrder(t *testing.T) {
	// 21 rows: 0..9 new (row 1 misses transiently), 10..19 refresh (row 11 misses
	// transiently and falls back to Reuse), 20 reused up front.
	// MaxMissed(20, 1) = 2 allows both misses to be absorbed.
	const fetchCount = 20
	pl := DetailPlan{
		New:   10,
		Reuse: []int{20},
	}
	for i := range fetchCount {
		pl.Fetch = append(pl.Fetch, i)
	}
	// Release higher indices before lower indices within windows.
	release := make([]chan struct{}, fetchCount)
	for i := range release {
		release[i] = make(chan struct{})
	}
	go func() {
		// Window 0..3: release 3, 2, 1 before 0.
		close(release[3])
		close(release[2])
		close(release[1])
		time.Sleep(15 * time.Millisecond)
		close(release[0])
		// Remaining rows: release in reverse order so higher indices finish first.
		for i := fetchCount - 1; i >= 4; i-- {
			close(release[i])
		}
	}()

	var events []string
	res, err := DetailStep{
		Rows: 21, Plan: pl, CanDefer: true, Concurrency: 4,
		Fetch: func(ctx context.Context, i int) (*posting.Posting, error) {
			select {
			case <-release[i]:
			case <-ctx.Done():
				return nil, ctx.Err()
			}
			if i == 1 || i == 11 {
				return nil, stepTimeout()
			}
			return &posting.Posting{Key: posting.Key(fmt.Sprintf("fetched-%d", i))}, nil
		},
		Reuse: func(i int) posting.Posting {
			events = append(events, fmt.Sprintf("reuse:%d", i))
			return posting.Posting{Key: posting.Key(fmt.Sprintf("stored-%d", i))}
		},
		LeftOut: func(i int, _ error) error {
			events = append(events, fmt.Sprintf("leftout:%d", i))
			return nil
		},
		Accepted: func(n, i int, _ posting.Posting) error {
			events = append(events, fmt.Sprintf("accept:%d:%d", n, i))
			return nil
		},
	}.Run(context.Background())
	if err != nil {
		t.Fatalf("Run failed: %v", err)
	}
	wantEvents := []string{"reuse:20"}
	for i := range fetchCount {
		switch i {
		case 1:
			wantEvents = append(wantEvents, "leftout:1")
		case 11:
			wantEvents = append(wantEvents, "reuse:11")
		default:
			wantEvents = append(wantEvents, fmt.Sprintf("accept:%d:%d", i, i))
		}
	}
	if !slices.Equal(events, wantEvents) {
		t.Fatalf("commit order = %v, want %v", events, wantEvents)
	}
	if res.Slots[1] != nil || res.Slots[11] == nil || res.Slots[11].Key != "stored-11" || res.Slots[20] == nil || res.Slots[20].Key != "stored-20" {
		t.Fatalf("unexpected slots: %s", keysOf(res.Slots))
	}
	if res.Reused != 1 || res.Fetched != 9 || res.Refreshed != 9 || res.Unanswered != 2 || res.LeftOut != 1 {
		t.Fatalf("unexpected counts: %+v", res)
	}
}

// TestDetailStepConcurrentRateLimitCancelsInFlightAndLeavesRestInOrder verifies
// that committing ErrRateLimited cancels in-flight workers immediately and runs
// leaveRest in exact Plan.Fetch order.
func TestDetailStepConcurrentRateLimitCancelsInFlightAndLeavesRestInOrder(t *testing.T) {
	// Rows 0..3 new, 4..5 refresh, 6..7 reused. Row 1 returns ErrRateLimited
	// before row 0 finishes; rows 2 and 3 block until cancelled.
	pl := DetailPlan{
		New:   4,
		Fetch: []int{0, 1, 2, 3, 4, 5},
		Reuse: []int{6, 7},
	}
	release0 := make(chan struct{})
	var cancelled2, cancelled3 atomic.Bool
	var dispatched4OrMore atomic.Bool
	var started2, started3 sync.WaitGroup
	started2.Add(1)
	started3.Add(1)

	go func() {
		started2.Wait()
		started3.Wait()
		close(release0)
	}()

	var leftOutOrder []int
	var reuseOrder []int
	res, err := DetailStep{
		Rows: 8, Plan: pl, CanDefer: true, Concurrency: 4,
		Fetch: func(ctx context.Context, i int) (*posting.Posting, error) {
			switch i {
			case 0:
				<-release0
				return &posting.Posting{Key: "fetched-0"}, nil
			case 1:
				return nil, stepLimited()
			case 2:
				started2.Done()
				<-ctx.Done()
				cancelled2.Store(true)
				return nil, ctx.Err()
			case 3:
				started3.Done()
				<-ctx.Done()
				cancelled3.Store(true)
				return nil, ctx.Err()
			default:
				dispatched4OrMore.Store(true)
				return &posting.Posting{Key: posting.Key(fmt.Sprintf("fetched-%d", i))}, nil
			}
		},
		Reuse: func(i int) posting.Posting {
			reuseOrder = append(reuseOrder, i)
			return posting.Posting{Key: posting.Key(fmt.Sprintf("stored-%d", i))}
		},
		LeftOut: func(i int, _ error) error {
			leftOutOrder = append(leftOutOrder, i)
			return nil
		},
	}.Run(context.Background())
	if err != nil {
		t.Fatalf("Run failed: %v", err)
	}
	if !cancelled2.Load() || !cancelled3.Load() {
		t.Fatalf("in-flight workers were not cancelled: row2=%v row3=%v", cancelled2.Load(), cancelled3.Load())
	}
	if dispatched4OrMore.Load() {
		t.Fatal("dispatched rows past the bounded window")
	}
	if !slices.Equal(leftOutOrder, []int{1, 2, 3}) {
		t.Fatalf("LeftOut order = %v, want [1 2 3]", leftOutOrder)
	}
	if !slices.Equal(reuseOrder, []int{6, 7, 4, 5}) {
		t.Fatalf("Reuse order = %v, want [6 7 4 5]", reuseOrder)
	}
	if got := keysOf(res.Slots); got != "fetched-0 - - - stored-4 stored-5 stored-6 stored-7" {
		t.Fatalf("slots = %s", got)
	}
	if res.Fetched != 1 || res.Unanswered != 5 || res.LeftOut != 3 || res.Reused != 2 {
		t.Fatalf("result = %+v", res)
	}
}

// TestDetailStepBoundedWindow verifies that at most Concurrency items are
// dispatched ahead of the next uncommitted index.
func TestDetailStepBoundedWindow(t *testing.T) {
	const total = 10
	pl := DetailPlan{New: total}
	for i := range total {
		pl.Fetch = append(pl.Fetch, i)
	}
	release0 := make(chan struct{})
	var sawPastWindow atomic.Bool
	var done123 sync.WaitGroup
	done123.Add(3)

	go func() {
		done123.Wait()
		time.Sleep(25 * time.Millisecond)
		close(release0)
	}()

	_, err := DetailStep{
		Rows: total, Plan: pl, CanDefer: true, Concurrency: 4,
		Fetch: func(ctx context.Context, i int) (*posting.Posting, error) {
			if i == 0 {
				<-release0
			} else if i <= 3 {
				done123.Done()
			} else {
				select {
				case <-release0:
				default:
					sawPastWindow.Store(true)
				}
			}
			return &posting.Posting{Key: posting.Key(fmt.Sprintf("k-%d", i))}, nil
		},
		Reuse: func(int) posting.Posting { return posting.Posting{} },
	}.Run(context.Background())
	if err != nil {
		t.Fatalf("Run failed: %v", err)
	}
	if sawPastWindow.Load() {
		t.Fatal("dispatched item >= 4 while item 0 was still uncommitted")
	}
}

// BenchmarkDetailStepConcurrency compares Concurrency: 1 against Concurrency: 4
// on a mock slow HTTP server (16 detail pages, 200ms server delay, 10ms pacing).
func BenchmarkDetailStepConcurrency(b *testing.B) {
	const (
		pages       = 16
		serverDelay = 200 * time.Millisecond
		paceEvery   = 10 * time.Millisecond
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(serverDelay)
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("ok"))
	}))
	defer srv.Close()

	pl := DetailPlan{New: pages}
	for i := range pages {
		pl.Fetch = append(pl.Fetch, i)
	}
	client := srv.Client()

	run := func(concurrency int) error {
		pacer := &Pacer{Every: paceEvery, Budget: time.Minute}
		_, err := DetailStep{
			Rows: pages, Plan: pl, CanDefer: true, Concurrency: concurrency,
			Fetch: func(ctx context.Context, i int) (*posting.Posting, error) {
				if err := pacer.Wait(ctx); err != nil {
					return nil, err
				}
				req, err := http.NewRequestWithContext(ctx, http.MethodGet, fmt.Sprintf("%s/%d", srv.URL, i), nil)
				if err != nil {
					return nil, err
				}
				resp, err := client.Do(req)
				if err != nil {
					return nil, err
				}
				_ = resp.Body.Close()
				return &posting.Posting{Key: posting.Key(fmt.Sprintf("k-%d", i))}, nil
			},
			Reuse: func(int) posting.Posting { return posting.Posting{} },
		}.Run(context.Background())
		return err
	}

	for _, conc := range []int{1, 4} {
		b.Run(fmt.Sprintf("concurrency=%d", conc), func(b *testing.B) {
			for b.Loop() {
				if err := run(conc); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}
