package main

import (
	"context"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/bharathvbcr/Vani/internal/posting"
	"github.com/bharathvbcr/Vani/internal/sources"
	"github.com/bharathvbcr/Vani/internal/sources/srctest"
	"github.com/bharathvbcr/Vani/internal/sources/srcutil"
)

// waitLog records the waits srcutil asks for instead of taking them.
type waitLog struct {
	mu    sync.Mutex
	waits []time.Duration
}

func (w *waitLog) wait(ctx context.Context, d time.Duration) error {
	w.mu.Lock()
	w.waits = append(w.waits, d)
	w.mu.Unlock()
	return ctx.Err()
}

func (w *waitLog) positive() int {
	w.mu.Lock()
	defer w.mu.Unlock()
	n := 0
	for _, d := range w.waits {
		if d > 0 {
			n++
		}
	}
	return n
}

// requestingSource lists a board by sending n requests to its host through
// srcutil, as an adapter does, answering each with status.
func requestingSource(ats posting.ATS, n int, status func(r srctest.Request) int) fakeSource {
	d := srctest.NewFunc(func(r srctest.Request) (srctest.Reply, bool) {
		return srctest.Reply{Status: status(r), Body: []byte(`{}`)}, true
	})
	return fakeSource{ats, func(ctx context.Context, b sources.Board) ([]posting.Posting, error) {
		host := listFetchHost(b)
		for i := range n {
			var v struct{}
			if err := srcutil.DoJSON(ctx, d, http.MethodGet, "https://"+host+"/wday/cxs/x/y/jobs?i="+string(rune('a'+i)), nil, nil, &v); err != nil {
				return nil, err
			}
		}
		return boardPostings(b, 1), nil
	}}
}

// Workday's tenants are one edge: three tenants listing at once send their
// requests one after another from one schedule, not each at its own pace (in
// the run of 2026-12-03 22:46Z four tenants sent about four a second and the
// edge answered every tenant 429 from 91 s in).
func TestListBoardsPacesARateLimitFamilyAsOneHost(t *testing.T) {
	var w waitLog
	defer srcutil.SetWaitForTest(w.wait)()
	srcs := map[posting.ATS]sources.Source{
		posting.Workday: requestingSource(posting.Workday, 2, func(srctest.Request) int { return 200 }),
	}
	boards := []sources.Board{workdayBoard("a"), workdayBoard("b"), workdayBoard("c")}
	var warn warnLog
	rep, err := listBoards(context.Background(), boards, srcs, nil, tempReconciler(t).Reconcile, warn.warnf, "")
	if err != nil {
		t.Fatal(err)
	}
	if rep.Read != 3 {
		t.Fatalf("read %d of 3: %+v", rep.Read, rep.Items)
	}
	// Six requests from one schedule: every one after the first waits its turn.
	if n := w.positive(); n < 5 {
		t.Fatalf("%d of 6 family requests waited for a turn (%v); want at least 5", n, w.waits)
	}
	if strings.Contains(warn.String(), "slowed") {
		t.Errorf("a family with no 429 was reported slowed:\n%s", warn.String())
	}
}

// Boards outside any family keep the per-host pace only: srcutil asks them
// for no family wait.
func TestListBoardsDoesNotPaceBoardsOutsideAFamily(t *testing.T) {
	var w waitLog
	defer srcutil.SetWaitForTest(w.wait)()
	srcs := map[posting.ATS]sources.Source{
		posting.Workday: requestingSource(posting.Workday, 2, func(srctest.Request) int { return 200 }),
	}
	vanity := func(token, host string) sources.Board {
		return sources.Board{ATS: posting.Workday, Token: token + "/External", Host: host}
	}
	boards := []sources.Board{vanity("a", "a.wd5.example.com"), vanity("b", "b.wd5.example.com")}
	var warn warnLog
	if _, err := listBoards(context.Background(), boards, srcs, nil, tempReconciler(t).Reconcile, warn.warnf, ""); err != nil {
		t.Fatal(err)
	}
	if n := w.positive(); n != 0 {
		t.Fatalf("%d waits for boards in no family (%v); want none", n, w.waits)
	}
}

// A 429 from one tenant slows the whole family, and the run log says so.
func TestListBoardsReportsAFamilySlowedByA429(t *testing.T) {
	var w waitLog
	defer srcutil.SetWaitForTest(w.wait)()
	var mu sync.Mutex
	limited := false
	srcs := map[posting.ATS]sources.Source{
		posting.Workday: requestingSource(posting.Workday, 2, func(r srctest.Request) int {
			mu.Lock()
			defer mu.Unlock()
			if !limited && strings.HasPrefix(r.URL, "https://a.") {
				limited = true
				return http.StatusTooManyRequests
			}
			return 200
		}),
	}
	var warn warnLog
	if _, err := listBoards(context.Background(), []sources.Board{workdayBoard("a"), workdayBoard("b")}, srcs, nil, tempReconciler(t).Reconcile, warn.warnf, ""); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(warn.String(), "Workday family: 1 rate-limited answer(s) slowed its requests to one every 2s") {
		t.Errorf("warnings lack the family slowdown:\n%s", warn.String())
	}
}
