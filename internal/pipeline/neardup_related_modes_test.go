package pipeline

import (
	"fmt"
	"slices"
	"testing"

	"github.com/bharathvbcr/Vani/internal/ledger"
	"github.com/bharathvbcr/Vani/internal/posting"
)

// Related recovery's candidates are capped at nearDupAgencyMaxCandidates. A
// related employer whose title states a work mode that conflicts with the
// copy's can never fold, so it must not take one of those slots from a
// compatible employer ranked after it.
func TestRelatedAgencyMatchesSkipsConflictingWorkModesBeforeCap(t *testing.T) {
	mk := func(k posting.Key, title, loc, desc string) *dupRec {
		return &dupRec{
			rec:     ledger.Record{Key: k, Posting: posting.Posting{Company: "Amazon", Title: title, Location: loc, Description: desc}},
			company: looseCompany("Amazon"),
			role:    roleTitle(title),
			tier:    tierOf(k),
		}
	}
	// One text for all: fifteen onsite postings in Seattle and one with no
	// location fill two (role, country) partitions without overflowing either
	// bucket, so all seventeen employers tie and rank order decides the cap.
	desc := words("awsmodes", 300)
	var recs []*dupRec
	for i := range nearDupAgencyMaxCandidates - 1 {
		recs = append(recs, mk(boardKey(t, "gh", fmt.Sprintf("on%d", i)), "Software Engineer (Onsite)", "Seattle, WA", desc))
	}
	recs = append(recs, mk(boardKey(t, "gh", "blank"), "Software Engineer (Onsite)", "", desc))
	recs = append(recs, mk(boardKey(t, "gh", "remote"), "Software Engineer (Remote)", "Seattle, WA", desc))
	targetJ := len(recs) - 1
	a := mk(boardKey(t, "dc", "1"), "Software Engineer (Remote)", "Seattle, WA", desc)
	a.rec.Posting.Company, a.company = "Amazon Web Services", looseCompany("Amazon Web Services")
	recs = append(recs, a)
	bi := len(recs) - 1
	a.subj = subjDigestedBoard
	for j := range bi {
		if recs[j].role != a.role {
			t.Fatalf("setup: role %q != %q", recs[j].role, a.role)
		}
	}
	if !conflictingModes(a, recs[0]) || conflictingModes(a, recs[targetJ]) {
		t.Fatal("setup: want onsite to conflict with remote and remote not to")
	}

	ix := newAgencyIndex(recs)
	if !ix.ensureRole(a.role, recs, nil) {
		t.Fatal("ensureRole stopped unexpectedly")
	}
	got, ok := relatedAgencyMatches(a, bi, recs, ix, NearDupFullTextMaxBytes, nil, nil)
	if !ok {
		t.Fatal("relatedAgencyMatches stopped unexpectedly")
	}
	var js []int
	for _, m := range got {
		js = append(js, m.j)
	}
	if !slices.Equal(js, []int{targetJ}) {
		t.Fatalf("relatedAgencyMatches = %v, want only the compatible employer [%d]", js, targetJ)
	}
}
