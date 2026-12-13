package resume

import (
	"context"
	"testing"
)

func TestGapAndScoreWithOptionsSendPersonaModeAndRoleTitle(t *testing.T) {
	c := startFake(t, fakeConfig(t))

	opts := CallOptions{
		PersonaMode: "auto",
		RoleTitle:   "Staff Backend Engineer",
	}
	g, err := c.GapWithOptions(context.Background(), "POOLCOV", "", opts)
	if err != nil {
		t.Fatalf("GapWithOptions: %v", err)
	}
	if g.CoveragePct != 40 {
		t.Fatalf("CoveragePct = %v, want 40", g.CoveragePct)
	}
	if g.PoolCoveragePct == nil || *g.PoolCoveragePct != 80 {
		t.Fatalf("PoolCoveragePct = %v, want 80", g.PoolCoveragePct)
	}
	if g.SelectedPersonaID != "backend" {
		t.Fatalf("SelectedPersonaID = %q, want backend", g.SelectedPersonaID)
	}
	if len(g.MustHaves) != 1 || g.MustHaves[0].Requirement != "auto:Staff Backend Engineer" {
		t.Fatalf("MustHaves = %+v, want persona_mode and role_title echoed", g.MustHaves)
	}

	sc, err := c.ScoreWithOptions(context.Background(), "POOLCOV", "", opts)
	if err != nil {
		t.Fatalf("ScoreWithOptions: %v", err)
	}
	if sc.SelectedPersonaID != "backend" {
		t.Fatalf("Score.SelectedPersonaID = %q, want backend", sc.SelectedPersonaID)
	}
	if len(sc.BlockIDs) != 1 || sc.BlockIDs[0] != "auto:Staff Backend Engineer" {
		t.Fatalf("Score.BlockIDs = %+v, want persona_mode and role_title echoed", sc.BlockIDs)
	}
}

func TestGapPoolCoverageOptionalForLegacyServersAndNullMustHaves(t *testing.T) {
	c := startFake(t, fakeConfig(t))

	// Legacy server omits poolCoveragePercentage.
	g, err := c.Gap(context.Background(), "a job", "")
	if err != nil {
		t.Fatalf("Gap legacy: %v", err)
	}
	if g.PoolCoveragePct != nil {
		t.Fatalf("legacy PoolCoveragePct = %v, want nil", *g.PoolCoveragePct)
	}

	// Null poolCoveragePercentage when extraction is empty.
	g, err = c.Gap(context.Background(), "POOLCOV_NULL", "")
	if err != nil {
		t.Fatalf("Gap null pool: %v", err)
	}
	if !g.NoMustHaves || g.PoolCoveragePct != nil {
		t.Fatalf("null pool gap = %+v, want NoMustHaves and nil PoolCoveragePct", g)
	}
}
