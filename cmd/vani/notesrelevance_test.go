package main

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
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
)

func relRec(id string, ann map[string]string) ledger.Record {
	k := posting.Key("gh:acme:" + id)
	return ledger.Record{Key: k, Status: posting.Scored, Annotations: ann,
		Posting: posting.Posting{Key: k, Company: "Acme", Title: "ML Engineer", Description: "Build inference systems in Go and Rust."}}
}

// The gate's relevance is jobinsight.Result.Relevance from the Jobs views' own
// ranking context, age-free. Coverage 0 is an input, not "unknown"; only a
// posting nothing is known about (RelevanceKnown 0) has no relevance.
func TestNotesRelevanceIsTheRankingsRelevance(t *testing.T) {
	cfg := config.Default()
	cfg.TargetSummary = "ML systems, inference, Go, Rust"
	recs := []ledger.Record{
		relRec("1", map[string]string{ledger.AnnRank: "80", ledger.AnnCoverage: "80", "triage.role_fit": "strong_fit", "triage.role_fit.reading": "answered"}),
		relRec("2", map[string]string{ledger.AnnRank: "0", ledger.AnnCoverage: "0"}), // the suspected parse failure
		relRec("3", map[string]string{}),
	}
	rel := notesRelevance(cfg, t.TempDir(), func() []ledger.Record { return recs }, func(string, ...any) {})

	in, err := newInsightFor(cfg, nil, t.TempDir(), jobinsight.DefaultScoreHalfLifeDays, ledger.Snapshot{Records: recs}, nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range recs {
		want := jobinsight.Score(jobinsight.InputsFor(r, in.rc))
		got, state := rel(r)
		wantState := pipeline.RelevanceUnknown
		if want.RelevanceKnown > 0 {
			wantState = pipeline.RelevanceKnown
		}
		if got != want.Relevance || state != wantState {
			t.Errorf("%s: gate reads %v %v, ranking says %v known %v", r.Key, got, state, want.Relevance, want.RelevanceKnown)
		}
	}
	if _, state := rel(recs[1]); state != pipeline.RelevanceKnown {
		t.Error("coverage 0 alone made relevance unknown")
	}
	bare := notesRelevance(config.Default(), t.TempDir(), func() []ledger.Record { return recs }, func(string, ...any) {}) // no target summary
	if _, state := bare(recs[2]); state != pipeline.RelevanceUnknown {
		t.Errorf("a posting nothing is known about returned state %v, want RelevanceUnknown", state)
	}
	hi, _ := rel(recs[0])
	lo, _ := rel(recs[1])
	if hi <= lo {
		t.Errorf("strong fit with 80%% coverage (%v) must outrank coverage 0 (%v)", hi, lo)
	}
}

// Age must not move the gate: the same posting seen a year ago and today reads
// the same relevance.
func TestNotesRelevanceIgnoresAge(t *testing.T) {
	cfg := config.Default()
	a := relRec("1", map[string]string{ledger.AnnRank: "60", ledger.AnnCoverage: "60"})
	b := relRec("2", map[string]string{ledger.AnnRank: "60", ledger.AnnCoverage: "60"})
	a.FirstSeen, b.FirstSeen = now().AddDate(-1, 0, 0), now()
	a.Posting.PostedAt = a.FirstSeen
	rel := notesRelevance(cfg, t.TempDir(), func() []ledger.Record { return []ledger.Record{a, b} }, func(string, ...any) {})
	x, _ := rel(a)
	y, _ := rel(b)
	if x != y {
		t.Fatalf("relevance moved with age: %v vs %v", x, y)
	}
}

func relRecCo(key, company string, ann map[string]string) ledger.Record {
	k := posting.Key(key)
	return ledger.Record{Key: k, Status: posting.Scored, Annotations: ann,
		Posting: posting.Posting{Key: k, Company: company, Title: "ML Engineer", Description: "Build inference systems in Go and Rust."}}
}

func writeFittedShares(t *testing.T, sh rankfit.Shares) config.Config {
	t.Helper()
	rep := &rankfit.Report{Weights: &rankfit.FitResult{
		Shares: sh, FitAccuracy: 0.65, HandAccuracy: 0.60, HeldOutPairs: 400,
		GainLo: 0.02, GainHi: 0.08, Resamples: 1000,
	}}
	return gateFile(t, "fitted.json", rankfit.File{Shares: &sh, Report: rep})
}

// notesRelevance applies fitted weights and saved/applied company marks to match
// RankContext.ScoreOf (the same scorer internal/digest uses).
func TestNotesRelevanceAppliesFittedWeightsAndMarks(t *testing.T) {
	sh := rankfit.Shares{Fit: 0.05, Coverage: 0.70, Semantic: 0.05, Keyword: 0.05, Title: 0.05, Employer: 0.05, KBMatch: 0.05}
	cfg := writeFittedShares(t, sh)
	stateDir := t.TempDir()
	at := time.Date(2026, 10, 18, 12, 0, 0, 0, time.UTC)

	covHigh := relRecCo("gh:alpha:1", "Alpha", map[string]string{
		ledger.AnnCoverage: "95", "triage.role_fit": "adjacent", "triage.role_fit.reading": "answered",
	})
	fitHigh := relRecCo("gh:beta:1", "Beta", map[string]string{
		ledger.AnnCoverage: "15", "triage.role_fit": "strong_fit", "triage.role_fit.reading": "answered",
	})
	// Saved/applied marks on other Alpha roles lift Alpha's company factor.
	alphaOther1 := relRecCo("gh:alpha:2", "Alpha", nil)
	alphaOther2 := relRecCo("gh:alpha:3", "Alpha", nil)
	if _, err := marks.SetMark(marks.Dir(stateDir), alphaOther1.Key, marks.Saved, at); err != nil {
		t.Fatal(err)
	}
	if _, err := marks.SetMark(marks.Dir(stateDir), alphaOther2.Key, marks.Applied, at); err != nil {
		t.Fatal(err)
	}
	recs := []ledger.Record{covHigh, fitHigh, alphaOther1, alphaOther2}

	var warns []string
	rel := notesRelevance(cfg, stateDir, func() []ledger.Record { return recs }, func(f string, a ...any) {
		warns = append(warns, fmt.Sprintf(f, a...))
	})

	// Reference RankContext built identically to internal/digest.newScorer.
	mk, err := marks.Read(marks.Dir(stateDir))
	if err != nil {
		t.Fatal(err)
	}
	in, err := newInsightFor(cfg, nil, stateDir, jobinsight.DefaultScoreHalfLifeDays, ledger.Snapshot{Records: recs}, mk)
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range []ledger.Record{covHigh, fitHigh} {
		want := in.rc.ScoreOf(r)
		got, state := rel(r)
		wantState := pipeline.RelevanceUnknown
		if want.RelevanceKnown > 0 {
			wantState = pipeline.RelevanceKnown
		}
		if got != want.Relevance || state != wantState {
			t.Errorf("%s: notesRelevance=%v (%v), want RankContext.ScoreOf=%v (known=%v)", r.Key, got, state, want.Relevance, want.RelevanceKnown)
		}
	}
	// Verify fitted weights + marks actually moved relevance away from DefaultWeights/nil marks.
	covRel, _ := rel(covHigh)
	fitRel, _ := rel(fitHigh)
	if !(covRel > fitRel) {
		t.Errorf("with coverage-heavy fitted weights + Alpha marks, covHigh (%.1f) must exceed fitHigh (%.1f)", covRel, fitRel)
	}
	if len(warns) != 0 {
		t.Errorf("unexpected warnings: %v", warns)
	}
}

// An unreadable marks directory warns and falls back to empty marks without
// aborting notesRelevance.
func TestNotesRelevanceUnreadableMarksFailsOpenWithWarning(t *testing.T) {
	cfg := config.Default()
	stateDir := t.TempDir()
	// Corrupt marks.jsonl so marks.Read returns an error.
	if err := os.MkdirAll(marks.Dir(stateDir), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(marks.Dir(stateDir), "marks.jsonl"), []byte("{not json\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	r := relRecCo("gh:acme:1", "Acme", map[string]string{ledger.AnnCoverage: "75"})
	var warns []string
	rel := notesRelevance(cfg, stateDir, func() []ledger.Record { return []ledger.Record{r} }, func(f string, a ...any) {
		warns = append(warns, fmt.Sprintf(f, a...))
	})
	got, state := rel(r)
	if state != pipeline.RelevanceKnown || got <= 0 {
		t.Fatalf("unreadable marks should fail open with valid relevance, got %.1f (%v)", got, state)
	}
	if len(warns) == 0 || !strings.Contains(warns[0], "marks unreadable") {
		t.Errorf("expected marks unreadable warning, got %v", warns)
	}
}

// wired.orderNotesDrain applies fitted weights and saved/applied company marks
// identically to RankContext.ScoreOf (matching internal/digest).
func TestOrderNotesDrainAppliesFittedWeightsAndMarks(t *testing.T) {
	t.Run("fitted weights flip drain order", func(t *testing.T) {
		sh := rankfit.Shares{Fit: 0.05, Coverage: 0.70, Semantic: 0.05, Keyword: 0.05, Title: 0.05, Employer: 0.05, KBMatch: 0.05}
		cfg := writeFittedShares(t, sh)
		stateDir := t.TempDir()

		covHigh := relRecCo("gh:alpha:1", "Alpha", map[string]string{
			ledger.AnnCoverage: "95", "triage.role_fit": "adjacent", "triage.role_fit.reading": "answered",
		})
		fitHigh := relRecCo("gh:beta:1", "Beta", map[string]string{
			ledger.AnnCoverage: "15", "triage.role_fit": "strong_fit", "triage.role_fit.reading": "answered",
		})
		// DefaultWeights puts fitHigh ahead of covHigh; fitted weights reverse it.
		var warnBuf bytes.Buffer
		w := &wired{cfg: cfg, stateDir: stateDir, warn: &warnBuf}
		todo := []ledger.Record{fitHigh, covHigh}
		w.orderNotesDrain(todo, todo)
		if todo[0].Key != covHigh.Key {
			t.Fatalf("fitted weights order: got [%s, %s], want [%s, %s]", todo[0].Key, todo[1].Key, covHigh.Key, fitHigh.Key)
		}
		if warnBuf.Len() != 0 {
			t.Errorf("unexpected warning: %s", warnBuf.String())
		}
	})

	t.Run("company marks lift drain order", func(t *testing.T) {
		cfg := config.Default()
		stateDir := t.TempDir()
		at := time.Date(2026, 10, 18, 12, 0, 0, 0, time.UTC)

		ann := map[string]string{ledger.AnnCoverage: "70", "triage.role_fit": "partial_fit", "triage.role_fit.reading": "answered"}
		plain := relRecCo("gh:plain:1", "PlainCo", ann)
		liked := relRecCo("gh:liked:1", "LikedCo", ann)
		likedOther1 := relRecCo("gh:liked:2", "LikedCo", nil)
		likedOther2 := relRecCo("gh:liked:3", "LikedCo", nil)
		if _, err := marks.SetMark(marks.Dir(stateDir), likedOther1.Key, marks.Saved, at); err != nil {
			t.Fatal(err)
		}
		if _, err := marks.SetMark(marks.Dir(stateDir), likedOther2.Key, marks.Applied, at); err != nil {
			t.Fatal(err)
		}
		all := []ledger.Record{plain, liked, likedOther1, likedOther2}
		todo := []ledger.Record{plain, liked}
		var warnBuf bytes.Buffer
		w := &wired{cfg: cfg, stateDir: stateDir, warn: &warnBuf}
		w.orderNotesDrain(todo, all)
		if todo[0].Key != liked.Key {
			t.Fatalf("company marks order: got [%s, %s], want [%s, %s]", todo[0].Key, todo[1].Key, liked.Key, plain.Key)
		}
		if warnBuf.Len() != 0 {
			t.Errorf("unexpected warning: %s", warnBuf.String())
		}
	})
}

// An unreadable marks directory warns and falls back to empty marks without
// aborting wired.orderNotesDrain.
func TestOrderNotesDrainUnreadableMarksFailsOpenWithWarning(t *testing.T) {
	cfg := config.Default()
	stateDir := t.TempDir()
	if err := os.MkdirAll(marks.Dir(stateDir), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(marks.Dir(stateDir), "marks.jsonl"), []byte("{not json\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	lo := relRecCo("gh:a:1", "Alpha", map[string]string{ledger.AnnCoverage: "20"})
	hi := relRecCo("gh:b:1", "Beta", map[string]string{ledger.AnnCoverage: "90"})
	todo := []ledger.Record{lo, hi}
	var warnBuf bytes.Buffer
	w := &wired{cfg: cfg, stateDir: stateDir, warn: &warnBuf}
	w.orderNotesDrain(todo, todo)
	if todo[0].Key != hi.Key {
		t.Fatalf("fail-open order: got [%s, %s], want [%s, %s]", todo[0].Key, todo[1].Key, hi.Key, lo.Key)
	}
	if !strings.Contains(warnBuf.String(), "marks unreadable") {
		t.Errorf("expected marks unreadable warning, got %q", warnBuf.String())
	}
}
