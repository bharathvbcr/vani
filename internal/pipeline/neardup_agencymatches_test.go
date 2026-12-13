package pipeline

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/bharathvbcr/Vani/internal/ledger"
	"github.com/bharathvbcr/Vani/internal/posting"
	"github.com/bharathvbcr/Vani/internal/textsim"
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

// Two distinct employers sharing opening text in the same (role, country)
// partition remain retrievable via multiCompany buckets for evidenced reposts
// (employer-name mention or ATS URL), while a staffing agency without
// employer-specific evidence cannot fold onto either employer.
func TestAgencyMatchesMultiCompanyBucketGating(t *testing.T) {
	shared := words("sharedopening", 150)

	t.Run("agencyMatches retains both employers with singleCo=false", func(t *testing.T) {
		mk := func(k posting.Key, co, desc string) *dupRec {
			const title = "Senior Software Engineer"
			return &dupRec{
				rec:     ledger.Record{Key: k, Posting: posting.Posting{Company: co, Title: title, Location: "Austin, TX", Description: desc}},
				company: looseCompany(co),
				role:    roleTitle(title),
				tier:    tierOf(k),
			}
		}
		emp1 := mk(boardKey(t, "gh", "1"), "Beta Systems", shared)
		emp2 := mk(boardKey(t, "gh", "2"), "Gamma Corp", shared)
		board := mk(boardKey(t, "dc", "1"), "Apex Staffing Partners", shared)
		board.subj = subjDigestedBoard
		recs := []*dupRec{emp1, emp2, board}

		ix := newAgencyIndex(recs)
		if !ix.ensureRole(board.role, recs, nil) {
			t.Fatal("ensureRole stopped without a stop func")
		}
		got, ok := agencyMatches(board, 2, recs, ix, textsim.DefaultMaxBytes, nil, nil, nil)
		if !ok {
			t.Fatal("agencyMatches stopped without a stop func")
		}
		if len(got) != 2 {
			t.Fatalf("got %d candidates %+v, want 2", len(got), got)
		}
		for _, m := range got {
			if m.singleCo {
				t.Errorf("candidate %+v marked singleCo=true for shared multi-employer shingle", m)
			}
		}
	})

	t.Run("employer-name evidence folds onto matching employer in multiCompany bucket", func(t *testing.T) {
		l := openLedger(t)
		emp1Key, err := posting.GreenhouseKey("betasystems", "1")
		if err != nil {
			t.Fatal(err)
		}
		emp2Key, err := posting.GreenhouseKey("gammacorp", "2")
		if err != nil {
			t.Fatal(err)
		}
		own1 := ndPut(t, l, emp1Key, "Beta Systems", "Senior Software Engineer", "Austin, TX", shared, t0, posting.Digested)
		ndPut(t, l, emp2Key, "Gamma Corp", "Senior Software Engineer", "Austin, TX", shared, t0.Add(time.Second), posting.Digested)
		copyK := ndPut(t, l, boardKey(t, "dc", "1"), "Globex Labs", "Senior Software Engineer", "Austin, TX", "Our client Beta Systems is hiring. "+shared, t1, posting.Digested)

		rep := annotate(t, l, t1, NearDupOptions{})
		if rep.Duplicates != 1 || rep.AgencyFolds != 1 {
			t.Fatalf("report %+v, want Duplicates=1 AgencyFolds=1", rep)
		}
		wantDuplicate(t, l, copyK, own1)
	})

	t.Run("ATS-URL evidence folds onto matching employer in multiCompany bucket", func(t *testing.T) {
		l := openLedger(t)
		emp1Key, err := posting.GreenhouseKey("betasystems", "1")
		if err != nil {
			t.Fatal(err)
		}
		emp2Key, err := posting.GreenhouseKey("gammacorp", "2")
		if err != nil {
			t.Fatal(err)
		}
		ndPut(t, l, emp1Key, "Beta Systems", "Senior Software Engineer", "Austin, TX", shared, t0, posting.Digested)
		own2 := ndPut(t, l, emp2Key, "Gamma Corp", "Senior Software Engineer", "Austin, TX", shared, t0.Add(time.Second), posting.Digested)

		copyK := boardKey(t, "dc", "2")
		p := posting.Posting{
			Key:         copyK,
			ATS:         copyK.ATS(),
			Company:     "Globex Labs",
			Title:       "Senior Software Engineer",
			Location:    "Austin, TX",
			Description: shared,
			ApplyURL:    "https://boards.greenhouse.io/gammacorp/jobs/2?utm_source=dice",
		}
		if err := l.Append(ctx, ledger.Event{V: ledger.SchemaVersion, At: t1, Key: copyK, Status: posting.Live, Posting: &p}); err != nil {
			t.Fatal(err)
		}
		if err := l.Append(ctx, ledger.Event{V: ledger.SchemaVersion, At: t1, Key: copyK, Status: posting.Digested, Reason: "test"}); err != nil {
			t.Fatal(err)
		}

		rep := annotate(t, l, t1, NearDupOptions{})
		if rep.Duplicates != 1 || rep.AgencyFolds != 1 {
			t.Fatalf("report %+v, want Duplicates=1 AgencyFolds=1", rep)
		}
		wantDuplicate(t, l, copyK, own2)
	})

	t.Run("staffing agency without employer-specific evidence cannot fold via multiCompany shingle", func(t *testing.T) {
		l := openLedger(t)
		emp1Key, err := posting.GreenhouseKey("betasystems", "1")
		if err != nil {
			t.Fatal(err)
		}
		emp2Key, err := posting.GreenhouseKey("gammacorp", "2")
		if err != nil {
			t.Fatal(err)
		}
		ndPut(t, l, emp1Key, "Beta Systems", "Senior Software Engineer", "Austin, TX", shared, t0, posting.Digested)
		ndPut(t, l, emp2Key, "Gamma Corp", "Senior Software Engineer", "Austin, TX", shared, t0.Add(time.Second), posting.Digested)
		copyK := ndPut(t, l, boardKey(t, "dc", "3"), "Apex Staffing Partners", "Senior Software Engineer", "Austin, TX", shared, t1, posting.Digested)

		rep := annotate(t, l, t1, NearDupOptions{})
		if rep.Duplicates != 0 || rep.AgencyFolds != 0 {
			t.Fatalf("staffing agency without employer-specific evidence folded via multiCompany shingle: %+v", rep)
		}
		wantStatus(t, l, copyK, posting.Digested)
	})
}
