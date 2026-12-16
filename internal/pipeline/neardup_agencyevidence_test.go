package pipeline

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/bharathvbcr/Vani/internal/ledger"
	"github.com/bharathvbcr/Vani/internal/posting"
)

func agencyEvidenceRec(k posting.Key, co, title, desc string) *dupRec {
	return &dupRec{
		rec:     ledger.Record{Key: k, Posting: posting.Posting{Company: co, Title: title, Location: "Austin, TX", Description: desc}},
		company: looseCompany(co),
		role:    roleTitle(title),
		tier:    tierOf(k),
	}
}

// A labeled "Requisition ID:" (or "Requisition Number", "Job Requisition
// ID") yields the identifier after the whole label, not the tail of the word
// "requisition".
func TestAgencyRequisitionIDsReadsTheWholeRequisitionLabel(t *testing.T) {
	for _, tc := range []struct{ desc, want string }{
		{"Build services. Requisition ID: 48291.", "48291"},
		{"Build services. Requisition Number: 48291.", "48291"},
		{"Build services. Requisition #48291.", "48291"},
		{"Build services. Job Requisition ID: 48291.", "48291"},
		{"Build services. Job ID: 48291.", "48291"},
		{"Build services. Req ID: 48291.", "48291"},
		{"Build services. Requisition: A48291.", "a48291"},
	} {
		r := agencyEvidenceRec(boardKey(t, "dc", "1"), "Apex", "Software Engineer", tc.desc)
		if got := agencyRequisitionIDs(r); !slices.Equal(got, []string{tc.want}) {
			t.Errorf("agencyRequisitionIDs(%q) = %q, want [%q]", tc.desc, got, tc.want)
		}
	}
}

// Unlabeled tokens count as requisition ids only under a known requisition
// prefix, separator or not; a technical token such as "TCP-8080" is not one.
func TestAgencyRequisitionIDsNeedsAKnownPrefixWhenUnlabeled(t *testing.T) {
	for _, tc := range []struct {
		desc string
		want []string
	}{
		{"Open TCP-8080 and SKU-123456 on the gateway.", nil},
		{"Work with ABC_20431 pipelines.", nil},
		{"Ref JR-12345 when applying.", []string{"jr12345"}},
		{"Ref JR12345 when applying.", []string{"jr12345"}},
		{"Ref R-20431 when applying.", []string{"r20431"}},
		{"Ref REQ_77123 when applying.", []string{"req77123"}},
		{"Job Code: TCP-8080 for this role.", []string{"tcp8080"}},
	} {
		r := agencyEvidenceRec(boardKey(t, "dc", "1"), "Apex", "Software Engineer", tc.desc)
		if got := agencyRequisitionIDs(r); !slices.Equal(got, tc.want) {
			t.Errorf("agencyRequisitionIDs(%q) = %q, want %q", tc.desc, got, tc.want)
		}
	}
}

// Workday boards are tenant/site: a link to one site of a tenant is not
// evidence for a posting on another site of the same tenant, and a URL that
// names no site is no board evidence at all.
func TestAtsBoardWorkdayIncludesTheSite(t *testing.T) {
	ext := atsBoard{ats: posting.Workday, token: "acme/external"}
	for _, tc := range []struct {
		raw  string
		want atsBoard
		ok   bool
	}{
		{"https://acme.wd5.myworkdayjobs.com/en-US/External/job/Austin-TX/Engineer_R123", ext, true},
		{"https://acme.wd5.myworkdayjobs.com/External/job/Austin-TX/Engineer_R123", ext, true},
		{"https://wd5.myworkdaysite.com/recruiting/acme/External/job/Austin-TX/Engineer_R123", ext, true},
		{"https://wd5.myworkdaysite.com/en-US/recruiting/acme/External/job/Engineer_R123", ext, true},
		{"https://acme.wd5.myworkdayjobs.com/Students/job/Austin-TX/Engineer_R123", atsBoard{ats: posting.Workday, token: "acme/students"}, true},
		{"https://acme.wd5.myworkdayjobs.com/", atsBoard{}, false},
		{"https://acme.wd5.myworkdayjobs.com/en-US", atsBoard{}, false},
		{"https://wd5.myworkdaysite.com/recruiting/acme", atsBoard{}, false},
	} {
		got, ok := atsBoardFromURL(tc.raw)
		if ok != tc.ok || got != tc.want {
			t.Errorf("atsBoardFromURL(%q) = %+v, %v; want %+v, %v", tc.raw, got, ok, tc.want, tc.ok)
		}
	}
	k, err := posting.WorkdayKey("acme", "External", "R123")
	if err != nil {
		t.Fatal(err)
	}
	if got, ok := atsBoardFromKey(k); !ok || got != ext {
		t.Errorf("atsBoardFromKey(%q) = %+v, %v; want %+v, true", k, got, ok, ext)
	}

	board := agencyEvidenceRec(boardKey(t, "dc", "1"), "Jobs Hub", "Software Engineer", "Build services.")
	board.rec.Posting.ApplyURL = "https://acme.wd5.myworkdayjobs.com/en-US/External/job/Austin-TX/Engineer_R123"
	mkEmp := func(site string) *dupRec {
		k, err := posting.WorkdayKey("acme", site, "R999")
		if err != nil {
			t.Fatal(err)
		}
		e := agencyEvidenceRec(k, "Globex", "Software Engineer", "Build services.")
		e.rec.Posting.URL = "https://acme.wd5.myworkdayjobs.com/" + site + "/job/Austin-TX/Engineer_R999"
		return e
	}
	if !newAgencyEvidenceCheck(board).matches(mkEmp("External"), false) {
		t.Error("a link to acme/External is not evidence for an acme/External posting")
	}
	if !newAgencyEvidenceCheck(board).matches(mkEmp("External"), true) {
		t.Error("a link to acme/External is not employer-identifying evidence for an ambiguous hit")
	}
	if newAgencyEvidenceCheck(board).matches(mkEmp("Students"), false) {
		t.Error("a link to acme/External counted as evidence for an acme/Students posting")
	}
}

// Candidates with positive repost evidence take the candidate slots before
// ones that only share the board posting's preamble, so a short repost that
// names its employer is not crowded out by earlier same-city decoys.
func TestAgencyMatchesPrefersEvidenceBeforeTheCap(t *testing.T) {
	const title = "Senior Software Engineer"
	var recs []*dupRec
	var board strings.Builder
	const decoys = nearDupAgencyMaxCandidates + 4
	for i := range decoys {
		d := words(fmt.Sprintf("seg%dw", i), 380)
		recs = append(recs, agencyEvidenceRec(boardKey(t, "gh", fmt.Sprint(i)), fmt.Sprintf("Decoy%d", i), title, d))
		board.WriteString(d)
	}
	emp := words("employerseg", 380)
	recs = append(recs, agencyEvidenceRec(boardKey(t, "gh", "emp"), "Acme", title, emp))
	empJ := len(recs) - 1
	board.WriteString(emp)
	board.WriteString(" posted for Acme")
	recs = append(recs, agencyEvidenceRec(boardKey(t, "dc", "1"), "Jobs Hub", title, board.String()))
	bi := len(recs) - 1
	recs[bi].subj = subjDigestedBoard
	a := recs[bi]

	ix := newAgencyIndex(recs)
	if !ix.ensureRole(a.role, recs, nil) {
		t.Fatal("ensureRole stopped without a stop func")
	}
	ev := newAgencyEvidenceCheck(a)
	got, ok := agencyMatches(a, bi, recs, ix, NearDupFullTextMaxBytes, nil, ev.matches, nil)
	if !ok {
		t.Fatal("agencyMatches stopped without a stop func")
	}
	if len(got) == 0 || len(got) > nearDupAgencyMaxCandidates {
		t.Fatalf("returned %d candidates, want 1..%d", len(got), nearDupAgencyMaxCandidates)
	}
	if !slices.ContainsFunc(got, func(m dupMatch) bool { return m.j == empJ }) {
		t.Fatalf("employer %d with repost evidence was cut by the candidate cap", empJ)
	}
	if len(got) != nearDupAgencyMaxCandidates {
		t.Fatalf("returned %d candidates, want the cap %d filled with evidence-less fallbacks", len(got), nearDupAgencyMaxCandidates)
	}
}

// PR #383 review: the evidence pass before the candidate cap runs prefer on
// every admitted candidate, each reading up to NearDupFullTextMaxBytes of its
// text, and did not look at the comparing deadline. It now asks stop before
// each call: once stop says so it ends within one call and reports it.
func TestAgencyMatchesEvidencePassStopsAtTheDeadline(t *testing.T) {
	const title = "Senior Software Engineer"
	var recs []*dupRec
	var board strings.Builder
	const decoys = nearDupAgencyMaxCandidates + 4
	for i := range decoys {
		d := words(fmt.Sprintf("seg%dw", i), 380)
		recs = append(recs, agencyEvidenceRec(boardKey(t, "gh", fmt.Sprint(i)), fmt.Sprintf("Decoy%d", i), title, d))
		board.WriteString(d)
	}
	recs = append(recs, agencyEvidenceRec(boardKey(t, "dc", "1"), "Jobs Hub", title, board.String()))
	bi := len(recs) - 1
	recs[bi].subj = subjDigestedBoard
	a := recs[bi]
	ix := newAgencyIndex(recs)
	if !ix.ensureRole(a.role, recs, nil) {
		t.Fatal("ensureRole stopped without a stop func")
	}
	calls := 0
	prefer := func(*dupRec, bool) bool { calls++; return false }
	const allowed = 3
	asked := 0
	stop := func() bool { asked++; return asked > allowed }
	got, ok := agencyMatches(a, bi, recs, ix, NearDupFullTextMaxBytes, nil, prefer, stop)
	if ok || got != nil {
		t.Fatalf("agencyMatches past its deadline = %v, ok %v; want nil, false", got, ok)
	}
	if calls != allowed {
		t.Fatalf("prefer ran %d times, want %d: the pass must end at the first stop", calls, allowed)
	}
	// Already past the deadline: no evidence check at all.
	calls = 0
	if _, ok := agencyMatches(a, bi, recs, ix, NearDupFullTextMaxBytes, nil, prefer, func() bool { return true }); ok || calls != 0 {
		t.Fatalf("expired before the pass: ok %v, prefer ran %d times; want false, 0", ok, calls)
	}
	// A stop that never fires keeps the full pass and the cap.
	calls = 0
	got, ok = agencyMatches(a, bi, recs, ix, NearDupFullTextMaxBytes, nil, prefer, func() bool { return false })
	if !ok || len(got) != nearDupAgencyMaxCandidates || calls <= nearDupAgencyMaxCandidates {
		t.Fatalf("no deadline: %d candidates, ok %v, prefer %d times; want the cap %d, true, more than the cap", len(got), ok, calls, nearDupAgencyMaxCandidates)
	}
}

func TestAgencyIndexAmbiguousBucketAndTagging(t *testing.T) {
	const title = "Senior Software Engineer"
	shared := words("sharedboiler", 120)
	unique := words("uniqueseg", 120)

	emp1 := agencyEvidenceRec(boardKey(t, "gh", "1"), "Beta Systems", title, shared)
	emp2 := agencyEvidenceRec(boardKey(t, "gh", "2"), "Gamma Corp", title, shared)
	emp3 := agencyEvidenceRec(boardKey(t, "gh", "3"), "Delta Labs", title, unique)
	board := agencyEvidenceRec(boardKey(t, "dc", "1"), "Apex Staffing Partners", title, shared+" "+unique)
	board.subj = subjDigestedBoard

	recs := []*dupRec{emp1, emp2, emp3, board}
	ix := newAgencyIndex(recs)
	if !ix.ensureRole(board.role, recs, nil) {
		t.Fatal("ensureRole stopped unexpectedly")
	}

	part := ix.parts[agencyPartKey{role: board.role, country: board.place().side.countries[0]}]
	if part == nil {
		t.Fatal("missing (role, country) partition")
	}
	if len(part.ambiguous) == 0 {
		t.Fatal("expected shared cross-employer shingles in part.ambiguous")
	}
	if len(part.wide) != 0 {
		t.Fatalf("expected no wide shingles with only 2 employers sharing text, got %d", len(part.wide))
	}

	got, ok := agencyMatches(board, 3, recs, ix, NearDupFullTextMaxBytes, nil, nil, nil)
	if !ok {
		t.Fatal("agencyMatches stopped unexpectedly")
	}
	var gotEmp1, gotEmp2, gotEmp3 *dupMatch
	for idx := range got {
		switch got[idx].j {
		case 0:
			gotEmp1 = &got[idx]
		case 1:
			gotEmp2 = &got[idx]
		case 2:
			gotEmp3 = &got[idx]
		}
	}
	if gotEmp1 == nil || !gotEmp1.ambiguous {
		t.Fatalf("emp1 match = %+v, want ambiguous=true", gotEmp1)
	}
	if gotEmp2 == nil || !gotEmp2.ambiguous {
		t.Fatalf("emp2 match = %+v, want ambiguous=true", gotEmp2)
	}
	if gotEmp3 == nil || gotEmp3.ambiguous {
		t.Fatalf("emp3 match = %+v, want ambiguous=false (matched unique single-employer shingle)", gotEmp3)
	}

	// Split evidence: staffing-name alone passes only for non-ambiguous hits;
	// employer-identifying evidence passes for ambiguous-only hits too.
	ev := newAgencyEvidenceCheck(board)
	if ev.matches(emp1, true) {
		t.Fatal("staffing agency without employer-identifying evidence passed ambiguous-only check")
	}
	if !ev.matches(emp3, false) {
		t.Fatal("staffing agency failed single-employer evidence check")
	}

	named := agencyEvidenceRec(boardKey(t, "dc", "2"), "Apex Staffing Partners", title, "Role for Beta Systems. "+shared)
	evNamed := newAgencyEvidenceCheck(named)
	if !evNamed.matches(emp1, true) {
		t.Fatal("employer-named repost failed ambiguous-only evidence check")
	}
}

func TestAgencyIndexAmbiguousBucketPromotesToWidePastCap(t *testing.T) {
	const title = "Senior Software Engineer"
	shared := words("cappedboiler", 120)
	var recs []*dupRec
	for i := range nearDupAgencyMaxBucket + 1 {
		recs = append(recs, agencyEvidenceRec(boardKey(t, "gh", fmt.Sprint(i)), fmt.Sprintf("Employer%d", i), title, shared))
	}
	board := agencyEvidenceRec(boardKey(t, "dc", "1"), "Globex Labs", title, "Role for Employer0. "+shared)
	board.subj = subjDigestedBoard
	recs = append(recs, board)

	ix := newAgencyIndex(recs)
	if !ix.ensureRole(board.role, recs, nil) {
		t.Fatal("ensureRole stopped unexpectedly")
	}
	part := ix.parts[agencyPartKey{role: board.role, country: board.place().side.countries[0]}]
	if part == nil {
		t.Fatal("missing (role, country) partition")
	}
	if len(part.ambiguous) != 0 || len(part.buckets) != 0 {
		t.Fatalf("expected all shingles promoted to wide past cap %d, got buckets=%d ambiguous=%d wide=%d",
			nearDupAgencyMaxBucket, len(part.buckets), len(part.ambiguous), len(part.wide))
	}
	if len(part.wide) == 0 {
		t.Fatal("expected shared shingles in part.wide")
	}
	got, ok := agencyMatches(board, len(recs)-1, recs, ix, NearDupFullTextMaxBytes, nil, nil, nil)
	if !ok || len(got) != 0 {
		t.Fatalf("agencyMatches after wide promotion = %v, ok %v; want empty, true", got, ok)
	}
}

func TestIsStaffingCompanyQualifiedSingleWordBrands(t *testing.T) {
	for _, tc := range []struct {
		company string
		want    bool
	}{
		// Qualified distinctive single-word brands.
		{"TEKsystems Global Services", true},
		{"Randstad Digital", true},
		{"Adecco USA", true},
		{"Eliassen Group", true},
		// Qualified ambiguous single-word brands.
		{"Kelly Services", true},
		{"Kelly Engineering", true},
		{"Hays Technology", true},
		{"Kelly Staffing", true},
		// Negative controls: ambiguous without qualifier or non-leading brand token.
		{"Kelly Blue Book", false},
		{"Kelly Tractor", false},
		{"Hays County", false},
		{"Mondo Media", false},
		{"John Kelly Services", false},
		{"Fort Hays State", false},
	} {
		if got := isStaffingCompany(looseCompany(tc.company)); got != tc.want {
			t.Errorf("isStaffingCompany(looseCompany(%q)) = %v, want %v", tc.company, got, tc.want)
		}
	}
}

func TestNearDupFoldsQualifiedSingleWordStaffingBrand(t *testing.T) {
	t0 := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	t1 := t0.Add(time.Hour)
	jd := words("platformservice", 120)

	l := openLedger(t)
	own := ndPut(t, l, boardKey(t, "gh", "101"), "Acme", "Senior Software Engineer", "Austin, TX", jd, t0, posting.Digested)
	repost := ndPut(t, l, boardKey(t, "dc", "202"), "TEKsystems Global Services", "Senior Software Engineer", "Austin, TX", jd, t1, posting.Digested)

	rep := annotate(t, l, t1, NearDupOptions{})
	if rep.Duplicates != 1 || rep.AgencyFolds != 1 {
		t.Fatalf("report %+v, want Duplicates=1 AgencyFolds=1", rep)
	}
	wantDuplicate(t, l, repost, own)
	rerunWritesNothing(t, l, NearDupOptions{})
}
