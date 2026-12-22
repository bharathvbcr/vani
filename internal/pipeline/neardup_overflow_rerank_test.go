package pipeline

import (
	"fmt"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/bharathvbcr/Vani/internal/ledger"
	"github.com/bharathvbcr/Vani/internal/posting"
	"github.com/bharathvbcr/Vani/internal/textsim"
)

func buildOverflowTestRec(t *testing.T, k posting.Key, company, title, loc, desc string, at time.Time, st posting.Status) *dupRec {
	t.Helper()
	lr := ledger.Record{
		Key:       k,
		Status:    st,
		FirstSeen: at,
		Posting: posting.Posting{
			Key:         k,
			ATS:         k.ATS(),
			Company:     company,
			Title:       title,
			Location:    loc,
			Description: desc,
		},
	}
	tier, board := boardOfPosting(lr.Key, lr.Posting.SourceHost)
	pl := parsePlace(lr.Posting)
	return &dupRec{
		rec:      lr,
		company:  looseCompany(company),
		title:    textsim.TokenSet(looseTitleWords(title)),
		role:     roleTitle(title),
		normRole: normRoleTitle(title),
		loc:      pl.loose,
		pl:       pl,
		tier:     tier,
		board:    board,
		subj:     subjectOf(st, tier),
	}
}

// TestNearDupOverflowRerankTied55SameAndRelated verifies that when 55 employer
// postings tie on ("Software Engineer", "Seattle, WA"), posting #55
// (gh:megacorp:55) is promoted into the top 50 by cached description
// fingerprints in both titleMatchesBoundedWithScratch and relatedScan, and
// AnnotateNearDuplicates folds dice:5500 onto gh:megacorp:55.
func TestNearDupOverflowRerankTied55SameAndRelated(t *testing.T) {
	twinJD := words("megacorp55twin", 120)
	twinKey, err := posting.GreenhouseKey("megacorp", "55")
	if err != nil {
		t.Fatal(err)
	}
	diceKey, err := posting.DiceKey("dice", "5500")
	if err != nil {
		t.Fatal(err)
	}

	t.Run("same-company titleMatchesBoundedWithScratch and end-to-end fold", func(t *testing.T) {
		var recs []*dupRec
		for i := 1; i <= 54; i++ {
			k, err := posting.GreenhouseKey("megacorp", fmt.Sprint(i))
			if err != nil {
				t.Fatal(err)
			}
			recs = append(recs, buildOverflowTestRec(t, k, "MegaCorp", "Software Engineer", "Seattle, WA",
				words(fmt.Sprintf("team%drole", i), 120), t0.Add(time.Duration(i)*time.Second), posting.Digested))
		}
		recs = append(recs, buildOverflowTestRec(t, twinKey, "MegaCorp", "Software Engineer", "Seattle, WA",
			twinJD, t0.Add(55*time.Second), posting.Digested))
		subj := buildOverflowTestRec(t, diceKey, "MegaCorp", "Software Engineer", "Seattle, WA",
			twinJD, t1, posting.Live)
		recs = append(recs, subj)

		index, roleIndex, normRoleIndex := buildDupIndex(recs)
		var scratch titleMatchScratch
		got, capped, ok := titleMatchesBoundedWithScratch(subj, len(recs)-1, recs, index, roleIndex, normRoleIndex, nil, &scratch)
		if !ok || !capped || len(got) != NearDupMaxCandidates {
			t.Fatalf("titleMatchesBoundedWithScratch: len=%d capped=%v ok=%v, want len=%d capped=true ok=true",
				len(got), capped, ok, NearDupMaxCandidates)
		}
		if got[0].j != 54 || recs[got[0].j].rec.Key != twinKey {
			t.Fatalf("expected gh:megacorp:55 (j=54) ranked first, got j=%d (%s)", got[0].j, recs[got[0].j].rec.Key)
		}

		// End-to-end AnnotateNearDuplicates check.
		l := openLedger(t)
		for i := 1; i <= 54; i++ {
			k, err := posting.GreenhouseKey("megacorp", fmt.Sprint(i))
			if err != nil {
				t.Fatal(err)
			}
			ndPut(t, l, k, "MegaCorp", "Software Engineer", "Seattle, WA",
				words(fmt.Sprintf("team%drole", i), 120), t0.Add(time.Duration(i)*time.Second), posting.Digested)
		}
		ndPut(t, l, twinKey, "MegaCorp", "Software Engineer", "Seattle, WA", twinJD, t0.Add(55*time.Second), posting.Digested)
		ndPut(t, l, diceKey, "MegaCorp", "Software Engineer", "Seattle, WA", twinJD, t1, posting.Live)

		rep := annotate(t, l, t1.Add(time.Hour), NearDupOptions{})
		if rep.Duplicates != 1 || rep.CandidatesCapped < 1 {
			t.Fatalf("report %+v, want Duplicates=1 CandidatesCapped>=1", rep)
		}
		wantDuplicate(t, l, diceKey, twinKey)
		rerunWritesNothing(t, l, NearDupOptions{})
	})

	t.Run("related-company relatedScan and end-to-end fold", func(t *testing.T) {
		var recs []*dupRec
		for i := 1; i <= 54; i++ {
			k, err := posting.GreenhouseKey("megacorp", fmt.Sprint(i))
			if err != nil {
				t.Fatal(err)
			}
			recs = append(recs, buildOverflowTestRec(t, k, "MegaCorp", "Software Engineer", "Seattle, WA",
				words(fmt.Sprintf("relteam%drole", i), 120), t0.Add(time.Duration(i)*time.Second), posting.Digested))
		}
		recs = append(recs, buildOverflowTestRec(t, twinKey, "MegaCorp", "Software Engineer", "Seattle, WA",
			twinJD, t0.Add(55*time.Second), posting.Digested))
		subj := buildOverflowTestRec(t, diceKey, "MegaCorp Systems", "Software Engineer", "Seattle, WA",
			twinJD, t1, posting.Live)
		recs = append(recs, subj)

		got, capped, skipped, _, ok := relatedScan(subj, len(recs)-1, recs, buildRelIndex(recs), nil)
		if !ok || !capped || skipped || len(got) != NearDupMaxCandidates {
			t.Fatalf("relatedScan: len=%d capped=%v skipped=%v ok=%v, want len=%d capped=true skipped=false ok=true",
				len(got), capped, skipped, ok, NearDupMaxCandidates)
		}
		if got[0].j != 54 || recs[got[0].j].rec.Key != twinKey {
			t.Fatalf("expected gh:megacorp:55 (j=54) ranked first in relatedScan, got j=%d (%s)", got[0].j, recs[got[0].j].rec.Key)
		}

		// End-to-end AnnotateNearDuplicates check.
		l := openLedger(t)
		for i := 1; i <= 54; i++ {
			k, err := posting.GreenhouseKey("megacorp", fmt.Sprint(i))
			if err != nil {
				t.Fatal(err)
			}
			ndPut(t, l, k, "MegaCorp", "Software Engineer", "Seattle, WA",
				words(fmt.Sprintf("relteam%drole", i), 120), t0.Add(time.Duration(i)*time.Second), posting.Digested)
		}
		ndPut(t, l, twinKey, "MegaCorp", "Software Engineer", "Seattle, WA", twinJD, t0.Add(55*time.Second), posting.Digested)
		ndPut(t, l, diceKey, "MegaCorp Systems", "Software Engineer", "Seattle, WA", twinJD, t1, posting.Live)

		rep := annotate(t, l, t1.Add(time.Hour), NearDupOptions{})
		if rep.Duplicates != 1 || rep.RelatedCapped < 1 {
			t.Fatalf("report %+v, want Duplicates=1 RelatedCapped>=1", rep)
		}
		wantDuplicate(t, l, diceKey, twinKey)
		rerunWritesNothing(t, l, NearDupOptions{})
	})
}

// TestNearDupOverflowRerankDigestedEmployerFastPath verifies that 55 tied
// employer postings retain #55 in the top 50 for digested employer posting #56
// on the subjDigestedEmployer fast path and fold #56 onto #55.
func TestNearDupOverflowRerankDigestedEmployerFastPath(t *testing.T) {
	twinJD := words("emp55twin", 120)
	l := openLedger(t)
	for i := 1; i <= 54; i++ {
		k, err := posting.GreenhouseKey("megacorp", fmt.Sprint(i))
		if err != nil {
			t.Fatal(err)
		}
		ndPut(t, l, k, "MegaCorp", "Software Engineer", "Seattle, WA",
			words(fmt.Sprintf("empteam%d", i), 120), t0.Add(time.Duration(i)*time.Second), posting.Digested)
	}
	k55, err := posting.GreenhouseKey("megacorp", "55")
	if err != nil {
		t.Fatal(err)
	}
	k56, err := posting.GreenhouseKey("megacorp", "56")
	if err != nil {
		t.Fatal(err)
	}
	ndPut(t, l, k55, "MegaCorp", "Software Engineer", "Seattle, WA", twinJD, t0.Add(55*time.Second), posting.Digested)
	ndPut(t, l, k56, "MegaCorp", "Software Engineer", "Seattle, WA", twinJD, t0.Add(56*time.Second), posting.Digested)

	rep := annotate(t, l, t1.Add(time.Hour), NearDupOptions{})
	if rep.Duplicates != 1 || rep.DigestedEmployerDuplicates != 1 || rep.CandidatesCapped < 1 {
		t.Fatalf("report %+v, want Duplicates=1 DigestedEmployerDuplicates=1 CandidatesCapped>=1", rep)
	}
	wantDuplicate(t, l, k56, k55)
	rerunWritesNothing(t, l, NearDupOptions{})
}

// TestNearDupOverflowRerankCrossBoardCapped verifies that a cross-board
// duplicate past 50 tied same-company postings stays inside the 50-candidate
// cap and folds.
func TestNearDupOverflowRerankCrossBoardCapped(t *testing.T) {
	twinJD := words("crossboard55twin", 120)
	l := openLedger(t)
	for i := 1; i <= 54; i++ {
		k := boardKey(t, "hm", fmt.Sprint(i))
		ndPut(t, l, k, "MegaCorp", "Software Engineer", "Seattle, WA",
			words(fmt.Sprintf("cbteam%d", i), 120), t0.Add(time.Duration(i)*time.Second), posting.Digested)
	}
	k55 := boardKey(t, "hm", "55")
	kDice := boardKey(t, "dc", "5500")
	ndPut(t, l, k55, "MegaCorp", "Software Engineer", "Seattle, WA", twinJD, t0.Add(55*time.Second), posting.Digested)
	ndPut(t, l, kDice, "MegaCorp", "Software Engineer", "Seattle, WA", twinJD, t1, posting.Live)

	rep := annotate(t, l, t1.Add(time.Hour), NearDupOptions{})
	if rep.Duplicates != 1 || rep.CandidatesCapped < 1 {
		t.Fatalf("report %+v, want Duplicates=1 CandidatesCapped>=1", rep)
	}
	wantDuplicate(t, l, kDice, k55)
	rerunWritesNothing(t, l, NearDupOptions{})
}

// TestCandidateCollectorOverflowZeroFingerprintsWhenUncappedOrNoBoundaryTie
// verifies that uncapped lookups (len(items) <= 50) and capped lookups without
// a boundary (priority, score) tie perform zero calls to streamBottomKShingles.
func TestCandidateCollectorOverflowZeroFingerprintsWhenUncappedOrNoBoundaryTie(t *testing.T) {
	var calls atomic.Int64
	orig := bottomKShinglesStream
	bottomKShinglesStream = func(ats posting.ATS, desc string, maxBytes, k int, buf []uint64) []uint64 {
		calls.Add(1)
		return orig(ats, desc, maxBytes, k, buf)
	}
	t.Cleanup(func() { bottomKShinglesStream = orig })

	t.Run("uncapped lookup performs zero calls", func(t *testing.T) {
		calls.Store(0)
		var recs []*dupRec
		for i := range NearDupMaxCandidates {
			k, err := posting.GreenhouseKey("megacorp", fmt.Sprint(i))
			if err != nil {
				t.Fatal(err)
			}
			recs = append(recs, buildOverflowTestRec(t, k, "MegaCorp", "Software Engineer", "Seattle, WA",
				words(fmt.Sprintf("uncapped%d", i), 120), t0.Add(time.Duration(i)*time.Second), posting.Digested))
		}
		subj := buildOverflowTestRec(t, boardKey(t, "dc", "1"), "MegaCorp", "Software Engineer", "Seattle, WA",
			words("uncapped0", 120), t1, posting.Live)
		recs = append(recs, subj)

		index, roleIndex, normRoleIndex := buildDupIndex(recs)
		got, capped, ok := titleMatchesBoundedWithScratch(subj, len(recs)-1, recs, index, roleIndex, normRoleIndex, nil, nil)
		if !ok || capped || len(got) != NearDupMaxCandidates {
			t.Fatalf("got len=%d capped=%v ok=%v, want len=%d capped=false ok=true", len(got), capped, ok, NearDupMaxCandidates)
		}
		if n := calls.Load(); n != 0 {
			t.Fatalf("streamBottomKShingles called %d times on uncapped lookup, want 0", n)
		}
	})

	t.Run("capped lookup without boundary tie performs zero calls", func(t *testing.T) {
		calls.Store(0)
		var recs []*dupRec
		// 50 exact-location exact-role postings (priority 8) + 5 different-location postings (priority 6).
		// Boundary between index 49 (priority 8) and index 50 (priority 6) has no tie.
		for i := range NearDupMaxCandidates {
			k, err := posting.GreenhouseKey("megacorp", fmt.Sprint(i))
			if err != nil {
				t.Fatal(err)
			}
			recs = append(recs, buildOverflowTestRec(t, k, "MegaCorp", "Software Engineer", "Seattle, WA",
				words(fmt.Sprintf("highpri%d", i), 120), t0.Add(time.Duration(i)*time.Second), posting.Digested))
		}
		for i := range 5 {
			k, err := posting.GreenhouseKey("megacorp", fmt.Sprintf("low-%d", i))
			if err != nil {
				t.Fatal(err)
			}
			recs = append(recs, buildOverflowTestRec(t, k, "MegaCorp", "Software Engineer", "Austin, TX",
				words(fmt.Sprintf("lowpri%d", i), 120), t0.Add(time.Duration(NearDupMaxCandidates+i)*time.Second), posting.Digested))
		}
		subj := buildOverflowTestRec(t, boardKey(t, "dc", "2"), "MegaCorp", "Software Engineer", "Seattle, WA",
			words("lowpri0", 120), t1, posting.Live)
		recs = append(recs, subj)

		index, roleIndex, normRoleIndex := buildDupIndex(recs)
		got, capped, ok := titleMatchesBoundedWithScratch(subj, len(recs)-1, recs, index, roleIndex, normRoleIndex, nil, nil)
		if !ok || !capped || len(got) != NearDupMaxCandidates {
			t.Fatalf("got len=%d capped=%v ok=%v, want len=%d capped=true ok=true", len(got), capped, ok, NearDupMaxCandidates)
		}
		if n := calls.Load(); n != 0 {
			t.Fatalf("streamBottomKShingles called %d times without boundary tie, want 0", n)
		}
	})

	t.Run("only boundary tier is fingerprinted and cached once per dupRec", func(t *testing.T) {
		calls.Store(0)
		var recs []*dupRec
		// 10 higher-priority candidates (exact location, priority 8)
		for i := range 10 {
			k, err := posting.GreenhouseKey("megacorp", fmt.Sprintf("hi-%d", i))
			if err != nil {
				t.Fatal(err)
			}
			recs = append(recs, buildOverflowTestRec(t, k, "MegaCorp", "Software Engineer", "Seattle, WA",
				words(fmt.Sprintf("hi%d", i), 120), t0.Add(time.Duration(i)*time.Second), posting.Digested))
		}
		// 45 boundary-tier candidates (compatible/other location, priority 6)
		for i := range 45 {
			k, err := posting.GreenhouseKey("megacorp", fmt.Sprintf("mid-%d", i))
			if err != nil {
				t.Fatal(err)
			}
			recs = append(recs, buildOverflowTestRec(t, k, "MegaCorp", "Software Engineer", "Austin, TX",
				words(fmt.Sprintf("mid%d", i), 120), t0.Add(time.Duration(10+i)*time.Second), posting.Digested))
		}
		// 5 lower-priority candidates (loose title, priority 0)
		for i := range 5 {
			k, err := posting.GreenhouseKey("megacorp", fmt.Sprintf("lo-%d", i))
			if err != nil {
				t.Fatal(err)
			}
			recs = append(recs, buildOverflowTestRec(t, k, "MegaCorp", fmt.Sprintf("Software Engineer Platform %d", i), "Austin, TX",
				words(fmt.Sprintf("lo%d", i), 120), t0.Add(time.Duration(60+i)*time.Second), posting.Digested))
		}
		subj := buildOverflowTestRec(t, boardKey(t, "dc", "3"), "MegaCorp", "Software Engineer", "Seattle, WA",
			words("mid44", 120), t1, posting.Live)
		recs = append(recs, subj)

		col := newCandidateCollector(subj, recs, NearDupMaxCandidates, nil, false, true)
		for j := range len(recs) - 1 {
			score := 1.0
			if j >= 55 {
				score = 0.8
			}
			if !col.add(dupMatch{j: j, score: score}) {
				t.Fatalf("add(%d) aborted unexpectedly", j)
			}
		}
		got, capped, ok := col.finish()
		if !ok || !capped || len(got) != NearDupMaxCandidates {
			t.Fatalf("finish: len=%d capped=%v ok=%v", len(got), capped, ok)
		}
		// Expect 1 (subject) + 45 (boundary tier) = 46 calls; none for the 10 higher or 5 lower candidates.
		if n := calls.Load(); n != 46 {
			t.Fatalf("streamBottomKShingles calls = %d, want 46 (1 subject + 45 boundary)", n)
		}
		// Ensure mid44 (j=54) was promoted into slot 10 (right after the 10 higher-priority items).
		if got[10].j != 54 {
			t.Fatalf("got[10].j = %d, want 54 (promoted boundary twin)", got[10].j)
		}
		// Second collector over the same recs should reuse cached fingerprints (0 new calls).
		col2 := newCandidateCollector(subj, recs, NearDupMaxCandidates, nil, false, true)
		for j := range len(recs) - 1 {
			score := 1.0
			if j >= 55 {
				score = 0.8
			}
			col2.add(dupMatch{j: j, score: score})
		}
		got2, capped2, ok2 := col2.finish()
		if !ok2 || !capped2 || !slices.Equal(got2, got) {
			t.Fatalf("second finish mismatch: ok=%v capped=%v", ok2, capped2)
		}
		if n := calls.Load(); n != 46 {
			t.Fatalf("cached fingerprints were recomputed: calls = %d, want 46", n)
		}
	})
}

// TestCandidateCollectorOverflowStopAbortsCleanly verifies that an expired
// stop() callback during overflow reranking aborts candidateCollector.finish()
// and returns ok = false.
func TestCandidateCollectorOverflowStopAbortsCleanly(t *testing.T) {
	var recs []*dupRec
	for i := range NearDupMaxCandidates + 5 {
		k, err := posting.GreenhouseKey("megacorp", fmt.Sprint(i))
		if err != nil {
			t.Fatal(err)
		}
		recs = append(recs, buildOverflowTestRec(t, k, "MegaCorp", "Software Engineer", "Seattle, WA",
			words(fmt.Sprintf("stopcand%d", i), 120), t0.Add(time.Duration(i)*time.Second), posting.Digested))
	}
	subj := buildOverflowTestRec(t, boardKey(t, "dc", "stop"), "MegaCorp", "Software Engineer", "Seattle, WA",
		words("stopcand54", 120), t1, posting.Live)
	recs = append(recs, subj)

	// Allow all 55 add() calls + initial finish() check + pre-subject check to pass,
	// then expire stop() mid-way through boundary fingerprinting.
	var checks int
	stopMidRerank := func() bool {
		checks++
		return checks > (NearDupMaxCandidates+5)+3
	}
	col := newCandidateCollector(subj, recs, NearDupMaxCandidates, stopMidRerank, false, true)
	for j := range NearDupMaxCandidates + 5 {
		if !col.add(dupMatch{j: j, score: 1.0}) {
			t.Fatalf("add(%d) aborted before finish()", j)
		}
	}
	out, capped, ok := col.finish()
	if ok || capped || out != nil {
		t.Fatalf("finish() with expired stop = (len=%d, capped=%v, ok=%v), want (nil, false, false)", len(out), capped, ok)
	}
}
