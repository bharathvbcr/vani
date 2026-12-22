package rankfit

import (
	"fmt"
	"hash/fnv"
	"maps"
	"math"
	"math/rand/v2"
	"slices"

	"github.com/bharathvbcr/Vani/internal/jobinsight"
	"github.com/bharathvbcr/Vani/internal/posting"
)

// PlattSample is one backend reading of one slot set against the human label
// for that slot: Correct when the backend's answer was the label.
type PlattSample struct {
	// Key is the labelled posting; the threshold counts postings, not slots.
	Key posting.Key
	// Slot is the triage slot name (one of jdtriage.Slots).
	Slot    string
	P       float64
	HasP    bool
	Correct bool
}

// PlattMetrics holds held-out Brier score and log-loss compared against the
// uncalibrated baseline (raw p when present, else AnsweredConf), together with
// 95% posting-level percentile bootstrap intervals for the Brier and log-loss
// reductions (baseline minus held-out; positive means improvement).
type PlattMetrics struct {
	Samples         int     `json:"samples"`
	Postings        int     `json:"postings"`
	HeldOutBrier    float64 `json:"held_out_brier"`
	BaselineBrier   float64 `json:"baseline_brier"`
	HeldOutLogLoss  float64 `json:"held_out_log_loss"`
	BaselineLogLoss float64 `json:"baseline_log_loss"`
	BrierGainLo     float64 `json:"brier_gain_lo,omitempty"`
	BrierGainHi     float64 `json:"brier_gain_hi,omitempty"`
	LogLossGainLo   float64 `json:"log_loss_gain_lo,omitempty"`
	LogLossGainHi   float64 `json:"log_loss_gain_hi,omitempty"`
	Resamples       int     `json:"resamples,omitempty"`
}

// Beats reports whether the calibrated predictions strictly improve on both
// held-out Brier score and log-loss over the uncalibrated baseline, with both
// 95% posting-level bootstrap reduction lower bounds strictly above 0.
func (m PlattMetrics) Beats() bool {
	return m.Samples > 0 &&
		m.Resamples > 0 &&
		m.HeldOutBrier < m.BaselineBrier &&
		m.HeldOutLogLoss < m.BaselineLogLoss &&
		m.BrierGainLo > 0 &&
		m.LogLossGainLo > 0
}

// NonDegrading reports whether the calibrated predictions do not worsen either
// held-out Brier score or log-loss compared to the uncalibrated baseline and
// neither bootstrap reduction interval lies entirely below 0.
func (m PlattMetrics) NonDegrading() bool {
	return m.Samples > 0 &&
		m.HeldOutBrier <= m.BaselineBrier &&
		m.HeldOutLogLoss <= m.BaselineLogLoss &&
		!(m.BrierGainHi < 0) &&
		!(m.LogLossGainHi < 0)
}

// PlattOptions tune Platt calibration fitting and held-out validation.
type PlattOptions struct {
	// Ridge is the L2 pull toward the identity calibration; negative or non-finite
	// means DefaultPlattRidge. Zero disables ridge.
	Ridge float64
	// Seed drives the deterministic posting-level held-out split.
	Seed uint64
	// HoldoutPct is the share (1-90) of distinct postings held out; 0 means
	// DefaultHoldoutPct.
	HoldoutPct int
	// AnsweredConf is the uncalibrated baseline confidence for samples without p;
	// outside (0, 1) means jobinsight.DefaultWeights().AnsweredConf.
	AnsweredConf float64
	// SparseSlots, when non-empty in FitPlattFallback, marks triage slots that
	// do not have their own accepted slot curve; when any held-out samples fall
	// in SparseSlots, the fallback must also beat the uncalibrated baseline
	// across those sparse slots.
	SparseSlots map[string]bool
}

func (o PlattOptions) withDefaults() (PlattOptions, error) {
	if !(o.Ridge >= 0) || math.IsInf(o.Ridge, 0) {
		o.Ridge = DefaultPlattRidge
	}
	if o.HoldoutPct == 0 {
		o.HoldoutPct = DefaultHoldoutPct
	}
	if o.HoldoutPct < 1 || o.HoldoutPct > 90 {
		return o, fmt.Errorf("rankfit: platt holdout %d%% must be within 1..90", o.HoldoutPct)
	}
	if !(o.AnsweredConf > 0 && o.AnsweredConf < 1) {
		o.AnsweredConf = jobinsight.DefaultWeights().AnsweredConf
	}
	return o, nil
}

// PlattFit is one backend's (or backend+slot's) calibration and what it rests on.
type PlattFit struct {
	Calibration jobinsight.Calibration `json:"calibration"`
	// N is the samples fitted, Correct how many of them were right, Postings
	// the distinct postings they came from.
	N        int `json:"n"`
	Correct  int `json:"correct"`
	Postings int `json:"postings"`
	// Unused counts samples left out: those without p (or with an invalid
	// one) when the fit is on p, and those with an invalid p otherwise.
	Unused int `json:"unused,omitempty"`
	// TrainSamples and TrainPostings count the training split used for held-out validation.
	TrainSamples  int `json:"train_samples,omitempty"`
	TrainPostings int `json:"train_postings,omitempty"`
	// HeldOut is the overall held-out Brier and log-loss comparison against
	// the uncalibrated baseline.
	HeldOut PlattMetrics `json:"held_out,omitempty"`
	// Accepted is true when the fit passed the held-out gate.
	Accepted bool `json:"accepted,omitempty"`
	// DegradedSlot names the first evaluated slot whose held-out Brier or
	// log-loss degraded under a fallback fit, if any.
	DegradedSlot string `json:"degraded_slot,omitempty"`
	// RefitDrifted is true when the full-data refit drifted from the validated
	// training-split calibration (UsesP mismatch or |dA|/|dB| exceeding
	// tolerance), so Calibration fell back to trainCal.
	RefitDrifted bool `json:"refit_drifted,omitempty"`
	// Seed and HoldoutPct record the split parameters used for validation.
	Seed       uint64 `json:"seed,omitempty"`
	HoldoutPct int    `json:"holdout_pct,omitempty"`
}

// Beats reports whether f passed its held-out calibration gate.
func (f PlattFit) Beats() bool { return f.Accepted }

// NoGainReason explains why f did not pass its held-out calibration gate, or ""
// when it did.
func (f PlattFit) NoGainReason() string {
	if f.Accepted {
		return ""
	}
	if f.DegradedSlot != "" {
		return fmt.Sprintf("degraded held-out slot %s", f.DegradedSlot)
	}
	if f.HeldOut.Samples == 0 {
		return "no held-out samples"
	}
	if !(f.HeldOut.HeldOutBrier < f.HeldOut.BaselineBrier) {
		return fmt.Sprintf("held-out Brier %.4f did not beat baseline %.4f", f.HeldOut.HeldOutBrier, f.HeldOut.BaselineBrier)
	}
	if !(f.HeldOut.BrierGainLo > 0) {
		return fmt.Sprintf("held-out Brier reduction 95%% CI [%+.4f, %+.4f] does not clear 0", f.HeldOut.BrierGainLo, f.HeldOut.BrierGainHi)
	}
	if !(f.HeldOut.HeldOutLogLoss < f.HeldOut.BaselineLogLoss) {
		return fmt.Sprintf("held-out log-loss %.4f did not beat baseline %.4f", f.HeldOut.HeldOutLogLoss, f.HeldOut.BaselineLogLoss)
	}
	if !(f.HeldOut.LogLossGainLo > 0) {
		return fmt.Sprintf("held-out log-loss reduction 95%% CI [%+.4f, %+.4f] does not clear 0", f.HeldOut.LogLossGainLo, f.HeldOut.LogLossGainHi)
	}
	return "did not beat uncalibrated baseline across sparse slots"
}

// DefaultPlattRidge is the L2 pull toward the identity calibration (A 1,
// B 0 on p; B 0 without it). It only keeps the Newton system well posed
// when every p is the same; at MinPlattPostings it moves no estimate visibly.
const DefaultPlattRidge = 1e-3

const (
	// MaxPlattSlopeDrift is the maximum allowed |fullCal.A - trainCal.A|
	// between the full-data refit and the validated training-split curve.
	MaxPlattSlopeDrift = 0.5
	// MaxPlattInterceptDrift is the maximum allowed |fullCal.B - trainCal.B|
	// between the full-data refit and the validated training-split curve.
	MaxPlattInterceptDrift = 0.5

	plattMaxIter = 100
	plattTol     = 1e-10
	// minLogitSpread is the least spread of logit(p) a fit on p needs.
	minLogitSpread = 1e-6
	// plattPClamp bounds predicted probabilities away from 0 and 1 in log-loss.
	plattPClamp = 1e-6

	plattStreamOverall uint64 = 0x706c6174746273 // "plattbs"
	plattStreamSparse  uint64 = 0x706c6174747370 // "plattsp"
)

// FitPlatt fits sigmoid(A*logit(p)+B) to samples by Platt's method using default
// held-out split options (Seed 1, DefaultHoldoutPct). See FitPlattWithOptions.
func FitPlatt(backend string, samples []PlattSample, ridge float64) (PlattFit, error) {
	return FitPlattWithOptions(backend, samples, PlattOptions{Ridge: ridge, Seed: 1, HoldoutPct: DefaultHoldoutPct})
}

// FitPlattWithOptions fits sigmoid(A*logit(p)+B) to samples by Platt's method
// with A >= 0 enforced, validating the training-split fit on deterministic
// posting-level held-out splits using Brier score and log-loss. Usable samples
// from fewer than MinPlattPostings distinct postings is a NotRunError.
func FitPlattWithOptions(partName string, samples []PlattSample, opt PlattOptions) (PlattFit, error) {
	fit, _, err := fitPlattCore(partName, samples, opt, false)
	return fit, err
}

// FitPlattFallback fits a backend-level triage fallback curve on pooled triage
// samples and validates it on deterministic posting-level held-out splits. It
// accepts the curve only when it beats the uncalibrated baseline on held-out
// Brier score and log-loss, degrades no evaluated slot, and (when SparseSlots
// has held-out samples) beats the baseline across those sparse slots.
func FitPlattFallback(backend string, samples []PlattSample, opt PlattOptions) (PlattFit, map[string]PlattMetrics, error) {
	return fitPlattCore(backend, samples, opt, true)
}

func fitPlattCore(name string, samples []PlattSample, opt PlattOptions, checkSlots bool) (PlattFit, map[string]PlattMetrics, error) {
	opt, err := opt.withDefaults()
	if err != nil {
		return PlattFit{}, nil, err
	}
	part := "platt " + name

	// Split distinct postings BEFORE calling plattData so usesP and usable
	// filtering depend strictly on trainSamples (no held-out leakage).
	var rawTrain, rawTest []PlattSample
	for _, s := range samples {
		if heldOut(string(s.Key), opt.Seed, opt.HoldoutPct) {
			rawTest = append(rawTest, s)
		} else {
			rawTrain = append(rawTrain, s)
		}
	}

	trainSamples, trainXs, trainYs, trainUsesP, trainPostings := plattData(rawTrain)
	testSamples, _, testYs, testPostings := preparePlattSamples(rawTest, trainUsesP)
	totalN := len(trainSamples) + len(testSamples)
	totalPostings := trainPostings + testPostings
	fit := PlattFit{
		N:             totalN,
		Unused:        len(samples) - totalN,
		Postings:      totalPostings,
		TrainSamples:  len(trainSamples),
		TrainPostings: trainPostings,
		Seed:          opt.Seed,
		HoldoutPct:    opt.HoldoutPct,
	}
	if err := needAtLeast(part, "judged postings", totalPostings, MinPlattPostings); err != nil {
		return fit, nil, err
	}
	pos := 0
	for _, y := range trainYs {
		if y {
			pos++
		}
	}
	for _, y := range testYs {
		if y {
			pos++
		}
	}
	fit.Correct = pos
	if len(trainSamples) == 0 || len(testSamples) == 0 {
		return fit, nil, &NotRunError{Part: part, Why: "no training or held-out samples after split"}
	}

	trainCal, err := fitPlattOnPrepared(part+" (train)", trainXs, trainYs, trainUsesP, opt.Ridge)
	if err != nil {
		return fit, nil, err
	}
	fit.HeldOut = evalPlattMetrics(testSamples, trainCal, opt.AnsweredConf, opt.Seed, plattStreamOverall)

	var slotMetrics map[string]PlattMetrics
	if checkSlots {
		bySlot := map[string][]PlattSample{}
		var sparseTest []PlattSample
		for _, s := range testSamples {
			if s.Slot != "" {
				bySlot[s.Slot] = append(bySlot[s.Slot], s)
				if opt.SparseSlots[s.Slot] {
					sparseTest = append(sparseTest, s)
				}
			}
		}
		if len(bySlot) > 0 {
			slotMetrics = make(map[string]PlattMetrics, len(bySlot))
			for _, sl := range slices.Sorted(maps.Keys(bySlot)) {
				m := evalPlattMetrics(bySlot[sl], trainCal, opt.AnsweredConf, opt.Seed, plattSlotStream(sl))
				slotMetrics[sl] = m
				if !m.NonDegrading() && fit.DegradedSlot == "" {
					fit.DegradedSlot = sl
				}
			}
		}
		accepted := fit.HeldOut.Beats() && fit.DegradedSlot == ""
		if accepted && len(sparseTest) > 0 {
			accepted = evalPlattMetrics(sparseTest, trainCal, opt.AnsweredConf, opt.Seed, plattStreamSparse).Beats()
		}
		fit.Accepted = accepted
	} else {
		fit.Accepted = fit.HeldOut.Beats()
	}

	fullCal, err := fitPlattCalibration(part, samples, opt.Ridge)
	if err != nil || plattCalDrifted(trainCal, fullCal) {
		fit.RefitDrifted = true
		fit.Calibration = trainCal
		return fit, slotMetrics, nil
	}
	fit.Calibration = fullCal
	return fit, slotMetrics, nil
}

func plattCalDrifted(trainCal, fullCal jobinsight.Calibration) bool {
	if trainCal.UsesP != fullCal.UsesP {
		return true
	}
	if math.Abs(fullCal.A-trainCal.A) > MaxPlattSlopeDrift {
		return true
	}
	if math.Abs(fullCal.B-trainCal.B) > MaxPlattInterceptDrift {
		return true
	}
	return false
}

func plattSlotStream(slot string) uint64 {
	h := fnv.New64a()
	h.Write([]byte("platt-slot:"))
	h.Write([]byte(slot))
	return h.Sum64()
}

func fitPlattCalibration(part string, samples []PlattSample, ridge float64) (jobinsight.Calibration, error) {
	_, xs, ys, usesP, _ := plattData(samples)
	return fitPlattOnPrepared(part, xs, ys, usesP, ridge)
}

func fitPlattOnPrepared(part string, xs []float64, ys []bool, usesP bool, ridge float64) (jobinsight.Calibration, error) {
	pos := 0
	for _, y := range ys {
		if y {
			pos++
		}
	}
	hi, lo := float64(pos+1)/float64(pos+2), 1/float64(len(ys)-pos+2)
	t := make([]float64, len(ys))
	for i, y := range ys {
		t[i] = lo
		if y {
			t[i] = hi
		}
	}
	a0, b0 := 0.0, 0.0
	if usesP {
		a0 = 1
	}
	a, b := plattNewton(xs, t, usesP, ridge, a0, b0)
	cal := jobinsight.Calibration{A: a, B: b, UsesP: usesP}
	if !cal.Valid() {
		return cal, fmt.Errorf("rankfit: %s ran away (A %v, B %v)", part, a, b)
	}
	return cal, nil
}

func evalPlattMetrics(test []PlattSample, cal jobinsight.Calibration, answeredConf float64, seed, stream uint64) PlattMetrics {
	if len(test) == 0 {
		return PlattMetrics{}
	}
	type postingLoss struct {
		n         int
		brierDiff float64 // baseline - cal (positive = reduction)
		llDiff    float64 // baseline - cal (positive = reduction)
	}
	byKey := make(map[posting.Key]*postingLoss, len(test))
	var brierCal, brierBase, llCal, llBase float64
	for _, s := range test {
		y := 0.0
		if s.Correct {
			y = 1.0
		}
		baseP := answeredConf
		if s.HasP && s.P >= 0 && s.P <= 1 {
			baseP = s.P
		}
		calP, ok := cal.Conf(s.P, s.HasP)
		if !ok {
			calP = baseP
		}
		dCal, dBase := calP-y, baseP-y
		bc, bb := dCal*dCal, dBase*dBase
		lc, lb := binaryLogLoss(calP, y), binaryLogLoss(baseP, y)
		brierCal += bc
		brierBase += bb
		llCal += lc
		llBase += lb
		pl := byKey[s.Key]
		if pl == nil {
			pl = &postingLoss{}
			byKey[s.Key] = pl
		}
		pl.n++
		pl.brierDiff += bb - bc
		pl.llDiff += lb - lc
	}
	keys := slices.Sorted(maps.Keys(byKey))
	k := len(keys)
	perPosting := make([]postingLoss, k)
	for i, key := range keys {
		perPosting[i] = *byKey[key]
	}

	rng := rand.New(rand.NewPCG(seed, stream))
	brierGains := make([]float64, BootstrapResamples)
	llGains := make([]float64, BootstrapResamples)
	for r := range BootstrapResamples {
		var cnt int
		var bd, ld float64
		for range k {
			p := perPosting[rng.IntN(k)]
			cnt += p.n
			bd += p.brierDiff
			ld += p.llDiff
		}
		if cnt > 0 {
			brierGains[r] = bd / float64(cnt)
			llGains[r] = ld / float64(cnt)
		}
	}
	slices.Sort(brierGains)
	slices.Sort(llGains)
	cut := int(gainAlpha * BootstrapResamples)

	n := float64(len(test))
	return PlattMetrics{
		Samples:         len(test),
		Postings:        k,
		HeldOutBrier:    brierCal / n,
		BaselineBrier:   brierBase / n,
		HeldOutLogLoss:  llCal / n,
		BaselineLogLoss: llBase / n,
		BrierGainLo:     brierGains[cut],
		BrierGainHi:     brierGains[BootstrapResamples-1-cut],
		LogLossGainLo:   llGains[cut],
		LogLossGainHi:   llGains[BootstrapResamples-1-cut],
		Resamples:       BootstrapResamples,
	}
}

// PlattHeldOutDiffs returns the per-held-out-sample baseline minus calibrated
// Brier and binary log-loss improvements using the exact same posting-level
// train/test split and fit as FitPlattWithOptions.
func PlattHeldOutDiffs(part string, samples []PlattSample, opt PlattOptions) (brierDiffs, logLossDiffs []float64, err error) {
	opt, err = opt.withDefaults()
	if err != nil {
		return nil, nil, err
	}
	usable, _, _, _, _ := plattData(samples)
	var trainSamples, testSamples []PlattSample
	for _, s := range usable {
		if heldOut(string(s.Key), opt.Seed, opt.HoldoutPct) {
			testSamples = append(testSamples, s)
		} else {
			trainSamples = append(trainSamples, s)
		}
	}
	if len(trainSamples) == 0 || len(testSamples) == 0 {
		return nil, nil, &NotRunError{Part: part, Why: "no training or held-out samples after split"}
	}
	trainCal, err := fitPlattCalibration(part+" (train)", trainSamples, opt.Ridge)
	if err != nil {
		return nil, nil, err
	}
	brierDiffs = make([]float64, 0, len(testSamples))
	logLossDiffs = make([]float64, 0, len(testSamples))
	for _, s := range testSamples {
		y := 0.0
		if s.Correct {
			y = 1.0
		}
		baseP := opt.AnsweredConf
		if s.HasP && s.P >= 0 && s.P <= 1 {
			baseP = s.P
		}
		calP, ok := trainCal.Conf(s.P, s.HasP)
		if !ok {
			calP = baseP
		}
		dCal, dBase := calP-y, baseP-y
		brierDiffs = append(brierDiffs, dBase*dBase-dCal*dCal)
		logLossDiffs = append(logLossDiffs, binaryLogLoss(baseP, y)-binaryLogLoss(calP, y))
	}
	return brierDiffs, logLossDiffs, nil
}

func binaryLogLoss(p, y float64) float64 {
	q := min(max(p, plattPClamp), 1-plattPClamp)
	if y >= 0.5 {
		return -math.Log(q)
	}
	return -math.Log(1 - q)
}

// PlattUsable is how many distinct postings the samples FitPlatt would fit
// come from: what its threshold is counted on.
func PlattUsable(samples []PlattSample) int {
	_, _, _, _, n := plattData(samples)
	return n
}

// plattData picks the samples a fit uses and their logit(p) (0 when the fit
// is on the intercept alone). The fit is on p when most samples carry a valid
// one and those p are not all alike; the rest are then left out. When every
// usable p is the same, the slope cannot be told from the intercept (only
// the ridge would pick it), so the fit is the intercept alone. A p outside
// 0..1 or NaN is never used.
func plattData(samples []PlattSample) (usable []PlattSample, xs []float64, ys []bool, usesP bool, postings int) {
	validP := func(s PlattSample) bool { return s.HasP && s.P >= 0 && s.P <= 1 }
	withP := 0
	for _, s := range samples {
		if validP(s) {
			withP++
		}
	}
	usesP = withP*2 > len(samples)
	if usesP {
		lo, hi := math.Inf(1), math.Inf(-1)
		for _, s := range samples {
			if validP(s) {
				q := min(max(s.P, 1e-6), 1-1e-6)
				x := math.Log(q / (1 - q))
				lo, hi = min(lo, x), max(hi, x)
			}
		}
		usesP = hi-lo > minLogitSpread
	}
	usable, xs, ys, postings = preparePlattSamples(samples, usesP)
	return usable, xs, ys, usesP, postings
}

// preparePlattSamples filters samples and computes their logit features for a
// fixed usesP decision (so held-out samples are filtered using the training
// split's usesP without leaking test-set P availability or spread).
func preparePlattSamples(samples []PlattSample, usesP bool) (usable []PlattSample, xs []float64, ys []bool, postings int) {
	validP := func(s PlattSample) bool { return s.HasP && s.P >= 0 && s.P <= 1 }
	seen := map[posting.Key]bool{}
	for _, s := range samples {
		switch {
		case usesP && !validP(s), !usesP && s.HasP && !validP(s):
			continue
		case usesP:
			q := min(max(s.P, 1e-6), 1-1e-6)
			xs = append(xs, math.Log(q/(1-q)))
		default:
			xs = append(xs, 0)
		}
		usable = append(usable, s)
		ys = append(ys, s.Correct)
		seen[s.Key] = true
	}
	return usable, xs, ys, len(seen)
}

// plattObjective is the cross-entropy of sigmoid(a*x+b) against t plus the
// ridge toward (a0, b0).
func plattObjective(xs, t []float64, a, b, ridge, a0, b0 float64) float64 {
	sum := 0.0
	for i, x := range xs {
		f := a*x + b
		sum += t[i]*softplus(-f) + (1-t[i])*softplus(f)
	}
	return sum + ridge/2*((a-a0)*(a-a0)+(b-b0)*(b-b0))
}

func plattNewton(xs, t []float64, usesP bool, ridge, a0, b0 float64) (a, b float64) {
	a, b = plattNewtonUnconstrained(xs, t, usesP, ridge, a0, b0)
	if usesP && a < 0 {
		// The regularized cross-entropy is strictly convex, so when the
		// unconstrained minimizer has a < 0, the constrained minimizer over
		// a >= 0 lies on the boundary a = 0.
		_, b = plattNewtonUnconstrained(xs, t, false, ridge, 0, b0)
		return 0, b
	}
	if a < 0 {
		a = 0
	}
	return a, b
}

func plattNewtonUnconstrained(xs, t []float64, usesP bool, ridge, a0, b0 float64) (a, b float64) {
	a, b = a0, b0
	obj := plattObjective(xs, t, a, b, ridge, a0, b0)
	for range plattMaxIter {
		var ga, gb, haa, hab, hbb float64
		for i, x := range xs {
			p := sigmoid(a*x + b)
			d, w := p-t[i], p*(1-p)
			ga += d * x
			gb += d
			haa += w * x * x
			hab += w * x
			hbb += w
		}
		ga += ridge * (a - a0)
		gb += ridge * (b - b0)
		// 1e-12 keeps the system solvable when every x is equal and ridge is 0.
		haa += ridge + 1e-12
		hbb += ridge + 1e-12
		var da, db float64
		if usesP {
			det := haa*hbb - hab*hab
			da = (hbb*ga - hab*gb) / det
			db = (haa*gb - hab*ga) / det
		} else {
			db = gb / hbb
		}
		if math.Max(math.Abs(ga), math.Abs(gb)) < plattTol || !(math.Abs(da)+math.Abs(db) > 0) {
			return a, b
		}
		step := 1.0
		for ; step > 1e-12; step /= 2 {
			na, nb := a-step*da, b-step*db
			if no := plattObjective(xs, t, na, nb, ridge, a0, b0); no <= obj-1e-4*step*(ga*da+gb*db) {
				a, b, obj = na, nb, no
				break
			}
		}
		if step <= 1e-12 {
			return a, b
		}
	}
	return a, b
}

// sigmoid is 1/(1+e^-z), computed without overflow.
func sigmoid(z float64) float64 {
	if z >= 0 {
		return 1 / (1 + math.Exp(-z))
	}
	e := math.Exp(z)
	return e / (1 + e)
}

// softplusSigmoid is softplus(z) and sigmoid(z) from one exponential: both
// are built from e = exp(-|z|), so the pair loop pays for it once. Each
// result is bit-identical to the separate function's.
func softplusSigmoid(z float64) (sp, sg float64) {
	e := math.Exp(-math.Abs(z))
	sp = max(z, 0) + math.Log1p(e)
	if z >= 0 {
		return sp, 1 / (1 + e)
	}
	return sp, e / (1 + e)
}

// softplus is log(1+e^z), computed without overflow.
func softplus(z float64) float64 {
	return max(z, 0) + math.Log1p(math.Exp(-math.Abs(z)))
}
