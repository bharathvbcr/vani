package jobinsight

import (
	"math"
	"testing"
	"time"

	"github.com/bharathvbcr/Vani/internal/ledger"
)

// Some employers cap applications rather than close a posting by age (Google
// stops taking them at a count, not a date). For those, how long ago Vani first
// saw an undated posting says nothing about whether it is still worth applying
// to, so the guess is not aged. A date the board gives is still used.

func neutralInputs(seenDays int) Inputs {
	return Inputs{
		RoleFit: sl("strong_fit", 0.8), Semantic: 0.8, HasSemantic: true,
		Target: true, TitleHits: 1, BodyHits: 3,
		SeenKnown: true, SeenDays: seenDays, AgeNeutral: true,
	}
}

func factorOf(t *testing.T, r Result, name string) Factor {
	t.Helper()
	for _, f := range r.Factors {
		if f.Name == name {
			return f
		}
	}
	t.Fatalf("no %q factor in %+v", name, r.Factors)
	return Factor{}
}

func TestAgeNeutralUndatedIsNotAged(t *testing.T) {
	w := DefaultWeights()
	for _, seen := range []int{0, 3, 40, 400} {
		r := Score(neutralInputs(seen))
		if math.Abs(r.Fresh-w.NeutralFresh) > 1e-9 {
			t.Errorf("seen %d days ago: fresh %.3f, want the flat %.3f", seen, r.Fresh, w.NeutralFresh)
		}
		if f := factorOf(t, r, "fresh"); f.Known || f.Note != NoteAgeNeutral {
			t.Errorf("seen %d days ago: fresh factor %+v, want unknown and noted %q", seen, f, NoteAgeNeutral)
		}
	}
	// Without the policy the same posting still ages from when it was first seen.
	aged := neutralInputs(40)
	aged.AgeNeutral = false
	if Score(aged).Fresh >= Score(neutralInputs(40)).Fresh {
		t.Errorf("an ordinary undated posting seen 40 days ago must score below the neutral one")
	}
}

func TestAgeNeutralNeverBeatsAKnownFreshPosting(t *testing.T) {
	// "No penalty" is not "brand new": a posting dated today still leads.
	today := neutralInputs(0)
	today.AgeKnown, today.AgeDays = true, 0
	if n, k := Score(neutralInputs(5)), Score(today); !(n.Score < k.Score) {
		t.Errorf("neutral undated %.1f must rank below the same posting dated today %.1f", n.Score, k.Score)
	}
}

func TestAgeNeutralStillUsesAGivenDate(t *testing.T) {
	old := neutralInputs(0)
	old.AgeKnown, old.AgeDays = true, 120
	plain := old
	plain.AgeNeutral = false
	if Score(old).Fresh != Score(plain).Fresh {
		t.Errorf("a date the board gives counts whatever the policy: %.3f vs %.3f", Score(old).Fresh, Score(plain).Fresh)
	}
	if f := factorOf(t, Score(old), "fresh"); !f.Known || f.Note != "" {
		t.Errorf("a given date is a known age with no note, got %+v", f)
	}
}

func TestAgeNeutralWithoutSeenKnownKeepsNeutralFresh(t *testing.T) {
	// Even without a FirstSeen timestamp, an age-neutral employer's undated
	// posting must not drop to FreshFloor solely because SeenKnown is false.
	in := neutralInputs(0)
	in.SeenKnown = false
	r := Score(in)
	if got, want := r.Fresh, DefaultWeights().NeutralFresh; math.Abs(got-want) > 1e-9 {
		t.Errorf("unseen age-neutral fresh %.3f, want NeutralFresh %.3f", got, want)
	}
	if f := factorOf(t, r, "fresh"); f.Known || f.Note != NoteAgeNeutral {
		t.Errorf("unseen age-neutral fresh factor %+v, want Known=false Note=%q", f, NoteAgeNeutral)
	}
}

func TestNeutralFreshHostileWeights(t *testing.T) {
	def := DefaultWeights().NeutralFresh
	for name, v := range map[string]float64{
		"zero": 0, "negative": -1, "nan": math.NaN(), "inf": math.Inf(1), "over one": 7,
	} {
		w := DefaultWeights()
		w.NeutralFresh = v
		r := ScoreWith(neutralInputs(30), w)
		if !(r.Fresh >= w.FreshFloor && r.Fresh <= 1) || math.IsNaN(r.Fresh) {
			t.Errorf("%s: fresh %v out of [floor,1]", name, r.Fresh)
		}
		if v == 0 || v < 0 || math.IsNaN(v) || math.IsInf(v, 0) || v > 1 {
			if r.Fresh != def {
				t.Errorf("%s: fresh %.3f, want the default %.3f for an unusable weight", name, r.Fresh, def)
			}
		}
	}
}

func TestInputsForMarksAgeNeutralCompanies(t *testing.T) {
	now := inT0
	recs := []ledger.Record{
		rec("gg:google:1", "Google", 40*24*time.Hour, nil),
		rec("gg:google:2", "  GOOGLE ", 40*24*time.Hour, nil),
		rec("gh:acme:1", "Acme", 40*24*time.Hour, nil),
	}
	c := NewRankContext(recs, nil, now)
	c.AgeNeutral = map[string]bool{"google": true}
	for _, r := range recs {
		got := InputsFor(r, c)
		if want := companyKey(r.Posting.Company) == "google"; got.AgeNeutral != want {
			t.Errorf("%s (%q): AgeNeutral %v, want %v", r.Key, r.Posting.Company, got.AgeNeutral, want)
		}
	}
	// A nil set (the default) marks nothing.
	c.AgeNeutral = nil
	if InputsFor(recs[0], c).AgeNeutral {
		t.Errorf("no policy configured, yet the posting is neutral")
	}
}

func TestClosingForAgeNeutralMultiDay(t *testing.T) {
	w := DefaultWeights()
	day := 24 * time.Hour
	baseAnn := map[string]string{
		"triage.role_fit":         "strong_fit",
		"triage.role_fit.reading": "answered",
		"triage.role_fit.p":       "0.8",
	}

	// Board first crawl happened 60 days before inT0.
	firstCrawl := inT0.Add(-60 * day)
	day1Neutral := rec("gg:google:day1", "Google", 60*day, baseAnn)
	day1Standard := rec("gh:acme:day1", "Acme", 60*day, baseAnn)

	// Day-2+ undated sightings for both an age-neutral and a standard employer,
	// observed at 0, 5, 10, and 40 days before inT0 (all strictly after firstCrawl).
	day2Neutral := make([]ledger.Record, 0, 4)
	day2Standard := make([]ledger.Record, 0, 4)
	ages := []int{0, 5, 10, 40}
	for _, d := range ages {
		day2Neutral = append(day2Neutral, rec("gg:google:d"+string(rune('0'+d/10))+string(rune('0'+d%10)), "Google", time.Duration(d)*day, baseAnn))
		day2Standard = append(day2Standard, rec("gh:acme:d"+string(rune('0'+d/10))+string(rune('0'+d%10)), "Acme", time.Duration(d)*day, baseAnn))
	}

	// Board-dated postings (FromPosted) 20 days old, for both employers.
	datedNeutral := rec("gg:google:dated", "Google", 10*day, baseAnn)
	datedNeutral.Posting.PostedAt = inT0.Add(-20 * day)
	datedStandard := rec("gh:acme:dated", "Acme", 10*day, baseAnn)
	datedStandard.Posting.PostedAt = inT0.Add(-20 * day)

	// Zero-date posting (zero PostedAt and zero FirstSeen) for an age-neutral employer.
	zeroNeutral := rec("gg:google:zero", "Google", 0, baseAnn)
	zeroNeutral.FirstSeen = time.Time{}

	recs := []ledger.Record{day1Neutral, day1Standard, datedNeutral, datedStandard, zeroNeutral}
	recs = append(recs, day2Neutral...)
	recs = append(recs, day2Standard...)

	c := NewRankContext(recs, nil, inT0)
	c.AgeNeutral = AgeNeutralSet([]string{"Google"})
	if got := c.FirstCrawl["gg:google"]; !got.Equal(firstCrawl) {
		t.Fatalf("FirstCrawl[gg:google] = %v, want %v", got, firstCrawl)
	}

	// Day-1 undated neutral posting receives NeutralFresh and NoteAgeNeutral.
	clDay1 := c.ClosingFor(day1Neutral)
	if clDay1.Fresh != FreshAgeNeutral || clDay1.Days != 60 {
		t.Fatalf("day-1 neutral closing = %+v, want Fresh=FreshAgeNeutral Days=60", clDay1)
	}
	resDay1 := c.ScoreOf(day1Neutral)
	if math.Abs(resDay1.Fresh-w.NeutralFresh) > 1e-9 {
		t.Errorf("day-1 neutral fresh %.4f, want %.4f", resDay1.Fresh, w.NeutralFresh)
	}
	if f := factorOf(t, resDay1, "fresh"); f.Known || f.Note != NoteAgeNeutral {
		t.Errorf("day-1 neutral fresh factor %+v, want Known=false Note=%q", f, NoteAgeNeutral)
	}

	// Day-2+ undated neutral postings stay at NeutralFresh with NoteAgeNeutral
	// at 0, 5, 10, and 40 days, and never score below the identical Day-1 posting.
	for i, d := range ages {
		r := day2Neutral[i]
		cl := c.ClosingFor(r)
		if cl.Fresh != FreshAgeNeutral || cl.Days != d {
			t.Errorf("day-2+ neutral (%dd): closing = %+v, want Fresh=FreshAgeNeutral Days=%d", d, cl, d)
		}
		res := c.ScoreOf(r)
		if math.Abs(res.Fresh-w.NeutralFresh) > 1e-9 {
			t.Errorf("day-2+ neutral (%dd): fresh %.4f, want %.4f", d, res.Fresh, w.NeutralFresh)
		}
		if f := factorOf(t, res, "fresh"); f.Known || f.Note != NoteAgeNeutral {
			t.Errorf("day-2+ neutral (%dd): fresh factor %+v, want Known=false Note=%q", d, f, NoteAgeNeutral)
		}
		if res.Score < resDay1.Score {
			t.Errorf("day-2+ neutral (%dd) score %.1f < day-1 neutral score %.1f", d, res.Score, resDay1.Score)
		}
	}

	// Day-2+ undated standard employer postings still set FreshPostFirstCrawl and decay from FirstSeen.
	for i, d := range ages {
		r := day2Standard[i]
		cl := c.ClosingFor(r)
		if cl.Fresh != FreshPostFirstCrawl || cl.Days != d {
			t.Errorf("day-2+ standard (%dd): closing = %+v, want Fresh=FreshPostFirstCrawl Days=%d", d, cl, d)
		}
	}
	if fresh0, fresh40 := c.ScoreOf(day2Standard[0]).Fresh, c.ScoreOf(day2Standard[3]).Fresh; !(fresh40 < fresh0) {
		t.Errorf("standard employer day-2+ undated must decay: 40d fresh %.4f not < 0d fresh %.4f", fresh40, fresh0)
	}

	// Board-dated (FromPosted) posting at an age-neutral employer decays identically
	// to a non-neutral employer.
	clDatedNeutral := c.ClosingFor(datedNeutral)
	if clDatedNeutral.Fresh != FreshDated || clDatedNeutral.Days != 20 {
		t.Fatalf("dated neutral closing = %+v, want Fresh=FreshDated Days=20", clDatedNeutral)
	}
	resDatedNeutral := c.ScoreOf(datedNeutral)
	resDatedStandard := c.ScoreOf(datedStandard)
	if resDatedNeutral.Fresh != resDatedStandard.Fresh {
		t.Errorf("dated neutral fresh %.4f != dated standard fresh %.4f", resDatedNeutral.Fresh, resDatedStandard.Fresh)
	}
	if f := factorOf(t, resDatedNeutral, "fresh"); !f.Known || f.Note != "" {
		t.Errorf("dated neutral fresh factor %+v, want Known=true Note=\"\"", f)
	}

	// Zero-date posting (zero PostedAt and zero FirstSeen) for an age-neutral
	// employer keeps FreshAgeNeutral and NeutralFresh instead of dropping to FreshFloor.
	clZero := c.ClosingFor(zeroNeutral)
	if clZero.Fresh != FreshAgeNeutral || clZero.Days != 0 {
		t.Fatalf("zero-date neutral closing = %+v, want Fresh=FreshAgeNeutral Days=0", clZero)
	}
	resZero := c.ScoreOf(zeroNeutral)
	if got, want := resZero.Fresh, w.NeutralFresh; math.Abs(got-want) > 1e-9 {
		t.Errorf("zero-date neutral fresh %.4f, want NeutralFresh %.4f", got, want)
	}
	if f := factorOf(t, resZero, "fresh"); f.Known || f.Note != NoteAgeNeutral {
		t.Errorf("zero-date neutral fresh factor %+v, want Known=false Note=%q", f, NoteAgeNeutral)
	}
}

func TestAgeNeutralKeysAreNormalised(t *testing.T) {
	got := AgeNeutralSet([]string{"Google", "  alphabet  ", "", "   ", "GOOGLE"})
	if len(got) != 2 || !got["google"] || !got["alphabet"] {
		t.Errorf("AgeNeutralSet = %v, want {google, alphabet}", got)
	}
	if AgeNeutralSet(nil) != nil {
		t.Errorf("an empty list must give a nil set")
	}
}
