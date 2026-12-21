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

	"github.com/bharathvbcr/Vani/internal/config"
	"github.com/bharathvbcr/Vani/internal/decide/jdtriage"
	"github.com/bharathvbcr/Vani/internal/digest"
	"github.com/bharathvbcr/Vani/internal/eval"
	"github.com/bharathvbcr/Vani/internal/jobinsight"
	"github.com/bharathvbcr/Vani/internal/ledger"
	"github.com/bharathvbcr/Vani/internal/marks"
	"github.com/bharathvbcr/Vani/internal/pipeline"
	"github.com/bharathvbcr/Vani/internal/posting"
	"github.com/bharathvbcr/Vani/internal/rankfit"
	"github.com/bharathvbcr/Vani/internal/samecompany"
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
	// DisableCompanies omits samecompany.Companies from digest.Options while
	// Stage 4 still enforces canonical company caps (used by sensitivity tests).
	DisableCompanies bool
	// SimulateTopOpenAgeDecay orders Stage 4 SectionTopOpen by ComparePriority
	// (with age decay) instead of CompareRelevance (used by sensitivity tests).
	SimulateTopOpenAgeDecay bool
	// DisableProductionSignals omits KBMatch, AgeNeutral, EscalateBelowP, and
	// Manual from RankContext and digest.Options (used by sensitivity tests).
	DisableProductionSignals bool
}

// RunFile loads a declarative suite file (including PII hygiene checks) and
// executes all four evaluation stages.
func RunFile(ctx context.Context, path string, opts RunOptions) (Scorecard, error) {
	suite, _, err := LoadSuite(path)
	if err != nil {
		return Scorecard{}, err
	}
	return Run(ctx, suite, opts)
}

// Run executes all four offline evaluation stages deterministically against
// suite using a local loopback MockTransport wired through egress.Doer.
func Run(ctx context.Context, suite Suite, opts RunOptions) (Scorecard, error) {
	if err := suite.Validate(); err != nil {
		return Scorecard{}, fmt.Errorf("harness: invalid suite: %w", err)
	}

	sc := Scorecard{
		SchemaVersion: ScorecardSchemaVersion,
		SuiteName:     suite.Name,
	}

	faults := parityFaults{
		DisableCompanies:         opts.DisableCompanies,
		DisableProductionSignals: opts.DisableProductionSignals,
	}

	// Stage 0: Listing-time prefiltering through DropPolicy.ListedDropsFor and PrefilterSample.
	st0 := runStage0ListingPrefilter(suite)
	sc.Stages = append(sc.Stages, st0)

	// Stage 1: Triage replay through MockTransport + egress.Doer.
	st1, wireStats, err := runStage1TriageReplay(ctx, suite)
	if err != nil {
		return Scorecard{}, err
	}
	sc.Wire = wireStats
	sc.Stages = append(sc.Stages, st1)

	// Build shared golden ledger/labels/matcher for Stages 2, 3, and 4.
	golden, err := buildGoldenCorpus(ctx, suite, stage2FixedNow)
	if err != nil {
		return Scorecard{}, err
	}

	// Stage 2: Calibration & digest relevance across role_fit and domain_fit.
	st2, err := runStage2CalibrationRelevance(suite, golden, faults)
	if err != nil {
		return Scorecard{}, err
	}
	sc.Stages = append(sc.Stages, st2)

	// Stage 3: Platt calibration + rankfit.Fit + File.Apply + fitted digest relevance.
	st3, fittedWeights, err := runStage3RankFit(suite, golden, opts.OverrideFittedWeights, faults)
	if err != nil {
		return Scorecard{}, err
	}
	sc.Stages = append(sc.Stages, st3)

	// Stage 4: Full digest assembly (Top open, Explore, canonical company diversity, stale boards).
	st4, err := runStage4DigestAssembly(suite, golden, fittedWeights, opts, faults)
	if err != nil {
		return Scorecard{}, err
	}
	sc.Stages = append(sc.Stages, st4)

	if opts.IncludeSensitivity {
		sc.Sensitivity = RunSensitivityChecks(ctx, suite)
	}

	sc.Finalize()
	return sc, nil
}

// runStage0ListingPrefilter evaluates listing-time prefiltering through
// pipeline.DropPolicy.ListedDropsFor and records dropped rows into an in-memory
// pipeline.PrefilterSample. Production eval.BuildDropRecall remains unchanged.
func runStage0ListingPrefilter(suite Suite) StageResult {
	const stageName = "listing_prefilter"
	st := StageResult{Name: stageName}

	policy, _ := buildTriagePolicies(suite)
	perWeek := max(pipeline.DefaultPrefilterSamplePerWeek, len(suite.PrefilterListings))
	sample := pipeline.NewPrefilterSample(perWeek)
	week := eval.WeekSeed(stage1FixedNow)

	wantedTotal, wantedKept := 0, 0
	expectedDropTotal, expectedDropHit := 0, 0
	droppedKeys := make(map[posting.Key]bool)

	for _, item := range suite.PrefilterListings {
		ats := item.ATS
		if ats == "" {
			ats = posting.Greenhouse
		}
		post := posting.Posting{
			ATS:      ats,
			Company:  item.Company,
			Title:    item.Title,
			Location: item.Location,
			Remote:   item.Remote,
		}
		dropFn := policy.ListedDropsFor(item.Caps, func(p posting.Posting, rule string) {
			sample.Note(p, rule, week, stage1FixedNow)
		})
		dropped := dropFn != nil && dropFn(post)

		if item.WouldApply == "yes" || item.WouldApply == "maybe" {
			wantedTotal++
			if !dropped {
				wantedKept++
			}
		}
		if item.ExpectedDrop {
			expectedDropTotal++
			if dropped {
				expectedDropHit++
			}
		}
		if dropped {
			droppedKeys[pipeline.PrefilterKey(post)] = true
		}
	}

	recallFloor := suite.Thresholds.MinPrefilterRecall
	if recallFloor == 0 {
		recallFloor = 1.0
	}
	recallVal := 0.0
	if wantedTotal > 0 {
		recallVal = float64(wantedKept) / float64(wantedTotal)
	}
	st.Metrics = append(st.Metrics, NewFloorMetric(
		stageName, "prefilter_recall", recallVal, recallFloor,
		fmt.Sprintf("%d/%d wanted listings kept before ledger", wantedKept, wantedTotal),
	).WithWilsonCI(wantedKept, wantedTotal))

	dropFloor := suite.Thresholds.MinPrefilterExpectedDrop
	if dropFloor == 0 {
		dropFloor = 1.0
	}
	dropVal := 0.0
	if expectedDropTotal > 0 {
		dropVal = float64(expectedDropHit) / float64(expectedDropTotal)
	}
	st.Metrics = append(st.Metrics, NewFloorMetric(
		stageName, "prefilter_expected_drop_rate", dropVal, dropFloor,
		fmt.Sprintf("%d/%d expected prefilter drops matched", expectedDropHit, expectedDropTotal),
	).WithWilsonCI(expectedDropHit, expectedDropTotal))

	rows, seen := sample.Week(week)
	capturedKeys := make(map[posting.Key]bool, len(rows))
	for _, r := range rows {
		capturedKeys[r.Key] = true
	}
	capturedCount := 0
	for k := range droppedKeys {
		if capturedKeys[k] {
			capturedCount++
		}
	}
	captureFloor := suite.Thresholds.MinPrefilterAuditCapture
	if captureFloor == 0 {
		captureFloor = 1.0
	}
	captureVal := 0.0
	if len(droppedKeys) > 0 {
		captureVal = float64(capturedCount) / float64(len(droppedKeys))
	}
	st.Metrics = append(st.Metrics, NewFloorMetric(
		stageName, "prefilter_audit_capture_rate", captureVal, captureFloor,
		fmt.Sprintf("%d/%d dropped listings captured in PrefilterSample (seen=%d)", capturedCount, len(droppedKeys), seen),
	).WithWilsonCI(capturedCount, len(droppedKeys)))

	return st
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
	drJudged := 0
	for _, c := range dr.Cells {
		drJudged += c.Judged
	}
	if dr.Status == eval.RecallEstimated && dr.Missed != nil {
		dropRecall = 1.0 - dr.Missed.Observed
		drDetail = fmt.Sprintf("observed_false_drop=%.4f status=%s", dr.Missed.Observed, dr.Status)
	} else if dr.Reason != "" {
		drDetail = fmt.Sprintf("status=%s (%s)", dr.Status, dr.Reason)
	}

	st := StageResult{Name: stageName}
	drMetric := NewFloorMetric(
		stageName, "drop_recall", dropRecall, suite.Thresholds.MinDropRecall, drDetail,
	)
	if dr.Status == eval.RecallEstimated && dr.Missed != nil {
		drLo := max(0.0, 1.0-dr.Missed.Hi)
		drHi := min(1.0, 1.0-dr.Missed.Lo)
		drMetric = drMetric.WithCI(drLo, drHi, drJudged, "posterior")
	}
	st.Metrics = append(st.Metrics, drMetric)

	if rule7Checks > 0 {
		rate := float64(rule7Pass) / float64(rule7Checks)
		st.Metrics = append(st.Metrics, NewFloorMetric(
			stageName, "rule7_unsure_preservation", rate, 1.0,
			fmt.Sprintf("%d/%d uncertain/failed postings preserved as Unsure", rule7Pass, rule7Checks),
		).WithWilsonCI(rule7Pass, rule7Checks))
	}

	// Drop recall counts only wanted postings wrongly dropped; a posting the
	// suite expects dropped that the replay kept is a separate failure.
	if expectedDrops > 0 {
		st.Metrics = append(st.Metrics, NewFloorMetric(
			stageName, "expected_drop_recall", float64(expectedDropped)/float64(expectedDrops), 1.0,
			fmt.Sprintf("%d/%d postings marked expected_drop were dropped", expectedDropped, expectedDrops),
		).WithWilsonCI(expectedDropped, expectedDrops))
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
		).WithWilsonCI(slotCorrect[sl.Name], total))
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
		).WithWilsonCI(passedCases, len(suite.WireLLMCases)))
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
		Exclude: suite.Exclude.Match,
		ExcludeListed: func(post posting.Posting, caps pipeline.ListedLocationCaps) (string, bool) {
			return suite.Exclude.MatchListed(post, config.ListedLocationCaps{
				MissingCountry:        caps.MissingCountry,
				MayHaveExtraLocations: caps.MayHaveExtraLocations,
				MayBeRemote:           caps.MayBeRemote,
			})
		},
		ExcludeUnreadable:        suite.Exclude.LocationUnreadable,
		ExcludeReadsDescriptions: suite.Exclude.ReadsDescriptions,
	}
	return policy, eRules
}

type goldenCorpus struct {
	recs      []ledger.Record
	recByKey  map[posting.Key]ledger.Record
	marksMap  map[posting.Key]marks.Mark
	labels    map[posting.Key]eval.Entry
	grades    map[posting.Key]int
	semFn     func(ledger.Record) (float64, bool)
	kbMatchFn func(ledger.Record) (jobinsight.Slot, bool)
	manualFn  func(ledger.Record, string) (string, bool)
	matcher   *jobinsight.TargetMatcher
	// hydrated holds the full text of records ledger.All returned evicted.
	hydrated map[posting.Key]ledger.Record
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
	kbByKey := make(map[posting.Key]jobinsight.Slot)
	manualByKey := make(map[posting.Key]map[string]string)

	for _, g := range suite.GoldenPostings {
		var postedAt time.Time
		seenAt := now
		if g.Undated {
			seenAt = now.Add(-time.Duration(g.SeenDays) * 24 * time.Hour)
		} else {
			postedAt = now.Add(-time.Duration(g.AgeDays) * 24 * time.Hour)
		}
		ats := g.Key.ATS()
		if ats == "" {
			ats = posting.Greenhouse
		}
		p := posting.Posting{
			Key:         g.Key,
			ATS:         ats,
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
		if len(ann) > 0 {
			ann[ledger.AnnTriagePrefix+"backend"] = suite.PrimaryBackend
		}
		for slot, esc := range g.Escalate {
			pre := ledger.AnnTriagePrefix + slot
			ann[pre+ledger.AnnTriageSuffixShadowBackend] = jobinsight.ShadowEscalate
			ann[pre+ledger.AnnTriageSuffixShadowReading] = esc.Reading
			if esc.Reading == "answered" {
				ann[pre+ledger.AnnTriageSuffixShadow] = esc.Value
			}
		}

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
		if g.KBMatch != "" {
			slot := jobinsight.Slot{
				Value:    g.KBMatch,
				Answered: true,
				Backend:  suite.LLMBackendName,
			}
			if g.KBMatchP != nil {
				slot.P = *g.KBMatchP
				slot.HasP = true
			}
			kbByKey[g.Key] = slot
		}
		if len(g.Manual) > 0 {
			mCopy := make(map[string]string, len(g.Manual))
			for sl, v := range g.Manual {
				mCopy[sl] = v
			}
			manualByKey[g.Key] = mCopy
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
	// ledger.All evicts a Dead, Dropped or Duplicate record's body, as in
	// production; production's digest reads an Explore draw's text back
	// (Options.Hydrate, cmd/vani/app.go), so the harness keeps the text to do
	// the same (ledger.File.Get reads it back).
	hydrated := make(map[posting.Key]ledger.Record)
	for _, r := range recs {
		recByKey[r.Key] = r
		if r.BodyEvicted {
			if full, ok := l.Get(r.Key); ok && !full.BodyEvicted {
				hydrated[r.Key] = full
			}
		}
	}
	matcher, err := jobinsight.NewTargetMatcher(nil, suite.TargetSummary, recs, nil)
	if err != nil {
		return nil, fmt.Errorf("harness: NewTargetMatcher: %w", err)
	}

	var kbMatchFn func(ledger.Record) (jobinsight.Slot, bool)
	if len(kbByKey) > 0 {
		kbMatchFn = func(r ledger.Record) (jobinsight.Slot, bool) {
			s, ok := kbByKey[r.Key]
			return s, ok
		}
	}
	var manualFn func(ledger.Record, string) (string, bool)
	if len(manualByKey) > 0 {
		manualFn = func(r ledger.Record, slot string) (string, bool) {
			v, ok := manualByKey[r.Key][slot]
			return v, ok
		}
	}

	return &goldenCorpus{
		recs:      recs,
		recByKey:  recByKey,
		marksMap:  marksMap,
		labels:    labels,
		grades:    grades,
		kbMatchFn: kbMatchFn,
		manualFn:  manualFn,
		semFn: func(r ledger.Record) (float64, bool) {
			if hasSemByKey[r.Key] {
				return semByKey[r.Key], true
			}
			return 0, false
		},
		matcher:  matcher,
		hydrated: hydrated,
	}, nil
}

// hydrate is digest.Options.Hydrate over the golden ledger: the record with
// its text read back, or false when there is none.
func (g *goldenCorpus) hydrate(r ledger.Record) (ledger.Record, bool) {
	if !r.BodyEvicted {
		return r, true
	}
	full, ok := g.hydrated[r.Key]
	return full, ok
}

// runStage2CalibrationRelevance evaluates eval.BuildRelevance across both
// role_fit and domain_fit, asserting explicit BackendRow.Brier() ceilings
// alongside P@5, P@10, P@20, NDCG@10, and NDCG@20 floors.
func runStage2CalibrationRelevance(suite Suite, g *goldenCorpus, faults parityFaults) (StageResult, error) {
	const stageName = "calibration_relevance"
	st := StageResult{Name: stageName}

	defWeights := jobinsight.DefaultWeights()
	opts := buildProductionDigestOptions(suite, g, stage2FixedNow, &defWeights, faults)
	// Stages 2 and 3 measure ranking, not the New-section age cap (#680): keep
	// every candidate in the ordering, as these stages did before the cap.
	opts.NewRolesMaxAge = -time.Second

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

	roleRow, ok := findBackendRow(relRole.Backends, suite.PrimaryBackend, "role_fit")
	if !ok {
		return StageResult{}, fmt.Errorf("harness: missing role_fit BackendRow for %s", suite.PrimaryBackend)
	}
	roleBrier, ok := roleRow.Brier()
	if !ok {
		return StageResult{}, fmt.Errorf("harness: missing role_fit BackendRow.Brier() for %s", suite.PrimaryBackend)
	}
	roleLogLoss, ok := roleRow.LogLoss()
	if !ok {
		return StageResult{}, fmt.Errorf("harness: missing role_fit BackendRow.LogLoss() for %s", suite.PrimaryBackend)
	}

	domainRow, ok := findBackendRow(relDomain.Backends, suite.PrimaryBackend, jdtriage.SlotDomainFit)
	if !ok {
		return StageResult{}, fmt.Errorf("harness: missing domain_fit BackendRow for %s", suite.PrimaryBackend)
	}
	domainBrier, ok := domainRow.Brier()
	if !ok {
		return StageResult{}, fmt.Errorf("harness: missing domain_fit BackendRow.Brier() for %s", suite.PrimaryBackend)
	}
	domainLogLoss, ok := domainRow.LogLoss()
	if !ok {
		return StageResult{}, fmt.Errorf("harness: missing domain_fit BackendRow.LogLoss() for %s", suite.PrimaryBackend)
	}

	roleSqErrs, roleLLs := backendCalibrationSamples(g.recs, g.labels, suite.PrimaryBackend, false)
	domainSqErrs, domainLLs := backendCalibrationSamples(g.recs, g.labels, suite.PrimaryBackend, true)

	roleBrierM := NewCeilingMetric(stageName, "role_fit_brier", roleBrier, suite.Thresholds.MaxRoleFitBrier, fmt.Sprintf("n=%d scored", roleRow.N))
	if lo, hi, ok := bootstrapMeanCI(roleSqErrs, 201); ok {
		roleBrierM = roleBrierM.WithCI(lo, hi, len(roleSqErrs), "bootstrap")
	}
	domainBrierM := NewCeilingMetric(stageName, "domain_fit_brier", domainBrier, suite.Thresholds.MaxDomainFitBrier, fmt.Sprintf("n=%d scored", domainRow.N))
	if lo, hi, ok := bootstrapMeanCI(domainSqErrs, 202); ok {
		domainBrierM = domainBrierM.WithCI(lo, hi, len(domainSqErrs), "bootstrap")
	}

	maxRoleLL := suite.Thresholds.MaxRoleFitLogLoss
	if maxRoleLL == 0 {
		maxRoleLL = 0.65
	}
	maxDomainLL := suite.Thresholds.MaxDomainFitLogLoss
	if maxDomainLL == 0 {
		maxDomainLL = 0.65
	}
	roleLLM := NewCeilingMetric(stageName, "role_fit_log_loss", roleLogLoss, maxRoleLL, fmt.Sprintf("n=%d scored", roleRow.N))
	if lo, hi, ok := bootstrapMeanCI(roleLLs, 203); ok {
		roleLLM = roleLLM.WithCI(lo, hi, len(roleLLs), "bootstrap")
	}
	domainLLM := NewCeilingMetric(stageName, "domain_fit_log_loss", domainLogLoss, maxDomainLL, fmt.Sprintf("n=%d scored", domainRow.N))
	if lo, hi, ok := bootstrapMeanCI(domainLLs, 204); ok {
		domainLLM = domainLLM.WithCI(lo, hi, len(domainLLs), "bootstrap")
	}

	st.Metrics = append(st.Metrics, roleBrierM, domainBrierM, roleLLM, domainLLM)

	m, err := measureRelevance(relRole, "digest_default", renderedKeys, g.grades)
	if err != nil {
		return StageResult{}, err
	}
	st.Metrics = append(st.Metrics, relevanceFloorMetrics(stageName, "base_", m, suite.Thresholds.BaseRelevance, renderedKeys, nil, g.grades, 210)...)
	return st, nil
}

// runStage3RankFit executes Platt calibration (FitPlattWithOptions +
// FitPlattFallback), pairwise weight fitting (rankfit.Fit), rankfit.File.Apply,
// and reranks the digest to check fitted relevance floors.
func runStage3RankFit(suite Suite, g *goldenCorpus, overrideWeights *jobinsight.Weights, faults parityFaults) (StageResult, jobinsight.Weights, error) {
	const stageName = "rankfit_fitted_relevance"
	st := StageResult{Name: stageName}

	// 1. Platt calibration on role_fit, domain_fit, and pooled fallback.
	sampleSet := rankfit.PlattSamples(g.recs, g.labels, eval.Names{OpenRouter: suite.PrimaryBackend})
	plattOpt := rankfit.PlattOptions{
		Ridge:      rankfit.DefaultPlattRidge,
		Seed:       1,
		HoldoutPct: rankfit.DefaultHoldoutPct,
	}

	roleSamples := sampleSet.BySlot[suite.PrimaryBackend]["role_fit"]
	roleFit, err := rankfit.FitPlattWithOptions(suite.PrimaryBackend+"/role_fit", roleSamples, plattOpt)
	if err != nil {
		return StageResult{}, jobinsight.Weights{}, fmt.Errorf("harness: FitPlattWithOptions(role_fit): %w", err)
	}
	domainSamples := sampleSet.BySlot[suite.PrimaryBackend][jdtriage.SlotDomainFit]
	domainFit, err := rankfit.FitPlattWithOptions(suite.PrimaryBackend+"/"+jdtriage.SlotDomainFit, domainSamples, plattOpt)
	if err != nil {
		return StageResult{}, jobinsight.Weights{}, fmt.Errorf("harness: FitPlattWithOptions(domain_fit): %w", err)
	}
	fallbackFit, _, err := rankfit.FitPlattFallback(suite.PrimaryBackend, sampleSet.ByBackend[suite.PrimaryBackend], plattOpt)
	if err != nil {
		return StageResult{}, jobinsight.Weights{}, fmt.Errorf("harness: FitPlattFallback: %w", err)
	}

	roleImp := roleFit.HeldOut.BaselineBrier - roleFit.HeldOut.HeldOutBrier
	domainImp := domainFit.HeldOut.BaselineBrier - domainFit.HeldOut.HeldOutBrier
	fallbackImp := fallbackFit.HeldOut.BaselineBrier - fallbackFit.HeldOut.HeldOutBrier

	roleLLImp := roleFit.HeldOut.BaselineLogLoss - roleFit.HeldOut.HeldOutLogLoss
	domainLLImp := domainFit.HeldOut.BaselineLogLoss - domainFit.HeldOut.HeldOutLogLoss
	fallbackLLImp := fallbackFit.HeldOut.BaselineLogLoss - fallbackFit.HeldOut.HeldOutLogLoss

	plattLLFloor := suite.Thresholds.MinPlattLogLossImprovement
	if plattLLFloor == 0 {
		plattLLFloor = 0.005
	}

	plattMetric := func(name string, val, floor float64, diffs []float64, seed uint64, detail string) MetricResult {
		m := NewFloorMetric(stageName, name, val, floor, detail)
		if lo, hi, ok := bootstrapMeanCI(diffs, seed); ok {
			m = m.WithCI(lo, hi, len(diffs), "bootstrap")
		}
		return m
	}

	roleBrierDiffs, roleLLDiffs, err := rankfit.PlattHeldOutDiffs(suite.PrimaryBackend+"/role_fit", roleSamples, plattOpt)
	if err != nil {
		return StageResult{}, jobinsight.Weights{}, fmt.Errorf("harness: PlattHeldOutDiffs(role_fit): %w", err)
	}
	domainBrierDiffs, domainLLDiffs, err := rankfit.PlattHeldOutDiffs(suite.PrimaryBackend+"/"+jdtriage.SlotDomainFit, domainSamples, plattOpt)
	if err != nil {
		return StageResult{}, jobinsight.Weights{}, fmt.Errorf("harness: PlattHeldOutDiffs(domain_fit): %w", err)
	}
	fallbackBrierDiffs, fallbackLLDiffs, err := rankfit.PlattHeldOutDiffs(suite.PrimaryBackend, sampleSet.ByBackend[suite.PrimaryBackend], plattOpt)
	if err != nil {
		return StageResult{}, jobinsight.Weights{}, fmt.Errorf("harness: PlattHeldOutDiffs(fallback): %w", err)
	}

	st.Metrics = append(st.Metrics,
		plattMetric("platt_role_fit_brier_improvement", roleImp, suite.Thresholds.MinPlattBrierImprovement, roleBrierDiffs, 301,
			fmt.Sprintf("accepted=%v baseline=%.4f heldout=%.4f", roleFit.Accepted, roleFit.HeldOut.BaselineBrier, roleFit.HeldOut.HeldOutBrier)),
		plattMetric("platt_domain_fit_brier_improvement", domainImp, suite.Thresholds.MinPlattBrierImprovement, domainBrierDiffs, 302,
			fmt.Sprintf("accepted=%v baseline=%.4f heldout=%.4f", domainFit.Accepted, domainFit.HeldOut.BaselineBrier, domainFit.HeldOut.HeldOutBrier)),
		plattMetric("platt_fallback_brier_improvement", fallbackImp, suite.Thresholds.MinPlattBrierImprovement, fallbackBrierDiffs, 303,
			fmt.Sprintf("accepted=%v baseline=%.4f heldout=%.4f", fallbackFit.Accepted, fallbackFit.HeldOut.BaselineBrier, fallbackFit.HeldOut.HeldOutBrier)),
		plattMetric("platt_role_fit_log_loss_improvement", roleLLImp, plattLLFloor, roleLLDiffs, 304,
			fmt.Sprintf("accepted=%v baseline=%.4f heldout=%.4f", roleFit.Accepted, roleFit.HeldOut.BaselineLogLoss, roleFit.HeldOut.HeldOutLogLoss)),
		plattMetric("platt_domain_fit_log_loss_improvement", domainLLImp, plattLLFloor, domainLLDiffs, 305,
			fmt.Sprintf("accepted=%v baseline=%.4f heldout=%.4f", domainFit.Accepted, domainFit.HeldOut.BaselineLogLoss, domainFit.HeldOut.HeldOutLogLoss)),
		plattMetric("platt_fallback_log_loss_improvement", fallbackLLImp, plattLLFloor, fallbackLLDiffs, 306,
			fmt.Sprintf("accepted=%v baseline=%.4f heldout=%.4f", fallbackFit.Accepted, fallbackFit.HeldOut.BaselineLogLoss, fallbackFit.HeldOut.HeldOutLogLoss)),
	)

	// 2. Pairwise weight fit via rankfit.Fit, on the base the fitted digest is
	// scored with: the accepted calibration and domain_fit scoring are applied
	// first, as vani rankfit applies its calibration before fitting the
	// weights (cmd/vani/rankfitcmd.go). Fitting on uncalibrated role_fit
	// evidence would validate shares for features the digest does not use.
	rfFile, baseWeights := stage3Base(suite.PrimaryBackend, roleFit, domainFit, fallbackFit)
	rc := buildProductionRankContext(suite, g, stage2FixedNow, &baseWeights, faults)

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
			return StageResult{}, jobinsight.Weights{}, fmt.Errorf("harness: rankfit.ItemFrom(%s): %w", gp.Key, err)
		}
		items = append(items, it)
	}

	fitRes, err := rankfit.Fit(items, baseWeights, rankfit.Options{
		Lambda:     rankfit.DefaultLambda,
		Seed:       1,
		HoldoutPct: rankfit.DefaultHoldoutPct,
	})
	if err != nil {
		return StageResult{}, jobinsight.Weights{}, fmt.Errorf("harness: rankfit.Fit: %w", err)
	}

	heldOutCorrect := int(math.Round(fitRes.FitAccuracy * float64(fitRes.HeldOutPairs)))
	st.Metrics = append(st.Metrics, NewFloorMetric(
		stageName, "rankfit_heldout_accuracy", fitRes.FitAccuracy, suite.Thresholds.MinRankFitHeldOutAcc,
		fmt.Sprintf("hand=%.4f pairs=%d converged=%v", fitRes.HandAccuracy, fitRes.HeldOutPairs, fitRes.Converged),
	).WithWilsonCI(heldOutCorrect, fitRes.HeldOutPairs))

	// 3. Apply the fitted shares over that same base and rerank.
	rfFile.Shares = &fitRes.Shares
	fittedWeights := rfFile.Apply(baseWeights)
	if overrideWeights != nil {
		fittedWeights = *overrideWeights
	}

	fittedOpts := buildProductionDigestOptions(suite, g, stage2FixedNow, &fittedWeights, faults)
	// Stages 2 and 3 measure ranking, not the New-section age cap (#680): keep
	// every candidate in the ordering, as these stages did before the cap.
	fittedOpts.NewRolesMaxAge = -time.Second
	_, fittedKeys, _ := digest.RenderShown(g.recs, g.marksMap, stage2FixedNow, digest.Counts{}, fittedOpts)
	orderings := []eval.Ordering{{Name: "digest_fitted", Keys: fittedKeys}}
	relFitted := eval.BuildRelevance(g.labels, g.recs, orderings, eval.DefaultPrecisionKs, eval.Names{
		OpenRouter:   suite.PrimaryBackend,
		UseDomainFit: true,
	})
	fm, err := measureRelevance(relFitted, "digest_fitted", fittedKeys, g.grades)
	if err != nil {
		return StageResult{}, jobinsight.Weights{}, err
	}
	st.Metrics = append(st.Metrics, relevanceFloorMetrics(stageName, "fitted_", fm, suite.Thresholds.FittedRelevance, fittedKeys, nil, g.grades, 310)...)
	return st, fittedWeights, nil
}

// runStage4DigestAssembly evaluates full daily digest assembly via
// digest.RenderShown with production-parity options: SectionTopOpen relevance,
// fit-only ordering (CompareRelevance), TopOpenMaxAge filtering, canonical
// cross-board company diversity capping, SectionExplore stratum validity,
// stale-board suppression, and RankContext parity.
func runStage4DigestAssembly(suite Suite, g *goldenCorpus, weights jobinsight.Weights, runOpts RunOptions, faults parityFaults) (StageResult, error) {
	const stageName = "digest_assembly"
	st := StageResult{Name: stageName}

	opts := buildProductionDigestOptions(suite, g, stage2FixedNow, &weights, faults)
	rc := buildProductionRankContext(suite, g, stage2FixedNow, &weights, faults)
	_, renderedKeys, shown := digest.RenderShown(g.recs, g.marksMap, stage2FixedNow, digest.Counts{}, opts)

	var topOpenShown []digest.Shown
	var exploreShown []digest.Shown
	for _, s := range shown {
		switch s.Section {
		case digest.SectionTopOpen:
			topOpenShown = append(topOpenShown, s)
		case digest.SectionExplore:
			exploreShown = append(exploreShown, s)
		}
	}

	vis := pipeline.VisibilityOptions{
		Now:                 stage2FixedNow,
		StaleBoards:         opts.StaleBoards,
		WatchedBoards:       opts.WatchedBoards,
		PartialFreshnessTTL: opts.PartialFreshnessTTL,
		AbsentDropped:       opts.AbsentDropped,
	}

	// Optional sensitivity fault injection: simulate age-decay leaking into
	// TopOpen by sorting the eligible Digested pool by ComparePriority instead
	// of CompareRelevance.
	if runOpts.SimulateTopOpenAgeDecay {
		topOpenShown = buildAgeDecayedTopOpen(g.recs, g.marksMap, rc, opts.Companies, min(opts.TopOpen, digest.MaxTopOpen), vis, opts.TopOpenMaxAge, opts.AgeNeutral)
	}

	topOpenKeys := make([]posting.Key, len(topOpenShown))
	topOpenSet := make(map[posting.Key]bool, len(topOpenShown))
	for i, s := range topOpenShown {
		topOpenKeys[i] = s.Key
		topOpenSet[s.Key] = true
	}

	// Build the eligible TopOpen Digested grade pool for NDCG IDCG.
	topOpenPoolGrades := make(map[posting.Key]int)
	for _, r := range g.recs {
		if r.Status == posting.Digested && g.marksMap[r.Key] == marks.None && pipeline.IsActiveForSurface(r, vis) && !exceedsMaxAge(r, stage2FixedNow, opts.TopOpenMaxAge, opts.AgeNeutral) {
			if gr, ok := g.grades[r.Key]; ok {
				topOpenPoolGrades[r.Key] = gr
			}
		}
	}

	// 1. SectionTopOpen relevance: P@5, P@10, NDCG@10, NDCG@20.
	relTop := eval.BuildRelevance(g.labels, g.recs, []eval.Ordering{{Name: "top_open", Keys: topOpenKeys}}, []int{5, 10}, eval.Names{
		OpenRouter:   suite.PrimaryBackend,
		UseDomainFit: true,
	})
	topP5, topP10, topC5, topC10, err := precisionAt5And10(relTop, "top_open")
	if err != nil {
		return StageResult{}, err
	}
	topNDCG10 := ndcgAtK(topOpenKeys, topOpenPoolGrades, 10)
	topNDCG20 := ndcgAtK(topOpenKeys, topOpenPoolGrades, 20)
	topPoolKeys := make([]posting.Key, 0, len(topOpenPoolGrades))
	for k := range topOpenPoolGrades {
		topPoolKeys = append(topPoolKeys, k)
	}
	topFl := suite.Thresholds.TopOpenRelevance
	topNDCG10M := NewFloorMetric(stageName, "top_open_ndcg_at_10", topNDCG10, topFl.NDCG10, fmt.Sprintf("pool=%d", len(topOpenPoolGrades)))
	if lo, hi, ok := bootstrapNDCGCI(topOpenKeys, topPoolKeys, topOpenPoolGrades, 10, 401); ok {
		topNDCG10M = topNDCG10M.WithCI(lo, hi, min(10, len(topOpenKeys)), "bootstrap")
	}
	topNDCG20M := NewFloorMetric(stageName, "top_open_ndcg_at_20", topNDCG20, topFl.NDCG20, fmt.Sprintf("pool=%d", len(topOpenPoolGrades)))
	if lo, hi, ok := bootstrapNDCGCI(topOpenKeys, topPoolKeys, topOpenPoolGrades, 20, 402); ok {
		topNDCG20M = topNDCG20M.WithCI(lo, hi, min(20, len(topOpenKeys)), "bootstrap")
	}
	st.Metrics = append(st.Metrics,
		NewFloorMetric(stageName, "top_open_precision_at_5", topP5, topFl.P5, fmt.Sprintf("n=%d", len(topOpenKeys))).WithWilsonCI(topC5.Wanted, topC5.N),
		NewFloorMetric(stageName, "top_open_precision_at_10", topP10, topFl.P10, fmt.Sprintf("n=%d", len(topOpenKeys))).WithWilsonCI(topC10.Wanted, topC10.N),
		topNDCG10M,
		topNDCG20M,
	)

	// 2. SectionTopOpen fit-only ordering via jobinsight.CompareRelevance.
	// The expected list is production's: the eligible pool by CompareRelevance,
	// diversified, cut to Top open's length.
	fitPool, _ := topOpenPoolOrder(g.recs, g.marksMap, rc, opts.Companies, vis, opts.TopOpenMaxAge, opts.AgeNeutral, jobinsight.CompareRelevance)
	fitPoolKeys := make([]posting.Key, len(fitPool))
	for i, r := range fitPool {
		fitPoolKeys[i] = r.Key
	}
	expectedTop := fitPoolKeys[:min(opts.TopOpen, digest.MaxTopOpen, len(fitPoolKeys))]
	orderOK, orderPairs := topOpenFitOrder(topOpenShown, expectedTop)
	fitOrderRate := 1.0
	if orderPairs > 0 {
		fitOrderRate = float64(orderOK) / float64(orderPairs)
	}
	st.Metrics = append(st.Metrics, NewFloorMetric(
		stageName, "top_open_fit_order_compliance", fitOrderRate, 1.0,
		fmt.Sprintf("%d/%d positions match the diversified CompareRelevance order", orderOK, orderPairs),
	).WithWilsonCI(orderOK, orderPairs))

	// 3. SectionTopOpen max-age filtering via TopOpenMaxAge.
	expiredInTopOpen := 0
	for _, s := range topOpenShown {
		if r, ok := g.recByKey[s.Key]; ok && exceedsMaxAge(r, stage2FixedNow, opts.TopOpenMaxAge, opts.AgeNeutral) {
			expiredInTopOpen++
		}
	}
	st.Metrics = append(st.Metrics, NewCeilingMetric(
		stageName, "top_open_expired_count", float64(expiredInTopOpen), 0,
		fmt.Sprintf("max_age=%s", opts.TopOpenMaxAge),
	))

	// 4. Canonical company diversity capping across multi-board aliases in both
	// new roles and SectionTopOpen (using the suite's watchlist canonical mapping).
	canonicalCo := samecompany.NewCompanies(suite.Watchlist)
	maxCap := suite.Thresholds.MaxCanonicalCompanyInWindow
	if maxCap <= 0 {
		maxCap = jobinsight.DiversityPerCompany
	}
	newMaxCount, newTopCo, newUnavoidable := 0, "", 0
	for _, bucket := range newRolesBuckets(shown, renderedKeys) {
		c, co, u := maxCanonicalCompanyCount(bucket, nil, g.recByKey, canonicalCo, jobinsight.DiversityWindow, maxCap)
		newUnavoidable += u
		if c > newMaxCount || (c == newMaxCount && co < newTopCo) {
			newMaxCount, newTopCo = c, co
		}
	}
	topMaxCount, topTopCo, topUnavoidable := maxCanonicalCompanyCount(topOpenKeys, fitPoolKeys, g.recByKey, canonicalCo, jobinsight.DiversityWindow, maxCap)
	st.Metrics = append(st.Metrics,
		NewCeilingMetric(stageName, "new_roles_max_canonical_company", float64(newMaxCount), float64(maxCap),
			fmt.Sprintf("company=%s count=%d window=%d unavoidable_surplus=%d rows=%d", newTopCo, newMaxCount, jobinsight.DiversityWindow, newUnavoidable, len(renderedKeys))),
		NewCeilingMetric(stageName, "top_open_max_canonical_company", float64(topMaxCount), float64(maxCap),
			fmt.Sprintf("company=%s count=%d window=%d unavoidable_surplus=%d rows=%d", topTopCo, topMaxCount, jobinsight.DiversityWindow, topUnavoidable, len(topOpenKeys))),
	)

	// 5. SectionExplore stratum coverage, disjointness from TopOpen, Source/PSelect validity.
	exploreBelowFold, exploreDropped, exploreValid := 0, 0, 0
	for _, s := range exploreShown {
		rec, ok := g.recByKey[s.Key]
		stratum, valid := exploreRowValid(s, rec, ok, topOpenSet, g.marksMap, vis, opts.TopOpenMaxAge, opts.AgeNeutral)
		switch stratum {
		case digest.ExploreSourceBelowFold:
			exploreBelowFold++
		case digest.ExploreSourceDropped:
			exploreDropped++
		}
		if valid {
			exploreValid++
		}
	}
	exploreValidRate := 0.0
	if len(exploreShown) > 0 {
		exploreValidRate = float64(exploreValid) / float64(len(exploreShown))
	}
	minBelowFold := suite.Thresholds.MinExploreBelowFold
	if minBelowFold <= 0 {
		minBelowFold = opts.ExploreBelowFold
	}
	minDropped := suite.Thresholds.MinExploreDropped
	if minDropped <= 0 {
		minDropped = opts.ExploreDropped
	}
	st.Metrics = append(st.Metrics,
		NewFloorMetric(stageName, "explore_below_fold_count", float64(exploreBelowFold), float64(minBelowFold),
			fmt.Sprintf("source=%s", digest.ExploreSourceBelowFold)),
		NewFloorMetric(stageName, "explore_dropped_count", float64(exploreDropped), float64(minDropped),
			fmt.Sprintf("source=%s", digest.ExploreSourceDropped)),
		NewFloorMetric(stageName, "explore_validity_rate", exploreValidRate, 1.0,
			fmt.Sprintf("%d/%d explore rows valid and disjoint from TopOpen", exploreValid, len(exploreShown))).WithWilsonCI(exploreValid, len(exploreShown)),
	)

	// 6. Stale-board suppression across New, TopOpen, and Explore.
	staleLeaks := 0
	for _, s := range shown {
		if s.Section == digest.SectionSaved {
			continue
		}
		if p := pipeline.BoardPrefix(s.Key); p != "" && opts.StaleBoards[p] {
			staleLeaks++
		}
	}
	st.Metrics = append(st.Metrics, NewCeilingMetric(
		stageName, "stale_board_leak_count", float64(staleLeaks), 0,
		fmt.Sprintf("stale_boards=%d", len(opts.StaleBoards)),
	))

	// 7. RankContext vs digest.RenderShown parity on scored rows.
	parityChecked, parityMatched := 0, 0
	for _, s := range shown {
		if s.NotScored || s.Section == digest.SectionSaved {
			continue
		}
		rec, ok := g.recByKey[s.Key]
		if !ok {
			continue
		}
		// Score the record the digest scored: an Explore draw is hydrated.
		if full, ok := g.hydrate(rec); ok {
			rec = full
		}
		parityChecked++
		got := rc.ScoreOf(rec)
		if math.Abs(got.Score-s.Result.Score) <= 1e-9 && math.Abs(got.Relevance-s.Result.Relevance) <= 1e-9 {
			parityMatched++
		}
	}
	parityRate := 0.0
	if parityChecked > 0 {
		parityRate = float64(parityMatched) / float64(parityChecked)
	}
	st.Metrics = append(st.Metrics, NewFloorMetric(
		stageName, "rank_context_parity_rate", parityRate, 1.0,
		fmt.Sprintf("%d/%d scored rows match RankContext.ScoreOf", parityMatched, parityChecked),
	).WithWilsonCI(parityMatched, parityChecked))

	return st, nil
}

// topOpenFitOrder counts the Top open positions that hold the row production
// would put there: expected is the eligible pool sorted by CompareRelevance,
// diversified (topOpen in internal/digest) and cut to Top open's length.
// Comparing adjacent rows instead would fail a correct list, because Diversify
// moves a company's surplus row below a less relevant row of another company.
// A list longer or shorter than expected counts its missing positions as wrong.
func topOpenFitOrder(shown []digest.Shown, expected []posting.Key) (ok, total int) {
	total = max(len(shown), len(expected))
	for i := 0; i < min(len(shown), len(expected)); i++ {
		if shown[i].Key == expected[i] {
			ok++
		}
	}
	return ok, total
}

// newRolesBuckets splits the rendered New-role keys into the lists the digest
// diversifies separately: Ranked (with its unsure and coverage_unknown rows)
// and Not ranked. renderedKeys is the New list in render order.
func newRolesBuckets(shown []digest.Shown, renderedKeys []posting.Key) [][]posting.Key {
	unranked := make(map[posting.Key]bool)
	for _, s := range shown {
		if s.Section == digest.SectionUnranked {
			unranked[s.Key] = true
		}
	}
	var ranked, notRanked []posting.Key
	for _, k := range renderedKeys {
		if unranked[k] {
			notRanked = append(notRanked, k)
		} else {
			ranked = append(ranked, k)
		}
	}
	return [][]posting.Key{ranked, notRanked}
}

// exploreRowValid reports an Explore row's stratum and whether it is a draw
// production's explore could make: the source record is unmarked, not in Top
// open, active for surfacing (pipeline.IsActiveForSurface), within the max age
// (with undated AgeNeutral employers exempt), not hard-excluded
// (pipeline.Excluded), and in the stratum its own status names (not only the
// row's copy of it).
func exploreRowValid(s digest.Shown, rec ledger.Record, ok bool, topOpenSet map[posting.Key]bool, m map[posting.Key]marks.Mark, vis pipeline.VisibilityOptions, maxAge time.Duration, ageNeutral map[string]bool) (string, bool) {
	valid := ok &&
		!topOpenSet[s.Key] &&
		m[s.Key] == marks.None &&
		s.PSelect > 0 && s.PSelect <= 1 &&
		pipeline.IsActiveForSurface(rec, vis) &&
		!exceedsMaxAge(rec, vis.Now, maxAge, ageNeutral)
	switch {
	case s.Source == digest.ExploreSourceBelowFold && s.Status == posting.Digested:
		return digest.ExploreSourceBelowFold, valid && rec.Status == posting.Digested
	case s.Source == digest.ExploreSourceDropped && s.Status == posting.Dropped:
		return digest.ExploreSourceDropped, valid && rec.Status == posting.Dropped && !pipeline.Excluded(rec) && strings.TrimSpace(rec.Annotations[ledger.AnnTriagePrefix+"backend"]) != pipeline.ExcludeBackend
	}
	return "", false
}

func exceedsMaxAge(r ledger.Record, now time.Time, maxAge time.Duration, ageNeutral map[string]bool) bool {
	if len(ageNeutral) > 0 {
		if _, src := jobinsight.Fresh(r.Posting.PostedAt, r.FirstSeen, now); src == jobinsight.FromSeen && ageNeutral[strings.ToLower(strings.TrimSpace(r.Posting.Company))] {
			return false
		}
	}
	if maxAge < 0 || now.IsZero() {
		return false
	}
	if maxAge == 0 {
		maxAge = digest.DefaultTopOpenMaxAge
	}
	ref, src, _ := jobinsight.FreshAge(r.Posting.PostedAt, r.FirstSeen, time.Time{}, now)
	if src == jobinsight.FromSeen && len(ageNeutral) > 0 && ageNeutral[strings.ToLower(strings.TrimSpace(r.Posting.Company))] {
		return false
	}
	if ref.IsZero() || ref.After(now) {
		return false
	}
	return now.Sub(ref) > maxAge
}

// maxCanonicalCompanyCount is the most rows one canonical company holds in the
// first window keys, leaving out over-cap rows Diversify could not avoid.
// jobinsight.Diversify never drops a row: when a list runs out of rows from
// companies still under perCompany, its deferred surplus fills the rest of the
// window. A surplus row is unavoidable when no row of the eligible pool that is
// not already shown above it belongs to a company still under the cap (or to
// no company, which is never capped); it is counted in unavoidable instead.
// Otherwise it is a capping failure and is counted. pool is the list keys was
// cut from (Top open shows a prefix of its eligible pool); nil means keys
// itself, for a list rendered in full.
func maxCanonicalCompanyCount(keys, pool []posting.Key, recByKey map[posting.Key]ledger.Record, co *samecompany.Companies, window, perCompany int) (maxCount int, topCo string, unavoidable int) {
	if pool == nil {
		pool = keys
	}
	idOf := func(k posting.Key) (string, bool) {
		r, ok := recByKey[k]
		if !ok {
			return "", false
		}
		return co.ID(r.Key, r.Posting.Company), true
	}
	limit := min(len(keys), window)
	running := make(map[string]int, limit)
	above := make(map[posting.Key]bool, limit)
	counts := make(map[string]int, limit)
	for i := 0; i < limit; i++ {
		k := keys[i]
		id, ok := idOf(k)
		surplus := ok && id != "" && running[id] >= perCompany
		if ok && id != "" {
			running[id]++
		}
		if surplus && !replacementBelow(pool, above, running, idOf, perCompany) {
			above[k] = true
			unavoidable++
			continue
		}
		above[k] = true
		if !ok || id == "" {
			continue
		}
		counts[id]++
		if counts[id] > maxCount || (counts[id] == maxCount && id < topCo) {
			maxCount = counts[id]
			topCo = id
		}
	}
	return maxCount, topCo, unavoidable
}

// replacementBelow reports whether pool holds a row not yet shown (above)
// whose company is under perCompany in the rows shown so far (running), or
// that has no company: a row Diversify would have placed first.
func replacementBelow(pool []posting.Key, above map[posting.Key]bool, running map[string]int, idOf func(posting.Key) (string, bool), perCompany int) bool {
	for _, p := range pool {
		if above[p] {
			continue
		}
		id, ok := idOf(p)
		if !ok {
			continue
		}
		if id == "" || running[id] < perCompany {
			return true
		}
	}
	return false
}

func precisionAt5And10(rel eval.Relevance, orderingName string) (float64, float64, eval.Count, eval.Count, error) {
	var p5, p10 float64
	var c5, c10 eval.Count
	found := map[int]bool{}
	for _, row := range rel.Precision {
		if row.Ordering != orderingName {
			continue
		}
		if row.N == 0 {
			return 0, 0, c5, c10, fmt.Errorf("harness: ordering %s @%d has n=0", orderingName, row.K)
		}
		p := float64(row.Wanted) / float64(row.N)
		switch row.K {
		case 5:
			p5, c5, found[5] = p, row.Count, true
		case 10:
			p10, c10, found[10] = p, row.Count, true
		}
	}
	for _, k := range []int{5, 10} {
		if !found[k] {
			return 0, 0, c5, c10, fmt.Errorf("harness: ordering %s missing precision@%d", orderingName, k)
		}
	}
	return p5, p10, c5, c10, nil
}

func buildAgeDecayedTopOpen(recs []ledger.Record, m map[posting.Key]marks.Mark, rc jobinsight.RankContext, co *samecompany.Companies, n int, vis pipeline.VisibilityOptions, maxAge time.Duration, ageNeutral map[string]bool) []digest.Shown {
	if n <= 0 {
		return nil
	}
	pool, scores := topOpenPoolOrder(recs, m, rc, co, vis, maxAge, ageNeutral, jobinsight.ComparePriority)
	limit := min(n, len(pool))
	out := make([]digest.Shown, 0, limit)
	for i, r := range pool[:limit] {
		out = append(out, digest.Shown{
			Key:      r.Key,
			Section:  digest.SectionTopOpen,
			Position: i + 1,
			Status:   r.Status,
			Result:   scores[r.Key],
		})
	}
	return out
}

// topOpenPoolOrder is the eligible Top open pool (as internal/digest topOpen
// filters it) sorted by cmp and diversified, with each record's score: Top
// open is its first n rows.
func topOpenPoolOrder(recs []ledger.Record, m map[posting.Key]marks.Mark, rc jobinsight.RankContext, co *samecompany.Companies, vis pipeline.VisibilityOptions, maxAge time.Duration, ageNeutral map[string]bool, cmp func(a, b jobinsight.Result, ka, kb string) int) ([]ledger.Record, map[posting.Key]jobinsight.Result) {
	var pool []ledger.Record
	scores := make(map[posting.Key]jobinsight.Result)
	for _, r := range recs {
		if r.Status == posting.Digested && m[r.Key] == marks.None && pipeline.IsActiveForSurface(r, vis) && !exceedsMaxAge(r, vis.Now, maxAge, rc.AgeNeutral) {
			pool = append(pool, r)
			scores[r.Key] = rc.ScoreOf(r)
		}
	}
	slices.SortStableFunc(pool, func(a, b ledger.Record) int {
		return cmp(scores[a.Key], scores[b.Key], string(a.Key), string(b.Key))
	})
	rows := jobinsight.Diversify(len(pool),
		func(i int) string { return co.ID(pool[i].Key, pool[i].Posting.Company) },
		nil,
		jobinsight.DiversityPerCompany, jobinsight.DiversityWindow)
	out := make([]ledger.Record, len(rows))
	for i, row := range rows {
		out[i] = pool[row.Index]
	}
	return out, scores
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

func findBackendRow(rows []eval.BackendRow, backend, slot string) (eval.BackendRow, bool) {
	for _, r := range rows {
		if r.Backend == backend && r.Slot == slot {
			return r, true
		}
	}
	return eval.BackendRow{}, false
}

// backendCalibrationSamples extracts the per-posting squared errors and binary
// log-losses scored by eval.BuildRelevance for backend and fit slot, in
// deterministic ledger record order, for fixed-seed bootstrap CIs.
func backendCalibrationSamples(recs []ledger.Record, labels map[posting.Key]eval.Entry, backend string, useDomainFit bool) (sqErrs, logLosses []float64) {
	wantSlot := "role_fit"
	if useDomainFit {
		wantSlot = jdtriage.SlotDomainFit
	}
	for _, r := range recs {
		e, ok := labels[r.Key]
		if !ok || eval.SelectedOnReading(e.Source) {
			continue
		}
		v, ok := e.Labels[eval.WouldApply]
		if !ok || (v != "yes" && v != "maybe" && v != "no") {
			continue
		}
		slot, pre := "role_fit", ledger.AnnTriagePrefix+"role_fit"
		if useDomainFit {
			dfPre := ledger.AnnTriagePrefix + jdtriage.SlotDomainFit
			if r.Annotations[dfPre+ledger.AnnTriageSuffixReading] == "answered" && jdtriage.ValidDomainFit(r.Annotations[dfPre]) {
				slot, pre = jdtriage.SlotDomainFit, dfPre
			}
		}
		if slot != wantSlot || r.Annotations[pre+ledger.AnnTriageSuffixReading] != "answered" {
			continue
		}
		if r.Annotations[pre+ledger.AnnTriageSuffixBackend] != backend {
			continue
		}
		if !eval.PositiveReadings[r.Annotations[pre]] {
			continue
		}
		p, err := strconv.ParseFloat(r.Annotations[pre+ledger.AnnTriageSuffixP], 64)
		if err != nil || math.IsNaN(p) || p < 0 || p > 1 {
			continue
		}
		y := 0.0
		if v == "yes" || v == "maybe" {
			y = 1.0
		}
		sqErrs = append(sqErrs, (p-y)*(p-y))
		logLosses = append(logLosses, binaryLogLoss(p, y))
	}
	return sqErrs, logLosses
}

type relMetrics struct {
	P5     float64
	P10    float64
	P20    float64
	C5     eval.Count
	C10    eval.Count
	C20    eval.Count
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
			m.P5, m.C5, found[5] = p, row.Count, true
		case 10:
			m.P10, m.C10, found[10] = p, row.Count, true
		case 20:
			m.P20, m.C20, found[20] = p, row.Count, true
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

func relevanceFloorMetrics(stage, prefix string, got relMetrics, fl RelevanceFloor, keys, poolKeys []posting.Key, grades map[posting.Key]int, seed uint64) []MetricResult {
	ndcg10M := NewFloorMetric(stage, prefix+"ndcg_at_10", got.NDCG10, fl.NDCG10, "")
	if lo, hi, ok := bootstrapNDCGCI(keys, poolKeys, grades, 10, seed); ok {
		ndcg10M = ndcg10M.WithCI(lo, hi, min(10, len(keys)), "bootstrap")
	}
	ndcg20M := NewFloorMetric(stage, prefix+"ndcg_at_20", got.NDCG20, fl.NDCG20, "")
	if lo, hi, ok := bootstrapNDCGCI(keys, poolKeys, grades, 20, seed+1); ok {
		ndcg20M = ndcg20M.WithCI(lo, hi, min(20, len(keys)), "bootstrap")
	}
	return []MetricResult{
		NewFloorMetric(stage, prefix+"precision_at_5", got.P5, fl.P5, "").WithWilsonCI(got.C5.Wanted, got.C5.N),
		NewFloorMetric(stage, prefix+"precision_at_10", got.P10, fl.P10, "").WithWilsonCI(got.C10.Wanted, got.C10.N),
		NewFloorMetric(stage, prefix+"precision_at_20", got.P20, fl.P20, "").WithWilsonCI(got.C20.Wanted, got.C20.N),
		ndcg10M,
		ndcg20M,
	}
}
