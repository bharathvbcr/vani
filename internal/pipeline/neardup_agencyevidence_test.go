package pipeline

import (
	"fmt"
	"slices"
	"strings"
	"testing"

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
	if !newAgencyEvidenceCheck(board).matches(mkEmp("External"), true) {
		t.Error("a link to acme/External is not evidence for an acme/External posting")
	}
	if newAgencyEvidenceCheck(board).matches(mkEmp("Students"), true) {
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

// Shared prose tokens (including prefixed years, sequential placeholders, or
// arbitrary copied Job IDs) must not self-certify as requisition evidence when
// the employer posting lacks a matching structured requisition ID in its key
// or URL.
func TestAgencyRequisitionEvidenceRequiresStructuredEmployerAnchor(t *testing.T) {
	for _, tc := range []struct {
		id      string
		generic bool
	}{
		{"r2026", true},
		{"cr2025", true},
		{"r1999", true},
		{"2026", true},
		{"id1234", true},
		{"1234", true},
		{"12345", true},
		{"r0000", true},
		{"id99999", true},
		{"jr12345", false},
		{"r20431", false},
		{"abc9912", false},
	} {
		if got := isGenericReqID(tc.id); got != tc.generic {
			t.Errorf("isGenericReqID(%q) = %v, want %v", tc.id, got, tc.generic)
		}
	}

	for _, desc := range []string{
		"Apply now with reference R-2026 for this engineering role.",
		"Apply now with reference CR-2025 for this engineering role.",
		"Apply now with reference ID-1234 for this engineering role.",
		"Apply now. Job ID: ABC-9912 for this engineering role.",
	} {
		t.Run(desc, func(t *testing.T) {
			emp := agencyEvidenceRec(boardKey(t, "gh", "1"), "Beta Systems", "Senior Software Engineer", desc)
			board := agencyEvidenceRec(boardKey(t, "dc", "1"), "Globex Labs", "Senior Software Engineer", desc)
			if newAgencyEvidenceCheck(board).matches(emp, true) {
				t.Errorf("shared prose %q matched without structured employer requisition ID", desc)
			}
			if newAgencyEvidenceCheck(board).matches(emp, false) {
				t.Errorf("shared prose %q matched on multiCompany without structured employer requisition ID", desc)
			}
		})
	}
}

// A board posting citing "Ref JR-12345" in prose still matches an employer
// posting whose Workday key or URL carries structured requisition ID JR-12345,
// regardless of whether the matched shingle was single-company or multiCompany.
func TestAgencyRequisitionProseMatchesStructuredEmployerKeyOrURL(t *testing.T) {
	board := agencyEvidenceRec(boardKey(t, "dc", "1"), "Globex Labs", "Senior Software Engineer", "Ref JR-12345 when applying.")

	t.Run("Workday key", func(t *testing.T) {
		wdKey, err := posting.WorkdayKey("betasystems", "External", "JR-12345")
		if err != nil {
			t.Fatal(err)
		}
		emp := agencyEvidenceRec(wdKey, "Beta Systems", "Senior Software Engineer", "Build backend services.")
		if !newAgencyEvidenceCheck(board).matches(emp, true) {
			t.Error("prose Ref JR-12345 did not match Workday key JR-12345 (singleCompany=true)")
		}
		if !newAgencyEvidenceCheck(board).matches(emp, false) {
			t.Error("prose Ref JR-12345 did not match Workday key JR-12345 (singleCompany=false)")
		}
	})

	t.Run("employer URL req_id", func(t *testing.T) {
		emp := agencyEvidenceRec(boardKey(t, "gh", "99"), "Beta Systems", "Senior Software Engineer", "Build backend services.")
		emp.rec.Posting.URL = "https://careers.betasystems.example/jobs/99?req_id=JR-12345"
		if !newAgencyEvidenceCheck(board).matches(emp, true) {
			t.Error("prose Ref JR-12345 did not match employer URL req_id=JR-12345 (singleCompany=true)")
		}
		if !newAgencyEvidenceCheck(board).matches(emp, false) {
			t.Error("prose Ref JR-12345 did not match employer URL req_id=JR-12345 (singleCompany=false)")
		}
	})
}
