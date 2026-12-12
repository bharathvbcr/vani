package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/bharathvbcr/Vani/internal/config"
	"github.com/bharathvbcr/Vani/internal/eval"
	"github.com/bharathvbcr/Vani/internal/feedback"
	"github.com/bharathvbcr/Vani/internal/jobinsight"
	"github.com/bharathvbcr/Vani/internal/ledger"
	"github.com/bharathvbcr/Vani/internal/posting"
	"github.com/bharathvbcr/Vani/internal/rankfit"
)

const w4dGateMsg = "shares present but their held-out result does not pass the gate"

// w4dResult is a held-out result that Beats(): enough pairs and a gain
// interval above 0.
func w4dResult() *rankfit.FitResult {
	return &rankfit.FitResult{Shares: gateShares, FitAccuracy: 0.66, HandAccuracy: 0.60, HeldOutPairs: 400,
		GainLo: 0.01, GainHi: 0.11, Resamples: 1000}
}

func w4dReport(mod func(*rankfit.FitResult)) *rankfit.Report {
	r := w4dResult()
	if mod != nil {
		mod(r)
	}
	return &rankfit.Report{Weights: r}
}

// The read check is Beats(), not "fitted accuracy is not below hand accuracy":
// each stored result below passes the old check and fails the write gate, so
// its shares do not rank.
func TestW4dReadGateIsBeats(t *testing.T) {
	if !w4dResult().Beats() {
		t.Fatal("setup: the passing result does not Beat")
	}
	for name, tc := range map[string]struct {
		mod    func(*rankfit.FitResult)
		reason string
	}{
		"gain interval spans 0": {func(r *rankfit.FitResult) { r.GainLo = -0.02 }, "does not clear 0"},
		"never evaluated":       {func(r *rankfit.FitResult) { r.Resamples = 0 }, "never evaluated"},
		"too few pairs":         {func(r *rankfit.FitResult) { r.HeldOutPairs = rankfit.MinHeldOutPairs - 1 }, "held-out pairs"},
		"too few scored pairs": {func(r *rankfit.FitResult) {
			r.Stratified, r.ScoredPairs = true, rankfit.MinScoredStratumPairs-1
		}, "scored-stratum"},
	} {
		t.Run(name, func(t *testing.T) {
			rep := w4dReport(tc.mod)
			if r := rep.Weights; r.FitAccuracy < r.HandAccuracy || r.HeldOutPairs <= 0 {
				t.Fatal("setup: this result would fail the old read check too")
			}
			cfg := gateFile(t, "w.json", rankfit.File{Shares: &gateShares, Report: rep})
			w, used, warn := rankWeights(cfg)
			if w != nil || used != rankWeightsHand || !strings.Contains(warn, w4dGateMsg) || !strings.Contains(warn, tc.reason) {
				t.Errorf("w %v used %q warn %q: shares failing Beats ranked, or the reason is missing (%q)", w, used, warn, tc.reason)
			}
		})
	}
	// The result that Beats ranks, checked.
	cfg := gateFile(t, "ok.json", rankfit.File{Shares: &gateShares, Report: w4dReport(nil)})
	if w, _, warn, checked := rankWeightsChecked(cfg); w == nil || w.Keyword <= jobinsight.DefaultWeights().Keyword || warn != "" || !checked {
		t.Errorf("a passing result: %+v %q %v", w, warn, checked)
	}
}

// Shares with no held-out result at all (a platt-only write drops it) stay
// unused, with the same message; the calibration the file also carries ranks.
func TestW4dUncheckedSharesAreNotUsed(t *testing.T) {
	cal := map[string]jobinsight.Calibration{"d1-ultra": {B: 1.5}}
	hand := jobinsight.DefaultWeights()
	for name, rep := range map[string]*rankfit.Report{"no report": nil, "report without weights": {Labels: 9}} {
		t.Run(name, func(t *testing.T) {
			cfg := gateFile(t, "w.json", rankfit.File{Shares: &gateShares, Calibration: cal, Report: rep})
			w, used, warn := rankWeights(cfg)
			if w == nil || w.Keyword != hand.Keyword || w.Calibration["d1-ultra"].B != 1.5 {
				t.Fatalf("shares used unchecked or calibration lost: %+v", w)
			}
			if used != "fitted 2026-10-18 (calibration only; shares refused)" || !strings.Contains(warn, w4dGateMsg) {
				t.Errorf("used %q warn %q", used, warn)
			}
		})
	}
	// With nothing else in the file the hand weights rank outright.
	cfg := gateFile(t, "only.json", rankfit.File{Shares: &gateShares})
	if w, used, warn := rankWeights(cfg); w != nil || used != rankWeightsHand || !strings.Contains(warn, w4dGateMsg) {
		t.Errorf("shares only: %v %q %q", w, used, warn)
	}
}

// status --json says, per part of the file, whether it is in use and why not.
func TestW4dStatusSaysWhichPartsAreInUse(t *testing.T) {
	cfgPath, _ := setup(t)
	mustCode(t, 0, "init")
	type part struct {
		Part   string `json:"part"`
		InUse  bool   `json:"in_use"`
		Reason string `json:"reason"`
	}
	partsOf := func(path string) (map[string]part, string) {
		t.Helper()
		cfg := config.Default()
		cfg.RankWeightsFile = path
		if err := config.Save(cfgPath, cfg); err != nil {
			t.Fatal(err)
		}
		o, _ := mustCode(t, 0, "status", "--json")
		var s struct {
			RankWeights struct {
				Parts []part `json:"parts"`
			} `json:"rank_weights"`
		}
		if err := json.Unmarshal([]byte(o), &s); err != nil {
			t.Fatal(err)
		}
		m := map[string]part{}
		for _, p := range s.RankWeights.Parts {
			m[p.Part] = p
		}
		txt, _ := mustCode(t, 0, "status")
		return m, txt
	}
	cal := map[string]jobinsight.Calibration{"d1-ultra": {B: 1.5}}

	// Shares that fail the gate: shares not in use with the reason, calibration in use.
	cfg := gateFile(t, "w.json", rankfit.File{Shares: &gateShares, Calibration: cal,
		Report: w4dReport(func(r *rankfit.FitResult) { r.GainLo = -0.01 })})
	m, txt := partsOf(cfg.RankWeightsFile)
	if p := m["shares"]; p.InUse || !strings.Contains(p.Reason, w4dGateMsg) {
		t.Errorf("shares part %+v", p)
	}
	if p := m["calibration"]; !p.InUse || p.Reason != "" {
		t.Errorf("calibration part %+v", p)
	}
	if !strings.Contains(txt, w4dGateMsg) {
		t.Errorf("text status:\n%s", txt)
	}

	// Shares that pass, in a file whose report gained a field.
	good := gateFile(t, "g.json", rankfit.File{Shares: &gateShares, Report: w4dReport(nil)})
	b, err := os.ReadFile(good.RankWeightsFile)
	if err != nil {
		t.Fatal(err)
	}
	extra := filepath.Join(t.TempDir(), "extra.json")
	if err := os.WriteFile(extra, []byte(strings.Replace(string(b), `"report": {`, `"report": {"newer_field": 1,`, 1)), 0o600); err != nil {
		t.Fatal(err)
	}
	m, txt = partsOf(extra)
	if p := m["shares"]; !p.InUse || p.Reason != "" {
		t.Errorf("shares part %+v", p)
	}
	if p := m["report"]; !p.InUse || !strings.Contains(p.Reason, "newer_field") {
		t.Errorf("report part %+v", p)
	}
	if !strings.Contains(txt, "newer_field") {
		t.Errorf("text status does not note the ignored report field:\n%s", txt)
	}

	// An unknown field in shares refuses the file, and status names the part.
	bad := filepath.Join(t.TempDir(), "bad.json")
	if err := os.WriteFile(bad, []byte(strings.Replace(string(b), `"fit":`, `"extra": 1, "fit":`, 1)), 0o600); err != nil {
		t.Fatal(err)
	}
	m, txt = partsOf(bad)
	if p := m["shares"]; p.InUse || !strings.Contains(p.Reason, "unknown field") {
		t.Errorf("refused shares part %+v (parts %+v)", p, m)
	}
	if !strings.Contains(txt, "could not be used") {
		t.Errorf("text status:\n%s", txt)
	}
}

func w4dStratifiedResult() *rankfit.FitResult {
	r := w4dResult()
	r.Stratified = true
	r.ScoredPairs = rankfit.MinScoredStratumPairs
	r.ScoredItems = 16
	r.ScoredGainLo = 0
	r.ScoredGainHi = 0.05
	r.Strata = []rankfit.StratumAccuracy{
		{Stratum: rankfit.StratumDropped, Pairs: 250, FitAccuracy: 0.70, HandAccuracy: 0.58},
		{Stratum: "mixed", Pairs: 100, FitAccuracy: 0.65, HandAccuracy: 0.60},
		{Stratum: rankfit.StratumScored, Pairs: rankfit.MinScoredStratumPairs, FitAccuracy: 0.62, HandAccuracy: 0.62},
	}
	return r
}

// Stratified weights files must enforce scored-stratum non-regression and valid
// scored-stratum accuracies in sharesGate, while keeping valid calibration and
// surfacing the refusal reason in `vani status`.
func TestW4dStratifiedSharesGateAndStatus(t *testing.T) {
	if !w4dStratifiedResult().Beats() {
		t.Fatalf("setup: stratified boundary result does not Beat: %s", w4dStratifiedResult().NoGainReason())
	}
	// Valid stratified result with boundary ScoredGainLo == 0 passes.
	okCfg := gateFile(t, "ok-strat.json", rankfit.File{Shares: &gateShares, Report: &rankfit.Report{Weights: w4dStratifiedResult()}})
	if w, _, warn, checked := rankWeightsChecked(okCfg); w == nil || w.Keyword <= jobinsight.DefaultWeights().Keyword || warn != "" || !checked {
		t.Fatalf("valid stratified result refused: w=%+v warn=%q checked=%v", w, warn, checked)
	}

	cal := map[string]jobinsight.Calibration{"d1-ultra": {B: 1.5}}
	hand := jobinsight.DefaultWeights()
	for name, tc := range map[string]struct {
		mod    func(*rankfit.FitResult)
		reason string
	}{
		"missing scored stratum": {func(r *rankfit.FitResult) {
			r.Strata = []rankfit.StratumAccuracy{{Stratum: rankfit.StratumDropped, Pairs: 350, FitAccuracy: 0.70, HandAccuracy: 0.58}}
		}, "scored-stratum"},
		"scored stratum regressed": {func(r *rankfit.FitResult) {
			r.Strata[2].FitAccuracy, r.Strata[2].HandAccuracy = 0.58, 0.62
		}, "scored-stratum"},
		"scored gain interval below 0": {func(r *rankfit.FitResult) {
			r.ScoredGainLo = -0.01
		}, "scored-stratum"},
		"scored accuracy above 1": {func(r *rankfit.FitResult) {
			r.Strata[2].FitAccuracy, r.Strata[2].HandAccuracy = 1.2, 0.60
		}, "scored-stratum"},
		"scored accuracy negative": {func(r *rankfit.FitResult) {
			r.Strata[2].FitAccuracy, r.Strata[2].HandAccuracy = -0.1, -0.2
		}, "scored-stratum"},
		"scored accuracy zero": {func(r *rankfit.FitResult) {
			r.Strata[2].FitAccuracy, r.Strata[2].HandAccuracy = 0, 0
		}, "scored-stratum"},
	} {
		t.Run(name, func(t *testing.T) {
			r := w4dStratifiedResult()
			tc.mod(r)
			cfg := gateFile(t, "w.json", rankfit.File{Shares: &gateShares, Calibration: cal, Report: &rankfit.Report{Weights: r}})
			w, used, warn := rankWeights(cfg)
			if w == nil || w.Keyword != hand.Keyword || w.Calibration["d1-ultra"].B != 1.5 {
				t.Fatalf("shares used or calibration lost: %+v", w)
			}
			if used != "fitted 2026-10-18 (calibration only; shares refused)" || !strings.Contains(warn, w4dGateMsg) || !strings.Contains(warn, tc.reason) {
				t.Errorf("used %q warn %q: want refusal containing %q", used, warn, tc.reason)
			}
		})
	}

	// Verify `vani status` surfaces the scored-stratum refusal while keeping calibration in use.
	cfgPath, _ := setup(t)
	mustCode(t, 0, "init")
	reg := w4dStratifiedResult()
	reg.Strata[2].FitAccuracy, reg.Strata[2].HandAccuracy = 0.55, 0.62
	wCfg := gateFile(t, "reg.json", rankfit.File{Shares: &gateShares, Calibration: cal, Report: &rankfit.Report{Weights: reg}})
	cfg := config.Default()
	cfg.RankWeightsFile = wCfg.RankWeightsFile
	if err := config.Save(cfgPath, cfg); err != nil {
		t.Fatal(err)
	}
	txt, _ := mustCode(t, 0, "status")
	if !strings.Contains(txt, "scored-stratum") || !strings.Contains(txt, "calibration only; shares refused") {
		t.Errorf("status text missing scored-stratum refusal:\n%s", txt)
	}
}

// `vani rankfit --part weights` prints the scored-stratum gain interval when
// stratified and writes no weights file when the scored-stratum guard fails.
func TestRankfitWeightsPrintsScoredIntervalAndBlocksRegression(t *testing.T) {
	_, stateDir := setup(t)
	fixedNow(t)
	mustCode(t, 0, "init")

	// Seed a stratified dataset where scored postings follow the hand weights
	// (fit > coverage) while dropped postings strongly prefer coverage over fit,
	// so pooled accuracy gains while StratumScored regresses.
	s, err := eval.NewStore(filepath.Join(stateDir, "eval", "labels"), filepath.Join(stateDir, "eval", "text"))
	if err != nil {
		t.Fatal(err)
	}
	fits := []string{"strong_fit", "partial_fit", "adjacent"}
	// The weight fit post-stratifies sampled judgments by the ledger's pool per
	// audit cell, so the dropped cell is named as eval.AuditCell names a dropped
	// record with no triage readings, and the ledger below gives it a pool far
	// larger than the kept one (as on live data), which lets the dropped pairs
	// carry the pooled accuracy.
	droppedCell := eval.DroppedPrefix + "unknown:other"
	var rows []feedback.Impression
	addItem := func(id string, cov float64, fitIdx int, verdict, src string, p float64) {
		in := jobinsight.Inputs{
			RoleFit:     jobinsight.Slot{Value: fits[fitIdx], Answered: true, HasP: true, P: 0.9},
			Coverage:    cov,
			HasCoverage: true,
			AgeKnown:    true,
			AgeDays:     2,
		}
		k := posting.Key(id)
		if err := s.Put(eval.Entry{Key: k, Labels: map[string]string{eval.WouldApply: verdict}, Source: src, PSelect: p}); err != nil {
			t.Fatal(err)
		}
		rows = append(rows, feedback.Impression{
			At: jobsT0, SlateID: "audit-reg", Surface: feedback.SurfaceAudit, Key: k, Position: len(rows) + 1,
			Source: src, PSelect: p, Scores: feedback.ScoresOf(jobinsight.Score(in)),
		})
	}
	// Scored stratum: RoleFit decides the verdict (hand weights get this right),
	// while Coverage is anti-correlated with the verdict.
	for i := range 90 {
		switch i % 3 {
		case 0:
			addItem(fmt.Sprintf("gh:sc:%04d", i), 15, 0, "yes", "decile:5", 0.5)
		case 1:
			addItem(fmt.Sprintf("gh:sc:%04d", i), 50, 1, "maybe", "decile:5", 0.5)
		default:
			addItem(fmt.Sprintf("gh:sc:%04d", i), 85, 2, "no", "decile:5", 0.5)
		}
	}
	// Dropped stratum (larger): Coverage decides the verdict while RoleFit is
	// anti-correlated, so the fitted shares shift heavily onto Coverage.
	for i := range 360 {
		switch i % 3 {
		case 0:
			addItem(fmt.Sprintf("gh:dr:%04d", i), 90, 2, "yes", droppedCell, 0.5)
		case 1:
			addItem(fmt.Sprintf("gh:dr:%04d", i), 50, 1, "maybe", droppedCell, 0.5)
		default:
			addItem(fmt.Sprintf("gh:dr:%04d", i), 10, 0, "no", droppedCell, 0.5)
		}
	}
	for len(rows) > 0 {
		m := min(len(rows), feedback.MaxAppend)
		if _, err := feedback.AppendImpressions(context.Background(), stateDir, rows[:m]); err != nil {
			t.Fatal(err)
		}
		rows = rows[m:]
	}

	var evs []ledger.Event
	pool := func(id string, st posting.Status) {
		k := posting.Key(id)
		evs = append(evs, ledger.Event{V: 1, At: jobsT0, Key: k, Status: st,
			Posting: &posting.Posting{Key: k, ATS: "gh", Company: "Acme", Title: "Engineer", Description: "Build things."}})
	}
	for i := range 90 {
		pool(fmt.Sprintf("gh:sc:%04d", i), posting.Scored)
	}
	for i := range 360 {
		pool(fmt.Sprintf("gh:dr:%04d", i), posting.Dropped)
	}
	for i := range 1500 {
		pool(fmt.Sprintf("gh:pool:%04d", i), posting.Dropped)
	}
	l, err := ledger.Open(filepath.Join(stateDir, "ledger"))
	if err != nil {
		t.Fatal(err)
	}
	if err := l.AppendBatch(context.Background(), evs); err != nil {
		t.Fatal(err)
	}
	if err := l.Close(); err != nil {
		t.Fatal(err)
	}

	o, e := mustCode(t, 1, "rankfit", "--part", "weights")
	if !strings.Contains(o, "scored-stratum gain interval") {
		t.Errorf("output missing scored-stratum gain interval:\n%s", o)
	}
	if !strings.Contains(o, "no gain:") || !strings.Contains(o, "scored-stratum") {
		t.Errorf("output missing scored-stratum no-gain reason:\n%s", o)
	}
	if !strings.Contains(e, errRankfitNoGain.Error()) {
		t.Errorf("stderr %q does not contain errRankfitNoGain", e)
	}
	if _, err := os.Stat(weightsPath(stateDir)); !os.IsNotExist(err) {
		t.Fatalf("weights file was written despite scored-stratum regression: %v", err)
	}
}
