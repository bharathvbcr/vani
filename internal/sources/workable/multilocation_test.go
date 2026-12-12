package workable

import (
	"context"
	"strings"
	"testing"

	"github.com/bharathvbcr/Vani/internal/posting"
	"github.com/bharathvbcr/Vani/internal/sources"
	"github.com/bharathvbcr/Vani/internal/sources/srctest"
)

// atPlace is job(id) listed at another country, as the widget repeats a job
// once per location (raydar, runware and weekday-1, 2026-12-03).
func atPlace(id, country string) string {
	return strings.Replace(job(id), `"country":"France"`, `"country":"`+country+`"`, 1)
}

func multiLocationReplies(rows ...string) map[string]srctest.Reply {
	r := replies("ABC", "DEF")
	r[listURL] = srctest.Reply{Status: 200, Body: []byte(widget(strings.Join(rows, ",")))}
	return r
}

// A job the widget lists at three places is one job: listed once, read with one
// detail request. It failed its board as a duplicate shortcode for eight days.
func TestMultiLocationJobIsListedOnce(t *testing.T) {
	s, d := newSource(multiLocationReplies(job("ABC"), atPlace("ABC", "United States"), atPlace("ABC", "Germany"), job("DEF")))
	got, err := s.List(context.Background(), board)
	if err != nil {
		t.Fatalf("a multi-location job failed the board: %v", err)
	}
	if len(got) != 2 {
		t.Fatalf("%d postings, want 2 (one per job)", len(got))
	}
	if n := w4cDetailRequests(d); n != 2 {
		t.Fatalf("%d detail requests, want one per job", n)
	}
	wantLoc := "Paris, Île-de-France, France; List city, United States; List city, Germany"
	if got[0].Location != wantLoc {
		t.Fatalf("got location %q, want %q", got[0].Location, wantLoc)
	}
}

// A job is prefiltered only when every place it is listed at is: one wanted
// place keeps it.
func TestMultiLocationJobIsDroppedOnlyWhenEveryPlaceIs(t *testing.T) {
	var st Stats
	_, d := newSource(multiLocationReplies(job("ABC"), atPlace("ABC", "United States"), job("DEF")))
	got, err := w4cBounded(d, Options{
		Stored:     w4cNone,
		DropListed: func(p posting.Posting) bool { return strings.Contains(p.Location, "France") },
		Report:     func(_ sources.Board, x Stats) { st = x },
	}).List(context.Background(), board)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || st.Listed != 2 || st.Prefiltered != 1 || st.Fetched != 1 {
		t.Fatalf("%d postings, stats %+v: ABC (France and the US) must be kept, DEF (France only) dropped", len(got), st)
	}
	if !strings.HasSuffix(string(got[0].Key), ":abc") && !strings.HasSuffix(string(got[0].Key), ":ABC") {
		t.Fatalf("kept %s, want ABC", got[0].Key)
	}
	wantLoc := "Paris, Île-de-France, France; List city, United States"
	if got[0].Location != wantLoc {
		t.Fatalf("got location %q, want %q", got[0].Location, wantLoc)
	}
}

// Two rows under one shortcode that differ in more than the place are two
// different jobs: the board still fails rather than list one of them.
func TestRepeatedShortcodeNamingADifferentJobFails(t *testing.T) {
	other := strings.Replace(job("ABC"), `"title":"List ABC"`, `"title":"Another job"`, 1)
	s, _ := newSource(multiLocationReplies(job("ABC"), other))
	got, err := s.List(context.Background(), board)
	if err == nil || !strings.Contains(err.Error(), "names a different job") {
		t.Fatalf("got %d postings, err %v; want the board to fail", len(got), err)
	}
}
