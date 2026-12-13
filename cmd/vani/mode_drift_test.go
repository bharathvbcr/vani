package main

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/bharathvbcr/Vani/internal/config"
	"github.com/bharathvbcr/Vani/internal/eval"
	"github.com/bharathvbcr/Vani/internal/feedback"
	"github.com/bharathvbcr/Vani/internal/jobinsight"
	"github.com/bharathvbcr/Vani/internal/ledger"
	"github.com/bharathvbcr/Vani/internal/posting"
	"github.com/bharathvbcr/Vani/internal/rankfit"
)

func modeDriftRecord(key, title, roleFit, domainFit, seniority string, at time.Time) ledger.Record {
	return ledger.Record{
		Key:       posting.Key(key),
		Status:    posting.Scored,
		FirstSeen: at,
		Posting:   posting.Posting{Key: posting.Key(key), Title: title, Company: "Acme"},
		Annotations: map[string]string{
			"triage.role_fit":           roleFit,
			"triage.role_fit.reading":   "answered",
			"triage.role_fit.backend":   "d1.3-ultra",
			"triage.role_fit.p":         "0.90",
			"triage.domain_fit":         domainFit,
			"triage.domain_fit.reading": "answered",
			"triage.domain_fit.backend": "d1.3-ultra",
			"triage.domain_fit.p":       "0.90",
			"triage.seniority":          seniority,
			"triage.seniority.reading":  "answered",
			"triage.seniority.p":        "0.90",
		},
	}
}

// TestRankfitItemsModeDriftRescoring verifies:
// - legacy (empty FitMode) and mismatched-mode impressions rescore from the ledger when non-default modes are active;
// - matching-mode impressions reuse recorded scores directly (preserving the recorded factor values);
// - default fit modes treat empty FitMode on legacy impressions as matching (no rescoring);
// - cross-mode impressions absent from the ledger fall back to ItemFromScores rather than dropping the label.
func TestRankfitItemsModeDriftRescoring(t *testing.T) {
	cfgPath, stateDir := setup(t)
	mustCode(t, 0, "init")
	e := &env{configPath: cfgPath, stateDir: stateDir, stdout: &bytes.Buffer{}, stderr: &bytes.Buffer{}}

	t0 := time.Date(2026, 12, 11, 0, 0, 0, 0, time.UTC)
	recLegacy := modeDriftRecord("gh:a:legacy", "Senior ML Systems Engineer", "mismatch_seniority", "strong_fit", "senior", t0)
	recMismatched := modeDriftRecord("gh:a:mismatch", "Staff Inference Engineer", "mismatch_seniority", "strong_fit", "senior", t0)
	recMatching := modeDriftRecord("gh:a:match", "Senior AI Platform Engineer", "mismatch_seniority", "strong_fit", "senior", t0)
	snap := ledger.Snapshot{Records: []ledger.Record{recLegacy, recMismatched, recMatching}}

	// Build active base with SpareSeniorityMismatch + NeutralizeSparedFit.
	neutBase := jobinsight.DefaultWeights()
	neutBase.SpareSeniorityMismatch = []string{"mid", "senior"}
	neutBase.NeutralizeSparedFit = true
	neutMode := feedback.FitModeOf(neutBase)

	// Recorded scores:
	// - legacy: empty FitMode, fit=0.25 (stale reading from before mode toggle)
	// - mismatched: different FitMode ("domain_fit"), fit=0.25
	// - matching: same FitMode as neutBase, distinct recorded semantic=0.77 so we can prove it was reused
	// - absent: cross-mode impression with no ledger record (must fall back to ItemFromScores)
	legacyScores := feedback.Scores{Priority: 50, Relevance: 50, Factors: map[string]float64{"gate": 0.5, "fresh": 1, "fit": 0.25, "fit_conf": 0.9}}
	mismatchedScores := feedback.Scores{Priority: 50, Relevance: 50, FitMode: "domain_fit", Factors: map[string]float64{"gate": 0.5, "fresh": 1, "fit": 0.25, "fit_conf": 0.9}}
	matchingScores := feedback.Scores{Priority: 60, Relevance: 60, FitMode: neutMode, Factors: map[string]float64{"gate": 1, "fresh": 1, "fit_neutral": 1, "semantic": 0.77, "semantic_conf": 1}}
	absentScores := feedback.Scores{Priority: 40, Relevance: 40, Factors: map[string]float64{"gate": 1, "fresh": 1, "semantic": 0.33, "semantic_conf": 1}}

	targets := map[posting.Key]rankfit.Target{
		recLegacy.Key:     {Grade: rankfit.GradeYes, Judged: true, Scores: &legacyScores},
		recMismatched.Key: {Grade: rankfit.GradeYes, Judged: true, Scores: &mismatchedScores},
		recMatching.Key:   {Grade: rankfit.GradeMaybe, Judged: true, Scores: &matchingScores},
		"gh:a:absent":     {Grade: rankfit.GradeNo, Judged: true, Scores: &absentScores},
	}

	items, recorded, rescored, absent, err := e.rankfitItems(snap, nil, targets, neutBase)
	if err != nil {
		t.Fatal(err)
	}
	if rescored != 2 || recorded != 2 || absent != 0 || len(items) != 4 {
		t.Fatalf("neutBase counts: items=%d recorded=%d rescored=%d absent=%d; want 4, 2, 2, 0", len(items), recorded, rescored, absent)
	}
	byKey := map[string]rankfit.Item{}
	for _, it := range items {
		byKey[it.Key] = it
	}
	// Legacy and mismatched postings were rescored under neutBase: spared mismatch_seniority -> Present[PartFit]=false, Gate=1.
	for _, k := range []string{string(recLegacy.Key), string(recMismatched.Key)} {
		it := byKey[k]
		if it.Present[rankfit.PartFit] || it.Known[rankfit.PartFit] || it.Gate != 1 {
			t.Errorf("%s not rescored under neutBase: Present[fit]=%v Known[fit]=%v Gate=%v", k, it.Present[rankfit.PartFit], it.Known[rankfit.PartFit], it.Gate)
		}
	}
	// Matching posting reused recorded scores directly (preserving semantic=0.77 and Present[PartFit]=false).
	if it := byKey[string(recMatching.Key)]; it.Value[rankfit.PartSemantic] != 0.77 || it.Present[rankfit.PartFit] {
		t.Errorf("matching impression was not reused: semantic=%v Present[fit]=%v", it.Value[rankfit.PartSemantic], it.Present[rankfit.PartFit])
	}
	// Absent posting fell back to ItemFromScores rather than being dropped.
	if it := byKey["gh:a:absent"]; it.Value[rankfit.PartSemantic] != 0.33 {
		t.Errorf("absent cross-mode impression did not fall back to ItemFromScores: %+v", it)
	}

	// Under UseDomainFit, legacy impression rescores to domain_fit=strong_fit (Value[PartFit]=1, Known[PartFit]=true).
	dfBase := jobinsight.DefaultWeights()
	dfBase.UseDomainFit = true
	dfItems, dfRec, dfRescored, dfAbsent, err := e.rankfitItems(snap, nil, map[posting.Key]rankfit.Target{
		recLegacy.Key: {Grade: rankfit.GradeYes, Judged: true, Scores: &legacyScores},
	}, dfBase)
	if err != nil {
		t.Fatal(err)
	}
	if dfRec != 0 || dfRescored != 1 || dfAbsent != 0 || len(dfItems) != 1 {
		t.Fatalf("dfBase counts: items=%d recorded=%d rescored=%d absent=%d", len(dfItems), dfRec, dfRescored, dfAbsent)
	}
	if !dfItems[0].Known[rankfit.PartFit] || dfItems[0].Value[rankfit.PartFit] <= 0.5 {
		t.Errorf("UseDomainFit rescore did not use domain_fit=strong_fit: Known=%v Value=%v", dfItems[0].Known[rankfit.PartFit], dfItems[0].Value[rankfit.PartFit])
	}

	// Under default fit modes, empty FitMode on legacy impressions is treated as matching (no rescoring).
	defItems, defRec, defRescored, defAbsent, err := e.rankfitItems(snap, nil, map[posting.Key]rankfit.Target{
		recLegacy.Key: {Grade: rankfit.GradeYes, Judged: true, Scores: &legacyScores},
	}, jobinsight.DefaultWeights())
	if err != nil {
		t.Fatal(err)
	}
	if defRec != 1 || defRescored != 0 || defAbsent != 0 || len(defItems) != 1 || defItems[0].Value[rankfit.PartFit] != 0.25 {
		t.Fatalf("default mode triggered unexpected rescore: rec=%d rescored=%d absent=%d fit=%v", defRec, defRescored, defAbsent, defItems[0].Value[rankfit.PartFit])
	}
}

// TestRelevanceInheritsRescoredItemsForPartAUC verifies that `vani relevance --json`
// rescores legacy impressions under active UseDomainFit so BuildPartAUC reflects
// domain_fit while preserving existing JSON output fields.
func TestRelevanceInheritsRescoredItemsForPartAUC(t *testing.T) {
	cfgPath, stateDir := setup(t)
	mustCode(t, 0, "init")

	// Enable Decide.UseDomainFit in config.json.
	cfg, err := config.Load(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	cfg.Decide.UseDomainFit = true
	rawCfg, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(cfgPath, rawCfg, 0o600); err != nil {
		t.Fatal(err)
	}

	// Seed 6 ledger postings: 3 wanted (role_fit=mismatch_seniority, domain_fit=strong_fit)
	// and 3 unwanted (role_fit=strong_fit, domain_fit=mismatch_domain).
	// Legacy impressions recorded the old role_fit scores (reversing fit AUC to 0.0).
	// Under UseDomainFit, rescoring flips fit AUC to 1.0.
	t0 := time.Date(2026, 12, 11, 0, 0, 0, 0, time.UTC)
	l, err := ledger.Open(filepath.Join(stateDir, "ledger"))
	if err != nil {
		t.Fatal(err)
	}
	es, err := eval.NewStore(filepath.Join(stateDir, "eval", "labels"), filepath.Join(stateDir, "eval", "text"))
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	var imps []feedback.Impression
	for i := 1; i <= 6; i++ {
		want := i <= 3
		key := posting.Key("gh:a:" + string(rune('0'+i)))
		rf, df, label := "strong_fit", "mismatch_domain", "no"
		oldFit := 1.0
		if want {
			rf, df, label = "mismatch_seniority", "strong_fit", "yes"
			oldFit = 0.0
		}
		rec := modeDriftRecord(string(key), "Senior ML Engineer", rf, df, "senior", t0)
		p := rec.Posting
		if err := l.Append(ctx, ledger.Event{
			V: 1, At: t0, Key: key, Status: posting.Scored, Posting: &p, Annotations: rec.Annotations,
		}); err != nil {
			t.Fatal(err)
		}
		if err := es.Put(eval.Entry{
			Key: key, Source: "decile:5", PSelect: 0.5,
			Labels: map[string]string{eval.WouldApply: label},
		}); err != nil {
			t.Fatal(err)
		}
		// Legacy impression without FitMode, carrying the stale role_fit value.
		imps = append(imps, feedback.Impression{
			At: t0, SlateID: "2026-12-10", Surface: feedback.SurfaceDigest, Section: feedback.SectionRanked,
			Key: key, Position: i,
			Scores: feedback.Scores{
				Priority: 50, Relevance: 50,
				Factors: map[string]float64{"gate": 1, "fresh": 1, "fit": oldFit, "fit_conf": 0.9},
			},
		})
	}
	if _, err := feedback.AppendImpressions(ctx, stateDir, imps); err != nil {
		t.Fatal(err)
	}

	o, _ := mustCode(t, 0, "relevance", "--json")
	var rep relevanceReply
	if err := json.Unmarshal([]byte(o), &rep); err != nil {
		t.Fatalf("unmarshal relevance --json: %v\n%s", err, o)
	}
	if rep.PartAUCError != "" || len(rep.PartAUC) == 0 {
		t.Fatalf("PartAUC missing or errored: err=%q rows=%+v", rep.PartAUCError, rep.PartAUC)
	}
	var fitRow *rankfit.PartAUCRow
	for i := range rep.PartAUC[0].Rows {
		if rep.PartAUC[0].Rows[i].Part == "fit" {
			fitRow = &rep.PartAUC[0].Rows[i]
			break
		}
	}
	if fitRow == nil {
		t.Fatalf("fit row not found in PartAUC: %+v", rep.PartAUC[0].Rows)
	}
	if fitRow.AUC != 1.0 {
		t.Errorf("fit PartAUC = %v, want 1.0 (rescored under UseDomainFit rather than stale role_fit=0.0)", fitRow.AUC)
	}
	if !strings.Contains(o, `"part_auc"`) || !strings.Contains(o, `"relevance"`) {
		t.Errorf("expected existing JSON fields in relevance output: %s", o)
	}
}
