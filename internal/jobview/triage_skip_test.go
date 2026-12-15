package jobview

import (
	"testing"

	"github.com/bharathvbcr/Vani/internal/ledger"
	"github.com/bharathvbcr/Vani/internal/marks"
	"github.com/bharathvbcr/Vani/internal/pipeline"
	"github.com/bharathvbcr/Vani/internal/posting"
)

func TestToJobDisplaysTriageSkipAndFiltersAnsweredSlots(t *testing.T) {
	skipped := ledger.Record{
		Key:    "gh:acme:thin",
		Status: posting.Explained,
		Posting: posting.Posting{
			Key:     "gh:acme:thin",
			Company: "Acme",
			Title:   "Backend Engineer",
		},
		Annotations: map[string]string{
			pipeline.AnnTriageSkipped: pipeline.CauseEmptyDescription,
			pipeline.AnnNotesSkipped:  pipeline.CauseEmptyDescription,
		},
	}
	j := ToJob(skipped, marks.Entry{})
	if j.Unsure != "triage skipped: description empty or too short" {
		t.Fatalf("skipped Job.Unsure = %q, want skip notice", j.Unsure)
	}

	partial := ledger.Record{
		Key:    "gh:acme:unsure",
		Status: posting.Explained,
		Posting: posting.Posting{
			Key:     "gh:acme:unsure",
			Company: "Acme",
			Title:   "Backend Engineer",
		},
		Annotations: map[string]string{
			ledger.AnnTriageUnsure:       `slot "sponsorship" abstained`,
			"triage.role_fit.reading":    "answered",
			"triage.sponsorship.reading": "abstained",
		},
	}
	jp := ToJob(partial, marks.Entry{})
	if jp.Unsure != "sponsorship read as abstained" {
		t.Fatalf("partial unsure Job.Unsure = %q, want only undecided slot", jp.Unsure)
	}
}
