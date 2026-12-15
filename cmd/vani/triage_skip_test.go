package main

import (
	"testing"

	"github.com/bharathvbcr/Vani/internal/config"
	"github.com/bharathvbcr/Vani/internal/jobinsight"
	"github.com/bharathvbcr/Vani/internal/jobview"
	"github.com/bharathvbcr/Vani/internal/ledger"
	"github.com/bharathvbcr/Vani/internal/marks"
	"github.com/bharathvbcr/Vani/internal/pipeline"
	"github.com/bharathvbcr/Vani/internal/posting"
)

func TestInsightFinishPreservesTriageSkipNotice(t *testing.T) {
	r := ledger.Record{
		Key:       "gh:acme:thin",
		Status:    posting.Explained,
		FirstSeen: jobsT0,
		Posting: posting.Posting{
			Key:     "gh:acme:thin",
			Company: "Acme",
			Title:   "Platform Engineer",
		},
		Annotations: map[string]string{
			pipeline.AnnTriageSkipped: pipeline.CauseEmptyDescription,
			pipeline.AnnNotesSkipped:  pipeline.CauseEmptyDescription,
		},
	}
	in, err := newInsightFor(config.Config{}, nil, t.TempDir(), jobinsight.DefaultScoreHalfLifeDays, ledger.Snapshot{Records: []ledger.Record{r}}, nil)
	if err != nil {
		t.Fatalf("newInsightFor: %v", err)
	}
	j := jobview.ToJob(r, marks.Entry{})
	in.Finish(&j, r, 0, true)
	if j.Unsure != "triage skipped: description empty or too short" {
		t.Fatalf("after insight.Finish, Job.Unsure = %q, want skip notice", j.Unsure)
	}
}
