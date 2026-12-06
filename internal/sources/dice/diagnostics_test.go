package dice

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"testing"

	"github.com/bharathvbcr/Vani/internal/sources"
)

// listStats runs one List over f and returns what it returned and reported.
func listStats(t *testing.T, f *fake, terms ...string) ([]string, Stats, error) {
	t.Helper()
	var st Stats
	got, err := src(f.doer(), &Options{Report: func(_ sources.Board, x Stats) { st = x }}).List(context.Background(), diceBoard(terms...))
	var urls []string
	for _, p := range got {
		urls = append(urls, string(p.Key))
	}
	return urls, st, err
}

func TestDiagnosticsWholeWalkReportsZeros(t *testing.T) {
	f := newFake(t, map[string][]string{"ml": guids(0, 250)})
	got, st, err := listStats(t, f, "ml")
	if err != nil || len(got) != 250 {
		t.Fatalf("got %d postings, %v", len(got), err)
	}
	if st.Read != 250 || st.Matched != 250 || st.Tolerated != 0 || st.Repeated != 0 || st.ShortSearches != 0 || st.Searches != nil {
		t.Fatalf("stats %+v; want read 250 and no shortfall", st)
	}
}

// A walk that ends within the hundredth allowance returns what it always did
// and says how short it was.
func TestDiagnosticsToleratedWalkReturnsTheSamePostings(t *testing.T) {
	f := newFake(t, map[string][]string{"ml": guids(0, 199)})
	f.total = func(string, int) int { return 200 }
	f.pages = func(string, int) int { return 2 }
	got, st, err := listStats(t, f, "ml")
	if err != nil || len(got) != 199 || st.Listed != 199 {
		t.Fatalf("got %d postings, listed %d, %v", len(got), st.Listed, err)
	}
	if st.Read != 199 || st.Matched != 200 || st.Tolerated != 1 || st.ShortSearches != 1 || st.Repeated != 0 {
		t.Fatalf("stats %+v", st)
	}
	if want := []SearchNote{{Term: "ml", Counted: 200, Read: 199, Tolerated: 1}}; !reflect.DeepEqual(st.Searches, want) {
		t.Fatalf("searches %+v, want %+v", st.Searches, want)
	}
}

func TestDiagnosticsRepeatedGuidOnALaterPage(t *testing.T) {
	rows := append(append(guids(0, 100), guidOf(5)), guids(100, 150)...) // page 2 opens with a row page 1 served
	f := newFake(t, map[string][]string{"ml": rows})
	got, st, err := listStats(t, f, "ml")
	if err != nil || len(got) != 150 {
		t.Fatalf("got %d postings, %v", len(got), err)
	}
	if st.Repeated != 1 || st.Read != 150 || st.Tolerated != 1 || st.Matched != 151 {
		t.Fatalf("stats %+v", st)
	}
	if want := []SearchNote{{Term: "ml", Counted: 151, Read: 150, Tolerated: 1, Repeated: 1}}; !reflect.DeepEqual(st.Searches, want) {
		t.Fatalf("searches %+v, want %+v", st.Searches, want)
	}
}

// A repeat that the walk then makes up for (a later page serves the missing
// row) is Repeated without being short.
func TestDiagnosticsRepeatedButWholeIsNotShort(t *testing.T) {
	rows := append(append(guids(0, 100), guidOf(5)), guids(100, 151)...) // 152 served, 151 distinct
	f := newFake(t, map[string][]string{"ml": rows})
	f.total = func(string, int) int { return 151 }
	got, st, err := listStats(t, f, "ml")
	if err != nil || len(got) != 151 {
		t.Fatalf("got %d postings, %v", len(got), err)
	}
	if st.Repeated != 1 || st.Read != 151 || st.Tolerated != 0 || st.ShortSearches != 0 {
		t.Fatalf("stats %+v", st)
	}
	if len(st.Searches) != 1 || st.Searches[0].Tolerated != 0 || st.Searches[0].Repeated != 1 {
		t.Fatalf("searches %+v", st.Searches)
	}
}

// A search that counts nothing and serves nothing reads zero and is not short.
func TestDiagnosticsTotalZero(t *testing.T) {
	f := newFake(t, map[string][]string{"ml": nil})
	got, st, err := listStats(t, f, "ml")
	if err != nil || len(got) != 0 {
		t.Fatalf("got %d postings, %v", len(got), err)
	}
	if st.Read != 0 || st.Matched != 0 || st.Tolerated != 0 || st.Repeated != 0 || st.ShortSearches != 0 || st.Searches != nil {
		t.Fatalf("stats %+v", st)
	}
}

// A total below the rows page 1 served is still ErrShape, as before.
func TestDiagnosticsTotalBelowRowsRead(t *testing.T) {
	f := newFake(t, map[string][]string{"ml": guids(0, 50)})
	f.total = func(string, int) int { return 10 }
	if _, _, err := listStats(t, f, "ml"); !errors.Is(err, ErrShape) {
		t.Fatalf("err = %v, want ErrShape", err)
	}
}

// A later page reporting a smaller total does not lower page 1's count: the
// search is judged by page 1's 150 and read to it.
func TestDiagnosticsLaterPageSmallerTotalKeepsPage1Count(t *testing.T) {
	f := newFake(t, map[string][]string{"ml": guids(0, 150)})
	f.search = func(args map[string]any) (answer, bool) {
		if int(args["page_number"].(float64)) < 2 {
			return answer{}, false
		}
		a := f.searchAnswer(args)
		a.sc.(map[string]any)["metadata"].(map[string]any)["total"] = 10
		return a, true
	}
	got, st, err := listStats(t, f, "ml")
	if err != nil || len(got) != 150 {
		t.Fatalf("got %d postings, %v", len(got), err)
	}
	if st.Matched != 150 || st.Read != 150 || st.Tolerated != 0 || st.ShortSearches != 0 {
		t.Fatalf("stats %+v", st)
	}
	// The same shrinking total with rows missing is still incomplete, and the
	// failed board reports nothing.
	f2 := newFake(t, map[string][]string{"ml": guids(0, 150)})
	f2.total = func(string, int) int { return 300 }
	f2.pages = func(string, int) int { return 2 }
	if _, _, err := listStats(t, f2, "ml"); !errors.Is(err, errIncomplete) {
		t.Fatalf("err = %v, want errIncomplete", err)
	}
}

// Every short search counts; only the first MaxSearchNotes are named.
func TestDiagnosticsSearchNotesAreBounded(t *testing.T) {
	jobs := map[string][]string{}
	var terms []string
	for i := range 5 {
		term := fmt.Sprintf("t%d", i)
		terms = append(terms, term)
		jobs[term] = guids(i*1000, i*1000+99)
	}
	f := newFake(t, jobs)
	f.total = func(string, int) int { return 100 }
	got, st, err := listStats(t, f, terms...)
	if err != nil || len(got) != 495 {
		t.Fatalf("got %d postings, %v", len(got), err)
	}
	if st.ShortSearches != 5 || st.Tolerated != 5 || st.Read != 495 || len(st.Searches) != MaxSearchNotes {
		t.Fatalf("stats %+v", st)
	}
	if st.Searches[0].Term != "t0" || st.Searches[MaxSearchNotes-1].Term != "t2" {
		t.Fatalf("searches %+v", st.Searches)
	}
}
