package pipeline

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/bharathvbcr/Vani/internal/ledger"
	"github.com/bharathvbcr/Vani/internal/posting"
)

// agencyMatches leaves out same- and related-company employers and every
// candidate in skip before the candidate cap, so a retry is never crowded
// out by candidates the first pass already scored.
func TestAgencyMatchesFiltersCompanyAndSkipBeforeTheCap(t *testing.T) {
	mk := func(k posting.Key, co, desc string) *dupRec {
		const title = "Senior Software Engineer"
		return &dupRec{
			rec:     ledger.Record{Key: k, Posting: posting.Posting{Company: co, Title: title, Location: "Austin, TX", Description: desc}},
			company: looseCompany(co),
			role:    roleTitle(title),
			tier:    tierOf(k),
		}
	}
	var recs []*dupRec
	var board strings.Builder
	const distractors = nearDupAgencyMaxCandidates + 8
	for i := range distractors {
		// About one 4 KiB query window per distractor, so each window's
		// bottom-K holds the distractor's own indexed fingerprints.
		d := words(fmt.Sprintf("seg%dw", i), 380)
		recs = append(recs, mk(boardKey(t, "gh", fmt.Sprint(i)), fmt.Sprintf("Distractor%d", i), d))
		board.WriteString(d)
	}
	same := words("samecoseg", 380)
	recs = append(recs, mk(boardKey(t, "gh", "same"), "Apex Staffing Partners", same))
	sameJ := len(recs) - 1
	emp := words("employerseg", 380)
	recs = append(recs, mk(boardKey(t, "gh", "emp"), "Acme", emp))
	empJ := len(recs) - 1
	board.WriteString(same)
	board.WriteString(emp)
	recs = append(recs, mk(boardKey(t, "dc", "1"), "Apex Staffing Partners", board.String()))
	bi := len(recs) - 1
	recs[bi].subj = subjDigestedBoard
	a := recs[bi]

	ix := newAgencyIndex(recs)
	if !ix.ensureRole(a.role, recs, nil) {
		t.Fatal("ensureRole stopped without a stop func")
	}
	js := func(ms []dupMatch) []int {
		out := make([]int, len(ms))
		for k, m := range ms {
			out[k] = m.j
		}
		return out
	}

	firstM, _ := agencyMatches(a, bi, recs, ix, NearDupFullTextMaxBytes, nil, nil, nil)
	first := js(firstM)
	if len(first) == 0 || len(first) > nearDupAgencyMaxCandidates {
		t.Fatalf("first pass returned %d candidates, want 1..%d", len(first), nearDupAgencyMaxCandidates)
	}
	if slices.Contains(first, sameJ) {
		t.Fatalf("same-company employer %d reached the agency candidates: %v", sameJ, first)
	}

	skip := map[int]bool{}
	for j := range distractors {
		skip[j] = true
	}
	retryM, _ := agencyMatches(a, bi, recs, ix, NearDupFullTextMaxBytes, skip, nil, nil)
	retry := js(retryM)
	if !slices.Equal(retry, []int{empJ}) {
		t.Fatalf("retry with every distractor skipped = %v, want only the employer [%d]", retry, empJ)
	}
	if got, _ := agencyMatches(a, bi, recs, ix, NearDupFullTextMaxBytes, map[int]bool{empJ: true, sameJ: true}, nil, nil); slices.ContainsFunc(got, func(m dupMatch) bool { return m.j == empJ || m.j == sameJ }) {
		t.Fatalf("skipped or same-company candidate returned: %v", js(got))
	}
}

// agencyMatches excludes conflicting-location employers before applying the
// nearDupAgencyMaxCandidates cap so they cannot crowd out an eligible twin.
func TestAgencyMatchesFiltersPlaceConflictBeforeTheCap(t *testing.T) {
	mk := func(k posting.Key, co, loc, desc string) *dupRec {
		const title = "Senior Software Engineer"
		return &dupRec{
			rec:     ledger.Record{Key: k, Posting: posting.Posting{Company: co, Title: title, Location: loc, Description: desc}},
			company: looseCompany(co),
			role:    roleTitle(title),
			tier:    tierOf(k),
		}
	}
	var recs []*dupRec
	var board strings.Builder
	const distractors = nearDupAgencyMaxCandidates + 4
	for i := range distractors {
		d := words(fmt.Sprintf("locseg%dw", i), 380)
		recs = append(recs, mk(boardKey(t, "gh", fmt.Sprint(i)), fmt.Sprintf("ConflictCo%d", i), "Seattle, WA", d))
		board.WriteString(d)
	}
	emp := words("employerseg", 380)
	recs = append(recs, mk(boardKey(t, "gh", "emp"), "Acme", "Austin, TX", emp))
	empJ := len(recs) - 1
	board.WriteString(emp)
	recs = append(recs, mk(boardKey(t, "dc", "1"), "Apex Staffing Partners", "Austin, TX", board.String()))
	bi := len(recs) - 1
	recs[bi].subj = subjDigestedBoard
	a := recs[bi]

	ix := newAgencyIndex(recs)
	if !ix.ensureRole(a.role, recs, nil) {
		t.Fatal("ensureRole stopped without a stop func")
	}
	got, _ := agencyMatches(a, bi, recs, ix, NearDupFullTextMaxBytes, nil, nil, nil)
	if len(got) != 1 || got[0].j != empJ {
		t.Fatalf("agencyMatches with %d placeConflict distractors = %v, want only [%d]", distractors, got, empJ)
	}
}
