package pipeline

import (
	"context"
	"testing"

	"github.com/bharathvbcr/Vani/internal/ledger"
	"github.com/bharathvbcr/Vani/internal/posting"
	"github.com/bharathvbcr/Vani/internal/resume"
)

type recordingOptionsScorer struct {
	gap        resume.Gap
	score      resume.Score
	gapOpts    resume.CallOptions
	scoreOpts  resume.CallOptions
	gapCalls   int
	scoreCalls int
}

func (s *recordingOptionsScorer) Gap(ctx context.Context, jd, personaID string) (resume.Gap, error) {
	return s.GapWithOptions(ctx, jd, personaID, resume.CallOptions{})
}

func (s *recordingOptionsScorer) Score(ctx context.Context, jd, personaID string) (resume.Score, error) {
	return s.ScoreWithOptions(ctx, jd, personaID, resume.CallOptions{})
}

func (s *recordingOptionsScorer) GapWithOptions(_ context.Context, _, _ string, opts resume.CallOptions) (resume.Gap, error) {
	s.gapCalls++
	s.gapOpts = opts
	return s.gap, nil
}

func (s *recordingOptionsScorer) ScoreWithOptions(_ context.Context, _, _ string, opts resume.CallOptions) (resume.Score, error) {
	s.scoreCalls++
	s.scoreOpts = opts
	return s.score, nil
}

func TestScoreAnnotationsPassesAutoPersonaModeAndRoleTitleAndBlendsPoolCoverage(t *testing.T) {
	pool := 80.0
	sc := &recordingOptionsScorer{
		gap: resume.Gap{
			CoveragePct:       40,
			PoolCoveragePct:   &pool,
			SelectedPersonaID: "backend",
			MustHaves: []resume.Coverage{
				{Requirement: "rust", Status: "covered"},
				{Requirement: "kubernetes", Status: "weak"},
			},
		},
		score: resume.Score{
			BlockIDs:          []string{"b1", "b2"},
			SelectedPersonaID: "backend",
		},
	}

	r := &Runner{Scorer: sc}
	rec := ledger.Record{
		Key: posting.Key("gh:acme:123"),
		Posting: posting.Posting{
			Title:       "Staff Infrastructure Engineer",
			Company:     "Acme",
			Description: "Build Rust and Kubernetes systems.",
		},
	}

	ann, err := r.scoreAnnotations(context.Background(), rec)
	if err != nil {
		t.Fatalf("scoreAnnotations: %v", err)
	}
	if sc.gapOpts.PersonaMode != "auto" || sc.gapOpts.RoleTitle != "Staff Infrastructure Engineer" {
		t.Fatalf("gap opts = %+v, want auto and Staff Infrastructure Engineer", sc.gapOpts)
	}
	if sc.scoreOpts.PersonaMode != "auto" || sc.scoreOpts.RoleTitle != "Staff Infrastructure Engineer" {
		t.Fatalf("score opts = %+v, want auto and Staff Infrastructure Engineer", sc.scoreOpts)
	}
	// Blended rank: 0.5*40 + 0.5*80 = 60; coverage stays printed-resume 40.
	if ann[ledger.AnnRank] != "60" {
		t.Fatalf("AnnRank = %q, want 60", ann[ledger.AnnRank])
	}
	if ann[ledger.AnnCoverage] != "40" {
		t.Fatalf("AnnCoverage = %q, want 40", ann[ledger.AnnCoverage])
	}
}

func TestScoreAnnotationsFallsBackToCoverageWhenPoolCoverageAbsent(t *testing.T) {
	sc := &recordingOptionsScorer{
		gap: resume.Gap{
			CoveragePct: 55,
			MustHaves:   []resume.Coverage{{Requirement: "go", Status: "covered"}},
		},
		score: resume.Score{BlockIDs: []string{"b1"}},
	}

	r := &Runner{Scorer: sc}
	rec := ledger.Record{
		Key: posting.Key("gh:acme:456"),
		Posting: posting.Posting{
			Title:       "Senior Engineer",
			Company:     "Acme",
			Description: "Go backend services.",
		},
	}

	ann, err := r.scoreAnnotations(context.Background(), rec)
	if err != nil {
		t.Fatalf("scoreAnnotations: %v", err)
	}
	if ann[ledger.AnnRank] != "55" || ann[ledger.AnnCoverage] != "55" {
		t.Fatalf("rank=%q coverage=%q, want 55 and 55", ann[ledger.AnnRank], ann[ledger.AnnCoverage])
	}
}
