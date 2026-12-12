package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/bharathvbcr/Vani/internal/posting"
	"github.com/bharathvbcr/Vani/internal/sources"
	"github.com/bharathvbcr/Vani/internal/sources/srctest"
	"github.com/bharathvbcr/Vani/internal/sources/srcutil"
)

// listGate dynamically drops a degraded family's concurrency from
// familyListParallel (4) to 1 when EdgeController reports slowing or probe
// state, and restores it to 4 after sustained recovery.
func TestListGateDynamicFamilyConcurrencyDropsTo1AndRecoversTo4(t *testing.T) {
	withNoWait(t)
	edge := srcutil.NewEdgeController(srcutil.EdgeState{}, func() time.Time { return cooldownClock })
	g := newListGateWithEdge(16, edge)

	// Healthy family: 4 slots available.
	var rel []func()
	for i := range familyListParallel {
		give, ok := g.tryAcquire(workdayBoard(fmt.Sprintf("h%d", i)))
		if !ok {
			t.Fatalf("healthy Workday slot %d of %d refused", i+1, familyListParallel)
		}
		rel = append(rel, give)
	}
	if _, ok := g.tryAcquire(workdayBoard("over")); ok {
		t.Fatal("acquired 5th Workday slot")
	}
	for _, r := range rel {
		r()
	}

	// Trigger a 429 on Workday via EdgeController: concurrency drops to 1.
	ctx := srcutil.WithEdgeController(t.Context(), edge)
	d429 := srctest.NewFunc(func(srctest.Request) (srctest.Reply, bool) {
		return srctest.Reply{Status: http.StatusTooManyRequests, Body: []byte(`{}`)}, true
	})
	var v struct{}
	_ = srcutil.DoJSON(srcutil.WithRetryBudget(ctx, 0), d429, http.MethodGet, "https://a.wd5.myworkdayjobs.com/jobs", nil, nil, &v)

	first, ok := g.tryAcquire(workdayBoard("d1"))
	if !ok {
		t.Fatal("degraded Workday could not acquire its 1 allowed slot")
	}
	if _, ok := g.tryAcquire(workdayBoard("d2")); ok {
		t.Fatal("degraded Workday acquired a 2nd concurrent slot; want cap of 1")
	}
	// Unrelated family (OracleHCM) still has 4 slots.
	oc1, ok1 := g.tryAcquire(sources.Board{ATS: posting.OracleHCM, Token: "a/CX", Host: "a.fa.oraclecloud.com"})
	oc2, ok2 := g.tryAcquire(sources.Board{ATS: posting.OracleHCM, Token: "b/CX", Host: "b.fa.oraclecloud.com"})
	if !ok1 || !ok2 {
		t.Fatal("unrelated OracleHCM family was throttled by Workday degradation")
	}
	oc1()
	oc2()
	first()

	// Sustained 200 OKs restore Workday concurrency back to 4.
	d200 := srctest.NewFunc(func(srctest.Request) (srctest.Reply, bool) {
		return srctest.Reply{Status: http.StatusOK, Body: []byte(`{}`)}, true
	})
	for i := range 10 {
		if err := srcutil.DoJSON(ctx, d200, http.MethodGet, fmt.Sprintf("https://b.wd5.myworkdayjobs.com/jobs?i=%d", i), nil, nil, &v); err != nil {
			t.Fatal(err)
		}
	}
	rel = nil
	for i := range familyListParallel {
		give, ok := g.tryAcquire(workdayBoard(fmt.Sprintf("r%d", i)))
		if !ok {
			t.Fatalf("recovered Workday slot %d of %d refused", i+1, familyListParallel)
		}
		rel = append(rel, give)
	}
	for _, r := range rel {
		r()
	}
}

// listBoards migrates a v1 cooldown.json file to v2, persists learned Workday
// AIMD pace across runs, and fairly rotates starved Workday boards without
// starving unrelated families.
func TestListBoardsMigratesV1PersistsPaceAndRotatesStarvedFamilies(t *testing.T) {
	withClock(t, cooldownClock)
	file := cooldownFile(t)
	if err := os.MkdirAll(filepath.Dir(file), 0o700); err != nil {
		t.Fatal(err)
	}
	// Seed a v1 cooldown.json with an independent host and a Workday tenant.
	v1 := `{"version":1,"hosts":{"indep.test":{"runs":2,"last":"2026-10-22T11:00:00Z"},"old.wd5.myworkdayjobs.com":{"runs":1,"last":"2026-10-22T11:00:00Z"}}}`
	if err := os.WriteFile(file, []byte(v1), 0o600); err != nil {
		t.Fatal(err)
	}

	// Run 1: migrated Workday family is in probe state; the first request gets
	// 429, immediately blocking the whole Workday family (board b is refused
	// unsent) and persisting cooldown.json v2 with Runs=2 and Pace=2s.
	var mu sync.Mutex
	reqs := 0
	srcs := map[posting.ATS]sources.Source{
		posting.Workday: requestingSource(posting.Workday, 1, func(r srctest.Request) int {
			mu.Lock()
			reqs++
			mu.Unlock()
			return http.StatusTooManyRequests
		}),
	}
	var warn warnLog
	rep, err := listBoards(context.Background(), []sources.Board{workdayBoard("a"), workdayBoard("b")}, srcs, nil, tempReconciler(t).Reconcile, warn.warnf, file)
	if err != nil {
		t.Fatal(err)
	}
	if rep.RateLimited != 2 || reqs != 1 {
		t.Fatalf("run 1: rep=%+v reqs=%d; want 2 rate-limited boards with only 1 probe sent", rep, reqs)
	}
	// Verify cooldown.json was upgraded to version 2 with separate hosts & families sections.
	raw, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	var doc struct {
		Version  int                        `json:"version"`
		Hosts    map[string]json.RawMessage `json:"hosts"`
		Families map[string]json.RawMessage `json:"families"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	if doc.Version != 2 {
		t.Fatalf("saved cooldown.json version = %d, want 2", doc.Version)
	}
	if _, ok := doc.Hosts["indep.test"]; !ok {
		t.Fatalf("independent host lost during v1->v2 migration: %s", raw)
	}
	if _, ok := doc.Families["Workday"]; !ok {
		t.Fatalf("Workday family missing from v2 families section: %s", raw)
	}
	state, migrated, warnMsg := srcutil.LoadEdgeState(file, cooldownClock)
	if warnMsg != "" || migrated {
		t.Fatalf("reload v2: migrated=%v warn=%q", migrated, warnMsg)
	}
	if wd := state.Families["Workday"]; wd.Runs != 2 || wd.Pace != 2*time.Second {
		t.Fatalf("run 1 persisted Workday = %+v, want Runs=2 Pace=2s", wd)
	}

	// Run 2 (past probeGap): probe succeeds (200), reopening the family, then a
	// transient 429 on board b widens the persisted pace from 2s to 4s while
	// keeping Runs=0.
	run2Time := cooldownClock.Add(2 * time.Hour)
	withClock(t, run2Time)
	seenB429 := false
	srcs2 := map[posting.ATS]sources.Source{
		posting.Workday: requestingSource(posting.Workday, 1, func(r srctest.Request) int {
			mu.Lock()
			defer mu.Unlock()
			if !seenB429 && strings.HasPrefix(r.URL, "https://b.") {
				seenB429 = true
				return http.StatusTooManyRequests
			}
			return http.StatusOK
		}),
	}
	rep2, err := listBoards(context.Background(), []sources.Board{workdayBoard("a"), workdayBoard("b")}, srcs2, nil, tempReconciler(t).Reconcile, warn.warnf, file)
	if err != nil {
		t.Fatal(err)
	}
	if rep2.Read != 2 {
		t.Fatalf("run 2: rep=%+v, want both boards read", rep2)
	}
	state2, migrated2, warnMsg2 := srcutil.LoadEdgeState(file, run2Time)
	if warnMsg2 != "" || migrated2 {
		t.Fatalf("run 2 reload: migrated=%v warn=%q", migrated2, warnMsg2)
	}
	if wd := state2.Families["Workday"]; wd.Runs != 0 || wd.Pace != 4*time.Second {
		t.Fatalf("run 2 persisted Workday = %+v, want Runs=0 Pace=4s", wd)
	}
}

func TestStarvedFirstInterleavesFamiliesWithoutStarvingUnrelated(t *testing.T) {
	ocBoard := func(tok string) sources.Board {
		return sources.Board{ATS: posting.OracleHCM, Token: tok + "/CX", Host: tok + ".fa.oraclecloud.com"}
	}
	ghBoard := func(tok string) sources.Board {
		return sources.Board{ATS: posting.Greenhouse, Token: tok}
	}
	wl := []sources.Board{
		workdayBoard("w1"), workdayBoard("w2"), workdayBoard("w3"), workdayBoard("w4"),
		ocBoard("o1"), ocBoard("o2"), ocBoard("o3"),
		ghBoard("g1"),
	}
	keys := []string{"wd:w3/external", "wd:w4/external", "wd:w2/external", "oc:o3/cx", "oc:o2/cx"}
	got := starvedFirst(wl, keys)
	var gotKeys []string
	for _, b := range got {
		gotKeys = append(gotKeys, boardStarvedKey(b))
	}
	want := []string{
		"wd:w3/external", "oc:o3/cx",
		"wd:w4/external", "oc:o2/cx",
		"wd:w2/external",
		"wd:w1/external", "oc:o1/cx", "gh:g1",
	}
	if !slices.Equal(gotKeys, want) {
		t.Fatalf("starvedFirst = %v, want %v", gotKeys, want)
	}
}
