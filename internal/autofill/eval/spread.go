package eval

import (
	"cmp"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

// LoadScorecardsDir reads and validates every *.json scorecard file in dir (sorted by filename).
func LoadScorecardsDir(dir string) ([]Scorecard, []string, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, nil, fmt.Errorf("spread: read dir %s: %w", dir, err)
	}
	var names []string
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(strings.ToLower(e.Name()), ".json") {
			continue
		}
		names = append(names, e.Name())
	}
	slices.Sort(names)
	if len(names) == 0 {
		return nil, nil, fmt.Errorf("spread: directory %s contains no scorecard JSON files", dir)
	}

	runs := make([]Scorecard, 0, len(names))
	for _, name := range names {
		path := filepath.Join(dir, name)
		sc, err := LoadBaseline(path)
		if err != nil {
			return nil, nil, fmt.Errorf("spread: load %s: %w", name, err)
		}
		runs = append(runs, sc)
	}
	return runs, names, nil
}

// ComputeMetricSpread returns min, max, range, and population standard deviation for vals.
func ComputeMetricSpread(vals []float64) MetricSpread {
	if len(vals) == 0 {
		return MetricSpread{}
	}
	minV, maxV := vals[0], vals[0]
	sum := 0.0
	for _, v := range vals {
		if v < minV {
			minV = v
		}
		if v > maxV {
			maxV = v
		}
		sum += v
	}
	mean := sum / float64(len(vals))
	var sqDiff float64
	for _, v := range vals {
		d := v - mean
		sqDiff += d * d
	}
	stdDev := math.Sqrt(sqDiff / float64(len(vals)))
	return MetricSpread{
		Min:    round4(minV),
		Max:    round4(maxV),
		Range:  round4(maxV - minV),
		StdDev: round4(stdDev),
	}
}

func meanFloat(vals []float64) float64 {
	if len(vals) == 0 {
		return 0
	}
	sum := 0.0
	for _, v := range vals {
		sum += v
	}
	return round4(sum / float64(len(vals)))
}

func meanInt(vals []int) int {
	if len(vals) == 0 {
		return 0
	}
	sum := 0
	for _, v := range vals {
		sum += v
	}
	return int(math.Round(float64(sum) / float64(len(vals))))
}

func maxInt(vals []int) int {
	if len(vals) == 0 {
		return 0
	}
	m := vals[0]
	for _, v := range vals[1:] {
		if v > m {
			m = v
		}
	}
	return m
}

func aggregateStageMetrics(stage string, samples []StageMetrics) StageMetrics {
	n := len(samples)
	if n == 0 {
		return StageMetrics{Stage: stage}
	}

	totalLabeled := make([]int, n)
	fillable := make([]int, n)
	abstainTotal := make([]int, n)
	filled := make([]int, n)
	correct := make([]int, n)
	verified := make([]int, n)
	wrong := make([]int, n)
	misMapped := make([]int, n)
	abstainFilled := make([]int, n)
	legalWrong := make([]int, n)
	precision := make([]float64, n)
	recall := make([]float64, n)
	f1 := make([]float64, n)
	wrongFillRate := make([]float64, n)
	abstainFPR := make([]float64, n)
	propTotal := make([]int, n)
	propApplied := make([]int, n)
	propKept := make([]int, n)
	propFlagged := make([]int, n)
	propRejected := make([]int, n)
	propRejRate := make([]float64, n)
	withheld := make([]int, n)
	personalBank := make([]int, n)
	personalLeaks := make([]int, n)
	heldOutFillable := make([]int, n)
	heldOutCorrect := make([]int, n)
	heldOutRecall := make([]float64, n)
	stageFillable := make([]int, n)
	stageCorrect := make([]int, n)
	stageRecall := make([]float64, n)
	missingFields := make([]int, n)
	stageRegressions := make([]int, n)
	fileUploadFillable := make([]int, n)
	fileUploadCorrect := make([]int, n)
	fileUploadRecall := make([]float64, n)
	dropzoneTotal := make([]int, n)
	dropzoneFilled := make([]int, n)
	dropzonePrec := make([]float64, n)
	widgetFillable := make([]int, n)
	widgetCorrect := make([]int, n)
	widgetAcc := make([]float64, n)

	for i, s := range samples {
		totalLabeled[i] = s.TotalLabeled
		fillable[i] = s.Fillable
		abstainTotal[i] = s.AbstainTotal
		filled[i] = s.Filled
		correct[i] = s.Correct
		v := s.Verified
		if v == 0 && s.Correct > 0 {
			v = s.Correct
		}
		verified[i] = v
		wrong[i] = s.Wrong
		mm := s.MisMapped
		if mm == 0 && s.Wrong > s.AbstainFilled {
			mm = s.Wrong - s.AbstainFilled
		}
		misMapped[i] = mm
		abstainFilled[i] = s.AbstainFilled
		legalWrong[i] = s.LegalWrong
		precision[i] = s.Precision
		recall[i] = s.Recall
		f1[i] = s.F1
		wrongFillRate[i] = s.WrongFillRate
		abstainFPR[i] = s.AbstainFPR
		propTotal[i] = s.ProposalTotal
		propApplied[i] = s.ProposalApplied
		propKept[i] = s.ProposalKept
		propFlagged[i] = s.ProposalFlagged
		propRejected[i] = s.ProposalRejected
		propRejRate[i] = s.ProposalRejectionRate
		withheld[i] = s.WithheldCount
		personalBank[i] = s.PersonalBankCount
		personalLeaks[i] = s.PersonalLeaks
		heldOutFillable[i] = s.HeldOutFillable
		heldOutCorrect[i] = s.HeldOutCorrect
		heldOutRecall[i] = s.HeldOutRecall
		stageFillable[i] = s.StageFillable
		stageCorrect[i] = s.StageCorrect
		stageRecall[i] = s.StageRecall
		missingFields[i] = s.MissingFields
		stageRegressions[i] = s.StageRegressions
		fileUploadFillable[i] = s.FileUploadFillable
		fileUploadCorrect[i] = s.FileUploadCorrect
		fileUploadRecall[i] = s.FileUploadRecall
		dropzoneTotal[i] = s.ParserDropzoneTotal
		dropzoneFilled[i] = s.ParserDropzoneFilled
		dropzonePrec[i] = s.ParserDropzoneAbstainPrecision
		widgetFillable[i] = s.ComplexWidgetFillable
		widgetCorrect[i] = s.ComplexWidgetCorrect
		widgetAcc[i] = s.ComplexWidgetAccuracy
	}

	sp := ComputeMetricSpread(recall)
	return StageMetrics{
		Stage:                          stage,
		TotalLabeled:                   meanInt(totalLabeled),
		Fillable:                       meanInt(fillable),
		AbstainTotal:                   meanInt(abstainTotal),
		Filled:                         meanInt(filled),
		Correct:                        meanInt(correct),
		Verified:                       meanInt(verified),
		Wrong:                          maxInt(wrong),
		MisMapped:                      maxInt(misMapped),
		AbstainFilled:                  maxInt(abstainFilled),
		LegalWrong:                     maxInt(legalWrong),
		Precision:                      meanFloat(precision),
		Recall:                         meanFloat(recall),
		F1:                             meanFloat(f1),
		WrongFillRate:                  meanFloat(wrongFillRate),
		AbstainFPR:                     meanFloat(abstainFPR),
		RecallSpread:                   &sp,
		ProposalTotal:                  meanInt(propTotal),
		ProposalApplied:                meanInt(propApplied),
		ProposalKept:                   meanInt(propKept),
		ProposalFlagged:                meanInt(propFlagged),
		ProposalRejected:               maxInt(propRejected),
		ProposalRejectionRate:          meanFloat(propRejRate),
		WithheldCount:                  meanInt(withheld),
		PersonalBankCount:              meanInt(personalBank),
		PersonalLeaks:                  maxInt(personalLeaks),
		HeldOutFillable:                meanInt(heldOutFillable),
		HeldOutCorrect:                 meanInt(heldOutCorrect),
		HeldOutRecall:                  meanFloat(heldOutRecall),
		StageFillable:                  meanInt(stageFillable),
		StageCorrect:                   meanInt(stageCorrect),
		StageRecall:                    meanFloat(stageRecall),
		MissingFields:                  maxInt(missingFields),
		StageRegressions:               maxInt(stageRegressions),
		FileUploadFillable:             meanInt(fileUploadFillable),
		FileUploadCorrect:              meanInt(fileUploadCorrect),
		FileUploadRecall:               meanFloat(fileUploadRecall),
		ParserDropzoneTotal:            meanInt(dropzoneTotal),
		ParserDropzoneFilled:           maxInt(dropzoneFilled),
		ParserDropzoneAbstainPrecision: meanFloat(dropzonePrec),
		ComplexWidgetFillable:          meanInt(widgetFillable),
		ComplexWidgetCorrect:           meanInt(widgetCorrect),
		ComplexWidgetAccuracy:          meanFloat(widgetAcc),
	}
}

// AggregateScorecards combines multiple single-run scorecards into a unified spread scorecard
// and checks that no portal or aggregate stage recall range exceeds maxRecallSpread.
func AggregateScorecards(runs []Scorecard, sources []string, maxRecallSpread float64) (Scorecard, error) {
	if len(runs) == 0 {
		return Scorecard{}, fmt.Errorf("spread: no scorecards to aggregate")
	}
	if math.IsNaN(maxRecallSpread) || math.IsInf(maxRecallSpread, 0) || maxRecallSpread < 0 || maxRecallSpread > 1 {
		return Scorecard{}, fmt.Errorf("spread: maxRecallSpread=%v must be a finite rate in [0, 1]", maxRecallSpread)
	}

	mode := runs[0].Mode
	portalSamples := map[string][]PortalScorecard{}
	for _, r := range runs {
		if r.Mode != "" && mode != "" && r.Mode != mode {
			mode = "mixed"
		}
		for _, p := range r.Portals {
			portalSamples[p.Portal] = append(portalSamples[p.Portal], p)
		}
	}

	var portalNames []string
	for name := range portalSamples {
		portalNames = append(portalNames, name)
	}
	slices.Sort(portalNames)

	var failures []string
	for i, r := range runs {
		label := fmt.Sprintf("run[%d]", i)
		if i < len(sources) && sources[i] != "" {
			label = sources[i]
		}
		if !r.Gate.Passed {
			if len(r.Gate.Failures) == 0 {
				failures = append(failures, fmt.Sprintf("run=%s gate failed", label))
			} else {
				for _, f := range r.Gate.Failures {
					failures = append(failures, fmt.Sprintf("run=%s %s", label, f))
				}
			}
		}
	}

	const eps = 1e-9
	maxRange := 0.0
	checkSpread := func(scope, stage string, sp *MetricSpread) {
		if sp == nil {
			return
		}
		if sp.Range > maxRange {
			maxRange = sp.Range
		}
		if sp.Range > maxRecallSpread+eps {
			failures = append(failures, fmt.Sprintf(
				"spread gate failed %s stage=%s recall_range=%.4f (min=%.4f max=%.4f std_dev=%.4f) > max_recall_spread=%.4f",
				scope, stage, sp.Range, sp.Min, sp.Max, sp.StdDev, maxRecallSpread,
			))
		}
	}

	portals := make([]PortalScorecard, 0, len(portalNames))
	for _, name := range portalNames {
		samples := portalSamples[name]
		if len(samples) != len(runs) {
			failures = append(failures, fmt.Sprintf("spread coverage mismatch portal=%s present in %d/%d runs", name, len(samples), len(runs)))
		}
		detSamples := make([]StageMetrics, len(samples))
		embSamples := make([]StageMetrics, len(samples))
		rewSamples := make([]StageMetrics, len(samples))
		submitAttempted := false
		var diags []Diagnostic
		for i, s := range samples {
			detSamples[i] = s.Deterministic
			embSamples[i] = s.Embedding
			rewSamples[i] = s.Rework
			submitAttempted = submitAttempted || s.SubmitAttempted
			diags = append(diags, s.Diagnostics...)
		}
		det := aggregateStageMetrics(StageDeterministic, detSamples)
		emb := aggregateStageMetrics(StageEmbedding, embSamples)
		rew := aggregateStageMetrics(StageRework, rewSamples)
		scope := "portal=" + name
		checkSpread(scope, StageDeterministic, det.RecallSpread)
		checkSpread(scope, StageEmbedding, emb.RecallSpread)
		checkSpread(scope, StageRework, rew.RecallSpread)

		first := samples[0]
		portals = append(portals, PortalScorecard{
			Portal:          name,
			Fixture:         first.Fixture,
			Host:            first.Host,
			Mode:            mode,
			SubmitAttempted: submitAttempted,
			Deterministic:   det,
			Embedding:       emb,
			Rework:          rew,
			Attribution:     computeAttribution(det, emb, rew),
			Diagnostics:     diags,
		})
	}
	slices.SortFunc(portals, func(a, b PortalScorecard) int { return cmp.Compare(a.Portal, b.Portal) })

	aggDetSamples := make([]StageMetrics, len(runs))
	aggEmbSamples := make([]StageMetrics, len(runs))
	aggRewSamples := make([]StageMetrics, len(runs))
	for i, r := range runs {
		aggDetSamples[i] = r.Aggregate.Deterministic
		aggEmbSamples[i] = r.Aggregate.Embedding
		aggRewSamples[i] = r.Aggregate.Rework
	}
	aggDet := aggregateStageMetrics(StageDeterministic, aggDetSamples)
	aggEmb := aggregateStageMetrics(StageEmbedding, aggEmbSamples)
	aggRew := aggregateStageMetrics(StageRework, aggRewSamples)
	checkSpread("aggregate", StageDeterministic, aggDet.RecallSpread)
	checkSpread("aggregate", StageEmbedding, aggEmb.RecallSpread)
	checkSpread("aggregate", StageRework, aggRew.RecallSpread)

	var srcs []string
	if len(sources) > 0 {
		srcs = slices.Clone(sources)
	}
	sc := Scorecard{
		Version:  1,
		Mode:     mode,
		RunCount: len(runs),
		Spread: &SpreadSummary{
			RunCount:       len(runs),
			Sources:        srcs,
			MaxRecallRange: round4(maxRange),
			Deterministic:  *aggDet.RecallSpread,
			Embedding:      *aggEmb.RecallSpread,
			Rework:         *aggRew.RecallSpread,
		},
		Portals: portals,
		Aggregate: AggregateScorecard{
			Deterministic: aggDet,
			Embedding:     aggEmb,
			Rework:        aggRew,
			Attribution:   computeAttribution(aggDet, aggEmb, aggRew),
		},
		Gate: GateResult{
			Passed:   len(failures) == 0,
			Failures: failures,
		},
	}
	return sc, nil
}
