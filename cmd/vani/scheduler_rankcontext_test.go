package main

import (
	"bytes"
	"context"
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
	"github.com/bharathvbcr/Vani/internal/pipeline"
	"github.com/bharathvbcr/Vani/internal/posting"
	"github.com/bharathvbcr/Vani/internal/rankfit"
	"github.com/bharathvbcr/Vani/internal/semantic"
)

func writeFittedWeightsFile(t *testing.T, name string, shares *rankfit.Shares, cal map[string]jobinsight.Calibration) string {
	t.Helper()
	f := rankfit.File{
		V:           rankfit.FileVersion,
		FittedAt:    time.Date(2026, 10, 18, 0, 0, 0, 0, time.UTC),
		Shares:      shares,
		Calibration: cal,
	}
	if shares != nil {
		f.Report = &rankfit.Report{
			Weights: &rankfit.FitResult{
				Shares:       *shares,
				FitAccuracy:  0.78,
				HandAccuracy: 0.60,
				HeldOutPairs: 500,
				GainLo:       0.10,
				GainHi:       0.25,
				Resamples:    1000,
			},
		}
	}
	path := filepath.Join(t.TempDir(), name)
	if err := rankfit.Write(path, f); err != nil {
		t.Fatal(err)
	}
	return path
}

func makeScoredRec(key, company, title, location string, posted time.Time, ann map[string]string) ledger.Record {
	k := posting.Key(key)
	return ledger.Record{
		Key:         k,
		Status:      posting.Scored,
		FirstSeen:   posted,
		Annotations: ann,
		Posting: posting.Posting{
			Key:         k,
			ATS:         posting.Greenhouse,
			Company:     company,
			Title:       title,
			Location:    location,
			Description: "Build distributed inference systems in Go and Rust.",
			PostedAt:    posted,
		},
	}
}

func TestOrderNotesDrainUsesWeightsCalibrationAndMarks(t *testing.T) {
	at := now().Add(-48 * time.Hour)

	t.Run("fitted_weights", func(t *testing.T) {
		covHeavy := rankfit.Shares{Fit: 0.05, Coverage: 0.70, Semantic: 0.05, Keyword: 0.05, Title: 0.05, Employer: 0.05, KBMatch: 0.05}
		fitHeavy := rankfit.Shares{Fit: 0.70, Coverage: 0.05, Semantic: 0.05, Keyword: 0.05, Title: 0.05, Employer: 0.05, KBMatch: 0.05}

		fitBest := makeScoredRec("gh:a:fit", "Acme", "Engineer", "Remote, US", at, map[string]string{
			"triage.role_fit":         "strong_fit",
			"triage.role_fit.reading": "answered",
			"triage.role_fit.p":       "0.95",
			ledger.AnnCoverage:        "30",
			ledger.AnnRank:            "30",
			pipeline.AnnNotesDeferred: pipeline.DeferBudget,
		})
		covBest := makeScoredRec("gh:a:cov", "Acme", "Engineer", "Remote, US", at, map[string]string{
			"triage.role_fit":         "partial_fit",
			"triage.role_fit.reading": "answered",
			"triage.role_fit.p":       "0.95",
			ledger.AnnCoverage:        "95",
			ledger.AnnRank:            "95",
			pipeline.AnnNotesDeferred: pipeline.DeferBudget,
		})

		cfgCov := config.Default()
		cfgCov.RankWeightsFile = writeFittedWeightsFile(t, "cov.json", &covHeavy, nil)
		todoCov := []ledger.Record{fitBest, covBest}
		newWired(cfgCov, t.TempDir(), &bytes.Buffer{}).orderNotesDrain(todoCov, todoCov)
		if got := keysOf(todoCov); !slices.Equal(got, []string{"gh:a:cov", "gh:a:fit"}) {
			t.Fatalf("coverage-heavy fitted weights order = %v, want [gh:a:cov gh:a:fit]", got)
		}

		cfgFit := config.Default()
		cfgFit.RankWeightsFile = writeFittedWeightsFile(t, "fit.json", &fitHeavy, nil)
		todoFit := []ledger.Record{covBest, fitBest}
		newWired(cfgFit, t.TempDir(), &bytes.Buffer{}).orderNotesDrain(todoFit, todoFit)
		if got := keysOf(todoFit); !slices.Equal(got, []string{"gh:a:fit", "gh:a:cov"}) {
			t.Fatalf("fit-heavy fitted weights order = %v, want [gh:a:fit gh:a:cov]", got)
		}
	})

	t.Run("platt_calibration", func(t *testing.T) {
		cal := map[string]jobinsight.Calibration{
			"cal-high": {A: 6, B: 2},
			"cal-low":  {A: 1, B: -4},
		}
		cfg := config.Default()
		cfg.RankWeightsFile = writeFittedWeightsFile(t, "cal.json", nil, cal)

		low := makeScoredRec("gh:a:low", "Acme", "Engineer", "Remote, US", at, map[string]string{
			"triage.role_fit":         "strong_fit",
			"triage.role_fit.reading": "answered",
			"triage.role_fit.p":       "0.85",
			"triage.role_fit.backend": "cal-low",
			ledger.AnnCoverage:        "50",
			ledger.AnnRank:            "50",
			pipeline.AnnNotesDeferred: pipeline.DeferBudget,
		})
		high := makeScoredRec("gh:a:high", "Acme", "Engineer", "Remote, US", at, map[string]string{
			"triage.role_fit":         "strong_fit",
			"triage.role_fit.reading": "answered",
			"triage.role_fit.p":       "0.85",
			"triage.role_fit.backend": "cal-high",
			ledger.AnnCoverage:        "50",
			ledger.AnnRank:            "50",
			pipeline.AnnNotesDeferred: pipeline.DeferBudget,
		})
		todo := []ledger.Record{low, high}
		newWired(cfg, t.TempDir(), &bytes.Buffer{}).orderNotesDrain(todo, todo)
		if got := keysOf(todo); !slices.Equal(got, []string{"gh:a:high", "gh:a:low"}) {
			t.Fatalf("Platt calibration drain order = %v, want [gh:a:high gh:a:low]", got)
		}
	})

	t.Run("user_marks", func(t *testing.T) {
		state := t.TempDir()
		savedOther := makeScoredRec("gh:fav:other", "FavCo", "Staff Engineer", "Remote, US", at, map[string]string{
			ledger.AnnCoverage: "60",
			ledger.AnnRank:     "60",
		})
		if _, err := marks.SetMark(marks.Dir(state), savedOther.Key, marks.Saved, now()); err != nil {
			t.Fatal(err)
		}
		plain := makeScoredRec("gh:plain:1", "PlainCo", "Engineer", "Remote, US", at, map[string]string{
			ledger.AnnCoverage:        "60",
			ledger.AnnRank:            "60",
			pipeline.AnnNotesDeferred: pipeline.DeferBudget,
		})
		fav := makeScoredRec("gh:fav:1", "FavCo", "Engineer", "Remote, US", at, map[string]string{
			ledger.AnnCoverage:        "60",
			ledger.AnnRank:            "60",
			pipeline.AnnNotesDeferred: pipeline.DeferBudget,
		})
		all := []ledger.Record{savedOther, plain, fav}
		todo := []ledger.Record{plain, fav}
		newWired(config.Default(), state, &bytes.Buffer{}).orderNotesDrain(todo, all)
		if got := keysOf(todo); !slices.Equal(got, []string{"gh:fav:1", "gh:plain:1"}) {
			t.Fatalf("company marks drain order = %v, want [gh:fav:1 gh:plain:1]", got)
		}
	})
}

func TestNotesRelevanceUsesWeightsCalibrationAndMarks(t *testing.T) {
	at := now().Add(-24 * time.Hour)

	t.Run("fitted_weights_and_gating", func(t *testing.T) {
		covHeavy := rankfit.Shares{Fit: 0.05, Coverage: 0.70, Semantic: 0.05, Keyword: 0.05, Title: 0.05, Employer: 0.05, KBMatch: 0.05}
		cfg := config.Default()
		cfg.RankWeightsFile = writeFittedWeightsFile(t, "cov.json", &covHeavy, nil)

		r := makeScoredRec("gh:a:1", "Acme", "Engineer", "Remote, US", at, map[string]string{
			"triage.role_fit":         "partial_fit",
			"triage.role_fit.reading": "answered",
			"triage.role_fit.p":       "0.95",
			ledger.AnnCoverage:        "95",
			ledger.AnnRank:            "95",
		})
		recs := []ledger.Record{r}
		state := t.TempDir()
		relFitted := notesRelevance(cfg, state, func() []ledger.Record { return recs }, func(string, ...any) {})
		relHand := notesRelevance(config.Default(), state, func() []ledger.Record { return recs }, func(string, ...any) {})

		gotFitted, okF := relFitted(r)
		gotHand, okH := relHand(r)
		if !okF || !okH {
			t.Fatalf("expected known relevance: fitted=%v (%v), hand=%v (%v)", gotFitted, okF, gotHand, okH)
		}
		if gotFitted <= gotHand {
			t.Fatalf("coverage-heavy fitted weights (%v) should raise relevance above hand weights (%v)", gotFitted, gotHand)
		}
		// Verify exact parity with newInsightFor + rc.ScoreOf.
		in, err := newInsightFor(cfg, nil, state, jobinsight.DefaultScoreHalfLifeDays, ledger.Snapshot{Records: recs}, nil)
		if err != nil {
			t.Fatal(err)
		}
		want := in.rc.ScoreOf(r)
		if gotFitted != want.Relevance {
			t.Fatalf("notesRelevance=%v, want rc.ScoreOf=%v", gotFitted, want.Relevance)
		}
	})

	t.Run("platt_calibration", func(t *testing.T) {
		cal := map[string]jobinsight.Calibration{
			"cal-low": {A: 1, B: -5},
		}
		cfg := config.Default()
		cfg.RankWeightsFile = writeFittedWeightsFile(t, "cal.json", nil, cal)

		r := makeScoredRec("gh:a:cal", "Acme", "Engineer", "Remote, US", at, map[string]string{
			"triage.role_fit":         "strong_fit",
			"triage.role_fit.reading": "answered",
			"triage.role_fit.p":       "0.90",
			"triage.role_fit.backend": "cal-low",
			ledger.AnnCoverage:        "40",
			ledger.AnnRank:            "40",
		})
		recs := []ledger.Record{r}
		relCal := notesRelevance(cfg, t.TempDir(), func() []ledger.Record { return recs }, func(string, ...any) {})
		relHand := notesRelevance(config.Default(), t.TempDir(), func() []ledger.Record { return recs }, func(string, ...any) {})
		gotCal, okC := relCal(r)
		gotHand, okH := relHand(r)
		if !okC || !okH {
			t.Fatalf("expected known relevance: cal=%v (%v), hand=%v (%v)", gotCal, okC, gotHand, okH)
		}
		if gotCal >= gotHand {
			t.Fatalf("low-confidence Platt calibration (%v) should lower relevance below uncalibrated (%v)", gotCal, gotHand)
		}
	})

	t.Run("user_marks_and_single_init", func(t *testing.T) {
		state := t.TempDir()
		savedOther := makeScoredRec("gh:fav:other", "FavCo", "Engineer", "Remote, US", at, map[string]string{ledger.AnnCoverage: "60", ledger.AnnRank: "60"})
		if _, err := marks.SetMark(marks.Dir(state), savedOther.Key, marks.Saved, now()); err != nil {
			t.Fatal(err)
		}
		fav := makeScoredRec("gh:fav:1", "FavCo", "Engineer", "Remote, US", at, map[string]string{ledger.AnnCoverage: "60", ledger.AnnRank: "60"})
		plain := makeScoredRec("gh:plain:1", "PlainCo", "Engineer", "Remote, US", at, map[string]string{ledger.AnnCoverage: "60", ledger.AnnRank: "60"})
		recs := []ledger.Record{savedOther, fav, plain}

		calls := 0
		rel := notesRelevance(config.Default(), state, func() []ledger.Record {
			calls++
			return recs
		}, func(string, ...any) {})
		gotFav, okFav := rel(fav)
		gotPlain, okPlain := rel(plain)
		if !okFav || !okPlain {
			t.Fatalf("expected known relevance: fav=%v (%v), plain=%v (%v)", gotFav, okFav, gotPlain, okPlain)
		}
		if gotFav <= gotPlain {
			t.Fatalf("saved company mark should boost relevance: fav=%v <= plain=%v", gotFav, gotPlain)
		}
		if calls != 1 {
			t.Fatalf("all() called %d times, want 1 (sync.Once)", calls)
		}
	})
}

func TestOrderAdvanceAndAdvanceOrderUseWeightsCalibrationMarksAndLookups(t *testing.T) {
	at := now().Add(-24 * time.Hour)
	neutralSem := func(ledger.Record) (float64, bool) { return 0.5, true }

	t.Run("fitted_weights_and_platt_calibration", func(t *testing.T) {
		covHeavy := rankfit.Shares{Fit: 0.05, Coverage: 0.70, Semantic: 0.05, Keyword: 0.05, Title: 0.05, Employer: 0.05, KBMatch: 0.05}
		cfg := config.Default()
		cfg.RankWeightsFile = writeFittedWeightsFile(t, "cov.json", &covHeavy, map[string]jobinsight.Calibration{
			"cal-high": {A: 6, B: 2},
			"cal-low":  {A: 1, B: -4},
		})
		weights, _, warn := rankWeights(cfg)
		if warn != "" || weights == nil {
			t.Fatalf("rankWeights warn=%q weights=%v", warn, weights)
		}

		fitBest := makeScoredRec("gh:a:fit", "Acme", "Engineer", "Remote, US", at, map[string]string{
			"triage.role_fit": "strong_fit", "triage.role_fit.reading": "answered", "triage.role_fit.p": "0.95",
			ledger.AnnCoverage: "30", ledger.AnnRank: "30",
		})
		covBest := makeScoredRec("gh:a:cov", "Acme", "Engineer", "Remote, US", at, map[string]string{
			"triage.role_fit": "partial_fit", "triage.role_fit.reading": "answered", "triage.role_fit.p": "0.95",
			ledger.AnnCoverage: "95", ledger.AnnRank: "95",
		})
		todo := []ledger.Record{fitBest, covBest}
		orderAdvance(todo, todo, nil, withSemantic(neutralSem), withRankWeights(weights))
		if got := keysOf(todo); !slices.Equal(got, []string{"gh:a:cov", "gh:a:fit"}) {
			t.Fatalf("orderAdvance fitted weights = %v, want [gh:a:cov gh:a:fit]", got)
		}

		low := makeScoredRec("gh:a:low", "Acme", "Engineer", "Remote, US", at, map[string]string{
			"triage.role_fit": "strong_fit", "triage.role_fit.reading": "answered", "triage.role_fit.p": "0.85", "triage.role_fit.backend": "cal-low",
			ledger.AnnCoverage: "50", ledger.AnnRank: "50",
		})
		high := makeScoredRec("gh:a:high", "Acme", "Engineer", "Remote, US", at, map[string]string{
			"triage.role_fit": "strong_fit", "triage.role_fit.reading": "answered", "triage.role_fit.p": "0.85", "triage.role_fit.backend": "cal-high",
			ledger.AnnCoverage: "50", ledger.AnnRank: "50",
		})
		todoCal := []ledger.Record{low, high}
		orderAdvance(todoCal, todoCal, nil, withSemantic(neutralSem), withRankWeights(weights))
		if got := keysOf(todoCal); !slices.Equal(got, []string{"gh:a:high", "gh:a:low"}) {
			t.Fatalf("orderAdvance Platt calibration = %v, want [gh:a:high gh:a:low]", got)
		}
	})

	t.Run("marks_kbmatch_manual_and_target_hits", func(t *testing.T) {
		savedOther := makeScoredRec("gh:fav:other", "FavCo", "Engineer", "Remote, US", at, nil)
		plain := makeScoredRec("gh:plain:1", "PlainCo", "Engineer", "Remote, US", at, nil)
		fav := makeScoredRec("gh:fav:1", "FavCo", "Engineer", "Remote, US", at, nil)
		all := []ledger.Record{savedOther, plain, fav}
		todo := []ledger.Record{plain, fav}
		orderAdvance(todo, all, nil, withSemantic(neutralSem), withMarks(map[posting.Key]marks.Mark{savedOther.Key: marks.Saved}))
		if got := keysOf(todo); !slices.Equal(got, []string{"gh:fav:1", "gh:plain:1"}) {
			t.Fatalf("orderAdvance marks = %v, want [gh:fav:1 gh:plain:1]", got)
		}

		// KBMatch
		todoKB := []ledger.Record{plain, fav}
		orderAdvance(todoKB, todoKB, nil, withSemantic(neutralSem), withKBMatch(func(r ledger.Record) (jobinsight.Slot, bool) {
			if r.Key == fav.Key {
				return jobinsight.Slot{Value: "core", Answered: true}, true
			}
			return jobinsight.Slot{Value: "unrelated", Answered: true}, true
		}))
		if got := keysOf(todoKB); !slices.Equal(got, []string{"gh:fav:1", "gh:plain:1"}) {
			t.Fatalf("orderAdvance kbmatch = %v, want [gh:fav:1 gh:plain:1]", got)
		}

		// Manual
		todoMan := []ledger.Record{plain, fav}
		orderAdvance(todoMan, todoMan, nil, withSemantic(neutralSem), withManual(func(r ledger.Record, slot string) (string, bool) {
			if slot != "role_fit" {
				return "", false
			}
			if r.Key == fav.Key {
				return "strong_fit", true
			}
			return "adjacent", true
		}))
		if got := keysOf(todoMan); !slices.Equal(got, []string{"gh:fav:1", "gh:plain:1"}) {
			t.Fatalf("orderAdvance manual = %v, want [gh:fav:1 gh:plain:1]", got)
		}

		// Target/Hits
		todoHits := []ledger.Record{plain, fav}
		orderAdvance(todoHits, todoHits, nil, withSemantic(neutralSem), withTargetHits(true, func(r ledger.Record) (int, int) {
			if r.Key == fav.Key {
				return 3, 5
			}
			return 0, 0
		}))
		if got := keysOf(todoHits); !slices.Equal(got, []string{"gh:fav:1", "gh:plain:1"}) {
			t.Fatalf("orderAdvance target/hits = %v, want [gh:fav:1 gh:plain:1]", got)
		}
	})

	t.Run("advanceOrder_loads_weights_and_marks", func(t *testing.T) {
		cfgPath, state := semanticSetup(t)
		cfg := loadCfg(t, cfgPath)
		covHeavy := rankfit.Shares{Fit: 0.05, Coverage: 0.70, Semantic: 0.05, Keyword: 0.05, Title: 0.05, Employer: 0.05, KBMatch: 0.05}
		cfg.RankWeightsFile = writeFittedWeightsFile(t, "adv.json", &covHeavy, nil)
		if _, err := marks.SetMark(marks.Dir(state), "gh:fav:other", marks.Saved, now()); err != nil {
			t.Fatal(err)
		}
		var warn bytes.Buffer
		opt := newWired(cfg, state, &warn).advanceOrder()
		if opt == nil {
			t.Fatal("advanceOrder returned nil with semantic on")
		}
		set := settingsOf([]orderOption{opt})
		if set.weights == nil {
			t.Fatalf("advanceOrder did not attach fitted weights (warn=%q)", warn.String())
		}
		if set.marks["gh:fav:other"] != marks.Saved {
			t.Fatalf("advanceOrder did not load marks: %+v", set.marks)
		}
	})
}

func TestWarmBeforeAdvanceAndPreAdvanceDocsApplyTitleRankUSFirstWeightsAndMarks(t *testing.T) {
	t.Run("titleRank_and_usFirst", func(t *testing.T) {
		cfgPath, state := semanticSetup(t)
		cfg := loadCfg(t, cfgPath)
		cfg.TitleSignals = config.TitleSignals{Include: []string{"Inference"}, Exclude: []string{"Sales"}}
		cfg.Semantic.WarmPerRun = 2 // preAdvanceBudget(2) = 2 (2 - 2/4 = 2)

		nonUS := semRec("gh:a:nonus", "Inference Engineer", infraDesc+" NonUS.")
		nonUS.Posting.Location = "London, UK"
		nonUS.Posting.PostedAt = now().AddDate(0, 0, -1)

		excludedUS := semRec("gh:a:sales", "Sales Engineer", infraDesc+" Sales.")
		excludedUS.Posting.Location = "San Francisco, CA"
		excludedUS.Posting.PostedAt = now().AddDate(0, 0, -1)

		usPlain := semRec("gh:a:usplain", "Software Engineer", infraDesc+" Plain.")
		usPlain.Posting.Location = "New York, NY"
		usPlain.Posting.PostedAt = now().AddDate(0, 0, -2)

		usIncluded := semRec("gh:a:usinc", "Inference Engineer", infraDesc+" USInc.")
		usIncluded.Posting.Location = "Remote, US"
		usIncluded.Posting.PostedAt = now().AddDate(0, 0, -4)

		recs := []ledger.Record{nonUS, excludedUS, usPlain, usIncluded}
		w := newWired(cfg, state, &bytes.Buffer{})
		rank := w.titleRank()

		// Direct preAdvanceDocs check: US included -> US plain -> non-US included -> excluded US.
		docs := preAdvanceDocs(recs, nil, rank, append(warmOrder(cfg), withUSFirst(true))...)
		want := []string{"gh:a:usinc", "gh:a:usplain", "gh:a:nonus", "gh:a:sales"}
		if got := docKeys(docs); !slices.Equal(got, want) {
			t.Fatalf("preAdvanceDocs order = %v, want %v", got, want)
		}

		// Capped warmBeforeAdvance(rank, usFirst=true) warms the top 2 US non-excluded postings.
		w.warmBeforeAdvance(context.Background(), recs, nil, rank, true)
		m, warning := semanticLookup(cfg, state)
		if m == nil {
			t.Fatalf("semanticLookup: %s", warning)
		}
		for _, r := range recs {
			_, ok := semanticScore(m, r)
			wantWarmed := r.Key == "gh:a:usinc" || r.Key == "gh:a:usplain"
			if ok != wantWarmed {
				t.Errorf("%s warmed=%v, want %v", r.Key, ok, wantWarmed)
			}
		}
	})

	t.Run("marks_and_weights_in_warmBeforeAdvance", func(t *testing.T) {
		cfgPath, state := semanticSetup(t)
		cfg := loadCfg(t, cfgPath)
		cfg.Semantic.WarmPerRun = 1 // preAdvanceBudget(1) = 1

		savedOther := semRec("gh:fav:other", "Engineer", infraDesc+" Other.")
		savedOther.Posting.Company = "FavCo"
		savedOther.Status = posting.Explained
		if _, err := marks.SetMark(marks.Dir(state), savedOther.Key, marks.Saved, now()); err != nil {
			t.Fatal(err)
		}

		plain := semRec("gh:plain:1", "Engineer", infraDesc+" Plain.")
		plain.Posting.Company = "PlainCo"
		fav := semRec("gh:fav:1", "Engineer", infraDesc+" Fav.")
		fav.Posting.Company = "FavCo"

		recs := []ledger.Record{savedOther, plain, fav}
		w := newWired(cfg, state, &bytes.Buffer{})
		w.warmBeforeAdvance(context.Background(), recs, nil, nil, false)
		m, warning := semanticLookup(cfg, state)
		if m == nil {
			t.Fatalf("semanticLookup: %s", warning)
		}
		if _, ok := semanticScore(m, fav); !ok {
			t.Error("expected FavCo posting (boosted by company mark) to be warmed first")
		}
		if _, ok := semanticScore(m, plain); ok {
			t.Error("expected PlainCo posting to be skipped under budget=1")
		}
	})
}

func TestWarmRankedUsesWeightsCalibrationAndMarks(t *testing.T) {
	at := now().Add(-48 * time.Hour)

	covHeavy := rankfit.Shares{Fit: 0.05, Coverage: 0.70, Semantic: 0.05, Keyword: 0.05, Title: 0.05, Employer: 0.05, KBMatch: 0.05}
	cal := map[string]jobinsight.Calibration{
		"cal-high": {A: 6, B: 2},
		"cal-low":  {A: 1, B: -4},
	}
	cfg := config.Default()
	cfg.RankWeightsFile = writeFittedWeightsFile(t, "warm.json", &covHeavy, cal)

	// 1) Fitted weights flip covBest ahead of fitBest.
	fitBest := makeScoredRec("gh:a:fit", "Acme", "Engineer", "Remote, US", at, map[string]string{
		"triage.role_fit": "strong_fit", "triage.role_fit.reading": "answered", "triage.role_fit.p": "0.95",
		ledger.AnnCoverage: "30", ledger.AnnRank: "30",
	})
	fitBest.Status = posting.Explained
	fitBest.Posting.Description = infraDesc + " Fit."

	covBest := makeScoredRec("gh:a:cov", "Acme", "Engineer", "Remote, US", at, map[string]string{
		"triage.role_fit": "partial_fit", "triage.role_fit.reading": "answered", "triage.role_fit.p": "0.95",
		ledger.AnnCoverage: "95", ledger.AnnRank: "95",
	})
	covBest.Status = posting.Explained
	covBest.Posting.Description = infraDesc + " Cov."

	docs, ranks := warmRanked([]ledger.Record{fitBest, covBest}, nil, cfg)
	if got := docKeys(docs); !slices.Equal(got, []string{"gh:a:cov", "gh:a:fit"}) {
		t.Fatalf("warmRanked fitted weights order = %v, want [gh:a:cov gh:a:fit]", got)
	}
	hCov := semantic.TextHash(covBest.Posting.Title, covBest.Posting.Description)
	hFit := semantic.TextHash(fitBest.Posting.Title, fitBest.Posting.Description)
	if ranks[hCov] <= ranks[hFit] {
		t.Fatalf("vector eviction rank should favor covBest (%v) over fitBest (%v)", ranks[hCov], ranks[hFit])
	}

	// 2) Platt calibration separates otherwise tied postings.
	calLow := makeScoredRec("gh:a:low", "Acme", "Engineer", "Remote, US", at, map[string]string{
		"triage.role_fit": "strong_fit", "triage.role_fit.reading": "answered", "triage.role_fit.p": "0.85", "triage.role_fit.backend": "cal-low",
		ledger.AnnCoverage: "50", ledger.AnnRank: "50",
	})
	calLow.Status = posting.Explained
	calLow.Posting.Description = infraDesc + " CalLow."

	calHigh := makeScoredRec("gh:a:high", "Acme", "Engineer", "Remote, US", at, map[string]string{
		"triage.role_fit": "strong_fit", "triage.role_fit.reading": "answered", "triage.role_fit.p": "0.85", "triage.role_fit.backend": "cal-high",
		ledger.AnnCoverage: "50", ledger.AnnRank: "50",
	})
	calHigh.Status = posting.Explained
	calHigh.Posting.Description = infraDesc + " CalHigh."

	docsCal, _ := warmRanked([]ledger.Record{calLow, calHigh}, nil, cfg)
	if got := docKeys(docsCal); !slices.Equal(got, []string{"gh:a:high", "gh:a:low"}) {
		t.Fatalf("warmRanked Platt calibration order = %v, want [gh:a:high gh:a:low]", got)
	}

	// 3) Marks boost company postings in warmRanked.
	savedOther := makeScoredRec("gh:fav:other", "FavCo", "Engineer", "Remote, US", at, map[string]string{ledger.AnnCoverage: "60", ledger.AnnRank: "60"})
	savedOther.Status = posting.Dead
	savedOther.BodyEvicted = true

	plain := makeScoredRec("gh:plain:1", "PlainCo", "Engineer", "Remote, US", at, map[string]string{ledger.AnnCoverage: "60", ledger.AnnRank: "60"})
	plain.Status = posting.Explained
	plain.Posting.Description = infraDesc + " Plain."

	fav := makeScoredRec("gh:fav:1", "FavCo", "Engineer", "Remote, US", at, map[string]string{ledger.AnnCoverage: "60", ledger.AnnRank: "60"})
	fav.Status = posting.Explained
	fav.Posting.Description = infraDesc + " Fav."

	mk := map[posting.Key]marks.Mark{savedOther.Key: marks.Saved}
	docsMk, _ := warmRanked([]ledger.Record{savedOther, plain, fav}, mk, config.Default())
	if got := docKeys(docsMk); !slices.Equal(got, []string{"gh:fav:1", "gh:plain:1"}) {
		t.Fatalf("warmRanked marks order = %v, want [gh:fav:1 gh:plain:1]", got)
	}
}

func TestSchedulersAdversarialDegradeSafely(t *testing.T) {
	at := now().Add(-24 * time.Hour)

	t.Run("unreadable_marks", func(t *testing.T) {
		cfgPath, state := semanticSetup(t)
		cfg := loadCfg(t, cfgPath)
		// Place a regular file at marks.Dir(state) so marks.Read/ReadMarks fail under any UID.
		if err := os.WriteFile(marks.Dir(state), []byte("not-a-dir"), 0o600); err != nil {
			t.Fatal(err)
		}

		r1 := makeScoredRec("gh:a:1", "Acme", "Engineer", "Remote, US", at, map[string]string{ledger.AnnCoverage: "40", ledger.AnnRank: "40", pipeline.AnnNotesDeferred: pipeline.DeferBudget})
		r2 := makeScoredRec("gh:a:2", "Acme", "Engineer", "Remote, US", at, map[string]string{ledger.AnnCoverage: "90", ledger.AnnRank: "90", pipeline.AnnNotesDeferred: pipeline.DeferBudget})
		recs := []ledger.Record{r1, r2}

		// orderNotesDrain degrades safely and logs warning.
		var drainWarn bytes.Buffer
		todo := slices.Clone(recs)
		newWired(cfg, state, &drainWarn).orderNotesDrain(todo, recs)
		if len(todo) != 2 || todo[0].Key != "gh:a:2" {
			t.Fatalf("orderNotesDrain with unreadable marks: %v", keysOf(todo))
		}
		if !strings.Contains(drainWarn.String(), "marks unreadable") {
			t.Errorf("expected marks warning in orderNotesDrain, got %q", drainWarn.String())
		}

		// notesRelevance degrades safely and logs warning.
		var relWarn bytes.Buffer
		rel := notesRelevance(cfg, state, func() []ledger.Record { return recs }, func(f string, a ...any) {
			relWarn.WriteString(f)
		})
		if score, ok := rel(r2); !ok || score <= 0 {
			t.Fatalf("notesRelevance with unreadable marks: score=%v ok=%v", score, ok)
		}
		if !strings.Contains(relWarn.String(), "marks unreadable") {
			t.Errorf("expected marks warning in notesRelevance, got %q", relWarn.String())
		}

		// advanceOrder degrades safely and logs warning.
		var advWarn bytes.Buffer
		opt := newWired(cfg, state, &advWarn).advanceOrder()
		if opt == nil {
			t.Fatal("advanceOrder returned nil on unreadable marks")
		}
		if !strings.Contains(advWarn.String(), "marks unreadable") {
			t.Errorf("expected marks warning in advanceOrder, got %q", advWarn.String())
		}

		// warmBeforeAdvance degrades safely and logs warning.
		var warmWarn bytes.Buffer
		live := []ledger.Record{semRec("gh:a:live1", "Engineer", infraDesc)}
		newWired(cfg, state, &warmWarn).warmBeforeAdvance(context.Background(), live, nil, nil, false)
		if !strings.Contains(warmWarn.String(), "marks unreadable") {
			t.Errorf("expected marks warning in warmBeforeAdvance, got %q", warmWarn.String())
		}
	})

	t.Run("invalid_rank_weights_file", func(t *testing.T) {
		corrupt := filepath.Join(t.TempDir(), "corrupt.json")
		if err := os.WriteFile(corrupt, []byte("{not valid json"), 0o600); err != nil {
			t.Fatal(err)
		}
		missing := filepath.Join(t.TempDir(), "missing.json")

		for _, tc := range []struct {
			name string
			path string
		}{
			{"corrupt", corrupt},
			{"missing", missing},
		} {
			t.Run(tc.name, func(t *testing.T) {
				cfgPath, state := semanticSetup(t)
				cfg := loadCfg(t, cfgPath)
				cfg.RankWeightsFile = tc.path

				r1 := makeScoredRec("gh:a:1", "Acme", "Engineer", "Remote, US", at, map[string]string{ledger.AnnCoverage: "40", ledger.AnnRank: "40", pipeline.AnnNotesDeferred: pipeline.DeferBudget})
				r2 := makeScoredRec("gh:a:2", "Acme", "Engineer", "Remote, US", at, map[string]string{ledger.AnnCoverage: "90", ledger.AnnRank: "90", pipeline.AnnNotesDeferred: pipeline.DeferBudget})
				recs := []ledger.Record{r1, r2}

				var drainWarn bytes.Buffer
				todo := slices.Clone(recs)
				newWired(cfg, state, &drainWarn).orderNotesDrain(todo, recs)
				if len(todo) != 2 || todo[0].Key != "gh:a:2" {
					t.Fatalf("orderNotesDrain degraded order: %v", keysOf(todo))
				}
				if !strings.Contains(drainWarn.String(), "rank_weights_file") {
					t.Errorf("expected rank_weights_file warning in orderNotesDrain, got %q", drainWarn.String())
				}

				var relWarn bytes.Buffer
				rel := notesRelevance(cfg, state, func() []ledger.Record { return recs }, func(f string, a ...any) {
					relWarn.WriteString(f)
					for _, x := range a {
						if s, ok := x.(string); ok {
							relWarn.WriteString(s)
						}
					}
				})
				if score, ok := rel(r2); !ok || score <= 0 {
					t.Fatalf("notesRelevance degraded: score=%v ok=%v", score, ok)
				}
				if !strings.Contains(relWarn.String(), "rank_weights_file") {
					t.Errorf("expected rank_weights_file warning in notesRelevance, got %q", relWarn.String())
				}

				var advWarn bytes.Buffer
				opt := newWired(cfg, state, &advWarn).advanceOrder()
				if opt == nil {
					t.Fatal("advanceOrder returned nil")
				}
				if set := settingsOf([]orderOption{opt}); set.weights != nil {
					t.Errorf("expected nil (hand) weights on invalid file, got %+v", set.weights)
				}
				if !strings.Contains(advWarn.String(), "rank_weights_file") {
					t.Errorf("expected rank_weights_file warning in advanceOrder, got %q", advWarn.String())
				}

				var warmWarn bytes.Buffer
				live := []ledger.Record{semRec("gh:a:live1", "Engineer", infraDesc)}
				newWired(cfg, state, &warmWarn).warmBeforeAdvance(context.Background(), live, nil, nil, false)
				if !strings.Contains(warmWarn.String(), "rank_weights_file") {
					t.Errorf("expected rank_weights_file warning in warmBeforeAdvance, got %q", warmWarn.String())
				}

				docs, ranks := warmRanked([]ledger.Record{r1, r2}, nil, cfg)
				if len(docs) != 2 || len(ranks) == 0 {
					t.Fatalf("warmRanked degraded unexpectedly: docs=%d ranks=%d", len(docs), len(ranks))
				}
			})
		}
	})

	t.Run("empty_and_single_candidates", func(t *testing.T) {
		cfg := config.Default()
		w := newWired(cfg, t.TempDir(), &bytes.Buffer{})

		// Empty slices
		w.orderNotesDrain(nil, nil)
		w.orderNotesDrain([]ledger.Record{}, nil)
		if scores := orderAdvance(nil, nil, nil, warmOrder(cfg)...); len(scores) != 0 {
			t.Errorf("orderAdvance(nil) returned %v", scores)
		}
		if docs := preAdvanceDocs(nil, nil, nil, warmOrder(cfg)...); len(docs) != 0 {
			t.Errorf("preAdvanceDocs(nil) returned %v", docs)
		}
		if todo, scores := warmRecords(nil, nil, warmOrder(cfg)...); len(todo) != 0 || len(scores) != 0 {
			t.Errorf("warmRecords(nil) returned %d, %d", len(todo), len(scores))
		}
		if docs, ranks := warmRanked(nil, nil, cfg); len(docs) != 0 || ranks == nil || len(ranks) != 0 {
			t.Errorf("warmRanked(nil) returned %d, %v", len(docs), ranks)
		}

		// Single element
		one := []ledger.Record{semRec("gh:a:only", "Engineer", infraDesc)}
		w.orderNotesDrain(one, one)
		if len(one) != 1 || one[0].Key != "gh:a:only" {
			t.Errorf("orderNotesDrain(single) mutated unexpectedly: %v", keysOf(one))
		}
		if docs := preAdvanceDocs(one, nil, nil, warmOrder(cfg)...); len(docs) != 1 || docs[0].Key != "gh:a:only" {
			t.Errorf("preAdvanceDocs(single) returned %v", docKeys(docs))
		}
	})
}
