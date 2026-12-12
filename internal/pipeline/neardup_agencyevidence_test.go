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
	if !newAgencyEvidenceCheck(board).matches(mkEmp("External")) {
		t.Error("a link to acme/External is not evidence for an acme/External posting")
	}
	if newAgencyEvidenceCheck(board).matches(mkEmp("Students")) {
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
	got := agencyMatches(a, bi, recs, ix, NearDupFullTextMaxBytes, nil, ev.matches)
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
