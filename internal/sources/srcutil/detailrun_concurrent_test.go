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
			leftCount    int
		)

		d := DetailStep{
			Rows: 10, Plan: pl, CanDefer: true, Concurrency: 4,
			Fetch: func(ctx context.Context, i int) (*posting.Posting, error) {
				started.Add(1)
				switch i {
				case 0:
					close(headStarted)
					<-ctx.Done()
					headCanceled <- struct{}{}
					return nil, ctx.Err()
				case 1:
					<-headStarted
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
			FetchErr: func(i int, err error) error { return fmt.Errorf("row %d: %w", i, err) },
		}

		res, err := d.Run(context.Background())
		if err != nil {
			t.Fatalf("rate limit with stored rows should keep partial listing: %v", err)
		}
		select {
		case <-headCanceled:
		default:
			t.Fatal("stalled head index 0 was not canceled on out-of-order ErrRateLimited")
		}
		if got := started.Load(); got > 4 {
			t.Fatalf("started %d fetches, want <= 4", got)
		}
		if res.Fetched != 0 || res.Refreshed != 0 || res.Reused != 2 || res.Unanswered != 8 || res.LeftOut != 4 || leftCount != 4 {
			t.Fatalf("result %+v, leftCount %d", res, leftCount)
		}
		want := "- - - - stored-4 stored-5 stored-6 stored-7 stored-8 stored-9"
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
					<-ctx.Done()
					row1Canceled <- struct{}{}
					return nil, ctx.Err()
				case 2:
					<-row0Committed
					<-row1Started
					return nil, stepLimited()
				default:
					<-ctx.Done()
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
		default:
			t.Fatal("stalled row 1 was not canceled on out-of-order ErrRateLimited")
		}
		if res.Fetched != 1 || res.Refreshed != 0 || res.Reused != 2 || res.Unanswered != 7 || res.LeftOut != 3 || leftCount != 3 {
			t.Fatalf("result %+v, leftCount %d", res, leftCount)
		}
		want := "fetched-0 - - - stored-4 stored-5 stored-6 stored-7 stored-8 stored-9"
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
	)

	d := DetailStep{
		Rows: 8, Plan: pl, CanDefer: true, Concurrency: 4,
		Fetch: func(ctx context.Context, i int) (*posting.Posting, error) {
			started.Add(1)
			switch i {
			case 0:
				close(headStarted)
				<-ctx.Done()
				headCanceled <- struct{}{}
				return nil, fmt.Errorf("head canceled: %w", ctx.Err())
			case 1:
				return &posting.Posting{Key: "fetched-1"}, nil
			case 2:
				<-headStarted
				return nil, boom
			default:
				<-ctx.Done()
				return nil, ctx.Err()
			}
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
	default:
		t.Fatal("stalled head index 0 was not canceled on out-of-order fatal error")
	}
	if got := started.Load(); got > 4 {
		t.Fatalf("started %d fetches, want <= 4", got)
	}
}

func TestDetailStepConcurrentGenuineContextCanceledStillFails(t *testing.T) {
	pl := DetailPlan{New: 6, Fetch: []int{0, 1, 2, 3, 4, 5}}
	headStarted := make(chan struct{})
	headCanceled := make(chan struct{}, 1)

	d := DetailStep{
		Rows: 6, Plan: pl, CanDefer: true, Concurrency: 4,
		Fetch: func(ctx context.Context, i int) (*posting.Posting, error) {
			switch i {
			case 0:
				close(headStarted)
				<-ctx.Done()
				headCanceled <- struct{}{}
				return nil, ctx.Err()
			case 1:
				<-headStarted
				return nil, context.Canceled
			default:
				<-ctx.Done()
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
	default:
		t.Fatal("stalled head index 0 was not canceled on genuine context.Canceled")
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

func runSlowHTTPDetailStep(tb testing.TB, srv *httptest.Server, concurrency, n int) time.Duration {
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
	start := time.Now()
	res, err := step.Run(context.Background())
	elapsed := time.Since(start)
	if err != nil || res.Fetched != n {
		tb.Fatalf("concurrency=%d: res=%+v err=%v", concurrency, res, err)
	}
	return elapsed
}

func TestDetailStepConcurrentSlowHTTPSpeedup(t *testing.T) {
	const delay = 25 * time.Millisecond
	const n = 12
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(delay)
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	seq := runSlowHTTPDetailStep(t, srv, 1, n)
	par := runSlowHTTPDetailStep(t, srv, 4, n)
	speedup := float64(seq) / float64(par)
	if speedup < 3.0 {
		t.Fatalf("speedup %.2fx < 3.0x (seq=%v, par=%v)", speedup, seq, par)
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
