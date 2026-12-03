package main

import (
	"strings"
	"testing"
	"time"
)

// A board whose details go unanswered on every good read (its detail host keeps
// rate limiting, so new rows are left for later run after run) still reads; the
// streak is what keeps that from looking healthy.
func TestUnansweredStreakOpensHoldsAndCloses(t *testing.T) {
	b := wdBoard("nvidia/Site")
	open := bhNow.Add(-3 * 24 * time.Hour)
	r := trackBacklog(boardHealthRec{}, wdRead(b), boardFetch{Unanswered: 15}, bhNow)
	if !r.UnansweredSince.Equal(bhNow) {
		t.Fatalf("a read with unanswered details opened no streak: %v", r.UnansweredSince)
	}
	if r = trackBacklog(boardHealthRec{UnansweredSince: open}, wdRead(b), boardFetch{Unanswered: 2}, bhNow); !r.UnansweredSince.Equal(open) {
		t.Fatalf("a streak that goes on moved: %v", r.UnansweredSince)
	}
	if r = trackBacklog(boardHealthRec{UnansweredSince: open}, wdRead(b), boardFetch{}, bhNow); !r.UnansweredSince.IsZero() {
		t.Fatalf("a read with every detail answered kept the streak: %v", r.UnansweredSince)
	}
	if r = applyAttempt(boardHealthRec{UnansweredSince: open}, wdRead(b), bhNow, false); !r.UnansweredSince.Equal(open) {
		t.Fatalf("a good read's health record dropped the streak: %v", r.UnansweredSince)
	}
}

// Past boardStaleAfter the board is named in the attention line; under it, or
// with every detail answered this run, it is not.
func TestUnansweredStreakIsNamedPastTheStaleBound(t *testing.T) {
	long := bhNow.Add(-boardStaleAfter - time.Hour)
	short := bhNow.Add(-time.Hour)
	stuck := wdRead(wdBoard("nvidia/Site"))
	stuck.Unanswered, stuck.UnansweredSince = 15, &long
	fresh := wdRead(wdBoard("adobe/Site"))
	fresh.Unanswered, fresh.UnansweredSince = 3, &short
	healed := wdRead(wdBoard("intel/Site"))
	healed.UnansweredSince = &long
	got := boardAttentionLine(&boardsReport{Read: 3, Items: []boardReport{stuck, fresh, healed}}, bhNow, true)
	if !strings.Contains(got, "1 leaving detail requests unanswered") || !strings.Contains(got, "nvidia/Site") {
		t.Fatalf("attention line %q does not name the stuck board", got)
	}
	if strings.Contains(got, "adobe/Site") || strings.Contains(got, "intel/Site") {
		t.Fatalf("attention line %q names a board under the bound or with nothing unanswered", got)
	}
}
