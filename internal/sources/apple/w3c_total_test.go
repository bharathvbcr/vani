package apple

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/bharathvbcr/Vani/internal/sources/srcutil"
)

func w3cRows(n int) [][3]string {
	var rows [][3]string
	for i := 0; i < n; i++ {
		id := fmt.Sprint(400000000 + i)
		rows = append(rows, [3]string{id, "0001", "role-" + id})
	}
	return rows
}

// A reported count below the distinct rows served on page 1 is not trusted to
// end the walk: before the fix len(jobNumbers) >= count returned page 1 with
// nil error and aged postings on later pages as absent.
func TestW3cTotalBelowRowsFailsTheBoard(t *testing.T) {
	rows := w3cRows(20)
	for _, count := range []int{0, 1, 10, 19} {
		t.Run(fmt.Sprint(count), func(t *testing.T) {
			s, d := newSource(map[string]string{
				pageURL("x", nil, 1): searchPage(fmt.Sprint(count), rows...),
			})
			got, err := s.List(context.Background(), board("x"))
			if err == nil {
				t.Fatalf("listed %d postings of a search that counts %d and serves %d rows on page 1", len(got), count, len(rows))
			}
			if !errors.Is(err, srcutil.ErrTotalBelowRows) || !errors.Is(err, ErrShape) {
				t.Errorf("err %v, want ErrShape wrapping ErrTotalBelowRows", err)
			}
			if got != nil {
				t.Errorf("a failed board returned %d postings", len(got))
			}
			if len(d.URLs()) != 1 {
				t.Errorf("took %d requests, want 1", len(d.URLs()))
			}
		})
	}
}

// A count below the distinct job numbers still fails the board when job
// numbers repeat on page 1: 4 raw rows with 3 distinct job numbers under count 2.
func TestW3c2TotalBelowDistinctFailsTheBoard(t *testing.T) {
	r := w3cRows(3)
	s, _ := newSource(map[string]string{
		pageURL("x", nil, 1): searchPage("2", r[0], r[0], r[1], r[2]),
	})
	got, err := s.List(context.Background(), board("x"))
	if err == nil {
		t.Fatalf("listed %d postings of a search that counts 2 and served 3 distinct", len(got))
	}
	if !errors.Is(err, srcutil.ErrTotalBelowRows) || !errors.Is(err, ErrShape) {
		t.Errorf("err %v, want ErrShape wrapping ErrTotalBelowRows", err)
	}
	if got != nil {
		t.Errorf("a failed board returned %d postings", len(got))
	}
}

// Repeated job numbers on page 1 do not fail when distinct job numbers do not
// exceed count.
func TestW3c2RepeatedJobNumbersWithinCountSucceed(t *testing.T) {
	jd := fixture(t)
	r := w3cRows(3)
	pages := map[string]string{
		pageURL("x", nil, 1): searchPage("3", r[0], r[0], r[1], r[1], r[2]),
	}
	for _, row := range r {
		pages[detailURL(row[0], row[1], row[2])] = detailsPage(t, with(jd, "positionId", row[0], "jobNumber", row[0]+"-"+row[1], "postingTitle", "Role "+row[0]))
	}
	s, d := newSource(pages)
	got, err := s.List(context.Background(), board("x"))
	if err != nil || len(got) != 3 {
		t.Fatalf("got %d postings, err %v; want 3 postings", len(got), err)
	}
	searchReqs := 0
	for _, u := range d.URLs() {
		if u == pageURL("x", nil, 1) {
			searchReqs++
		}
	}
	if searchReqs != 1 {
		t.Errorf("took %d search requests, want 1", searchReqs)
	}
}

// Zero count with zero rows remains an honest empty listing, and counts at or
// above distinct first-page rows page to completion.
func TestW3cTotalAtOrAboveRows(t *testing.T) {
	jd := fixture(t)
	for _, n := range []int{0, 20, 25} {
		t.Run(fmt.Sprint(n), func(t *testing.T) {
			rows := w3cRows(n)
			pages := map[string]string{}
			for _, row := range rows {
				pages[detailURL(row[0], row[1], row[2])] = detailsPage(t, with(jd, "positionId", row[0], "jobNumber", row[0]+"-"+row[1], "postingTitle", "Role "+row[0]))
			}
			if n <= 20 {
				pages[pageURL("x", nil, 1)] = searchPage(fmt.Sprint(n), rows...)
			} else {
				pages[pageURL("x", nil, 1)] = searchPage(fmt.Sprint(n), rows[:20]...)
				pages[pageURL("x", nil, 2)] = searchPage(fmt.Sprint(n), rows[20:]...)
			}
			s, _ := newSource(pages)
			got, err := s.List(context.Background(), board("x"))
			if err != nil || len(got) != n {
				t.Errorf("%d rows: got %d, err %v", n, len(got), err)
			}
		})
	}
}
