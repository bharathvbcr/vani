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

func stageRank(stage string) int {
	switch stage {
	case StageDeterministic:
		return 1
	case StageEmbedding:
		return 2
	case StageRework:
		return 3
	default:
		return 0
	}
}

func matchesScope(lbl FieldLabel, f ObservedField) bool {
	if lbl.Step > 0 && f.Step != lbl.Step {
		return false
	}
	if lbl.Section != "" && f.Section != lbl.Section {
		return false
	}
	if lbl.Entry > 0 && f.Entry != lbl.Entry {
		return false
	}
	return true
}

func nameMatches(lbl FieldLabel, obsName string) bool {
	if obsName == lbl.MatchName {
		return true
	}
	if lbl.Entry >= 2 {
		suffix := fmt.Sprintf("@%d", lbl.Entry)
		if strings.TrimSuffix(obsName, suffix) == lbl.MatchName {
			return true
		}
	}
	return false
}

func labelMatches(lbl FieldLabel, obsLabel, wantNorm string) bool {
	got := normValue(obsLabel)
	if got == wantNorm {
		return true
	}
	if lbl.Entry >= 2 {
		marker := fmt.Sprintf(" (vani section %d)", lbl.Entry)
		if strings.TrimSuffix(got, marker) == wantNorm {
			return true
		}
	}
	return false
}

func matchObserved(lbl FieldLabel, observed []ObservedField) (ObservedField, bool) {
	if lbl.MatchName != "" {
		for _, f := range observed {
			if !matchesScope(lbl, f) {
				continue
			}
			if nameMatches(lbl, f.Name) {
				return f, true
			}
		}
	}
	if lbl.MatchLabel != "" {
		want := normValue(lbl.MatchLabel)
		for _, f := range observed {
			if !matchesScope(lbl, f) {
				continue
			}
			if labelMatches(lbl, f.Label, want) {
				return f, true
			}
		}
	}
	return ObservedField{}, false
}

func isComplexWidget(lbl FieldLabel) bool {
	return strings.TrimSpace(lbl.Widget) != ""
}

func isRepeaterField(lbl FieldLabel) bool {
	return strings.TrimSpace(lbl.Section) != "" || lbl.Entry > 0
}

func expectedRepeaterSections(truth GroundTruthFile) map[string]int {
	bySection := map[string]map[int]struct{}{}
	for _, lbl := range truth.Fields {
		sec := strings.TrimSpace(lbl.Section)
		if sec == "" || lbl.Entry <= 0 {
			continue
		}
		entries, ok := bySection[sec]
		if !ok {
			entries = map[int]struct{}{}
			bySection[sec] = entries
		}
		entries[lbl.Entry] = struct{}{}
	}
	if len(bySection) == 0 {
		return nil
	}
	out := make(map[string]int, len(bySection))
	for sec, entries := range bySection {
		out[sec] = len(entries)
	}
	return out
}

func applyRepeaterPanels(m *StageMetrics, diags *[]Diagnostic, portal, stage string, panels map[string]int, truth GroundTruthFile) {
	expected := expectedRepeaterSections(truth)
	if len(expected) == 0 {
		return
	}
	sections := make([]string, 0, len(expected))
	for sec := range expected {
		sections = append(sections, sec)
	}
	slices.Sort(sections)

	totalExpected := 0
	totalExpanded := 0
	for _, sec := range sections {
		want := expected[sec]
		totalExpected += want
		if len(panels) > 0 {
			got := panels[sec]
			totalExpanded += got
			if got < want {
				*diags = append(*diags, Diagnostic{
					Portal:   portal,
					Stage:    stage,
					Section:  sec,
					FieldID:  sec,
					Label:    sec,
					Category: CategoryStandard,
					Kind:     "repeater_expansion_miss",
					Reason:   fmt.Sprintf("repeater section %q expanded %d panel(s), expected %d", sec, got, want),
				})
			}
		}
	}
	m.RepeaterEntriesExpected = totalExpected
	if len(panels) > 0 {
		m.RepeaterEntriesExpanded = totalExpanded
	}
}

// ScoreStage scores observed DOM field states for one portal and stage against ground truth.
func ScoreStage(portal, stage string, observed []ObservedField, truth GroundTruthFile) (StageMetrics, []Diagnostic) {
	m := StageMetrics{
		Stage:        stage,
		TotalLabeled: len(truth.Fields),
	}
	var diags []Diagnostic

	expectedSections := expectedRepeaterSections(truth)
	if len(expectedSections) > 0 {
		seenEntries := map[string]map[int]struct{}{}
		for _, f := range observed {
			if f.Section == "" || f.Entry <= 0 {
				continue
			}
			if _, ok := expectedSections[f.Section]; !ok {
				continue
			}
			entries, ok := seenEntries[f.Section]
			if !ok {
				entries = map[int]struct{}{}
				seenEntries[f.Section] = entries
			}
			entries[f.Entry] = struct{}{}
		}
		for sec, want := range expectedSections {
			m.RepeaterEntriesExpected += want
			m.RepeaterEntriesExpanded += len(seenEntries[sec])
		}
	}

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
			m.MissingFields++
			if !lbl.Abstain {
				m.Fillable++
				if lbl.HeldOut {
					m.HeldOutFillable++
				}
				if lbl.ExpectedStage == stage {
					m.StageFillable++
				}
				if lbl.Category == CategoryFileUpload {
					m.FileUploadFillable++
				}
				if isComplexWidget(lbl) {
					m.ComplexWidgetFillable++
				}
				if isRepeaterField(lbl) {
					m.RepeaterFillable++
				}
			} else {
				m.AbstainTotal++
				if lbl.Category == CategoryParserDropzone {
					m.ParserDropzoneTotal++
				}
			}
			diags = append(diags, Diagnostic{
				Portal:   portal,
				Stage:    stage,
				Step:     lbl.Step,
				Section:  lbl.Section,
				Entry:    lbl.Entry,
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
			if lbl.Category == CategoryParserDropzone {
				m.ParserDropzoneTotal++
			}
			if isFilled {
				m.Filled++
				m.Wrong++
				m.AbstainFilled++
				kind := "abstain_filled"
				reason := "no-guessing violation: filled an abstain field"
				if lbl.Category == CategoryParserDropzone {
					m.ParserDropzoneFilled++
					kind = "parser_dropzone_attached"
					reason = "parser-dropzone violation: attached a file to a resume-parser dropzone"
				}
				diags = append(diags, Diagnostic{
					Portal:   portal,
					Stage:    stage,
					Step:     obs.Step,
					Section:  lbl.Section,
					Entry:    lbl.Entry,
					FieldID:  fieldID,
					Label:    obs.Label,
					Category: lbl.Category,
					Kind:     kind,
					Expected: nil,
					Actual:   actual,
					Reason:   reason,
				})
			}
			continue
		}

		m.Fillable++
		if lbl.HeldOut {
			m.HeldOutFillable++
		}
		if lbl.ExpectedStage == stage {
			m.StageFillable++
		}
		if lbl.Category == CategoryFileUpload {
			m.FileUploadFillable++
		}
		if isComplexWidget(lbl) {
			m.ComplexWidgetFillable++
		}
		if isRepeaterField(lbl) {
			m.RepeaterFillable++
		}
		if !isFilled {
			if wantRank := stageRank(lbl.ExpectedStage); wantRank > 0 && stageRank(stage) >= wantRank {
				m.StageRegressions++
				diags = append(diags, Diagnostic{
					Portal:   portal,
					Stage:    stage,
					Step:     obs.Step,
					Section:  lbl.Section,
					Entry:    lbl.Entry,
					FieldID:  fieldID,
					Label:    obs.Label,
					Category: lbl.Category,
					Kind:     "expected_stage_regression",
					Expected: lbl.Expected,
					Reason:   fmt.Sprintf("field expected by stage %q was unfilled at stage %q", lbl.ExpectedStage, stage),
				})
			}
			continue
		}
		m.Filled++
		if valuesMatch(actual, lbl.Expected) {
			m.Correct++
			if lbl.HeldOut {
				m.HeldOutCorrect++
			}
			if lbl.ExpectedStage == stage {
				m.StageCorrect++
			}
			if lbl.Category == CategoryFileUpload {
				m.FileUploadCorrect++
			}
			if isComplexWidget(lbl) {
				m.ComplexWidgetCorrect++
			}
			if isRepeaterField(lbl) {
				m.RepeaterCorrect++
			}
		} else {
			m.Wrong++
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
				Step:     obs.Step,
				Section:  lbl.Section,
				Entry:    lbl.Entry,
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
	if m.StageFillable > 0 {
		m.StageRecall = round4(float64(m.StageCorrect) / float64(m.StageFillable))
	}
	if m.FileUploadFillable > 0 {
		m.FileUploadRecall = round4(float64(m.FileUploadCorrect) / float64(m.FileUploadFillable))
	}
	if m.ParserDropzoneTotal > 0 {
		m.ParserDropzoneAbstainPrecision = round4(float64(m.ParserDropzoneTotal-m.ParserDropzoneFilled) / float64(m.ParserDropzoneTotal))
	} else {
		m.ParserDropzoneAbstainPrecision = 1.0
	}
	if m.ComplexWidgetFillable > 0 {
		m.ComplexWidgetAccuracy = round4(float64(m.ComplexWidgetCorrect) / float64(m.ComplexWidgetFillable))
	}
	if m.RepeaterFillable > 0 {
		m.RepeaterAccuracy = round4(float64(m.RepeaterCorrect) / float64(m.RepeaterFillable))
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
	dst.StageFillable += src.StageFillable
	dst.StageCorrect += src.StageCorrect
	dst.MissingFields += src.MissingFields
	dst.StageRegressions += src.StageRegressions
	dst.FileUploadFillable += src.FileUploadFillable
	dst.FileUploadCorrect += src.FileUploadCorrect
	dst.ParserDropzoneTotal += src.ParserDropzoneTotal
	dst.ParserDropzoneFilled += src.ParserDropzoneFilled
	dst.ComplexWidgetFillable += src.ComplexWidgetFillable
	dst.ComplexWidgetCorrect += src.ComplexWidgetCorrect
	dst.RepeaterEntriesExpected += src.RepeaterEntriesExpected
	dst.RepeaterEntriesExpanded += src.RepeaterEntriesExpanded
	dst.RepeaterFillable += src.RepeaterFillable
	dst.RepeaterCorrect += src.RepeaterCorrect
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

// stageFloorFailures checks one aggregate stage recall floor: 0 turns it off, and a
// positive floor over a zero denominator fails as unchecked.
func stageFloorFailures(m StageMetrics, flag string, floor float64) []string {
	switch {
	case floor <= 0:
		return nil
	case m.Fillable == 0:
		return []string{fmt.Sprintf("aggregate stage=%s has no fillable labelled field: %s=%.4f cannot be checked", m.Stage, flag, floor)}
	case m.Recall < floor:
		return []string{fmt.Sprintf("aggregate stage=%s recall=%.4f < %s=%.4f", m.Stage, m.Recall, flag, floor)}
	}
	return nil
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
			if cfg.FailOnParserDropzoneAttach && st.ParserDropzoneFilled > 0 {
				failures = append(failures, fmt.Sprintf("portal=%s stage=%s invariant=no_parser_dropzone_attach: attached to %d parser dropzone(s)", p.Portal, st.Stage, st.ParserDropzoneFilled))
			}
			if cfg.FailOnLegalWrong && st.LegalWrong > 0 {
				failures = append(failures, fmt.Sprintf("portal=%s stage=%s invariant=no_guessing: %d wrong fill(s) on legal/work_authorization field(s)", p.Portal, st.Stage, st.LegalWrong))
			}
			if cfg.FailOnRepeaterExpansionMiss && st.RepeaterEntriesExpected > 0 && st.RepeaterEntriesExpanded < st.RepeaterEntriesExpected {
				failures = append(failures, fmt.Sprintf("portal=%s stage=%s invariant=repeater_expansion: expanded %d/%d repeater panel(s)", p.Portal, st.Stage, st.RepeaterEntriesExpanded, st.RepeaterEntriesExpected))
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
		switch {
		case cfg.MinPortalDeterministicRecall <= 0:
		case p.Deterministic.Fillable == 0:
			failures = append(failures, fmt.Sprintf("portal=%s stage=deterministic has no fillable labelled field: min_portal_det_recall=%.4f cannot be checked", p.Portal, cfg.MinPortalDeterministicRecall))
		case p.Deterministic.Recall < cfg.MinPortalDeterministicRecall:
			failures = append(failures, fmt.Sprintf("portal=%s stage=deterministic recall=%.4f < min_portal_det_recall=%.4f", p.Portal, p.Deterministic.Recall, cfg.MinPortalDeterministicRecall))
		}
		switch {
		case cfg.MinPortalEmbeddingRecall <= 0:
		case p.Embedding.Fillable == 0:
			failures = append(failures, fmt.Sprintf("portal=%s stage=embedding has no fillable labelled field: min_portal_emb_recall=%.4f cannot be checked", p.Portal, cfg.MinPortalEmbeddingRecall))
		case p.Embedding.Recall < cfg.MinPortalEmbeddingRecall:
			failures = append(failures, fmt.Sprintf("portal=%s stage=embedding recall=%.4f < min_portal_emb_recall=%.4f", p.Portal, p.Embedding.Recall, cfg.MinPortalEmbeddingRecall))
		}
		switch {
		case cfg.MinPortalEmbeddingRecall <= 0:
		case p.Embedding.StageFillable == 0:
			failures = append(failures, fmt.Sprintf("portal=%s stage=embedding has no stage-specific labelled field: min_portal_emb_recall=%.4f cannot be checked", p.Portal, cfg.MinPortalEmbeddingRecall))
		case p.Embedding.StageRecall < cfg.MinPortalEmbeddingRecall:
			failures = append(failures, fmt.Sprintf("portal=%s stage=embedding stage_recall=%.4f < min_portal_emb_recall=%.4f", p.Portal, p.Embedding.StageRecall, cfg.MinPortalEmbeddingRecall))
		}
		switch {
		case cfg.MinPortalRecall <= 0:
		case p.Rework.Fillable == 0:
			// Nothing to measure is a check that could not run, not a pass.
			failures = append(failures, fmt.Sprintf("portal=%s stage=rework has no fillable labelled field: min_portal_recall=%.4f cannot be checked", p.Portal, cfg.MinPortalRecall))
		case p.Rework.Recall < cfg.MinPortalRecall:
			failures = append(failures, fmt.Sprintf("portal=%s stage=rework recall=%.4f < min_portal_recall=%.4f", p.Portal, p.Rework.Recall, cfg.MinPortalRecall))
		}
		switch {
		case cfg.MinPortalRecall <= 0:
		case p.Rework.StageFillable == 0:
			failures = append(failures, fmt.Sprintf("portal=%s stage=rework has no stage-specific labelled field: min_portal_recall=%.4f cannot be checked", p.Portal, cfg.MinPortalRecall))
		case p.Rework.StageRecall < cfg.MinPortalRecall:
			failures = append(failures, fmt.Sprintf("portal=%s stage=rework stage_recall=%.4f < min_portal_recall=%.4f", p.Portal, p.Rework.StageRecall, cfg.MinPortalRecall))
		}
		switch {
		case cfg.MinPortalHeldOutRecall <= 0:
		case p.Rework.HeldOutFillable == 0:
			failures = append(failures, fmt.Sprintf("portal=%s stage=rework has no held-out labelled field: min_portal_held_out_recall=%.4f cannot be checked", p.Portal, cfg.MinPortalHeldOutRecall))
		case p.Rework.HeldOutRecall < cfg.MinPortalHeldOutRecall:
			failures = append(failures, fmt.Sprintf("portal=%s stage=rework held_out_recall=%.4f < min_portal_held_out_recall=%.4f", p.Portal, p.Rework.HeldOutRecall, cfg.MinPortalHeldOutRecall))
		}
		for _, d := range p.Diagnostics {
			isBlocking := d.Kind == "abstain_filled" ||
				d.Kind == "parser_dropzone_attached" ||
				d.Kind == "legal_wrong_fill" ||
				d.Kind == "wrong_fill" ||
				d.Kind == "personal_leak" ||
				d.Kind == "proposal_rejected" ||
				d.Kind == "step_request_missing" ||
				(cfg.FailOnMissingField && d.Kind == "missing_field") ||
				(cfg.FailOnExpectedStageRegression && d.Kind == "expected_stage_regression") ||
				(cfg.FailOnRepeaterExpansionMiss && d.Kind == "repeater_expansion_miss")
			if isBlocking {
				var loc strings.Builder
				fmt.Fprintf(&loc, "diagnostic portal=%s stage=%s", d.Portal, d.Stage)
				if d.Step > 0 {
					fmt.Fprintf(&loc, " step=%d", d.Step)
				}
				if d.Section != "" {
					fmt.Fprintf(&loc, " section=%s", d.Section)
				}
				if d.Entry > 0 {
					fmt.Fprintf(&loc, " entry=%d", d.Entry)
				}
				fmt.Fprintf(&loc, " field=%s label=%q kind=%s: %s", d.FieldID, d.Label, d.Kind, d.Reason)
				failures = append(failures, loc.String())
			}
		}
	}

	// A positive stage floor with no fillable field to measure is a check that could not run, not a pass.
	failures = append(failures, stageFloorFailures(sc.Aggregate.Deterministic, "min_det_recall", cfg.MinDeterministicRecall)...)
	failures = append(failures, stageFloorFailures(sc.Aggregate.Embedding, "min_emb_recall", cfg.MinEmbeddingRecall)...)

	final := sc.Aggregate.Rework
	if final.Precision < cfg.MinPrecision {
		failures = append(failures, fmt.Sprintf("aggregate stage=rework precision=%.4f < min_precision=%.4f", final.Precision, cfg.MinPrecision))
	}
	if final.Recall < cfg.MinRecall {
		failures = append(failures, fmt.Sprintf("aggregate stage=rework recall=%.4f < min_recall=%.4f", final.Recall, cfg.MinRecall))
	}
	switch {
	case cfg.MinHeldOutRecall <= 0:
	case final.HeldOutFillable == 0:
		failures = append(failures, fmt.Sprintf("aggregate stage=rework has no held-out labelled field: min_held_out_recall=%.4f cannot be checked", cfg.MinHeldOutRecall))
	case final.HeldOutRecall < cfg.MinHeldOutRecall:
		failures = append(failures, fmt.Sprintf("aggregate stage=rework held_out_recall=%.4f < min_held_out_recall=%.4f", final.HeldOutRecall, cfg.MinHeldOutRecall))
	}
	switch {
	case cfg.MinFileAttachRecall <= 0:
	case final.FileUploadFillable == 0:
		failures = append(failures, fmt.Sprintf("aggregate stage=rework has no file_upload labelled field: min_file_attach_recall=%.4f cannot be checked", cfg.MinFileAttachRecall))
	case final.FileUploadRecall < cfg.MinFileAttachRecall:
		failures = append(failures, fmt.Sprintf("aggregate stage=rework file_upload_recall=%.4f < min_file_attach_recall=%.4f", final.FileUploadRecall, cfg.MinFileAttachRecall))
	}
	switch {
	case cfg.MinComplexWidgetAccuracy <= 0:
	case final.ComplexWidgetFillable == 0:
		failures = append(failures, fmt.Sprintf("aggregate stage=rework has no complex_widget labelled field: min_complex_widget_accuracy=%.4f cannot be checked", cfg.MinComplexWidgetAccuracy))
	case final.ComplexWidgetAccuracy < cfg.MinComplexWidgetAccuracy:
		failures = append(failures, fmt.Sprintf("aggregate stage=rework complex_widget_accuracy=%.4f < min_complex_widget_accuracy=%.4f", final.ComplexWidgetAccuracy, cfg.MinComplexWidgetAccuracy))
	}
	switch {
	case cfg.MinRepeaterAccuracy <= 0:
	case final.RepeaterFillable == 0:
		failures = append(failures, fmt.Sprintf("aggregate stage=rework has no repeater labelled field: min_repeater_accuracy=%.4f cannot be checked", cfg.MinRepeaterAccuracy))
	case final.RepeaterAccuracy < cfg.MinRepeaterAccuracy:
		failures = append(failures, fmt.Sprintf("aggregate stage=rework repeater_accuracy=%.4f < min_repeater_accuracy=%.4f", final.RepeaterAccuracy, cfg.MinRepeaterAccuracy))
	}
	if final.Wrong > cfg.MaxWrongFills {
		failures = append(failures, fmt.Sprintf("aggregate stage=rework wrong_fills=%d > max_wrong_fills=%d", final.Wrong, cfg.MaxWrongFills))
	}

	return GateResult{
		Passed:   len(failures) == 0,
		Failures: failures,
	}
}
