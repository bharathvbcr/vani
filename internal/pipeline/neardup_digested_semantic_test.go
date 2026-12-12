package pipeline

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/bharathvbcr/Vani/internal/posting"
)

// Untriaged open postings always take priority over digested job-board postings
// when the cosine budget is tight, and digested skips never inflate open
// SimilaritySkipped.
func TestNearDupOpenPostingsTakePriorityOverDigestedUnderTightBudget(t *testing.T) {
	l := openLedger(t)
	// Two open candidate pairs.
	ndPut(t, l, boardKey(t, "gh", "o1a"), "OpenCoA", "Platform Engineer", "Remote", words("duty", 100), t0, posting.Digested)
	open1 := ndPut(t, l, boardKey(t, "gh", "o1b"), "OpenCoA", "Platform Engineer", "Remote", shares(80, 100), t1, posting.Live)
	ndPut(t, l, boardKey(t, "gh", "o2a"), "OpenCoB", "Platform Engineer", "Remote", words("duty", 100), t0, posting.Digested)
	open2 := ndPut(t, l, boardKey(t, "gh", "o2b"), "OpenCoB", "Platform Engineer", "Remote", shares(80, 100), t1.Add(time.Minute), posting.Live)

	// One digested Dice candidate pair.
	ndPut(t, l, boardKey(t, "gh", "d1a"), "DigCo", "Platform Engineer", "Remote", words("duty", 100), t0, posting.Digested)
	dig := ndPut(t, l, boardKey(t, "dc", "d1b"), "DigCo", "Platform Engineer", "Remote", shares(80, 100), t1, posting.Digested)

	const deadline = 200 * time.Millisecond
	budget := time.Duration(float64(deadline) * NearDupSimilarityShare) // 100ms
	calls := 0
	rep := annotate(t, l, t1, NearDupOptions{
		Deadline: deadline,
		Similarity: func(context.Context, string, string) (float64, bool, error) {
			calls++
			// Each open reading takes 55ms -> 2 open readings = 110ms > 100ms budget.
			time.Sleep(budget/2 + 5*time.Millisecond)
			return 0.93, true, nil
		},
	})
	if rep.Partial {
		t.Fatalf("stage went partial: %+v", rep)
	}
	if calls != 2 {
		t.Fatalf("calls = %d, want 2 (both open postings, 0 digested)", calls)
	}
	if rep.SimilaritySkipped != 0 {
		t.Fatalf("open SimilaritySkipped = %d, want 0", rep.SimilaritySkipped)
	}
	if rep.DigestedSimilaritySkipped != 1 {
		t.Fatalf("DigestedSimilaritySkipped = %d, want 1", rep.DigestedSimilaritySkipped)
	}
	if rec(t, l, open1).Annotations[AnnDupCosine] != "0.930" || rec(t, l, open2).Annotations[AnnDupCosine] != "0.930" {
		t.Fatalf("open postings did not receive cosines: open1=%v open2=%v", rec(t, l, open1).Annotations, rec(t, l, open2).Annotations)
	}
	if r := rec(t, l, dig); r.Status != posting.Digested || r.Annotations[AnnDupCosine] != "" {
		t.Fatalf("digested posting should be skipped under tight budget: status=%s ann=%v", r.Status, r.Annotations)
	}
}

// Same-country cached semantic candidate lookup annotates a paraphrased /
// agency-reposted digested Dice posting that matched no lexical candidate,
// without ever changing its Status from Digested to Duplicate.
func TestNearDupDigestedSemanticCandidateSameCountryAndNeverDemotes(t *testing.T) {
	l := openLedger(t)
	empUS := ndPut(t, l, boardKey(t, "gh", "emp-us"), "Stripe", "Software Engineer, Payments", "Seattle, WA, USA", words("payments", 100), t0, posting.Digested)
	// Agency repost on Dice: completely different company name and paraphrased
	// title/description so titleMatches and relatedMatches find nothing.
	diceUS := ndPut(t, l, boardKey(t, "dc", "dice-us"), "Apex Staffing", "Payments Software Developer", "United States", words("paraphrased", 100), t1, posting.Digested)

	vecs := map[string][]float32{
		"Software Engineer, Payments": {1, 0, 0},
		"Payments Software Developer": {0.95, 0.31225, 0}, // dot = 0.95 >= 0.88
	}
	cached := func(title, _ string) ([]float32, bool) {
		v, ok := vecs[title]
		return v, ok
	}

	rep := annotate(t, l, t1, NearDupOptions{CachedVector: cached})
	if rep.Partial || rep.Duplicates != 0 || rep.DigestedSemanticCandidates != 1 || rep.DigestedSimilarityRead != 1 {
		t.Fatalf("report %+v", rep)
	}
	r := rec(t, l, diceUS)
	if r.Status != posting.Digested {
		t.Fatalf("status changed to %s, want Digested (Rule 7)", r.Status)
	}
	if r.Annotations[AnnDupCandidateOf] != string(empUS) || r.Annotations[AnnDupCosine] != "0.950" {
		t.Fatalf("annotations = %v, want candidate_of=%s cosine=0.950", r.Annotations, empUS)
	}
	if r.Annotations[AnnDupVeto] != "" {
		t.Fatalf("unexpected veto %q", r.Annotations[AnnDupVeto])
	}
}

// Cross-country employer postings are excluded by boardPlaceFit before scoring,
// even when their cached vectors are identical (cosine = 1.0).
func TestNearDupDigestedSemanticCandidateExcludesCrossCountry(t *testing.T) {
	l := openLedger(t)
	ndPut(t, l, boardKey(t, "gh", "emp-uk"), "Acme", "Software Engineer", "London, United Kingdom", words("ukrole", 100), t0, posting.Digested)
	diceUS := ndPut(t, l, boardKey(t, "dc", "dice-us"), "StaffingCo", "Software Developer", "Austin, TX, USA", words("usrole", 100), t1, posting.Digested)

	cached := func(_, _ string) ([]float32, bool) {
		return []float32{1, 0}, true // identical vectors -> cos 1.0 if not country-filtered
	}
	rep := annotate(t, l, t1, NearDupOptions{CachedVector: cached})
	if rep.DigestedSemanticCandidates != 0 || rep.Candidates != 0 {
		t.Fatalf("cross-country candidate should be excluded: report %+v", rep)
	}
	r := rec(t, l, diceUS)
	if r.Status != posting.Digested || r.Annotations[AnnDupCandidateOf] != "" || r.Annotations[AnnDupCosine] != "" {
		t.Fatalf("unexpected annotations on cross-country posting: status=%s ann=%v", r.Status, r.Annotations)
	}
}

// High-cosine digested board candidates with seniority, season, or track
// mismatches are flagged with dup.veto while keeping Status == Digested.
func TestNearDupDigestedSemanticCandidateRecordsContrastVeto(t *testing.T) {
	l := openLedger(t)
	emp := ndPut(t, l, boardKey(t, "gh", "emp-staff"), "Acme", "Staff Backend Engineer (Summer 2027)", "Remote", words("staffrole", 100), t0, posting.Digested)
	dice := ndPut(t, l, boardKey(t, "dc", "dice-sr"), "Recruiters Inc", "Senior Frontend Engineer (Winter 2027)", "Remote", words("srrole", 100), t1, posting.Digested)

	cached := func(_, _ string) ([]float32, bool) {
		return []float32{1, 0}, true
	}
	rep := annotate(t, l, t1, NearDupOptions{CachedVector: cached})
	if rep.DigestedSemanticCandidates != 1 || rep.DigestedVetoed != 1 {
		t.Fatalf("report %+v", rep)
	}
	r := rec(t, l, dice)
	if r.Status != posting.Digested {
		t.Fatalf("status = %s, want Digested", r.Status)
	}
	if r.Annotations[AnnDupCandidateOf] != string(emp) || r.Annotations[AnnDupCosine] != "1.000" {
		t.Fatalf("annotations = %v", r.Annotations)
	}
	if r.Annotations[AnnDupVeto] != "seniority,season,track" {
		t.Fatalf("dup.veto = %q, want seniority,season,track", r.Annotations[AnnDupVeto])
	}
}

// Circuit breaker halts digested similarity cleanly after NearDupSimilarityBreaker
// consecutive errors without failing or making the stage partial.
func TestNearDupDigestedSimilarityBreaker(t *testing.T) {
	l := openLedger(t)
	for i := range 5 {
		co := "Co" + string(rune('A'+i))
		ndPut(t, l, boardKey(t, "gh", co+"1"), co, "Engineer", "Remote", words("duty", 100), t0, posting.Digested)
		ndPut(t, l, boardKey(t, "dc", co+"2"), co, "Engineer", "Remote", shares(80, 100), t1.Add(time.Duration(i)*time.Minute), posting.Digested)
	}
	calls := 0
	rep := annotate(t, l, t1, NearDupOptions{
		Similarity: func(context.Context, string, string) (float64, bool, error) {
			calls++
			return 0, false, errors.New("embedder unavailable")
		},
	})
	if rep.Partial || calls != NearDupSimilarityBreaker || !rep.SimilarityBreakerOpen || rep.SimilarityErrors != NearDupSimilarityBreaker || rep.DigestedSimilaritySkipped != 5-NearDupSimilarityBreaker {
		t.Fatalf("calls=%d report=%+v", calls, rep)
	}
}
