package rankfit

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/bharathvbcr/Vani/internal/eval"
	"github.com/bharathvbcr/Vani/internal/jobinsight"
	"github.com/bharathvbcr/Vani/internal/posting"
)

func buildTestGateSnapshot(t *testing.T, n int) eval.GateSnapshot {
	t.Helper()
	sources := make([]eval.GateSnapshotSource, 0, n)
	for i := 0; i < n; i++ {
		want := i%4 == 0
		verdict := "no"
		fitVal := "partial_fit"
		fitP := 0.20
		sem := 0.20
		cov := 25.0
		age := 20
		if want {
			verdict = "yes"
			fitVal = "strong_fit"
			fitP = 0.85
			sem = 0.90
			cov = 90.0
			age = 1
		} else if i%4 == 1 {
			// Noise postings with high keyword hits but bad semantic/fit so a
			// planted weight regression that over-weights keywords degrades P@K.
			fitVal = "partial_fit"
			fitP = 0.25
			sem = 0.15
			cov = 20.0
			age = 1
		}
		sources = append(sources, eval.GateSnapshotSource{
			Key:        posting.Key(fmt.Sprintf("syn:gate:%03d", i)),
			WouldApply: verdict,
			Source:     fmt.Sprintf("decile:%d", (i%10)+1),
			PSelect:    0.1,
			Inputs: jobinsight.Inputs{
				RoleFit: jobinsight.Slot{
					Value:    fitVal,
					Answered: true,
					P:        fitP,
					HasP:     true,
					Backend:  "d1-ultra",
				},
				Coverage:    cov,
				HasCoverage: true,
				Semantic:    sem,
				HasSemantic: true,
				AgeKnown:    true,
				AgeDays:     age,
				Target:      true,
				TitleHits:   map[bool]int{true: 0, false: 4}[want],
				BodyHits:    map[bool]int{true: 0, false: 8}[want],
			},
		})
	}
	snap, err := eval.BuildGateSnapshot(sources, time.Date(2026, 12, 10, 0, 0, 0, 0, time.UTC))
	if err != nil {
		t.Fatalf("BuildGateSnapshot: %v", err)
	}
	return snap
}

func TestRunGateDetectsWeightAndCalibrationRegressions(t *testing.T) {
	snap := buildTestGateSnapshot(t, 40)
	baseOpt := GateOptions{
		Seed:             1,
		MaxPrecisionDrop: DefaultGateMaxPrecisionDrop,
		MaxBrierRise:     DefaultGateMaxBrierRise,
		RunFit:           false,
		Now:              time.Date(2026, 12, 11, 0, 0, 0, 0, time.UTC),
	}

	// 1. Pin baseline with default weights.
	baseline, err := RunGate(snap, nil, baseOpt)
	if err != nil {
		t.Fatalf("RunGate baseline: %v", err)
	}
	if !baseline.Passed || baseline.HasBaseline {
		t.Fatalf("baseline Passed=%v HasBaseline=%v, want true/false", baseline.Passed, baseline.HasBaseline)
	}
	if len(baseline.Precision) != 6 { // Priority & Relevance x {5, 10, 20}
		t.Fatalf("got %d precision rows, want 6", len(baseline.Precision))
	}
	if len(baseline.Backends) != 1 {
		t.Fatalf("got %d backend rows, want 1", len(baseline.Backends))
	}

	// 2. Identical candidate passes deterministically.
	passRep, err := RunGate(snap, &baseline, baseOpt)
	if err != nil {
		t.Fatalf("RunGate identical: %v", err)
	}
	if !passRep.Passed || len(passRep.Regressions) != 0 {
		t.Fatalf("identical candidate failed: regressions=%+v", passRep.Regressions)
	}

	// 3. Planted weight regression: put almost all weight on Keyword (which
	// anti-correlates with wanted in buildTestGateSnapshot).
	badShares := Shares{Keyword: 0.99, Fit: 0.002, Coverage: 0.002, Semantic: 0.002, Title: 0.002, Employer: 0.002}
	badWeightsFile := File{V: FileVersion, Shares: &badShares}
	wOpt := baseOpt
	wOpt.CandidateFile = &badWeightsFile
	wRep, err := RunGate(snap, &baseline, wOpt)
	if err != nil {
		t.Fatalf("RunGate weight regression: %v", err)
	}
	if wRep.Passed || len(wRep.Regressions) == 0 {
		t.Fatalf("expected weight regression failure, got Passed=%v regressions=%+v", wRep.Passed, wRep.Regressions)
	}
	if !strings.Contains(wRep.Markdown(), "## Regressions") {
		t.Errorf("markdown report missing Regressions section:\n%s", wRep.Markdown())
	}

	// 4. Planted calibration regression: extreme negative bias shifts all p near 0,
	// blowing up Brier score on positive examples.
	badCalFile := File{
		V: FileVersion,
		Calibration: map[string]jobinsight.Calibration{
			"d1-ultra": {A: 0.1, B: -6.0, UsesP: true},
		},
	}
	cOpt := baseOpt
	cOpt.CandidateFile = &badCalFile
	cRep, err := RunGate(snap, &baseline, cOpt)
	if err != nil {
		t.Fatalf("RunGate calibration regression: %v", err)
	}
	if cRep.Passed || len(cRep.Regressions) == 0 {
		t.Fatalf("expected calibration regression failure, got Passed=%v regressions=%+v", cRep.Passed, cRep.Regressions)
	}
	foundBrier := false
	for _, reg := range cRep.Regressions {
		if strings.Contains(reg.Metric, "Brier") {
			foundBrier = true
		}
	}
	if !foundBrier {
		t.Fatalf("expected Brier regression, got %+v", cRep.Regressions)
	}
}
