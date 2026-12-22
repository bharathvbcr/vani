package srcutil

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/bharathvbcr/Vani/internal/posting"
	"github.com/bharathvbcr/Vani/internal/sources"
)

func TestDetailStepConcurrentOverlapAndOrder(t *testing.T) {
	const total = 12
	pl := DetailPlan{New: 6}
	for i := range total {
		if i < 8 {
			pl.Fetch = append(pl.Fetch, i)
		} else {
			pl.Reuse = append(pl.Reuse, i)
		}
	}

	var (
		inFlight    atomic.Int32
		maxInFlight atomic.Int32
		reached     = make(chan struct{})
		once        sync.Once
	)
	// Unsynchronized slices/counters mutated only by hooks on the coordinator
	// goroutine; go test -race verifies no concurrent access.
	var (
		acceptedOrder []int
		reuseCount    int
	)

	d := DetailStep{
		Rows: total, Plan: pl, CanDefer: true, Concurrency: 4,
		Fetch: func(ctx context.Context, i int) (*posting.Posting, error) {
			cur := inFlight.Add(1)
			for {
				prev := maxInFlight.Load()
				if cur <= prev || maxInFlight.CompareAndSwap(prev, cur) {
					break
				}
			}
			if cur >= 4 {
				once.Do(func() { close(reached) })
			}
			select {
			case <-reached:
			case <-time.After(2 * time.Second):
			case <-ctx.Done():
				inFlight.Add(-1)
				return nil, ctx.Err()
			}
			// Delay earlier rows slightly longer so workers finish out of order.
			time.Sleep(time.Duration(8-i) * time.Millisecond)
			inFlight.Add(-1)
			return &posting.Posting{Key: posting.Key(fmt.Sprint("fetched-", i))}, nil
		},
		Reuse: func(i int) posting.Posting {
			reuseCount++
			return posting.Posting{Key: posting.Key(fmt.Sprint("stored-", i))}
		},
		Accepted: func(n, i int, _ posting.Posting) error {
			acceptedOrder = append(acceptedOrder, i)
			if n != i {
				return fmt.Errorf("unexpected n=%d i=%d", n, i)
			}
			return nil
		},
	}

	res, err := d.Run(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if maxInFlight.Load() < 4 {
		t.Fatalf("max in-flight = %d, want >= 4 (concurrent fan-out reverted to sequential)", maxInFlight.Load())
	}
	if res.Fetched != 6 || res.Refreshed != 2 || res.Reused != 4 || reuseCount != 4 {
		t.Fatalf("result %+v, reuseCount %d", res, reuseCount)
	}
	if !slices.Equal(acceptedOrder, []int{0, 1, 2, 3, 4, 5, 6, 7}) {
		t.Fatalf("Accepted order = %v, want [0 1 2 3 4 5 6 7]", acceptedOrder)
	}
	wantKeys := "fetched-0 fetched-1 fetched-2 fetched-3 fetched-4 fetched-5 fetched-6 fetched-7 stored-8 stored-9 stored-10 stored-11"
	if got := keysOf(res.Slots); got != wantKeys {
		t.Fatalf("slots = %s, want %s", got, wantKeys)
	}
}

func TestDetailStepConcurrentCancelsWorkersOnRateLimit(t *testing.T) {
	pl := DetailPlan{New: 3, Fetch: []int{0, 1, 2, 3, 4, 5}, Reuse: []int{6, 7, 8, 9}}
	canceled := make(chan struct{}, 4)
	row2Started := make(chan struct{})
	var leftCount int

	d := DetailStep{
		Rows: 10, Plan: pl, CanDefer: true, Concurrency: 4,
		Fetch: func(ctx context.Context, i int) (*posting.Posting, error) {
			switch i {
			case 0:
				return &posting.Posting{Key: "fetched-0"}, nil
			case 1:
				<-row2Started
				return nil, stepLimited()
			default:
				if i == 2 {
					close(row2Started)
				}
				<-ctx.Done()
				canceled <- struct{}{}
				return nil, ctx.Err()
			}
		},
		Reuse: func(i int) posting.Posting {
			return posting.Posting{Key: posting.Key(fmt.Sprint("stored-", i))}
		},
		LeftOut: func(int, error) error {
			leftCount++
			return nil
		},
		FetchErr: func(i int, err error) error { return fmt.Errorf("row %d: %w", i, err) },
	}

	res, err := d.Run(context.Background())
	if err != nil {
		t.Fatalf("rate limit with listing should keep partial result: %v", err)
	}
	select {
	case <-canceled:
	default:
		t.Fatal("in-flight worker context was not canceled on ErrRateLimited")
	}
	if res.Fetched != 1 || res.Refreshed != 0 || res.Reused != 4 || res.Unanswered != 5 || res.LeftOut != 2 || leftCount != 2 {
		t.Fatalf("result %+v, leftCount %d", res, leftCount)
	}
	want := "fetched-0 - - stored-3 stored-4 stored-5 stored-6 stored-7 stored-8 stored-9"
	if got := keysOf(res.Slots); got != want {
		t.Fatalf("slots = %s, want %s", got, want)
	}
}

func TestDetailStepConcurrentCancelsWorkersOnFatalError(t *testing.T) {
	boom := errors.New("HTTP 500")
	pl := DetailPlan{New: 6, Fetch: []int{0, 1, 2, 3, 4, 5}}
	workerStarted := make(chan struct{})
	canceled := make(chan struct{}, 4)

	d := DetailStep{
		Rows: 6, Plan: pl, CanDefer: true, Concurrency: 4,
		Fetch: func(ctx context.Context, i int) (*posting.Posting, error) {
			if i == 0 {
				<-workerStarted
				return nil, boom
			}
			if i == 1 {
				close(workerStarted)
			}
			<-ctx.Done()
			canceled <- struct{}{}
			return nil, ctx.Err()
		},
		FetchErr: func(i int, err error) error { return fmt.Errorf("row %d: %w", i, err) },
	}

	_, err := d.Run(context.Background())
	if !errors.Is(err, boom) {
		t.Fatalf("err = %v, want boom", err)
	}
	select {
	case <-canceled:
	default:
		t.Fatal("in-flight worker context was not canceled on fatal error")
	}
}

func TestDetailStepConcurrentCancelsWorkersOnGoneOverflow(t *testing.T) {
	// 30 fetched: MaxGone(30) == 3, so the 4th gone fails and cancels in-flight workers.
	pl := DetailPlan{New: 30}
	for i := range 30 {
		pl.Fetch = append(pl.Fetch, i)
	}
	blockerStarted := make(chan struct{})
	canceled := make(chan struct{}, 4)

	d := DetailStep{
		Rows: 30, Plan: pl, CanDefer: true, Concurrency: 4,
		Gone: errRowGone,
		GoneErr: func(gone, fetch int) error {
			return fmt.Errorf("%d of %d gone", gone, fetch)
		},
		Fetch: func(ctx context.Context, i int) (*posting.Posting, error) {
			if i < 4 {
				if i == 3 {
					<-blockerStarted
				}
				return nil, errRowGone
			}
			if i == 4 {
				close(blockerStarted)
			}
			<-ctx.Done()
			canceled <- struct{}{}
			return nil, ctx.Err()
		},
	}

	res, err := d.Run(context.Background())
	if err == nil || res.Gone != 4 {
		t.Fatalf("res=%+v err=%v", res, err)
	}
	select {
	case <-canceled:
	default:
		t.Fatal("in-flight worker context was not canceled on Gone overflow")
	}
}

func TestDetailStepConcurrentCancelsWorkersOnMissRefusal(t *testing.T) {
	// 30 fetched: MaxMissed(30) == 3, so the 4th transient miss refuses and cancels in-flight workers.
	pl := DetailPlan{New: 30}
	for i := range 30 {
		pl.Fetch = append(pl.Fetch, i)
	}
	blockerStarted := make(chan struct{})
	canceled := make(chan struct{}, 4)

	d := DetailStep{
		Rows: 30, Plan: pl, CanDefer: true, Concurrency: 4,
		Fetch: func(ctx context.Context, i int) (*posting.Posting, error) {
			if i < 4 {
				if i == 3 {
					<-blockerStarted
				}
				return nil, stepTimeout()
			}
			if i == 4 {
				close(blockerStarted)
			}
			<-ctx.Done()
			canceled <- struct{}{}
			return nil, ctx.Err()
		},
		FetchErr: func(i int, err error) error { return fmt.Errorf("row %d: %w", i, err) },
	}

	res, err := d.Run(context.Background())
	if !errors.Is(err, ErrTooManyMisses) || !errors.Is(err, os.ErrDeadlineExceeded) || res.Unanswered != 3 {
		t.Fatalf("res=%+v err=%v", res, err)
	}
	select {
	case <-canceled:
	default:
		t.Fatal("in-flight worker context was not canceled on DetailMisses refusal")
	}
}

func TestDetailStepConcurrentBoundsDispatchWindowWhenHeadStalls(t *testing.T) {
	const total = 12
	const concurrency = 4
	pl := DetailPlan{New: total}
	for i := range total {
		pl.Fetch = append(pl.Fetch, i)
	}

	var (
		started    atomic.Int32
		earlyDone  atomic.Int32
		threeReady = make(chan struct{})
		release0   = make(chan struct{})
		once       sync.Once
	)

	d := DetailStep{
		Rows: total, Plan: pl, CanDefer: true, Concurrency: concurrency,
		Fetch: func(ctx context.Context, i int) (*posting.Posting, error) {
			started.Add(1)
			if i == 0 {
				<-release0
				return &posting.Posting{Key: "fetched-0"}, nil
			}
			if i < concurrency {
				if earlyDone.Add(1) == concurrency-1 {
					once.Do(func() { close(threeReady) })
				}
			}
			return &posting.Posting{Key: posting.Key(fmt.Sprint("fetched-", i))}, nil
		},
	}

	type runOut struct {
		res DetailResult
		err error
	}
	done := make(chan runOut, 1)
	go func() {
		res, err := d.Run(context.Background())
		done <- runOut{res, err}
	}()

	select {
	case <-threeReady:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for indices 1..3 to finish")
	}
	// Give the feeder a window to over-dispatch if it were unbounded.
	time.Sleep(25 * time.Millisecond)
	if got := started.Load(); got > concurrency {
		close(release0)
		t.Fatalf("started %d fetches while index 0 stalled, want <= %d", got, concurrency)
	}

	close(release0)
	out := <-done
	if out.err != nil {
		t.Fatalf("Run error: %v", out.err)
	}
	if out.res.Fetched != total {
		t.Fatalf("Fetched = %d, want %d", out.res.Fetched, total)
	}
	for i := range total {
		want := posting.Key(fmt.Sprint("fetched-", i))
		if out.res.Slots[i] == nil || out.res.Slots[i].Key != want {
			t.Fatalf("slot[%d] = %v, want %s", i, out.res.Slots[i], want)
		}
	}
}

func TestDetailStepConcurrentCancelsStalledHeadOnOutOfOrderRateLimit(t *testing.T) {
	t.Run("head_stalled", func(t *testing.T) {
		pl := DetailPlan{
			New:   4,
			Fetch: []int{0, 1, 2, 3, 4, 5, 6, 7},
			Reuse: []int{8, 9},
		}
		var (
			started      atomic.Int32
			headStarted  = make(chan struct{})
			headCanceled = make(chan struct{}, 1)
			pastStarted  = make(chan struct{})
			pastCanceled = make(chan struct{})
			startOnce    sync.Once
			pastOnce     sync.Once
			leftCount    int
		)

		d := DetailStep{
			Rows: 10, Plan: pl, CanDefer: true, Concurrency: 4,
			Fetch: func(ctx context.Context, i int) (*posting.Posting, error) {
				started.Add(1)
				switch i {
				case 0:
					// The head is in flight when row 1's rate limit arrives. It
					// answers once a request past the limit was canceled, and its
					// answer is kept: it came before the limit.
					close(headStarted)
					<-pastCanceled
					if ctx.Err() != nil {
						headCanceled <- struct{}{}
						return nil, ctx.Err()
					}
					return &posting.Posting{Key: "fetched-0"}, nil
				case 1:
					// Limited once a request past it is in flight, so the limit
					// has one to cancel.
					<-headStarted
					<-pastStarted
					return nil, stepLimited()
				default:
					startOnce.Do(func() { close(pastStarted) })
					<-ctx.Done()
					pastOnce.Do(func() { close(pastCanceled) })
					return nil, ctx.Err()
				}
			},
			Reuse: func(i int) posting.Posting {
				return posting.Posting{Key: posting.Key(fmt.Sprint("stored-", i))}
			},
			LeftOut: func(int, error) error {
				leftCount++
				return nil
			},
			FetchErr: func(i int, err error) error { return fmt.Errorf("row %d: %w", i, err) },
		}

		res, err := d.Run(context.Background())
		if err != nil {
			t.Fatalf("rate limit with stored rows should keep partial listing: %v", err)
		}
		select {
		case <-headCanceled:
			t.Fatal("in-flight head index 0, before the rate limit, was canceled")
		default:
		}
		if got := started.Load(); got > 4 {
			t.Fatalf("started %d fetches, want <= 4", got)
		}
		if res.Fetched != 1 || res.Refreshed != 0 || res.Reused != 2 || res.Unanswered != 7 || res.LeftOut != 3 || leftCount != 3 {
			t.Fatalf("result %+v, leftCount %d", res, leftCount)
		}
		want := "fetched-0 - - - stored-4 stored-5 stored-6 stored-7 stored-8 stored-9"
		if got := keysOf(res.Slots); got != want {
			t.Fatalf("slots = %s, want %s", got, want)
		}
	})

	t.Run("head_succeeds_next_stalled", func(t *testing.T) {
		pl := DetailPlan{
			New:   4,
			Fetch: []int{0, 1, 2, 3, 4, 5, 6, 7},
			Reuse: []int{8, 9},
		}
		var (
			started       atomic.Int32
			row0Committed = make(chan struct{})
			row1Started   = make(chan struct{})
			row1Canceled  = make(chan struct{}, 1)
			pastStarted   = make(chan struct{})
			pastCanceled  = make(chan struct{})
			startOnce     sync.Once
			pastOnce      sync.Once
			leftCount     int
		)

		d := DetailStep{
			Rows: 10, Plan: pl, CanDefer: true, Concurrency: 4,
			Fetch: func(ctx context.Context, i int) (*posting.Posting, error) {
				started.Add(1)
				switch i {
				case 0:
					return &posting.Posting{Key: "fetched-0"}, nil
				case 1:
					close(row1Started)
					<-pastCanceled
					if ctx.Err() != nil {
						row1Canceled <- struct{}{}
						return nil, ctx.Err()
					}
					return &posting.Posting{Key: "fetched-1"}, nil
				case 2:
					<-row0Committed
					<-row1Started
					<-pastStarted
					return nil, stepLimited()
				default:
					startOnce.Do(func() { close(pastStarted) })
					<-ctx.Done()
					pastOnce.Do(func() { close(pastCanceled) })
					return nil, ctx.Err()
				}
			},
			Accepted: func(_, i int, _ posting.Posting) error {
				if i == 0 {
					close(row0Committed)
				}
				return nil
			},
			Reuse: func(i int) posting.Posting {
				return posting.Posting{Key: posting.Key(fmt.Sprint("stored-", i))}
			},
			LeftOut: func(int, error) error {
				leftCount++
				return nil
			},
			FetchErr: func(i int, err error) error { return fmt.Errorf("row %d: %w", i, err) },
		}

		res, err := d.Run(context.Background())
		if err != nil {
			t.Fatalf("rate limit with partial listing should succeed: %v", err)
		}
		select {
		case <-row1Canceled:
			t.Fatal("in-flight row 1, before the rate limit, was canceled")
		default:
		}
		if got := started.Load(); got > 5 {
			t.Fatalf("started %d fetches, want <= 5 (window of 4 plus one after row 0 committed)", got)
		}
		if res.Fetched != 2 || res.Refreshed != 0 || res.Reused != 2 || res.Unanswered != 6 || res.LeftOut != 2 || leftCount != 2 {
			t.Fatalf("result %+v, leftCount %d", res, leftCount)
		}
		want := "fetched-0 fetched-1 - - stored-4 stored-5 stored-6 stored-7 stored-8 stored-9"
		if got := keysOf(res.Slots); got != want {
			t.Fatalf("slots = %s, want %s", got, want)
		}
	})
}

func TestDetailStepConcurrentCancelsStalledHeadOnOutOfOrderFatalError(t *testing.T) {
	boom := errors.New("HTTP 500")
	pl := DetailPlan{New: 8, Fetch: []int{0, 1, 2, 3, 4, 5, 6, 7}}
	var (
		started      atomic.Int32
		headStarted  = make(chan struct{})
		headCanceled = make(chan struct{}, 1)
		pastStarted  = make(chan struct{})
		pastCanceled = make(chan struct{})
		startOnce    sync.Once
		pastOnce     sync.Once
		accepted     []int
	)

	d := DetailStep{
		Rows: 8, Plan: pl, CanDefer: true, Concurrency: 4,
		Fetch: func(ctx context.Context, i int) (*posting.Posting, error) {
			started.Add(1)
			switch i {
			case 0:
				close(headStarted)
				<-pastCanceled
				if ctx.Err() != nil {
					headCanceled <- struct{}{}
					return nil, fmt.Errorf("head canceled: %w", ctx.Err())
				}
				return &posting.Posting{Key: "fetched-0"}, nil
			case 1:
				return &posting.Posting{Key: "fetched-1"}, nil
			case 2:
				<-headStarted
				<-pastStarted
				return nil, boom
			default:
				startOnce.Do(func() { close(pastStarted) })
				<-ctx.Done()
				pastOnce.Do(func() { close(pastCanceled) })
				return nil, ctx.Err()
			}
		},
		Accepted: func(_, i int, _ posting.Posting) error {
			accepted = append(accepted, i)
			return nil
		},
		FetchErr: func(i int, err error) error { return fmt.Errorf("row %d: %w", i, err) },
	}

	_, err := d.Run(context.Background())
	if !errors.Is(err, boom) {
		t.Fatalf("err = %v, want boom", err)
	}
	if errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, must not report victim context.Canceled", err)
	}
	if want := "row 2: HTTP 500"; err.Error() != want {
		t.Fatalf("err = %q, want %q", err.Error(), want)
	}
	select {
	case <-headCanceled:
		t.Fatal("in-flight head index 0, before the fatal error, was canceled")
	default:
	}
	if !slices.Equal(accepted, []int{0, 1}) {
		t.Fatalf("accepted %v, want [0 1]: the rows before the fatal error are committed in order", accepted)
	}
	if got := started.Load(); got > 4 {
		t.Fatalf("started %d fetches, want <= 4", got)
	}
}

func TestDetailStepConcurrentGenuineContextCanceledStillFails(t *testing.T) {
	pl := DetailPlan{New: 6, Fetch: []int{0, 1, 2, 3, 4, 5}}
	headStarted := make(chan struct{})
	headCanceled := make(chan struct{}, 1)
	pastStarted := make(chan struct{})
	pastCanceled := make(chan struct{})
	var startOnce, pastOnce sync.Once

	d := DetailStep{
		Rows: 6, Plan: pl, CanDefer: true, Concurrency: 4,
		Fetch: func(ctx context.Context, i int) (*posting.Posting, error) {
			switch i {
			case 0:
				close(headStarted)
				<-pastCanceled
				if ctx.Err() != nil {
					headCanceled <- struct{}{}
					return nil, ctx.Err()
				}
				return &posting.Posting{Key: "fetched-0"}, nil
			case 1:
				<-headStarted
				<-pastStarted
				return nil, context.Canceled
			default:
				startOnce.Do(func() { close(pastStarted) })
				<-ctx.Done()
				pastOnce.Do(func() { close(pastCanceled) })
				return nil, ctx.Err()
			}
		},
		FetchErr: func(i int, err error) error { return fmt.Errorf("row %d: %w", i, err) },
	}

	_, err := d.Run(context.Background())
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want genuine context.Canceled", err)
	}
	if want := "row 1: context canceled"; err.Error() != want {
		t.Fatalf("err = %q, want %q", err.Error(), want)
	}
	select {
	case <-headCanceled:
		t.Fatal("in-flight head index 0, before the genuine cancel, was canceled")
	default:
	}
}

func TestDetailStepConcurrentNonTerminalOutOfOrderErrorsDoNotCancel(t *testing.T) {
	const total = 20
	errBad := errors.New("malformed detail")
	pl := DetailPlan{New: total}
	for i := range total {
		pl.Fetch = append(pl.Fetch, i)
	}

	var (
		nonTermDone atomic.Int32
		allReturned = make(chan struct{})
		once        sync.Once
	)
	noteDone := func() {
		if nonTermDone.Add(1) == 3 {
			once.Do(func() { close(allReturned) })
		}
	}

	ctx := WithBadRowSink(context.Background(), func(sources.Board, int, string) {})
	d := DetailStep{
		Rows: total, Plan: pl, CanDefer: true, Concurrency: 4,
		Gone:    errRowGone,
		GoneErr: func(gone, fetch int) error { return fmt.Errorf("%d of %d gone", gone, fetch) },
		BadRow:  func(err error) bool { return errors.Is(err, errBad) },
		Fetch: func(ctx context.Context, i int) (*posting.Posting, error) {
			switch i {
			case 0:
				select {
				case <-allReturned:
				case <-ctx.Done():
					return nil, fmt.Errorf("head canceled prematurely: %w", ctx.Err())
				}
				// Give the coordinator a moment to process results 1..3.
				time.Sleep(15 * time.Millisecond)
				if err := ctx.Err(); err != nil {
					return nil, fmt.Errorf("head canceled prematurely: %w", err)
				}
				return &posting.Posting{Key: "fetched-0"}, nil
			case 1:
				noteDone()
				return nil, errRowGone
			case 2:
				noteDone()
				return nil, errBad
			case 3:
				noteDone()
				return nil, stepTimeout()
			default:
				return &posting.Posting{Key: posting.Key(fmt.Sprint("fetched-", i))}, nil
			}
		},
	}

	res, err := d.Run(ctx)
	if err != nil {
		t.Fatalf("non-terminal out-of-order errors should not fail step: %v", err)
	}
	if res.Gone != 1 || res.Bad != 1 || res.Unanswered != 1 || res.Fetched != total-3 {
		t.Fatalf("result = %+v", res)
	}
}

// A rate limit at row 2 arrives while rows 0 and 1, before it, are still in
// flight (row 0) or already answered (row 1). Their answers are kept, as the
// sequential loop keeps them; only the request past the limit (row 3) is
// canceled, and none after it starts. Before the cut was limited to the rows
// past the terminal one, the limit canceled row 0, the step was cut at row 0
// and both answers were discarded (Fetched 0).
func TestDetailStepConcurrentKeepsAnswersBeforeTerminalRow(t *testing.T) {
	for _, tc := range []struct {
		name    string
		err     func() error
		wantErr string
	}{
		{name: "rate_limited", err: func() error { return stepLimited() }},
		{name: "fatal", err: func() error { return errors.New("HTTP 500") }, wantErr: "row 2: HTTP 500"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pl := DetailPlan{New: 4, Fetch: []int{0, 1, 2, 3, 4, 5, 6, 7}, Reuse: []int{8, 9}}
			var (
				started      atomic.Int32
				row1Answered = make(chan struct{})
				row3Started  = make(chan struct{})
				row3Canceled = make(chan struct{})
				row0Canceled atomic.Bool
				accepted     []int
				leftCount    int
			)
			d := DetailStep{
				Rows: 10, Plan: pl, CanDefer: true, Concurrency: 4,
				Fetch: func(ctx context.Context, i int) (*posting.Posting, error) {
					started.Add(1)
					switch i {
					case 0:
						// Answers only after the terminal row was seen and row 3
						// canceled for it: whether row 0 is kept must not depend
						// on that order.
						<-row3Canceled
						if err := ctx.Err(); err != nil {
							row0Canceled.Store(true)
							return nil, err
						}
						return &posting.Posting{Key: "fetched-0"}, nil
					case 1:
						defer close(row1Answered)
						return &posting.Posting{Key: "fetched-1"}, nil
					case 2:
						// Terminal once row 3, past it, is in flight, so there is
						// a request past it to cancel.
						<-row1Answered
						<-row3Started
						return nil, tc.err()
					case 3:
						close(row3Started)
						<-ctx.Done()
						close(row3Canceled)
						return nil, ctx.Err()
					default:
						t.Errorf("row %d requested past the terminal row", i)
						return nil, errors.New("unexpected request")
					}
				},
				Reuse: func(i int) posting.Posting {
					return posting.Posting{Key: posting.Key(fmt.Sprint("stored-", i))}
				},
				Accepted: func(_, i int, _ posting.Posting) error {
					accepted = append(accepted, i)
					return nil
				},
				LeftOut:  func(int, error) error { leftCount++; return nil },
				FetchErr: func(i int, err error) error { return fmt.Errorf("row %d: %w", i, err) },
			}
			res, err := d.Run(context.Background())
			if row0Canceled.Load() {
				t.Fatal("row 0, in flight before the terminal row 2, was canceled")
			}
			if !slices.Equal(accepted, []int{0, 1}) {
				t.Fatalf("accepted %v, want [0 1]", accepted)
			}
			if got := started.Load(); got != 4 {
				t.Fatalf("started %d fetches, want 4 (the window; nothing past the terminal row)", got)
			}
			if tc.wantErr != "" {
				if err == nil || err.Error() != tc.wantErr {
					t.Fatalf("err = %v, want %q", err, tc.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("rate limit with answers kept should keep the listing: %v", err)
			}
			if res.Fetched != 2 || res.Reused != 2 || res.Unanswered != 6 || res.LeftOut != 2 || leftCount != 2 {
				t.Fatalf("result %+v, leftCount %d", res, leftCount)
			}
			want := "fetched-0 fetched-1 - - stored-4 stored-5 stored-6 stored-7 stored-8 stored-9"
			if got := keysOf(res.Slots); got != want {
				t.Fatalf("slots = %s, want %s", got, want)
			}
		})
	}
}

// The concurrent step's outcome is the sequential loop's for the same answers,
// whatever order they arrive in: every row answers after a delay drawn from
// the seed (so rows finish out of order), and one row is rate limited or
// fails.
func TestDetailStepConcurrentMatchesSequentialWhateverTheOrder(t *testing.T) {
	const rows = 12
	type outcome struct {
		res  DetailResult
		keys string
		err  string
	}
	run := func(conc, seed, terminal int, fatal bool) outcome {
		pl := DetailPlan{New: rows / 2, Reuse: []int{rows, rows + 1}}
		for i := range rows {
			pl.Fetch = append(pl.Fetch, i)
		}
		d := DetailStep{
			Rows: rows + 2, Plan: pl, CanDefer: true, Concurrency: conc,
			Fetch: func(ctx context.Context, i int) (*posting.Posting, error) {
				delay := time.Duration((seed*7919+i*104729)%5) * time.Millisecond
				select {
				case <-time.After(delay):
				case <-ctx.Done():
					return nil, ctx.Err()
				}
				if i == terminal {
					if fatal {
						return nil, errors.New("HTTP 500")
					}
					return nil, stepLimited()
				}
				return &posting.Posting{Key: posting.Key(fmt.Sprint("fetched-", i))}, nil
			},
			Reuse: func(i int) posting.Posting {
				return posting.Posting{Key: posting.Key(fmt.Sprint("stored-", i))}
			},
			FetchErr: func(i int, err error) error { return fmt.Errorf("row %d: %w", i, err) },
		}
		res, err := d.Run(context.Background())
		o := outcome{res: res, keys: keysOf(res.Slots)}
		o.res.Slots = nil
		if err != nil {
			o.err = err.Error()
		}
		return o
	}
	for seed := range 40 {
		terminal := seed % rows
		fatal := seed%3 == 0
		want := run(1, seed, terminal, fatal)
		for _, conc := range []int{2, 4} {
			if got := run(conc, seed, terminal, fatal); got.keys != want.keys || got.err != want.err || fmt.Sprint(got.res) != fmt.Sprint(want.res) {
				t.Fatalf("seed %d, terminal row %d (fatal %v), concurrency %d:\n got %+v\nwant %+v", seed, terminal, fatal, conc, got, want)
			}
		}
	}
}

func runSlowHTTPDetailStep(tb testing.TB, srv *httptest.Server, concurrency, n int) {
	tb.Helper()
	client := srv.Client()
	pl := DetailPlan{New: n}
	for i := range n {
		pl.Fetch = append(pl.Fetch, i)
	}
	step := DetailStep{
		Rows: n, Plan: pl, CanDefer: true, Concurrency: concurrency,
		Fetch: func(ctx context.Context, i int) (*posting.Posting, error) {
			req, err := http.NewRequestWithContext(ctx, http.MethodGet, fmt.Sprintf("%s/detail/%d", srv.URL, i), nil)
			if err != nil {
				return nil, err
			}
			resp, err := client.Do(req)
			if err != nil {
				return nil, err
			}
			_, _ = io.Copy(io.Discard, resp.Body)
			resp.Body.Close()
			return &posting.Posting{Key: posting.Key(fmt.Sprint("k-", i))}, nil
		},
	}
	res, err := step.Run(context.Background())
	if err != nil || res.Fetched != n {
		tb.Fatalf("concurrency=%d: res=%+v err=%v", concurrency, res, err)
	}
}

// Concurrency 4 must keep four real HTTP requests in flight from the first row to
// the last, and concurrency 1 must keep one. The server holds each request until
// the rest of its group has arrived, so a step that sends fewer at once is caught
// by the count, whatever the machine's speed. BenchmarkDetailStepConcurrency
// measures the time this saves.
func TestDetailStepConcurrentHTTPKeepsRequestsInFlight(t *testing.T) {
	const n = 12
	for _, conc := range []int{1, 4} {
		t.Run(fmt.Sprintf("Concurrency%d", conc), func(t *testing.T) {
			var (
				mu             sync.Mutex
				arrived        int
				inFlight, peak int
				alone          int
				full           = make([]chan struct{}, n/conc)
			)
			for g := range full {
				full[g] = make(chan struct{})
			}
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				mu.Lock()
				g := arrived / conc
				arrived++
				if arrived%conc == 0 {
					close(full[g])
				}
				inFlight++
				peak = max(peak, inFlight)
				mu.Unlock()

				short := false
				select {
				case <-full[g]:
				case <-time.After(5 * time.Second):
					short = true
				}
				mu.Lock()
				if short {
					alone++
				}
				inFlight--
				mu.Unlock()
				w.WriteHeader(http.StatusOK)
			}))
			defer srv.Close()

			runSlowHTTPDetailStep(t, srv, conc, n)
			mu.Lock()
			defer mu.Unlock()
			if arrived != n || peak != conc || alone != 0 {
				t.Fatalf("%d requests, at most %d in flight, %d never joined by the rest of their group; want %d, %d and 0",
					arrived, peak, alone, n, conc)
			}
		})
	}
}

func BenchmarkDetailStepConcurrency(b *testing.B) {
	const delay = 20 * time.Millisecond
	const n = 12
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(delay)
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	for _, conc := range []int{1, 4} {
		b.Run(fmt.Sprintf("Concurrency%d", conc), func(b *testing.B) {
			for b.Loop() {
				runSlowHTTPDetailStep(b, srv, conc, n)
			}
		})
	}
}

func TestDetailStepConcurrentOutOfOrderRateLimitStopsDispatchAndSalvagesEarlier(t *testing.T) {
	// Fetch indices 0..7 (4 new, 4 refreshed), Reuse 8..9, Concurrency 4.
	// Row 2 returns ErrRateLimited while rows 0 and 1 are still in flight and
	// row 3 is in flight. Row 3 must be canceled immediately, rows 4..7 must
	// never dispatch, and rows 0 and 1 must finish within the drain window and
	// commit in exact Plan.Fetch order.
	pl := DetailPlan{New: 4, Fetch: []int{0, 1, 2, 3, 4, 5, 6, 7}, Reuse: []int{8, 9}}
	row0Started := make(chan struct{})
	row1Started := make(chan struct{})
	row3Started := make(chan struct{})
	row3Canceled := make(chan struct{})
	releaseEarlier := make(chan struct{})

	var (
		dispatchedMu sync.Mutex
		dispatched   []int
		accepted     []int
		leftCount    int
	)

	d := DetailStep{
		Rows: 10, Plan: pl, CanDefer: true, Concurrency: 4,
		Fetch: func(ctx context.Context, i int) (*posting.Posting, error) {
			dispatchedMu.Lock()
			dispatched = append(dispatched, i)
			dispatchedMu.Unlock()
			switch i {
			case 0:
				close(row0Started)
				select {
				case <-releaseEarlier:
					return &posting.Posting{Key: "fetched-0"}, nil
				case <-ctx.Done():
					return nil, ctx.Err()
				}
			case 1:
				close(row1Started)
				select {
				case <-releaseEarlier:
					return &posting.Posting{Key: "fetched-1"}, nil
				case <-ctx.Done():
					return nil, ctx.Err()
				}
			case 2:
				<-row0Started
				<-row1Started
				<-row3Started
				return nil, stepLimited()
			case 3:
				close(row3Started)
				<-ctx.Done()
				close(row3Canceled)
				return nil, ctx.Err()
			default:
				return nil, fmt.Errorf("unexpected dispatch of row %d after ErrRateLimited", i)
			}
		},
		Reuse: func(i int) posting.Posting {
			return posting.Posting{Key: posting.Key(fmt.Sprint("stored-", i))}
		},
		Accepted: func(n, i int, _ posting.Posting) error {
			accepted = append(accepted, i)
			if n != i {
				return fmt.Errorf("out-of-order commit n=%d i=%d", n, i)
			}
			return nil
		},
		LeftOut: func(int, error) error {
			leftCount++
			return nil
		},
		FetchErr: func(i int, err error) error { return fmt.Errorf("row %d: %w", i, err) },
	}

	done := make(chan struct {
		res DetailResult
		err error
	}, 1)
	go func() {
		res, err := d.Run(context.Background())
		done <- struct {
			res DetailResult
			err error
		}{res, err}
	}()

	// Row 3 (n > limitedN) must be canceled immediately while rows 0 and 1 are still blocked.
	select {
	case <-row3Canceled:
	case <-time.After(2 * time.Second):
		t.Fatal("higher-index worker (row 3) was not canceled immediately on out-of-order ErrRateLimited")
	}

	// Give the feeder a moment to prove it does not dispatch row 4+.
	time.Sleep(20 * time.Millisecond)
	close(releaseEarlier)

	out := <-done
	if out.err != nil {
		t.Fatalf("Run returned error: %v", out.err)
	}
	for _, i := range dispatched {
		if i >= 4 {
			t.Errorf("row %d was dispatched after out-of-order ErrRateLimited (dispatched=%v)", i, dispatched)
		}
	}
	if !slices.Equal(accepted, []int{0, 1}) {
		t.Fatalf("Accepted order = %v, want [0 1]", accepted)
	}
	if out.res.Fetched != 2 || out.res.Refreshed != 0 || out.res.Reused != 2 || out.res.Unanswered != 6 || out.res.LeftOut != 2 || leftCount != 2 {
		t.Fatalf("result %+v, leftCount %d", out.res, leftCount)
	}
	want := "fetched-0 fetched-1 - - stored-4 stored-5 stored-6 stored-7 stored-8 stored-9"
	if got := keysOf(out.res.Slots); got != want {
		t.Fatalf("slots = %s, want %s", got, want)
	}
}

func TestDetailStepConcurrentDrainWindowCancelsSlowEarlierRowViaLeaveRest(t *testing.T) {
	oldDrain := detailDrainWindow
	detailDrainWindow = 40 * time.Millisecond
	t.Cleanup(func() { detailDrainWindow = oldDrain })

	pl := DetailPlan{New: 3, Fetch: []int{0, 1, 2, 3, 4}, Reuse: []int{5}}
	row1Started := make(chan struct{})
	row1Canceled := make(chan struct{})
	var leftCount int

	d := DetailStep{
		Rows: 6, Plan: pl, CanDefer: true, Concurrency: 4,
		Fetch: func(ctx context.Context, i int) (*posting.Posting, error) {
			switch i {
			case 0:
				return &posting.Posting{Key: "fetched-0"}, nil
			case 1:
				close(row1Started)
				<-ctx.Done()
				close(row1Canceled)
				return nil, ctx.Err()
			case 2:
				<-row1Started
				return nil, stepLimited()
			default:
				<-ctx.Done()
				return nil, ctx.Err()
			}
		},
		Reuse: func(i int) posting.Posting {
			return posting.Posting{Key: posting.Key(fmt.Sprint("stored-", i))}
		},
		LeftOut: func(int, error) error {
			leftCount++
			return nil
		},
	}

	res, err := d.Run(context.Background())
	if err != nil {
		t.Fatalf("Run returned error: %v", err)
	}
	select {
	case <-row1Canceled:
	default:
		t.Fatal("slow earlier worker (row 1) was not canceled when drain window expired")
	}
	if res.Fetched != 1 || res.Reused != 1 || res.Unanswered != 4 || res.LeftOut != 2 || leftCount != 2 {
		t.Fatalf("result %+v, leftCount %d", res, leftCount)
	}
	want := "fetched-0 - - stored-3 stored-4 stored-5"
	if got := keysOf(res.Slots); got != want {
		t.Fatalf("slots = %s, want %s", got, want)
	}
}

func TestDetailStepConcurrentHostBlockedCancelsEarlierRowImmediately(t *testing.T) {
	oldDrain := detailDrainWindow
	detailDrainWindow = 10 * time.Second
	t.Cleanup(func() { detailDrainWindow = oldDrain })

	clk := &fakeClock{t: t0}
	th := NewHostThrottle(nil, clk.now)
	run := WithHostThrottle(context.Background(), th)

	// Host starts in cooling (not blocked).
	th.limitedBy("acme.wd5.myworkdayjobs.com", admitTicket{}, nil)

	pl := DetailPlan{New: 3, Fetch: []int{0, 1, 2, 3, 4}, Reuse: []int{5}}
	row1Started := make(chan struct{})
	row2Sent := make(chan struct{})
	row1Canceled := make(chan struct{})

	d := DetailStep{
		Rows: 6, Plan: pl, CanDefer: true, Concurrency: 4,
		Fetch: func(ctx context.Context, i int) (*posting.Posting, error) {
			switch i {
			case 0:
				return &posting.Posting{Key: "fetched-0"}, nil
			case 1:
				close(row1Started)
				<-ctx.Done()
				close(row1Canceled)
				return nil, ctx.Err()
			case 2:
				<-row1Started
				close(row2Sent)
				return nil, stepLimited()
			default:
				<-ctx.Done()
				return nil, ctx.Err()
			}
		},
		Reuse: func(i int) posting.Posting {
			return posting.Posting{Key: posting.Key(fmt.Sprint("stored-", i))}
		},
	}

	done := make(chan struct {
		res DetailResult
		err error
	}, 1)
	go func() {
		res, err := d.Run(run)
		done <- struct {
			res DetailResult
			err error
		}{res, err}
	}()

	<-row2Sent
	// Row 1 must remain alive while host is only cooling.
	select {
	case <-row1Canceled:
		t.Fatal("earlier row was canceled while host was only cooling")
	case <-time.After(30 * time.Millisecond):
	}

	// Transition host to hostBlocked via long Retry-After probe failure.
	start := time.Now()
	th.limitedBy("acme.wd5.myworkdayjobs.com", testTicket(true), &RateLimitedError{ra: 2 * time.Hour, hasRA: true})

	select {
	case out := <-done:
		if out.err != nil {
			t.Fatalf("Run returned error: %v", out.err)
		}
		if elapsed := time.Since(start); elapsed > 2*time.Second {
			t.Fatalf("took %v after hostBlocked; waited for drain window instead of canceling immediately", elapsed)
		}
		if out.res.Fetched != 1 || out.res.Reused != 1 || out.res.Unanswered != 4 || out.res.LeftOut != 2 {
			t.Fatalf("result %+v", out.res)
		}
		want := "fetched-0 - - stored-3 stored-4 stored-5"
		if got := keysOf(out.res.Slots); got != want {
			t.Fatalf("slots = %s, want %s", got, want)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("Run did not finish after HostThrottle transitioned host to hostBlocked")
	}
}

func TestDetailStepConcurrentExternalHostBlockStopsDispatch(t *testing.T) {
	clk := &fakeClock{t: t0}
	th := NewHostThrottle(nil, clk.now)
	run := WithHostThrottle(context.Background(), th)

	pl := DetailPlan{New: 4, Fetch: []int{0, 1, 2, 3, 4, 5}, Reuse: []int{6}}
	row0Done := make(chan struct{})
	row1Started := make(chan struct{})
	var (
		mu         sync.Mutex
		dispatched []int
	)

	d := DetailStep{
		Rows: 7, Plan: pl, CanDefer: true, Concurrency: 2, Host: "ext.test",
		Fetch: func(ctx context.Context, i int) (*posting.Posting, error) {
			mu.Lock()
			dispatched = append(dispatched, i)
			mu.Unlock()
			if i == 0 {
				close(row0Done)
				return &posting.Posting{Key: "fetched-0"}, nil
			}
			if i == 1 {
				close(row1Started)
			}
			<-ctx.Done()
			return nil, ctx.Err()
		},
		Reuse: func(i int) posting.Posting {
			return posting.Posting{Key: posting.Key(fmt.Sprint("stored-", i))}
		},
	}

	done := make(chan struct {
		res DetailResult
		err error
	}, 1)
	go func() {
		res, err := d.Run(run)
		done <- struct {
			res DetailResult
			err error
		}{res, err}
	}()

	<-row0Done
	<-row1Started
	th.limitedBy("ext.test", admitTicket{}, &RateLimitedError{ra: 2 * time.Hour, hasRA: true})

	select {
	case out := <-done:
		if out.err != nil {
			t.Fatalf("Run returned error: %v", out.err)
		}
		if out.res.Fetched != 1 || out.res.Reused != 1 || out.res.Unanswered != 5 || out.res.LeftOut != 3 {
			t.Fatalf("result %+v", out.res)
		}
		for _, i := range dispatched {
			if i >= 3 {
				t.Errorf("row %d dispatched after external host block (dispatched=%v)", i, dispatched)
			}
		}
	case <-time.After(3 * time.Second):
		t.Fatal("Run did not stop on external host block")
	}
}

func TestDetailStepConcurrentCanceledEarlierRowRespectsCanDeferFalse(t *testing.T) {
	oldDrain := detailDrainWindow
	detailDrainWindow = 30 * time.Millisecond
	t.Cleanup(func() { detailDrainWindow = oldDrain })

	pl := DetailPlan{New: 3, Fetch: []int{0, 1, 2}, Reuse: []int{3}}
	row0Started := make(chan struct{})

	d := DetailStep{
		Rows: 4, Plan: pl, CanDefer: false, Concurrency: 3,
		Fetch: func(ctx context.Context, i int) (*posting.Posting, error) {
			if i == 0 {
				close(row0Started)
				<-ctx.Done()
				return nil, ctx.Err()
			}
			if i == 1 {
				<-row0Started
				return nil, stepLimited()
			}
			<-ctx.Done()
			return nil, ctx.Err()
		},
		Reuse: func(i int) posting.Posting {
			return posting.Posting{Key: posting.Key(fmt.Sprint("stored-", i))}
		},
	}

	_, err := d.Run(context.Background())
	var rl *RateLimitedError
	if !errors.Is(err, ErrRateLimited) || !errors.As(err, &rl) {
		t.Fatalf("err = %v, want *RateLimitedError when CanDefer is false", err)
	}
}

func TestConcurrencyGateAIMD(t *testing.T) {
	g := newConcurrencyGate(4)
	if got := g.Limit(); got != 4 {
		t.Fatalf("initial limit = %d, want 4", got)
	}

	// Multiplicative decrease: 4 -> 2 -> 1 -> 1 (floor).
	g.OnStatus(http.StatusTooManyRequests)
	if got := g.Limit(); got != 2 {
		t.Fatalf("after 1st 429: limit = %d, want 2", got)
	}
	g.OnStatus(http.StatusTooManyRequests)
	if got := g.Limit(); got != 1 {
		t.Fatalf("after 2nd 429: limit = %d, want 1", got)
	}
	g.OnStatus(http.StatusTooManyRequests)
	if got := g.Limit(); got != 1 {
		t.Fatalf("after 3rd 429: limit = %d, want 1 (floor)", got)
	}

	// Streak below adaptiveRampStreak does not increase limit; a 429 resets it.
	for range adaptiveRampStreak - 1 {
		g.OnStatus(http.StatusOK)
	}
	if got := g.Limit(); got != 1 {
		t.Fatalf("after %d 200s: limit = %d, want 1", adaptiveRampStreak-1, got)
	}
	g.OnStatus(http.StatusTooManyRequests)
	for range adaptiveRampStreak - 1 {
		g.OnStatus(http.StatusOK)
	}
	if got := g.Limit(); got != 1 {
		t.Fatalf("after 429 reset + %d 200s: limit = %d, want 1", adaptiveRampStreak-1, got)
	}

	// One more 200 completes the streak: 1 -> 2 -> 3 -> 4 (ceiling).
	g.OnStatus(http.StatusOK)
	if got := g.Limit(); got != 2 {
		t.Fatalf("after streak: limit = %d, want 2", got)
	}
	for want := 3; want <= 4; want++ {
		for range adaptiveRampStreak {
			g.OnStatus(http.StatusOK)
		}
		if got := g.Limit(); got != want {
			t.Fatalf("after ramp: limit = %d, want %d", got, want)
		}
	}
	// Extra 200s do not exceed maxLimit.
	for range adaptiveRampStreak * 2 {
		g.OnStatus(http.StatusOK)
	}
	if got := g.Limit(); got != 4 {
		t.Fatalf("above ceiling: limit = %d, want 4", got)
	}

	// Acquire respects ctx.Done() without leaking.
	g.OnStatus(http.StatusTooManyRequests) // 4 -> 2
	g.OnStatus(http.StatusTooManyRequests) // 2 -> 1
	if !g.Acquire(context.Background()) {
		t.Fatal("Acquire(1st) = false, want true")
	}
	cancelCtx, cancel := context.WithCancel(context.Background())
	acqDone := make(chan bool, 1)
	go func() { acqDone <- g.Acquire(cancelCtx) }()
	cancel()
	select {
	case ok := <-acqDone:
		if ok {
			t.Fatal("Acquire on canceled ctx returned true")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("Acquire did not unblock on ctx cancel")
	}

	// Stop drops limit to 0 and wakes blocked Acquire callers.
	stopDone := make(chan bool, 1)
	go func() { stopDone <- g.Acquire(context.Background()) }()
	time.Sleep(5 * time.Millisecond)
	g.Stop()
	if got := g.Limit(); got != 0 {
		t.Fatalf("after Stop: limit = %d, want 0", got)
	}
	select {
	case ok := <-stopDone:
		if ok {
			t.Fatal("Acquire after Stop returned true")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("Acquire did not unblock on Stop")
	}
	g.Release()
	// Further 200s after Stop do not reopen the gate.
	for range adaptiveRampStreak * 2 {
		g.OnStatus(http.StatusOK)
	}
	if got := g.Limit(); got != 0 {
		t.Fatalf("after Stop + 200s: limit = %d, want 0", got)
	}
}

func TestDetailStepAdaptiveConcurrencyThrottlesAndRampsUp(t *testing.T) {
	restore := SetWaitForTest(func(ctx context.Context, _ time.Duration) error { return ctx.Err() })
	defer restore()

	// 28 rows with Concurrency 4:
	// - Rows 1..3 finish 200 first (while limit is 4, so streak stays 0).
	// - Row 0 then hits two intermediate 429s (limit: 4 -> 2 -> 1) and succeeds
	//   on attempt 3 (streak = 1) before any terminal ErrRateLimited occurs.
	// - Rows 4..6 must serialize at in-flight == 1 while limit == 1; row 6's
	//   200 completes adaptiveRampStreak (4), raising limit from 1 -> 2.
	// - Rows 7..8 synchronize on a 2-way barrier, proving concurrency ramped
	//   back up to >= 2.
	// - Subsequent 200s ramp limit 2 -> 3 -> 4; rows 24..27 synchronize on a
	//   4-way barrier, proving full ceiling recovery.
	const total = 28
	pl := DetailPlan{New: total}
	for i := range total {
		pl.Fetch = append(pl.Fetch, i)
	}

	var (
		wave0PeersDone atomic.Int32
		wave0Ready     = make(chan struct{})
		wave0Once      sync.Once

		inFlight     atomic.Int32
		maxThrottled atomic.Int32
		row0Attempts atomic.Int32
		ramp2Count   atomic.Int32
		ramp2Barrier = make(chan struct{})
		ramp2Once    sync.Once
		ramp4Count   atomic.Int32
		ramp4Barrier = make(chan struct{})
		ramp4Once    sync.Once
	)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var idx int
		if _, err := fmt.Sscanf(r.URL.Path, "/detail/%d", &idx); err != nil {
			http.Error(w, "bad path", http.StatusBadRequest)
			return
		}
		cur := inFlight.Add(1)
		defer inFlight.Add(-1)

		switch {
		case idx == 0:
			// Wait for rows 1..3 to finish before injecting intermediate 429s.
			select {
			case <-wave0Ready:
			case <-r.Context().Done():
				return
			}
			if row0Attempts.Add(1) <= 2 {
				w.WriteHeader(http.StatusTooManyRequests)
				return
			}
		case idx >= 4 && idx <= 6:
			for {
				prev := maxThrottled.Load()
				if cur <= prev || maxThrottled.CompareAndSwap(prev, cur) {
					break
				}
			}
			// Yield briefly so a second worker would overlap here if limit > 1.
			time.Sleep(5 * time.Millisecond)
		case idx == 7 || idx == 8:
			if ramp2Count.Add(1) == 2 {
				ramp2Once.Do(func() { close(ramp2Barrier) })
			}
			select {
			case <-ramp2Barrier:
			case <-time.After(2 * time.Second):
				http.Error(w, "did not ramp to 2", http.StatusInternalServerError)
				return
			case <-r.Context().Done():
				return
			}
		case idx >= 24 && idx <= 27:
			if ramp4Count.Add(1) == 4 {
				ramp4Once.Do(func() { close(ramp4Barrier) })
			}
			select {
			case <-ramp4Barrier:
			case <-time.After(2 * time.Second):
				http.Error(w, "did not ramp back to 4", http.StatusInternalServerError)
				return
			case <-r.Context().Done():
				return
			}
		}

		w.Header().Set("Content-Type", "application/json")
		fmt.Fprintf(w, `{"id":%d}`, idx)
	}))
	defer srv.Close()

	client := srv.Client()
	doer := doerFunc(func(ctx context.Context, req *http.Request) (*http.Response, error) {
		resp, err := client.Do(req.WithContext(ctx))
		var idx int
		if _, serr := fmt.Sscanf(req.URL.Path, "/detail/%d", &idx); serr == nil && idx >= 1 && idx <= 3 {
			// The peers' 200s reach the client late, as a loaded host may
			// deliver them: row 0's 429s must still not land before them.
			time.Sleep(30 * time.Millisecond)
		}
		return resp, err
	})

	d := DetailStep{
		Rows: total, Plan: pl, CanDefer: true, Concurrency: 4,
		Fetch: func(ctx context.Context, i int) (*posting.Posting, error) {
			var body struct {
				ID int `json:"id"`
			}
			if err := GetJSON(ctx, doer, fmt.Sprintf("%s/detail/%d", srv.URL, i), &body); err != nil {
				return nil, err
			}
			// Rows 1..3 signal once the client has processed their 200s
			// (GetJSON has reported the status to the gate), not when their
			// handlers ran: row 0's 429s must land after the peers' 200s.
			// Not in Accepted: row 0 keeps rows 1..3 from committing.
			if i >= 1 && i <= 3 && wave0PeersDone.Add(1) == 3 {
				wave0Once.Do(func() { close(wave0Ready) })
			}
			return &posting.Posting{Key: posting.Key(fmt.Sprint("fetched-", body.ID))}, nil
		},
	}

	res, err := d.Run(context.Background())
	if err != nil {
		t.Fatalf("Run error: %v", err)
	}
	if res.Fetched != total {
		t.Fatalf("Fetched = %d, want %d", res.Fetched, total)
	}
	if got := maxThrottled.Load(); got != 1 {
		t.Fatalf("max in-flight during throttled phase = %d, want 1", got)
	}
	if got := ramp2Count.Load(); got != 2 {
		t.Fatalf("ramp2 barrier count = %d, want 2", got)
	}
	if got := ramp4Count.Load(); got != 4 {
		t.Fatalf("ramp4 barrier count = %d, want 4", got)
	}
}

type doerFunc func(context.Context, *http.Request) (*http.Response, error)

func (f doerFunc) Do(ctx context.Context, req *http.Request) (*http.Response, error) {
	return f(ctx, req)
}
