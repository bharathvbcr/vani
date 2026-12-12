package srcutil

import (
	"encoding/json"
	"fmt"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/bharathvbcr/Vani/internal/sources/srctest"
)

// A version 1 cooldown.json with both independent hosts and Workday tenant
// hosts migrates cleanly into EdgeController and saves as version 2 with
// separate hosts and families sections, freeing the independent host slots.
func TestEdgeStateMigratesV1ToV2(t *testing.T) {
	p := cooldownPath(t)
	v1 := `{
  "version": 1,
  "hosts": {
    "himalayas.app": {"runs": 2, "last": "2026-10-22T11:00:00Z", "until": "2026-10-22T23:00:00Z"},
    "acme.wd5.myworkdayjobs.com": {"runs": 1, "last": "2026-10-22T11:10:00Z"},
    "globex.wd1.myworkdayjobs.com": {"runs": 3, "last": "2026-10-22T11:30:00Z"}
  }
}`
	writeRaw(t, p, v1)

	state, migrated, warn := LoadEdgeState(p, t0)
	if warn != "" {
		t.Fatalf("unexpected warning: %s", warn)
	}
	if !migrated {
		t.Fatal("expected migrated=true for v1 cooldown file")
	}
	if len(state.Hosts) != 1 {
		t.Fatalf("hosts = %+v, want only himalayas.app", state.Hosts)
	}
	if h := state.Hosts["himalayas.app"]; h.Runs != 2 || !h.Until.Equal(time.Date(2026, 10, 22, 23, 0, 0, 0, time.UTC)) {
		t.Fatalf("himalayas.app = %+v", h)
	}
	wd, ok := state.Families["Workday"]
	if !ok || wd.Runs != 3 || !wd.Last.Equal(time.Date(2026, 10, 22, 11, 30, 0, 0, time.UTC)) {
		t.Fatalf("Workday family = %+v (ok=%v), want merged Runs=3 Last=11:30Z", wd, ok)
	}

	ec := NewEdgeController(state, (&fakeClock{t: t0}).now)
	if err := SaveEdgeState(p, ec.State(), t0); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(p)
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
		t.Fatalf("saved version = %d, want 2", doc.Version)
	}
	if _, ok := doc.Hosts["himalayas.app"]; !ok || len(doc.Hosts) != 1 {
		t.Fatalf("saved hosts = %v, want only himalayas.app", doc.Hosts)
	}
	if _, ok := doc.Families["Workday"]; !ok || len(doc.Families) != 1 {
		t.Fatalf("saved families = %v, want only Workday", doc.Families)
	}

	// Reloading the saved v2 file reports migrated=false and preserves state.
	reloaded, migrated2, warn2 := LoadEdgeState(p, t0)
	if warn2 != "" || migrated2 {
		t.Fatalf("reload: migrated=%v warn=%q", migrated2, warn2)
	}
	if reloaded.Families["Workday"].Runs != 3 || reloaded.Hosts["himalayas.app"].Runs != 2 {
		t.Fatalf("reloaded state mismatch: %+v", reloaded)
	}
}

// A multi-tenant Workday 429 storm shares one family entry and never evicts
// independent hosts from the 64-host table.
func TestEdgeControllerFamilyStormDoesNotEvictIndependentHosts(t *testing.T) {
	noWait(t)
	noJitter(t)
	clk := &fakeClock{t: t0}
	ec := NewEdgeController(EdgeState{}, clk.now)
	ctx := WithEdgeController(WithRunRetryBudget(t.Context(), RunRetryBudget), ec)

	// Fill all 64 independent host slots.
	for i := range maxThrottleHosts {
		host := fmt.Sprintf("indep-%02d.example.test", i)
		ec.limitedBy(host, false, nil)
	}
	// Now hit 80 distinct Workday tenant hosts with 429s.
	for i := range 80 {
		tenant := fmt.Sprintf("tenant-%02d.wd5.myworkdayjobs.com", i)
		ec.noteFamilyLimit(tenant)
		ec.limitedBy(tenant, false, nil)
	}

	st := ec.State()
	if len(st.Hosts) != maxThrottleHosts {
		t.Fatalf("independent hosts = %d, want %d (must not be evicted by family storm)", len(st.Hosts), maxThrottleHosts)
	}
	wd, ok := st.Families["Workday"]
	if !ok || wd.Runs != 1 || wd.Pace != maxFamilyPaceEvery {
		t.Fatalf("Workday family state = %+v (ok=%v), want Runs=1 Pace=%s", wd, ok, maxFamilyPaceEvery)
	}
	// Concurrency drops to 1 for the degraded family, while unrelated families stay at 4.
	if got := ec.FamilyConcurrency("Workday", 4); got != 1 {
		t.Fatalf("Workday concurrency = %d, want 1", got)
	}
	if got := ec.FamilyConcurrency("OracleHCM", 4); got != 4 {
		t.Fatalf("OracleHCM concurrency = %d, want 4", got)
	}
	// HostBlocked on any Workday tenant sees the shared family throttle.
	if err := HostBlocked(ctx, "brand-new.wd12.myworkdayjobs.com", "GET", "https://brand-new.wd12.myworkdayjobs.com/jobs"); err == nil {
		// It is cooling (in-run), so HostBlocked waits out the cooldown (instant under noWait) and returns nil;
		// verify once blocked it refuses unsent.
		ec.limitedBy("brand-new.wd12.myworkdayjobs.com", true, &RateLimitedError{ra: time.Hour, hasRA: true})
		if err2 := HostBlocked(ctx, "another.wd1.myworkdayjobs.com", "GET", "https://another.wd1.myworkdayjobs.com/jobs"); err2 == nil {
			t.Fatal("blocked Workday family did not refuse another tenant")
		}
	}
}

// AIMD pace widens on 429, drops concurrency to 1, persists to cooldown.json
// v2, seeds the next run from that learned pace, and restores concurrency to 4
// after sustained 200 OK recovery.
func TestEdgeControllerAIMDPersistenceAndRecovery(t *testing.T) {
	noWait(t)
	noJitter(t)
	p := cooldownPath(t)
	clk := &fakeClock{t: t0}

	// Run 1: two 429s then a 200 OK widens Workday pace 1s -> 2s -> 4s and reopens circuit breaker.
	ec1 := NewEdgeController(EdgeState{}, clk.now)
	ctx1 := WithEdgeController(t.Context(), ec1)
	d1 := statusSeq(429, 429, 200)
	var v struct{}
	if err := DoJSON(ctx1, d1, "GET", "https://a.wd5.myworkdayjobs.com/wday/cxs/a/b/jobs", nil, nil, &v); err != nil {
		t.Fatal(err)
	}
	if got := ec1.FamilyConcurrency("Workday", 4); got != 1 {
		t.Fatalf("after 429s concurrency = %d, want 1", got)
	}
	if err := SaveEdgeState(p, ec1.State(), clk.now()); err != nil {
		t.Fatal(err)
	}

	// Run 2: loads learned 4s pace from v2 file even though Runs == 0.
	clk.advance(time.Hour)
	loaded, migrated, warn := LoadEdgeState(p, clk.now())
	if warn != "" || migrated {
		t.Fatalf("run 2 load: migrated=%v warn=%q", migrated, warn)
	}
	if wd := loaded.Families["Workday"]; wd.Pace != 4*time.Second || wd.Runs != 0 {
		t.Fatalf("persisted Workday = %+v, want Pace=4s Runs=0", wd)
	}
	ec2 := NewEdgeController(loaded, clk.now)
	if got := ec2.FamilyConcurrency("Workday", 4); got != 1 {
		t.Fatalf("run 2 initial concurrency = %d, want 1 (persisted degraded pace)", got)
	}

	// Sustained 200 OKs recover concurrency back to 4 and narrow pace additively.
	ctx2 := WithEdgeController(t.Context(), ec2)
	d2 := srctest.NewFunc(func(srctest.Request) (srctest.Reply, bool) {
		return srctest.Reply{Status: 200, Body: []byte(`{}`)}, true
	})
	for i := range aimdRecoveryStreak {
		if err := DoJSON(ctx2, d2, "GET", fmt.Sprintf("https://b.wd5.myworkdayjobs.com/jobs?p=%d", i), nil, nil, &v); err != nil {
			t.Fatal(err)
		}
	}
	if got := ec2.FamilyConcurrency("Workday", 4); got != 4 {
		t.Fatalf("after sustained recovery concurrency = %d, want 4", got)
	}
	if got := ec2.State().Families["Workday"].Pace; got != 4*time.Second-aimdAdditiveStep {
		t.Fatalf("pace after recovery = %s, want %s", got, 4*time.Second-aimdAdditiveStep)
	}
}

func TestRotateStarvedFairMultiFamilyAndCycle(t *testing.T) {
	type item struct {
		key string
		fam string
	}
	keyOf := func(x item) string { return x.key }
	famOf := func(x item) string { return x.fam }

	// Multi-family round-robin interleaving: 3 starved Workday + 2 starved OracleHCM
	// interleave fairly at the front without starving OracleHCM.
	items := []item{
		{"wd:1", "Workday"}, {"wd:2", "Workday"}, {"wd:3", "Workday"}, {"wd:4", "Workday"},
		{"oc:1", "OracleHCM"}, {"oc:2", "OracleHCM"}, {"oc:3", "OracleHCM"},
		{"gh:1", ""}, {"gh:2", ""},
	}
	starved := []string{"wd:3", "wd:4", "wd:2", "oc:3", "oc:2"}
	got := RotateStarved(items, starved, keyOf, famOf)
	var keys []string
	for _, x := range got {
		keys = append(keys, x.key)
	}
	want := []string{"wd:3", "oc:3", "wd:4", "oc:2", "wd:2", "wd:1", "oc:1", "gh:1", "gh:2"}
	if !slices.Equal(keys, want) {
		t.Fatalf("RotateStarved = %v, want %v", keys, want)
	}

	// Consecutive rolling-cap runs cycle fairly through all 4 Workday boards.
	wdItems := []item{{"wd:1", "Workday"}, {"wd:2", "Workday"}, {"wd:3", "Workday"}, {"wd:4", "Workday"}}
	var curStarved []string
	var readOrder []string
	for range 4 {
		order := RotateStarved(wdItems, curStarved, keyOf, famOf)
		readOrder = append(readOrder, order[0].key)
		curStarved = nil
		for _, x := range order[1:] {
			curStarved = append(curStarved, x.key)
		}
	}
	if strings.Join(readOrder, ",") != "wd:1,wd:2,wd:3,wd:4" {
		t.Fatalf("4-run cycle read %v, want wd:1,wd:2,wd:3,wd:4", readOrder)
	}
}
