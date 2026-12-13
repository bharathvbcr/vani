package main

import (
	"bytes"
	"context"
	"go/ast"
	"go/parser"
	"go/token"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/bharathvbcr/Vani/internal/config"
	"github.com/bharathvbcr/Vani/internal/jobinsight"
	"github.com/bharathvbcr/Vani/internal/ledger"
	"github.com/bharathvbcr/Vani/internal/marks"
	"github.com/bharathvbcr/Vani/internal/posting"
	"github.com/bharathvbcr/Vani/internal/rankfit"
)

// writeValidRankWeightsFile writes a rankfit.File whose held-out report passes
// sharesGate so both fitted shares and Platt calibration are active.
func writeValidRankWeightsFile(t *testing.T, dir, name string, shares *rankfit.Shares, cal map[string]jobinsight.Calibration) string {
	t.Helper()
	f := rankfit.File{
		V:           rankfit.FileVersion,
		FittedAt:    time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC),
		Shares:      shares,
		Calibration: cal,
	}
	if shares != nil {
		f.Report = &rankfit.Report{
			Weights: &rankfit.FitResult{
				Shares:       *shares,
				FitAccuracy:  0.80,
				HandAccuracy: 0.65,
				HeldOutPairs: 300,
				GainLo:       0.08,
				GainHi:       0.20,
				Resamples:    1000,
			},
		}
	}
	path := filepath.Join(dir, name)
	if err := rankfit.Write(path, f); err != nil {
		t.Fatal(err)
	}
	return path
}

// seedSavedCompanyMarks writes Saved marks for several postings at company so
// other postings at that company get a measurable company-mark lift.
func seedSavedCompanyMarks(t *testing.T, stateDir string, keys ...posting.Key) {
	t.Helper()
	dir := marks.Dir(stateDir)
	for _, k := range keys {
		if _, err := marks.SetMark(dir, k, marks.Saved, now()); err != nil {
			t.Fatal(err)
		}
	}
}

// TestSharedRankContextAppliesFittedWeightsCalibrationAndMarks verifies that
// fitted shares, Platt calibration, and company marks change:
//   - orderAdvance (via w.advanceOrder)
//   - warmRanked (order and vector-log eviction priorities)
//   - orderNotesDrain
//   - notesRelevance (threshold decision)
//
// and that all surfaces agree with newInsightWith and digestOptions.
func TestSharedRankContextAppliesFittedWeightsCalibrationAndMarks(t *testing.T) {
	fixedNow(t)

	// 1. Fitted shares: shift weight heavily from Fit to Coverage so a posting
	// with high coverage & weak fit outranks one with low coverage & strong fit.
	t.Run("fitted_weights_change_all_schedulers_and_match_jobs_and_digest", func(t *testing.T) {
		cfgPath, state := semanticSetup(t)
		cfg := loadCfg(t, cfgPath)

		covHeavy := semRec("gh:a:cov", "Engineer", infraDesc)
		covHeavy.Status = posting.Scored
		covHeavy.Posting.Company = "AlphaCo"
		covHeavy.Annotations = map[string]string{
			ledger.AnnCoverage:        "85",
			ledger.AnnRank:            "85",
			"triage.role_fit":         "adjacent",
			"triage.role_fit.reading": "answered",
			"triage.role_fit.p":       "0.90",
			"triage.role_fit.backend": "d1-ultra",
		}
		fitHeavy := semRec("gh:a:fit", "Engineer", infraDesc+" Fit.")
		fitHeavy.Status = posting.Scored
		fitHeavy.Posting.Company = "BetaCo"
		fitHeavy.Annotations = map[string]string{
			ledger.AnnCoverage:        "20",
			ledger.AnnRank:            "20",
			"triage.role_fit":         "strong_fit",
			"triage.role_fit.reading": "answered",
			"triage.role_fit.p":       "0.90",
			"triage.role_fit.backend": "d1-ultra",
		}
		recs := []ledger.Record{fitHeavy, covHeavy}
		if rep := warmSemanticDocs(context.Background(), cfg, state, docsOf(recs), 10); rep.Scored != 2 {
			t.Fatalf("warm setup: %+v", rep)
		}

		// Under default weights, fitHeavy leads covHeavy.
		wDefault := newWired(cfg, state, io.Discard)
		gotDefault := orderedWith(recs, nil, wDefault.advanceOrder())
		if !slices.Equal(gotDefault, []string{"gh:a:fit", "gh:a:cov"}) {
			t.Fatalf("default weights advance order = %v, want fitHeavy first", gotDefault)
		}

		// Fit shares heavily favoring Coverage over Fit.
		shares := &rankfit.Shares{
			Fit: 0.05, Coverage: 0.70, Semantic: 0.05, Keyword: 0.05, Title: 0.05, Employer: 0.05, KBMatch: 0.05,
		}
		cfg.RankWeightsFile = writeValidRankWeightsFile(t, t.TempDir(), "weights.json", shares, nil)

		// orderAdvance flips to covHeavy first.
		wFitted := newWired(cfg, state, io.Discard)
		todoAdv := slices.Clone(recs)
		advScores := orderAdvance(todoAdv, recs, nil, wFitted.advanceOrder())
		if got := keysOf(todoAdv); !slices.Equal(got, []string{"gh:a:cov", "gh:a:fit"}) {
			t.Errorf("fitted weights orderAdvance = %v, want covHeavy first", got)
		}

		// warmRanked flips to covHeavy first and eviction priorities match OrderOf.
		warmDocsOut, warmRanks := warmRankedIn(recs, nil, cfg, state, nil)
		if got := docKeys(warmDocsOut); !slices.Equal(got, []string{"gh:a:cov", "gh:a:fit"}) {
			t.Errorf("fitted weights warmRanked = %v, want covHeavy first", got)
		}
		if !(warmRanks[textHashOf(covHeavy)] > warmRanks[textHashOf(fitHeavy)]) {
			t.Errorf("fitted weights warmRanks did not prioritize covHeavy: cov=%v fit=%v",
				warmRanks[textHashOf(covHeavy)], warmRanks[textHashOf(fitHeavy)])
		}

		// orderNotesDrain flips to covHeavy first.
		todoDrain := slices.Clone(recs)
		wFitted.orderNotesDrain(todoDrain, recs)
		if got := keysOf(todoDrain); !slices.Equal(got, []string{"gh:a:cov", "gh:a:fit"}) {
			t.Errorf("fitted weights orderNotesDrain = %v, want covHeavy first", got)
		}

		// notesRelevance agrees with newInsightFor (vani jobs) and digestOptions.
		relFn := notesRelevance(cfg, state, func() []ledger.Record { return recs }, func(string, ...any) {})
		in, err := newInsightFor(cfg, nil, state, jobinsight.DefaultScoreHalfLifeDays, ledger.Snapshot{Records: recs}, nil)
		if err != nil {
			t.Fatal(err)
		}
		digOpts, digWarn := digestOptions(cfg, state)
		if digWarn != "" {
			t.Fatalf("digestOptions unexpected warning: %s", digWarn)
		}
		if digOpts.Weights == nil || digOpts.Weights.Coverage != 0.70 {
			t.Fatalf("digestOptions did not carry fitted weights: %+v", digOpts.Weights)
		}
		digRC := jobinsight.NewRankContext(recs, nil, now())
		digRC.Semantic = digOpts.Semantic
		digRC.DropRules, digRC.TitleRank = digOpts.Rules, digOpts.TitleRank
		digRC.KBMatch, digRC.AgeNeutral = digOpts.KBMatch, digOpts.AgeNeutral
		digRC.HalfLifeDays, digRC.Weights = digOpts.HalfLifeDays, digOpts.Weights
		digRC.EscalateBelowP, digRC.Manual = digOpts.EscalateBelowP, digOpts.Manual
		for _, r := range recs {
			wantJobs := in.rc.ScoreOf(r)
			gotRel, gotOK := relFn(r)
			if gotRel != wantJobs.Relevance || gotOK != (wantJobs.RelevanceKnown > 0) {
				t.Errorf("%s: notesRelevance=(%v,%v), jobs ScoreOf=(%v,%v)",
					r.Key, gotRel, gotOK, wantJobs.Relevance, wantJobs.RelevanceKnown > 0)
			}
			wantDigest := digRC.ScoreOf(r)
			if advScores[r.Key] != wantDigest.Score {
				t.Errorf("%s: orderAdvance score=%v, digest ScoreOf=%v", r.Key, advScores[r.Key], wantDigest.Score)
			}
		}

		// Verify notesRelevance threshold flips under fitted weights.
		covRelDefault, _ := notesRelevance(loadCfg(t, cfgPath), state, func() []ledger.Record { return recs }, func(string, ...any) {})(covHeavy)
		covRelFitted, _ := relFn(covHeavy)
		if !(covRelFitted > covRelDefault) {
			t.Errorf("fitted coverage weight should raise covHeavy relevance: default=%v fitted=%v", covRelDefault, covRelFitted)
		}
	})

	// 2. Platt calibration changes confidence of a backend's reading, moving
	// relevance and ordering across schedulers.
	t.Run("platt_calibration_changes_schedulers_and_notes_threshold", func(t *testing.T) {
		cfgPath, state := semanticSetup(t)
		cfg := loadCfg(t, cfgPath)

		// Two postings with identical coverage; backend "d1-ultra" read strong_fit
		// with raw p=0.90 on r1, while "other" read strong_fit with raw p=0.60 on r2.
		r1 := semRec("gh:a:cal1", "Engineer", infraDesc)
		r1.Status = posting.Scored
		r1.Annotations = map[string]string{
			ledger.AnnCoverage:        "50",
			"triage.role_fit":         "strong_fit",
			"triage.role_fit.reading": "answered",
			"triage.role_fit.p":       "0.90",
			"triage.role_fit.backend": "d1-ultra",
		}
		r2 := semRec("gh:a:cal2", "Engineer", infraDesc+" Two.")
		r2.Status = posting.Scored
		r2.Annotations = map[string]string{
			ledger.AnnCoverage:        "50",
			"triage.role_fit":         "strong_fit",
			"triage.role_fit.reading": "answered",
			"triage.role_fit.p":       "0.60",
			"triage.role_fit.backend": "other",
		}
		recs := []ledger.Record{r2, r1}
		if rep := warmSemanticDocs(context.Background(), cfg, state, docsOf(recs), 10); rep.Scored != 2 {
			t.Fatalf("warm setup: %+v", rep)
		}

		// Without calibration, r1 (p=0.90) outranks r2 (p=0.60).
		if got := orderedWith(recs, nil, newWired(cfg, state, io.Discard).advanceOrder()); !slices.Equal(got, []string{"gh:a:cal1", "gh:a:cal2"}) {
			t.Fatalf("uncalibrated advance order = %v, want cal1 first", got)
		}
		relUncal, _ := notesRelevance(cfg, state, func() []ledger.Record { return recs }, func(string, ...any) {})(r1)

		// Strongly negative Platt intercept (B) for d1-ultra crushes its calibrated confidence.
		cal := map[string]jobinsight.Calibration{"d1-ultra": {A: 1.0, B: -6.0, UsesP: true}}
		cfg.RankWeightsFile = writeValidRankWeightsFile(t, t.TempDir(), "cal.json", nil, cal)

		// With calibration, r2 outranks r1 in orderAdvance, warmRanked, and orderNotesDrain.
		wCal := newWired(cfg, state, io.Discard)
		if got := orderedWith(recs, nil, wCal.advanceOrder()); !slices.Equal(got, []string{"gh:a:cal2", "gh:a:cal1"}) {
			t.Errorf("calibrated orderAdvance = %v, want cal2 first", got)
		}
		if docs, _ := warmRankedIn(recs, nil, cfg, state, nil); !slices.Equal(docKeys(docs), []string{"gh:a:cal2", "gh:a:cal1"}) {
			t.Errorf("calibrated warmRanked = %v, want cal2 first", docKeys(docs))
		}
		todoDrain := slices.Clone(recs)
		wCal.orderNotesDrain(todoDrain, recs)
		if got := keysOf(todoDrain); !slices.Equal(got, []string{"gh:a:cal2", "gh:a:cal1"}) {
			t.Errorf("calibrated orderNotesDrain = %v, want cal2 first", got)
		}
		relCal, _ := notesRelevance(cfg, state, func() []ledger.Record { return recs }, func(string, ...any) {})(r1)
		if !(relCal < relUncal) {
			t.Errorf("Platt calibration should lower r1 relevance: uncal=%v cal=%v", relUncal, relCal)
		}
	})

	// 3. Company marks lift other postings at the same company across all schedulers.
	t.Run("company_marks_change_all_schedulers_and_notes_relevance", func(t *testing.T) {
		cfgPath, state := semanticSetup(t)
		cfg := loadCfg(t, cfgPath)

		// Two identical-score postings at UnmarkedCo and LikedCo, plus prior Saved
		// postings at LikedCo so LikedCo gets a company-mark lift.
		unmarked := semRec("gh:u:1", "Engineer", infraDesc)
		unmarked.Status = posting.Scored
		unmarked.Posting.Company = "UnmarkedCo"
		unmarked.Annotations = map[string]string{ledger.AnnCoverage: "60"}

		liked := semRec("gh:l:1", "Engineer", infraDesc+" Liked.")
		liked.Status = posting.Scored
		liked.Posting.Company = "LikedCo"
		liked.Annotations = map[string]string{ledger.AnnCoverage: "60"}

		// Historical saved postings at LikedCo (different keys so liked doesn't vouch for itself).
		var all []ledger.Record
		all = append(all, unmarked, liked)
		var savedKeys []posting.Key
		for i := 2; i <= 6; i++ {
			h := semRec("gh:l:hist"+string(rune('0'+i)), "Prior Role", "Prior description.")
			h.Status = posting.Dead
			h.Posting.Company = "LikedCo"
			all = append(all, h)
			savedKeys = append(savedKeys, h.Key)
		}
		seedSavedCompanyMarks(t, state, savedKeys...)
		if rep := warmSemanticDocs(context.Background(), cfg, state, docsOf(all[:2]), 10); rep.Scored != 2 {
			t.Fatalf("warm setup: %+v", rep)
		}

		w := newWired(cfg, state, io.Discard)
		todo := []ledger.Record{unmarked, liked}

		// orderAdvance puts LikedCo ahead of UnmarkedCo.
		todoAdv := slices.Clone(todo)
		orderAdvance(todoAdv, all, nil, w.advanceOrder())
		if got := keysOf(todoAdv); !slices.Equal(got, []string{"gh:l:1", "gh:u:1"}) {
			t.Errorf("marks orderAdvance = %v, want liked first", got)
		}

		// warmRanked puts LikedCo ahead of UnmarkedCo.
		mk, err := marks.ReadMarks(marks.Dir(state))
		if err != nil {
			t.Fatal(err)
		}
		warmDocsOut, warmRanks := warmRankedIn(all, mk, cfg, state, nil)
		// Filter to the two scored postings to check their relative order.
		var scoredOrder []string
		for _, d := range warmDocsOut {
			if d.Key == "gh:l:1" || d.Key == "gh:u:1" {
				scoredOrder = append(scoredOrder, d.Key)
			}
		}
		if !slices.Equal(scoredOrder, []string{"gh:l:1", "gh:u:1"}) {
			t.Errorf("marks warmRanked = %v, want liked first", scoredOrder)
		}
		if !(warmRanks[textHashOf(liked)] > warmRanks[textHashOf(unmarked)]) {
			t.Errorf("marks warmRanks: liked=%v unmarked=%v", warmRanks[textHashOf(liked)], warmRanks[textHashOf(unmarked)])
		}

		// orderNotesDrain puts LikedCo ahead of UnmarkedCo.
		todoDrain := slices.Clone(todo)
		w.orderNotesDrain(todoDrain, all)
		if got := keysOf(todoDrain); !slices.Equal(got, []string{"gh:l:1", "gh:u:1"}) {
			t.Errorf("marks orderNotesDrain = %v, want liked first", got)
		}

		// notesRelevance gives LikedCo higher relevance than UnmarkedCo.
		relFn := notesRelevance(cfg, state, func() []ledger.Record { return all }, func(string, ...any) {})
		rLiked, okL := relFn(liked)
		rUnmarked, okU := relFn(unmarked)
		if !okL || !okU || !(rLiked > rUnmarked) {
			t.Errorf("marks notesRelevance: liked=(%v,%v) unmarked=(%v,%v)", rLiked, okL, rUnmarked, okU)
		}
	})
}

// TestWarmBeforeAdvanceMatchesAdvancePlanOrder verifies that warmBeforeAdvance
// and preAdvanceDocs apply titleRank, usFirst, fitted weights, and marks,
// matching advancePlan ordering for live postings.
func TestWarmBeforeAdvanceMatchesAdvancePlanOrder(t *testing.T) {
	fixedNow(t)
	cfgPath, state := semanticSetup(t)
	cfg := loadCfg(t, cfgPath)
	cfg.TitleSignals = config.TitleSignals{
		Include: []string{"Inference"},
		Exclude: []string{"Sales"},
	}
	cfg.AdvanceUSFirst = true
	cfg.Semantic.WarmPerRun = 2 // preAdvanceBudget(2) = 2 (2 - 0)

	// Four live postings:
	// 1. US non-excluded with Include title -> should be #1
	// 2. US non-excluded plain title -> should be #2
	// 3. Non-US with Include title -> should be #3 (US-first puts US ahead)
	// 4. US with Exclude title -> should be #4 (excluded titles always go last)
	nonUSIncl := semRec("gh:a:nonus-incl", "Inference Engineer", infraDesc+" NonUS.")
	nonUSIncl.Posting.Location = "London, UK"
	usExcl := semRec("gh:a:us-excl", "Sales Engineer", infraDesc+" Sales.")
	usExcl.Posting.Location = "San Francisco, CA, US"
	usPlain := semRec("gh:a:us-plain", "Software Engineer", infraDesc+" Plain.")
	usPlain.Posting.Location = "New York, NY, US"
	usIncl := semRec("gh:a:us-incl", "Inference Engineer", infraDesc+" USIncl.")
	usIncl.Posting.Location = "Seattle, WA, US"

	recs := []ledger.Record{nonUSIncl, usExcl, usPlain, usIncl}
	w := newWired(cfg, state, io.Discard)

	want := []string{"gh:a:us-incl", "gh:a:us-plain", "gh:a:nonus-incl", "gh:a:us-excl"}

	// preAdvanceDocs with titleRank and usFirst matches advancePlan.
	preOpts := append(warmOrderFor(cfg, state, nil, nil), withUSFirst(cfg.AdvanceUSFirst))
	gotPre := docKeys(preAdvanceDocs(recs, nil, w.titleRank(), preOpts...))
	if !slices.Equal(gotPre, want) {
		t.Fatalf("preAdvanceDocs = %v, want %v", gotPre, want)
	}

	// Compare with advancePlan's Order directly (before semantic cache exists,
	// titleRank + usFirst + freshness match).
	todoPlan := slices.Clone(recs)
	orderAdvance(todoPlan, recs, w.titleRank(), withWarmPriority(), withRankContext(newRankContext(cfg, state, recs, nil, rankContextOpts{}).rc), withUSFirst(cfg.AdvanceUSFirst))
	if !slices.Equal(gotPre, keysOf(todoPlan)) {
		t.Errorf("preAdvanceDocs %v != advancePlan order %v", gotPre, keysOf(todoPlan))
	}

	// warmBeforeAdvance with budget 2 embeds only the top 2 (us-incl and us-plain).
	w.warmBeforeAdvance(context.Background(), recs, nil)
	m, warning := semanticLookup(cfg, state)
	if m == nil {
		t.Fatalf("semanticLookup: %s", warning)
	}
	for _, r := range recs {
		_, warmed := semanticScore(m, r)
		wantWarmed := r.Key == "gh:a:us-incl" || r.Key == "gh:a:us-plain"
		if warmed != wantWarmed {
			t.Errorf("%s warmed=%v, want %v", r.Key, warmed, wantWarmed)
		}
	}
}

// TestSharedRankContextAdversarial covers corrupt/unreadable marks, invalid
// rank_weights_file, empty ledgers, and evicted posting bodies.
func TestSharedRankContextAdversarial(t *testing.T) {
	fixedNow(t)

	t.Run("corrupt_marks_and_invalid_weights_warn_and_fallback_safely", func(t *testing.T) {
		cfgPath, state := semanticSetup(t)
		cfg := loadCfg(t, cfgPath)
		// Write invalid JSON to rank_weights_file.
		badWeights := filepath.Join(t.TempDir(), "bad-weights.json")
		if err := os.WriteFile(badWeights, []byte("{not valid json"), 0o600); err != nil {
			t.Fatal(err)
		}
		cfg.RankWeightsFile = badWeights
		// Corrupt marks store.
		corruptMarks(t, marks.Dir(state))

		r1 := semRec("gh:a:1", "Engineer", infraDesc)
		r1.Status = posting.Scored
		r1.Annotations = map[string]string{ledger.AnnCoverage: "70"}
		r2 := semRec("gh:a:2", "Engineer", infraDesc+" Two.")
		r2.Status = posting.Scored
		r2.Annotations = map[string]string{ledger.AnnCoverage: "40"}
		recs := []ledger.Record{r2, r1}

		// orderNotesDrain falls back safely and warns.
		var drainWarn bytes.Buffer
		w := newWired(cfg, state, &drainWarn)
		todo := slices.Clone(recs)
		w.orderNotesDrain(todo, recs)
		if got := keysOf(todo); !slices.Equal(got, []string{"gh:a:1", "gh:a:2"}) {
			t.Errorf("orderNotesDrain fallback order = %v", got)
		}
		if !strings.Contains(drainWarn.String(), "marks unreadable") {
			t.Errorf("expected marks warning, got %q", drainWarn.String())
		}

		// notesRelevance falls back safely and warns.
		var relWarn bytes.Buffer
		relFn := notesRelevance(cfg, state, func() []ledger.Record { return recs }, func(format string, args ...any) {
			relWarn.WriteString(format)
		})
		if rel, ok := relFn(r1); !ok || rel <= 0 {
			t.Errorf("notesRelevance fallback = (%v,%v), want positive known relevance", rel, ok)
		}
		if relWarn.Len() == 0 {
			t.Error("expected notesRelevance to warn on corrupt marks")
		}

		// warmBeforeAdvance warns on corrupt marks and bad weights, and does not abort.
		var warmWarn bytes.Buffer
		wWarm := newWired(cfg, state, &warmWarn)
		live := semRec("gh:a:live", "Engineer", infraDesc)
		wWarm.warmBeforeAdvance(context.Background(), []ledger.Record{live}, nil)
		if pre := wWarm.runReport().SemanticPre; pre == nil || !pre.Ran || pre.Scored != 1 {
			t.Fatalf("warmBeforeAdvance failed under corrupt marks/weights: %+v (warn: %q)", pre, warmWarn.String())
		}
		if !strings.Contains(warmWarn.String(), "marks could not be read") {
			t.Errorf("expected marks warning in warmBeforeAdvance, got %q", warmWarn.String())
		}
		if !strings.Contains(warmWarn.String(), "rank_weights_file") {
			t.Errorf("expected rank_weights_file warning in warmBeforeAdvance, got %q", warmWarn.String())
		}

		// digestOptions warns on bad weights and falls back to hand defaults (Weights == nil).
		digOpts, digWarn := digestOptions(cfg, state)
		if digOpts.Weights != nil || !strings.Contains(digWarn, "rank_weights_file") {
			t.Errorf("digestOptions fallback: Weights=%v warn=%q", digOpts.Weights, digWarn)
		}
	})

	t.Run("empty_ledger_no_panic", func(t *testing.T) {
		cfg := config.Default()
		state := t.TempDir()
		w := newWired(cfg, state, io.Discard)

		w.orderNotesDrain(nil, nil)
		orderAdvance(nil, nil, w.titleRank(), warmOrderFor(cfg, state, nil, nil)...)
		if docs, ranks := warmRankedIn(nil, nil, cfg, state, nil); len(docs) != 0 || ranks == nil || len(ranks) != 0 {
			t.Errorf("warmRankedIn(nil) = (%d docs, %v)", len(docs), ranks)
		}
		if docs := preAdvanceDocs(nil, nil, w.titleRank(), warmOrderFor(cfg, state, nil, nil)...); len(docs) != 0 {
			t.Errorf("preAdvanceDocs(nil) = %d docs", len(docs))
		}
		relFn := notesRelevance(cfg, state, func() []ledger.Record { return nil }, func(string, ...any) {})
		if _, ok := relFn(ledger.Record{}); ok {
			t.Error("empty record should have unknown relevance")
		}
	})

	t.Run("evicted_posting_bodies_handled_safely", func(t *testing.T) {
		cfg := config.Default()
		state := t.TempDir()
		evicted := semRec("gh:a:evicted", "Staff Engineer", "")
		evicted.Status = posting.Scored
		evicted.BodyEvicted = true
		evicted.Annotations = map[string]string{ledger.AnnCoverage: "65"}

		resident := semRec("gh:a:resident", "Engineer", infraDesc)
		resident.Status = posting.Scored
		resident.Annotations = map[string]string{ledger.AnnCoverage: "40"}

		recs := []ledger.Record{resident, evicted}
		// warmRankedIn skips evicted postings rather than embedding empty bodies.
		docs, ranks := warmRankedIn(recs, nil, cfg, state, nil)
		if got := docKeys(docs); !slices.Equal(got, []string{"gh:a:resident"}) {
			t.Errorf("warmRankedIn should skip evicted body, got %v", got)
		}
		if _, ok := ranks[textHashOf(evicted)]; ok {
			t.Error("evicted posting should not be in vector ranks")
		}

		// orderNotesDrain and notesRelevance still score evicted records using annotations without panicking.
		w := newWired(cfg, state, io.Discard)
		todo := slices.Clone(recs)
		w.orderNotesDrain(todo, recs)
		if got := keysOf(todo); !slices.Equal(got, []string{"gh:a:evicted", "gh:a:resident"}) {
			t.Errorf("orderNotesDrain with evicted body = %v", got)
		}
		relFn := notesRelevance(cfg, state, func() []ledger.Record { return recs }, func(string, ...any) {})
		if rel, ok := relFn(evicted); !ok || rel <= 0 {
			t.Errorf("notesRelevance on evicted record = (%v,%v), want known positive", rel, ok)
		}
	})
}

// TestAdvanceOrderWithoutSemanticScores verifies that w.advanceOrder() enables
// RankContext score ordering even when semantic matching is off, or when
// semantic matching is on but the score cache is empty or unreadable.
func TestAdvanceOrderWithoutSemanticScores(t *testing.T) {
	fixedNow(t)

	t.Run("semantic_off_applies_fitted_weights_calibration_marks_and_employer_rules", func(t *testing.T) {
		cfg := config.Default()
		if cfg.SemanticOn() {
			t.Fatal("config.Default() unexpectedly has SemanticOn() == true")
		}
		state := t.TempDir()

		// 1. Fitted weights flip order without semantic scores.
		covHeavy := semRec("gh:a:cov", "Engineer", infraDesc)
		covHeavy.Status = posting.Scored
		covHeavy.Posting.Company = "AlphaCo"
		covHeavy.Annotations = map[string]string{
			ledger.AnnCoverage:        "85",
			ledger.AnnRank:            "85",
			"triage.role_fit":         "adjacent",
			"triage.role_fit.reading": "answered",
			"triage.role_fit.p":       "0.90",
			"triage.role_fit.backend": "d1-ultra",
		}
		fitHeavy := semRec("gh:a:fit", "Engineer", infraDesc+" Fit.")
		fitHeavy.Status = posting.Scored
		fitHeavy.Posting.Company = "BetaCo"
		fitHeavy.Annotations = map[string]string{
			ledger.AnnCoverage:        "20",
			ledger.AnnRank:            "20",
			"triage.role_fit":         "strong_fit",
			"triage.role_fit.reading": "answered",
			"triage.role_fit.p":       "0.90",
			"triage.role_fit.backend": "d1-ultra",
		}
		recs := []ledger.Record{fitHeavy, covHeavy}

		shares := &rankfit.Shares{
			Fit: 0.05, Coverage: 0.70, Semantic: 0.05, Keyword: 0.05, Title: 0.05, Employer: 0.05, KBMatch: 0.05,
		}
		cfg.RankWeightsFile = writeValidRankWeightsFile(t, t.TempDir(), "weights.json", shares, nil)
		cfg.AgeNeutralCompanies = []string{"NeutralCo"}

		var warn bytes.Buffer
		w := newWired(cfg, state, &warn)
		opt := w.advanceOrder()
		if opt == nil {
			t.Fatal("w.advanceOrder() returned nil with semantic off")
		}
		set := settingsOf([]orderOption{opt})
		if !set.scoreOrder {
			t.Error("expected scoreOrder == true with semantic off")
		}
		if set.semantic != nil {
			t.Error("expected semantic == nil with semantic off")
		}
		if !set.ageNeutral["neutralco"] {
			t.Errorf("expected ageNeutral to include neutralco, got %v", set.ageNeutral)
		}
		if warn.Len() != 0 {
			t.Errorf("expected no warning with semantic off, got %q", warn.String())
		}

		todo := slices.Clone(recs)
		scores := orderAdvance(todo, recs, nil, opt)
		if got := keysOf(todo); !slices.Equal(got, []string{"gh:a:cov", "gh:a:fit"}) {
			t.Errorf("semantic off fitted weights orderAdvance = %v, want cov first", got)
		}
		if len(scores) != 2 || !(scores["gh:a:cov"] > scores["gh:a:fit"]) {
			t.Errorf("expected cov score > fit score, got %v", scores)
		}

		// 2. Company marks lift live postings at a liked company without semantic scores.
		unmarked := semRec("gh:u:1", "Engineer", infraDesc)
		unmarked.Posting.Company = "UnmarkedCo"
		liked := semRec("gh:l:1", "Engineer", infraDesc+" Liked.")
		liked.Posting.Company = "LikedCo"

		all := []ledger.Record{unmarked, liked}
		var savedKeys []posting.Key
		for i := 2; i <= 6; i++ {
			h := semRec("gh:l:hist"+string(rune('0'+i)), "Prior Role", "Prior description.")
			h.Status = posting.Dead
			h.Posting.Company = "LikedCo"
			all = append(all, h)
			savedKeys = append(savedKeys, h.Key)
		}
		seedSavedCompanyMarks(t, state, savedKeys...)

		warn.Reset()
		todoMarks := []ledger.Record{unmarked, liked}
		orderAdvance(todoMarks, all, nil, w.advanceOrder())
		if got := keysOf(todoMarks); !slices.Equal(got, []string{"gh:l:1", "gh:u:1"}) {
			t.Errorf("semantic off company marks orderAdvance = %v, want liked first", got)
		}
		if warn.Len() != 0 {
			t.Errorf("expected no warning with semantic off and marks, got %q", warn.String())
		}
	})

	t.Run("semantic_on_empty_cache_warns_once_and_still_orders_with_rank_context", func(t *testing.T) {
		cfgPath, state := semanticSetup(t)
		cfg := loadCfg(t, cfgPath)
		shares := &rankfit.Shares{
			Fit: 0.05, Coverage: 0.70, Semantic: 0.05, Keyword: 0.05, Title: 0.05, Employer: 0.05, KBMatch: 0.05,
		}
		cfg.RankWeightsFile = writeValidRankWeightsFile(t, t.TempDir(), "weights.json", shares, nil)

		covHeavy := semRec("gh:a:cov", "Engineer", infraDesc)
		covHeavy.Status = posting.Scored
		covHeavy.Annotations = map[string]string{
			ledger.AnnCoverage:        "85",
			"triage.role_fit":         "adjacent",
			"triage.role_fit.reading": "answered",
			"triage.role_fit.p":       "0.90",
			"triage.role_fit.backend": "d1-ultra",
		}
		fitHeavy := semRec("gh:a:fit", "Engineer", infraDesc+" Fit.")
		fitHeavy.Status = posting.Scored
		fitHeavy.Annotations = map[string]string{
			ledger.AnnCoverage:        "20",
			"triage.role_fit":         "strong_fit",
			"triage.role_fit.reading": "answered",
			"triage.role_fit.p":       "0.90",
			"triage.role_fit.backend": "d1-ultra",
		}
		recs := []ledger.Record{fitHeavy, covHeavy}

		var warn bytes.Buffer
		w := newWired(cfg, state, &warn)
		opt := w.advanceOrder()
		set := settingsOf([]orderOption{opt})
		if !set.scoreOrder || set.semantic != nil {
			t.Fatalf("empty cache settings: scoreOrder=%v semantic!=nil=%v", set.scoreOrder, set.semantic != nil)
		}
		warnMsg := warn.String()
		if !strings.Contains(warnMsg, "advance order:") || !strings.Contains(warnMsg, "no scores yet") {
			t.Errorf("expected bounded empty-cache warning, got %q", warnMsg)
		}
		if lines := strings.Count(strings.TrimSpace(warnMsg), "\n"); lines != 0 {
			t.Errorf("expected one warning line, got %q", warnMsg)
		}

		todo := slices.Clone(recs)
		orderAdvance(todo, recs, nil, opt)
		if got := keysOf(todo); !slices.Equal(got, []string{"gh:a:cov", "gh:a:fit"}) {
			t.Errorf("empty cache orderAdvance = %v, want cov first", got)
		}
	})

	t.Run("semantic_on_corrupt_cache_warns_once_and_still_orders_with_rank_context", func(t *testing.T) {
		cfgPath, state := semanticSetup(t)
		cfg := loadCfg(t, cfgPath)
		if err := os.MkdirAll(semanticDir(state), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(semanticDir(state), "semantic-scores.json"), []byte("{not valid json"), 0o600); err != nil {
			t.Fatal(err)
		}

		unmarked := semRec("gh:u:1", "Engineer", infraDesc)
		unmarked.Posting.Company = "UnmarkedCo"
		liked := semRec("gh:l:1", "Engineer", infraDesc+" Liked.")
		liked.Posting.Company = "LikedCo"
		all := []ledger.Record{unmarked, liked}
		var savedKeys []posting.Key
		for i := 2; i <= 6; i++ {
			h := semRec("gh:l:hist"+string(rune('0'+i)), "Prior Role", "Prior description.")
			h.Status = posting.Dead
			h.Posting.Company = "LikedCo"
			all = append(all, h)
			savedKeys = append(savedKeys, h.Key)
		}
		seedSavedCompanyMarks(t, state, savedKeys...)

		var warn bytes.Buffer
		w := newWired(cfg, state, &warn)
		opt := w.advanceOrder()
		set := settingsOf([]orderOption{opt})
		if !set.scoreOrder || set.semantic != nil {
			t.Fatalf("corrupt cache settings: scoreOrder=%v semantic!=nil=%v", set.scoreOrder, set.semantic != nil)
		}
		warnMsg := warn.String()
		if !strings.Contains(warnMsg, "advance order:") || !strings.Contains(warnMsg, "score cache could not be read") {
			t.Errorf("expected bounded corrupt-cache warning, got %q", warnMsg)
		}
		if lines := strings.Count(strings.TrimSpace(warnMsg), "\n"); lines != 0 {
			t.Errorf("expected one warning line, got %q", warnMsg)
		}

		todo := []ledger.Record{unmarked, liked}
		orderAdvance(todo, all, nil, opt)
		if got := keysOf(todo); !slices.Equal(got, []string{"gh:l:1", "gh:u:1"}) {
			t.Errorf("corrupt cache orderAdvance = %v, want liked first", got)
		}
	})

	t.Run("withRankContext_without_semantic_preserves_explicit_withSemantic", func(t *testing.T) {
		explicit := func(ledger.Record) (float64, bool) { return 0.75, true }
		rc := jobinsight.NewRankContext(nil, nil, now())
		set := settingsOf([]orderOption{withSemantic(explicit), withRankContext(rc)})
		if !set.scoreOrder {
			t.Error("expected scoreOrder == true")
		}
		if set.semantic == nil {
			t.Fatal("withRankContext with nil Semantic cleared explicit withSemantic")
		}
		if v, ok := set.semantic(ledger.Record{}); !ok || v != 0.75 {
			t.Errorf("explicit semantic returned (%v, %v), want (0.75, true)", v, ok)
		}
	})
}

// TestNoProductionCallersInvokeBareJobinsightScore enforces Requirement 6:
// no non-test .go file in cmd/ or internal/ may call bare jobinsight.Score.
func TestNoProductionCallersInvokeBareJobinsightScore(t *testing.T) {
	root, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	fset := token.NewFileSet()
	var violations []string
	for _, sub := range []string{"cmd", "internal"} {
		dir := filepath.Join(root, sub)
		err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if d.IsDir() {
				return nil
			}
			name := d.Name()
			if !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
				return nil
			}
			file, err := parser.ParseFile(fset, path, nil, 0)
			if err != nil {
				return err
			}
			ast.Inspect(file, func(n ast.Node) bool {
				call, ok := n.(*ast.CallExpr)
				if !ok {
					return true
				}
				sel, ok := call.Fun.(*ast.SelectorExpr)
				if !ok || sel.Sel.Name != "Score" {
					return true
				}
				id, ok := sel.X.(*ast.Ident)
				if ok && id.Name == "jobinsight" {
					pos := fset.Position(call.Pos())
					violations = append(violations, pos.String())
				}
				return true
			})
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	if len(violations) > 0 {
		t.Fatalf("production code must not call bare jobinsight.Score (use RankContext.ScoreOf/OrderOf or ScoreWith):\n%s",
			strings.Join(violations, "\n"))
	}
}
