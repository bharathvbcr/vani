package main

import (
	"fmt"
	"sort"
	"strings"

	"github.com/bharathvbcr/Vani/internal/decide/jdtriage"
	"github.com/bharathvbcr/Vani/internal/eval"
	"github.com/bharathvbcr/Vani/internal/jobinsight"
	"github.com/bharathvbcr/Vani/internal/ledger"
	"github.com/bharathvbcr/Vani/internal/posting"
	"github.com/bharathvbcr/Vani/internal/rankfit"
	"github.com/bharathvbcr/decide"
)

// The domain_fit shadow compares the additive, seniority-free domain_fit slot
// against v2 role_fit on owner would_apply labels:
//   - positive sensitivity and specificity per engine backend and teacher model
//   - engineering-title fit-part AUC (domain_fit vs role_fit)
//   - Relevance AUC and moved postings across label modes (compareArms)
//
// Production promotion (Weights.UseDomainFit / decide.use_domain_fit) stays off
// by default until this shadow shows higher positive sensitivity and
// engineering-title fit AUC (> 0.50) than v2 role_fit.

type domainFitShadow struct {
	Weights    string               `json:"weights"`
	Pool       int                  `json:"pool"`
	Readers    []domainFitReaderRow `json:"readers"`
	EngFitAUC  domainFitPartAUC     `json:"engineering_fit_auc"`
	Variant    shadowVariant        `json:"variant"`
	Promotable bool                 `json:"promotable"`
	GateReason string               `json:"gate_reason"`
	Error      string               `json:"error,omitempty"`
}

type domainFitReaderRow struct {
	Reader               string     `json:"reader"`
	Kind                 string     `json:"kind"`
	RoleFitSensitivity   eval.Count `json:"role_fit_sensitivity"`
	RoleFitSpecificity   eval.Count `json:"role_fit_specificity"`
	DomainFitSensitivity eval.Count `json:"domain_fit_sensitivity"`
	DomainFitSpecificity eval.Count `json:"domain_fit_specificity"`
}

type domainFitPartAUC struct {
	Pos           int     `json:"pos"`
	Neg           int     `json:"neg"`
	OK            bool    `json:"ok"`
	RoleFit       float64 `json:"role_fit"`
	RoleFitLo     float64 `json:"role_fit_lo"`
	RoleFitHi     float64 `json:"role_fit_hi"`
	RoleFitP      float64 `json:"role_fit_p"`
	DomainFit     float64 `json:"domain_fit"`
	DomainFitLo   float64 `json:"domain_fit_lo"`
	DomainFitHi   float64 `json:"domain_fit_hi"`
	DomainFitP    float64 `json:"domain_fit_p"`
	DomainFitSeen int     `json:"domain_fit_seen"`
}

// buildDomainFitShadow compares role_fit (UseDomainFit=false) against
// domain_fit (UseDomainFit=true) on the owner's judged postings.
func buildDomainFitShadow(done map[posting.Key]eval.Entry, s shadowSetup, err error, teacher *eval.TeacherStore, names eval.Names) domainFitShadow {
	var out domainFitShadow
	out.Weights = s.used
	if err != nil {
		out.Error = err.Error()
		out.GateReason = "shadow setup failed: " + err.Error()
		return out
	}
	baseW := s.base
	baseW.UseDomainFit = false
	dfW := s.base
	dfW.UseDomainFit = true

	baseRel := s.scores(baseW, resultRelevance)
	dfRel := s.scores(dfW, resultRelevance)
	out.Pool = openCount(s.recs)
	out.Variant = compareArms("use domain_fit", s.recs, done, s.eng, baseRel, dfRel)
	out.Readers = domainFitReaderComparison(done, s.recs, teacher, names)
	out.EngFitAUC = domainFitEngineeringAUC(done, s, baseW, dfW)
	out.Promotable, out.GateReason = domainFitPromotionGate(out.Readers, out.EngFitAUC)
	return out
}

func domainFitReaderComparison(done map[posting.Key]eval.Entry, recs []ledger.Record, teacher *eval.TeacherStore, names eval.Names) []domainFitReaderRow {
	type key struct{ reader, kind string }
	rows := map[key]*domainFitReaderRow{}
	get := func(reader, kind string) *domainFitReaderRow {
		k := key{reader, kind}
		r := rows[k]
		if r == nil {
			r = &domainFitReaderRow{Reader: reader, Kind: kind}
			rows[k] = r
		}
		return r
	}
	tally := func(sens, spec *eval.Count, verdict, val string) {
		pos := eval.PositiveReadings[val]
		if verdict == "yes" || verdict == "maybe" {
			sens.N++
			if pos {
				sens.Wanted++
			}
		} else {
			spec.N++
			if !pos {
				spec.Wanted++
			}
		}
	}

	judged := map[posting.Key]string{}
	for k, e := range done {
		v := e.Labels[eval.WouldApply]
		if v == "yes" || v == "maybe" || v == "no" {
			if !eval.SelectedOnReading(e.Source) {
				judged[k] = v
			}
		}
	}

	for _, r := range recs {
		v, ok := judged[r.Key]
		if !ok || r.Annotations[ledger.AnnTriageInheritedFrom] != "" {
			continue
		}
		rfPre := ledger.AnnTriagePrefix + "role_fit"
		if r.Annotations[rfPre+ledger.AnnTriageSuffixReading] == "answered" {
			val := strings.TrimSpace(r.Annotations[rfPre])
			if val != "" {
				b := canonicalBackend(r.Annotations[rfPre+ledger.AnnTriageSuffixBackend], names)
				row := get(b, eval.ReaderEngine)
				tally(&row.RoleFitSensitivity, &row.RoleFitSpecificity, v, val)
			}
		}
		dfPre := ledger.AnnTriagePrefix + jdtriage.SlotDomainFit
		if r.Annotations[dfPre+ledger.AnnTriageSuffixReading] == "answered" {
			val := strings.TrimSpace(r.Annotations[dfPre])
			if jdtriage.ValidDomainFit(val) {
				b := canonicalBackend(r.Annotations[dfPre+ledger.AnnTriageSuffixBackend], names)
				row := get(b, eval.ReaderEngine)
				tally(&row.DomainFitSensitivity, &row.DomainFitSpecificity, v, val)
			}
		}
	}

	if teacher != nil {
		for k, v := range judged {
			for model, tr := range teacher.LatestByModel("", k) {
				if sl, ok := tr.Slots["role_fit"]; ok && sl.Reading == string(decide.Answered) && sl.Value != "" {
					row := get(model, eval.ReaderTeacher)
					tally(&row.RoleFitSensitivity, &row.RoleFitSpecificity, v, sl.Value)
				}
				if sl, ok := tr.Slots[jdtriage.SlotDomainFit]; ok && sl.Reading == string(decide.Answered) && jdtriage.ValidDomainFit(sl.Value) {
					row := get(model, eval.ReaderTeacher)
					tally(&row.DomainFitSensitivity, &row.DomainFitSpecificity, v, sl.Value)
				}
			}
		}
	}

	out := make([]domainFitReaderRow, 0, len(rows))
	for _, r := range rows {
		out = append(out, *r)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Kind != out[j].Kind {
			return out[i].Kind < out[j].Kind
		}
		return out[i].Reader < out[j].Reader
	})
	return out
}

func canonicalBackend(raw string, names eval.Names) string {
	b := strings.TrimSpace(raw)
	if b == "" {
		return eval.UnknownBackend
	}
	if b == eval.LegacyOpenRouterName && names.OpenRouter != "" {
		return names.OpenRouter
	}
	return b
}

func fitPartScore(in jobinsight.Inputs, w jobinsight.Weights) (float64, bool) {
	res := jobinsight.ScoreWith(in, w)
	for _, f := range res.Factors {
		if f.Name == "fit" {
			return f.Value, f.Known
		}
	}
	return 0, false
}

func domainFitEngineeringAUC(done map[posting.Key]eval.Entry, s shadowSetup, baseW, dfW jobinsight.Weights) domainFitPartAUC {
	var rfPos, rfNeg, dfPos, dfNeg []float64
	dfSeen := 0
	for i, r := range s.recs {
		e, ok := done[r.Key]
		if !ok {
			continue
		}
		nv, keep := eval.ModeEngineering.Remap(e.Labels[eval.WouldApply], s.eng(r.Key))
		if !keep {
			continue
		}
		if s.inputs[i].DomainFit.Answered && jdtriage.ValidDomainFit(s.inputs[i].DomainFit.Value) {
			dfSeen++
		}
		rfVal, rfKnown := fitPartScore(s.inputs[i], baseW)
		dfVal, dfKnown := fitPartScore(s.inputs[i], dfW)
		if !rfKnown || !dfKnown {
			continue
		}
		if nv == "yes" || nv == "maybe" {
			rfPos, dfPos = append(rfPos, rfVal), append(dfPos, dfVal)
		} else {
			rfNeg, dfNeg = append(rfNeg, rfVal), append(dfNeg, dfVal)
		}
	}
	a := domainFitPartAUC{Pos: len(rfPos), Neg: len(rfNeg), DomainFitSeen: dfSeen}
	var okR, okD bool
	a.RoleFit, a.RoleFitLo, a.RoleFitHi, okR = rankfit.AUCWithInterval(rfPos, rfNeg, rankfit.DefaultPartAUCResamples, 1)
	a.DomainFit, a.DomainFitLo, a.DomainFitHi, okD = rankfit.AUCWithInterval(dfPos, dfNeg, rankfit.DefaultPartAUCResamples, 1)
	a.OK = okR && okD && dfSeen > 0
	if a.OK {
		a.RoleFitP, _ = rankfit.AUCPValue(rfPos, rfNeg)
		a.DomainFitP, _ = rankfit.AUCPValue(dfPos, dfNeg)
	}
	return a
}

func countRate(c eval.Count) (float64, bool) {
	if c.N <= 0 {
		return 0, false
	}
	return float64(c.Wanted) / float64(c.N), true
}

func domainFitPromotionGate(readers []domainFitReaderRow, eng domainFitPartAUC) (bool, string) {
	sensLift := false
	hasDFReader := false
	for _, r := range readers {
		dfRate, okDF := countRate(r.DomainFitSensitivity)
		if !okDF {
			continue
		}
		hasDFReader = true
		rfRate, okRF := countRate(r.RoleFitSensitivity)
		if dfRate > 0 && (!okRF || dfRate > rfRate) {
			sensLift = true
			break
		}
	}
	if !hasDFReader {
		return false, "no domain_fit readings on judged wanted postings yet"
	}
	if !sensLift {
		return false, "domain_fit positive sensitivity does not exceed role_fit (> 0%)"
	}
	if !eng.OK {
		return false, "insufficient engineering-title judged postings with domain_fit readings"
	}
	if !(eng.DomainFit > 0.50 && eng.DomainFit > eng.RoleFit) {
		return false, fmt.Sprintf("engineering-title fit AUC %.2f does not beat both 0.50 and role_fit %.2f", eng.DomainFit, eng.RoleFit)
	}
	return true, "domain_fit lifts positive sensitivity and engineering-title fit AUC above 0.50 and role_fit"
}

// Markdown renders the domain_fit shadow evaluation report.
func (s domainFitShadow) Markdown() string {
	var b strings.Builder
	b.WriteString("\n## Domain-fit shadow\n\nCompares the additive seniority-free `domain_fit` slot against v2 `role_fit` on owner `would_apply` labels (`Weights.UseDomainFit`). Promotion stays off by default until positive sensitivity and engineering-title fit AUC improve over `role_fit`.\n\n")
	if s.Error != "" {
		fmt.Fprintf(&b, "not computed: %s\n", s.Error)
		return b.String()
	}
	verdict := "hold"
	if s.Promotable {
		verdict = "promotable"
	}
	fmt.Fprintf(&b, "- weights the shadow starts from: %s\n- open postings (percentiles are over these): %d\n- promotion gate: **%s** (%s)\n", s.Weights, s.Pool, verdict, s.GateReason)
	if len(s.Readers) > 0 {
		b.WriteString("\n| reader | kind | role_fit sensitivity | domain_fit sensitivity | role_fit specificity | domain_fit specificity |\n|---|---|---|---|---|---|\n")
		for _, r := range s.Readers {
			fmt.Fprintf(&b, "| %s | %s | %s | %s | %s | %s |\n", r.Reader, r.Kind, r.RoleFitSensitivity, r.DomainFitSensitivity, r.RoleFitSpecificity, r.DomainFitSpecificity)
		}
	}
	b.WriteString("\n### Engineering-title fit-part AUC\n\n")
	if !s.EngFitAUC.OK {
		fmt.Fprintf(&b, "insufficient (wanted/unwanted = %d/%d, domain_fit readings = %d)\n", s.EngFitAUC.Pos, s.EngFitAUC.Neg, s.EngFitAUC.DomainFitSeen)
	} else {
		fmt.Fprintf(&b, "- wanted / unwanted: %d / %d (domain_fit readings: %d)\n", s.EngFitAUC.Pos, s.EngFitAUC.Neg, s.EngFitAUC.DomainFitSeen)
		fmt.Fprintf(&b, "- role_fit: %.2f (95%% %.2f-%.2f; p %.3f)\n", s.EngFitAUC.RoleFit, s.EngFitAUC.RoleFitLo, s.EngFitAUC.RoleFitHi, s.EngFitAUC.RoleFitP)
		fmt.Fprintf(&b, "- domain_fit: %.2f (95%% %.2f-%.2f; p %.3f)\n", s.EngFitAUC.DomainFit, s.EngFitAUC.DomainFitLo, s.EngFitAUC.DomainFitHi, s.EngFitAUC.DomainFitP)
	}
	b.WriteString(s.Variant.Markdown("role_fit", "Relevance"))
	return b.String()
}
