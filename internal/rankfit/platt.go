package rankfit

import (
	"fmt"
	"math"

	"github.com/bharathvbcr/Vani/internal/jobinsight"
	"github.com/bharathvbcr/Vani/internal/posting"
)

// PlattSample is one backend reading of one slot set against the human label
// for that slot: Correct when the backend's answer was the label.
type PlattSample struct {
	// Key is the labelled posting; the threshold counts postings, not slots.
	Key     posting.Key
	P       float64
	HasP    bool
	Correct bool
}

// PlattOptions tune FitPlatt.
type PlattOptions struct {
	// Ridge is the L2 pull toward the identity calibration (A 1, B 0 on p; B 0
	// without it). Negative or non-finite means DefaultPlattRidge.
	Ridge float64
	// Seed drives the deterministic posting-level held-out split.
	Seed uint64
	// HoldoutPct is the percent (1-90) of postings held out for validation;
	// 0 means DefaultHoldoutPct.
	HoldoutPct int
}

// DefaultPlattOptions returns PlattOptions with DefaultPlattRidge and
// DefaultHoldoutPct.
func DefaultPlattOptions() PlattOptions {
	return PlattOptions{Ridge: DefaultPlattRidge, HoldoutPct: DefaultHoldoutPct}
}

// PlattFit is one (backend, slot)'s calibration and what it rests on.
type PlattFit struct {
	Calibration jobinsight.Calibration `json:"calibration"`
	// N is the total usable samples (train + held-out), Correct how many of
	// them were right, Postings the distinct postings they came from.
	N        int `json:"n"`
	Correct  int `json:"correct"`
	Postings int `json:"postings"`
	// TrainN is the samples fitted on the training split; HeldOutN and
	// HeldOutPostings are the samples and distinct postings held out for
	// validation.
	TrainN          int `json:"train_n"`
	HeldOutN        int `json:"held_out_n"`
	HeldOutPostings int `json:"held_out_postings"`
	// Held-out calibration metrics against the uncalibrated baseline (raw p
	// when fitted on p, else DefaultWeights().AnsweredConf).
	Brier       float64 `json:"brier"`
	BaseBrier   float64 `json:"base_brier"`
	LogLoss     float64 `json:"log_loss"`
	BaseLogLoss float64 `json:"base_log_loss"`
	Seed        uint64  `json:"seed"`
	HoldoutPct  int     `json:"holdout_pct"`
	// Unused counts samples left out: those without p (or with an invalid
	// one) when the fit is on p, and those with an invalid p otherwise.
	Unused int `json:"unused,omitempty"`
	// Refused names why the fit failed the held-out gate; empty when it passed.
	Refused string `json:"refused,omitempty"`
}

// PlattRefusal records why one (backend, slot) pair was not calibrated in Report.
type PlattRefusal struct {
	N               int     `json:"n"`
	Postings        int     `json:"postings"`
	Reason          string  `json:"reason"`
	Brier           float64 `json:"brier,omitempty"`
	BaseBrier       float64 `json:"base_brier,omitempty"`
	LogLoss         float64 `json:"log_loss,omitempty"`
	BaseLogLoss     float64 `json:"base_log_loss,omitempty"`
	HeldOutN        int     `json:"held_out_n,omitempty"`
	HeldOutPostings int     `json:"held_out_postings,omitempty"`
}

// Beats reports whether f strictly improves on the uncalibrated baseline on
// both held-out Brier score and held-out log-loss.
func (f PlattFit) Beats() bool { return f.NoGainReason() == "" }

// NoGainReason says why f did not pass the held-out gate, or "" when it did.
func (f PlattFit) NoGainReason() string {
	if f.HeldOutN == 0 {
		return "no held-out samples"
	}
	if !f.Calibration.Valid() {
		return "calibration is invalid"
	}
	brierOK := f.Brier < f.BaseBrier
	logLossOK := f.LogLoss < f.BaseLogLoss
	switch {
	case !brierOK && !logLossOK:
		return fmt.Sprintf("held-out Brier %.4f >= baseline %.4f and log-loss %.4f >= baseline %.4f", f.Brier, f.BaseBrier, f.LogLoss, f.BaseLogLoss)
	case !brierOK:
		return fmt.Sprintf("held-out Brier %.4f >= baseline %.4f", f.Brier, f.BaseBrier)
	case !logLossOK:
		return fmt.Sprintf("held-out log-loss %.4f >= baseline %.4f", f.LogLoss, f.BaseLogLoss)
	}
	return ""
}

// DefaultPlattRidge is the L2 pull toward the identity calibration (A 1,
// B 0 on p; B 0 without it). It only keeps the Newton system well posed
// when every p is the same; at MinPlattPostings it moves no estimate visibly.
const DefaultPlattRidge = 1e-3

const (
	plattMaxIter = 100
	plattTol     = 1e-10
	// minLogitSpread is the least spread of logit(p) a fit on p needs.
	minLogitSpread = 1e-6
	// plattPClamp keeps logit(p) and log-loss finite for p of 0 or 1.
	plattPClamp = 1e-6
)

// FitPlatt fits sigmoid(A*logit(p)+B) to samples by Platt's method on a
// deterministic posting-level training split and validates it on the held-out
// split. Targets are smoothed to (N+ +1)/(N+ +2) and 1/(N- +2), so a backend
// that is always right (or always wrong) still gets a finite, bounded
// calibration; Newton's method with a backtracking line search makes the fit
// deterministic. Slope A is constrained to A >= 0 (falling back to intercept-
// only A = 0 when the unconstrained slope is negative). Usable samples from
// fewer than MinPlattPostings distinct postings, an empty split, or a curve
// that does not improve on the uncalibrated baseline on both held-out Brier
// score and held-out log-loss is refused with a NotRunError.
func FitPlatt(part string, samples []PlattSample, opt PlattOptions) (PlattFit, error) {
	if !(opt.Ridge >= 0) || math.IsInf(opt.Ridge, 0) {
		opt.Ridge = DefaultPlattRidge
	}
	if opt.HoldoutPct == 0 {
		opt.HoldoutPct = DefaultHoldoutPct
	}
	if opt.HoldoutPct < 1 || opt.HoldoutPct > 90 {
		return PlattFit{}, fmt.Errorf("rankfit: holdout %d%% must be within 1..90", opt.HoldoutPct)
	}
	partName := "platt " + part
	usable, usesP, postings := plattData(samples)
	fit := PlattFit{
		N:          len(usable),
		Unused:     len(samples) - len(usable),
		Postings:   postings,
		Seed:       opt.Seed,
		HoldoutPct: opt.HoldoutPct,
	}
	for _, s := range usable {
		if s.Correct {
			fit.Correct++
		}
	}
	if err := needAtLeast(partName, "judged postings", postings, MinPlattPostings); err != nil {
		return fit, err
	}

	var train, held []PlattSample
	heldKeys := map[posting.Key]bool{}
	for _, s := range usable {
		if heldOut(string(s.Key), opt.Seed, opt.HoldoutPct) {
			held = append(held, s)
			heldKeys[s.Key] = true
		} else {
			train = append(train, s)
		}
	}
	fit.TrainN = len(train)
	fit.HeldOutN = len(held)
	fit.HeldOutPostings = len(heldKeys)
	if len(train) == 0 || len(held) == 0 {
		why := fmt.Sprintf("held-out split left %d training and %d held-out samples", len(train), len(held))
		fit.Refused = why
		return fit, &NotRunError{Part: partName, Why: why}
	}

	trainUsesP := usesP
	if trainUsesP {
		lo, hi := math.Inf(1), math.Inf(-1)
		for _, s := range train {
			x := plattLogit(s.P)
			lo, hi = min(lo, x), max(hi, x)
		}
		trainUsesP = hi-lo > minLogitSpread
	}

	trainXs := make([]float64, len(train))
	trainPos := 0
	for i, s := range train {
		if trainUsesP {
			trainXs[i] = plattLogit(s.P)
		}
		if s.Correct {
			trainPos++
		}
	}
	hi, lo := float64(trainPos+1)/float64(trainPos+2), 1/float64(len(train)-trainPos+2)
	t := make([]float64, len(train))
	for i, s := range train {
		t[i] = lo
		if s.Correct {
			t[i] = hi
		}
	}
	a0, b0 := 0.0, 0.0
	if trainUsesP {
		a0 = 1
	}
	a, b := plattNewton(trainXs, t, trainUsesP, opt.Ridge, a0, b0)
	calUsesP := trainUsesP && a > 0
	fit.Calibration = jobinsight.Calibration{A: a, B: b, UsesP: calUsesP}
	if !fit.Calibration.Valid() {
		return fit, fmt.Errorf("rankfit: %s ran away (A %v, B %v)", partName, a, b)
	}

	baseDefault := jobinsight.DefaultWeights().AnsweredConf
	var brier, baseBrier, logLoss, baseLogLoss float64
	for _, s := range held {
		y := 0.0
		if s.Correct {
			y = 1
		}
		qCal, ok := fit.Calibration.Conf(s.P, s.HasP)
		if !ok {
			return fit, fmt.Errorf("rankfit: %s could not score held-out sample", partName)
		}
		qBase := baseDefault
		if s.HasP && s.P >= 0 && s.P <= 1 {
			qBase = s.P
		}
		brier += (qCal - y) * (qCal - y)
		baseBrier += (qBase - y) * (qBase - y)
		logLoss += binaryLogLoss(qCal, y)
		baseLogLoss += binaryLogLoss(qBase, y)
	}
	invN := 1 / float64(len(held))
	fit.Brier = brier * invN
	fit.BaseBrier = baseBrier * invN
	fit.LogLoss = logLoss * invN
	fit.BaseLogLoss = baseLogLoss * invN

	if reason := fit.NoGainReason(); reason != "" {
		fit.Refused = reason
		return fit, &NotRunError{Part: partName, Why: reason}
	}
	return fit, nil
}

func plattLogit(p float64) float64 {
	q := min(max(p, plattPClamp), 1-plattPClamp)
	return math.Log(q / (1 - q))
}

func binaryLogLoss(p, y float64) float64 {
	q := min(max(p, plattPClamp), 1-plattPClamp)
	return -(y*math.Log(q) + (1-y)*math.Log(1-q))
}

// PlattUsable is how many distinct postings the samples FitPlatt would fit
// come from: what its threshold is counted on.
func PlattUsable(samples []PlattSample) int {
	_, _, n := plattData(samples)
	return n
}

// plattData picks the samples a fit uses and whether the fit is on logit(p).
// The fit is on p when most samples carry a valid one and those p are not all
// alike; the rest are then left out. When every usable p is the same, the slope
// cannot be told from the intercept (only the ridge would pick it), so the fit
// is the intercept alone. A p outside 0..1 or NaN is never used.
func plattData(samples []PlattSample) (usable []PlattSample, usesP bool, postings int) {
	validP := func(s PlattSample) bool { return s.HasP && s.P >= 0 && s.P <= 1 }
	withP := 0
	for _, s := range samples {
		if validP(s) {
			withP++
		}
	}
	usesP = withP*2 > len(samples)
	seen := map[posting.Key]bool{}
	if usesP {
		lo, hi := math.Inf(1), math.Inf(-1)
		for _, s := range samples {
			if validP(s) {
				x := plattLogit(s.P)
				lo, hi = min(lo, x), max(hi, x)
			}
		}
		usesP = hi-lo > minLogitSpread
	}
	for _, s := range samples {
		if (usesP && !validP(s)) || (!usesP && s.HasP && !validP(s)) {
			continue
		}
		usable = append(usable, s)
		seen[s.Key] = true
	}
	return usable, usesP, len(seen)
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
			break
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
			break
		}
	}
	// Enforce non-negative slope A >= 0: since the objective is convex, when
	// the unconstrained optimum has A < 0, the constrained optimum over A >= 0
	// lies on the boundary A = 0 (intercept-only).
	if usesP && a < 0 {
		_, b = plattNewton(xs, t, false, ridge, 0, 0)
		return 0, b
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
