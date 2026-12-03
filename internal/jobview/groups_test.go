package jobview

import (
	"fmt"
	"testing"

	"github.com/bharathvbcr/Vani/internal/posting"
)

// groupByMod3 puts gh:acme:NNN in group NNN%3, the empty id for 0.
func groupByMod3(k posting.Key, _ string) string {
	var n int
	fmt.Sscanf(string(k)[len("gh:acme:"):], "%d", &n)
	if n%3 == 0 {
		return ""
	}
	return fmt.Sprint(n % 3)
}

// Groups are filled from the whole order, and only the jobs they show are
// finished for display.
func TestBuildGroupsGroupsTheWholeOrder(t *testing.T) {
	c := newCountingRanker()
	o := Opts{View: "all", Sort: "priority"}
	l, gs := BuildGroups(pageSnap(30), nil, &o, c, InsightInfo{}, 0, 2, 2, groupByMod3)
	if l.Total != 30 || l.Shown != 4 || len(l.Jobs) != 0 {
		t.Fatalf("total %d shown %d jobs %d", l.Total, l.Shown, len(l.Jobs))
	}
	// Priority is the key's number, so 29 (group 2) leads, then 28 (group 1).
	if len(gs) != 2 || gs[0].ID != "2" || gs[1].ID != "1" {
		t.Fatalf("groups %+v", gs)
	}
	for _, g := range gs {
		if g.Total != 10 || len(g.Jobs) != 2 {
			t.Errorf("group %q: total %d jobs %d", g.ID, g.Total, len(g.Jobs))
		}
	}
	if gs[0].Jobs[0].Key != "gh:acme:029" || gs[0].Jobs[1].Key != "gh:acme:026" {
		t.Errorf("group 2 jobs %s %s", gs[0].Jobs[0].Key, gs[0].Jobs[1].Key)
	}
	if len(c.finished) != 4 || len(c.ranked) != 30 {
		t.Errorf("finished %d ranked %d, want 4 and 30", len(c.finished), len(c.ranked))
	}
}

func TestBuildGroupsBounds(t *testing.T) {
	o := Opts{View: "all", Sort: "priority"}
	c := newCountingRanker()
	l, gs := BuildGroups(pageSnap(9), nil, &o, c, InsightInfo{}, 0, 0, 3, groupByMod3)
	if len(gs) != 0 || l.Total != 9 || l.Shown != 0 || len(c.finished) != 0 {
		t.Fatalf("n=0: groups %d total %d shown %d", len(gs), l.Total, l.Shown)
	}
	_, gs = BuildGroups(pageSnap(9), nil, &o, newCountingRanker(), InsightInfo{}, 0, 5, 0, groupByMod3)
	if len(gs) != 3 {
		t.Fatalf("per=0: %d groups, want 3", len(gs))
	}
	for _, g := range gs {
		if len(g.Jobs) != 0 || g.Total != 3 {
			t.Errorf("per=0 group %q: %d jobs, total %d", g.ID, len(g.Jobs), g.Total)
		}
	}
	// The empty id is a group like any other.
	if !func() bool {
		for _, g := range gs {
			if g.ID == "" {
				return true
			}
		}
		return false
	}() {
		t.Error("the empty id made no group")
	}
	_, gs = BuildGroups(pageSnap(0), nil, &o, newCountingRanker(), InsightInfo{}, 0, 5, 5, groupByMod3)
	if len(gs) != 0 {
		t.Fatalf("empty snapshot: %+v", gs)
	}
}
