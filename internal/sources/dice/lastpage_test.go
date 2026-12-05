package dice

import (
	"context"
	"errors"
	"testing"
)

// A last page that adds nothing (its rows shifted onto pages already read) is
// judged by the shortfall a last page may have, not failed as a shape change:
// Dice's board failed at 1398 of 1401 on 2026-12-03.
func TestEmptyLastPageWithinTheShortfallIsKept(t *testing.T) {
	f := newFake(t, map[string][]string{"ml": guids(0, 200)})
	f.total = func(string, int) int { return 201 }
	f.pages = func(string, int) int { return 3 }
	got, err := src(f.doer(), &Options{}).List(context.Background(), diceBoard("ml"))
	if err != nil || len(got) != 200 {
		t.Fatalf("got %d postings, %v; want the 200 read", len(got), err)
	}
}

// Short past the shortfall on the last page is still an incomplete listing, and
// a page before the last that adds nothing is still the paging failing.
func TestEmptyPagesOutsideTheShortfallStillFail(t *testing.T) {
	f := newFake(t, map[string][]string{"ml": guids(0, 200)})
	f.total = func(string, int) int { return 260 }
	f.pages = func(string, int) int { return 3 }
	if _, err := src(f.doer(), &Options{}).List(context.Background(), diceBoard("ml")); !errors.Is(err, errIncomplete) {
		t.Fatalf("60 short on the last page: err = %v, want errIncomplete", err)
	}
	f2 := newFake(t, map[string][]string{"ml": guids(0, 200)})
	f2.total = func(string, int) int { return 400 }
	f2.pages = func(string, int) int { return 4 }
	if _, err := src(f2.doer(), &Options{}).List(context.Background(), diceBoard("ml")); !errors.Is(err, ErrShape) {
		t.Fatalf("an empty page before the last: err = %v, want ErrShape", err)
	}
}
