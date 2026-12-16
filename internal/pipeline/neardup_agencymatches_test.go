package pipeline

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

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

// Generic-prefix pairs rejected by relatedCompanyNotGeneric (such as
// "Global Staffing" vs "Global Payments") are evaluated by agencyMatches and
// fold via widenAgency when positive employer evidence (ATS URL or explicit
// employer-name mention) is present.
func TestAgencyMatchesGenericPrefixRepostFoldsWithEvidence(t *testing.T) {
	const title = "Senior Software Engineer"
	jd := words("globalpaymentsduty", 120)

	t.Run("agencyMatches includes generic-prefix employer candidate", func(t *testing.T) {
		mk := func(k posting.Key, co string) *dupRec {
			return &dupRec{
				rec:     ledger.Record{Key: k, Posting: posting.Posting{Company: co, Title: title, Location: "Austin, TX", Description: jd}},
				company: looseCompany(co),
				role:    roleTitle(title),
				tier:    tierOf(k),
			}
		}
		recs := []*dupRec{
			mk(boardKey(t, "gh", "1"), "Global Payments"),
			mk(boardKey(t, "dc", "1"), "Global Staffing"),
		}
		recs[1].subj = subjDigestedBoard
		ix := newAgencyIndex(recs)
		if !ix.ensureRole(recs[1].role, recs, nil) {
			t.Fatal("ensureRole stopped without a stop func")
		}
		got, ok := agencyMatches(recs[1], 1, recs, ix, NearDupFullTextMaxBytes, nil, nil, nil)
		if !ok {
			t.Fatal("agencyMatches stopped unexpectedly")
		}
		if len(got) != 1 || got[0].j != 0 {
			t.Fatalf("agencyMatches for generic-prefix pair = %v, want [0]", got)
		}
	})

	t.Run("folds via widenAgency with ATS URL evidence", func(t *testing.T) {
		ctx := context.Background()
		l := openLedger(t)
		empKey, err := posting.GreenhouseKey("globalpayments", "1")
		if err != nil {
			t.Fatal(err)
		}
		own := ndPut(t, l, empKey, "Global Payments", title, "Austin, TX", jd, t0, posting.Digested)
		// Second employer sharing the template ensures staffing-name alone is
		// insufficient and the fold requires employer-identifying evidence.
		ndPut(t, l, boardKey(t, "gh", "other"), "Globex Labs", title, "Austin, TX", jd, t0.Add(time.Minute), posting.Digested)

		copyK := boardKey(t, "dc", "99")
		p := posting.Posting{
			Key:         copyK,
			ATS:         copyK.ATS(),
			Company:     "Global Staffing",
			Title:       title,
			Location:    "Austin, TX",
			Description: jd,
			ApplyURL:    "https://boards.greenhouse.io/globalpayments/jobs/1?utm_source=dice",
		}
		if err := l.Append(ctx, ledger.Event{V: ledger.SchemaVersion, At: t1, Key: copyK, Status: posting.Live, Posting: &p}); err != nil {
			t.Fatal(err)
		}
		if err := l.Append(ctx, ledger.Event{V: ledger.SchemaVersion, At: t1, Key: copyK, Status: posting.Digested, Reason: "test"}); err != nil {
			t.Fatal(err)
		}

		rep := annotate(t, l, t1, NearDupOptions{})
		if rep.Duplicates != 1 || rep.AgencyFolds != 1 || rep.CompanyWidened != 0 {
			t.Fatalf("report %+v, want Duplicates=1 AgencyFolds=1 CompanyWidened=0", rep)
		}
		wantDuplicate(t, l, copyK, own)
		r := rec(t, l, copyK)
		if r.Annotations[AnnDupMethod] != DupMethodBoardTextFit || !strings.Contains(r.Annotations[AnnDupWidened], "agency") || strings.Contains(r.Annotations[AnnDupWidened], "company") {
			t.Fatalf("annotations %v, want method=%q widened containing agency without company", r.Annotations, DupMethodBoardTextFit)
		}
		rerunWritesNothing(t, l, NearDupOptions{})
	})

	t.Run("folds via widenAgency with explicit employer-mention evidence", func(t *testing.T) {
		l := openLedger(t)
		own := ndPut(t, l, boardKey(t, "gh", "1"), "Global Payments", title, "Austin, TX", jd, t0, posting.Digested)
		ndPut(t, l, boardKey(t, "gh", "other"), "Globex Labs", title, "Austin, TX", jd, t0.Add(time.Minute), posting.Digested)
		copyK := ndPut(t, l, boardKey(t, "dc", "100"), "Global Staffing", title, "Austin, TX", "Our client Global Payments is hiring. "+jd, t1, posting.Digested)

		rep := annotate(t, l, t1, NearDupOptions{})
		if rep.Duplicates != 1 || rep.AgencyFolds != 1 || rep.CompanyWidened != 0 {
			t.Fatalf("report %+v, want Duplicates=1 AgencyFolds=1 CompanyWidened=0", rep)
		}
		wantDuplicate(t, l, copyK, own)
		r := rec(t, l, copyK)
		if r.Annotations[AnnDupMethod] != DupMethodBoardTextFit || !strings.Contains(r.Annotations[AnnDupWidened], "agency") || strings.Contains(r.Annotations[AnnDupWidened], "company") {
			t.Fatalf("annotations %v, want method=%q widened containing agency without company", r.Annotations, DupMethodBoardTextFit)
		}
		rerunWritesNothing(t, l, NearDupOptions{})
	})
}
