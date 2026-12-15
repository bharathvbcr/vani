package rankeval

import (
	"cmp"
	"encoding/json"
	"fmt"
	"math"
	"math/rand/v2"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/bharathvbcr/Vani/internal/jobinsight"
)

// Red-team world variants: each post-processes the harness's generated world
// (never editing it) so that reality differs from the harness in one plausible
// way. Run with VANI_RANK_REDTEAM=1.

// rtWorld is one variant world: the Inputs rankers see, and the hidden truth
// (true company-adjusted relevance and true age) the grades come from.
type rtWorld struct {
	in  []jobinsight.Inputs
	adj []float64
	age []int
}

type rtVariant struct {
	name  string
	hs    []float64 // hidden recency half-lives; NDCG is averaged over them
	build func(w *world, r *rand.Rand) rtWorld
}

// baseRT copies the harness world.
func baseRT(w *world) rtWorld {
	rw := rtWorld{}
	for i, o := range w.obs {
		in := o.in
		in.Penalties = append([]jobinsight.Penalty(nil), in.Penalties...)
		rw.in = append(rw.in, in)
		rw.adj = append(rw.adj, w.postings[i].adj)
		rw.age = append(rw.age, w.postings[i].age)
	}
	return rw
}

// observedAge is the age a board shows for a posting of true age a, plus its
// first-seen age when the posting is undated and predates the first crawl
// (matching RankContext.ClosingFor).
func observedAge(w *world, p *posting, a int) (ageDays, seenDays int) {
	co := w.companies[p.company]
	switch {
	case p.dated:
		return a, -1
	case a <= co.crawlAge:
		return a, -1
	}
	return -1, co.crawlAge
}

func rtGrades(adj []float64, age []int, h float64) []int {
	g := make([]int, len(adj))
	for i := range adj {
		v := adj[i] * recency(age[i], h)
		switch {
		case v >= 0.45:
			g[i] = 3
		case v >= 0.30:
			g[i] = 2
		case v >= 0.15:
			g[i] = 1
		}
	}
	return g
}

// setObservedAge sets AgeKnown/AgeDays, SeenKnown/SeenDays, and UndatedBoard
// from the synthetic company's dated flag and crawlAge.
func setObservedAge(in *jobinsight.Inputs, w *world, p *posting, a int) {
	co := w.companies[p.company]
	in.UndatedBoard = !co.dated
	aObs, sObs := observedAge(w, p, a)
	setAge(in, aObs, sObs)
}

// cloneAt appends a copy of posting i with true age a to rw.
func cloneAt(w *world, rw *rtWorld, i, a int, adjScale float64) {
	in := rw.in[i]
	in.Penalties = append([]jobinsight.Penalty(nil), in.Penalties...)
	setObservedAge(&in, w, &w.postings[i], a)
	rw.in = append(rw.in, in)
	rw.adj = append(rw.adj, rw.adj[i]*adjScale)
	rw.age = append(rw.age, a)
}

var defaultHs = []float64{7, 30}

var rtVariants = []rtVariant{
	{"control", defaultHs, func(w *world, r *rand.Rand) rtWorld { return baseRT(w) }},
	{"a-overconfident", defaultHs, func(w *world, r *rand.Rand) rtWorld {
		rw := baseRT(w)
		for i := range rw.in {
			s := &rw.in[i].RoleFit
			if !s.Answered {
				continue
			}
			if s.HasP {
				s.P = 0.85 + 0.14*r.Float64()
			}
			if r.Float64() >= 0.6 { // right only 60% of the time
				for {
					v := roleFits[r.IntN(len(roleFits))]
					if v != w.postings[i].trueFit {
						s.Value = v
						break
					}
				}
			} else {
				s.Value = w.postings[i].trueFit
			}
		}
		return rw
	}},
	{"b1-stale-market", defaultHs, func(w *world, r *rand.Rand) rtWorld {
		rw := baseRT(w)
		for i := range rw.in {
			a := 60 + r.IntN(121)
			if r.Float64() < 0.08 {
				a = r.IntN(15)
			}
			rw.age[i] = a
			setObservedAge(&rw.in[i], w, &w.postings[i], a)
		}
		return rw
	}},
	{"b2-fresh-flood", defaultHs, func(w *world, r *rand.Rand) rtWorld {
		rw := baseRT(w)
		n := len(rw.in)
		var mediocre []int
		for i := 0; i < n; i++ {
			if rw.adj[i] < 0.35 {
				mediocre = append(mediocre, i)
			}
		}
		for range 600 { // hundreds posted today, mostly mediocre
			src := mediocre[r.IntN(len(mediocre))]
			if r.Float64() < 0.1 {
				src = r.IntN(n)
			}
			cloneAt(w, &rw, src, 0, 1)
		}
		return rw
	}},
	{"c-semantic-biased", defaultHs, func(w *world, r *rand.Rand) rtWorld {
		rw := baseRT(w)
		for i := range rw.in {
			p, co := &w.postings[i], w.companies[w.postings[i].company]
			if co.boilerplate > 0 || p.wall { // long generic postings read as similar to everything
				rw.in[i].Semantic = clampf(0.8+r.NormFloat64()*0.08, 0, 1)
				rw.in[i].HasSemantic = true
			}
			if r.Float64() < 0.5 {
				rw.in[i].Semantic, rw.in[i].HasSemantic = 0, false
			}
		}
		return rw
	}},
	{"d-coverage-vs-seniority", defaultHs, func(w *world, r *rand.Rand) rtWorld {
		rw := baseRT(w)
		for i := range rw.in {
			if rw.in[i].HasCoverage {
				rw.in[i].Coverage = clampf(0.6*rw.in[i].Coverage+25*float64(w.postings[i].seniority)+r.NormFloat64()*4, 0, 100)
			}
		}
		return rw
	}},
	{"e-undated-60pct", defaultHs, func(w *world, r *rand.Rand) rtWorld {
		rw := baseRT(w)
		cut := append([]float64(nil), rw.adj...)
		slices.Sort(cut)
		top := cut[len(cut)*8/10]
		for i := range rw.in {
			pu := 0.55
			if rw.adj[i] >= top {
				pu = 0.8 // the best matches are the undated ones
			}
			if r.Float64() < pu {
				setAge(&rw.in[i], -1, rw.age[i])
				rw.in[i].UndatedBoard = true
			} else {
				setAge(&rw.in[i], rw.age[i])
				rw.in[i].UndatedBoard = false
			}
		}
		return rw
	}},
	{"e2-undated-no-seen", defaultHs, func(w *world, r *rand.Rand) rtWorld {
		rw := baseRT(w)
		cut := append([]float64(nil), rw.adj...)
		slices.Sort(cut)
		top := cut[len(cut)*8/10]
		for i := range rw.in {
			pu := 0.55
			if rw.adj[i] >= top {
				pu = 0.8 // the best matches are the undated ones
			}
			if r.Float64() < pu {
				setAge(&rw.in[i], -1)
				rw.in[i].UndatedBoard = true
			} else {
				setAge(&rw.in[i], rw.age[i])
				rw.in[i].UndatedBoard = false
			}
		}
		return rw
	}},
	{"f1-recency-3d", []float64{3}, func(w *world, r *rand.Rand) rtWorld { return baseRT(w) }},
	{"f2-recency-90d", []float64{90}, func(w *world, r *rand.Rand) rtWorld { return baseRT(w) }},
	{"g1-heavy-marks", defaultHs, func(w *world, r *rand.Rand) rtWorld {
		rw := baseRT(w)
		for i := range rw.in {
			m := rw.in[i].Company
			rw.in[i].Company = jobinsight.CompanyMarks{Liked: m.Liked * 10, Hidden: m.Hidden * 10}
		}
		return rw
	}},
	{"g2-no-marks", defaultHs, func(w *world, r *rand.Rand) rtWorld {
		rw := baseRT(w)
		for i := range rw.in {
			rw.in[i].Company = jobinsight.CompanyMarks{}
		}
		return rw
	}},
	{"g3-giant-company", defaultHs, func(w *world, r *rand.Rand) rtWorld {
		rw := baseRT(w)
		n := len(rw.in)
		// One company posts 2,000 roles drawn from the general population,
		// with generic boilerplate bodies; the owner has marked it neither way.
		for range 2000 {
			src := r.IntN(n)
			cloneAt(w, &rw, src, r.IntN(maxAge+1), 1)
			k := len(rw.in) - 1
			rw.in[k].Company = jobinsight.CompanyMarks{}
			rw.in[k].PreferredEmployer = false
			rw.in[k].BodyHits += 8
		}
		return rw
	}},
}

// rtPrepared caches each variant's per-seed observations and grades.
type rtPrepared struct {
	obs    [][][]obs   // [variant][seed]
	grades [][][][]int // [variant][seed][h]
}

func prepareRT(seeds int) *rtPrepared {
	p := &rtPrepared{}
	worlds := make([]*world, seeds)
	for s := range worlds {
		worlds[s] = newWorld(uint64(s + 1))
	}
	for vi, v := range rtVariants {
		var vo [][]obs
		var vg [][][]int
		for s, w := range worlds {
			r := rand.New(rand.NewPCG(uint64(s+1)*7919, uint64(vi+1)*104729))
			rw := v.build(w, r)
			os := make([]obs, len(rw.in))
			for i := range rw.in {
				os[i] = obs{id: i, in: rw.in[i]}
			}
			var gs [][]int
			for _, h := range v.hs {
				gs = append(gs, rtGrades(rw.adj, rw.age, h))
			}
			vo, vg = append(vo, os), append(vg, gs)
		}
		p.obs, p.grades = append(p.obs, vo), append(p.grades, vg)
	}
	return p
}

// rtNDCG10 is ndcg(order, g, 10) with the ideal computed from grade counts
// (grades are 0-3), so large postings sets stay cheap.
func rtNDCG10(order, g []int) (float64, bool) {
	var cnt [4]int
	for _, x := range g {
		cnt[x]++
	}
	idcg, pos := 0.0, 0
	for gr := 3; gr >= 1 && pos < 10; gr-- {
		for ; cnt[gr] > 0 && pos < 10; cnt[gr]-- {
			idcg += (math.Exp2(float64(gr)) - 1) / math.Log2(float64(pos)+2)
			pos++
		}
	}
	if idcg == 0 {
		return 0, false
	}
	dcg := 0.0
	for i := 0; i < 10 && i < len(order); i++ {
		dcg += (math.Exp2(float64(g[order[i]])) - 1) / math.Log2(float64(i)+2)
	}
	return dcg / idcg, true
}

// score is the mean NDCG@10 of w on variant vi (over seeds and half-lives).
func (p *rtPrepared) score(w jobinsight.Weights, vi int) float64 {
	var sum float64
	var n int
	for s := range p.obs[vi] {
		order := scoreRankerFunc(p.obs[vi][s], func(in jobinsight.Inputs) float64 { return jobinsight.ScoreWith(in, w).Score })
		for _, g := range p.grades[vi][s] {
			if v, ok := rtNDCG10(order, g); ok {
				sum += v
				n++
			}
		}
	}
	if n == 0 {
		return math.NaN()
	}
	return sum / float64(n)
}

type rtCand struct {
	label string
	w     jobinsight.Weights
	per   []float64
	mean  float64
	min   float64
}

func (c *rtCand) fill(p *rtPrepared) {
	c.per = make([]float64, len(rtVariants))
	c.min = math.Inf(1)
	for vi := range rtVariants {
		c.per[vi] = p.score(c.w, vi)
		c.mean += c.per[vi]
		c.min = math.Min(c.min, c.per[vi])
	}
	c.mean /= float64(len(rtVariants))
}

func wlabel(w jobinsight.Weights) string {
	return fmt.Sprintf("hl=%g ff=%.2f fit=%.1f sem=%.2f ac=%.1f up=%.1f", w.HalfLifeDays, w.FreshFloor, w.Fit, w.Semantic, w.AnsweredConf, w.UnknownPrior)
}

const (
	rtSeeds = 16

	// Floor constants for TestRedTeamDefaultWeightsGate (calibrated against
	// jobinsight.DefaultWeights() across all 13 rtVariants worlds at rtSeeds=16:
	// baseline mean=0.5540, worst=0.3967 on e2-undated-no-seen).
	rtDefaultMinMeanNDCG10  = 0.535
	rtDefaultMinWorstNDCG10 = 0.380

	// Regret bounds for DefaultWeights against the robust grid pick (best
	// worst-case min NDCG@10, ties broken by mean) across the 13 rtVariants
	// worlds, checked by the gated TestRedTeamVariants (ported from #561).
	// Measured there: mean regret 0.0254, worst-case regret 0.0223, largest
	// per-variant regret 0.0752 (g3-giant-company).
	rtMaxMeanRegret       = 0.04
	rtMaxWorstCaseRegret  = 0.04
	rtMaxPerVariantRegret = 0.10
)

// TestRedTeamDefaultWeightsGate evaluates jobinsight.DefaultWeights() across
// all 13 adversarial rtVariants worlds on every test and CI run (no env var
// required). It enforces explicit mean and worst-case NDCG@10 floors while
// keeping the multi-candidate grid sweep gated behind VANI_RANK_REDTEAM=1.
func TestRedTeamDefaultWeightsGate(t *testing.T) {
	start := time.Now()
	p := prepareRT(rtSeeds)

	def := jobinsight.DefaultWeights()
	dc := &rtCand{label: "DEFAULT " + wlabel(def), w: def}
	dc.fill(p)

	if len(dc.per) != len(rtVariants) {
		t.Fatalf("evaluated %d red-team variants, want %d", len(dc.per), len(rtVariants))
	}
	if len(rtVariants) != 13 {
		t.Fatalf("rtVariants has %d worlds, want 13", len(rtVariants))
	}

	worstName := ""
	worstVal := math.Inf(1)
	for vi, v := range rtVariants {
		sc := dc.per[vi]
		if math.IsNaN(sc) || math.IsInf(sc, 0) {
			t.Errorf("variant %s produced non-finite NDCG@10: %v", v.name, sc)
		}
		if sc < worstVal {
			worstVal = sc
			worstName = v.name
		}
		t.Logf("  %-24s ndcg@10 = %.4f", v.name, sc)
	}
	elapsed := time.Since(start)
	t.Logf("DEFAULT mean=%.4f (floor=%.4f) worst=%.4f [%s] (floor=%.4f) seeds=%d elapsed=%s",
		dc.mean, rtDefaultMinMeanNDCG10, dc.min, worstName, rtDefaultMinWorstNDCG10, rtSeeds, elapsed.Round(time.Millisecond))

	if dc.mean < rtDefaultMinMeanNDCG10 {
		t.Errorf("red-team mean NDCG@10 = %.4f, below floor %.4f (delta %.4f)",
			dc.mean, rtDefaultMinMeanNDCG10, dc.mean-rtDefaultMinMeanNDCG10)
	}
	if dc.min < rtDefaultMinWorstNDCG10 {
		t.Errorf("red-team worst-case NDCG@10 = %.4f (%s), below floor %.4f (delta %.4f)",
			dc.min, worstName, rtDefaultMinWorstNDCG10, dc.min-rtDefaultMinWorstNDCG10)
	}
}

// rtRobustReferenceWeights returns the pinned robust grid pick from
// TestRedTeamVariants (best worst-case min NDCG@10, ties broken by mean).
// Evaluating DefaultWeights against it in TestRedTeamGate gives a fast (<1s)
// per-variant regret check on every CI run without running the 360-candidate
// grid sweep.
func rtRobustReferenceWeights() jobinsight.Weights {
	w := jobinsight.DefaultWeights()
	w.HalfLifeDays = 10
	w.FreshFloor = 0.25
	w.Fit = 0.4
	w.Semantic = 0.25
	w.AnsweredConf = 0.7
	w.UnknownPrior = 0.3
	return w
}

type redTeamVariantRow struct {
	World     string  `json:"world"`
	Default   float64 `json:"default_ndcg10"`
	Reference float64 `json:"reference_ndcg10"`
	Regret    float64 `json:"regret"`
}

type redTeamGateReport struct {
	Seeds                 int                 `json:"seeds"`
	Worlds                int                 `json:"worlds"`
	DefaultLabel          string              `json:"default_label"`
	ReferenceLabel        string              `json:"reference_label"`
	MeanNDCG10            float64             `json:"mean_ndcg10"`
	MeanNDCG10Floor       float64             `json:"mean_ndcg10_floor"`
	WorstNDCG10           float64             `json:"worst_ndcg10"`
	WorstWorld            string              `json:"worst_world"`
	WorstNDCG10Floor      float64             `json:"worst_ndcg10_floor"`
	MeanRegret            float64             `json:"mean_regret"`
	MaxMeanRegret         float64             `json:"max_mean_regret"`
	WorstCaseRegret       float64             `json:"worst_case_regret"`
	MaxWorstCaseRegret    float64             `json:"max_worst_case_regret"`
	MaxPerVariantRegret   float64             `json:"max_per_variant_regret"`
	MaxPerVariantWorld    string              `json:"max_per_variant_world"`
	PerVariantRegretFloor float64             `json:"per_variant_regret_floor"`
	Passed                bool                `json:"passed"`
	Variants              []redTeamVariantRow `json:"variants"`
}

func (r redTeamGateReport) markdown() string {
	var b strings.Builder
	status := "PASS"
	if !r.Passed {
		status = "FAIL"
	}
	fmt.Fprintf(&b, "# Red-Team Shift Gate (%s)\n\n", status)
	fmt.Fprintf(&b, "- Default: `%s`\n", r.DefaultLabel)
	fmt.Fprintf(&b, "- Reference: `%s`\n", r.ReferenceLabel)
	fmt.Fprintf(&b, "- Worlds: %d, Seeds: %d\n", r.Worlds, r.Seeds)
	fmt.Fprintf(&b, "- Mean NDCG@10: %.4f (floor %.4f)\n", r.MeanNDCG10, r.MeanNDCG10Floor)
	fmt.Fprintf(&b, "- Worst-world NDCG@10: %.4f on `%s` (floor %.4f)\n", r.WorstNDCG10, r.WorstWorld, r.WorstNDCG10Floor)
	fmt.Fprintf(&b, "- Mean regret vs reference: %.4f (max %.4f)\n", r.MeanRegret, r.MaxMeanRegret)
	fmt.Fprintf(&b, "- Worst-case regret vs reference: %.4f (max %.4f)\n", r.WorstCaseRegret, r.MaxWorstCaseRegret)
	fmt.Fprintf(&b, "- Max per-variant regret: %.4f on `%s` (max %.4f)\n\n", r.MaxPerVariantRegret, r.MaxPerVariantWorld, r.PerVariantRegretFloor)
	b.WriteString("| world | default NDCG@10 | reference NDCG@10 | regret |\n|---|---|---|---|\n")
	for _, v := range r.Variants {
		fmt.Fprintf(&b, "| %s | %.4f | %.4f | %.4f |\n", v.World, v.Default, v.Reference, v.Regret)
	}
	return b.String()
}

// TestRedTeamGate is the default CI shift gate (no VANI_RANK_REDTEAM=1 needed).
// It evaluates jobinsight.DefaultWeights() across all 13 rtVariants worlds,
// enforces mean NDCG@10, worst-world NDCG@10, and maximum per-variant regret
// floors against the pinned robust reference, and emits Markdown and JSON
// reports (logged always, and written to VANI_REDTEAM_REPORT_DIR when set).
func TestRedTeamGate(t *testing.T) {
	p := prepareRT(rtSeeds)

	def := jobinsight.DefaultWeights()
	ref := rtRobustReferenceWeights()
	dc := &rtCand{label: wlabel(def), w: def}
	rc := &rtCand{label: wlabel(ref), w: ref}
	dc.fill(p)
	rc.fill(p)

	if len(rtVariants) != 13 {
		t.Fatalf("rtVariants has %d worlds, want 13", len(rtVariants))
	}

	rep := redTeamGateReport{
		Seeds:                 rtSeeds,
		Worlds:                len(rtVariants),
		DefaultLabel:          dc.label,
		ReferenceLabel:        rc.label,
		MeanNDCG10:            dc.mean,
		MeanNDCG10Floor:       rtDefaultMinMeanNDCG10,
		WorstNDCG10:           dc.min,
		WorstNDCG10Floor:      rtDefaultMinWorstNDCG10,
		MeanRegret:            rc.mean - dc.mean,
		MaxMeanRegret:         rtMaxMeanRegret,
		WorstCaseRegret:       rc.min - dc.min,
		MaxWorstCaseRegret:    rtMaxWorstCaseRegret,
		PerVariantRegretFloor: rtMaxPerVariantRegret,
		Variants:              make([]redTeamVariantRow, 0, len(rtVariants)),
	}

	worstVal := math.Inf(1)
	maxReg := math.Inf(-1)
	for vi, v := range rtVariants {
		sc := dc.per[vi]
		rf := rc.per[vi]
		if math.IsNaN(sc) || math.IsInf(sc, 0) {
			t.Errorf("variant %s produced non-finite NDCG@10: %v", v.name, sc)
		}
		reg := rf - sc
		if sc < worstVal {
			worstVal = sc
			rep.WorstWorld = v.name
		}
		if reg > maxReg {
			maxReg = reg
			rep.MaxPerVariantRegret = reg
			rep.MaxPerVariantWorld = v.name
		}
		rep.Variants = append(rep.Variants, redTeamVariantRow{
			World:     v.name,
			Default:   sc,
			Reference: rf,
			Regret:    reg,
		})
	}

	rep.Passed = dc.mean >= rtDefaultMinMeanNDCG10 &&
		dc.min >= rtDefaultMinWorstNDCG10 &&
		rep.MeanRegret <= rtMaxMeanRegret &&
		rep.WorstCaseRegret <= rtMaxWorstCaseRegret &&
		rep.MaxPerVariantRegret <= rtMaxPerVariantRegret

	md := rep.markdown()
	rawJSON, err := json.MarshalIndent(rep, "", "  ")
	if err != nil {
		t.Fatalf("marshal red-team gate report: %v", err)
	}
	rawJSON = append(rawJSON, '\n')

	t.Logf("\n%s", md)
	t.Logf("redteam-gate.json:\n%s", string(rawJSON))

	if dir := strings.TrimSpace(os.Getenv("VANI_REDTEAM_REPORT_DIR")); dir != "" {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatalf("mkdir VANI_REDTEAM_REPORT_DIR: %v", err)
		}
		if err := os.WriteFile(filepath.Join(dir, "redteam-gate.md"), []byte(md), 0o644); err != nil {
			t.Fatalf("write redteam-gate.md: %v", err)
		}
		if err := os.WriteFile(filepath.Join(dir, "redteam-gate.json"), rawJSON, 0o644); err != nil {
			t.Fatalf("write redteam-gate.json: %v", err)
		}
	}

	if dc.mean < rtDefaultMinMeanNDCG10 {
		t.Errorf("red-team mean NDCG@10 = %.4f, below floor %.4f", dc.mean, rtDefaultMinMeanNDCG10)
	}
	if dc.min < rtDefaultMinWorstNDCG10 {
		t.Errorf("red-team worst-world NDCG@10 = %.4f (%s), below floor %.4f", dc.min, rep.WorstWorld, rtDefaultMinWorstNDCG10)
	}
	if rep.MeanRegret > rtMaxMeanRegret {
		t.Errorf("red-team mean regret = %.4f, above max %.4f", rep.MeanRegret, rtMaxMeanRegret)
	}
	if rep.WorstCaseRegret > rtMaxWorstCaseRegret {
		t.Errorf("red-team worst-case regret = %.4f, above max %.4f", rep.WorstCaseRegret, rtMaxWorstCaseRegret)
	}
	if rep.MaxPerVariantRegret > rtMaxPerVariantRegret {
		t.Errorf("red-team max per-variant regret = %.4f (%s), above max %.4f", rep.MaxPerVariantRegret, rep.MaxPerVariantWorld, rtMaxPerVariantRegret)
	}
}

// TestRedTeamVariants evaluates DefaultWeights, the in-sample sweep winner and a
// grid across the adversarial variants. Gated so the normal suite stays fast.
func TestRedTeamVariants(t *testing.T) {
	if os.Getenv("VANI_RANK_REDTEAM") != "1" {
		t.Skip("set VANI_RANK_REDTEAM=1 to run the red-team variants")
	}
	start := time.Now()
	p := prepareRT(rtSeeds)

	def := jobinsight.DefaultWeights()
	sweep := def
	sweep.HalfLifeDays, sweep.FreshFloor, sweep.Fit = 21, 0.25, 0.4

	var cands []*rtCand
	discarded := 0
	for _, hl := range []float64{5, 7, 10, 14, 21} {
		for _, ff := range []float64{0.15, 0.25, 0.35} {
			for _, ft := range []float64{0.3, 0.4, 0.5} {
				for _, sem := range []float64{0.15, 0.25} {
					for _, ac := range []float64{0.5, 0.7} {
						for _, up := range []float64{0.3, 0.4} {
							w := def
							w.HalfLifeDays, w.FreshFloor, w.Fit, w.Semantic, w.AnsweredConf, w.UnknownPrior = hl, ff, ft, sem, ac, up
							if len(invariantViolations(w)) != 0 {
								discarded++
								continue
							}
							c := &rtCand{label: wlabel(w), w: w}
							c.fill(p)
							cands = append(cands, c)
						}
					}
				}
			}
		}
	}
	dc, sc := &rtCand{label: "DEFAULT " + wlabel(def), w: def}, &rtCand{label: "SWEEP-WINNER " + wlabel(sweep), w: sweep}
	dc.fill(p)
	sc.fill(p)

	var hdr strings.Builder
	for _, v := range rtVariants {
		fmt.Fprintf(&hdr, " %s", v.name)
	}
	t.Logf("variants:%s", hdr.String())
	row := func(c *rtCand) string {
		var b strings.Builder
		for _, x := range c.per {
			fmt.Fprintf(&b, " %.3f", x)
		}
		return fmt.Sprintf("mean %.4f min %.4f |%s | %s", c.mean, c.min, b.String(), c.label)
	}
	t.Logf("%d candidates (%d discarded by invariants), %d seeds, %s", len(cands), discarded, rtSeeds, time.Since(start).Round(time.Millisecond))
	t.Log(row(dc))
	t.Log(row(sc))

	byMean := append([]*rtCand(nil), cands...)
	slices.SortStableFunc(byMean, func(a, b *rtCand) int { return cmp.Compare(b.mean, a.mean) })
	byMin := append([]*rtCand(nil), cands...)
	slices.SortStableFunc(byMin, func(a, b *rtCand) int { return cmp.Compare(b.min, a.min) })
	t.Log("top 6 by MEAN:")
	for _, c := range byMean[:min(6, len(byMean))] {
		t.Log("  " + row(c))
	}
	t.Log("top 6 by WORST-CASE (min):")
	for _, c := range byMin[:min(6, len(byMin))] {
		t.Log("  " + row(c))
	}
	// Robust pick: best worst-case, ties broken by mean.
	best := byMin[0]
	t.Logf("ROBUST PICK: %s", row(best))
	meanRegret := best.mean - dc.mean
	worstCaseRegret := best.min - dc.min
	t.Logf("regret of DefaultWeights vs robust pick: mean %.4f, worst-case %.4f", meanRegret, worstCaseRegret)
	var worstReg float64
	worstName := ""
	for vi, v := range rtVariants {
		if d := best.per[vi] - dc.per[vi]; d > worstReg {
			worstReg, worstName = d, v.name
		}
	}
	t.Logf("largest per-variant regret of DefaultWeights: %.4f on %s", worstReg, worstName)
	if meanRegret > rtMaxMeanRegret {
		t.Errorf("mean NDCG@10 regret of DefaultWeights vs robust pick = %.4f, want <= %.4f (default %.4f, robust %.4f)",
			meanRegret, rtMaxMeanRegret, dc.mean, best.mean)
	}
	if worstCaseRegret > rtMaxWorstCaseRegret {
		t.Errorf("worst-case NDCG@10 regret of DefaultWeights vs robust pick = %.4f, want <= %.4f (default %.4f, robust %.4f)",
			worstCaseRegret, rtMaxWorstCaseRegret, dc.min, best.min)
	}
	if worstReg > rtMaxPerVariantRegret {
		t.Errorf("largest per-variant NDCG@10 regret of DefaultWeights vs robust pick = %.4f on %s, want <= %.4f",
			worstReg, worstName, rtMaxPerVariantRegret)
	}
	if el := time.Since(start); el > 3*time.Minute {
		t.Errorf("red-team run took %s, want under 3m", el)
	}
}
