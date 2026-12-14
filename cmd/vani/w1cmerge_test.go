package main

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/bharathvbcr/Vani/internal/jobinsight"
	"github.com/bharathvbcr/Vani/internal/rankfit"
)

func w1cMergeCur() rankfit.File {
	return rankfit.File{V: rankfit.FileVersion, FittedAt: jobsT0,
		Shares:      &rankfit.Shares{Fit: 0.2, Coverage: 0.5, Semantic: 0.2, Keyword: 0.01, Title: 0.05, Employer: 0.04, KBMatch: 0.1},
		Calibration: map[string]jobinsight.Calibration{"lappi": {B: 0.7}},
		Report: &rankfit.Report{Weights: &rankfit.FitResult{HeldOutPairs: 50, FitAccuracy: 0.8, HandAccuracy: 0.7},
			Platt: map[string]rankfit.PlattFit{"lappi": {N: 30}}}}
}

// A platt-only write keeps the shares but drops their held-out result: it was
// measured under the calibration just replaced, so the reader must see the
// shares as unchecked, not as checked. (Round 1 carried the result over.)
func TestW1cMergePlattOnlyDropsTheSharesHeldOutResult(t *testing.T) {
	cur := w1cMergeCur()
	fitted := rankfit.File{V: rankfit.FileVersion, FittedAt: jobsT0.Add(1),
		Calibration: map[string]jobinsight.Calibration{"lappi": {B: 0.9}},
		Report:      &rankfit.Report{Platt: map[string]rankfit.PlattFit{"lappi": {N: 40}}}}
	got, err := mergeRankfitPart(cur, true, fitted, true, false, calSnapshot{})
	if err != nil {
		t.Fatal(err)
	}
	if got.Shares == nil || *got.Shares != *cur.Shares {
		t.Errorf("shares %+v, want kept", got.Shares)
	}
	if got.Report == nil || got.Report.Weights != nil {
		t.Errorf("report weights %+v, want dropped", got.Report)
	}
	// Unchecked shares stay unused on read, and the message explains why.
	if g := sharesGate(got); !strings.Contains(g, "does not pass the gate") || !strings.Contains(g, "calibration-only fit") {
		t.Errorf("gate verdict %q, want the shares unused with a kept-unchecked explanation", g)
	}
}

// A weights-only fit refuses, writing nothing, when the calibration it was
// evaluated under (read before the fit) is not the one on disk under the lock.
func TestW1cMergeWeightsOnlyRefusesAChangedCalibration(t *testing.T) {
	cur := w1cMergeCur()
	fitted := rankfit.File{V: rankfit.FileVersion, FittedAt: jobsT0.Add(1), Shares: cur.Shares,
		Report: &rankfit.Report{Weights: &rankfit.FitResult{HeldOutPairs: 10}}}
	other := calSnapshot{fallback: map[string]jobinsight.Calibration{"lappi": {B: 0.1}}}
	curSnap := calSnapshot{fallback: cur.Calibration, slots: cur.SlotCalibration}
	if _, err := mergeRankfitPart(cur, true, fitted, false, true, other); err == nil {
		t.Error("merged over a calibration the fit was not evaluated under")
	}
	if _, err := mergeRankfitPart(cur, true, fitted, false, true, calSnapshot{}); err == nil {
		t.Error("merged over a calibration that appeared after the fit read an empty file")
	}
	if _, err := mergeRankfitPart(rankfit.File{}, false, fitted, false, true, other); err == nil {
		t.Error("merged though the file the fit saw is gone")
	}
	if _, err := mergeRankfitPart(cur, true, fitted, false, true, curSnap); err != nil {
		t.Errorf("an unchanged calibration was refused: %v", err)
	}
	// A slot calibration change must also be refused on a weights-only fit.
	curWithSlot := cur
	curWithSlot.SlotCalibration = map[string]map[string]jobinsight.Calibration{"lappi": {"role_fit": {B: 0.5}}}
	if _, err := mergeRankfitPart(curWithSlot, true, fitted, false, true, curSnap); err == nil {
		t.Error("merged over a slot calibration that changed while the fit ran")
	}
	// A fit that also refits the calibration owns it and has nothing to compare.
	if _, err := mergeRankfitPart(cur, true, fitted, true, true, other); err != nil {
		t.Errorf("a full fit was refused: %v", err)
	}

	// Concurrent fit-mode changes must be refused whenever doWeights is true
	// (both --part weights and --part all), while --part platt still merges.
	for _, tc := range []struct {
		name   string
		mutate func(*rankfit.File)
	}{
		{"spare seniority added", func(f *rankfit.File) { f.SpareSeniorityMismatch = []string{"mid"} }},
		{"neutralize toggled", func(f *rankfit.File) { f.SpareSeniorityMismatch = []string{"mid"}; f.NeutralizeSparedFit = true }},
		{"use_domain_fit toggled", func(f *rankfit.File) { f.UseDomainFit = true }},
	} {
		changed := cur
		tc.mutate(&changed)
		if _, err := mergeRankfitPart(changed, true, fitted, false, true, curSnap); err == nil {
			t.Errorf("%s: --part weights merged over changed fit modes", tc.name)
		}
		if _, err := mergeRankfitPart(changed, true, fitted, true, true, curSnap); err == nil {
			t.Errorf("%s: --part all merged over changed fit modes", tc.name)
		}
		plattOnly := rankfit.File{V: rankfit.FileVersion, FittedAt: jobsT0.Add(1),
			Calibration: map[string]jobinsight.Calibration{"lappi": {B: 0.9}},
			Report:      &rankfit.Report{Platt: map[string]rankfit.PlattFit{"lappi": {N: 40}}}}
		if _, err := mergeRankfitPart(changed, true, plattOnly, true, false, curSnap); err != nil {
			t.Errorf("%s: --part platt was refused: %v", tc.name, err)
		}
	}
}

// A weights-only fit is evaluated under the file's calibration and fit modes,
// and a full (--part all) fit starts from hand calibration while still
// propagating the file's active fit modes and config Decide.UseDomainFit.
func TestW1cFitBaseWeightsOnlyCarriesTheFilesCalibration(t *testing.T) {
	path := filepath.Join(t.TempDir(), "rank", "w.json")
	cur := w1cMergeCur()
	cur.SpareSeniorityMismatch = []string{"mid", "senior"}
	cur.NeutralizeSparedFit = true
	cur.UseDomainFit = true
	if err := rankfit.Write(path, cur); err != nil {
		t.Fatal(err)
	}
	base, seen, err := rankfitFitBase(path, false, false)
	if err != nil {
		t.Fatal(err)
	}
	if base.Calibration["lappi"] != (jobinsight.Calibration{B: 0.7}) || seen.fallback["lappi"].B != 0.7 {
		t.Errorf("base calibration %+v, seen %+v; want the file's", base.Calibration, seen)
	}
	if !slices.Equal(base.SpareSeniorityMismatch, cur.SpareSeniorityMismatch) || !base.NeutralizeSparedFit || !base.UseDomainFit {
		t.Errorf("weights-only base modes (%v, %v, %v), want file's", base.SpareSeniorityMismatch, base.NeutralizeSparedFit, base.UseDomainFit)
	}
	if !slices.Equal(seen.spare, cur.SpareSeniorityMismatch) || !seen.neutralize || !seen.useDomainFit {
		t.Errorf("weights-only snapshot modes (%v, %v, %v), want file's", seen.spare, seen.neutralize, seen.useDomainFit)
	}

	hand, handSeen, err := rankfitFitBase(path, true, false)
	if err != nil {
		t.Fatal(err)
	}
	if len(hand.Calibration) != 0 {
		t.Errorf("a platt fit started from calibration %+v", hand.Calibration)
	}
	if !slices.Equal(hand.SpareSeniorityMismatch, cur.SpareSeniorityMismatch) || !hand.NeutralizeSparedFit || !hand.UseDomainFit {
		t.Errorf("full-fit base modes (%v, %v, %v), want file's", hand.SpareSeniorityMismatch, hand.NeutralizeSparedFit, hand.UseDomainFit)
	}
	if !slices.Equal(handSeen.spare, cur.SpareSeniorityMismatch) || !handSeen.neutralize || !handSeen.useDomainFit {
		t.Errorf("full-fit snapshot modes (%v, %v, %v), want file's", handSeen.spare, handSeen.neutralize, handSeen.useDomainFit)
	}

	// Config Decide.UseDomainFit enables UseDomainFit even when the file does
	// not exist or has use_domain_fit false, without polluting the on-disk snapshot.
	if b, s, err := rankfitFitBase(filepath.Join(t.TempDir(), "none.json"), false, false); err != nil || len(s.fallback) != 0 || len(b.Calibration) != 0 || b.UseDomainFit {
		t.Errorf("no file: %+v %+v %v", b.Calibration, s, err)
	}
	if b, s, err := rankfitFitBase(filepath.Join(t.TempDir(), "none.json"), true, true); err != nil || !b.UseDomainFit || s.useDomainFit {
		t.Errorf("no file with config useDomainFit: base.UseDomainFit=%v snap.useDomainFit=%v err=%v", b.UseDomainFit, s.useDomainFit, err)
	}

	bad := filepath.Join(t.TempDir(), "bad.json")
	if err := os.WriteFile(bad, []byte(`{"v":1,`), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, _, err := rankfitFitBase(bad, false, false); err == nil {
		t.Error("a malformed file was not refused for weights-only")
	}
	if _, _, err := rankfitFitBase(bad, true, false); err == nil {
		t.Error("a malformed file was not refused for full fit")
	}
}
