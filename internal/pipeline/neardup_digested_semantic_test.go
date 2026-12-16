package pipeline

import (
	"context"
	"errors"
	"fmt"
	"math"
	"math/rand/v2"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/bharathvbcr/Vani/internal/ledger"
	"github.com/bharathvbcr/Vani/internal/posting"
	"github.com/bharathvbcr/Vani/internal/semantic"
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
		Similarity: func(context.Context, string, string, string, string) (float64, bool, error) {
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
		Similarity: func(context.Context, string, string, string, string) (float64, bool, error) {
			calls++
			return 0, false, errors.New("embedder unavailable")
		},
	})
	if rep.Partial || calls != NearDupSimilarityBreaker || !rep.SimilarityBreakerOpen || rep.SimilarityErrors != NearDupSimilarityBreaker || rep.DigestedSimilaritySkipped != 5-NearDupSimilarityBreaker {
		t.Fatalf("calls=%d report=%+v", calls, rep)
	}
}

// When the stage deadline expires during employer vector index construction,
// semanticCandidate aborts cleanly at the 64-record cadence, marks the stage
// Partial with PartialInSimilarity, and never serves an incomplete index. The
// deadline is spent from inside the build (the stage clock jumps past it at
// the tenth employer vector read), so no wall-clock race decides where it
// lands.
func TestNearDupDigestedSemanticBuildDeadlineAbort(t *testing.T) {
	l := openLedger(t)
	const nEmp = 200
	for i := range nEmp {
		ndPut(t, l, boardKey(t, "gh", fmt.Sprintf("emp-%03d", i)), fmt.Sprintf("EmpCo%d", i),
			fmt.Sprintf("Role %d", i), "Seattle, WA, USA", words(fmt.Sprintf("empword%d", i), 80),
			t0.Add(time.Duration(i)*time.Second), posting.Digested)
	}
	d1 := ndPut(t, l, boardKey(t, "dc", "dice-1"), "StaffingA", "Unmatched A", "Seattle, WA, USA", words("dicea", 80), t1, posting.Digested)
	d2 := ndPut(t, l, boardKey(t, "dc", "dice-2"), "StaffingB", "Unmatched B", "Seattle, WA, USA", words("diceb", 80), t1.Add(time.Minute), posting.Digested)

	clk := newStepClock()
	var empCalls int
	cached := func(title, _ string) ([]float32, bool) {
		if strings.HasPrefix(title, "Role ") {
			if empCalls++; empCalls == 10 {
				clk.jump(10 * time.Hour)
			}
		}
		return []float32{1, 0, 0}, true
	}
	rep := annotate(t, l, t1, NearDupOptions{
		Deadline:                 time.Hour,
		DigestedSimilarityBudget: 100 * time.Hour,
		CachedVector:             cached,
		clock:                    clk.now,
	})
	if !rep.Partial || !rep.PartialInSimilarity {
		t.Fatalf("want Partial=true PartialInSimilarity=true, got %+v", rep)
	}
	if rep.DigestedSemanticCandidates != 0 || rep.DigestedSimilaritySkipped != 0 {
		t.Fatalf("partial build must neither return a candidate nor count a skip: %+v", rep)
	}
	if empCalls != 63 {
		t.Fatalf("build read %d employer vectors, want 63 (stopped at the first cadence check, before record 63, after the deadline)", empCalls)
	}
	for _, k := range []posting.Key{d1, d2} {
		if r := rec(t, l, k); r.Annotations[AnnDupCandidateOf] != "" {
			t.Fatalf("posting %s got partial candidate annotation: %v", k, r.Annotations)
		}
	}
}

// stepClock is a stage clock (NearDupOptions.clock) that runs with the wall
// clock and jumps forward when a test says, so a deadline or budget runs out
// at a chosen point of the work rather than when the machine gets there.
type stepClock struct{ off atomic.Int64 }

func newStepClock() *stepClock { return &stepClock{} }

func (c *stepClock) now() time.Time        { return time.Now().Add(time.Duration(c.off.Load())) }
func (c *stepClock) jump(by time.Duration) { c.off.Add(int64(by)) }

// When DigestedSimilarityBudget is exhausted during employer vector index
// construction (while the stage deadline has not expired), semanticCandidate
// aborts cleanly without making the stage Partial, increments
// DigestedSimilaritySkipped, and leaves subsequent digested postings skipped
// without rebuilding or serving an incomplete index. The budget is spent from
// inside the build (the stage clock jumps past it at the tenth employer read).
func TestNearDupDigestedSemanticBuildBudgetExhaustion(t *testing.T) {
	l := openLedger(t)
	const nEmp = 200
	for i := range nEmp {
		ndPut(t, l, boardKey(t, "gh", fmt.Sprintf("emp-%03d", i)), fmt.Sprintf("EmpCo%d", i),
			fmt.Sprintf("Role %d", i), "Austin, TX, USA", words(fmt.Sprintf("empword%d", i), 80),
			t0.Add(time.Duration(i)*time.Second), posting.Digested)
	}
	d1 := ndPut(t, l, boardKey(t, "dc", "dice-1"), "StaffingA", "Unmatched A", "Austin, TX, USA", words("dicea", 80), t1, posting.Digested)
	d2 := ndPut(t, l, boardKey(t, "dc", "dice-2"), "StaffingB", "Unmatched B", "Austin, TX, USA", words("diceb", 80), t1.Add(time.Minute), posting.Digested)

	clk := newStepClock()
	var empCalls int
	cached := func(title, _ string) ([]float32, bool) {
		if strings.HasPrefix(title, "Role ") {
			if empCalls++; empCalls == 10 {
				clk.jump(2 * time.Hour)
			}
		}
		return []float32{1, 0, 0}, true
	}
	rep := annotate(t, l, t1, NearDupOptions{
		Deadline:                 100 * time.Hour,
		DigestedSimilarityBudget: time.Hour,
		CachedVector:             cached,
		clock:                    clk.now,
	})
	if rep.Partial || rep.PartialInSimilarity {
		t.Fatalf("budget exhaustion should not make stage partial: %+v", rep)
	}
	if rep.DigestedSemanticCandidates != 0 {
		t.Fatalf("aborted build must not return a candidate: %+v", rep)
	}
	if rep.DigestedSimilaritySkipped != 2 {
		t.Fatalf("DigestedSimilaritySkipped = %d, want 2 (build abort + second posting skip)", rep.DigestedSimilaritySkipped)
	}
	if empCalls != 63 {
		t.Fatalf("build read %d employer vectors, want 63 (stopped at the first cadence check, before record 63, after the budget)", empCalls)
	}
	for _, k := range []posting.Key{d1, d2} {
		if r := rec(t, l, k); r.Annotations[AnnDupCandidateOf] != "" {
			t.Fatalf("posting %s got candidate annotation after budget abort: %v", k, r.Annotations)
		}
	}
}

// A candidate walk too short to reach the 256-candidate budget check, but
// that runs past the digested budget, still visited every candidate: its best
// is the real best and is annotated. The spent budget then skips the next
// posting before its search starts. The stage clock jumps past the budget while
// the second posting's own vector is read, so its walk runs entirely over
// budget.
func TestNearDupDigestedSemanticWalkPastBudgetKeepsCompleteAnswer(t *testing.T) {
	l := openLedger(t)
	for i := range 5 {
		ndPut(t, l, boardKey(t, "gh", fmt.Sprintf("emp-%03d", i)), fmt.Sprintf("EmpCo%d", i),
			fmt.Sprintf("Role %d", i), "Austin, TX, USA", words(fmt.Sprintf("empword%d", i), 80),
			t0.Add(time.Duration(i)*time.Second), posting.Digested)
	}
	oldest := ndPut(t, l, boardKey(t, "dc", "dice-0"), "StaffingZ", "Unmatched Z", "Austin, TX, USA", words("dicez", 80), t1.Add(-time.Minute), posting.Digested)
	older := ndPut(t, l, boardKey(t, "dc", "dice-1"), "StaffingA", "Unmatched A", "Austin, TX, USA", words("dicea", 80), t1, posting.Digested)
	newer := ndPut(t, l, boardKey(t, "dc", "dice-2"), "StaffingB", "Unmatched B", "Austin, TX, USA", words("diceb", 80), t1.Add(time.Minute), posting.Digested)

	clk := newStepClock()
	var queries int
	cached := func(title, _ string) ([]float32, bool) {
		if strings.HasPrefix(title, "Unmatched ") {
			if queries++; queries == 2 {
				clk.jump(2 * time.Hour)
			}
		}
		return []float32{1, 0, 0}, true
	}
	rep := annotate(t, l, t1, NearDupOptions{
		Deadline:                 100 * time.Hour,
		DigestedSimilarityBudget: time.Hour,
		CachedVector:             cached,
		clock:                    clk.now,
	})
	if rep.Partial || queries != 2 {
		t.Fatalf("queries=%d report=%+v", queries, rep)
	}
	if rep.DigestedSemanticCandidates != 2 || rep.DigestedSimilaritySkipped != 1 {
		t.Fatalf("want two complete walks annotated and the third posting skipped, got %+v", rep)
	}
	want := string(boardKey(t, "gh", "emp-000"))
	for _, k := range []posting.Key{newer, older} {
		if r := rec(t, l, k); r.Annotations[AnnDupCandidateOf] != want {
			t.Fatalf("posting %s: candidate %q, want the best employer %q: %v", k, r.Annotations[AnnDupCandidateOf], want, r.Annotations)
		}
	}
	if r := rec(t, l, oldest); r.Annotations[AnnDupCandidateOf] != "" {
		t.Fatalf("posting searched after the budget ran out was annotated: %v", r.Annotations)
	}
}

// A search the digested budget stops is charged the time it took, once: the
// budget is not added on top of it. The stage clock jumps 2 h past a 1 h budget
// inside the build, at a cadence check or at the check after the last read.
func TestNearDupDigestedSemanticBudgetSkipChargesElapsedOnce(t *testing.T) {
	const nEmp = 100
	for _, jumpAt := range []int{10, nEmp} {
		t.Run(fmt.Sprint("jump at read ", jumpAt), func(t *testing.T) {
			l := openLedger(t)
			for i := range nEmp {
				ndPut(t, l, boardKey(t, "gh", fmt.Sprintf("emp-%03d", i)), fmt.Sprintf("EmpCo%d", i),
					fmt.Sprintf("Role %d", i), "Austin, TX, USA", words(fmt.Sprintf("empword%d", i), 80),
					t0.Add(time.Duration(i)*time.Second), posting.Digested)
			}
			ndPut(t, l, boardKey(t, "dc", "dice-1"), "StaffingA", "Unmatched A", "Austin, TX, USA", words("dicea", 80), t1, posting.Digested)
			clk := newStepClock()
			var empCalls int
			cached := func(title, _ string) ([]float32, bool) {
				if strings.HasPrefix(title, "Role ") {
					if empCalls++; empCalls == jumpAt {
						clk.jump(2 * time.Hour)
					}
				}
				return []float32{1, 0, 0}, true
			}
			rep := annotate(t, l, t1, NearDupOptions{
				Deadline:                 100 * time.Hour,
				DigestedSimilarityBudget: time.Hour,
				CachedVector:             cached,
				clock:                    clk.now,
			})
			if rep.DigestedSimilaritySkipped != 1 || rep.DigestedSemanticCandidates != 0 {
				t.Fatalf("want the one posting skipped, got %+v", rep)
			}
			if got := rep.DigestedSimilarityTook; got < 2*time.Hour || got >= 2*time.Hour+time.Minute {
				t.Fatalf("DigestedSimilarityTook = %v, want the 2h the search took (not the 1h budget added on top)", got)
			}
			if rep.SimilarityTook != rep.DigestedSimilarityTook {
				t.Fatalf("SimilarityTook %v != DigestedSimilarityTook %v with no open postings", rep.SimilarityTook, rep.DigestedSimilarityTook)
			}
		})
	}
}

// nearDupRank sorts by tier before anything else, so every employer record
// precedes every job-board record whatever their first-seen times and keys.
// semanticCandidate's employer-vector build stops at the first job-board record
// on that guarantee.
func TestNearDupRankPutsEmployersFirst(t *testing.T) {
	if tierEmployer >= tierJobBoard {
		t.Fatalf("tierEmployer %d must rank before tierJobBoard %d", tierEmployer, tierJobBoard)
	}
	rng := rand.New(rand.NewPCG(7, 391))
	for range 200 {
		var recs []*dupRec
		for i := range 2 + rng.IntN(40) {
			tier := tierEmployer
			if rng.IntN(2) == 0 {
				tier = tierJobBoard
			}
			recs = append(recs, &dupRec{tier: tier, rec: ledger.Record{
				Key:       posting.Key(fmt.Sprintf("k%03d-%d", rng.IntN(1000), i)),
				FirstSeen: t0.Add(time.Duration(rng.IntN(1000)-500) * time.Hour),
			}})
		}
		slices.SortFunc(recs, nearDupRank)
		seenBoard := false
		for j, r := range recs {
			if r.tier != tierEmployer {
				seenBoard = true
			} else if seenBoard {
				t.Fatalf("employer record at %d follows a job-board record", j)
			}
		}
	}
}

// An employer posting first seen after the digested job-board posting, under a
// key that sorts after it too, is still in the semantic search.
func TestNearDupDigestedSemanticFindsEmployerSeenLater(t *testing.T) {
	l := openLedger(t)
	board := ndPut(t, l, boardKey(t, "dc", "dice-1"), "StaffingA", "Unmatched A", "Austin, TX, USA", words("dicea", 80), t0, posting.Digested)
	emp := ndPut(t, l, boardKey(t, "gh", "zz-late"), "EmpCo", "Role Z", "Austin, TX, USA", words("empword", 80), t1.Add(time.Hour), posting.Digested)
	cached := func(_, _ string) ([]float32, bool) { return []float32{1, 0, 0}, true }
	rep := annotate(t, l, t1.Add(2*time.Hour), NearDupOptions{CachedVector: cached, DigestedSimilarityBudget: time.Minute})
	if r := rec(t, l, board); r.Annotations[AnnDupCandidateOf] != string(emp) || rep.DigestedSemanticCandidates != 1 {
		t.Fatalf("candidate %q, want %q; report %+v", r.Annotations[AnnDupCandidateOf], emp, rep)
	}
}

// A semantic search that does not finish (the digested budget, or the stage
// deadline, stops it) leaves the posting's earlier semantic reading as it was;
// a finished search with no match clears it. Candidates counts the kept
// reading (the annotation after the run), DigestedSemanticCandidates only a
// new match.
func TestNearDupDigestedSemanticUnfinishedSearchKeepsEarlierReading(t *testing.T) {
	for _, tc := range []struct {
		name        string
		jump        time.Duration // at the board posting's own vector read
		vec         []float32     // the board posting's vector
		wantKept    bool
		wantPartial bool
	}{
		{"budget cut", 2 * time.Hour, []float32{1, 0, 0}, true, false},
		{"deadline cut", 200 * time.Hour, []float32{1, 0, 0}, true, true},
		{"finished, no match", 0, []float32{0, 1, 0}, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			l := openLedger(t)
			emp := ndPut(t, l, boardKey(t, "gh", "emp-1"), "EmpCo", "Role 1", "Austin, TX, USA", words("empword", 80), t0, posting.Digested)
			b := ndPut(t, l, boardKey(t, "dc", "dice-1"), "StaffingA", "Unmatched A", "Austin, TX, USA", words("dicea", 80), t1, posting.Digested)
			earlier := map[string]string{AnnDupCandidateOf: string(emp), AnnDupCosine: "0.950", AnnDupVeto: "seniority"}
			if err := l.Append(ctx, ledger.Event{V: ledger.SchemaVersion, At: t1, Key: b, Status: posting.Digested, Annotations: earlier, Reason: "test"}); err != nil {
				t.Fatal(err)
			}
			clk := newStepClock()
			cached := func(title, _ string) ([]float32, bool) {
				if strings.HasPrefix(title, "Unmatched ") {
					clk.jump(tc.jump)
					return tc.vec, true
				}
				return []float32{1, 0, 0}, true
			}
			rep, err := AnnotateNearDuplicates(ctx, l, t1.Add(time.Hour), NearDupOptions{
				Deadline:                 100 * time.Hour,
				DigestedSimilarityBudget: time.Hour,
				CachedVector:             cached,
				clock:                    clk.now,
			})
			if err != nil {
				t.Fatal(err)
			}
			wantCands := 0
			if tc.wantKept {
				wantCands = 1
			}
			if rep.Partial != tc.wantPartial || rep.DigestedSemanticCandidates != 0 || rep.Candidates != wantCands || rep.DigestedSimilarityRead != 0 {
				t.Fatalf("report %+v, want Candidates %d", rep, wantCands)
			}
			got := rec(t, l, b).Annotations
			for k, v := range earlier {
				if kept := got[k] == v; kept != tc.wantKept {
					t.Fatalf("%s = %q, earlier %q, want kept=%v (annotations %v)", k, got[k], v, tc.wantKept, got)
				}
			}
			if !tc.wantKept && (got[AnnDupCandidateOf] != "" || got[AnnDupCosine] != "" || got[AnnDupVeto] != "") {
				t.Fatalf("finished search with no match left %v", got)
			}
		})
	}
}

// A new semantic match replaces the earlier reading whole: the earlier
// candidate's veto does not stay on the new match.
func TestNearDupDigestedSemanticNewMatchReplacesEarlierVeto(t *testing.T) {
	l := openLedger(t)
	old := ndPut(t, l, boardKey(t, "gh", "emp-0"), "OldCo", "Role 0", "Denver, CO, USA", words("oldword", 80), t0, posting.Digested)
	emp := ndPut(t, l, boardKey(t, "gh", "emp-1"), "EmpCo", "Role 1", "Austin, TX, USA", words("empword", 80), t0.Add(time.Second), posting.Digested)
	b := ndPut(t, l, boardKey(t, "dc", "dice-1"), "StaffingA", "Unmatched A", "Austin, TX, USA", words("dicea", 80), t1, posting.Digested)
	earlier := map[string]string{AnnDupCandidateOf: string(old), AnnDupCosine: "0.950", AnnDupVeto: "stale-veto"}
	if err := l.Append(ctx, ledger.Event{V: ledger.SchemaVersion, At: t1, Key: b, Status: posting.Digested, Annotations: earlier, Reason: "test"}); err != nil {
		t.Fatal(err)
	}
	cached := func(title, _ string) ([]float32, bool) {
		if title == "Role 0" {
			return []float32{0, 1, 0}, true
		}
		return []float32{1, 0, 0}, true
	}
	rep := annotate(t, l, t1.Add(time.Hour), NearDupOptions{CachedVector: cached, DigestedSimilarityBudget: time.Minute})
	got := rec(t, l, b).Annotations
	if rep.Candidates != 1 || rep.DigestedSemanticCandidates != 1 {
		t.Fatalf("a replaced reading counts once: report %+v", rep)
	}
	if got[AnnDupCandidateOf] != string(emp) || got[AnnDupCosine] != "1.000" || got[AnnDupVeto] != semantic.JobLexicalVeto("Unmatched A", "Role 1") || got[AnnDupScore] != "" {
		t.Fatalf("annotations %v, report %+v", got, rep)
	}
}

func makeUnitVec(r *rand.Rand, dim int) []float32 {
	v := make([]float32, dim)
	var sum float64
	for i := range v {
		x := r.NormFloat64()
		v[i] = float32(x)
		sum += float64(v[i]) * float64(v[i])
	}
	inv := float32(1 / math.Sqrt(sum))
	for i := range v {
		v[i] *= inv
	}
	return v
}

func blendUnitVec(base, noise []float32, alpha float64) []float32 {
	out := make([]float32, len(base))
	beta := math.Sqrt(max(0, 1-alpha*alpha))
	var sum float64
	for i := range base {
		out[i] = float32(alpha*float64(base[i]) + beta*float64(noise[i]))
		sum += float64(out[i]) * float64(out[i])
	}
	inv := float32(1 / math.Sqrt(sum))
	for i := range out {
		out[i] *= inv
	}
	return out
}

// Indexed country/state/unnamed/other/loose bucketing plus Cauchy-Schwarz
// suffix-norm pruning on 768-dim vectors must match a brute-force scan across
// all employers bit-for-bit on candidate selection and formatted cosine.
func TestNearDupDigestedSemanticBucketEquivalence(t *testing.T) {
	l := openLedger(t)
	rng := rand.New(rand.NewPCG(42, 99))
	const dim = 768

	empLocs := []string{
		"Seattle, WA, USA",
		"Austin, TX, USA",
		"New York, NY, USA",
		"United States",
		"Remote - US",
		"Seattle, WA; Austin, TX",
		"Seattle, WA; Toronto, Canada",
		"London, United Kingdom",
		"Toronto, Canada",
		"London, United Kingdom; Berlin, Germany",
		"Remote",
		"",
		"Remote - Europe",
		"Atlantis",
		"Remote - Americas",
		"Austin, TX; Atlantis",
	}
	type item struct {
		key   posting.Key
		title string
		loc   string
		vec   []float32
		place *placeParse
	}
	var emps []item
	vecs := map[string][]float32{}
	for idx, loc := range empLocs {
		for copyNum := range 2 {
			id := idx*2 + copyNum
			title := fmt.Sprintf("EmpTitle %d", id)
			v := makeUnitVec(rng, dim)
			vecs[title] = v
			k := ndPut(t, l, boardKey(t, "gh", fmt.Sprintf("emp-%03d", id)),
				fmt.Sprintf("EmpCo%d", id), title, loc, words(fmt.Sprintf("empbody%d", id), 80),
				t0.Add(time.Duration(id)*time.Second), posting.Digested)
			emps = append(emps, item{
				key:   k,
				title: title,
				loc:   loc,
				vec:   v,
				place: parsePlace(posting.Posting{Location: loc}),
			})
		}
	}

	diceLocs := []string{
		"Seattle, WA, USA",
		"Austin, TX, USA",
		"San Francisco, CA, USA",
		"United States",
		"Seattle, WA; Austin, TX",
		"Toronto, Canada",
		"London, United Kingdom",
		"Remote",
		"",
		"Remote - Europe",
		"Atlantis",
		"Austin, TX; Atlantis",
		"UnknownCity",
	}
	var dices []item
	for i, loc := range diceLocs {
		title := fmt.Sprintf("DiceTitle %d", i)
		// Blend with a target employer vector so many pairs cross 0.88 while
		// others stay near or below the threshold.
		target := emps[(i*3)%len(emps)].vec
		noise := makeUnitVec(rng, dim)
		alpha := 0.94
		if i%3 == 1 {
			alpha = 0.89
		} else if i%3 == 2 {
			alpha = 0.70
		}
		v := blendUnitVec(target, noise, alpha)
		vecs[title] = v
		k := ndPut(t, l, boardKey(t, "dc", fmt.Sprintf("dice-%03d", i)),
			fmt.Sprintf("StaffCo%d", i), title, loc, words(fmt.Sprintf("dicebody%d", i), 80),
			t1.Add(time.Duration(i)*time.Second), posting.Digested)
		dices = append(dices, item{
			key:   k,
			title: title,
			loc:   loc,
			vec:   v,
			place: parsePlace(posting.Posting{Location: loc}),
		})
	}

	rep := annotate(t, l, t1, NearDupOptions{
		CachedVector: func(title, _ string) ([]float32, bool) {
			v, ok := vecs[title]
			return v, ok
		},
	})
	if rep.Partial {
		t.Fatalf("unexpected partial run: %+v", rep)
	}

	// Verify every Dice posting against brute-force scan over all employers.
	for _, d := range dices {
		wantKey := ""
		wantCos := ""
		bestIdx := -1
		bestCos := 0.0
		for j, e := range emps {
			if placeFitOf(d.place, e.place) == placeConflict {
				continue
			}
			cos := dot32(d.vec, e.vec)
			if math.IsNaN(cos) || cos < NearDupSemanticCandidateCos {
				continue
			}
			if bestIdx < 0 || cos > bestCos || (cos == bestCos && j < bestIdx) {
				bestIdx, bestCos = j, cos
			}
		}
		if bestIdx >= 0 {
			wantKey = string(emps[bestIdx].key)
			wantCos = strconv.FormatFloat(bestCos, 'f', 3, 64)
		}
		got := rec(t, l, d.key)
		if got.Annotations[AnnDupCandidateOf] != wantKey || got.Annotations[AnnDupCosine] != wantCos {
			t.Errorf("dice %s (loc=%q): got (%q, %q), brute-force want (%q, %q)",
				d.key, d.loc, got.Annotations[AnnDupCandidateOf], got.Annotations[AnnDupCosine], wantKey, wantCos)
		}
	}
}

// Exact tie-breaks must still pick the lowest-ranked employer (earliest FirstSeen)
// even when a higher-ranked employer appears in an earlier bucket (e.g. unnamed
// or byLoose) and when employers span multiple state buckets.
func TestNearDupDigestedSemanticTieBreakAcrossBuckets(t *testing.T) {
	l := openLedger(t)
	rng := rand.New(rand.NewPCG(7, 11))
	sharedVec := makeUnitVec(rng, 768)

	// Earlier employer (lower rank j) is in multi-state bucket (TX + WA).
	empEarly := ndPut(t, l, boardKey(t, "gh", "emp-early"), "EarlyCo", "Systems Engineer", "Austin, TX; Seattle, WA", words("earlyemp", 80), t0, posting.Digested)
	// Later employer (higher rank j) is in unnamed bucket (visited before byState).
	ndPut(t, l, boardKey(t, "gh", "emp-late-unnamed"), "LateCo1", "Systems Engineer B", "Remote", words("lateemp1", 80), t0.Add(time.Minute), posting.Digested)
	// Another later employer matches byLoose exactly (visited before byState).
	ndPut(t, l, boardKey(t, "gh", "emp-late-loose"), "LateCo2", "Systems Engineer C", "Seattle, WA; Austin, TX", words("lateemp2", 80), t0.Add(2*time.Minute), posting.Digested)

	dice := ndPut(t, l, boardKey(t, "dc", "dice-tie"), "StaffCo", "Platform Dev", "Seattle, WA; Austin, TX", words("dicetie", 80), t1, posting.Digested)

	rep := annotate(t, l, t1, NearDupOptions{
		CachedVector: func(_, _ string) ([]float32, bool) {
			return sharedVec, true
		},
	})
	if rep.Partial || rep.DigestedSemanticCandidates != 1 {
		t.Fatalf("report %+v", rep)
	}
	got := rec(t, l, dice)
	if got.Annotations[AnnDupCandidateOf] != string(empEarly) {
		t.Fatalf("tie-break picked %q, want earliest employer %q", got.Annotations[AnnDupCandidateOf], empEarly)
	}
}
