package main

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/bharathvbcr/Vani/internal/posting"
)

// TestServeFindDoesNotBlockDuringSlowAdvance proves that stale-while-revalidate
// find requests answer immediately (including BodyFP and Hydrate) while a
// background refresh or concurrent view read is blocked inside Advance.
func TestServeFindDoesNotBlockDuringSlowAdvance(t *testing.T) {
	e, l := findFixture(t)
	s, res, clk := keptFindServer(t, e)
	const page = "https://boards.greenhouse.io/acme/jobs/1"

	// Prime the find view.
	if out := askServed(t, s, e, page, true); out.Job == nil {
		t.Fatalf("initial find: %+v", out)
	}

	// Append a new posting so the next Advance has work to fold.
	late := findCase{
		key: "gh:acme:slow-advance", company: "Acme",
		url: "https://boards.greenhouse.io/acme/jobs/slow-advance", desc: "Added during slow advance.",
	}
	if err := l.Append(context.Background(), findFixtureEvent(late, jobsT0)); err != nil {
		t.Fatal(err)
	}

	entered := make(chan struct{})
	release := make(chan struct{})
	var once sync.Once
	res.advanceHook = func() {
		once.Do(func() {
			close(entered)
			<-release
		})
	}

	// Trigger a background refresh by moving past findRefreshAfter (within findStaleMax).
	clk.add(findRefreshAfter + time.Second)
	if out := askServed(t, s, e, page, false); out.Job == nil {
		close(release)
		t.Fatalf("trigger find: %+v", out)
	}

	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		close(release)
		t.Fatal("background refresh never entered advanceHook")
	}

	// While Advance is blocked in flight, concurrent finds must answer immediately.
	findDone := make(chan jobFindJSON, 1)
	go func() {
		findDone <- askServed(t, s, e, page, false)
	}()

	select {
	case out := <-findDone:
		if out.Job == nil || out.Job.Key != posting.Key("gh:acme:1") {
			close(release)
			t.Fatalf("find during slow Advance: %+v", out)
		}
	case <-time.After(2 * time.Second):
		close(release)
		t.Fatal("stale-while-revalidate find blocked while Advance was in progress")
	}

	close(release)
	settle(res)

	// After the refresh completes, the newly appended posting is found.
	if out := askServed(t, s, e, late.url, true); out.Job == nil || out.Job.Key != posting.Key(late.key) {
		t.Fatalf("after slow Advance finished, new posting not found: %+v", out)
	}
}
