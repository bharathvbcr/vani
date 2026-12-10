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

func TestAgeNeutralWithNothingSeenKeepsTheFloorRule(t *testing.T) {
	// No first sighting at all: nothing to be neutral about; Score keeps the
	// floor it gave any posting whose age it cannot bound (the unknown-age
	// invariant), so the policy never turns missing input into a bonus.
	in := neutralInputs(0)
	in.SeenKnown = false
	if got, want := Score(in).Fresh, DefaultWeights().FreshFloor; got != want {
		t.Errorf("fresh %.3f, want the floor %.3f", got, want)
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

func TestAgeNeutralKeysAreNormalised(t *testing.T) {
	got := AgeNeutralSet([]string{"Google", "  alphabet  ", "", "   ", "GOOGLE"})
	if len(got) != 2 || !got["google"] || !got["alphabet"] {
		t.Errorf("AgeNeutralSet = %v, want {google, alphabet}", got)
	}
	if AgeNeutralSet(nil) != nil {
		t.Errorf("an empty list must give a nil set")
	}
}

func TestAgeNeutralRankContextMultiDay(t *testing.T) {
	now := inT0
	w := DefaultWeights()
	day := 24 * time.Hour

	// Day-1 first-crawl undated Google posting (30 days ago) and Day-2+ undated
	// Google sightings (2, 6, 20, 60 days after first crawl -> 28, 24, 10, 0d ago
	// or seen 2d, 6d, 20d ago on a board first crawled 40d ago).
	day1 := rec("gg:google:day1", "Google", 40*day, nil)
	day2Fresh := rec("gg:google:d2", "Google", 2*day, nil)
	day2Week := rec("gg:google:d6", "Google", 6*day, nil)
	day2Old := rec("gg:google:d20", "Google", 20*day, nil)

	// Board-dated Google posting (20 days old) and identical Acme posting.
	googleDated := rec("gg:google:dated", "Google", 15*day, nil)
	googleDated.Posting.PostedAt = now.Add(-20 * day)
	acmeDated := rec("gh:acme:dated", "Acme", 15*day, nil)
	acmeDated.Posting.PostedAt = now.Add(-20 * day)

	// Non-age-neutral Day-2+ undated posting for comparison.
	acmeFirstCrawl := rec("gh:acme:day1", "Acme", 40*day, nil)
	acmeDay2 := rec("gh:acme:d20", "Acme", 20*day, nil)

	// Zero PostedAt and zero FirstSeen Google posting must still get FreshFloor.
	googleZero := ledger.Record{
		Key:     "gg:google:zero",
		Posting: day1.Posting,
	}
	googleZero.Posting.Key = googleZero.Key

	recs := []ledger.Record{day1, day2Fresh, day2Week, day2Old, googleDated, acmeDated, acmeFirstCrawl, acmeDay2, googleZero}
	c := NewRankContext(recs, nil, now)
	c.AgeNeutral = AgeNeutralSet([]string{"Google"})

	// Every undated Google posting (Day-1 first crawl and Day-2+ sightings) must
	// hold flat NeutralFresh with Factor.Known == false and NoteAgeNeutral, and
	// Day-2+ postings must never decay below Day-1 first-crawl postings.
	for _, r := range []ledger.Record{day1, day2Fresh, day2Week, day2Old} {
		in := InputsFor(r, c)
		if in.AgeSource != FromSeen {
			t.Errorf("%s: AgeSource = %q, want %q", r.Key, in.AgeSource, FromSeen)
		}
		res := c.ScoreOf(r)
		if math.Abs(res.Fresh-w.NeutralFresh) > 1e-9 {
			t.Errorf("%s: Fresh = %.6f, want flat %.6f", r.Key, res.Fresh, w.NeutralFresh)
		}
		if f := factorOf(t, res, "fresh"); f.Known || f.Note != NoteAgeNeutral {
			t.Errorf("%s: fresh factor = %+v, want Known=false Note=%q", r.Key, f, NoteAgeNeutral)
		}
		ord := c.OrderOf(r)
		if ord.Fresh != res.Fresh || ord.Score != res.Score {
			t.Errorf("%s: OrderOf (%v, %v) != ScoreOf (%v, %v)", r.Key, ord.Fresh, ord.Score, res.Fresh, res.Score)
		}
	}
	if d1, d20 := c.ScoreOf(day1), c.ScoreOf(day2Old); d1.Fresh != d20.Fresh || d1.Score != d20.Score {
		t.Errorf("Day-2+ undated Google posting (fresh %.4f, score %.1f) differed from Day-1 (fresh %.4f, score %.1f)",
			d20.Fresh, d20.Score, d1.Fresh, d1.Score)
	}

	// Board-dated Google posting (FromPosted) decays identically to Acme's.
	if got := InputsFor(googleDated, c).AgeSource; got != FromPosted {
		t.Errorf("googleDated: AgeSource = %q, want %q", got, FromPosted)
	}
	gRes, aRes := c.ScoreOf(googleDated), c.ScoreOf(acmeDated)
	if gRes.Fresh != aRes.Fresh || gRes.Score != aRes.Score {
		t.Errorf("board-dated Google (fresh %.6f, score %.1f) != Acme (fresh %.6f, score %.1f)",
			gRes.Fresh, gRes.Score, aRes.Fresh, aRes.Score)
	}
	if f := factorOf(t, gRes, "fresh"); !f.Known || f.Note != "" {
		t.Errorf("board-dated Google fresh factor = %+v, want Known=true Note=\"\"", f)
	}

	// Standard employer Day-2+ undated posting still decays normally.
	if aDay2 := c.ScoreOf(acmeDay2); aDay2.Fresh >= w.NeutralFresh {
		t.Errorf("standard employer Day-2+ undated posting (20d): Fresh = %.4f, want < %.4f", aDay2.Fresh, w.NeutralFresh)
	}

	// Zero PostedAt and zero FirstSeen still receive FreshFloor even when AgeNeutral.
	zRes := c.ScoreOf(googleZero)
	if zRes.Fresh != w.FreshFloor {
		t.Errorf("zero-date Google posting: Fresh = %.4f, want FreshFloor %.4f", zRes.Fresh, w.FreshFloor)
	}
	if f := factorOf(t, zRes, "fresh"); f.Known || f.Note != "" {
		t.Errorf("zero-date Google fresh factor = %+v, want Known=false Note=\"\"", f)
	}
}

func TestAgeNeutralDirectInputsAgeSource(t *testing.T) {
	w := DefaultWeights()
	now := inT0
	day := 24 * time.Hour

	// Direct Inputs with FromSeen + AgeKnown (Day-2+ undated) matches RankContext.ScoreOf.
	directDay2 := Inputs{
		AgeKnown: true, AgeDays: 20, AgeSource: FromSeen, AgeNeutral: true,
	}
	rDirect := ScoreWith(directDay2, w)
	if math.Abs(rDirect.Fresh-w.NeutralFresh) > 1e-9 {
		t.Errorf("direct Day-2+ FromSeen: Fresh = %.6f, want %.6f", rDirect.Fresh, w.NeutralFresh)
	}
	if f := factorOf(t, rDirect, "fresh"); f.Known || f.Note != NoteAgeNeutral {
		t.Errorf("direct Day-2+ FromSeen: fresh factor = %+v, want Known=false Note=%q", f, NoteAgeNeutral)
	}

	day1Rec := rec("gg:google:1", "Google", 40*day, nil)
	day2Rec := rec("gg:google:2", "Google", 20*day, nil)
	rc := NewRankContext([]ledger.Record{day1Rec, day2Rec}, nil, now)
	rc.AgeNeutral = AgeNeutralSet([]string{"Google"})
	rCtx := rc.ScoreOf(day2Rec)
	if rDirect.Fresh != rCtx.Fresh || rDirect.Score != rCtx.Score {
		t.Errorf("direct Inputs (fresh %.6f, score %.1f) != RankContext.ScoreOf (fresh %.6f, score %.1f)",
			rDirect.Fresh, rDirect.Score, rCtx.Fresh, rCtx.Score)
	}

	// Direct Inputs with FromSeen + SeenKnown (Day-1 first-crawl undated).
	directDay1 := Inputs{
		SeenKnown: true, SeenDays: 40, AgeSource: FromSeen, AgeNeutral: true,
	}
	rDay1 := ScoreWith(directDay1, w)
	if math.Abs(rDay1.Fresh-w.NeutralFresh) > 1e-9 {
		t.Errorf("direct Day-1 FromSeen: Fresh = %.6f, want %.6f", rDay1.Fresh, w.NeutralFresh)
	}
	if f := factorOf(t, rDay1, "fresh"); f.Known || f.Note != NoteAgeNeutral {
		t.Errorf("direct Day-1 FromSeen: fresh factor = %+v, want Known=false Note=%q", f, NoteAgeNeutral)
	}

	// Direct Inputs with FromPosted decays identically to standard employers.
	postedNeutral := Inputs{AgeKnown: true, AgeDays: 20, AgeSource: FromPosted, AgeNeutral: true}
	postedPlain := Inputs{AgeKnown: true, AgeDays: 20, AgeSource: FromPosted, AgeNeutral: false}
	if a, b := ScoreWith(postedNeutral, w), ScoreWith(postedPlain, w); a.Fresh != b.Fresh {
		t.Errorf("FromPosted: AgeNeutral %.6f != standard %.6f", a.Fresh, b.Fresh)
	}
	if f := factorOf(t, ScoreWith(postedNeutral, w), "fresh"); !f.Known || f.Note != "" {
		t.Errorf("FromPosted: fresh factor = %+v, want Known=true Note=\"\"", f)
	}

	// Backward compatibility: empty AgeSource with AgeKnown true decays normally.
	legacyNeutral := Inputs{AgeKnown: true, AgeDays: 20, AgeNeutral: true}
	if a, b := ScoreWith(legacyNeutral, w), ScoreWith(postedPlain, w); a.Fresh != b.Fresh {
		t.Errorf("legacy empty AgeSource with AgeKnown: %.6f != %.6f", a.Fresh, b.Fresh)
	}
	if f := factorOf(t, ScoreWith(legacyNeutral, w), "fresh"); !f.Known || f.Note != "" {
		t.Errorf("legacy empty AgeSource with AgeKnown: fresh factor = %+v, want Known=true Note=\"\"", f)
	}

	// Zero-date posting (neither AgeKnown nor SeenKnown) with FromSeen still gets FreshFloor.
	noDates := Inputs{AgeSource: FromSeen, AgeNeutral: true}
	rNoDates := ScoreWith(noDates, w)
	if rNoDates.Fresh != w.FreshFloor {
		t.Errorf("zero-date FromSeen: Fresh = %.6f, want FreshFloor %.6f", rNoDates.Fresh, w.FreshFloor)
	}
	if f := factorOf(t, rNoDates, "fresh"); f.Known || f.Note != "" {
		t.Errorf("zero-date FromSeen: fresh factor = %+v, want Known=false Note=\"\"", f)
	}
}
