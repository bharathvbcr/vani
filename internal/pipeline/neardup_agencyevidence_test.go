package pipeline

import (
	"slices"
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
