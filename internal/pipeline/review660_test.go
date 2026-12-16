package pipeline

import (
	"context"
	"testing"
	"time"

	"github.com/bharathvbcr/Vani/internal/ledger"
	"github.com/bharathvbcr/Vani/internal/location"
	"github.com/bharathvbcr/Vani/internal/posting"
)

// Dice's Skills line is board data scoring reads (a clearance requirement can
// live there): a change to it re-triages and is never kept across an edit.
// Duplicate matching may still ignore it (SourceTextFor).
func TestDiceSkillsChangeIsASourceChange(t *testing.T) {
	body := words("dicebody", 120)
	old := posting.Posting{Key: boardKey(t, "dc", "skills1"), ATS: posting.Dice, Company: "Acme", Title: "Engineer", Location: "Austin, TX",
		Description: body + "\n\nSkills\nNo clearance required"}
	cur := old
	cur.Description = body + "\n\nSkills\nActive security clearance required"
	r := ledger.Record{Key: old.Key, Posting: old}
	if _, changed, _ := textChange(r, cur.DescriptionHash(), cur); !changed {
		t.Error("a changed Dice Skills line read as a re-render")
	}
	if _, keep := KeepAcrossEdit(old, cur); keep {
		t.Error("KeepAcrossEdit kept triage across a changed clearance requirement in Skills")
	}
	same := old
	same.Description = "Pay range: USD 1 – 2 per year\n\n" + old.Description
	if _, changed, _ := textChange(r, same.DescriptionHash(), same); changed {
		t.Error("a pay-line re-render read as a source change")
	}
}

// "Washington, DC (HQ)" names the city Washington in DC, not the state WA as a
// prefix, so it is not a prefix area and an identical pair stays a duplicate.
func TestWashingtonDCIsACityNotAStatePrefix(t *testing.T) {
	place := func(loc string) location.Place {
		t.Helper()
		l := location.Parse(loc, false)
		if len(l.Places) != 1 {
			t.Fatalf("Parse(%q) places = %+v, want one", loc, l.Places)
		}
		return l.Places[0]
	}
	for _, loc := range []string{"Washington, DC (HQ)", "Washington, District of Columbia (HQ)"} {
		if p := place(loc); isPrefixArea(p) {
			t.Errorf("isPrefixArea(%q) = true (%+v), want false", loc, p)
		}
	}
	for _, loc := range []string{"California - San Francisco (HQ)", "Canada - Toronto (HQ)"} {
		if p := place(loc); p.State == "" && p.Region != "" && !isPrefixArea(p) {
			t.Errorf("isPrefixArea(%q) = false (%+v), want a genuine prefix kept", loc, p)
		}
	}
	desc := words("dcbody", 200)
	l := openLedger(t)
	ndPut(t, l, boardKey(t, "gh", "dc-emp"), "Acme", "Policy Engineer", "Washington, District of Columbia (HQ)", desc, t0, posting.Live)
	copyK := ndPut(t, l, boardKey(t, "hm", "dc-board"), "Acme", "Policy Engineer", "Washington, DC (HQ)", desc, t1, posting.Live)
	rep := annotate(t, l, t1, NearDupOptions{})
	if rep.Duplicates != 1 {
		t.Fatalf("report = %+v, want the tagged Washington pair folded", rep)
	}
	wantStatus(t, l, copyK, posting.Duplicate)
}

// The replay harness scores a lifecycle by what the stage decided, not by
// whether it wrote a candidate annotation: a digested employer posting waits
// with no annotation, and a worked-on Triaged posting is kept although
// neither side is Digested.
func TestDedupReplayLifecycleWithoutCandidateAnnotation(t *testing.T) {
	desc := words("lifecyclebody", 100)
	p := func(title string) *ReplayPosting {
		return &ReplayPosting{ATS: posting.Greenhouse, Company: "Acme", Title: title, Location: "Remote", Description: desc}
	}
	k := func(id string) posting.Key { return boardKey(t, "gh", id) }
	day := t1.Add(time.Hour)
	arch := &DedupReplayArchive{
		Version: DedupReplayArchiveVersion,
		Days: []ReplayDay{{Day: 1, Now: day, Events: []ReplayEvent{
			{At: t0, Key: k("wait-old"), Status: posting.Live, Posting: p("Waiting Engineer")},
			{At: t1, Key: k("wait-new"), Status: posting.Digested, Posting: p("Waiting Engineer")},
			{At: t0, Key: k("kept-old"), Status: posting.Live, Posting: p("Kept Engineer")},
			{At: t1, Key: k("kept-new"), Status: posting.Triaged, Posting: p("Kept Engineer"), WorkedOn: true},
		}}},
		GroundTruth: []ReplayClusterLabel{
			{Key: k("wait-old"), ClusterID: "w", Category: "lifecycle"},
			{Key: k("wait-new"), ClusterID: "w", Category: "lifecycle", ExpectedLifecycle: "waiting", ExpectedStatus: posting.Digested},
			{Key: k("kept-old"), ClusterID: "k", Category: "lifecycle"},
			{Key: k("kept-new"), ClusterID: "k", Category: "lifecycle", ExpectedLifecycle: "kept", ExpectedStatus: posting.Triaged},
		},
	}
	res, err := ReplayDedupArchive(context.Background(), arch, time.Minute)
	if err != nil {
		t.Fatalf("ReplayDedupArchive: %v", err)
	}
	if len(res.LifecycleMismatches) != 0 {
		t.Fatalf("lifecycle mismatches %+v (reports %+v)", res.LifecycleMismatches, res.DayReports)
	}
}
