package main

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/bharathvbcr/Vani/internal/config"
	"github.com/bharathvbcr/Vani/internal/digest"
	"github.com/bharathvbcr/Vani/internal/jobinsight"
	"github.com/bharathvbcr/Vani/internal/ledger"
	"github.com/bharathvbcr/Vani/internal/marks"
	"github.com/bharathvbcr/Vani/internal/posting"
	"github.com/bharathvbcr/Vani/internal/rankfit"
)

func writeFittedWeightsFile(t *testing.T, dir string, shares rankfit.Shares) string {
	t.Helper()
	path := filepath.Join(dir, "rank-weights.json")
	f := rankfit.File{
		V:        rankfit.FileVersion,
		FittedAt: time.Date(2026, 6, 1, 0, 0, 0, 0, time.UTC),
		Shares:   &shares,
		Report: &rankfit.Report{
			Weights: &rankfit.FitResult{
				Shares:       shares,
				Hand:         rankfit.SharesOf(jobinsight.DefaultWeights()),
				FitAccuracy:  0.86,
				HandAccuracy: 0.74,
				HeldOutPairs: 300,
				HeldOutItems: 80,
				GainLo:       0.04,
				GainHi:       0.18,
				Resamples:    rankfit.BootstrapResamples,
				Converged:    true,
			},
		},
	}
	if err := rankfit.Write(path, f); err != nil {
		t.Fatalf("rankfit.Write: %v", err)
	}
	return path
}

func makeRankRec(key, company, title string, status posting.Status, at time.Time, ann map[string]string) ledger.Record {
	k := posting.Key(key)
	return ledger.Record{
		Key:         k,
		Status:      status,
		FirstSeen:   at,
		Annotations: ann,
		Posting: posting.Posting{
			Key:         k,
			Company:     company,
			Title:       title,
			Description: "Build distributed backend systems.",
			PostedAt:    at,
		},
	}
}

// Regression test: orderNotesDrain, notesRelevance, and internal/digest produce
// identical relevance and ordering under fitted weights and company marks, and
// orderAdvance reflects fitted weights and saved/applied company marks.
func TestRankScorerParityWithDigest(t *testing.T) {
	fixedNow := time.Date(2026, 6, 10, 12, 0, 0, 0, time.UTC)
	prevNow := now
	now = func() time.Time { return fixedNow }
	t.Cleanup(func() { now = prevNow })

	stateDir := t.TempDir()
	// Fitted shares heavily weight coverage over role_fit so the fitted order
	// flips relative to DefaultWeights.
	shares := rankfit.Shares{
		Fit:      0.05,
		Coverage: 0.85,
		Semantic: 0.05,
		Keyword:  0.01,
		Title:    0.02,
		Employer: 0.02,
		KBMatch:  0.00,
	}
	weightsPath := writeFittedWeightsFile(t, stateDir, shares)

	cfg := config.Default()
	cfg.RankWeightsFile = weightsPath

	w, used, warn := rankWeights(cfg)
	if w == nil || warn != "" {
		t.Fatalf("rankWeights failed: w=%v used=%q warn=%q", w, used, warn)
	}

	// Mark other postings at Beta Corp as Saved and Applied so Beta Corp gets a
	// company marks lift without self-vouching on the candidate posting.
	mDir := marks.Dir(stateDir)
	for i := 1; i <= 4; i++ {
		mk := marks.Saved
		if i%2 == 0 {
			mk = marks.Applied
		}
		if _, err := marks.SetMark(mDir, posting.Key(fmt.Sprintf("gh:beta:hist-%d", i)), mk, fixedNow); err != nil {
			t.Fatalf("marks.SetMark: %v", err)
		}
	}

	// Posting A (Alpha Corp, unmarked): strong_fit, low coverage (25).
	// Posting B (Beta Corp, 4 liked marks): adjacent fit, high coverage (90).
	// Posting C (Beta Corp, 4 liked marks): same signals as A (strong_fit, cov 25)
	// so the company marks lift alone separates C above A.
	recA := makeRankRec("gh:alpha:a", "Alpha Corp", "Software Engineer", posting.Explained, fixedNow.Add(-24*time.Hour), map[string]string{
		ledger.AnnRank:            "25",
		ledger.AnnCoverage:        "25",
		"triage.role_fit":         "strong_fit",
		"triage.role_fit.reading": "answered",
		"triage.role_fit.p":       "0.95",
	})
	recB := makeRankRec("gh:beta:b", "Beta Corp", "Software Engineer", posting.Explained, fixedNow.Add(-24*time.Hour), map[string]string{
		ledger.AnnRank:            "90",
		ledger.AnnCoverage:        "90",
		"triage.role_fit":         "adjacent",
		"triage.role_fit.reading": "answered",
		"triage.role_fit.p":       "0.90",
	})
	recC := makeRankRec("gh:beta:c", "Beta Corp", "Software Engineer", posting.Explained, fixedNow.Add(-24*time.Hour), map[string]string{
		ledger.AnnRank:            "25",
		ledger.AnnCoverage:        "25",
		"triage.role_fit":         "strong_fit",
		"triage.role_fit.reading": "answered",
		"triage.role_fit.p":       "0.95",
	})

	all := []ledger.Record{recA, recB, recC}
	for i := 1; i <= 4; i++ {
		all = append(all, makeRankRec(fmt.Sprintf("gh:beta:hist-%d", i), "Beta Corp", "Prior Role", posting.Digested, fixedNow.Add(-48*time.Hour), nil))
	}

	// 1. Digest ground truth (uses marks + fitted Weights + s.c.ScoreOf).
	_, mk := readMarksForRank(stateDir, func(f string, a ...any) { t.Errorf("unexpected warn: "+f, a...) })
	_, _, shown := digest.RenderShown(all, mk, fixedNow, digest.Counts{}, digest.Options{
		Weights:      w,
		HalfLifeDays: jobinsight.DefaultScoreHalfLifeDays,
	})
	digestRes := map[posting.Key]jobinsight.Result{}
	var digestOrder []posting.Key
	for _, s := range shown {
		if s.Key == recA.Key || s.Key == recB.Key || s.Key == recC.Key {
			digestRes[s.Key] = s.Result
			digestOrder = append(digestOrder, s.Key)
		}
	}
	wantOrder := []posting.Key{recB.Key, recC.Key, recA.Key}
	if !slices.Equal(digestOrder, wantOrder) {
		t.Fatalf("digest order %v, want %v (B=%+v C=%+v A=%+v)", digestOrder, wantOrder, digestRes[recB.Key], digestRes[recC.Key], digestRes[recA.Key])
	}

	// Verify DefaultWeights without marks would NOT have put B first (so the
	// test genuinely proves fitted weights and company marks took effect).
	handRC := jobinsight.NewRankContext(all, nil, fixedNow)
	if handRC.ScoreOf(recB).Score >= handRC.ScoreOf(recA).Score {
		t.Fatalf("test setup: expected hand weights to prefer A (%.1f) over B (%.1f)", handRC.ScoreOf(recA).Score, handRC.ScoreOf(recB).Score)
	}
	if digestRes[recC.Key].Relevance <= digestRes[recA.Key].Relevance {
		t.Fatalf("test setup: expected Beta Corp marks to lift C (%.1f) above A (%.1f)", digestRes[recC.Key].Relevance, digestRes[recA.Key].Relevance)
	}

	// 2. notesRelevance must match digest's Relevance bit-for-bit.
	relFn := notesRelevance(cfg, stateDir, func() []ledger.Record { return all }, func(f string, a ...any) {
		t.Errorf("notesRelevance unexpected warn: "+f, a...)
	})
	for _, r := range []ledger.Record{recA, recB, recC} {
		gotRel, gotOK := relFn(r)
		want := digestRes[r.Key]
		if gotRel != want.Relevance || gotOK != (want.RelevanceKnown > 0) {
			t.Errorf("notesRelevance(%s) = (%.1f, %v), want digest (%.1f, %v)", r.Key, gotRel, gotOK, want.Relevance, want.RelevanceKnown > 0)
		}
	}

	// 3. wired.orderNotesDrain must produce the exact same order as digest.
	var drainWarn bytes.Buffer
	wApp := &wired{cfg: cfg, stateDir: stateDir, warn: &drainWarn}
	drainTodo := []ledger.Record{recA, recC, recB}
	wApp.orderNotesDrain(drainTodo, all)
	if drainWarn.Len() > 0 {
		t.Errorf("orderNotesDrain unexpected warn: %s", drainWarn.String())
	}
	drainOrder := []posting.Key{drainTodo[0].Key, drainTodo[1].Key, drainTodo[2].Key}
	if !slices.Equal(drainOrder, wantOrder) {
		t.Errorf("orderNotesDrain order %v, want %v (matching digest)", drainOrder, wantOrder)
	}

	// 4. orderAdvance with fitted weights and company marks must produce the
	// exact same order as digest.
	advTodo := []ledger.Record{recA, recC, recB}
	scores := orderAdvance(advTodo, all, nil, withWarmPriority(), withRankWeights(w), withRankMarks(mk))
	advOrder := []posting.Key{advTodo[0].Key, advTodo[1].Key, advTodo[2].Key}
	if !slices.Equal(advOrder, wantOrder) {
		t.Errorf("orderAdvance order %v, want %v (scores: %v)", advOrder, wantOrder, scores)
	}
	for _, r := range []ledger.Record{recA, recB, recC} {
		if scores[r.Key] != digestRes[r.Key].Score {
			t.Errorf("orderAdvance score(%s) = %.1f, want digest %.1f", r.Key, scores[r.Key], digestRes[r.Key].Score)
		}
	}

	// 5. warmRanked also reflects fitted weights and company marks.
	warmTodo, warmScores := warmRecords(all, mk, append(warmOrder(cfg), withRankMarks(mk))...)
	var warmKeys []posting.Key
	for _, r := range warmTodo {
		if r.Key == recA.Key || r.Key == recB.Key || r.Key == recC.Key {
			warmKeys = append(warmKeys, r.Key)
		}
	}
	if !slices.Equal(warmKeys, wantOrder) {
		t.Errorf("warmRecords order %v, want %v (scores: %v)", warmKeys, wantOrder, warmScores)
	}
}

// Unreadable marks must fail open with a warning while still applying fitted
// weights from rank_weights_file.
func TestRankScorerFailsOpenWhenMarksUnreadable(t *testing.T) {
	fixedNow := time.Date(2026, 6, 10, 12, 0, 0, 0, time.UTC)
	prevNow := now
	now = func() time.Time { return fixedNow }
	t.Cleanup(func() { now = prevNow })

	stateDir := t.TempDir()
	// Place a regular file at marks.Dir so marks.Read fails reliably under any UID.
	if err := os.WriteFile(marks.Dir(stateDir), []byte("not-a-dir"), 0o600); err != nil {
		t.Fatal(err)
	}
	shares := rankfit.Shares{Fit: 0.05, Coverage: 0.85, Semantic: 0.05, Keyword: 0.01, Title: 0.02, Employer: 0.02}
	cfg := config.Default()
	cfg.RankWeightsFile = writeFittedWeightsFile(t, stateDir, shares)

	recA := makeRankRec("gh:alpha:a", "Alpha Corp", "Software Engineer", posting.Scored, fixedNow, map[string]string{
		ledger.AnnRank: "25", ledger.AnnCoverage: "25",
		"triage.role_fit": "strong_fit", "triage.role_fit.reading": "answered", "triage.role_fit.p": "0.95",
	})
	recB := makeRankRec("gh:beta:b", "Beta Corp", "Software Engineer", posting.Scored, fixedNow, map[string]string{
		ledger.AnnRank: "90", ledger.AnnCoverage: "90",
		"triage.role_fit": "adjacent", "triage.role_fit.reading": "answered", "triage.role_fit.p": "0.90",
	})
	all := []ledger.Record{recA, recB}

	var warnings []string
	warnf := func(format string, args ...any) {
		warnings = append(warnings, fmt.Sprintf(format, args...))
	}

	// notesRelevance fails open with a warning and still uses fitted weights.
	relFn := notesRelevance(cfg, stateDir, func() []ledger.Record { return all }, warnf)
	relA, okA := relFn(recA)
	relB, okB := relFn(recB)
	if !okA || !okB {
		t.Fatalf("notesRelevance did not fail open: okA=%v okB=%v", okA, okB)
	}
	if !(relB > relA) {
		t.Errorf("notesRelevance did not apply fitted weights after marks error: B=%.1f <= A=%.1f", relB, relA)
	}
	if len(warnings) == 0 || !strings.Contains(warnings[0], "marks") {
		t.Errorf("expected marks warning from notesRelevance, got %v", warnings)
	}

	// orderNotesDrain fails open with a warning and still orders by fitted weights.
	var drainWarn bytes.Buffer
	wApp := &wired{cfg: cfg, stateDir: stateDir, warn: &drainWarn}
	todo := []ledger.Record{recA, recB}
	wApp.orderNotesDrain(todo, all)
	if todo[0].Key != recB.Key {
		t.Errorf("orderNotesDrain did not apply fitted weights after marks error: got %s first", todo[0].Key)
	}
	if !strings.Contains(drainWarn.String(), "marks") {
		t.Errorf("expected marks warning from orderNotesDrain, got %q", drainWarn.String())
	}
}
