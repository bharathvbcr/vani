package avature

import (
	"context"
	"encoding/json"
	"errors"
	"strconv"
	"testing"
	"time"

	"github.com/bharathvbcr/Vani/internal/posting"
	"github.com/bharathvbcr/Vani/internal/sources"
	"github.com/bharathvbcr/Vani/internal/sources/rowstest"
	"github.com/bharathvbcr/Vani/internal/sources/srctest"
	"github.com/bharathvbcr/Vani/internal/sources/srcutil"
)

func TestDetailBadRowIsolation(t *testing.T) {
	newBounded := func(f *fake) (*source, *[]Stats) {
		var reps []Stats
		s := NewWith(srctest.NewFunc(f.handle), Options{
			Stored: func(sources.Board) []posting.Posting { return nil },
			Report: func(_ sources.Board, st Stats) { reps = append(reps, st) },
			Wait:   noWait,
		})
		src := s.(*source)
		src.now = func() time.Time { return fixedNow }
		return src, &reps
	}

	makeFake := func(badIDs map[string]bool, transportErrID string) *fake {
		f := newFake(t, 10)
		f.detailFor = func(id string) (srctest.Reply, bool) {
			if id == transportErrID {
				return srctest.Reply{Err: errors.New("transport boom")}, true
			}
			if badIDs[id] {
				// Canonical URL carries a mismatched job ID.
				return ok(f.detailPage("99999")), true
			}
			return srctest.Reply{}, false
		}
		return f
	}

	t.Run("one bad row skipped with sink and reported in Stats.Bad", func(t *testing.T) {
		f := makeFake(map[string]bool{"14000": true}, "")
		src, reps := newBounded(f)
		var reported int
		ctx := srcutil.WithBadRowSink(context.Background(), func(_ sources.Board, n int, _ string) { reported += n })
		got, err := src.List(ctx, board())
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if len(got) != 9 {
			t.Fatalf("got %d postings, want 9", len(got))
		}
		if reported != 1 {
			t.Fatalf("sink reported %d bad rows, want 1", reported)
		}
		if len(*reps) != 1 || (*reps)[0].Bad != 1 {
			t.Fatalf("Stats = %+v, want Bad=1", *reps)
		}
	})

	t.Run("without sink bad row fails the board", func(t *testing.T) {
		f := makeFake(map[string]bool{"14000": true}, "")
		src, _ := newBounded(f)
		if _, err := src.List(context.Background(), board()); err == nil {
			t.Fatal("expected error without BadRowSink")
		}
	})

	t.Run("exceeding MaxGone fails the board even with sink", func(t *testing.T) {
		f := makeFake(map[string]bool{"14000": true, "14001": true}, "")
		src, _ := newBounded(f)
		var reported int
		ctx := srcutil.WithBadRowSink(context.Background(), func(_ sources.Board, n int, _ string) { reported += n })
		if _, err := src.List(ctx, board()); err == nil {
			t.Fatal("expected error when bad rows exceed MaxGone(10)=1")
		}
		if reported != 0 {
			t.Fatalf("sink should not fire on abort, got %d", reported)
		}
	})

	t.Run("transport error fails the board even with sink", func(t *testing.T) {
		f := makeFake(nil, "14000")
		src, _ := newBounded(f)
		var reported int
		ctx := srcutil.WithBadRowSink(context.Background(), func(_ sources.Board, n int, _ string) { reported += n })
		if _, err := src.List(ctx, board()); err == nil {
			t.Fatal("expected transport error to fail the board")
		}
		if reported != 0 {
			t.Fatalf("sink should not fire on transport error, got %d", reported)
		}
	})
}

func TestBadRows(t *testing.T) {
	emptyPage := listPage(`<article class="article article--result"><p>` + noJobs + `</p></article>`)
	rowstest.Check(t, rowstest.Case{
		List: func(ctx context.Context, payload string) ([]posting.Posting, error) {
			var cards []string
			if err := json.Unmarshal([]byte(payload), &cards); err != nil {
				t.Fatal(err)
			}
			f := newFake(t, 30)
			f.listAt = func(offset int) (srctest.Reply, bool) {
				if offset >= len(cards) {
					return ok(emptyPage), true
				}
				end := min(len(cards), offset+pageSize)
				return ok(listPage(cards[offset:end]...)), true
			}
			s := NewWith(srctest.NewFunc(f.handle), Options{Wait: noWait}).(*source)
			s.now = func() time.Time { return fixedNow }
			return s.List(ctx, board())
		},
		Payload: func(n int, bad map[int]string) string {
			cards := make([]string, n)
			for i := range n {
				if raw, ok := bad[i]; ok {
					cards[i] = raw
				} else {
					id := strconv.Itoa(14000 + i)
					cards[i] = card(id, "Role "+id, "New York")
				}
			}
			raw, _ := json.Marshal(cards)
			return string(raw)
		},
		BadRows: map[string]string{
			"no job link": `<article class="article article--result"><p>Broken card ` + rowstest.Index + `</p></article>`,
			"two job links": `<article class="article article--result">` +
				`<a href="https://` + host + `/careers/JobDetail/Role-A/9900` + rowstest.Index + `">Role A</a>` +
				`<a href="https://` + host + `/careers/JobDetail/Role-B/9910` + rowstest.Index + `">Role B</a></article>`,
			"no title link": `<article class="article article--result">` +
				`<a href="https://` + host + `/careers/JobDetail/Role-X/9920` + rowstest.Index + `">View role</a></article>`,
		},
	})
}

func TestCombinedListingAndDetailBadRowCap(t *testing.T) {
	emptyPage := listPage(`<article class="article article--result"><p>` + noJobs + `</p></article>`)
	build := func(detailBad int) *source {
		f := newFake(t, 20)
		cards := make([]string, 20)
		for i := range 20 {
			id := strconv.Itoa(14000 + i)
			if i == 0 {
				cards[i] = `<article class="article article--result"><p>Broken card</p></article>`
			} else {
				cards[i] = card(id, "Role "+id, "New York")
			}
		}
		f.listAt = func(offset int) (srctest.Reply, bool) {
			if offset >= len(cards) {
				return ok(emptyPage), true
			}
			end := min(len(cards), offset+pageSize)
			return ok(listPage(cards[offset:end]...)), true
		}
		badDetailIDs := map[string]bool{}
		for i := 1; i <= detailBad; i++ {
			badDetailIDs[strconv.Itoa(14000+i)] = true
		}
		f.detailFor = func(id string) (srctest.Reply, bool) {
			if badDetailIDs[id] {
				return ok(f.detailPage("99999")), true
			}
			return srctest.Reply{}, false
		}
		s := NewWith(srctest.NewFunc(f.handle), Options{Wait: noWait}).(*source)
		s.now = func() time.Time { return fixedNow }
		return s
	}

	t.Run("within combined cap reports single-counted total", func(t *testing.T) {
		var skipped int
		ctx := srcutil.WithBadRowSink(context.Background(), func(_ sources.Board, n int, _ string) { skipped += n })
		ctx, counted := srcutil.CountBadRows(ctx)
		got, err := build(1).List(ctx, board())
		if err != nil {
			t.Fatalf("unexpected error at 2/20 combined bad rows: %v", err)
		}
		if len(got) != 18 {
			t.Fatalf("len(got) = %d, want 18", len(got))
		}
		if skipped != 2 {
			t.Fatalf("sink skipped = %d, want 2", skipped)
		}
		if lc := counted(); lc != (srcutil.ListingCount{Total: 20, Skipped: 2, Used: true}) {
			t.Fatalf("CountBadRows = %+v, want {Total:20 Skipped:2 Used:true}", lc)
		}
	})

	t.Run("over combined cap fails closed with zero sink calls", func(t *testing.T) {
		var calls int
		ctx := srcutil.WithBadRowSink(context.Background(), func(sources.Board, int, string) { calls++ })
		ctx, counted := srcutil.CountBadRows(ctx)
		if _, err := build(2).List(ctx, board()); err == nil {
			t.Fatal("expected failure at 3/20 combined bad rows")
		}
		if calls != 0 {
			t.Fatalf("sink calls = %d, want 0", calls)
		}
		if lc := counted(); lc.Total != 20 {
			t.Fatalf("CountBadRows.Total = %d, want 20", lc.Total)
		}
	})
}
