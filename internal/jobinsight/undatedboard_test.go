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

	// Strictly below a 14-day-old dated posting of equal quality on day 0.
	dated14 := undatedBoardInputs(0)
	dated14.AgeKnown, dated14.AgeDays, dated14.SeenKnown = true, 14, false
	if s14 := ScoreWith(dated14, w); !(u0.Score < s14.Score && u0.Fresh < s14.Fresh) {
		t.Errorf("initial-crawl undated board (fresh %.4f, score %.1f) must rank strictly below 14d dated (fresh %.4f, score %.1f)",
			u0.Fresh, u0.Score, s14.Fresh, s14.Score)
	}

	// Strictly below an isolated undated posting on a dated board seen the same day.
	isolated := undatedBoardInputs(0)
	isolated.UndatedBoard = false
	if si := ScoreWith(isolated, w); !(u0.Fresh < si.Fresh && u0.Score < si.Score) {
		t.Errorf("undated board (fresh %.4f, score %.1f) must score below isolated dateless posting on dated board (fresh %.4f, score %.1f)",
			u0.Fresh, u0.Score, si.Fresh, si.Score)
	}

	// Fresh factor reports Known=false and empty Note (still a calibrated prior, not a known date or AgeNeutral).
	if f := factorOf(t, u0, "fresh"); f.Known || f.Note != "" {
		t.Errorf("undated board fresh factor = %+v, want Known=false Note=\"\"", f)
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

	// 1. Initial-crawl posting on undated board uses conservative backlog prior (below isolated on dated board).
	clUndatedInit := c.ClosingFor(recs[0])
	if clUndatedInit.AgeKnown || !clUndatedInit.SeenKnown || clUndatedInit.SeenDays != 10 || !clUndatedInit.UndatedBoard {
		t.Fatalf("undated initial-crawl closing = %+v", clUndatedInit)
	}
	clDatedIsolated := c.ClosingFor(isolatedOnDated)
	if clDatedIsolated.AgeKnown || !clDatedIsolated.SeenKnown || clDatedIsolated.SeenDays != 10 || clDatedIsolated.UndatedBoard {
		t.Fatalf("dated board isolated closing = %+v", clDatedIsolated)
	}
	if sU, sD := c.ScoreOf(recs[0]), c.ScoreOf(isolatedOnDated); !(sU.Fresh < sD.Fresh && sU.Score < sD.Score) {
		t.Errorf("undated board initial-crawl (%.4f / %.1f) must score below isolated dateless on dated board (%.4f / %.1f)",
			sU.Fresh, sU.Score, sD.Fresh, sD.Score)
	}

	// 2. Post-initial-crawl sighting on undated board gets AgeKnown=true and full freshness (1.0 today).
	clNew := c.ClosingFor(newOnUndated)
	if !clNew.AgeKnown || clNew.AgeDays != 0 || clNew.SeenKnown || !clNew.UndatedBoard {
		t.Fatalf("post-initial-crawl on undated board closing = %+v", clNew)
	}
	if sNew := c.ScoreOf(newOnUndated); sNew.Fresh != 1.0 {
		t.Errorf("post-initial-crawl sighting today on undated board: fresh %.4f, want 1.0", sNew.Fresh)
	}

	// 3. AgeNeutral takes precedence over UndatedBoard: flat NeutralFresh with NoteAgeNeutral.
	capRec := recs[len(recs)-1]
	clCap := c.ClosingFor(capRec)
	if !clCap.AgeNeutral || !clCap.UndatedBoard || clCap.AgeKnown || !clCap.SeenKnown {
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

func TestUndatedBoardWithoutSeenKnownKeepsFloor(t *testing.T) {
	w := DefaultWeights()
	in := undatedBoardInputs(0)
	in.SeenKnown = false
	if got := ScoreWith(in, w).Fresh; got != w.FreshFloor {
		t.Errorf("UndatedBoard without SeenKnown: fresh %.4f, want FreshFloor %.4f", got, w.FreshFloor)
	}
	for _, seen := range []int{-5, math.MaxInt32, math.MaxInt} {
		r := ScoreWith(undatedBoardInputs(seen), w)
		inRange(t, "hostile SeenDays on undated board", r)
		if r.Fresh < w.FreshFloor || r.Fresh > 1 {
			t.Errorf("SeenDays %d on undated board: fresh %.4f outside [%.2f, 1]", seen, r.Fresh, w.FreshFloor)
		}
	}
}

func TestUndatedBoardAgeDaysWeight(t *testing.T) {
	in := undatedBoardInputs(0)
	in.HalfLifeDays = 30
	w := DefaultWeights()

	// Unset UndatedBoardAgeDays and UnknownAgeDays: follows undatedBoardHalfLives * half.
	wantDefault := w.FreshFloor + (1-w.FreshFloor)*math.Exp2(-undatedBoardHalfLives)
	if got := ScoreWith(in, w).Fresh; math.Abs(got-wantDefault) > 1e-9 {
		t.Errorf("unset: fresh %.4f, want %.4f (%.2f half-lives of 30 days)", got, wantDefault, undatedBoardHalfLives)
	}

	// UnknownAgeDays overrides default for undated boards when UndatedBoardAgeDays is unset.
	w.UnknownAgeDays = 15
	wantUnknown := w.FreshFloor + (1-w.FreshFloor)*math.Exp2(-15.0/30.0)
	if got := ScoreWith(in, w).Fresh; math.Abs(got-wantUnknown) > 1e-9 {
		t.Errorf("UnknownAgeDays=15 fallback: fresh %.4f, want %.4f", got, wantUnknown)
	}

	// Explicit UndatedBoardAgeDays overrides UnknownAgeDays on undated boards,
	// without affecting isolated dateless postings on dated boards.
	w.UndatedBoardAgeDays = 60
	wantExplicit := w.FreshFloor + (1-w.FreshFloor)*math.Exp2(-60.0/30.0)
	if got := ScoreWith(in, w).Fresh; math.Abs(got-wantExplicit) > 1e-9 {
		t.Errorf("UndatedBoardAgeDays=60: fresh %.4f, want %.4f", got, wantExplicit)
	}
	isolated := in
	isolated.UndatedBoard = false
	if got := ScoreWith(isolated, w).Fresh; math.Abs(got-wantUnknown) > 1e-9 {
		t.Errorf("isolated dateless with UnknownAgeDays=15: fresh %.4f, want %.4f", got, wantUnknown)
	}

	// Boundary value MaxHalfLifeDays is accepted.
	w.UndatedBoardAgeDays = MaxHalfLifeDays
	wantMax := w.FreshFloor + (1-w.FreshFloor)*math.Exp2(-MaxHalfLifeDays/30.0)
	if got := ScoreWith(in, w).Fresh; math.Abs(got-wantMax) > 1e-9 {
		t.Errorf("UndatedBoardAgeDays=MaxHalfLifeDays: fresh %.4f, want %.4f", got, wantMax)
	}

	// Hostile/out-of-range UndatedBoardAgeDays falls back to valid UnknownAgeDays,
	// or to undatedBoardHalfLives * half when UnknownAgeDays is also unset.
	hostile := []float64{math.NaN(), math.Inf(1), math.Inf(-1), 0, -5, MaxHalfLifeDays + 1, 1e12}
	for _, bad := range hostile {
		wFall := DefaultWeights()
		wFall.UnknownAgeDays = 15
		wFall.UndatedBoardAgeDays = bad
		r := ScoreWith(in, wFall)
		inRange(t, "hostile UndatedBoardAgeDays with UnknownAgeDays", r)
		if math.Abs(r.Fresh-wantUnknown) > 1e-9 {
			t.Errorf("UndatedBoardAgeDays=%v (UnknownAgeDays=15): fresh %.4f, want %.4f", bad, r.Fresh, wantUnknown)
		}

		wDef := DefaultWeights()
		wDef.UndatedBoardAgeDays = bad
		rDef := ScoreWith(in, wDef)
		inRange(t, "hostile UndatedBoardAgeDays without UnknownAgeDays", rDef)
		if math.Abs(rDef.Fresh-wantDefault) > 1e-9 {
			t.Errorf("UndatedBoardAgeDays=%v (no UnknownAgeDays): fresh %.4f, want %.4f", bad, rDef.Fresh, wantDefault)
		}
	}
}
