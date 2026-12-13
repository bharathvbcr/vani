package pipeline

import (
	"context"
	"testing"

	"github.com/bharathvbcr/Vani/internal/ledger"
	"github.com/bharathvbcr/Vani/internal/posting"
	"github.com/bharathvbcr/Vani/internal/resume"
)

type captureTitleScorer struct {
	gapTitle   string
	gapPersona string
	gapJD      string
	scTitle    string
	scPersona  string
	scJD       string
}

func (s *captureTitleScorer) Gap(ctx context.Context, jd, personaID string) (resume.Gap, error) {
	s.gapTitle = resume.RoleTitleFromContext(ctx)
	s.gapPersona = personaID
	s.gapJD = jd
	return resume.Gap{CoveragePct: 80}, nil
}

func (s *captureTitleScorer) Score(ctx context.Context, jd, personaID string) (resume.Score, error) {
	s.scTitle = resume.RoleTitleFromContext(ctx)
	s.scPersona = personaID
	s.scJD = jd
	return resume.Score{BlockIDs: []string{"blk-1"}}, nil
}

func TestScoreAnnotationsTransmitsTitleAndOmitsPersona(t *testing.T) {
	sc := &captureTitleScorer{}
	r := &Runner{Scorer: sc}
	rec := ledger.Record{
		Key: "gh:acme:42",
		Posting: posting.Posting{
			Company:     "Acme",
			Title:       "Staff Infrastructure Engineer",
			Description: "Build distributed storage systems in Go and Rust.",
		},
	}

	ann, err := r.scoreAnnotations(context.Background(), rec)
	if err != nil {
		t.Fatalf("scoreAnnotations: %v", err)
	}
	if ann[ledger.AnnCoverage] != "80" {
		t.Fatalf("coverage = %q, want 80", ann[ledger.AnnCoverage])
	}
	if sc.gapTitle != "Staff Infrastructure Engineer" || sc.scTitle != "Staff Infrastructure Engineer" {
		t.Fatalf("titles = (%q, %q), want Staff Infrastructure Engineer", sc.gapTitle, sc.scTitle)
	}
	if sc.gapPersona != "" || sc.scPersona != "" {
		t.Fatalf("personas = (%q, %q), want empty for neutral ranking", sc.gapPersona, sc.scPersona)
	}
	if sc.gapJD != rec.Posting.Description || sc.scJD != rec.Posting.Description {
		t.Fatalf("raw description passed to Scorer changed unexpectedly: (%q, %q)", sc.gapJD, sc.scJD)
	}
}
