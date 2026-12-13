package main

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/bharathvbcr/Vani/internal/config"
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
}

// A weights-only fit is evaluated under the file's calibration, not none.
func TestW1cFitBaseWeightsOnlyCarriesTheFilesCalibration(t *testing.T) {
	path := filepath.Join(t.TempDir(), "rank", "w.json")
	if err := rankfit.Write(path, w1cMergeCur()); err != nil {
		t.Fatal(err)
	}
	base, seen, err := rankfitFitBase(path, false, config.Config{})
	if err != nil {
		t.Fatal(err)
	}
	if base.Calibration["lappi"] != (jobinsight.Calibration{B: 0.7}) || seen.fallback["lappi"].B != 0.7 {
		t.Errorf("base calibration %+v, seen %+v; want the file's", base.Calibration, seen)
	}
	hand, _, err := rankfitFitBase(path, true, config.Config{})
	if err != nil {
		t.Fatal(err)
	}
	if len(hand.Calibration) != 0 {
		t.Errorf("a platt fit started from calibration %+v", hand.Calibration)
	}
	if b, s, err := rankfitFitBase(filepath.Join(t.TempDir(), "none.json"), false, config.Config{}); err != nil || len(s.fallback) != 0 || len(b.Calibration) != 0 {
		t.Errorf("no file: %+v %+v %v", b.Calibration, s, err)
	}
	bad := filepath.Join(t.TempDir(), "bad.json")
	if err := os.WriteFile(bad, []byte(`{"v":1,`), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, _, err := rankfitFitBase(bad, false, config.Config{}); err == nil {
		t.Error("a malformed file was not refused")
	}
	if _, _, err := rankfitFitBase(bad, true, config.Config{}); err == nil {
		t.Error("a malformed file was not refused on a full run")
	}
}

// Both full and weights-only runs preserve UseDomainFit, SpareSeniorityMismatch,
// and NeutralizeSparedFit from the weights file, and overlay cfg.Decide.UseDomainFit.
func TestRankfitFitBasePreservesSeniorityAndDomainFlags(t *testing.T) {
	path := filepath.Join(t.TempDir(), "rank", "w.json")
	cur := w1cMergeCur()
	cur.UseDomainFit = true
	cur.SpareSeniorityMismatch = []string{"mid", "senior"}
	cur.NeutralizeSparedFit = true
	if err := rankfit.Write(path, cur); err != nil {
		t.Fatal(err)
	}

	for _, doPlatt := range []bool{false, true} {
		base, snap, err := rankfitFitBase(path, doPlatt, config.Config{})
		if err != nil {
			t.Fatalf("doPlatt=%v: %v", doPlatt, err)
		}
		if !base.UseDomainFit || !base.NeutralizeSparedFit || !slices.Equal(base.SpareSeniorityMismatch, []string{"mid", "senior"}) {
			t.Errorf("doPlatt=%v: flags = (domain=%v, spare=%v, neutralize=%v), want (true, [mid senior], true)",
				doPlatt, base.UseDomainFit, base.SpareSeniorityMismatch, base.NeutralizeSparedFit)
		}
		if !snap.matchesFlags(cur) {
			t.Errorf("doPlatt=%v: snapshot %+v did not match file flags", doPlatt, snap)
		}
		if doPlatt && len(base.Calibration) != 0 {
			t.Errorf("doPlatt=true: expected empty calibration, got %+v", base.Calibration)
		}
		if !doPlatt && base.Calibration["lappi"] != (jobinsight.Calibration{B: 0.7}) {
			t.Errorf("doPlatt=false: expected file calibration, got %+v", base.Calibration)
		}
	}

	// cfg.Decide.UseDomainFit overlays true even when the file does not set it or does not exist.
	cfgDomain := config.Config{}
	cfgDomain.Decide.UseDomainFit = true
	noFile := filepath.Join(t.TempDir(), "missing.json")
	base, _, err := rankfitFitBase(noFile, true, cfgDomain)
	if err != nil {
		t.Fatal(err)
	}
	if !base.UseDomainFit {
		t.Error("missing file with cfg.Decide.UseDomainFit=true: base.UseDomainFit = false, want true")
	}

	plainPath := filepath.Join(t.TempDir(), "rank", "plain.json")
	if err := rankfit.Write(plainPath, w1cMergeCur()); err != nil {
		t.Fatal(err)
	}
	base, snap, err := rankfitFitBase(plainPath, false, cfgDomain)
	if err != nil {
		t.Fatal(err)
	}
	if !base.UseDomainFit {
		t.Error("existing file without use_domain_fit + cfg.Decide.UseDomainFit=true: base.UseDomainFit = false, want true")
	}
	if snap.useDomainFit {
		t.Error("snapshot recorded config's UseDomainFit instead of the file's")
	}
}

// A weight fit (weights-only or full) refuses to write when UseDomainFit,
// SpareSeniorityMismatch, or NeutralizeSparedFit changed on disk while it ran.
func TestMergeRankfitPartRefusesChangedSeniorityOrDomainFlags(t *testing.T) {
	baseCur := w1cMergeCur()
	baseCur.SpareSeniorityMismatch = []string{"senior"}
	fitted := rankfit.File{V: rankfit.FileVersion, FittedAt: jobsT0.Add(1), Shares: baseCur.Shares,
		Calibration: baseCur.Calibration,
		Report:      &rankfit.Report{Weights: &rankfit.FitResult{HeldOutPairs: 10}}}
	snap := calSnapshot{
		fallback:       baseCur.Calibration,
		slots:          baseCur.SlotCalibration,
		spareSeniority: []string{"senior"},
	}

	mutations := map[string]func(*rankfit.File){
		"use_domain_fit changed":        func(f *rankfit.File) { f.UseDomainFit = true },
		"spare_seniority changed":       func(f *rankfit.File) { f.SpareSeniorityMismatch = []string{"mid", "senior"} },
		"spare_seniority cleared":       func(f *rankfit.File) { f.SpareSeniorityMismatch = nil },
		"neutralize_spared_fit changed": func(f *rankfit.File) { f.NeutralizeSparedFit = true },
	}
	for name, mutate := range mutations {
		for _, doPlatt := range []bool{false, true} {
			cur := baseCur
			mutate(&cur)
			if _, err := mergeRankfitPart(cur, true, fitted, doPlatt, true, snap); err == nil {
				t.Errorf("%s (doPlatt=%v): merged despite changed flags", name, doPlatt)
			}
		}
	}

	// Unchanged flags succeed for both weights-only and full fits.
	for _, doPlatt := range []bool{false, true} {
		if _, err := mergeRankfitPart(baseCur, true, fitted, doPlatt, true, snap); err != nil {
			t.Errorf("unchanged flags (doPlatt=%v): %v", doPlatt, err)
		}
	}

	// Platt-only runs do not fit weights and are not blocked by flag changes.
	changed := baseCur
	changed.NeutralizeSparedFit = true
	if _, err := mergeRankfitPart(changed, true, fitted, true, false, snap); err != nil {
		t.Errorf("platt-only refused on flag change: %v", err)
	}
}
