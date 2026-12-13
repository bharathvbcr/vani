package srcutil

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"sync"
	"testing"

	"github.com/bharathvbcr/Vani/internal/posting"
	"github.com/bharathvbcr/Vani/internal/sources"
)

var errRowGone = errors.New("row gone")

// stepTimeout is a transient request failure.
func stepTimeout() error {
	return fmt.Errorf("Get x: http2: timeout awaiting response headers: %w", os.ErrDeadlineExceeded)
}

// stepOf is a DetailStep over rows 0..rows-1 whose plan holds the first newRows
// as new rows, the next refresh as re-reads and the rest as reused. Fetch
// answers a posting keyed by the row, unless errs holds an error for it.
func stepOf(rows, newRows, refresh int, errs map[int]error) (DetailStep, *[]int) {
	pl := DetailPlan{New: newRows}
	for i := range rows {
		if i < newRows+refresh {
			pl.Fetch = append(pl.Fetch, i)
		} else {
			pl.Reuse = append(pl.Reuse, i)
		}
	}
	var (
		askedMu sync.Mutex // Fetch runs on several workers when Concurrency > 1
		asked   []int
	)
	return DetailStep{
		Rows: rows, Plan: pl, CanDefer: true,
		Fetch: func(_ context.Context, i int) (*posting.Posting, error) {
			askedMu.Lock()
			asked = append(asked, i)
			askedMu.Unlock()
			if err := errs[i]; err != nil {
				return nil, err
			}
			return &posting.Posting{Key: posting.Key(fmt.Sprint("fetched-", i))}, nil
		},
		Reuse: func(i int) posting.Posting { return posting.Posting{Key: posting.Key(fmt.Sprint("stored-", i))} },
		Gone:  errRowGone,
		GoneErr: func(gone, fetch int) error {
			return fmt.Errorf("%d of %d gone", gone, fetch)
		},
		FetchErr: func(i int, err error) error { return fmt.Errorf("row %d: %w", i, err) },
	}, &asked
}

func keysOf(slots []*posting.Posting) string {
	var out []string
	for _, p := range slots {
		if p == nil {
			out = append(out, "-")
		} else {
			out = append(out, string(p.Key))
		}
	}
	return strings.Join(out, " ")
}

func TestDetailStepReusesFetchesAndAccounts(t *testing.T) {
	d, asked := stepOf(10, 2, 3, nil)
	res, err := d.Run(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if res.Reused != 5 || res.Fetched != 2 || res.Refreshed != 3 || res.Unanswered != 0 || len(*asked) != 5 {
		t.Fatalf("result %+v, asked %v", res, *asked)
	}
	if got := keysOf(res.Slots); got != "fetched-0 fetched-1 fetched-2 fetched-3 fetched-4 stored-5 stored-6 stored-7 stored-8 stored-9" {
		t.Fatalf("slots %s", got)
	}
	if n := len(Postings(res.Slots)); n != 10 {
		t.Fatalf("Postings = %d", n)
	}
}

func TestDetailStepAbsorbsAMissedNewRowAndKeepsAMissedStoredRow(t *testing.T) {
	// 30 requests (MaxMissed 3): 25 new rows, then 5 re-reads.
	d, _ := stepOf(40, 25, 5, map[int]error{1: stepTimeout(), 27: stepTimeout()})
	left := 0
	d.LeftOut = func(int, error) error { left++; return nil }
	res, err := d.Run(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if res.Unanswered != 2 || res.LeftOut != 1 || left != 1 || res.Fetched != 24 || res.Refreshed != 4 {
		t.Fatalf("result %+v, LeftOut hook ran %d times", res, left)
	}
	// Row 1 is new and missed: left out. Row 27 is a re-read that missed: kept
	// as stored.
	if res.Slots[1] != nil || res.Slots[27] == nil || res.Slots[27].Key != "stored-27" {
		t.Fatalf("slots %s", keysOf(res.Slots))
	}
}

func TestDetailStepLeftOutHookCanRefuseAMissedNewRow(t *testing.T) {
	d, _ := stepOf(10, 3, 0, map[int]error{1: stepTimeout()})
	refusal := errors.New("may be stored")
	d.LeftOut = func(i int, err error) error { return fmt.Errorf("row %d: %w: %w", i, refusal, err) }
	_, err := d.Run(context.Background())
	if !errors.Is(err, refusal) || !errors.Is(err, os.ErrDeadlineExceeded) {
		t.Fatalf("err = %v, want the refusal wrapping the timeout", err)
	}
}

func TestDetailStepGoneBound(t *testing.T) {
	// 30 fetched: up to MaxGone(30) = 3 gone are left out; the 4th fails.
	gone := map[int]error{0: errRowGone, 1: errRowGone, 2: errRowGone}
	d, _ := stepOf(40, 30, 0, gone)
	res, err := d.Run(context.Background())
	if err != nil || res.Gone != 3 || res.Fetched != 27 {
		t.Fatalf("3 gone: %+v, %v", res, err)
	}
	gone[3] = errRowGone
	d, _ = stepOf(40, 30, 0, gone)
	res, err = d.Run(context.Background())
	if err == nil || !strings.Contains(err.Error(), "4 of 30 gone") || res.Gone != 4 {
		t.Fatalf("4 gone: %+v, %v", res, err)
	}
	// A single fetched row gone with nothing reused is an endpoint failing.
	d, _ = stepOf(1, 1, 0, map[int]error{0: errRowGone})
	if _, err = d.Run(context.Background()); err == nil {
		t.Fatal("the only row gone with nothing reused must fail the board")
	}
	d, _ = stepOf(2, 1, 0, map[int]error{0: errRowGone})
	if _, err = d.Run(context.Background()); err != nil {
		t.Fatalf("one new row gone beside a reused one: %v", err)
	}
}

func TestDetailStepFailsOnANonTransientError(t *testing.T) {
	boom := errors.New("HTTP 500")
	d, _ := stepOf(10, 3, 0, map[int]error{1: boom})
	res, err := d.Run(context.Background())
	if !errors.Is(err, boom) || errors.Is(err, ErrTooManyMisses) || !strings.HasPrefix(err.Error(), "row 1: ") {
		t.Fatalf("err = %v", err)
	}
	if res.Fetched != 1 {
		t.Fatalf("the report must count what ran before the failure: %+v", res)
	}
}

// The board's error names the cap and the misses already absorbed, and still
// wraps the timeout.
func TestDetailStepCapHitNamesTheCountAndKeepsTheCause(t *testing.T) {
	errs := map[int]error{}
	for _, i := range []int{0, 1, 2, 3} {
		errs[i] = stepTimeout()
	}
	d, _ := stepOf(40, 30, 0, errs)
	res, err := d.Run(context.Background())
	if err == nil {
		t.Fatal("four misses must fail the board")
	}
	if !errors.Is(err, ErrTooManyMisses) || !errors.Is(err, os.ErrDeadlineExceeded) {
		t.Fatalf("err = %v, want ErrTooManyMisses wrapping the timeout", err)
	}
	if !strings.Contains(err.Error(), "3 already left") || !strings.HasPrefix(err.Error(), "row 3: ") || res.Unanswered != 3 {
		t.Fatalf("err = %v, result %+v", err, res)
	}
}

func TestDetailStepSkippedRowsAreAnswered(t *testing.T) {
	d, _ := stepOf(2, 2, 0, nil)
	d.Fetch = func(_ context.Context, i int) (*posting.Posting, error) {
		if i == 0 {
			return nil, nil
		}
		return &posting.Posting{Key: "k"}, nil
	}
	res, err := d.Run(context.Background())
	if err != nil || res.Skipped != 1 || res.Fetched != 1 || len(Postings(res.Slots)) != 1 {
		t.Fatalf("%+v, %v", res, err)
	}
	// Everything skipped is still an answer: the endpoint responded.
	d.Fetch = func(context.Context, int) (*posting.Posting, error) { return nil, nil }
	if _, err = d.Run(context.Background()); err != nil {
		t.Fatalf("all skipped: %v", err)
	}
}

func TestDetailStepNothingAnsweredIsDoneErr(t *testing.T) {
	// One fetched row with nothing reused: MaxMissed is 0, so the miss refuses.
	d, _ := stepOf(1, 1, 0, map[int]error{0: stepTimeout()})
	if _, err := d.Run(context.Background()); !errors.Is(err, os.ErrDeadlineExceeded) {
		t.Fatalf("a lone miss with nothing reused must fail with its cause: %v", err)
	}
	// Two new rows, nothing reused: one miss is absorbed and the other is gone,
	// so nothing was answered.
	d, _ = stepOf(2, 2, 0, map[int]error{0: stepTimeout(), 1: errRowGone})
	d.DoneErr = func(err error) error { return fmt.Errorf("board: %w", err) }
	_, err := d.Run(context.Background())
	if !errors.Is(err, ErrNothingAnswered) || !strings.HasPrefix(err.Error(), "board: ") {
		t.Fatalf("err = %v", err)
	}
}

func TestDetailStepStopsOnACancelledContext(t *testing.T) {
	d, asked := stepOf(5, 5, 0, nil)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := d.Run(ctx); !errors.Is(err, context.Canceled) || len(*asked) != 0 {
		t.Fatalf("err = %v, asked %v", err, *asked)
	}
}

func TestDetailStepAcceptedHookFailsTheBoard(t *testing.T) {
	d, _ := stepOf(4, 4, 0, nil)
	stop := errors.New("stop")
	d.Accepted = func(n, _ int, _ posting.Posting) error {
		if n == 2 {
			return stop
		}
		return nil
	}
	res, err := d.Run(context.Background())
	if !errors.Is(err, stop) || res.Fetched != 3 {
		t.Fatalf("%+v, %v", res, err)
	}
}

func TestUniquePostingsKeepsTheFirstOfEachKey(t *testing.T) {
	a, b := posting.Posting{Key: "a", Title: "first"}, posting.Posting{Key: "a", Title: "second"}
	got := UniquePostings([]*posting.Posting{&a, nil, &b})
	if len(got) != 1 || got[0].Title != "first" {
		t.Fatalf("%+v", got)
	}
}

func TestDetailStepBadRowSkipsWithinBoundAndFailsWithoutSink(t *testing.T) {
	errBad := errors.New("empty title")
	isBad := func(err error) bool { return errors.Is(err, errBad) }

	// Without a BadRowSink, the first bad row fails the board with FetchErr.
	d, _ := stepOf(20, 20, 0, map[int]error{2: errBad})
	d.BadRow = isBad
	res, err := d.Run(context.Background())
	if !errors.Is(err, errBad) || !strings.HasPrefix(err.Error(), "row 2: ") || res.Fetched != 2 || res.Bad != 0 {
		t.Fatalf("without sink: res=%+v err=%v", res, err)
	}

	// With a BadRowSink, up to MaxGone(20)=2 bad rows are skipped and reported once.
	var sinkCalls []int
	var sinkFirst []string
	ctx := WithBadRowSink(context.Background(), func(_ sources.Board, skipped int, first string) {
		sinkCalls = append(sinkCalls, skipped)
		sinkFirst = append(sinkFirst, first)
	})
	ctx, count := CountBadRows(ctx)
	d, _ = stepOf(20, 20, 0, map[int]error{2: errBad, 5: errBad})
	d.BadRow = isBad
	res, err = d.Run(ctx)
	if err != nil {
		t.Fatalf("within bound: %v", err)
	}
	if res.Bad != 2 || res.Fetched != 18 || len(Postings(res.Slots)) != 18 {
		t.Fatalf("within bound: %+v", res)
	}
	if len(sinkCalls) != 1 || sinkCalls[0] != 2 || sinkFirst[0] != "empty title" {
		t.Fatalf("sink got %v %q, want [2] %q", sinkCalls, sinkFirst, "empty title")
	}
	if lc := count(); lc.Total != 20 || lc.Skipped != 2 || lc.Held != 0 || !lc.Used {
		t.Fatalf("CountBadRows = %+v, want Total=20 Skipped=2 Held=0 Used=true", lc)
	}

	// Over MaxGone(20)=2 fails the board and reports nothing to the sink.
	sinkCalls = nil
	d, _ = stepOf(20, 20, 0, map[int]error{0: errBad, 1: errBad, 2: errBad})
	d.BadRow = isBad
	_, err = d.Run(WithBadRowSink(context.Background(), func(_ sources.Board, skipped int, _ string) {
		sinkCalls = append(sinkCalls, skipped)
	}))
	if !errors.Is(err, errBad) || !strings.HasPrefix(err.Error(), "row 2: ") || len(sinkCalls) != 0 {
		t.Fatalf("over bound: err=%v sink=%v", err, sinkCalls)
	}
}

func TestDetailStepCombinesHeldAndBadRowsWithoutDoubleCounting(t *testing.T) {
	errBad := errors.New("invalid datePosted")
	// 25 rows: 10 new, 15 unusable stored with limit=20 -> 5 unusable held, 5 new + 15 unusable?
	// PlanDetails prioritizes unusable over new: 15 unusable fit, 5 new fit, 5 new deferred.
	// Instead, use 25 unusable stored + 5 new with limit=20 -> 20 unusable fetched, 5 unusable held, 5 new deferred.
	rows := make([]DetailRow, 30)
	for i := range 25 {
		rows[i] = DetailRow{ID: fmt.Sprintf("u%d", i), Stored: true, Unusable: true}
	}
	for i := 25; i < 30; i++ {
		rows[i] = DetailRow{ID: fmt.Sprintf("n%d", i)}
	}
	pl := PlanDetails(rows, 100, 20)
	if len(pl.Held) != 5 || len(pl.Fetch) != 20 || pl.Deferred != 5 {
		t.Fatalf("unexpected plan: %+v", pl)
	}

	var sinkCalls []int
	var sinkFirst []string
	ctx := WithBadRowSink(context.Background(), func(_ sources.Board, skipped int, first string) {
		sinkCalls = append(sinkCalls, skipped)
		sinkFirst = append(sinkFirst, first)
	})
	ctx, count := CountBadRows(ctx)

	res, err := DetailStep{
		Board: sources.Board{ATS: posting.BambooHR, Token: "acme"},
		Rows:  len(rows), Plan: pl, CanDefer: true,
		Fetch: func(_ context.Context, i int) (*posting.Posting, error) {
			if i == 1 || i == 3 {
				return nil, errBad
			}
			return &posting.Posting{Key: posting.Key(fmt.Sprintf("k-%d", i))}, nil
		},
		Reuse:    func(i int) posting.Posting { return posting.Posting{Key: posting.Key(fmt.Sprintf("s-%d", i))} },
		BadRow:   func(err error) bool { return errors.Is(err, errBad) },
		FetchErr: func(i int, err error) error { return fmt.Errorf("row %d: %w", i, err) },
	}.Run(ctx)
	if err != nil {
		t.Fatalf("combined held + bad failed: %v", err)
	}
	if res.Held != 5 || res.Bad != 2 || res.Refreshed != 18 {
		t.Fatalf("res = %+v, want Held=5 Bad=2 Refreshed=18", res)
	}
	// Sink receives one combined report of Held + Bad = 7, with the bad-row error taking priority.
	if len(sinkCalls) != 1 || sinkCalls[0] != 7 || sinkFirst[0] != "invalid datePosted" {
		t.Fatalf("sink got %v %q, want [7] %q", sinkCalls, sinkFirst, "invalid datePosted")
	}
	// CountBadRows sees Total=30 (every listed row, once, not doubled), Skipped=2, Held=5.
	if lc := count(); lc.Total != 30 || lc.Skipped != 2 || lc.Held != 5 || !lc.Used {
		t.Fatalf("CountBadRows = %+v, want Total=30 Skipped=2 Held=5 Used=true", lc)
	}
	st := res.Stats(len(rows), pl.Deferred, pl.Prefiltered)
	want := DetailStats{Listed: 30, Refreshed: 18, Deferred: 5, Held: 5, Bad: 2}
	if st != want {
		t.Fatalf("Stats = %+v, want %+v", st, want)
	}
}

func TestDetailStepBadRowBoundsAgainstFetchedNotListedRows(t *testing.T) {
	errBad := errors.New("empty title")
	isBad := func(err error) bool { return errors.Is(err, errBad) }

	// 100 listed rows, 90 reused, 10 fetched: MaxGone(10) = 1 (not MaxGone(100) = 10).
	var sinkCalls []int
	ctx := WithBadRowSink(context.Background(), func(_ sources.Board, skipped int, _ string) {
		sinkCalls = append(sinkCalls, skipped)
	})
	ctx, count := CountBadRows(ctx)

	d, _ := stepOf(100, 10, 0, map[int]error{0: errBad})
	d.BadRow = isBad
	res, err := d.Run(ctx)
	if err != nil || res.Bad != 1 || res.Fetched != 9 || res.Reused != 90 {
		t.Fatalf("1 bad of 10 fetched: res=%+v err=%v", res, err)
	}
	if len(sinkCalls) != 1 || sinkCalls[0] != 1 {
		t.Fatalf("sink got %v, want [1]", sinkCalls)
	}
	// The step's own bound is on the 10 fetched, but the listing's counter
	// holds all 100 listed rows: the run's combined allowance is out of those.
	if lc := count(); lc.Total != 100 || lc.Skipped != 1 || !lc.Used {
		t.Fatalf("CountBadRows = %+v, want Total=100 Skipped=1 Used=true", lc)
	}

	// 2 bad of 10 fetched exceeds MaxGone(10) = 1 and must fail the board.
	sinkCalls = nil
	d, _ = stepOf(100, 10, 0, map[int]error{0: errBad, 1: errBad})
	d.BadRow = isBad
	_, err = d.Run(WithBadRowSink(context.Background(), func(_ sources.Board, skipped int, _ string) {
		sinkCalls = append(sinkCalls, skipped)
	}))
	if !errors.Is(err, errBad) || !strings.HasPrefix(err.Error(), "row 1: ") || len(sinkCalls) != 0 {
		t.Fatalf("2 bad of 10 fetched: err=%v sink=%v", err, sinkCalls)
	}
}

func TestDetailStepBadRowFailsWhenAllFetchedRowsAreBadWithNothingReused(t *testing.T) {
	errBad := errors.New("empty title")
	isBad := func(err error) bool { return errors.Is(err, errBad) }

	// Single fetched row, nothing reused: bad row must fail the board and report nothing.
	var sinkCalls []int
	d, _ := stepOf(1, 1, 0, map[int]error{0: errBad})
	d.BadRow = isBad
	res, err := d.Run(WithBadRowSink(context.Background(), func(_ sources.Board, skipped int, _ string) {
		sinkCalls = append(sinkCalls, skipped)
	}))
	if !errors.Is(err, errBad) || !strings.HasPrefix(err.Error(), "row 0: ") || res.Bad != 1 || len(sinkCalls) != 0 {
		t.Fatalf("single bad row with nothing reused: res=%+v err=%v sink=%v", res, err, sinkCalls)
	}

	// Single fetched bad row beside a reused posting succeeds and reports 1 bad row.
	sinkCalls = nil
	d, _ = stepOf(2, 1, 0, map[int]error{0: errBad})
	d.BadRow = isBad
	res, err = d.Run(WithBadRowSink(context.Background(), func(_ sources.Board, skipped int, _ string) {
		sinkCalls = append(sinkCalls, skipped)
	}))
	if err != nil || res.Bad != 1 || res.Reused != 1 || len(sinkCalls) != 1 || sinkCalls[0] != 1 {
		t.Fatalf("single bad row beside reused: res=%+v err=%v sink=%v", res, err, sinkCalls)
	}
}

func TestDetailStepMixedGoneAndBadRowWithNothingReusedFails(t *testing.T) {
	errBad := errors.New("empty title")
	isBad := func(err error) bool { return errors.Is(err, errBad) }

	// 2 fetched rows, 0 reused: 1 gone + 1 bad -> neither exceeds MaxGone(2)=1,
	// but nothing was answered or reused, so the board must fail with ErrNothingAnswered.
	var sinkCalls []int
	d, _ := stepOf(2, 2, 0, map[int]error{0: errRowGone, 1: errBad})
	d.BadRow = isBad
	d.DoneErr = func(err error) error { return fmt.Errorf("board: %w", err) }
	res, err := d.Run(WithBadRowSink(context.Background(), func(_ sources.Board, skipped int, _ string) {
		sinkCalls = append(sinkCalls, skipped)
	}))
	if !errors.Is(err, ErrNothingAnswered) || !strings.HasPrefix(err.Error(), "board: ") || res.Gone != 1 || res.Bad != 1 || len(sinkCalls) != 0 {
		t.Fatalf("mixed gone+bad with nothing reused: res=%+v err=%v sink=%v", res, err, sinkCalls)
	}

	// Same mix beside a reused posting succeeds and reports the bad row.
	sinkCalls = nil
	d, _ = stepOf(3, 2, 0, map[int]error{0: errRowGone, 1: errBad})
	d.BadRow = isBad
	res, err = d.Run(WithBadRowSink(context.Background(), func(_ sources.Board, skipped int, _ string) {
		sinkCalls = append(sinkCalls, skipped)
	}))
	if err != nil || res.Gone != 1 || res.Bad != 1 || res.Reused != 1 || len(sinkCalls) != 1 || sinkCalls[0] != 1 {
		t.Fatalf("mixed gone+bad beside reused: res=%+v err=%v sink=%v", res, err, sinkCalls)
	}
}

func TestDetailStepBadRowSucceedsWhenRateLimitKeepsStoredRows(t *testing.T) {
	errBad := errors.New("empty title")
	isBad := func(err error) bool { return errors.Is(err, errBad) }

	// 2 fetched rows (1 new, 1 stored refresh), 0 reused: row 0 is bad, row 1 is
	// rate limited and kept as stored (cutStored=1). The board must succeed with
	// the stored posting and report the bad row.
	var sinkCalls []int
	d, _ := stepOf(2, 1, 1, map[int]error{0: errBad, 1: ErrRateLimited})
	d.BadRow = isBad
	res, err := d.Run(WithBadRowSink(context.Background(), func(_ sources.Board, skipped int, _ string) {
		sinkCalls = append(sinkCalls, skipped)
	}))
	if err != nil {
		t.Fatalf("bad row + rate-limit cutStored failed: %v", err)
	}
	if res.Bad != 1 || res.Unanswered != 1 || len(Postings(res.Slots)) != 1 || res.Slots[1].Key != "stored-1" {
		t.Fatalf("res=%+v slots=%s", res, keysOf(res.Slots))
	}
	if len(sinkCalls) != 1 || sinkCalls[0] != 1 {
		t.Fatalf("sink got %v, want [1]", sinkCalls)
	}
}

func TestDetailStepZeroFetchStillReportsHeldRows(t *testing.T) {
	rows := []DetailRow{
		{ID: "u0", Stored: true, Unusable: true},
		{ID: "u1", Stored: true, Unusable: true},
	}
	pl := PlanDetails(rows, 100, 0)
	if len(pl.Fetch) != 0 || len(pl.Held) != 2 {
		t.Fatalf("unexpected plan: %+v", pl)
	}
	var sinkCalls []int
	ctx := WithBadRowSink(context.Background(), func(_ sources.Board, skipped int, _ string) {
		sinkCalls = append(sinkCalls, skipped)
	})
	res, err := DetailStep{
		Rows: len(rows), Plan: pl, CanDefer: true,
		Fetch: func(context.Context, int) (*posting.Posting, error) {
			t.Fatal("Fetch must not be called when Plan.Fetch is empty")
			return nil, nil
		},
		Reuse: func(i int) posting.Posting { return posting.Posting{Key: posting.Key(fmt.Sprintf("s-%d", i))} },
	}.Run(ctx)
	if err != nil || res.Held != 2 || len(sinkCalls) != 1 || sinkCalls[0] != 2 {
		t.Fatalf("zero-fetch held: res=%+v err=%v sink=%v", res, err, sinkCalls)
	}
}

// The run bounds the rows a detail step skipped and the rows it skips later
// (cmd/vani storableListing) together, out of the counter's total. That total
// must be every listed row, not only the fetched ones: with 20 listed, 17
// reused and 3 fetched of which 1 is bad, the step hands back 19 postings and
// the combined allowance is MaxGone(20)=2, so one more unstorable row still
// fits. Counting only the 3 fetched made it MaxGone(19)=1 and failed the board.
func TestDetailStepCounterTotalsEveryListedRow(t *testing.T) {
	errBad := errors.New("empty title")
	ctx := WithBadRowSink(context.Background(), func(sources.Board, int, string) {})
	ctx, count := CountBadRows(ctx)
	d, _ := stepOf(20, 3, 0, map[int]error{1: errBad})
	d.BadRow = func(err error) bool { return errors.Is(err, errBad) }
	res, err := d.Run(ctx)
	if err != nil || res.Bad != 1 || res.Reused != 17 || res.Fetched != 2 {
		t.Fatalf("res=%+v err=%v, want Bad=1 Reused=17 Fetched=2", res, err)
	}
	lc := count()
	if lc.Total != 20 || lc.Skipped != 1 {
		t.Fatalf("CountBadRows = %+v, want Total=20 (every listed row) Skipped=1", lc)
	}
	listed := len(Postings(res.Slots))
	if got := MaxGone(max(lc.Total, listed+lc.Skipped)); got != 2 {
		t.Fatalf("combined allowance = MaxGone(%d) = %d, want MaxGone(20) = 2", max(lc.Total, listed+lc.Skipped), got)
	}

	// Without a counter on ctx the step runs as before.
	d, _ = stepOf(20, 3, 0, nil)
	if res, err := d.Run(context.Background()); err != nil || res.Fetched != 3 || res.Reused != 17 {
		t.Fatalf("no counter: res=%+v err=%v", res, err)
	}
}

func TestDetailStepSharedBadRowsAvoidsDoubleCountAndReportsOnce(t *testing.T) {
	errSearch := errors.New("search empty title")
	errDetail := errors.New("detail missing description")
	isBad := func(err error) bool { return errors.Is(err, errDetail) }
	board := sources.Board{ATS: posting.Dice, Token: "ml"}

	var sinkCalls []int
	var sinkFirst []string
	ctx := WithBadRowSink(context.Background(), func(_ sources.Board, skipped int, first string) {
		sinkCalls = append(sinkCalls, skipped)
		sinkFirst = append(sinkFirst, first)
	})
	ctx, count := CountBadRows(ctx)

	// Search saw 100 rows and skipped 6 bad rows; 94 surviving rows reach DetailStep.
	bad := NewRows(ctx, board, 0)
	bad.Add(100)
	for range 6 {
		if err := bad.Bad(errSearch); err != nil {
			t.Fatalf("search bad row: %v", err)
		}
	}

	// 4 bad detail rows: combined 10 <= MaxGone(100)=10 and detail 4 <= MaxGone(94)=9.
	d, _ := stepOf(94, 94, 0, map[int]error{0: errDetail, 1: errDetail, 2: errDetail, 3: errDetail})
	d.Board = board
	d.BadRows = bad
	d.BadRow = isBad
	res, err := d.Run(ctx)
	if err != nil {
		t.Fatalf("shared bad rows within bound: %v", err)
	}
	if res.Bad != 4 || res.Fetched != 90 {
		t.Fatalf("res = %+v, want Bad=4 Fetched=90", res)
	}
	// Run must leave Done to the caller when BadRows is shared.
	if len(sinkCalls) != 0 {
		t.Fatalf("Run called sink prematurely: %v", sinkCalls)
	}
	// CountBadRows must not double-count the 94 surviving rows.
	if lc := count(); lc.Total != 100 || lc.Skipped != 10 || lc.Held != 0 || !lc.Used {
		t.Fatalf("CountBadRows = %+v, want Total=100 Skipped=10 Held=0 Used=true", lc)
	}
	if err := bad.Done(); err != nil {
		t.Fatalf("bad.Done: %v", err)
	}
	if len(sinkCalls) != 1 || sinkCalls[0] != 10 || sinkFirst[0] != errSearch.Error() {
		t.Fatalf("sink got %v %q, want [10] %q", sinkCalls, sinkFirst, errSearch.Error())
	}
}

func TestDetailStepSharedBadRowsEnforcesCombinedAndDetailBounds(t *testing.T) {
	errSearch := errors.New("search empty title")
	errDetail := errors.New("detail missing description")
	isBad := func(err error) bool { return errors.Is(err, errDetail) }
	board := sources.Board{ATS: posting.Dice, Token: "ml"}

	// Combined search (6) + detail (5) = 11 > MaxGone(100)=10 must fail even
	// though 5 <= MaxGone(94)=9, and report nothing to BadRowSink.
	var sinkCalls []int
	ctx := WithBadRowSink(context.Background(), func(_ sources.Board, skipped int, _ string) {
		sinkCalls = append(sinkCalls, skipped)
	})
	ctx, count := CountBadRows(ctx)
	bad := NewRows(ctx, board, 100)
	for range 6 {
		if err := bad.Bad(errSearch); err != nil {
			t.Fatalf("search bad row: %v", err)
		}
	}
	d, _ := stepOf(94, 94, 0, map[int]error{0: errDetail, 1: errDetail, 2: errDetail, 3: errDetail, 4: errDetail})
	d.Board = board
	d.BadRows = bad
	d.BadRow = isBad
	_, err := d.Run(ctx)
	if !errors.Is(err, errDetail) || !strings.HasPrefix(err.Error(), "row 4: ") || len(sinkCalls) != 0 {
		t.Fatalf("over combined bound: err=%v sink=%v", err, sinkCalls)
	}
	if lc := count(); lc.Total != 100 {
		t.Fatalf("CountBadRows.Total = %d, want 100", lc.Total)
	}

	// Detail-only bound: 100 search rows (0 bad), 90 reused, 10 fetched.
	// 2 bad detail rows <= MaxGone(100)=10, but > MaxGone(10)=1 -> must fail
	// and report nothing to BadRowSink.
	sinkCalls = nil
	ctx = WithBadRowSink(context.Background(), func(_ sources.Board, skipped int, _ string) {
		sinkCalls = append(sinkCalls, skipped)
	})
	bad = NewRows(ctx, board, 100)
	d, _ = stepOf(100, 10, 0, map[int]error{0: errDetail, 1: errDetail})
	d.Board = board
	d.BadRows = bad
	d.BadRow = isBad
	_, err = d.Run(ctx)
	if !errors.Is(err, errDetail) || !strings.HasPrefix(err.Error(), "row 1: ") || len(sinkCalls) != 0 {
		t.Fatalf("over detail bound: err=%v sink=%v", err, sinkCalls)
	}

	// Without a BadRowSink, shared BadRows still fails fast on bad rows and
	// refuses held rows with ErrCannotHold.
	badNoSink := NewRows(context.Background(), board, 100)
	d, _ = stepOf(10, 10, 0, map[int]error{2: errDetail})
	d.Board = board
	d.BadRows = badNoSink
	d.BadRow = isBad
	res, err := d.Run(context.Background())
	if !errors.Is(err, errDetail) || res.Bad != 0 {
		t.Fatalf("without sink: res=%+v err=%v", res, err)
	}
	rows := []DetailRow{{ID: "u0", Stored: true, Unusable: true}}
	pl := PlanDetails(rows, 100, 0)
	_, err = DetailStep{
		Board: board, Rows: len(rows), Plan: pl, CanDefer: true, BadRows: badNoSink,
		Fetch: func(context.Context, int) (*posting.Posting, error) { return nil, nil },
		Reuse: func(int) posting.Posting { return posting.Posting{} },
	}.Run(context.Background())
	if !errors.Is(err, ErrCannotHold) {
		t.Fatalf("held without sink: err=%v, want ErrCannotHold", err)
	}

	// Held rows on a shared BadRows counter are recorded on BadRows and reported
	// once when the caller calls Done, without doubling CountBadRows.Total.
	sinkCalls = nil
	ctx = WithBadRowSink(context.Background(), func(_ sources.Board, skipped int, _ string) {
		sinkCalls = append(sinkCalls, skipped)
	})
	ctx, count = CountBadRows(ctx)
	badHeld := NewRows(ctx, board, 1)
	res, err = DetailStep{
		Board: board, Rows: len(rows), Plan: pl, CanDefer: true, BadRows: badHeld,
		Fetch: func(context.Context, int) (*posting.Posting, error) { return nil, nil },
		Reuse: func(int) posting.Posting { return posting.Posting{} },
	}.Run(ctx)
	if err != nil || res.Held != 1 || len(sinkCalls) != 0 {
		t.Fatalf("held with shared BadRows: res=%+v err=%v sink=%v", res, err, sinkCalls)
	}
	if lc := count(); lc.Total != 1 || lc.Held != 1 {
		t.Fatalf("CountBadRows = %+v, want Total=1 Held=1", lc)
	}
	if err := badHeld.Done(); err != nil {
		t.Fatalf("badHeld.Done: %v", err)
	}
	if len(sinkCalls) != 1 || sinkCalls[0] != 1 {
		t.Fatalf("sink got %v, want [1]", sinkCalls)
	}
}
