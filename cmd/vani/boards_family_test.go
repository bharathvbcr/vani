package main

import (
	"context"
	"fmt"
	"testing"

	"github.com/bharathvbcr/Vani/internal/posting"
	"github.com/bharathvbcr/Vani/internal/sources"
	"github.com/bharathvbcr/Vani/internal/sources/srcutil"
)

func workdayBoard(tenant string) sources.Board {
	return sources.Board{ATS: posting.Workday, Token: tenant + "/External", Host: tenant + ".wd5.myworkdayjobs.com"}
}

// Workday's tenants are separate hosts behind one rate-limited edge: the gate
// lets familyListParallel of them list at once, however many host and pool
// slots are free, and boards outside the family are not held by it.
func TestListGateCapsARateLimitFamily(t *testing.T) {
	g := newListGate(16)
	var release []func()
	for i := range familyListParallel {
		give, ok := g.tryAcquire(workdayBoard(fmt.Sprintf("t%d", i)))
		if !ok {
			t.Fatalf("Workday board %d of %d was refused", i+1, familyListParallel)
		}
		release = append(release, give)
	}
	if _, ok := g.tryAcquire(workdayBoard("over")); ok {
		t.Fatalf("a Workday board past the family's %d slots started", familyListParallel)
	}
	if _, ok := g.tryAcquire(workdayBoard("over")); ok {
		t.Fatal("a refused board kept a slot it then reused")
	}
	gh, ok := g.tryAcquire(sources.Board{ATS: posting.Greenhouse, Token: "acme"})
	if !ok {
		t.Fatal("a board outside the family was held by the family's cap")
	}
	gh()
	if g.active() != familyListParallel {
		t.Fatalf("%d in flight, want %d: a refused acquire leaked a pool slot", g.active(), familyListParallel)
	}
	release[0]()
	give, ok := g.tryAcquire(workdayBoard("over"))
	if !ok {
		t.Fatal("a released family slot was not handed on")
	}
	give()
	for _, r := range release[1:] {
		r()
	}
	if g.active() != 0 {
		t.Fatalf("%d still in flight after every release", g.active())
	}
}

// A family's boards draw on one budget, made under the run's, and one pace; a
// board in no family keeps the context it was given.
func TestListGateFamilyBudget(t *testing.T) {
	g := newListGate(16)
	run := srcutil.WithRunRetryBudget(context.Background(), srcutil.RunRetryBudget)
	a := g.withFamily(run, workdayBoard("a"))
	b := g.withFamily(run, workdayBoard("b"))
	if left, ok := srcutil.RetryBudgetLeft(a); !ok || left != familyRetryBudget {
		t.Fatalf("family budget %s (%v), want %s", left, ok, familyRetryBudget)
	}
	if left, _ := srcutil.RunRetryBudgetLeft(b); left != srcutil.RunRetryBudget {
		t.Fatalf("run budget %s under the family, want the run's %s", left, srcutil.RunRetryBudget)
	}
	if len(g.budgets) != 1 || len(g.paces) != 1 {
		t.Fatalf("%d family budgets and %d paces for one family", len(g.budgets), len(g.paces))
	}
	if gh := g.withFamily(run, sources.Board{ATS: posting.Greenhouse, Token: "acme"}); gh != run {
		t.Fatal("a board in no family got a family budget")
	}
}
