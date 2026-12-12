package main

import (
	"fmt"
	"os"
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

func TestOrderNotesDrainAndNotesRelevanceMatchDigestWithFittedWeightsAndMarks(t *testing.T) {
	fixedNow(t)
	stateDir := t.TempDir()

	// Fitted weights strongly emphasize Coverage over Fit so fitted ranking
	// flips the relative order compared to DefaultWeights.
	fittedShares := rankfit.Shares{
		Fit:      0.05,
		Coverage: 0.70,
		Semantic: 0.05,
		Keyword:  0.05,
		Title:    0.05,
		Employer: 0.05,
		KBMatch:  0.05,
	}
	rep := &rankfit.Report{
		Weights: &rankfit.FitResult{
			Shares:       fittedShares,
			FitAccuracy:  0.70,
			HandAccuracy: 0.60,
			HeldOutPairs: 400,
			GainLo:       0.05,
			GainHi:       0.15,
			Resamples:    1000,
		},
	}
	cfg := gateFile(t, "parity-weights.json", rankfit.File{Shares: &fittedShares, Report: rep})
	cfg.TargetSummary = "ML systems, inference, Go, Rust"

	at := now().Add(-24 * time.Hour)
	mkRec := func(key, company, fitVal, cov string) ledger.Record {
		k := posting.Key(key)
		return ledger.Record{
			Key:       k,
			Status:    posting.Explained,
			FirstSeen: at,
			Posting: posting.Posting{
				Key:         k,
				Company:     company,
				Title:       "ML Engineer",
				Description: "Build inference systems in Go and Rust.",
				PostedAt:    at,
			},
			Annotations: map[string]string{
				"triage.role_fit":         fitVal,
				"triage.role_fit.reading": "answered",
				"triage.role_fit.p":       "0.9",
				ledger.AnnCoverage:        cov,
				ledger.AnnRank:            cov,
			},
		}
	}

	// Role A: strong_fit with low coverage (30), unmarked company Alpha.
	// Role B: partial_fit with high coverage (90), company Beta with 4 saved marks.
	// Under DefaultWeights without marks, A's strong_fit is competitive; under fitted
	// weights + Beta's company marks, B clearly leads A in both Relevance and Score.
	recA := mkRec("gh:alpha:1", "Alpha", "strong_fit", "30")
	recB := mkRec("gh:beta:1", "Beta", "partial_fit", "90")
	var all []ledger.Record
	all = append(all, recA, recB)

	// Seed 4 saved postings for Beta so Beta gets a company marks boost.
	marksDir := marks.Dir(stateDir)
	for i := range 4 {
		k := posting.Key(fmt.Sprintf("gh:beta:saved-%d", i))
		all = append(all, mkRec(string(k), "Beta", "strong_fit", "80"))
		if _, err := marks.SetMark(marksDir, k, marks.Saved, at); err != nil {
			t.Fatalf("marks.SetMark(%s): %v", k, err)
		}
	}

	// Build digest's RankContext via digestOptions + marks.ReadMarks.
	dopts, warn := digestOptions(cfg, stateDir)
	if warn != "" {
		t.Fatalf("unexpected digestOptions warning: %s", warn)
	}
	if dopts.Weights == nil || dopts.RankContext == nil {
		t.Fatalf("digestOptions missing Weights (%v) or RankContext (%v)", dopts.Weights != nil, dopts.RankContext != nil)
	}
	digestMarks, err := marks.ReadMarks(marksDir)
	if err != nil {
		t.Fatalf("marks.ReadMarks: %v", err)
	}
	digestRC := dopts.RankContext(all, digestMarks, now())
	wantA := digestRC.ScoreOf(recA)
	wantB := digestRC.ScoreOf(recB)

	// Sanity check: fitted weights + marks actually changed the scores vs DefaultWeights + nil marks.
	plainRC := jobinsight.NewRankContext(all, nil, now())
	plainB := jobinsight.Score(jobinsight.InputsFor(recB, plainRC))
	if wantB.Relevance == plainB.Relevance || wantB.Score == plainB.Score {
		t.Fatalf("expected fitted weights + marks to change B's score/relevance (got %+v vs plain %+v)", wantB, plainB)
	}
	if !(wantB.Relevance > wantA.Relevance && wantB.Score > wantA.Score) {
		t.Fatalf("expected B (%+v) to outrank A (%+v) under fitted weights + marks", wantB, wantA)
	}

	// 1. notesRelevance must match digestRC's Relevance and RelevanceKnown identically.
	var warnings []string
	warnf := func(format string, args ...any) {
		warnings = append(warnings, fmt.Sprintf(format, args...))
	}
	rel := notesRelevance(cfg, stateDir, func() []ledger.Record { return all }, warnf)
	for _, tc := range []struct {
		name string
		rec  ledger.Record
		want jobinsight.Result
	}{
		{"A", recA, wantA},
		{"B", recB, wantB},
	} {
		gotRel, gotOK := rel(tc.rec)
		if gotRel != tc.want.Relevance || gotOK != (tc.want.RelevanceKnown > 0) {
			t.Errorf("notesRelevance(%s) = (%.1f, %v), want digest (%.1f, %v)",
				tc.name, gotRel, gotOK, tc.want.Relevance, tc.want.RelevanceKnown > 0)
		}
	}

	// 2. wired.orderNotesDrain must order [A, B] -> [B, A] matching digest scores.
	var drainWarnBuf strings.Builder
	w := &wired{cfg: cfg, stateDir: stateDir, warn: &drainWarnBuf}
	todo := []ledger.Record{recA, recB}
	w.orderNotesDrain(todo, all)
	if todo[0].Key != recB.Key || todo[1].Key != recA.Key {
		t.Errorf("orderNotesDrain order = [%s, %s], want [%s, %s]", todo[0].Key, todo[1].Key, recB.Key, recA.Key)
	}
	if len(warnings) != 0 || drainWarnBuf.Len() != 0 {
		t.Errorf("unexpected warnings: %v %q", warnings, drainWarnBuf.String())
	}

	// 3. Direct RankContext parity: newRankContext produces identical ScoreOf as digestRC.
	unifiedRC := newRankContext(cfg, stateDir, all, warnf)
	for _, r := range []ledger.Record{recA, recB} {
		got := unifiedRC.ScoreOf(r)
		want := digestRC.ScoreOf(r)
		if got.Score != want.Score || got.Relevance != want.Relevance || got.Company != want.Company {
			t.Errorf("%s: newRankContext ScoreOf = %+v, want digest %+v", r.Key, got, want)
		}
	}
}

func TestNotesDrainAndNotesRelevanceFailOpenWhenMarksUnreadable(t *testing.T) {
	fixedNow(t)
	stateDir := t.TempDir()
	// Place a regular file at marks.Dir so marks.Read fails reliably under any UID.
	if err := os.WriteFile(marks.Dir(stateDir), []byte("not a directory"), 0o600); err != nil {
		t.Fatal(err)
	}

	cfg := config.Default()
	recLow := relRec("low", map[string]string{ledger.AnnRank: "30", ledger.AnnCoverage: "30"})
	recHigh := relRec("high", map[string]string{ledger.AnnRank: "90", ledger.AnnCoverage: "90"})
	all := []ledger.Record{recLow, recHigh}

	// notesRelevance fails open with a warning and still computes valid relevance.
	var relWarns []string
	rel := notesRelevance(cfg, stateDir, func() []ledger.Record { return all }, func(format string, args ...any) {
		relWarns = append(relWarns, fmt.Sprintf(format, args...))
	})
	hi, okHi := rel(recHigh)
	lo, okLo := rel(recLow)
	if !okHi || !okLo || !(hi > lo) {
		t.Errorf("notesRelevance failed to fail open: hi=(%.1f,%v) lo=(%.1f,%v)", hi, okHi, lo, okLo)
	}
	if !strings.Contains(strings.Join(relWarns, "\n"), "marks") {
		t.Errorf("notesRelevance emitted no marks warning: %v", relWarns)
	}

	// orderNotesDrain fails open with a warning and still orders high before low.
	var drainWarnBuf strings.Builder
	w := &wired{
		cfg:      cfg,
		stateDir: stateDir,
		warn:     &drainWarnBuf,
	}
	todo := []ledger.Record{recLow, recHigh}
	w.orderNotesDrain(todo, all)
	if todo[0].Key != recHigh.Key || todo[1].Key != recLow.Key {
		t.Errorf("orderNotesDrain order = [%s, %s], want [%s, %s]", todo[0].Key, todo[1].Key, recHigh.Key, recLow.Key)
	}
	if !strings.Contains(drainWarnBuf.String(), "marks") {
		t.Errorf("orderNotesDrain emitted no marks warning: %q", drainWarnBuf.String())
	}
}
