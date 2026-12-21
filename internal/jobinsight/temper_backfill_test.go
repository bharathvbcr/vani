package jobinsight

import (
	"fmt"
	"math"
	"testing"
	"time"

	"github.com/bharathvbcr/Vani/internal/ledger"
)

func TestClosingForBackfillsUndatedBoardFromFirstCrawl(t *testing.T) {
	now := inT0
	day := 24 * time.Hour

	var recs []ledger.Record
	// Detected undated board: 5 records with FirstSeen 10d ago, plus 1 record missing FirstSeen and PostedAt,
	// plus 1 record missing FirstSeen with an implausible (1970) PostedAt.
	for i := range 5 {
		recs = append(recs, rec(fmt.Sprintf("gh:undated:%d", i), "UndatedCo", 10*day, nil))
	}
	noSeen := ledger.Record{Key: "gh:undated:noseen"}
	noSeen.Posting.Key = noSeen.Key
	noSeen.Posting.Company = "UndatedCo"
	recs = append(recs, noSeen)

	bogusDate := ledger.Record{Key: "gh:undated:bogus"}
	bogusDate.Posting.Key = bogusDate.Key
	bogusDate.Posting.Company = "UndatedCo"
	bogusDate.Posting.PostedAt = time.Unix(0, 0)
	recs = append(recs, bogusDate)

	// Dated board: 5 dated records + 1 record missing both PostedAt and FirstSeen.
	for i := range 5 {
		r := rec(fmt.Sprintf("gh:dated:%d", i), "DatedCo", 10*day, nil)
		r.Posting.PostedAt = now.Add(-12 * day)
		recs = append(recs, r)
	}
	datedNoSeen := ledger.Record{Key: "gh:dated:noseen"}
	datedNoSeen.Posting.Key = datedNoSeen.Key
	datedNoSeen.Posting.Company = "DatedCo"
	recs = append(recs, datedNoSeen)

	c := NewRankContext(recs, nil, now)

	// On detected undated board, missing FirstSeen backfills SeenKnown/SeenDays from FirstCrawl.
	for _, tc := range []struct {
		name string
		r    ledger.Record
	}{
		{"missing PostedAt and FirstSeen", noSeen},
		{"implausible PostedAt and missing FirstSeen", bogusDate},
	} {
		cl := c.ClosingFor(tc.r)
		if cl.AgeKnown || !cl.SeenKnown || cl.SeenDays != 10 || !cl.UndatedBoard {
			t.Errorf("%s: ClosingFor = %+v, want AgeKnown=false SeenKnown=true SeenDays=10 UndatedBoard=true", tc.name, cl)
		}
	}

	// Advancing the clock ages the backfilled posting monotonically.
	cLater := c
	cLater.Now = now.Add(10 * day)
	fNow := c.ScoreOf(noSeen).Fresh
	fLater := cLater.ScoreOf(noSeen).Fresh
	if !(fLater < fNow) {
		t.Errorf("backfilled undated-board posting did not age monotonically: now=%.4f later=%.4f", fNow, fLater)
	}

	// On a dated board, a record missing both PostedAt and FirstSeen stays at SeenKnown=false (FreshFloor).
	clDated := c.ClosingFor(datedNoSeen)
	if clDated.AgeKnown || clDated.SeenKnown || clDated.UndatedBoard {
		t.Errorf("dated board missing FirstSeen: ClosingFor = %+v, want AgeKnown=false SeenKnown=false UndatedBoard=false", clDated)
	}
	if got := c.ScoreOf(datedNoSeen).Fresh; got != DefaultWeights().FreshFloor {
		t.Errorf("dated board missing FirstSeen fresh = %.4f, want FreshFloor %.4f", got, DefaultWeights().FreshFloor)
	}
}

func TestUndatedBoardNoSeenFallbackBounded(t *testing.T) {
	w := DefaultWeights()

	day0Seen := undatedBoardInputs(0)
	day0Fresh := ScoreWith(day0Seen, w).Fresh

	noSeenUndated := day0Seen
	noSeenUndated.SeenKnown = false
	noSeenFresh := ScoreWith(noSeenUndated, w).Fresh

	if !(noSeenFresh > w.FreshFloor && noSeenFresh < day0Fresh) {
		t.Errorf("UndatedBoard with AgeKnown=false, SeenKnown=false: fresh=%.4f, want strictly in (%.4f, %.4f)",
			noSeenFresh, w.FreshFloor, day0Fresh)
	}

	// Isolated posting with AgeKnown=false, SeenKnown=false, UndatedBoard=false stays at FreshFloor.
	isolated := noSeenUndated
	isolated.UndatedBoard = false
	if got := ScoreWith(isolated, w).Fresh; got != w.FreshFloor {
		t.Errorf("isolated posting with AgeKnown=false, SeenKnown=false, UndatedBoard=false: fresh=%.4f, want FreshFloor %.4f",
			got, w.FreshFloor)
	}
}

func TestUncalibratedMismatchTempering(t *testing.T) {
	w := DefaultWeights()
	untempered := 1 - w.Mismatch*0.95

	// Strong corroborating non-fit signals soften an uncalibrated mismatch gate.
	strong := Inputs{
		RoleFit:      Slot{Value: "mismatch_domain", Answered: true, P: 0.95, HasP: true, Backend: "lappi"},
		Coverage:     90,
		HasCoverage:  true,
		Semantic:     0.90,
		HasSemantic:  true,
		TitleSignals: true,
		TitleRank:    3,
		AgeKnown:     true,
		AgeDays:      2,
	}
	rStrong := ScoreWith(strong, w)
	if !(rStrong.Gate > untempered && rStrong.Gate < 1.0) {
		t.Errorf("strongly corroborated uncalibrated mismatch gate = %.4f, want strictly in (%.4f, 1.0)", rStrong.Gate, untempered)
	}

	// Genuine mismatch with weak supporting signals still receives the full penalty.
	weak := strong
	weak.Coverage = 20
	weak.Semantic = 0.20
	weak.TitleRank = 0
	rWeak := ScoreWith(weak, w)
	if math.Abs(rWeak.Gate-untempered) > 1e-9 {
		t.Errorf("weakly supported mismatch gate = %.4f, want full penalty %.4f", rWeak.Gate, untempered)
	}

	// Calibrated mismatch (backend Calibration) always takes the full mismatch gate.
	wCal := w
	wCal.Calibration = map[string]Calibration{
		"lappi": {A: 1, B: 0, UsesP: true}, // identity in logit space -> conf == 0.95
	}
	rCal := ScoreWith(strong, wCal)
	if math.Abs(rCal.Gate-untempered) > 1e-9 {
		t.Errorf("calibrated mismatch gate = %.4f, want full penalty %.4f", rCal.Gate, untempered)
	}

	// Calibrated mismatch (SlotCalibration) also takes the full mismatch gate.
	wSlotCal := w
	wSlotCal.SlotCalibration = map[CalibrationKey]Calibration{
		{Backend: "lappi", Slot: "role_fit"}: {A: 1, B: 0, UsesP: true},
	}
	rSlotCal := ScoreWith(strong, wSlotCal)
	if math.Abs(rSlotCal.Gate-untempered) > 1e-9 {
		t.Errorf("slot-calibrated mismatch gate = %.4f, want full penalty %.4f", rSlotCal.Gate, untempered)
	}

	// kb_match never affects Result.Gate, even on an uncalibrated mismatch.
	for _, opt := range KBMatchOrder {
		withKB := strong
		withKB.KBMatch = Slot{Value: opt, Answered: true, P: 0.95, HasP: true}
		if g := ScoreWith(withKB, w).Gate; g != rStrong.Gate {
			t.Errorf("kb_match=%q changed uncalibrated mismatch gate from %.6f to %.6f", opt, rStrong.Gate, g)
		}
	}

	// Setting UncalibratedMismatchTemper = 0 disables tempering.
	wOff := w
	wOff.UncalibratedMismatchTemper = 0
	if g := ScoreWith(strong, wOff).Gate; math.Abs(g-untempered) > 1e-9 {
		t.Errorf("temper=0 gate = %.4f, want full penalty %.4f", g, untempered)
	}

	// A single known non-fit signal alone does not trigger tempering.
	singleSignal := strong
	singleSignal.HasSemantic = false
	singleSignal.TitleSignals = false
	if g := ScoreWith(singleSignal, w).Gate; math.Abs(g-untempered) > 1e-9 {
		t.Errorf("single-signal mismatch gate = %.4f, want full penalty %.4f", g, untempered)
	}

	// An excluded title suppresses tempering in addition to applying ExcludedTitle.
	excl := strong
	excl.TitleRank = -1
	wantExcl := untempered * w.ExcludedTitle
	if g := ScoreWith(excl, w).Gate; math.Abs(g-wantExcl) > 1e-9 {
		t.Errorf("excluded-title mismatch gate = %.4f, want %.4f", g, wantExcl)
	}

	// UseDomainFit respects domain_fit calibration (tempered when uncalibrated, full gate when calibrated).
	wDF := w
	wDF.UseDomainFit = true
	dfIn := strong
	dfIn.DomainFit = strong.RoleFit
	rDFUncal := ScoreWith(dfIn, wDF)
	if !(rDFUncal.Gate > untempered && rDFUncal.Gate < 1.0) {
		t.Errorf("uncalibrated domain_fit mismatch gate = %.4f, want in (%.4f, 1.0)", rDFUncal.Gate, untempered)
	}
	wDFCal := wDF
	wDFCal.SlotCalibration = map[CalibrationKey]Calibration{
		{Backend: "lappi", Slot: "domain_fit"}: {A: 1, B: 0, UsesP: true},
	}
	if g := ScoreWith(dfIn, wDFCal).Gate; math.Abs(g-untempered) > 1e-9 {
		t.Errorf("calibrated domain_fit mismatch gate = %.4f, want full penalty %.4f", g, untempered)
	}

	// Hostile UncalibratedMismatchTemper values stay finite and bounded.
	for _, tv := range []float64{math.NaN(), math.Inf(1), math.Inf(-1), -5, 10} {
		wBad := w
		wBad.UncalibratedMismatchTemper = tv
		inRange(t, fmt.Sprintf("hostile temper %v", tv), ScoreWith(strong, wBad))
	}
}
