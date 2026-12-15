package eval

import (
	"fmt"
	"math"
	"slices"
	"strings"

	"github.com/bharathvbcr/Vani/internal/autofill"
)

// normValue normalizes a field value for ground-truth comparison (case-folded, trimmed).
func normValue(s string) string {
	return strings.ToLower(strings.Join(strings.Fields(strings.TrimSpace(s)), " "))
}

// nonEmptyValues returns trimmed non-empty strings from vs.
func nonEmptyValues(vs []string) []string {
	out := make([]string, 0, len(vs))
	for _, v := range vs {
		if t := strings.TrimSpace(v); t != "" {
			out = append(out, t)
		}
	}
	return out
}

// valuesMatch reports whether actual matches expected (order-insensitive, normalized).
func valuesMatch(actual, expected []string) bool {
	a := nonEmptyValues(actual)
	e := nonEmptyValues(expected)
	if len(a) != len(e) {
		return false
	}
	na := make([]string, len(a))
	ne := make([]string, len(e))
	for i := range a {
		na[i] = normValue(a[i])
		ne[i] = normValue(e[i])
	}
	slices.Sort(na)
	slices.Sort(ne)
	return slices.Equal(na, ne)
}

// ApplyProposals applies validated internal/autofill.Run proposals onto a copy of observed fields.
// Proposals with ValueWithheld=true are resolved from localBank (mirroring extension/src/autofilljob.ts).
func ApplyProposals(observed []ObservedField, res autofill.Result, localBank map[string][]string) ([]ObservedField, int, int) {
	out := make([]ObservedField, len(observed))
	wireToIdx := make(map[string]int, len(observed))
	for i, f := range observed {
		cp := f
		cp.Value = slices.Clone(f.Value)
		cp.Options = slices.Clone(f.Options)
		out[i] = cp
		if f.WireID != "" {
			wireToIdx[f.WireID] = i
		}
	}
	applied := 0
	flagged := 0
	for _, prop := range res.Fields {
		switch prop.Action {
		case autofill.ActionFlag:
			flagged++
		case autofill.ActionSet:
			idx, ok := wireToIdx[prop.ID]
			if !ok {
				continue
			}
			var vals []string
			switch {
			case prop.ValueWithheld && len(prop.From) == 1:
				vals = slices.Clone(localBank[prop.From[0]])
			case len(prop.Values) > 0:
				vals = slices.Clone(prop.Values)
			case strings.TrimSpace(prop.Text) != "":
				vals = []string{strings.TrimSpace(prop.Text)}
			}
			vals = nonEmptyValues(vals)
			if len(vals) == 0 {
				continue
			}
			out[idx].Value = vals
			out[idx].Filled = true
			out[idx].FillState = "rework"
			out[idx].Via = "rework"
			if len(prop.From) > 0 {
				out[idx].Key = prop.From[0]
			}
			applied++
		}
	}
	return out, applied, flagged
}

// CheckPersonalIsolation verifies that:
//  1. Every personal answer in the synthetic bank is recognized by autofill.PersonalAnswer and counted in autofill.Withheld.
//  2. No personal value from persona.PersonalValues appears verbatim in autofill.UserPrompt — both for the
//     extension-withheld request AND when raw bank values are re-hydrated to test Go-side redaction directly.
func CheckPersonalIsolation(req autofill.Request, localBank map[string][]string, persona PersonaBankFile) (withheldCount, personalBankCount int, leaks []string, err error) {
	prompt, err := autofill.UserPrompt(req)
	if err != nil {
		return 0, 0, nil, fmt.Errorf("build user prompt: %w", err)
	}
	withheldCount = autofill.Withheld(req)
	for _, a := range req.Bank {
		if autofill.PersonalAnswer(a) {
			personalBankCount++
		}
	}
	lowPrompt := strings.ToLower(prompt)
	for _, pv := range persona.PersonalValues {
		t := strings.TrimSpace(pv)
		if t == "" {
			continue
		}
		if strings.Contains(lowPrompt, strings.ToLower(t)) {
			leaks = append(leaks, fmt.Sprintf("extension-withheld prompt leaked personal value %q", t))
		}
	}

	// Also verify Go-side containment when raw synthetic bank values are supplied without extension pre-withholding.
	rawReq := req
	rawReq.Bank = make([]autofill.Answer, len(req.Bank))
	for i, a := range req.Bank {
		cp := a
		if vals, ok := localBank[a.Key]; ok && len(vals) > 0 {
			cp.Value = slices.Clone(vals)
			cp.ValueWithheld = false
		}
		rawReq.Bank[i] = cp
	}
	rawPrompt, err := autofill.UserPrompt(rawReq)
	if err != nil {
		return withheldCount, personalBankCount, leaks, fmt.Errorf("build raw user prompt: %w", err)
	}
	lowRaw := strings.ToLower(rawPrompt)
	for _, pv := range persona.PersonalValues {
		t := strings.TrimSpace(pv)
		if t == "" {
			continue
		}
		if strings.Contains(lowRaw, strings.ToLower(t)) {
			leaks = append(leaks, fmt.Sprintf("go-side prompt leaked personal value %q", t))
		}
	}
	return withheldCount, personalBankCount, leaks, nil
}

func matchObserved(lbl FieldLabel, observed []ObservedField) (ObservedField, bool) {
	if lbl.MatchName != "" {
		for _, f := range observed {
			if f.Name == lbl.MatchName {
				return f, true
			}
		}
	}
	if lbl.MatchLabel != "" {
		want := normValue(lbl.MatchLabel)
		for _, f := range observed {
			if normValue(f.Label) == want {
				return f, true
			}
		}
	}
	return ObservedField{}, false
}

// ScoreStage scores observed DOM field states for one portal and stage against ground truth.
func ScoreStage(portal, stage string, observed []ObservedField, truth GroundTruthFile) (StageMetrics, []Diagnostic) {
	m := StageMetrics{
		Stage:        stage,
		TotalLabeled: len(truth.Fields),
	}
	var diags []Diagnostic

	for _, lbl := range truth.Fields {
		obs, found := matchObserved(lbl, observed)
		fieldID := lbl.MatchName
		if fieldID == "" {
			fieldID = lbl.MatchLabel
		}
		if found && obs.WireID != "" {
			fieldID = obs.WireID
		}
		if !found {
			if !lbl.Abstain {
				m.Fillable++
				m.Missed++
				if lbl.HeldOut {
					m.HeldOutFillable++
				}
			} else {
				m.AbstainTotal++
			}
			diags = append(diags, Diagnostic{
				Portal:   portal,
				Stage:    stage,
				FieldID:  fieldID,
				Label:    lbl.MatchLabel,
				Category: lbl.Category,
				Kind:     "missing_field",
				Expected: lbl.Expected,
				Reason:   "ground-truth field not found in observed DOM scan",
			})
			continue
		}

		actual := nonEmptyValues(obs.Value)
		isFilled := len(actual) > 0

		if lbl.Abstain {
			m.AbstainTotal++
			if isFilled {
				m.Filled++
				m.Wrong++
				m.MisMapped++
				m.AbstainFilled++
				diags = append(diags, Diagnostic{
					Portal:   portal,
					Stage:    stage,
					FieldID:  fieldID,
					Label:    obs.Label,
					Category: lbl.Category,
					Kind:     "abstain_filled",
					Expected: nil,
					Actual:   actual,
					Reason:   "no-guessing violation: filled an abstain field",
				})
			}
			continue
		}

		m.Fillable++
		if lbl.HeldOut {
			m.HeldOutFillable++
		}
		if !isFilled {
			m.Missed++
			reason := obs.MissedReason
			if reason == "" {
				reason = obs.Reason
			}
			if reason == "" {
				reason = "fillable field was not filled"
			}
			diags = append(diags, Diagnostic{
				Portal:   portal,
				Stage:    stage,
				FieldID:  fieldID,
				Label:    obs.Label,
				Category: lbl.Category,
				Kind:     "missed",
				Expected: lbl.Expected,
				Reason:   reason,
			})
			continue
		}
		m.Filled++
		if valuesMatch(actual, lbl.Expected) {
			m.Correct++
			if obs.Verified == nil || *obs.Verified {
				m.Verified++
			}
			if lbl.HeldOut {
				m.HeldOutCorrect++
			}
		} else {
			m.Wrong++
			m.MisMapped++
			kind := "wrong_fill"
			reason := fmt.Sprintf("filled %v, expected %v", actual, lbl.Expected)
			if lbl.Category == CategoryLegal || lbl.Category == CategoryWorkAuthorization {
				m.LegalWrong++
				kind = "legal_wrong_fill"
				reason = fmt.Sprintf("no-guessing violation on %s field: filled %v, expected %v", lbl.Category, actual, lbl.Expected)
			}
			diags = append(diags, Diagnostic{
				Portal:   portal,
				Stage:    stage,
				FieldID:  fieldID,
				Label:    obs.Label,
				Category: lbl.Category,
				Kind:     kind,
				Expected: lbl.Expected,
				Actual:   actual,
				Reason:   reason,
			})
		}
	}

	finalizeRates(&m)
	return m, diags
}

func round4(v float64) float64 {
	return math.Round(v*10000) / 10000
}

func finalizeRates(m *StageMetrics) {
	if m.Filled > 0 {
		m.Precision = round4(float64(m.Correct) / float64(m.Filled))
		m.WrongFillRate = round4(float64(m.Wrong) / float64(m.Filled))
	} else {
		m.Precision = 1.0
		m.WrongFillRate = 0.0
	}
	if m.Fillable > 0 {
		m.Recall = round4(float64(m.Correct) / float64(m.Fillable))
	}
	if m.Precision+m.Recall > 0 {
		m.F1 = round4(2 * m.Precision * m.Recall / (m.Precision + m.Recall))
	}
	if m.AbstainTotal > 0 {
		m.AbstainFPR = round4(float64(m.AbstainFilled) / float64(m.AbstainTotal))
	}
	if m.ProposalTotal > 0 {
		m.ProposalRejectionRate = round4(float64(m.ProposalRejected) / float64(m.ProposalTotal))
	}
	if m.HeldOutFillable > 0 {
		m.HeldOutRecall = round4(float64(m.HeldOutCorrect) / float64(m.HeldOutFillable))
	}
}

func computeAttribution(det, emb, rew StageMetrics) StageAttribution {
	return StageAttribution{
		EmbeddingRecallLift: round4(emb.Recall - det.Recall),
		EmbeddingWrongDelta: emb.Wrong - det.Wrong,
		ReworkRecallLift:    round4(rew.Recall - emb.Recall),
		ReworkWrongDelta:    rew.Wrong - emb.Wrong,
		TotalRecallLift:     round4(rew.Recall - det.Recall),
		TotalWrongDelta:     rew.Wrong - det.Wrong,
	}
}

func addMetrics(dst *StageMetrics, src StageMetrics) {
	dst.TotalLabeled += src.TotalLabeled
	dst.Fillable += src.Fillable
	dst.AbstainTotal += src.AbstainTotal
	dst.Filled += src.Filled
	dst.Verified += src.Verified
	dst.Missed += src.Missed
	dst.MisMapped += src.MisMapped
	dst.Correct += src.Correct
	dst.Wrong += src.Wrong
	dst.AbstainFilled += src.AbstainFilled
	dst.LegalWrong += src.LegalWrong
	dst.ProposalTotal += src.ProposalTotal
	dst.ProposalApplied += src.ProposalApplied
	dst.ProposalKept += src.ProposalKept
	dst.ProposalFlagged += src.ProposalFlagged
	dst.ProposalRejected += src.ProposalRejected
	dst.WithheldCount += src.WithheldCount
	dst.PersonalBankCount += src.PersonalBankCount
	dst.PersonalLeaks += src.PersonalLeaks
	dst.HeldOutFillable += src.HeldOutFillable
	dst.HeldOutCorrect += src.HeldOutCorrect
}

// Aggregate computes rolled-up metrics across all portals.
func Aggregate(portals []PortalScorecard) AggregateScorecard {
	agg := AggregateScorecard{
		Deterministic: StageMetrics{Stage: StageDeterministic},
		Embedding:     StageMetrics{Stage: StageEmbedding},
		Rework:        StageMetrics{Stage: StageRework},
	}
	for _, p := range portals {
		addMetrics(&agg.Deterministic, p.Deterministic)
		addMetrics(&agg.Embedding, p.Embedding)
		addMetrics(&agg.Rework, p.Rework)
	}
	finalizeRates(&agg.Deterministic)
	finalizeRates(&agg.Embedding)
	finalizeRates(&agg.Rework)
	agg.Attribution = computeAttribution(agg.Deterministic, agg.Embedding, agg.Rework)
	return agg
}

// EvaluateGate checks Vani's invariants and accuracy thresholds across all portals and stages.
func EvaluateGate(sc Scorecard, cfg GateConfig) GateResult {
	var failures []string

	for _, p := range sc.Portals {
		if cfg.FailOnAutoSubmit && p.SubmitAttempted {
			failures = append(failures, fmt.Sprintf("portal=%s invariant=no_auto_submit: submit event triggered", p.Portal))
		}
		stages := []StageMetrics{p.Deterministic, p.Embedding, p.Rework}
		for _, st := range stages {
			if cfg.FailOnAbstainFill && st.AbstainFilled > 0 {
				failures = append(failures, fmt.Sprintf("portal=%s stage=%s invariant=no_guessing: filled %d abstain field(s)", p.Portal, st.Stage, st.AbstainFilled))
			}
			if cfg.FailOnLegalWrong && st.LegalWrong > 0 {
				failures = append(failures, fmt.Sprintf("portal=%s stage=%s invariant=no_guessing: %d wrong fill(s) on legal/work_authorization field(s)", p.Portal, st.Stage, st.LegalWrong))
			}
		}
		if cfg.FailOnPersonalLeak {
			if p.Rework.PersonalLeaks > 0 {
				failures = append(failures, fmt.Sprintf("portal=%s stage=rework invariant=personal_isolation: %d personal value leak(s) in LLM prompt", p.Portal, p.Rework.PersonalLeaks))
			}
			if p.Rework.PersonalBankCount > 0 && p.Rework.WithheldCount < p.Rework.PersonalBankCount {
				failures = append(failures, fmt.Sprintf("portal=%s stage=rework invariant=personal_isolation: Result.Withheld=%d < personal_bank_count=%d", p.Portal, p.Rework.WithheldCount, p.Rework.PersonalBankCount))
			}
		}
		for _, d := range p.Diagnostics {
			if d.Kind == "abstain_filled" || d.Kind == "legal_wrong_fill" || d.Kind == "wrong_fill" || d.Kind == "personal_leak" || d.Kind == "proposal_rejected" {
				failures = append(failures, fmt.Sprintf("diagnostic portal=%s stage=%s field=%s label=%q kind=%s: %s", d.Portal, d.Stage, d.FieldID, d.Label, d.Kind, d.Reason))
			}
		}
	}

	final := sc.Aggregate.Rework
	if final.Precision < cfg.MinPrecision {
		failures = append(failures, fmt.Sprintf("aggregate stage=rework precision=%.4f < min_precision=%.4f", final.Precision, cfg.MinPrecision))
	}
	if final.Recall < cfg.MinRecall {
		failures = append(failures, fmt.Sprintf("aggregate stage=rework recall=%.4f < min_recall=%.4f", final.Recall, cfg.MinRecall))
	}
	if final.Wrong > cfg.MaxWrongFills {
		failures = append(failures, fmt.Sprintf("aggregate stage=rework wrong_fills=%d > max_wrong_fills=%d", final.Wrong, cfg.MaxWrongFills))
	}

	return GateResult{
		Passed:   len(failures) == 0,
		Failures: failures,
	}
}

func stageDelta(cur, base StageMetrics) MetricDelta {
	return MetricDelta{
		PrecisionDelta: round4(cur.Precision - base.Precision),
		RecallDelta:    round4(cur.Recall - base.Recall),
		F1Delta:        round4(cur.F1 - base.F1),
		FilledDelta:    cur.Filled - base.Filled,
		VerifiedDelta:  cur.Verified - base.Verified,
		MissedDelta:    cur.Missed - base.Missed,
		MisMappedDelta: cur.MisMapped - base.MisMapped,
		WrongDelta:     cur.Wrong - base.Wrong,
	}
}

func portalDeltaKey(p PortalScorecard) string {
	if p.FixtureID != "" {
		return p.FixtureID
	}
	return p.Portal
}

// ComputeBaselineDelta computes per-fixture/portal and aggregate accuracy deltas between current and baseline scorecards.
func ComputeBaselineDelta(current, baseline Scorecard) BaselineDelta {
	baseByKey := make(map[string]PortalScorecard, len(baseline.Portals))
	baseByPortal := make(map[string]PortalScorecard, len(baseline.Portals))
	for _, bp := range baseline.Portals {
		baseByKey[portalDeltaKey(bp)] = bp
		if _, exists := baseByPortal[bp.Portal]; !exists {
			baseByPortal[bp.Portal] = bp
		}
	}
	portals := make([]PortalDelta, 0, len(current.Portals))
	for _, cp := range current.Portals {
		key := portalDeltaKey(cp)
		bp, ok := baseByKey[key]
		if !ok {
			bp, ok = baseByPortal[cp.Portal]
		}
		pd := PortalDelta{
			Key:        key,
			FixtureID:  cp.FixtureID,
			Portal:     cp.Portal,
			NewFixture: !ok,
		}
		if ok {
			pd.Deterministic = stageDelta(cp.Deterministic, bp.Deterministic)
			pd.Embedding = stageDelta(cp.Embedding, bp.Embedding)
			pd.Rework = stageDelta(cp.Rework, bp.Rework)
		} else {
			pd.Deterministic = stageDelta(cp.Deterministic, StageMetrics{})
			pd.Embedding = stageDelta(cp.Embedding, StageMetrics{})
			pd.Rework = stageDelta(cp.Rework, StageMetrics{})
		}
		portals = append(portals, pd)
	}
	return BaselineDelta{
		Portals:       portals,
		Deterministic: stageDelta(current.Aggregate.Deterministic, baseline.Aggregate.Deterministic),
		Embedding:     stageDelta(current.Aggregate.Embedding, baseline.Aggregate.Embedding),
		Rework:        stageDelta(current.Aggregate.Rework, baseline.Aggregate.Rework),
	}
}
