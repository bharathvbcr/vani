package jobinsight

import (
	"math"
	"strconv"
	"testing"
	"time"

	"github.com/bharathvbcr/Vani/internal/ledger"
)

// escAnn is a record's annotations for one slot the primary (Liquid D) read at p
// and a shadow reading was recorded beside: shadow value sv, its reading and the
// backend that gave it.
func escAnn(slot, primary string, p float64, sv, sreading, sbackend string) map[string]string {
	pre := ledger.AnnTriagePrefix + slot
	a := map[string]string{
		pre:                                       primary,
		pre + ledger.AnnTriageSuffixReading:       "answered",
		pre + ledger.AnnTriageSuffixBackend:       "d1-ultra",
		pre + ledger.AnnTriageSuffixP:             strconv.FormatFloat(p, 'f', 4, 64),
		pre + ledger.AnnTriageSuffixShadow:        sv,
		pre + ledger.AnnTriageSuffixShadowReading: sreading,
		pre + ledger.AnnTriageSuffixShadowBackend: sbackend,
	}
	if sv != "" && sv != primary {
		a[pre+ledger.AnnTriageSuffixDisagree] = "true"
	}
	return a
}

func escCtx(belowP float64) RankContext {
	return RankContext{Now: inT0, EscalateBelowP: belowP}
}

func escRec(ann map[string]string) ledger.Record { return rec("gh:a:1", "Acme", time.Hour, ann) }

// Where the primary was under the threshold and the escalation answered with a
// listed option, the fit the ranking reads is the escalation's: its value, backend
// "escalate", and the confidence of an answered reading with no p (AnsweredConf).
func TestRankingTakesTheEscalationsFitUnderTheThreshold(t *testing.T) {
	r := escRec(escAnn("role_fit", "mismatch_domain", 0.30, "strong_fit", "answered", ShadowEscalate))
	got := InputsFor(r, escCtx(0.5)).RoleFit
	want := Slot{Value: "strong_fit", Answered: true, Backend: ShadowEscalate, ShadowBackend: ShadowEscalate}
	if got != want {
		t.Fatalf("ranking slot %+v, want %+v", got, want)
	}
	res := escCtx(0.5).ScoreOf(r)
	f := factorOf(t, res, "fit")
	if f.Backend != ShadowEscalate || f.Reading != "strong_fit" || !f.Known || f.Conf != DefaultWeights().AnsweredConf || f.Value != fitBase["strong_fit"] {
		t.Fatalf("fit factor %+v does not say it rests on the escalation's strong_fit", f)
	}
	if g := factorOf(t, res, "gate"); g.Value != 1 {
		t.Fatalf("the primary's doubtful mismatch still gates: %+v", g)
	}
	before := escCtx(0).ScoreOf(r)
	if res.Score <= before.Score {
		t.Fatalf("the escalated fit did not lift the order: %.2f against the primary's %.2f", res.Score, before.Score)
	}
	if f := factorOf(t, before, "fit"); f.Backend != "" || f.Reading != "" {
		t.Fatalf("a primary fit names a backend: %+v", f)
	}
}

// A primary at or above the threshold is not touched, whatever a shadow says.
func TestRankingKeepsAConfidentPrimary(t *testing.T) {
	for _, p := range []float64{0.5, 0.51, 0.95, 1} {
		r := escRec(escAnn("role_fit", "mismatch_domain", p, "strong_fit", "answered", ShadowEscalate))
		got := InputsFor(r, escCtx(0.5)).RoleFit
		if got.Value != "mismatch_domain" || got.Backend != "d1-ultra" || !got.HasP || got.P != p {
			t.Errorf("p=%v: ranking slot %+v, want the primary's reading", p, got)
		}
	}
}

// Anything short of an answered, listed escalation reading leaves the primary's.
func TestRankingIgnoresAnUnusableEscalation(t *testing.T) {
	good := func() map[string]string {
		return escAnn("role_fit", "mismatch_domain", 0.3, "strong_fit", "answered", ShadowEscalate)
	}
	pre := ledger.AnnTriagePrefix + "role_fit"
	for name, mutate := range map[string]func(map[string]string){
		"unavailable":         func(a map[string]string) { a[pre+ledger.AnnTriageSuffixShadowReading] = "unavailable" },
		"failed":              func(a map[string]string) { a[pre+ledger.AnnTriageSuffixShadowReading] = "failed" },
		"reading missing":     func(a map[string]string) { delete(a, pre+ledger.AnnTriageSuffixShadowReading) },
		"unlisted value":      func(a map[string]string) { a[pre+ledger.AnnTriageSuffixShadow] = "excellent_fit" },
		"another slots value": func(a map[string]string) { a[pre+ledger.AnnTriageSuffixShadow] = "remote" },
		"empty value":         func(a map[string]string) { a[pre+ledger.AnnTriageSuffixShadow] = "" },
		"padded garbage":      func(a map[string]string) { a[pre+ledger.AnnTriageSuffixShadow] = " strong_fit; drop" },
		"value missing":       func(a map[string]string) { delete(a, pre+ledger.AnnTriageSuffixShadow) },
		"another shadow":      func(a map[string]string) { a[pre+ledger.AnnTriageSuffixShadowBackend] = "lappi" },
		"no shadow backend":   func(a map[string]string) { delete(a, pre+ledger.AnnTriageSuffixShadowBackend) },
		"primary has no p":    func(a map[string]string) { delete(a, pre+ledger.AnnTriageSuffixP) },
		"primary p is NaN":    func(a map[string]string) { a[pre+ledger.AnnTriageSuffixP] = "NaN" },
		"primary p garbage":   func(a map[string]string) { a[pre+ledger.AnnTriageSuffixP] = "low" },
		"primary unanswered":  func(a map[string]string) { a[pre+ledger.AnnTriageSuffixReading] = "unavailable" },
	} {
		t.Run(name, func(t *testing.T) {
			a := good()
			mutate(a)
			got, want := InputsFor(escRec(a), escCtx(0.5)).RoleFit, InputsFor(escRec(a), escCtx(0)).RoleFit
			if got != want || got.Backend == ShadowEscalate {
				t.Fatalf("ranking slot %+v, want the primary's %+v", got, want)
			}
		})
	}
	// A threshold that is not a probability switches the promotion off.
	for _, b := range []float64{0, -0.5, math.NaN(), math.Inf(-1)} {
		if got := InputsFor(escRec(good()), escCtx(b)).RoleFit; got.Value != "mismatch_domain" {
			t.Errorf("below_p %v: ranking slot %+v, want the primary's", b, got)
		}
	}
}

// A confident mismatch from the escalation tier still gates (Mismatch x its
// confidence); a mismatch from an unsure primary that the tier overturns no
// longer does.
func TestEscalatedMismatchGatesAndOverturnedOneDoesNot(t *testing.T) {
	w := DefaultWeights()
	confirmed := escRec(escAnn("role_fit", "strong_fit", 0.3, "mismatch_domain", "answered", ShadowEscalate))
	res := escCtx(0.5).ScoreWith(confirmed, w)
	wantGate := 1 - w.Mismatch*w.AnsweredConf
	if g := factorOf(t, res, "gate"); math.Abs(g.Value-wantGate) > 1e-9 {
		t.Fatalf("gate %v, want %v for a mismatch the escalation read", g.Value, wantGate)
	}
	if g := factorOf(t, escCtx(0).ScoreWith(confirmed, w), "gate"); g.Value != 1 {
		t.Fatalf("control: the primary's strong_fit gates %v", g.Value)
	}

	overturned := escRec(escAnn("role_fit", "mismatch_domain", 0.3, "strong_fit", "answered", ShadowEscalate))
	if g := factorOf(t, escCtx(0.5).ScoreWith(overturned, w), "gate"); g.Value != 1 {
		t.Fatalf("an overturned doubtful mismatch still gates: %v", g.Value)
	}
	if g := factorOf(t, escCtx(0).ScoreWith(overturned, w), "gate"); g.Value >= 1 {
		t.Fatalf("control: the primary's mismatch should gate today, got %v", g.Value)
	}
}

// A kept-by penalty keys on the reading the ranking uses: the escalation's value
// when it took the slot, so a reading the better model overturned is not
// penalised and one it found is.
func TestPenaltyKeysOnTheRankedReading(t *testing.T) {
	rules := []DropRule{{Slot: "work_mode", Values: []string{"onsite"}}}
	w := DefaultWeights()
	c := escCtx(0.5)
	c.DropRules = rules

	overturned := escRec(escAnn("work_mode", "onsite", 0.3, "remote", "answered", ShadowEscalate))
	if in := InputsFor(overturned, c); len(in.Penalties) != 0 {
		t.Fatalf("penalised a reading the escalation overturned: %+v", in.Penalties)
	}
	if in := InputsFor(overturned, RankContext{Now: inT0, DropRules: rules}); len(in.Penalties) != 1 {
		t.Fatalf("control: the primary's onsite should be penalised today: %+v", in.Penalties)
	}

	found := escRec(escAnn("work_mode", "remote", 0.3, "onsite", "answered", ShadowEscalate))
	in := InputsFor(found, c)
	if len(in.Penalties) != 1 || in.Penalties[0].Slot.Value != "onsite" || in.Penalties[0].Slot.Backend != ShadowEscalate {
		t.Fatalf("penalties %+v, want one on the escalation's onsite", in.Penalties)
	}
	if g := factorOf(t, ScoreWith(in, w), "gate").Value; math.Abs(g-(1-w.PenaltyStrength*w.AnsweredConf)) > 1e-9 {
		t.Fatalf("gate %v, want the penalty at the escalation's confidence", g)
	}

	// Above the threshold the primary's onsite stands.
	sure := escRec(escAnn("work_mode", "onsite", 0.8, "remote", "answered", ShadowEscalate))
	if in := InputsFor(sure, c); len(in.Penalties) != 1 || in.Penalties[0].Slot.Value != "onsite" {
		t.Fatalf("a confident primary was overridden: %+v", in.Penalties)
	}
	// A mismatch penalty and the mismatch fit are one reading, penalised once.
	mm := escRec(escAnn("role_fit", "partial_fit", 0.3, "mismatch_domain", "answered", ShadowEscalate))
	c.DropRules = []DropRule{{Slot: "role_fit", Values: []string{"mismatch_domain"}}}
	res := c.ScoreWith(mm, w)
	if g := factorOf(t, res, "gate").Value; math.Abs(g-(1-w.Mismatch*w.AnsweredConf)) > 1e-9 {
		t.Fatalf("gate %v: the escalated mismatch was penalised twice", g)
	}
}

// ScoreWith is RankContext.ScoreOf over explicit weights, for the tests above.
func (c RankContext) ScoreWith(r ledger.Record, w Weights) Result {
	return ScoreWith(InputsFor(r, c), w)
}

// A future rank weights file can calibrate the escalation tier by its name.
func TestEscalationReadingIsCalibratableByName(t *testing.T) {
	r := escRec(escAnn("role_fit", "mismatch_domain", 0.3, "strong_fit", "answered", ShadowEscalate))
	w := DefaultWeights()
	w.Calibration = map[string]Calibration{ShadowEscalate: {A: 0, B: 2, UsesP: false}}
	f := factorOf(t, escCtx(0.5).ScoreWith(r, w), "fit")
	if want := 1 / (1 + math.Exp(-2)); math.Abs(f.Conf-want) > 1e-9 {
		t.Fatalf("conf %v, want the calibration's %v", f.Conf, want)
	}
}

// When the escalation tier abstains on a low-confidence primary mismatch, the
// slot is marked ShadowAbstained, the mismatch gate is suppressed (gate == 1),
// and the fit factor is unknown (Known == false).
func TestEscalationAbstainedSuppressesMismatchGate(t *testing.T) {
	w := DefaultWeights()
	for _, mm := range []string{"mismatch_domain", "mismatch_seniority"} {
		t.Run(mm, func(t *testing.T) {
			r := escRec(escAnn("role_fit", mm, 0.30, "", "abstained", ShadowEscalate))
			slot := escCtx(0.5).SlotFor(r, "role_fit")
			if !slot.ShadowAbstained {
				t.Fatalf("slot %+v: want ShadowAbstained true", slot)
			}
			if slot.Disagree {
				t.Fatalf("slot %+v: abstained must stay distinct from Disagree", slot)
			}
			res := escCtx(0.5).ScoreWith(r, w)
			if g := factorOf(t, res, "gate"); g.Value != 1.0 {
				t.Fatalf("gate %v, want 1.0 when escalation abstained", g.Value)
			}
			if f := factorOf(t, res, "fit"); f.Known || f.Conf != 0 {
				t.Fatalf("fit factor %+v, want Known=false and Conf=0", f)
			}
			// Control: without escalation enabled (EscalateBelowP == 0), the primary mismatch gates.
			if g := factorOf(t, escCtx(0).ScoreWith(r, w), "gate"); g.Value >= 1.0 {
				t.Fatalf("control: primary mismatch should gate when EscalateBelowP=0, got %v", g.Value)
			}
		})
	}

	// DomainFit path: abstained mismatch_domain suppresses gate and zeroes fitConf.
	t.Run("domain_fit", func(t *testing.T) {
		r := escRec(escAnn("domain_fit", "mismatch_domain", 0.30, "", "abstained", ShadowEscalate))
		wDF := DefaultWeights()
		wDF.UseDomainFit = true
		res := escCtx(0.5).ScoreWith(r, wDF)
		if g := factorOf(t, res, "gate"); g.Value != 1.0 {
			t.Fatalf("domain_fit gate %v, want 1.0 when escalation abstained", g.Value)
		}
		if f := factorOf(t, res, "fit"); f.Known || f.Conf != 0 {
			t.Fatalf("domain_fit factor %+v, want Known=false and Conf=0", f)
		}
	})
}

// When the escalation tier abstains on a low-confidence primary drop-rule slot,
// blendInputsFor produces zero penalties and BlendOf also skips any
// ShadowAbstained penalty passed directly.
func TestEscalationAbstainedSuppressesDropRulePenalties(t *testing.T) {
	rules := []DropRule{{Slot: "work_mode", Values: []string{"onsite"}}}
	w := DefaultWeights()
	c := escCtx(0.5)
	c.DropRules = rules

	r := escRec(escAnn("work_mode", "onsite", 0.30, "", "abstained", ShadowEscalate))
	in := InputsFor(r, c)
	if len(in.Penalties) != 0 {
		t.Fatalf("abstained onsite produced penalties: %+v", in.Penalties)
	}
	if g := factorOf(t, ScoreWith(in, w), "gate"); g.Value != 1.0 {
		t.Fatalf("gate %v, want 1.0 for abstained drop-rule slot", g.Value)
	}
	// Control: without escalation enabled, onsite is penalised.
	if inOff := InputsFor(r, RankContext{Now: inT0, DropRules: rules}); len(inOff.Penalties) != 1 {
		t.Fatalf("control: expected 1 penalty when EscalateBelowP=0, got %+v", inOff.Penalties)
	}
	// Direct Inputs with a ShadowAbstained Penalty is also skipped in BlendOf.
	direct := Inputs{
		Penalties: []Penalty{{Name: "work_mode", Slot: Slot{Value: "onsite", Answered: true, P: 0.30, HasP: true, ShadowAbstained: true}}},
	}
	if res := ScoreWith(direct, w); res.Gate != 1.0 {
		t.Fatalf("direct ShadowAbstained penalty gated: %v", res.Gate)
	}
}

// When the escalation tier abstains on a low-confidence positive primary fit,
// the fit keeps a dampened additive confidence scaled by Weights.AbstainConf.
func TestEscalationAbstainedDampensPositiveFit(t *testing.T) {
	w := DefaultWeights()
	if w.AbstainConf != 0.50 {
		t.Fatalf("DefaultWeights().AbstainConf = %v, want 0.50", w.AbstainConf)
	}
	r := escRec(escAnn("role_fit", "strong_fit", 0.40, "", "abstained", ShadowEscalate))
	res := escCtx(0.5).ScoreWith(r, w)
	f := factorOf(t, res, "fit")
	wantConf := 0.40 * w.AbstainConf
	if !f.Known || math.Abs(f.Conf-wantConf) > 1e-12 {
		t.Fatalf("fit factor %+v, want Known=true and Conf=%v", f, wantConf)
	}
	if g := factorOf(t, res, "gate"); g.Value != 1.0 {
		t.Fatalf("gate %v, want 1.0", g.Value)
	}
	// Dampened positive still outranks an unknown posting, and ranks below an un-abstained primary.
	unknown := ScoreWith(Inputs{}, w)
	unabstained := escCtx(0).ScoreWith(r, w)
	if !(res.Score > unknown.Score && res.Score < unabstained.Score) {
		t.Fatalf("score ordering: unknown=%.2f, abstained=%.2f, unabstained=%.2f", unknown.Score, res.Score, unabstained.Score)
	}
	// AbstainConf == 0 zeroes out the fit confidence completely.
	wZero := w
	wZero.AbstainConf = 0
	if f0 := factorOf(t, escCtx(0.5).ScoreWith(r, wZero), "fit"); f0.Known || f0.Conf != 0 {
		t.Fatalf("AbstainConf=0: fit factor %+v, want Known=false Conf=0", f0)
	}
}

// ShadowAbstained is set only for shadow_reading=="abstained" from ShadowEscalate
// below EscalateBelowP; outages, failures, other shadows, confident primaries,
// and manual overrides leave ShadowAbstained false.
func TestShadowAbstainedBoundaryCases(t *testing.T) {
	cases := map[string]struct {
		ann    map[string]string
		belowP float64
		manual func(ledger.Record, string) (string, bool)
	}{
		"unavailable":       {ann: escAnn("role_fit", "mismatch_domain", 0.30, "", "unavailable", ShadowEscalate), belowP: 0.5},
		"failed":            {ann: escAnn("role_fit", "mismatch_domain", 0.30, "", "failed", ShadowEscalate), belowP: 0.5},
		"lappi abstained":   {ann: escAnn("role_fit", "mismatch_domain", 0.30, "", "abstained", "lappi"), belowP: 0.5},
		"p at threshold":    {ann: escAnn("role_fit", "mismatch_domain", 0.50, "", "abstained", ShadowEscalate), belowP: 0.5},
		"p above threshold": {ann: escAnn("role_fit", "mismatch_domain", 0.80, "", "abstained", ShadowEscalate), belowP: 0.5},
		"belowP disabled":   {ann: escAnn("role_fit", "mismatch_domain", 0.30, "", "abstained", ShadowEscalate), belowP: 0},
		"manual override": {
			ann:    escAnn("role_fit", "mismatch_domain", 0.30, "", "abstained", ShadowEscalate),
			belowP: 0.5,
			manual: func(ledger.Record, string) (string, bool) { return "mismatch_domain", true },
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			c := escCtx(tc.belowP)
			c.Manual = tc.manual
			got := c.SlotFor(escRec(tc.ann), "role_fit")
			if got.ShadowAbstained {
				t.Fatalf("slot %+v: want ShadowAbstained false", got)
			}
		})
	}
}

