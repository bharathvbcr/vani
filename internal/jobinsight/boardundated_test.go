package jobinsight

import (
	"fmt"
	"math"
	"testing"
	"time"

	"github.com/bharathvbcr/Vani/internal/ledger"
)

func TestNewRankContextBoardDatesAndMinCount(t *testing.T) {
	day := 24 * time.Hour
	baseAnn := map[string]string{
		"triage.role_fit":         "strong_fit",
		"triage.role_fit.reading": "answered",
		"triage.role_fit.p":       "0.85",
	}

	var recs []ledger.Record
	// Always-undated board with 5 postings (>= MinBoardUndatedPostings):
	// 4 completely undated + 1 with bogus 1970 placeholder (must not count as dated).
	for i := range 5 {
		r := rec(fmt.Sprintf("gg:undated:%d", i), "UndatedCo", 5*day, baseAnn)
		if i == 4 {
			r.Posting.PostedAt = time.Unix(0, 0)
		}
		recs = append(recs, r)
	}

	// Cold-start board with only 4 undated postings (< MinBoardUndatedPostings).
	for i := range 4 {
		recs = append(recs, rec(fmt.Sprintf("gh:cold:%d", i), "ColdCo", 5*day, baseAnn))
	}

	// Dated board with 10 postings: 9 dated + 1 isolated undated first-crawl posting.
	for i := range 10 {
		r := rec(fmt.Sprintf("gh:dated:%d", i), "DatedCo", 5*day, baseAnn)
		if i > 0 {
			r.Posting.PostedAt = inT0.Add(-5 * day)
		}
		recs = append(recs, r)
	}

	// Board with 10 postings: 9 undated + 1 dated (10% dated <= MaxBoardUndatedDatedShare).
	for i := range 10 {
		r := rec(fmt.Sprintf("wd:mostly:%d", i), "MostlyUndatedCo", 5*day, baseAnn)
		if i == 9 {
			r.Posting.PostedAt = inT0.Add(-5 * day)
		}
		recs = append(recs, r)
	}

	// Board with 10 postings: 8 undated + 2 dated (20% dated > MaxBoardUndatedDatedShare).
	for i := range 10 {
		r := rec(fmt.Sprintf("wd:mixed:%d", i), "MixedCo", 5*day, baseAnn)
		if i >= 8 {
			r.Posting.PostedAt = inT0.Add(-5 * day)
		}
		recs = append(recs, r)
	}

	c := NewRankContext(recs, nil, inT0)

	if bd := c.BoardDates["gg:undated"]; bd.Total != 5 || bd.Dated != 0 || !bd.Undated() {
		t.Errorf("gg:undated BoardDates = %+v, want Total=5 Dated=0 Undated=true", bd)
	}
	if bd := c.BoardDates["gh:cold"]; bd.Total != 4 || bd.Dated != 0 || bd.Undated() {
		t.Errorf("gh:cold BoardDates = %+v, want Total=4 Dated=0 Undated=false", bd)
	}
	if bd := c.BoardDates["gh:dated"]; bd.Total != 10 || bd.Dated != 9 || bd.Undated() {
		t.Errorf("gh:dated BoardDates = %+v, want Total=10 Dated=9 Undated=false", bd)
	}
	if bd := c.BoardDates["wd:mostly"]; bd.Total != 10 || bd.Dated != 1 || !bd.Undated() {
		t.Errorf("wd:mostly BoardDates = %+v, want Total=10 Dated=1 Undated=true", bd)
	}
	if bd := c.BoardDates["wd:mixed"]; bd.Total != 10 || bd.Dated != 2 || bd.Undated() {
		t.Errorf("wd:mixed BoardDates = %+v, want Total=10 Dated=2 Undated=false", bd)
	}

	// ClosingFor propagates BoardUndated accurately.
	clUndated := c.ClosingFor(recs[0])
	if !clUndated.BoardUndated || clUndated.AgeKnown || !clUndated.SeenKnown || clUndated.SeenDays != 5 {
		t.Errorf("always-undated closing = %+v, want BoardUndated=true AgeKnown=false SeenKnown=true SeenDays=5", clUndated)
	}
	clCold := c.ClosingFor(recs[5])
	if clCold.BoardUndated || clCold.AgeKnown || !clCold.SeenKnown || clCold.SeenDays != 5 {
		t.Errorf("cold-start closing = %+v, want BoardUndated=false AgeKnown=false SeenKnown=true SeenDays=5", clCold)
	}
	clIsolated := c.ClosingFor(recs[9]) // gh:dated:0 (isolated undated on dated board)
	if clIsolated.BoardUndated || clIsolated.AgeKnown || !clIsolated.SeenKnown || clIsolated.SeenDays != 5 {
		t.Errorf("isolated undated closing = %+v, want BoardUndated=false AgeKnown=false SeenKnown=true SeenDays=5", clIsolated)
	}

	// Always-undated board posting scores strictly above isolated undated and cold-start at same SeenDays.
	resUndated := c.ScoreOf(recs[0])
	resCold := c.ScoreOf(recs[5])
	resIsolated := c.ScoreOf(recs[9])
	if !(resUndated.Fresh > resIsolated.Fresh) {
		t.Errorf("always-undated fresh %.4f not > isolated undated fresh %.4f", resUndated.Fresh, resIsolated.Fresh)
	}
	if resCold.Fresh != resIsolated.Fresh {
		t.Errorf("cold-start fresh %.4f != isolated undated fresh %.4f (must fall back to global prior)", resCold.Fresh, resIsolated.Fresh)
	}
}

func TestBoardUndatedFreshCurveProperties(t *testing.T) {
	w := DefaultWeights()

	// Monotonic decay in SeenDays, strictly above isolated undated, strictly below
	// known-age at same days, and bounded in [FreshFloor, 1).
	prev := math.Inf(1)
	for _, seen := range []int{0, 1, 5, 10, 20, 60, 400} {
		bu := googleShaped(seen)
		bu.BoardUndated = true

		iso := googleShaped(seen)
		iso.BoardUndated = false

		known := googleShaped(seen)
		known.AgeKnown, known.AgeDays, known.SeenKnown = true, seen, false

		rBU := ScoreWith(bu, w)
		rIso := ScoreWith(iso, w)
		rKnown := ScoreWith(known, w)

		if !(rBU.Fresh < prev) {
			t.Errorf("seen %d: BoardUndated fresh %.4f did not decay below %.4f", seen, rBU.Fresh, prev)
		}
		if rBU.Fresh < w.FreshFloor || rBU.Fresh >= 1 {
			t.Errorf("seen %d: BoardUndated fresh %.4f outside [%.2f, 1)", seen, rBU.Fresh, w.FreshFloor)
		}
		if !(rBU.Fresh > rIso.Fresh) && seen < 400 {
			t.Errorf("seen %d: BoardUndated fresh %.4f not > isolated undated %.4f", seen, rBU.Fresh, rIso.Fresh)
		}
		if !(rBU.Fresh < rKnown.Fresh) && seen < 400 {
			t.Errorf("seen %d: BoardUndated fresh %.4f not < known age %.4f", seen, rBU.Fresh, rKnown.Fresh)
		}
		if f := factorOf(t, rBU, "fresh"); f.Known || f.Note != "" {
			t.Errorf("seen %d: BoardUndated fresh factor %+v, want Known=false Note=\"\"", seen, f)
		}

		// Two-stage BlendOf + Close matches ScoreWith bit for bit.
		b := BlendOf(bu, w)
		if d := diffResult(b.Close(ClosingOf(bu), w), rBU); d != "" {
			t.Errorf("seen %d: Blend.Close != ScoreWith: %s", seen, d)
		}
		prev = rBU.Fresh
	}

	// Explicit AgeNeutral still takes precedence over BoardUndated.
	both := googleShaped(40)
	both.BoardUndated = true
	both.AgeNeutral = true
	resBoth := ScoreWith(both, w)
	if math.Abs(resBoth.Fresh-w.NeutralFresh) > 1e-9 {
		t.Errorf("AgeNeutral + BoardUndated fresh %.4f, want NeutralFresh %.4f", resBoth.Fresh, w.NeutralFresh)
	}
	if f := factorOf(t, resBoth, "fresh"); f.Known || f.Note != NoteAgeNeutral {
		t.Errorf("AgeNeutral + BoardUndated fresh factor %+v, want Note=%q", f, NoteAgeNeutral)
	}

	// Zero-date posting (!SeenKnown) keeps FreshFloor even if BoardUndated is true.
	zero := googleShaped(0)
	zero.SeenKnown = false
	zero.BoardUndated = true
	if got := ScoreWith(zero, w).Fresh; got != w.FreshFloor {
		t.Errorf("BoardUndated without SeenKnown: fresh %.4f, want FreshFloor %.4f", got, w.FreshFloor)
	}
}
