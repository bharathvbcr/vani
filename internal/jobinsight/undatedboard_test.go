package jobinsight

import (
	"fmt"
	"math"
	"testing"
	"time"

	"github.com/bharathvbcr/Vani/internal/ledger"
	"github.com/bharathvbcr/Vani/internal/posting"
)

func undatedBoardInputs(seenDays int) Inputs {
	return Inputs{
		RoleFit: sl("strong_fit", 0.85), Semantic: 1, HasSemantic: true, Target: true, TitleHits: 1, BodyHits: 4,
		TitleSignals: true, TitleRank: 1, AgeDays: -1, SeenKnown: true, SeenDays: seenDays, UndatedBoard: true,
	}
}

func TestNewRankContextDetectsUndatedBoards(t *testing.T) {
	now := inT0
	day := 24 * time.Hour

	var recs []ledger.Record
	// Board 1: 5 undated records -> detected as undated (meets min 5, 0% dated).
	for i := range 5 {
		recs = append(recs, rec(fmt.Sprintf("gh:undated5:%d", i), "UndatedFive", 10*day, nil))
	}
	// Board 2: 4 undated records -> below min threshold, NOT detected.
	for i := range 4 {
		recs = append(recs, rec(fmt.Sprintf("gh:tiny4:%d", i), "TinyFour", 10*day, nil))
	}
	// Board 3: 10 records, 1 dated (exact 10% boundary) -> NOT strictly below 10%.
	for i := range 10 {
		r := rec(fmt.Sprintf("gh:border10:%d", i), "BorderTen", 10*day, nil)
		if i == 0 {
			r.Posting.PostedAt = now.Add(-12 * day)
		}
		recs = append(recs, r)
	}
	// Board 4: 11 records, 1 dated (9.09% < 10%) -> detected as undated.
	for i := range 11 {
		r := rec(fmt.Sprintf("gh:mostly11:%d", i), "MostlyUndated", 10*day, nil)
		if i == 0 {
			r.Posting.PostedAt = now.Add(-12 * day)
		}
		recs = append(recs, r)
	}
	// Board 5: 6 records with implausible posted dates (1970 placeholder, far future) -> detected as undated.
	for i := range 6 {
		r := rec(fmt.Sprintf("wd:tenant:bogus:%d", i), "BogusDates", 10*day, nil)
		if i%2 == 0 {
			r.Posting.PostedAt = time.Unix(0, 0)
		} else {
			r.Posting.PostedAt = now.Add(5 * day) // beyond clockSkew
		}
		recs = append(recs, r)
	}
	// Board 6: 6 dated records -> NOT detected as undated.
	for i := range 6 {
		r := rec(fmt.Sprintf("gh:dated:%d", i), "DatedCo", 10*day, nil)
		r.Posting.PostedAt = now.Add(-15 * day)
		recs = append(recs, r)
	}
	// Empty-key records must not create an empty-board entry.
	for range 6 {
		recs = append(recs, ledger.Record{Key: posting.Key(""), FirstSeen: now.Add(-5 * day)})
	}

	c := NewRankContext(recs, nil, now)

	want := map[string]bool{
		"gh:undated5":     true,
		"gh:tiny4":        false,
		"gh:border10":     false,
		"gh:mostly11":     true,
		"wd:tenant:bogus": true,
		"gh:dated":        false,
		"":                false,
	}
	for board, wantUndated := range want {
		if got := c.UndatedBoard[board]; got != wantUndated {
			t.Errorf("UndatedBoard[%q] = %v, want %v", board, got, wantUndated)
		}
	}
}

func TestUndatedBoardInitialCrawlFreshnessAndMonotonicDecay(t *testing.T) {
	w := DefaultWeights()

	// Initial-crawl posting on a detected undated board beats a mediocre 14-day-old dated posting.
	u0 := ScoreWith(undatedBoardInputs(0), w)
	mediocre := baseIn()
	mediocre.RoleFit, mediocre.Coverage, mediocre.Semantic = sl("adjacent", 0.7), 35, 0.35
	mediocre.AgeDays = 14
	m := ScoreWith(mediocre, w)
	if !(u0.Score > m.Score) {
		t.Errorf("initial-crawl undated board role %.1f did not beat mediocre 14d dated role %.1f", u0.Score, m.Score)
	}

	// Strictly below a same-day dated posting of equal quality.
	today := undatedBoardInputs(0)
	today.AgeKnown, today.AgeDays, today.SeenKnown = true, 0, false
	if st := ScoreWith(today, w); !(u0.Score < st.Score && u0.Fresh < st.Fresh) {
		t.Errorf("initial-crawl undated board (fresh %.4f, score %.1f) must rank strictly below same-day dated (fresh %.4f, score %.1f)",
			u0.Fresh, u0.Score, st.Fresh, st.Score)
	}

	// Strictly above an isolated undated posting on a dated board seen the same day.
	isolated := undatedBoardInputs(0)
	isolated.UndatedBoard = false
	if si := ScoreWith(isolated, w); !(u0.Fresh > si.Fresh && u0.Score > si.Score) {
		t.Errorf("undated board (fresh %.4f, score %.1f) must score above isolated dateless posting on dated board (fresh %.4f, score %.1f)",
			u0.Fresh, u0.Score, si.Fresh, si.Score)
	}

	// Fresh factor reports Known=false and NoteUndatedBoardPrior (global fallback when no empirical board prior is set).
	if f := factorOf(t, u0, "fresh"); f.Known || f.Note != NoteUndatedBoardPrior {
		t.Errorf("undated board fresh factor = %+v, want Known=false Note=%q", f, NoteUndatedBoardPrior)
	}

	// Monotonic decay as SeenDays increases, never falling below FreshFloor.
	prev := math.Inf(1)
	for _, seen := range []int{0, 1, 5, 10, 20, 60, 400} {
		f := ScoreWith(undatedBoardInputs(seen), w).Fresh
		if !(f < prev) {
			t.Errorf("seen %d days ago: fresh %.4f did not decay below %.4f", seen, f, prev)
		}
		if f < w.FreshFloor {
			t.Errorf("seen %d days ago: fresh %.4f below FreshFloor %.2f", seen, f, w.FreshFloor)
		}
		prev = f
	}
}

func TestUndatedBoardEndToEndWithRankContext(t *testing.T) {
	now := inT0
	day := 24 * time.Hour
	strongAnn := map[string]string{
		"triage.role_fit":         "strong_fit",
		"triage.role_fit.reading": "answered",
		"triage.role_fit.p":       "0.85",
	}

	var recs []ledger.Record
	// Detected undated board: 5 initial-crawl postings (10d ago) + 1 newly crawled posting (today).
	for i := range 5 {
		recs = append(recs, rec(fmt.Sprintf("gh:undated:%d", i), "UndatedCo", 10*day, strongAnn))
	}
	newOnUndated := rec("gh:undated:new", "UndatedCo", 0, strongAnn)
	recs = append(recs, newOnUndated)

	// Dated board: 5 dated postings + 1 isolated dateless initial-crawl posting (10d ago).
	for i := range 5 {
		r := rec(fmt.Sprintf("gh:dated:%d", i), "DatedCo", 10*day, strongAnn)
		r.Posting.PostedAt = now.Add(-12 * day)
		recs = append(recs, r)
	}
	isolatedOnDated := rec("gh:dated:missing", "DatedCo", 10*day, strongAnn)
	recs = append(recs, isolatedOnDated)

	// Age-neutral company on an undated board: AgeNeutral must take precedence.
	for i := range 5 {
		recs = append(recs, rec(fmt.Sprintf("gg:capco:%d", i), "CapCo", 20*day, strongAnn))
	}

	c := NewRankContext(recs, nil, now)
	c.AgeNeutral = AgeNeutralSet([]string{"CapCo"})

	// 1. Initial-crawl posting on undated board uses empirical UndatedBoard prior (gentler than isolated on dated board).
	clUndatedInit := c.ClosingFor(recs[0])
	if clUndatedInit.Fresh != FreshUndatedBoard || clUndatedInit.Days != 10 || !(clUndatedInit.BoardAgePriorDays > 0) {
		t.Fatalf("undated initial-crawl closing = %+v", clUndatedInit)
	}
	clDatedIsolated := c.ClosingFor(isolatedOnDated)
	if clDatedIsolated.Fresh != FreshInitialCrawlSeen || clDatedIsolated.Days != 10 || clDatedIsolated.BoardAgePriorDays != 0 {
		t.Fatalf("dated board isolated closing = %+v", clDatedIsolated)
	}
	sU, sD := c.ScoreOf(recs[0]), c.ScoreOf(isolatedOnDated)
	if !(sU.Fresh > sD.Fresh && sU.Score > sD.Score) {
		t.Errorf("undated board initial-crawl (%.4f / %.1f) must beat isolated dateless on dated board (%.4f / %.1f)",
			sU.Fresh, sU.Score, sD.Fresh, sD.Score)
	}
	if f := factorOf(t, sU, "fresh"); f.Known || f.Note != NoteUndatedBoardEmpirical {
		t.Errorf("undated board empirical fresh factor = %+v, want Known=false Note=%q", f, NoteUndatedBoardEmpirical)
	}

	// 2. Post-initial-crawl sighting on undated board gets FreshPostFirstCrawl and full freshness (1.0 today).
	clNew := c.ClosingFor(newOnUndated)
	if clNew.Fresh != FreshPostFirstCrawl || clNew.Days != 0 {
		t.Fatalf("post-initial-crawl on undated board closing = %+v", clNew)
	}
	if sNew := c.ScoreOf(newOnUndated); sNew.Fresh != 1.0 {
		t.Errorf("post-initial-crawl sighting today on undated board: fresh %.4f, want 1.0", sNew.Fresh)
	}

	// 3. AgeNeutral takes precedence over UndatedBoard: flat NeutralFresh with NoteAgeNeutral.
	capRec := recs[len(recs)-1]
	clCap := c.ClosingFor(capRec)
	if clCap.Fresh != FreshAgeNeutral || clCap.Days != 20 {
		t.Fatalf("cap-closed on undated board closing = %+v", clCap)
	}
	resCap := c.ScoreOf(capRec)
	if math.Abs(resCap.Fresh-DefaultWeights().NeutralFresh) > 1e-9 {
		t.Errorf("AgeNeutral on undated board fresh = %.4f, want NeutralFresh %.4f", resCap.Fresh, DefaultWeights().NeutralFresh)
	}
	if f := factorOf(t, resCap, "fresh"); f.Note != NoteAgeNeutral {
		t.Errorf("AgeNeutral on undated board fresh factor = %+v, want Note=%q", f, NoteAgeNeutral)
	}
}

func TestUndatedBoardWithoutSeenKnownUsesUnseenPrior(t *testing.T) {
	w := DefaultWeights()
	in := undatedBoardInputs(0)
	in.SeenKnown = false
	r := ScoreWith(in, w)
	if !(r.Fresh > w.FreshFloor) {
		t.Errorf("UndatedBoard without SeenKnown: fresh %.4f must exceed FreshFloor %.4f", r.Fresh, w.FreshFloor)
	}
	if seen0 := ScoreWith(undatedBoardInputs(0), w); !(r.Fresh < seen0.Fresh) {
		t.Errorf("unseen undated board fresh %.4f must stay below seen-today undated board fresh %.4f", r.Fresh, seen0.Fresh)
	}
	if f := factorOf(t, r, "fresh"); f.Known || f.Note != NoteUndatedBoardUnseen {
		t.Errorf("unseen undated board fresh factor = %+v, want Known=false Note=%q", f, NoteUndatedBoardUnseen)
	}
	for _, seen := range []int{-5, math.MaxInt32, math.MaxInt} {
		r := ScoreWith(undatedBoardInputs(seen), w)
		inRange(t, "hostile SeenDays on undated board", r)
		if r.Fresh < w.FreshFloor || r.Fresh > 1 {
			t.Errorf("SeenDays %d on undated board: fresh %.4f outside [%.2f, 1]", seen, r.Fresh, w.FreshFloor)
		}
	}
}

func TestNewRankContextEmpiricalBoardAgePriors(t *testing.T) {
	now := inT0
	day := 24 * time.Hour

	// 1. Ledger with no dated postings: BoardAgePriorDays is nil and falls back cleanly.
	var undatedOnly []ledger.Record
	for i := range 6 {
		undatedOnly = append(undatedOnly, rec(fmt.Sprintf("gh:nodates:%d", i), "NoDatesCo", 5*day, nil))
	}
	cEmpty := NewRankContext(undatedOnly, nil, now)
	if !cEmpty.UndatedBoard["gh:nodates"] {
		t.Fatalf("expected gh:nodates to be detected as undated")
	}
	if len(cEmpty.BoardAgePriorDays) != 0 {
		t.Fatalf("zero-dated ledger BoardAgePriorDays = %v, want empty", cEmpty.BoardAgePriorDays)
	}
	if f := factorOf(t, cEmpty.ScoreOf(undatedOnly[0]), "fresh"); f.Known || f.Note != NoteUndatedBoardPrior {
		t.Errorf("zero-dated ledger fresh factor = %+v, want Known=false Note=%q", f, NoteUndatedBoardPrior)
	}

	// 2. Mature stale ledger vs fresh ledger: empirical prior tracks market age,
	// stays floored at minUndatedBoardPriorDays, and is deterministic under shuffling.
	buildLedger := func(datedAgeDays int, nDated int) []ledger.Record {
		var out []ledger.Record
		for i := range 6 {
			out = append(out, rec(fmt.Sprintf("gh:undated:%d", i), "UndatedCo", 0, nil))
		}
		for i := range 4 { // below undatedBoardMinRecords -> no prior
			out = append(out, rec(fmt.Sprintf("gh:tiny:%d", i), "TinyCo", 0, nil))
		}
		for i := range nDated {
			r := rec(fmt.Sprintf("gh:dated:%d", i), "DatedCo", 0, nil)
			r.Posting.PostedAt = now.Add(-time.Duration(datedAgeDays) * day)
			out = append(out, r)
		}
		return out
	}

	cFresh := NewRankContext(buildLedger(2, 30), nil, now)
	cStale := NewRankContext(buildLedger(60, 30), nil, now)
	pFresh := cFresh.BoardAgePriorDays["gh:undated"]
	pStale := cStale.BoardAgePriorDays["gh:undated"]
	if pFresh < minUndatedBoardPriorDays-1e-9 {
		t.Errorf("fresh-ledger prior %.4f fell below minUndatedBoardPriorDays %.4f", pFresh, minUndatedBoardPriorDays)
	}
	if !(pStale > pFresh+20) {
		t.Errorf("stale-ledger prior %.4f not meaningfully above fresh-ledger prior %.4f", pStale, pFresh)
	}
	if _, ok := cStale.BoardAgePriorDays["gh:tiny"]; ok {
		t.Errorf("board below undatedBoardMinRecords must not receive BoardAgePriorDays")
	}

	// Determinism: reversed record slice produces bit-identical prior.
	staleRecs := buildLedger(60, 30)
	revRecs := make([]ledger.Record, len(staleRecs))
	for i := range staleRecs {
		revRecs[i] = staleRecs[len(staleRecs)-1-i]
	}
	cRev := NewRankContext(revRecs, nil, now)
	if cRev.BoardAgePriorDays["gh:undated"] != pStale {
		t.Errorf("order-dependent BoardAgePriorDays: %.12f vs %.12f", cRev.BoardAgePriorDays["gh:undated"], pStale)
	}
}

func TestDatedEightDayBeatsInitialCrawlUndatedBoard(t *testing.T) {
	now := inT0
	day := 24 * time.Hour
	strongAnn := map[string]string{
		"triage.role_fit":         "strong_fit",
		"triage.role_fit.reading": "answered",
		"triage.role_fit.p":       "0.85",
	}

	check := func(name string, datedAges []int) {
		t.Helper()
		var recs []ledger.Record
		for i := range 6 {
			recs = append(recs, rec(fmt.Sprintf("gh:undated:%d", i), "UndatedCo", 0, strongAnn))
		}
		dated8 := rec("gh:dated:target", "DatedCo", 0, strongAnn)
		dated8.Posting.PostedAt = now.Add(-8 * day)
		recs = append(recs, dated8)
		for i, age := range datedAges {
			r := rec(fmt.Sprintf("gh:dated:%d", i), "DatedCo", 0, strongAnn)
			r.Posting.PostedAt = now.Add(-time.Duration(age) * day)
			recs = append(recs, r)
		}
		c := NewRankContext(recs, nil, now)
		sDated := c.ScoreOf(dated8)
		sUndated := c.ScoreOf(recs[0])
		if !(sDated.Score > sUndated.Score && sDated.Fresh > sUndated.Fresh) {
			t.Errorf("%s: dated 8d (fresh %.4f, score %.1f) did not outrank initial-crawl undated board (fresh %.4f, score %.1f, prior %.2fd)",
				name, sDated.Fresh, sDated.Score, sUndated.Fresh, sUndated.Score, c.BoardAgePriorDays["gh:undated"])
		}
	}

	check("sparse ledger (single 8d dated)", nil)
	check("mature fresh ledger (20 x 2d dated)", []int{2, 2, 2, 2, 2, 2, 2, 2, 2, 2, 2, 2, 2, 2, 2, 2, 2, 2, 2, 2})
	check("mature typical ledger (15-45d dated)", []int{15, 20, 25, 30, 35, 40, 45, 18, 22, 28})
}
