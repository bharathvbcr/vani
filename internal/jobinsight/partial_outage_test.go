package jobinsight

import (
	"math"
	"testing"
	"time"

	"github.com/bharathvbcr/Vani/internal/ledger"
	"github.com/bharathvbcr/Vani/internal/posting"
)

func TestPartialOutageAvoidsUnsureGate(t *testing.T) {
	w := DefaultWeights()
	c := RankContext{Now: inT0}

	baseAnn := map[string]string{
		ledger.AnnCoverage:        "80",
		ledger.AnnRank:            "80",
		"triage.role_fit":         "strong_fit",
		"triage.role_fit.reading": "answered",
		"triage.role_fit.p":       "0.95",
	}

	clean := rec("gh:a:clean", "Acme", time.Hour, baseAnn)
	cleanRes := c.ScoreOf(clean)

	// Outage-only partial triage (even with status Unsure and no triage.unsure):
	// must NOT incur UnsureGate (0.85).
	partialAnn := map[string]string{
		ledger.AnnCoverage:            "80",
		ledger.AnnRank:                "80",
		"triage.role_fit":             "strong_fit",
		"triage.role_fit.reading":     "answered",
		"triage.role_fit.p":           "0.95",
		ledger.AnnTriagePartialOutage: "remote",
	}
	outageOnly := rec("gh:a:partial", "Acme", time.Hour, partialAnn)
	outageOnly.Status = posting.Unsure
	if !IsPartialOutage(outageOnly) {
		t.Fatal("IsPartialOutage = false, want true")
	}
	if IsUnsure(outageOnly) {
		t.Fatal("IsUnsure = true for outage-only record, want false")
	}
	outageRes := c.ScoreOf(outageOnly)
	if math.Abs(outageRes.Gate-1.0) > 1e-9 {
		t.Fatalf("outage-only Gate = %v, want 1.0 (no UnsureGate penalty)", outageRes.Gate)
	}
	if outageRes.Score != cleanRes.Score {
		t.Fatalf("outage-only Score = %v, want clean Score %v", outageRes.Score, cleanRes.Score)
	}

	// Semantic unsure record still takes UnsureGate (0.85).
	semAnn := map[string]string{
		ledger.AnnCoverage:        "80",
		ledger.AnnRank:            "80",
		"triage.role_fit":         "strong_fit",
		"triage.role_fit.reading": "answered",
		"triage.role_fit.p":       "0.95",
		ledger.AnnTriageUnsure:    `slot "remote" failed`,
	}
	semUnsure := rec("gh:a:unsure", "Acme", time.Hour, semAnn)
	semRes := c.ScoreOf(semUnsure)
	if math.Abs(semRes.Gate-w.UnsureGate) > 1e-9 {
		t.Fatalf("semantic unsure Gate = %v, want %v", semRes.Gate, w.UnsureGate)
	}

	// Combined semantic unsure + partial outage still takes UnsureGate (0.85).
	bothAnn := map[string]string{
		ledger.AnnCoverage:            "80",
		ledger.AnnRank:                "80",
		ledger.AnnTriageUnsure:        `slot "remote" failed`,
		ledger.AnnTriagePartialOutage: "work_mode",
	}
	both := rec("gh:a:both", "Acme", time.Hour, bothAnn)
	if !IsUnsure(both) || !IsPartialOutage(both) {
		t.Fatalf("combined record: IsUnsure=%v IsPartialOutage=%v, want both true", IsUnsure(both), IsPartialOutage(both))
	}
	bothRes := c.ScoreOf(both)
	if math.Abs(bothRes.Gate-w.UnsureGate) > 1e-9 {
		t.Fatalf("combined Gate = %v, want %v", bothRes.Gate, w.UnsureGate)
	}

	// Unavailable role_fit during partial outage still loses the 0.30 fit weight
	// (fit factor Known == false) while avoiding UnsureGate.
	noFitAnn := map[string]string{
		ledger.AnnCoverage:            "80",
		ledger.AnnRank:                "80",
		"triage.role_fit.reading":     "unavailable",
		ledger.AnnTriagePartialOutage: "role_fit",
	}
	noFit := rec("gh:a:nofit", "Acme", time.Hour, noFitAnn)
	noFitRes := c.ScoreOf(noFit)
	if math.Abs(noFitRes.Gate-1.0) > 1e-9 {
		t.Fatalf("noFit Gate = %v, want 1.0", noFitRes.Gate)
	}
	if len(noFitRes.Factors) == 0 || noFitRes.Factors[0].Name != "fit" || noFitRes.Factors[0].Known {
		t.Fatalf("expected fit factor to be unknown when role_fit is unavailable: %+v", noFitRes.Factors)
	}
}
