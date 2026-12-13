package jobinsight

import (
	"fmt"
	"math"
	"testing"
	"time"

	"github.com/bharathvbcr/Vani/internal/ledger"
)

func undatedBoardInputs(seenDays int) Inputs {
	return Inputs{
		RoleFit: sl("strong_fit", 0.85), Semantic: 1, HasSemantic: true, Target: true, TitleHits: 1, BodyHits: 4,
		TitleSignals: true, TitleRank: 1, AgeDays: -1, SeenKnown: true, SeenDays: seenDays,
	}
}

func TestUndatedBoardInitialCrawlFreshnessAndMonotonicDecay(t *testing.T) {
	w := DefaultWeights()

	// Initial-crawl undated posting receives conservative 0.25 + 0.75 * 2^-1.5 (~0.515) freshness on day 0
	// and beats a mediocre 14-day-old dated posting.
	u0 := ScoreWith(undatedBoardInputs(0), w)
	wantDay0 := 0.25 + 0.75*math.Exp2(-1.5)
	if math.Abs(u0.Fresh-wantDay0) > 1e-9 {
		t.Errorf("initial-crawl day-0 fresh %.6f, want %.6f", u0.Fresh, wantDay0)
	}
	mediocre := baseIn()
	mediocre.RoleFit, mediocre.Coverage, mediocre.Semantic = sl("adjacent", 0.7), 35, 0.35
	mediocre.AgeDays = 14
	m := ScoreWith(mediocre, w)
	if !(u0.Score > m.Score) {
		t.Errorf("initial-crawl undated role %.1f did not beat mediocre 14d dated role %.1f", u0.Score, m.Score)
	}

	// Strictly below a same-day dated posting of equal quality, and above a stale 60-day-old posting.
	today := undatedBoardInputs(0)
	today.AgeKnown, today.AgeDays, today.SeenKnown = true, 0, false
	if st := ScoreWith(today, w); !(u0.Score < st.Score && u0.Fresh < st.Fresh) {
		t.Errorf("initial-crawl undated (fresh %.4f, score %.1f) must rank strictly below same-day dated (fresh %.4f, score %.1f)",
			u0.Fresh, u0.Score, st.Fresh, st.Score)
	}
	stale := undatedBoardInputs(0)
	stale.AgeKnown, stale.AgeDays, stale.SeenKnown = true, 60, false
	if ss := ScoreWith(stale, w); !(u0.Score > ss.Score && u0.Fresh > ss.Fresh) {
		t.Errorf("initial-crawl undated (fresh %.4f, score %.1f) must rank strictly above 60d stale dated (fresh %.4f, score %.1f)",
			u0.Fresh, u0.Score, ss.Fresh, ss.Score)
	}

	// Fresh factor reports Known=false and empty Note (still a conservative prior, not a known date or AgeNeutral).
	if f := factorOf(t, u0, "fresh"); f.Known || f.Note != "" {
		t.Errorf("undated initial-crawl fresh factor = %+v, want Known=false Note=\"\"", f)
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
	// Undated board: 5 initial-crawl postings (10d ago) + 1 newly crawled posting (today).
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

	// Age-neutral company on an undated board: AgeNeutral keeps flat NeutralFresh with NoteAgeNeutral.
	for i := range 5 {
		recs = append(recs, rec(fmt.Sprintf("gg:capco:%d", i), "CapCo", 20*day, strongAnn))
	}

	c := NewRankContext(recs, nil, now)
	c.AgeNeutral = AgeNeutralSet([]string{"CapCo"})

	// 1. Initial-crawl posting on undated board and isolated dateless posting on dated board
	// share the same unified conservative unknown-age prior and both respect Weights.UnknownAgeDays.
	clUndatedInit := c.ClosingFor(recs[0])
	if clUndatedInit.AgeKnown || !clUndatedInit.SeenKnown || clUndatedInit.SeenDays != 10 {
		t.Fatalf("undated initial-crawl closing = %+v", clUndatedInit)
	}
	clDatedIsolated := c.ClosingFor(isolatedOnDated)
	if clDatedIsolated.AgeKnown || !clDatedIsolated.SeenKnown || clDatedIsolated.SeenDays != 10 {
		t.Fatalf("dated board isolated closing = %+v", clDatedIsolated)
	}
	if sU, sD := c.ScoreOf(recs[0]), c.ScoreOf(isolatedOnDated); sU.Fresh != sD.Fresh || sU.Score != sD.Score {
		t.Errorf("undated board initial-crawl (%.6f / %.1f) and isolated dateless on dated board (%.6f / %.1f) must score identically",
			sU.Fresh, sU.Score, sD.Fresh, sD.Score)
	}

	// Setting Weights.UnknownAgeDays overrides the assumed age for every non-AgeNeutral initial-crawl undated posting.
	wCustom := DefaultWeights()
	wCustom.UnknownAgeDays = 30
	cCustom := c
	cCustom.Weights = &wCustom
	wantCustomFresh := wCustom.FreshFloor + (1-wCustom.FreshFloor)*math.Exp2(-(10.0+30.0)/wCustom.HalfLifeDays)
	if got := cCustom.ScoreOf(recs[0]).Fresh; math.Abs(got-wantCustomFresh) > 1e-9 {
		t.Errorf("UnknownAgeDays override on undated board: fresh %.6f, want %.6f", got, wantCustomFresh)
	}
	if got := cCustom.ScoreOf(isolatedOnDated).Fresh; math.Abs(got-wantCustomFresh) > 1e-9 {
		t.Errorf("UnknownAgeDays override on dated board isolated: fresh %.6f, want %.6f", got, wantCustomFresh)
	}

	// 2. Post-initial-crawl sighting on undated board gets AgeKnown=true and full freshness (1.0 today).
	clNew := c.ClosingFor(newOnUndated)
	if !clNew.AgeKnown || clNew.AgeDays != 0 || clNew.SeenKnown {
		t.Fatalf("post-initial-crawl on undated board closing = %+v", clNew)
	}
	if sNew := c.ScoreOf(newOnUndated); sNew.Fresh != 1.0 {
		t.Errorf("post-initial-crawl sighting today on undated board: fresh %.4f, want 1.0", sNew.Fresh)
	}

	// 3. AgeNeutral keeps flat NeutralFresh with NoteAgeNeutral (unaffected by UnknownAgeDays).
	capRec := recs[len(recs)-1]
	clCap := c.ClosingFor(capRec)
	if !clCap.AgeNeutral || clCap.AgeKnown || !clCap.SeenKnown {
		t.Fatalf("cap-closed on undated board closing = %+v", clCap)
	}
	resCap := cCustom.ScoreOf(capRec)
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
		t.Errorf("without SeenKnown: fresh %.4f, want FreshFloor %.4f", got, w.FreshFloor)
	}
	for _, seen := range []int{-5, math.MaxInt32, math.MaxInt} {
		r := ScoreWith(undatedBoardInputs(seen), w)
		inRange(t, "hostile SeenDays on undated posting", r)
		if r.Fresh < w.FreshFloor || r.Fresh > 1 {
			t.Errorf("SeenDays %d on undated posting: fresh %.4f outside [%.2f, 1]", seen, r.Fresh, w.FreshFloor)
		}
	}
}
