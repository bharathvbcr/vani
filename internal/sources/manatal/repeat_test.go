package manatal

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/bharathvbcr/Vani/internal/sources"
	"github.com/bharathvbcr/Vani/internal/sources/srctest"
	"github.com/bharathvbcr/Vani/internal/sources/srcutil"
)

const page2URL = "https://api.manatal.com/open/v3/career-page/performacentric/jobs/?page=2&page_size=100"

func row(hash, title string) string {
	return fmt.Sprintf(`{"hash":%q,"position_name":%q,"description":"Body"}`, hash, title)
}

func pageOf(count int, next bool, rows ...string) string {
	n := "null"
	if next {
		n = `"https://core.api.manatal.com/open/v3/career-page/performacentric/jobs/?page=2"`
	}
	return fmt.Sprintf(`{"count":%d,"next":%s,"results":[%s]}`, count, n, strings.Join(rows, ","))
}

type sink struct {
	n   []int
	why []string
}

func (s *sink) ctx() context.Context {
	return srcutil.WithBadRowSink(context.Background(), func(_ sources.Board, n int, first string) {
		s.n = append(s.n, n)
		s.why = append(s.why, first)
	})
}

// The live shape of talent-insider-7: the same row ends page 1 and starts page
// 2, and the count includes it. The repeat is dropped and held as a shortfall
// of one, so the board reads instead of failing as it did for eight days.
func TestRepeatedRowAcrossPagesIsDroppedAndHeld(t *testing.T) {
	d := srctest.New(map[string]srctest.Reply{
		page1URL: {Status: 200, Body: []byte(pageOf(4, true, row("A1", "One"), row("B2", "Two")))},
		page2URL: {Status: 200, Body: []byte(pageOf(4, false, row("B2", "Two"), row("C3", "Three")))},
	})
	var s sink
	got, err := New(d).List(s.ctx(), board())
	if err != nil {
		t.Fatalf("a repeated row failed the board: %v", err)
	}
	if len(got) != 3 {
		t.Fatalf("%d postings, want the 3 distinct ones", len(got))
	}
	if len(s.n) != 1 || s.n[0] != 1 || !strings.Contains(s.why[0], "sent twice") {
		t.Fatalf("sink got %v %q, want one shortfall of 1 naming the repeat", s.n, s.why)
	}
}

// Without a sink nothing can hold what a repeat may hide, so the board fails as
// before; two different postings under one key fail even with one.
func TestRepeatedKeyStillFailsWhereItCannotBeHeld(t *testing.T) {
	pages := func(second string) *srctest.Doer {
		return srctest.New(map[string]srctest.Reply{
			page1URL: {Status: 200, Body: []byte(pageOf(4, true, row("A1", "One"), row("B2", "Two")))},
			page2URL: {Status: 200, Body: []byte(pageOf(4, false, second, row("C3", "Three")))},
		})
	}
	if got, err := New(pages(row("B2", "Two"))).List(context.Background(), board()); err == nil || !strings.Contains(err.Error(), "share key") {
		t.Fatalf("no sink: got %d, %v; want the board to fail", len(got), err)
	}
	var s sink
	if got, err := New(pages(row("b2", "Another role"))).List(s.ctx(), board()); err == nil || !strings.Contains(err.Error(), "share key") {
		t.Fatalf("different postings: got %d, %v; want the board to fail", len(got), err)
	}
	if len(s.n) != 0 {
		t.Fatalf("a failed listing reported %v to the sink", s.n)
	}
}

// Repeats are bounded like bad rows: more than a tenth of the count is the
// paging failing, not a stray repeat.
func TestRepeatsPastTheBoundFail(t *testing.T) {
	d := srctest.New(map[string]srctest.Reply{
		page1URL: {Status: 200, Body: []byte(pageOf(6, true, row("A1", "One"), row("B2", "Two"), row("C3", "Three")))},
		page2URL: {Status: 200, Body: []byte(pageOf(6, false, row("A1", "One"), row("B2", "Two"), row("C3", "Three")))},
	})
	var s sink
	if got, err := New(d).List(s.ctx(), board()); err == nil {
		t.Fatalf("3 repeats of 6 rows read as %d postings", len(got))
	}
}

func TestBoundedDriftAndEmptyFinalPage(t *testing.T) {
	const page3URL = "https://api.manatal.com/open/v3/career-page/performacentric/jobs/?page=3&page_size=100"

	t.Run("1-row count increase raises floor and finishes cleanly", func(t *testing.T) {
		d := srctest.New(map[string]srctest.Reply{
			page1URL: {Status: 200, Body: []byte(pageOf(2, true, row("A1", "One")))},
			page2URL: {Status: 200, Body: []byte(pageOf(3, true, row("B2", "Two")))},
			page3URL: {Status: 200, Body: []byte(pageOf(3, false, row("C3", "Three")))},
		})
		var s sink
		got, err := New(d).List(s.ctx(), board())
		if err != nil || len(got) != 3 || len(s.n) != 0 {
			t.Fatalf("got %d postings, err=%v, sink=%v; want 3, nil, none", len(got), err, s.n)
		}
	})

	t.Run("1-row count decrease finishes and holds shortfall", func(t *testing.T) {
		d := srctest.New(map[string]srctest.Reply{
			page1URL: {Status: 200, Body: []byte(pageOf(3, true, row("A1", "One")))},
			page2URL: {Status: 200, Body: []byte(pageOf(2, false, row("B2", "Two")))},
		})
		var s sink
		got, err := New(d).List(s.ctx(), board())
		if err != nil || len(got) != 2 || len(s.n) != 1 || s.n[0] != 1 {
			t.Fatalf("got %d postings, err=%v, sink=%v; want 2, nil, [1]", len(got), err, s.n)
		}
	})

	t.Run("empty final page within shortfall succeeds and holds shortfall", func(t *testing.T) {
		d := srctest.New(map[string]srctest.Reply{
			page1URL: {Status: 200, Body: []byte(pageOf(3, true, row("A1", "One"), row("B2", "Two")))},
			page2URL: {Status: 200, Body: []byte(pageOf(2, false))},
		})
		var s sink
		got, err := New(d).List(s.ctx(), board())
		if err != nil || len(got) != 2 || len(s.n) != 1 || s.n[0] != 1 {
			t.Fatalf("got %d postings, err=%v, sink=%v; want 2, nil, [1]", len(got), err, s.n)
		}
	})

	t.Run("zero-growth final page within shortfall succeeds and holds repeat", func(t *testing.T) {
		d := srctest.New(map[string]srctest.Reply{
			page1URL: {Status: 200, Body: []byte(pageOf(3, true, row("A1", "One"), row("B2", "Two")))},
			page2URL: {Status: 200, Body: []byte(pageOf(3, false, row("B2", "Two")))},
		})
		var s sink
		got, err := New(d).List(s.ctx(), board())
		if err != nil || len(got) != 2 || len(s.n) != 1 || s.n[0] != 1 {
			t.Fatalf("got %d postings, err=%v, sink=%v; want 2, nil, [1]", len(got), err, s.n)
		}
	})

	t.Run("count drop past shortfall fails", func(t *testing.T) {
		d := srctest.New(map[string]srctest.Reply{
			page1URL: {Status: 200, Body: []byte(pageOf(10, true, row("A1", "One"), row("B2", "Two")))},
			page2URL: {Status: 200, Body: []byte(pageOf(4, false, row("C3", "Three"), row("D4", "Four")))},
		})
		if got, err := New(d).List(context.Background(), board()); err == nil || len(got) != 0 {
			t.Fatalf("got %d postings, err=%v; want error", len(got), err)
		}
	})
}
