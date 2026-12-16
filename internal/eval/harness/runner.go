package harness

import (
	"context"
	"fmt"
	"math"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/bharathvbcr/Vani/internal/decide/jdtriage"
	"github.com/bharathvbcr/Vani/internal/digest"
	"github.com/bharathvbcr/Vani/internal/eval"
	"github.com/bharathvbcr/Vani/internal/jobinsight"
	"github.com/bharathvbcr/Vani/internal/ledger"
	"github.com/bharathvbcr/Vani/internal/marks"
	"github.com/bharathvbcr/Vani/internal/pipeline"
	"github.com/bharathvbcr/Vani/internal/posting"
	"github.com/bharathvbcr/Vani/internal/rankfit"
	"github.com/bharathvbcr/decide"
)

var (
	stage1FixedNow = time.Date(2026, 11, 1, 12, 0, 0, 0, time.UTC)
	stage2FixedNow = time.Date(2026, 1, 15, 12, 0, 0, 0, time.UTC)
)

// RunOptions controls optional behaviors of Run.
type RunOptions struct {
	IncludeSensitivity bool
	// OverrideFittedWeights, when non-nil, replaces the fitted weights in
	// Stage 3 before reranking the digest (used by negative sensitivity tests).
	OverrideFittedWeights *jobinsight.Weights
}

// RunFile loads a declarative suite file (including PII hygiene checks) and
// executes all three evaluation stages.
func RunFile(ctx context.Context, path string, opts RunOptions) (Scorecard, error) {
	suite, _, err := LoadSuite(path)
	if err != nil {
		return Scorecard{}, err
	}
	return Run(ctx, suite, opts)
}

// Run executes all three offline evaluation stages deterministically against
// suite using a local loopback MockTransport wired through egress.Doer.
func Run(ctx context.Context, suite Suite, opts RunOptions) (Scorecard, error) {
	if err := suite.Validate(); err != nil {
		return Scorecard{}, fmt.Errorf("harness: invalid suite: %w", err)
	}

	sc := Scorecard{
		SchemaVersion: ScorecardSchemaVersion,
		SuiteName:     suite.Name,
	}

	// Stage 1: Triage replay through MockTransport + egress.Doer.
	st1, wireStats, err := runStage1TriageReplay(ctx, suite)
	if err != nil {
		return Scorecard{}, err
	}
	sc.Wire = wireStats
	sc.Stages = append(sc.Stages, st1)

	// Build shared golden ledger/labels/matcher for Stages 2 and 3.
	golden, err := buildGoldenCorpus(ctx, suite, stage2FixedNow)
	if err != nil {
		return Scorecard{}, err
	}

	// Stage 2: Calibration & digest relevance across role_fit and domain_fit.
	st2, err := runStage2CalibrationRelevance(suite, golden)
	if err != nil {
		return Scorecard{}, err
	}
	sc.Stages = append(sc.Stages, st2)

	// Stage 3: Platt calibration + rankfit.Fit + File.Apply + fitted digest relevance.
	st3, err := runStage3RankFit(suite, golden, opts.OverrideFittedWeights)
	if err != nil {
		return Scorecard{}, err
	}
	sc.Stages = append(sc.Stages, st3)

	if opts.IncludeSensitivity {
		sc.Sensitivity = RunSensitivityChecks(ctx, suite)
	}

	sc.Finalize()
	return sc, nil
}

// runStage1TriageReplay wires MockTransport -> egress.Doer -> jev.Backend &
// llmbackend.Backend -> decide.Router -> jdtriage.Triager (with DomainFitSlot)
// -> pipeline.Runner.
func runStage1TriageReplay(ctx context.Context, suite Suite) (StageResult, WireStats, error) {
	const stageName = "triage_replay"

	mt, err := NewMockTransport()
	if err != nil {
		return StageResult{}, WireStats{}, err
	}
	defer mt.Close()

	for _, p := range suite.TriagePostings {
		if p.OpenRouterWire != nil {
			mt.RegisterOpenRouter(p.Title, *p.OpenRouterWire)
		}
		if p.LLMWire != nil {
			mt.RegisterLLM(p.Title, *p.LLMWire)
		}
	}
	for _, c := range suite.WireLLMCases {
		mt.RegisterLLM(c.Title, c.LLMWire)
	}

	jevBackend, err := mt.NewJevBackend(suite.PrimaryBackend)
	if err != nil {
		return StageResult{}, mt.Stats(), fmt.Errorf("harness: NewJevBackend: %w", err)
	}
	llmBackend, err := mt.NewLLMBackend(suite.LLMBackendName, suite.LLMModel)
	if err != nil {
		return StageResult{}, mt.Stats(), fmt.Errorf("harness: NewLLMBackend: %w", err)
	}

	router := decide.NewRouter(jevBackend, llmBackend)
	router.Timeout = mockHTTPTimeout

	triager := jdtriage.Triager{
		D:             router,
		TargetSummary: suite.TargetSummary,
		ExtraSlots:    []decide.Slot{jdtriage.DomainFitSlot()},
	}

	policy, evalRules := buildTriagePolicies(suite)

	tmpDir, err := os.MkdirTemp("", "vani-harness-stage1-*")
	if err != nil {
		return StageResult{}, mt.Stats(), fmt.Errorf("harness: temp dir: %w", err)
	}
	defer func() { _ = os.RemoveAll(tmpDir) }()

	l, err := ledger.Open(tmpDir)
	if err != nil {
		return StageResult{}, mt.Stats(), fmt.Errorf("harness: ledger.Open: %w", err)
	}
	defer func() { _ = l.Close() }()

	for _, g := range suite.TriagePostings {
		p := posting.Posting{
			Key:         g.Key,
			ATS:         posting.Greenhouse,
			Company:     g.Company,
			Title:       g.Title,
			Location:    g.Location,
			Remote:      g.Remote,
			URL:         "https://example.invalid/jobs/" + string(g.Key),
			Description: g.Description,
			SeenAt:      stage1FixedNow,
		}
		ev := ledger.Event{
			V:       ledger.SchemaVersion,
			At:      stage1FixedNow,
			SeenAt:  stage1FixedNow,
			Key:     g.Key,
			Status:  posting.Live,
			Posting: &p,
			Reason:  "synthetic harness triage ingest",
		}
		if err := l.Append(ctx, ev); err != nil {
			return StageResult{}, mt.Stats(), fmt.Errorf("harness: ledger.Append(%s): %w", g.Key, err)
		}
	}

	runner := &pipeline.Runner{
		Ledger:      l,
		Triager:     triager,
		Policy:      policy,
		Now:         func() time.Time { return stage1FixedNow },
		SkipScoring: true,
		SkipExplain: true,
	}
	for _, g := range suite.TriagePostings {
		if err := runner.Advance(ctx, g.Key); err != nil {
			return StageResult{}, mt.Stats(), fmt.Errorf("harness: runner.Advance(%s): %w", g.Key, err)
		}
	}

	recs := l.All()
	recByKey := make(map[posting.Key]ledger.Record, len(recs))
	for _, r := range recs {
		recByKey[r.Key] = r
	}

	allSlots := jdtriage.AllSlots()
	slotTotal := make(map[string]int, len(allSlots))
	slotCorrect := make(map[string]int, len(allSlots))

	var members []eval.RecallMember
	auditLabels := make(map[posting.Key]eval.Entry, len(suite.TriagePostings))
	rule7Checks := 0
	rule7Pass := 0
	expectedDrops := 0
	expectedDropped := 0

	for _, g := range suite.TriagePostings {
		rec, ok := recByKey[g.Key]
		if !ok {
			return StageResult{}, mt.Stats(), fmt.Errorf("harness: missing ledger record for %s", g.Key)
		}
		isDropped := rec.Status == posting.Dropped
		class := eval.DropClass(rec, evalRules)
		cell := eval.AuditCell(eval.AuditCandidate{
			Key:     rec.Key,
			Dropped: isDropped,
			Class:   class,
		})
		members = append(members, eval.RecallMember{Key: g.Key, Cell: cell})
		src := cell
		if cell == eval.CellKept {
			src = "decile:10"
		}
		auditLabels[g.Key] = eval.Entry{
			V:       eval.SchemaVersion,
			Key:     g.Key,
			Labels:  map[string]string{eval.WouldApply: g.WouldApply},
			Source:  src,
			PSelect: 0.25,
		}

		if g.ExpectedDrop {
			expectedDrops++
			if isDropped {
				expectedDropped++
			}
		}
		if g.ExpectedStatus == posting.Unsure {
			rule7Checks++
			if !isDropped && (rec.Status == posting.Unsure || rec.Annotations[ledger.AnnTriageUnsure] != "") {
				rule7Pass++
			}
		}

		for _, sl := range allSlots {
			want, has := g.TriageLabels[sl.Name]
			if !has || want == "" || want == eval.Skip {
				continue
			}
			slotTotal[sl.Name]++
			pre := ledger.AnnTriagePrefix + sl.Name
			if rec.Annotations[pre+ledger.AnnTriageSuffixReading] == string(decide.Answered) &&
				rec.Annotations[pre] == want {
				slotCorrect[sl.Name]++
			}
		}
	}

	dr := eval.BuildDropRecall(auditLabels, members)
	dropRecall := 0.0
	drDetail := fmt.Sprintf("status=%s", dr.Status)
	if dr.Status == eval.RecallEstimated && dr.Missed != nil {
		dropRecall = 1.0 - dr.Missed.Observed
		drDetail = fmt.Sprintf("observed_false_drop=%.4f status=%s", dr.Missed.Observed, dr.Status)
	} else if dr.Reason != "" {
		drDetail = fmt.Sprintf("status=%s (%s)", dr.Status, dr.Reason)
	}

	st := StageResult{Name: stageName}
	st.Metrics = append(st.Metrics, NewFloorMetric(
		stageName, "drop_recall", dropRecall, suite.Thresholds.MinDropRecall, drDetail,
	))

	if rule7Checks > 0 {
		rate := float64(rule7Pass) / float64(rule7Checks)
		st.Metrics = append(st.Metrics, NewFloorMetric(
			stageName, "rule7_unsure_preservation", rate, 1.0,
			fmt.Sprintf("%d/%d uncertain/failed postings preserved as Unsure", rule7Pass, rule7Checks),
		))
	}

	// Drop recall counts only wanted postings wrongly dropped; a posting the
	// suite expects dropped that the replay kept is a separate failure.
	if expectedDrops > 0 {
		st.Metrics = append(st.Metrics, NewFloorMetric(
			stageName, "expected_drop_recall", float64(expectedDropped)/float64(expectedDrops), 1.0,
			fmt.Sprintf("%d/%d postings marked expected_drop were dropped", expectedDropped, expectedDrops),
		))
	}

	for _, sl := range allSlots {
		total := slotTotal[sl.Name]
		acc := 0.0
		if total > 0 {
			acc = float64(slotCorrect[sl.Name]) / float64(total)
		}
		floor := suite.Thresholds.MinSlotAccuracy[sl.Name]
		st.Metrics = append(st.Metrics, NewFloorMetric(
			stageName, "slot_accuracy_"+sl.Name, acc, floor,
			fmt.Sprintf("%d/%d correct", slotCorrect[sl.Name], total),
		))
	}

	// Exercise llmbackend.Backend directly over MockTransport SSE for wire edge cases
	// (fenced JSON, trailing-object reasoning, abstained, truncated, malformed, prompt injection).
	if len(suite.WireLLMCases) > 0 {
		llmTriager := jdtriage.Triager{
			D:             decide.NewRouter(llmBackend),
			TargetSummary: suite.TargetSummary,
			ExtraSlots:    []decide.Slot{jdtriage.DomainFitSlot()},
		}
		passedCases := 0
		var caseNotes []string
		for _, c := range suite.WireLLMCases {
			ok, note := runWireLLMCase(ctx, llmTriager, policy, c)
			if ok {
				passedCases++
			}
			caseNotes = append(caseNotes, note)
		}
		rate := float64(passedCases) / float64(len(suite.WireLLMCases))
		floor := suite.Thresholds.MinWireLLMCasePassRate
		if floor == 0 {
			floor = 1.0
		}
		st.Metrics = append(st.Metrics, NewFloorMetric(
			stageName, "wire_llm_cases_pass_rate", rate, floor,
			fmt.Sprintf("%d/%d wire LLM cases passed", passedCases, len(suite.WireLLMCases)),
		))
		st.Notes = append(st.Notes, caseNotes...)
	}

	return st, mt.Stats(), nil
}

func runWireLLMCase(ctx context.Context, triager jdtriage.Triager, policy pipeline.DropPolicy, c WireLLMCase) (bool, string) {
	p := posting.Posting{
		Key:         c.Key,
		ATS:         posting.Greenhouse,
		Company:     "Synthetic Wire Corp",
		Title:       c.Title,
		Location:    c.Location,
		URL:         "https://example.invalid/jobs/" + string(c.Key),
		Description: c.Description,
		SeenAt:      stage1FixedNow,
	}
	ans, err := triager.Triage(ctx, p)
	if err != nil {
		return false, fmt.Sprintf("%s: triage error: %v", c.Name, err)
	}
	for slot, wantReading := range c.ExpectedReading {
		got, ok := ans.Slots[slot]
		if !ok {
			return false, fmt.Sprintf("%s: missing slot %s", c.Name, slot)
		}
		if string(got.Reading) != wantReading {
			return false, fmt.Sprintf("%s: slot %s reading=%q, want %q (detail=%q)", c.Name, slot, got.Reading, wantReading, got.Detail)
		}
		if wantVal, hasVal := c.ExpectedValue[slot]; hasVal && got.Value != wantVal {
			return false, fmt.Sprintf("%s: slot %s value=%q, want %q", c.Name, slot, got.Value, wantVal)
		}
		if wantDet, hasDet := c.ExpectedDetail[slot]; hasDet && !strings.Contains(got.Detail, wantDet) {
			return false, fmt.Sprintf("%s: slot %s detail=%q, want substring %q", c.Name, slot, got.Detail, wantDet)
		}
	}
	if c.ExpectUnsure {
		// Verify Rule 7 through pipeline.Runner: an uncertain/abstained/failed wire
		// reply must result in posting.Unsure and never drop the posting.
		tmpDir, err := os.MkdirTemp("", "vani-harness-wire-*")
		if err != nil {
			return false, fmt.Sprintf("%s: temp dir: %v", c.Name, err)
		}
		defer func() { _ = os.RemoveAll(tmpDir) }()
		l, err := ledger.Open(tmpDir)
		if err != nil {
			return false, fmt.Sprintf("%s: ledger.Open: %v", c.Name, err)
		}
		defer func() { _ = l.Close() }()
		if err := l.Append(ctx, ledger.Event{
			V:       ledger.SchemaVersion,
			At:      stage1FixedNow,
			SeenAt:  stage1FixedNow,
			Key:     p.Key,
			Status:  posting.Live,
			Posting: &p,
			Reason:  "wire llm case",
		}); err != nil {
			return false, fmt.Sprintf("%s: ledger.Append: %v", c.Name, err)
		}
		r := &pipeline.Runner{
			Ledger:      l,
			Triager:     triager,
			Policy:      policy,
			Now:         func() time.Time { return stage1FixedNow },
			SkipScoring: true,
			SkipExplain: true,
		}
		if err := r.Advance(ctx, p.Key); err != nil {
			return false, fmt.Sprintf("%s: runner.Advance: %v", c.Name, err)
		}
		rec, ok := l.Get(p.Key)
		if !ok || rec.Status == posting.Dropped || (rec.Status != posting.Unsure && rec.Annotations[ledger.AnnTriageUnsure] == "") {
			return false, fmt.Sprintf("%s: Rule 7 violated: status=%q unsure_ann=%q", c.Name, rec.Status, rec.Annotations[ledger.AnnTriageUnsure])
		}
	}
	return true, fmt.Sprintf("%s: pass", c.Name)
}

func buildTriagePolicies(suite Suite) (pipeline.DropPolicy, []eval.DropRule) {
	pRules := make([]pipeline.DropRule, len(suite.DropRules))
	eRules := make([]eval.DropRule, len(suite.DropRules))
	for i, r := range suite.DropRules {
		pRules[i] = pipeline.DropRule{
			Slot:              r.Slot,
			Values:            slices.Clone(r.Values),
			MinOpenRouterProb: r.MinOpenRouterProb,
			MinLappiScore:     r.MinLappiScore,
		}
		eRules[i] = eval.DropRule{
			Slot:   r.Slot,
			Values: slices.Clone(r.Values),
		}
	}
	policy := pipeline.DropPolicy{
		Rules:      pRules,
		OpenRouter: suite.PrimaryBackend,
		ReadTitle: func(title string) []pipeline.TitleReading {
			reads := suite.TitleSignals.Reads(title)
			out := make([]pipeline.TitleReading, len(reads))
			for i, r := range reads {
				out[i] = pipeline.TitleReading{Slot: r.Slot, Value: r.Value, Matched: r.Matched}
			}
			return out
		},
		Exclude:                  suite.Exclude.Match,
		ExcludeUnreadable:        suite.Exclude.LocationUnreadable,
		ExcludeReadsDescriptions: suite.Exclude.ReadsDescriptions,
	}
	return policy, eRules
}

type goldenCorpus struct {
	recs     []ledger.Record
	recByKey map[posting.Key]ledger.Record
	marksMap map[posting.Key]marks.Mark
	labels   map[posting.Key]eval.Entry
	grades   map[posting.Key]int
	semFn    func(ledger.Record) (float64, bool)
	matcher  *jobinsight.TargetMatcher
}

func buildGoldenCorpus(ctx context.Context, suite Suite, now time.Time) (*goldenCorpus, error) {
	tmpDir, err := os.MkdirTemp("", "vani-harness-golden-*")
	if err != nil {
		return nil, fmt.Errorf("harness: golden temp dir: %w", err)
	}
	defer func() { _ = os.RemoveAll(tmpDir) }()

	l, err := ledger.Open(tmpDir)
	if err != nil {
		return nil, fmt.Errorf("harness: golden ledger.Open: %w", err)
	}
	defer func() { _ = l.Close() }()

	marksMap := make(map[posting.Key]marks.Mark, len(suite.AuxiliaryMarked))
	for _, a := range suite.AuxiliaryMarked {
		postedAt := now.Add(-time.Duration(a.AgeDays) * 24 * time.Hour)
		p := posting.Posting{
			Key:         a.Key,
			ATS:         posting.Greenhouse,
			Company:     a.Company,
			Title:       a.Title,
			Location:    "Remote, US",
			Remote:      true,
			URL:         "https://example.invalid/jobs/" + string(a.Key),
			Description: "Synthetic previously digested role used for company mark history.",
			PostedAt:    postedAt,
			SeenAt:      postedAt,
		}
		if err := l.Append(ctx, ledger.Event{
			V:       ledger.SchemaVersion,
			At:      postedAt,
			SeenAt:  postedAt,
			Key:     a.Key,
			Status:  a.Status,
			Posting: &p,
			Reason:  "synthetic auxiliary mark fixture",
		}); err != nil {
			return nil, fmt.Errorf("harness: append aux %s: %w", a.Key, err)
		}
		if a.Mark != "" {
			marksMap[a.Key] = a.Mark
		}
	}

	labels := make(map[posting.Key]eval.Entry, len(suite.GoldenPostings))
	grades := make(map[posting.Key]int, len(suite.GoldenPostings))
	semByKey := make(map[posting.Key]float64, len(suite.GoldenPostings))
	hasSemByKey := make(map[posting.Key]bool, len(suite.GoldenPostings))

	for _, g := range suite.GoldenPostings {
		var postedAt time.Time
		seenAt := now
		if g.Undated {
			seenAt = now.Add(-time.Duration(g.SeenDays) * 24 * time.Hour)
		} else {
			postedAt = now.Add(-time.Duration(g.AgeDays) * 24 * time.Hour)
		}
		p := posting.Posting{
			Key:         g.Key,
			ATS:         posting.Greenhouse,
			Company:     g.Company,
			Title:       g.Title,
			Location:    g.Location,
			Remote:      g.Remote,
			URL:         "https://example.invalid/jobs/" + string(g.Key),
			Description: g.Description,
			PostedAt:    postedAt,
			SeenAt:      seenAt,
		}
		ann := map[string]string{}
		// prob is nil when the fixture omits it; a supplied 0 is a prediction
		// and is written, so Brier and Platt see it.
		addSlot := func(slot, val string, prob *float64) {
			if val == "" {
				return
			}
			pre := ledger.AnnTriagePrefix + slot
			ann[pre] = val
			ann[pre+ledger.AnnTriageSuffixReading] = "answered"
			ann[pre+ledger.AnnTriageSuffixBackend] = suite.PrimaryBackend
			if prob != nil {
				ann[pre+ledger.AnnTriageSuffixP] = strconv.FormatFloat(*prob, 'f', 4, 64)
			}
		}
		addSlot("role_fit", g.RoleFit, g.RoleFitP)
		addSlot(jdtriage.SlotDomainFit, g.DomainFit, g.DomainFitP)
		addSlot("seniority", g.Seniority, g.SeniorityP)
		addSlot("work_mode", g.WorkMode, g.WorkModeP)
		addSlot("sponsorship", g.Sponsorship, g.SponsorshipP)

		if g.Unsure {
			ann[ledger.AnnTriageUnsure] = "low_confidence"
		}
		if g.CoverageUnknown {
			ann[ledger.AnnCoverageUnknown] = ledger.CoverageNoMustHaves
		} else if g.Coverage > 0 {
			ann[ledger.AnnCoverage] = strconv.FormatFloat(g.Coverage, 'f', 2, 64)
			rank := g.Coverage
			if g.PreferredEmployer {
				rank += ledger.EmployerRankBoost
			}
			ann[ledger.AnnRank] = strconv.FormatFloat(rank, 'f', 2, 64)
		}

		if err := l.Append(ctx, ledger.Event{
			V:           ledger.SchemaVersion,
			At:          seenAt,
			SeenAt:      seenAt,
			Key:         g.Key,
			Status:      g.Status,
			Posting:     &p,
			Annotations: ann,
			Reason:      "synthetic golden corpus ingest",
		}); err != nil {
			return nil, fmt.Errorf("harness: append golden %s: %w", g.Key, err)
		}

		grades[g.Key] = g.Grade
		if g.HasSemantic {
			semByKey[g.Key] = g.Semantic
			hasSemByKey[g.Key] = true
		}
		lblMap := map[string]string{eval.WouldApply: g.WouldApply}
		for sl, v := range g.TriageLabels {
			lblMap[sl] = v
		}
		labels[g.Key] = eval.Entry{
			V:       eval.SchemaVersion,
			Key:     g.Key,
			Labels:  lblMap,
			Source:  g.Source,
			PSelect: 0.5,
		}
	}

	recs := l.All()
	recByKey := make(map[posting.Key]ledger.Record, len(recs))
	for _, r := range recs {
		recByKey[r.Key] = r
	}
	matcher, err := jobinsight.NewTargetMatcher(nil, suite.TargetSummary, recs, nil)
	if err != nil {
		return nil, fmt.Errorf("harness: NewTargetMatcher: %w", err)
	}

	return &goldenCorpus{
		recs:     recs,
		recByKey: recByKey,
		marksMap: marksMap,
		labels:   labels,
		grades:   grades,
		semFn: func(r ledger.Record) (float64, bool) {
			if hasSemByKey[r.Key] {
				return semByKey[r.Key], true
			}
			return 0, false
		},
		matcher: matcher,
	}, nil
}

// runStage2CalibrationRelevance evaluates eval.BuildRelevance across both
// role_fit and domain_fit, asserting explicit BackendRow.Brier() ceilings
// alongside P@5, P@10, P@20, NDCG@10, and NDCG@20 floors.
func runStage2CalibrationRelevance(suite Suite, g *goldenCorpus) (StageResult, error) {
	const stageName = "calibration_relevance"
	st := StageResult{Name: stageName}

	defWeights := jobinsight.DefaultWeights()
	opts := digest.Options{
		Semantic:       g.semFn,
		Rules:          suite.JobInsightDropRules(),
		TitleRank:      suite.TitleSignals.Rank,
		Target:         g.matcher.HasTarget(),
		Hits:           g.matcher.Hits,
		Weights:        &defWeights,
		NewRolesMaxAge: -time.Second,
	}

	_, renderedKeys, _ := digest.RenderShown(g.recs, g.marksMap, stage2FixedNow, digest.Counts{}, opts)
	orderings := []eval.Ordering{{Name: "digest_default", Keys: renderedKeys}}

	relRole := eval.BuildRelevance(g.labels, g.recs, orderings, eval.DefaultPrecisionKs, eval.Names{
		OpenRouter:   suite.PrimaryBackend,
		UseDomainFit: false,
	})
	relDomain := eval.BuildRelevance(g.labels, g.recs, orderings, eval.DefaultPrecisionKs, eval.Names{
		OpenRouter:   suite.PrimaryBackend,
		UseDomainFit: true,
	})

	roleBrier, roleN, ok := findBackendBrier(relRole.Backends, suite.PrimaryBackend, "role_fit")
	if !ok {
		return StageResult{}, fmt.Errorf("harness: missing role_fit BackendRow.Brier() for %s", suite.PrimaryBackend)
	}
	domainBrier, domainN, ok := findBackendBrier(relDomain.Backends, suite.PrimaryBackend, jdtriage.SlotDomainFit)
	if !ok {
		return StageResult{}, fmt.Errorf("harness: missing domain_fit BackendRow.Brier() for %s", suite.PrimaryBackend)
	}

	st.Metrics = append(st.Metrics,
		NewCeilingMetric(stageName, "role_fit_brier", roleBrier, suite.Thresholds.MaxRoleFitBrier, fmt.Sprintf("n=%d scored", roleN)),
		NewCeilingMetric(stageName, "domain_fit_brier", domainBrier, suite.Thresholds.MaxDomainFitBrier, fmt.Sprintf("n=%d scored", domainN)),
	)

	m, err := measureRelevance(relRole, "digest_default", renderedKeys, g.grades)
	if err != nil {
		return StageResult{}, err
	}
	st.Metrics = append(st.Metrics, relevanceFloorMetrics(stageName, "base_", m, suite.Thresholds.BaseRelevance)...)
	return st, nil
}

// runStage3RankFit executes Platt calibration (FitPlattWithOptions +
// FitPlattFallback), pairwise weight fitting (rankfit.Fit), rankfit.File.Apply,
// and reranks the digest to check fitted relevance floors.
func runStage3RankFit(suite Suite, g *goldenCorpus, overrideWeights *jobinsight.Weights) (StageResult, error) {
	const stageName = "rankfit_fitted_relevance"
	st := StageResult{Name: stageName}

	// 1. Platt calibration on role_fit, domain_fit, and pooled fallback.
	sampleSet := rankfit.PlattSamples(g.recs, g.labels)
	plattOpt := rankfit.PlattOptions{
		Ridge:      rankfit.DefaultPlattRidge,
		Seed:       1,
		HoldoutPct: rankfit.DefaultHoldoutPct,
	}

	roleSamples := sampleSet.BySlot[suite.PrimaryBackend]["role_fit"]
	roleFit, err := rankfit.FitPlattWithOptions(suite.PrimaryBackend+"/role_fit", roleSamples, plattOpt)
	if err != nil {
		return StageResult{}, fmt.Errorf("harness: FitPlattWithOptions(role_fit): %w", err)
	}
	domainSamples := sampleSet.BySlot[suite.PrimaryBackend][jdtriage.SlotDomainFit]
	domainFit, err := rankfit.FitPlattWithOptions(suite.PrimaryBackend+"/"+jdtriage.SlotDomainFit, domainSamples, plattOpt)
	if err != nil {
		return StageResult{}, fmt.Errorf("harness: FitPlattWithOptions(domain_fit): %w", err)
	}
	fallbackFit, _, err := rankfit.FitPlattFallback(suite.PrimaryBackend, sampleSet.ByBackend[suite.PrimaryBackend], plattOpt)
	if err != nil {
		return StageResult{}, fmt.Errorf("harness: FitPlattFallback: %w", err)
	}

	roleImp := roleFit.HeldOut.BaselineBrier - roleFit.HeldOut.HeldOutBrier
	domainImp := domainFit.HeldOut.BaselineBrier - domainFit.HeldOut.HeldOutBrier
	fallbackImp := fallbackFit.HeldOut.BaselineBrier - fallbackFit.HeldOut.HeldOutBrier

	st.Metrics = append(st.Metrics,
		NewFloorMetric(stageName, "platt_role_fit_brier_improvement", roleImp, suite.Thresholds.MinPlattBrierImprovement,
			fmt.Sprintf("accepted=%v baseline=%.4f heldout=%.4f", roleFit.Accepted, roleFit.HeldOut.BaselineBrier, roleFit.HeldOut.HeldOutBrier)),
		NewFloorMetric(stageName, "platt_domain_fit_brier_improvement", domainImp, suite.Thresholds.MinPlattBrierImprovement,
			fmt.Sprintf("accepted=%v baseline=%.4f heldout=%.4f", domainFit.Accepted, domainFit.HeldOut.BaselineBrier, domainFit.HeldOut.HeldOutBrier)),
		NewFloorMetric(stageName, "platt_fallback_brier_improvement", fallbackImp, suite.Thresholds.MinPlattBrierImprovement,
			fmt.Sprintf("accepted=%v baseline=%.4f heldout=%.4f", fallbackFit.Accepted, fallbackFit.HeldOut.BaselineBrier, fallbackFit.HeldOut.HeldOutBrier)),
	)

	// 2. Pairwise weight fit via rankfit.Fit, on the base the fitted digest is
	// scored with: the accepted calibration and domain_fit scoring are applied
	// first, as vani rankfit applies its calibration before fitting the
	// weights (cmd/vani/rankfitcmd.go). Fitting on uncalibrated role_fit
	// evidence would validate shares for features the digest does not use.
	rfFile, baseWeights := stage3Base(suite.PrimaryBackend, roleFit, domainFit, fallbackFit)
	rc := jobinsight.NewRankContext(g.recs, g.marksMap, stage2FixedNow)
	rc.Semantic = g.semFn
	rc.DropRules = suite.JobInsightDropRules()
	rc.TitleRank = suite.TitleSignals.Rank
	rc.Target = g.matcher.HasTarget()
	rc.Hits = g.matcher.Hits
	rc.Weights = &baseWeights

	items := make([]rankfit.Item, 0, len(suite.GoldenPostings))
	for _, gp := range suite.GoldenPostings {
		rec := g.recByKey[gp.Key]
		scoreRes := rc.ScoreOf(rec)
		t := rankfit.Target{
			Grade:   rankfitGrade(gp.WouldApply),
			Judged:  true,
			Signal:  rankfit.SignalJudged,
			Source:  gp.Source,
			PSelect: 0.5,
		}
		it, err := rankfit.ItemFrom(string(gp.Key), scoreRes, t)
		if err != nil {
			return StageResult{}, fmt.Errorf("harness: rankfit.ItemFrom(%s): %w", gp.Key, err)
		}
		items = append(items, it)
	}

	fitRes, err := rankfit.Fit(items, baseWeights, rankfit.Options{
		Lambda:     rankfit.DefaultLambda,
		Seed:       1,
		HoldoutPct: rankfit.DefaultHoldoutPct,
	})
	if err != nil {
		return StageResult{}, fmt.Errorf("harness: rankfit.Fit: %w", err)
	}

	st.Metrics = append(st.Metrics, NewFloorMetric(
		stageName, "rankfit_heldout_accuracy", fitRes.FitAccuracy, suite.Thresholds.MinRankFitHeldOutAcc,
		fmt.Sprintf("hand=%.4f pairs=%d converged=%v", fitRes.HandAccuracy, fitRes.HeldOutPairs, fitRes.Converged),
	))

	// 3. Apply the fitted shares over that same base and rerank.
	rfFile.Shares = &fitRes.Shares
	fittedWeights := rfFile.Apply(baseWeights)
	if overrideWeights != nil {
		fittedWeights = *overrideWeights
	}

	fittedOpts := digest.Options{
		Semantic:       g.semFn,
		Rules:          suite.JobInsightDropRules(),
		TitleRank:      suite.TitleSignals.Rank,
		Target:         g.matcher.HasTarget(),
		Hits:           g.matcher.Hits,
		Weights:        &fittedWeights,
		NewRolesMaxAge: -time.Second,
	}
	_, fittedKeys, _ := digest.RenderShown(g.recs, g.marksMap, stage2FixedNow, digest.Counts{}, fittedOpts)
	orderings := []eval.Ordering{{Name: "digest_fitted", Keys: fittedKeys}}
	relFitted := eval.BuildRelevance(g.labels, g.recs, orderings, eval.DefaultPrecisionKs, eval.Names{
		OpenRouter:   suite.PrimaryBackend,
		UseDomainFit: true,
	})
	fm, err := measureRelevance(relFitted, "digest_fitted", fittedKeys, g.grades)
	if err != nil {
		return StageResult{}, err
	}
	st.Metrics = append(st.Metrics, relevanceFloorMetrics(stageName, "fitted_", fm, suite.Thresholds.FittedRelevance)...)
	return st, nil
}

// installAcceptedPlatt puts into f only the Platt fits that passed their
// held-out gate, as vani rank-fit does (cmd/vani/rankfitcmd.go): a refused fit
// is one production would not apply, so the fitted relevance must not use it.
// stage3Base is the rankfit file stage 3 writes, without its shares yet, and
// the weights it fits and scores on: the default weights with domain_fit
// scoring and the calibrations production would accept.
func stage3Base(backend string, roleFit, domainFit, fallbackFit rankfit.PlattFit) (rankfit.File, jobinsight.Weights) {
	f := rankfit.File{
		V:            rankfit.FileVersion,
		FittedAt:     stage2FixedNow,
		UseDomainFit: true,
	}
	installAcceptedPlatt(&f, backend, roleFit, domainFit, fallbackFit)
	return f, f.Apply(jobinsight.DefaultWeights())
}

func installAcceptedPlatt(f *rankfit.File, backend string, roleFit, domainFit, fallbackFit rankfit.PlattFit) {
	slots := map[string]jobinsight.Calibration{}
	if roleFit.Beats() {
		slots["role_fit"] = roleFit.Calibration
	}
	if domainFit.Beats() {
		slots[jdtriage.SlotDomainFit] = domainFit.Calibration
	}
	if len(slots) > 0 {
		f.SlotCalibration = map[string]map[string]jobinsight.Calibration{backend: slots}
	}
	if fallbackFit.Beats() {
		f.Calibration = map[string]jobinsight.Calibration{backend: fallbackFit.Calibration}
	}
}

func rankfitGrade(wouldApply string) int {
	switch wouldApply {
	case "yes":
		return rankfit.GradeYes
	case "maybe":
		return rankfit.GradeMaybe
	default:
		return rankfit.GradeNo
	}
}

func findBackendBrier(rows []eval.BackendRow, backend, slot string) (float64, int, bool) {
	for _, r := range rows {
		if r.Backend == backend && r.Slot == slot {
			v, ok := r.Brier()
			return v, r.N, ok
		}
	}
	return 0, 0, false
}

type relMetrics struct {
	P5     float64
	P10    float64
	P20    float64
	NDCG10 float64
	NDCG20 float64
}

func measureRelevance(rel eval.Relevance, orderingName string, keys []posting.Key, grades map[posting.Key]int) (relMetrics, error) {
	var m relMetrics
	found := map[int]bool{}
	for _, row := range rel.Precision {
		if row.Ordering != orderingName {
			continue
		}
		if row.N == 0 {
			return m, fmt.Errorf("harness: ordering %s @%d has n=0", orderingName, row.K)
		}
		p := float64(row.Wanted) / float64(row.N)
		switch row.K {
		case 5:
			m.P5, found[5] = p, true
		case 10:
			m.P10, found[10] = p, true
		case 20:
			m.P20, found[20] = p, true
		}
	}
	for _, k := range []int{5, 10, 20} {
		if !found[k] {
			return m, fmt.Errorf("harness: ordering %s missing precision@%d", orderingName, k)
		}
	}
	m.NDCG10 = ndcgAtK(keys, grades, 10)
	m.NDCG20 = ndcgAtK(keys, grades, 20)
	return m, nil
}

func ndcgAtK(keys []posting.Key, grades map[posting.Key]int, k int) float64 {
	var cnt [4]int
	for _, g := range grades {
		if g >= 0 && g <= 3 {
			cnt[g]++
		}
	}
	idcg, pos := 0.0, 0
	for gr := 3; gr >= 1 && pos < k; gr-- {
		for ; cnt[gr] > 0 && pos < k; cnt[gr]-- {
			idcg += (math.Exp2(float64(gr)) - 1) / math.Log2(float64(pos)+2)
			pos++
		}
	}
	if idcg == 0 {
		return 0
	}
	dcg := 0.0
	for i := 0; i < k && i < len(keys); i++ {
		g := grades[keys[i]]
		dcg += (math.Exp2(float64(g)) - 1) / math.Log2(float64(i)+2)
	}
	return dcg / idcg
}

func relevanceFloorMetrics(stage, prefix string, got relMetrics, fl RelevanceFloor) []MetricResult {
	return []MetricResult{
		NewFloorMetric(stage, prefix+"precision_at_5", got.P5, fl.P5, ""),
		NewFloorMetric(stage, prefix+"precision_at_10", got.P10, fl.P10, ""),
		NewFloorMetric(stage, prefix+"precision_at_20", got.P20, fl.P20, ""),
		NewFloorMetric(stage, prefix+"ndcg_at_10", got.NDCG10, fl.NDCG10, ""),
		NewFloorMetric(stage, prefix+"ndcg_at_20", got.NDCG20, fl.NDCG20, ""),
	}
}
