package dedupeval

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/bharathvbcr/Vani/internal/ledger"
	"github.com/bharathvbcr/Vani/internal/pipeline"
	"github.com/bharathvbcr/Vani/internal/posting"
	"github.com/bharathvbcr/Vani/internal/semantic"
	"github.com/bharathvbcr/Vani/internal/sources"
)

// Evaluate runs all labeled pairs in opts.CorpusDir through Vani's real
// reconciliation and near-duplicate stages, verifies survivor direction and
// annotations, computes overall and per-stratum metrics, compares against an
// optional baseline, and evaluates quality gates.
func Evaluate(ctx context.Context, opts Options) (Scorecard, error) {
	start := time.Now()
	mode := opts.Mode
	if mode == "" {
		mode = ModeReplay
	}
	if mode != ModeReplay && mode != ModeLive {
		return Scorecard{}, fmt.Errorf("dedupeval: unknown mode %q (want %q or %q)", mode, ModeReplay, ModeLive)
	}

	gateCfg := opts.Gate
	if len(gateCfg.RequiredStrata) == 0 && len(gateCfg.Strata) == 0 && gateCfg.Overall == (StratumGate{}) {
		gateCfg = DefaultGateConfig()
	}

	cases, err := LoadCorpus(opts.CorpusDir, gateCfg.RequiredStrata)
	if err != nil {
		return Scorecard{}, err
	}

	var baseline *Scorecard
	if opts.BaselineFile != "" {
		baseline, err = LoadBaseline(opts.BaselineFile)
		if err != nil {
			return Scorecard{}, err
		}
	}

	tmpRoot, err := os.MkdirTemp("", "vani-dedup-eval-*")
	if err != nil {
		return Scorecard{}, fmt.Errorf("dedupeval: create temp dir: %w", err)
	}
	defer os.RemoveAll(tmpRoot)

	var (
		emb         semantic.Embedder
		embCloser   io.Closer
		vecCache    *semantic.VectorCache
		cachedVecFn func(title, desc string) ([]float32, bool)
	)
	if mode == ModeReplay {
		vecPath := opts.VectorsFile
		if vecPath == "" {
			vecPath = filepath.Join(opts.CorpusDir, "vectors.json")
		}
		rv, err := LoadReplayVectors(vecPath)
		if err != nil {
			return Scorecard{}, err
		}
		re := &replayEmbedder{rv: rv}
		emb = re
		cachedVecFn = re.cachedVector
	} else {
		emb, embCloser, err = openLiveEmbedder(ctx)
		if err != nil {
			return Scorecard{}, err
		}
		defer embCloser.Close()
		vecCache, err = semantic.OpenVectorCache(filepath.Join(tmpRoot, "semantic"), 0)
		if err != nil {
			return Scorecard{}, fmt.Errorf("dedupeval: open live vector cache: %w", err)
		}
		var docs []semantic.Doc
		for _, tc := range cases {
			if needsSemantic(tc) {
				docs = append(docs,
					semantic.Doc{Title: tc.A.Title, Description: tc.A.Description},
					semantic.Doc{Title: tc.B.Title, Description: tc.B.Description},
				)
			}
		}
		if len(docs) > 0 {
			if _, err := semantic.WarmDupVectors(ctx, emb, vecCache, docs, len(docs)); err != nil {
				return Scorecard{}, fmt.Errorf("dedupeval: warm live vectors: %w", err)
			}
		}
		cachedVecFn = semantic.NewCachedDupVectorLookup(emb, vecCache)
	}

	baseTime := opts.Now
	if baseTime.IsZero() {
		baseTime = time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	}

	results := make([]CaseResult, 0, len(cases))
	for i, tc := range cases {
		if err := ctx.Err(); err != nil {
			return Scorecard{}, err
		}
		caseDir := filepath.Join(tmpRoot, fmt.Sprintf("case-%04d", i))
		res, err := evalCase(ctx, caseDir, baseTime, tc, emb, vecCache, cachedVecFn)
		if err != nil {
			return Scorecard{}, fmt.Errorf("dedupeval: case %s: %w", tc.ID, err)
		}
		results = append(results, res)
	}

	sc := Scorecard{
		Schema:     ScorecardSchemaVersion,
		Mode:       mode,
		CorpusDir:  opts.CorpusDir,
		DurationMS: time.Since(start).Milliseconds(),
		Cases:      results,
	}

	sc.Overall, sc.Strata, sc.Gate = aggregateAndGate(results, gateCfg)
	if baseline != nil {
		sc.BaselineDiff = CompareBaseline(opts.BaselineFile, *baseline, sc)
	}
	return sc, nil
}

func needsSemantic(tc PairCase) bool {
	return tc.Stratum == StratumSemanticVeto ||
		tc.Expect.CosinePresent ||
		tc.Expect.CosineMin != nil ||
		tc.Expect.CosineMax != nil ||
		tc.Expect.Veto != nil
}

func evalCase(
	ctx context.Context,
	dir string,
	baseTime time.Time,
	tc PairCase,
	emb semantic.Embedder,
	vecCache *semantic.VectorCache,
	cachedVecFn func(title, desc string) ([]float32, bool),
) (CaseResult, error) {
	l, err := ledger.Open(dir)
	if err != nil {
		return CaseResult{}, fmt.Errorf("open ledger: %w", err)
	}
	defer l.Close()

	kA, err := buildKey(tc.A)
	if err != nil {
		return CaseResult{}, err
	}
	kB, err := buildKey(tc.B)
	if err != nil {
		return CaseResult{}, err
	}

	pA := specToPosting(kA, tc.A)
	pB := specToPosting(kB, tc.B)
	atA := baseTime.Add(time.Duration(tc.A.OffsetMins) * time.Minute)
	atB := baseTime.Add(time.Duration(tc.B.OffsetMins) * time.Minute)
	if tc.A.OffsetMins == 0 && tc.B.OffsetMins == 0 {
		atB = baseTime.Add(time.Hour)
	}
	now := atA
	if atB.After(now) {
		now = atB
	}
	now = now.Add(time.Hour)

	protectedFn := func(k posting.Key) bool {
		return (k == kA && tc.A.Protected) || (k == kB && tc.B.Protected)
	}
	workedOnFn := func(copyKey, _ posting.Key) bool {
		return (copyKey == kA && tc.A.WorkedOn) || (copyKey == kB && tc.B.WorkedOn)
	}
	carryOverFn := func(copyKey, _ posting.Key) bool {
		return (copyKey == kA && tc.A.CarryOver) || (copyKey == kB && tc.B.CarryOver)
	}

	switch tc.Stage {
	case StageReconcile:
		rc := pipeline.NewReconciler(l)
		if tc.A.Protected || tc.B.Protected {
			rc.Protect(protectedFn)
		}
		if tc.A.WorkedOn || tc.B.WorkedOn {
			rc.WorkedOn(workedOnFn)
		}
		if tc.A.Status != posting.Live {
			if err := l.Append(ctx, ledger.Event{
				V: ledger.SchemaVersion, At: atA, Key: kA, Status: tc.A.Status, Posting: &pA,
			}); err != nil {
				return CaseResult{}, fmt.Errorf("append A: %w", err)
			}
		} else {
			if _, err := rc.Reconcile(ctx, boardOf(tc.A), []posting.Posting{pA}, atA); err != nil {
				return CaseResult{}, fmt.Errorf("reconcile A: %w", err)
			}
		}
		if _, err := rc.Reconcile(ctx, boardOf(tc.B), []posting.Posting{pB}, atB); err != nil {
			return CaseResult{}, fmt.Errorf("reconcile B: %w", err)
		}

	default: // StageNearDup
		if err := l.Append(ctx, ledger.Event{
			V: ledger.SchemaVersion, At: atA, Key: kA, Status: tc.A.Status, Posting: &pA,
		}); err != nil {
			return CaseResult{}, fmt.Errorf("append A: %w", err)
		}
		if err := l.Append(ctx, ledger.Event{
			V: ledger.SchemaVersion, At: atB, Key: kB, Status: tc.B.Status, Posting: &pB,
		}); err != nil {
			return CaseResult{}, fmt.Errorf("append B: %w", err)
		}
		if tc.Distractors != nil && tc.Distractors.Count > 0 {
			if err := appendDistractors(ctx, l, baseTime, *tc.Distractors); err != nil {
				return CaseResult{}, fmt.Errorf("append distractors: %w", err)
			}
		}

		ndOpt := pipeline.NearDupOptions{
			Deadline: 10 * time.Second,
		}
		if tc.A.Protected || tc.B.Protected {
			ndOpt.Protected = protectedFn
		}
		if tc.A.WorkedOn || tc.B.WorkedOn {
			ndOpt.WorkedOn = workedOnFn
		}
		if tc.A.CarryOver || tc.B.CarryOver {
			ndOpt.CarryOver = carryOverFn
		}
		if needsSemantic(tc) {
			titles := semantic.NewTitleIndex()
			titles.Add(pA.Title, pA.Description)
			titles.Add(pB.Title, pB.Description)
			ndOpt.Similarity = semantic.NewTitledSimilarity(emb, vecCache, titles)
			ndOpt.CachedVector = cachedVecFn
			ndOpt.DigestedSimilarityBudget = 2 * time.Second
		}

		rep, err := pipeline.AnnotateNearDuplicates(ctx, l, now, ndOpt)
		if err != nil {
			return CaseResult{}, fmt.Errorf("annotate near-duplicates: %w", err)
		}
		if rep.Partial {
			return CaseResult{}, fmt.Errorf("near-duplicate stage cut short (Partial=true)")
		}
	}

	recA, okA := l.Get(kA)
	recB, okB := l.Get(kB)
	if !okA || !okB {
		return CaseResult{}, fmt.Errorf("missing ledger record after run (okA=%v okB=%v)", okA, okB)
	}

	return scoreCase(tc, kA, kB, recA, recB), nil
}

func appendDistractors(ctx context.Context, l ledger.Ledger, baseTime time.Time, d DistractorSpec) error {
	for i := range d.Count {
		spec := PostingSpec{
			ATS:     d.ATS,
			Board:   d.Board,
			ID:      fmt.Sprintf("dist-%04d", i),
			Company: d.Company,
		}
		k, err := buildKey(spec)
		if err != nil {
			return err
		}
		p := posting.Posting{
			Key:         k,
			ATS:         d.ATS,
			Company:     d.Company,
			Title:       fmt.Sprintf("%s %d", d.TitlePrefix, i),
			Location:    d.Location,
			Remote:      d.Remote,
			Description: d.Description,
		}
		at := baseTime.Add(time.Duration(i+1) * time.Second)
		if err := l.Append(ctx, ledger.Event{
			V: ledger.SchemaVersion, At: at, Key: k, Status: posting.Live, Posting: &p,
		}); err != nil {
			return err
		}
	}
	return nil
}

func specToPosting(k posting.Key, s PostingSpec) posting.Posting {
	return posting.Posting{
		Key:         k,
		ATS:         s.ATS,
		Company:     s.Company,
		Title:       s.Title,
		Location:    s.Location,
		Remote:      s.Remote,
		URL:         s.URL,
		ApplyURL:    s.ApplyURL,
		Description: s.Description,
		SourceHost:  s.SourceHost,
	}
}

func boardOf(s PostingSpec) sources.Board {
	return sources.Board{
		ATS:     s.ATS,
		Token:   s.Board,
		Company: s.Company,
	}
}

func scoreCase(tc PairCase, kA, kB posting.Key, recA, recB ledger.Record) CaseResult {
	res := CaseResult{
		ID:                tc.ID,
		Stratum:           tc.Stratum,
		Stage:             tc.Stage,
		KeyA:              kA,
		KeyB:              kB,
		ExpectedDuplicate: tc.Expect.Duplicate,
		ExpectedSurvivor:  tc.Expect.Survivor,
	}

	aDupOfB := recA.Status == posting.Duplicate && recA.Annotations[pipeline.DuplicateOfKey] == string(kB)
	bDupOfA := recB.Status == posting.Duplicate && recB.Annotations[pipeline.DuplicateOfKey] == string(kA)
	anyDup := aDupOfB || bDupOfA || recA.Status == posting.Duplicate || recB.Status == posting.Duplicate

	res.GotDuplicate = anyDup
	var dupRec *ledger.Record
	switch {
	case aDupOfB && !bDupOfA:
		res.GotSurvivor = "B"
		dupRec = &recA
	case bDupOfA && !aDupOfB:
		res.GotSurvivor = "A"
		dupRec = &recB
	case recA.Status == posting.Duplicate:
		res.GotSurvivor = "other:" + recA.Annotations[pipeline.DuplicateOfKey]
		dupRec = &recA
	case recB.Status == posting.Duplicate:
		res.GotSurvivor = "other:" + recB.Annotations[pipeline.DuplicateOfKey]
		dupRec = &recB
	}

	if tc.Expect.Duplicate {
		if !anyDup {
			res.Failures = append(res.Failures, "expected duplicate fold, got non-duplicate")
		} else if res.GotSurvivor != tc.Expect.Survivor {
			res.WrongWayFold = true
			res.Failures = append(res.Failures, fmt.Sprintf("wrong-way fold: expected survivor %s, got %s", tc.Expect.Survivor, res.GotSurvivor))
		}
	} else if anyDup {
		res.Failures = append(res.Failures, fmt.Sprintf("expected non-duplicate, got false merge (survivor=%s)", res.GotSurvivor))
	}

	// Pick the record that carries duplicate/candidate/sibling annotations for inspection.
	annRec := dupRec
	if annRec == nil {
		switch {
		case tc.Expect.CandidateOf == "A" || tc.Expect.SiblingOf == "A":
			annRec = &recB
		case tc.Expect.CandidateOf == "B" || tc.Expect.SiblingOf == "B":
			annRec = &recA
		case recB.Annotations[pipeline.AnnDupCandidateOf] != "" || recB.Annotations[pipeline.AnnDupSiblingOf] != "":
			annRec = &recB
		case recA.Annotations[pipeline.AnnDupCandidateOf] != "" || recA.Annotations[pipeline.AnnDupSiblingOf] != "":
			annRec = &recA
		default:
			annRec = &recB
		}
	}

	if len(annRec.Annotations) > 0 {
		obs := make(map[string]string, len(annRec.Annotations))
		for k, v := range annRec.Annotations {
			if strings.HasPrefix(k, "dup.") || k == pipeline.DuplicateOfKey {
				obs[k] = v
			}
		}
		if len(obs) > 0 {
			res.ObservedAnnotations = obs
		}
	}

	var annMismatches []string
	if tc.Expect.Method != "" {
		got := annRec.Annotations[pipeline.AnnDupMethod]
		if got != tc.Expect.Method {
			annMismatches = append(annMismatches, fmt.Sprintf("dup.method: want %q, got %q", tc.Expect.Method, got))
		}
	}
	if tc.Expect.Widened != nil {
		got := annRec.Annotations[pipeline.AnnDupWidened]
		if got != *tc.Expect.Widened {
			annMismatches = append(annMismatches, fmt.Sprintf("dup.widened: want %q, got %q", *tc.Expect.Widened, got))
		}
	}
	if tc.Expect.CandidateOf != "" {
		wantKey := kA
		if tc.Expect.CandidateOf == "B" {
			wantKey = kB
		}
		got := annRec.Annotations[pipeline.AnnDupCandidateOf]
		if got != string(wantKey) {
			annMismatches = append(annMismatches, fmt.Sprintf("dup.candidate_of: want %q, got %q", wantKey, got))
		}
	}
	if tc.Expect.NoCandidateOf {
		if recA.Annotations[pipeline.AnnDupCandidateOf] != "" || recB.Annotations[pipeline.AnnDupCandidateOf] != "" {
			annMismatches = append(annMismatches, fmt.Sprintf("expected no dup.candidate_of, got A=%q B=%q",
				recA.Annotations[pipeline.AnnDupCandidateOf], recB.Annotations[pipeline.AnnDupCandidateOf]))
		}
	}
	if tc.Expect.SiblingOf != "" {
		wantKey := kA
		if tc.Expect.SiblingOf == "B" {
			wantKey = kB
		}
		got := annRec.Annotations[pipeline.AnnDupSiblingOf]
		if got != string(wantKey) {
			annMismatches = append(annMismatches, fmt.Sprintf("dup.sibling_of: want %q, got %q", wantKey, got))
		}
	}
	if tc.Expect.CosinePresent || tc.Expect.CosineMin != nil || tc.Expect.CosineMax != nil {
		rawCos := annRec.Annotations[pipeline.AnnDupCosine]
		if rawCos == "" {
			annMismatches = append(annMismatches, "dup.cosine: expected present, got empty")
		} else {
			cos, err := strconv.ParseFloat(rawCos, 64)
			if err != nil {
				annMismatches = append(annMismatches, fmt.Sprintf("dup.cosine: invalid float %q", rawCos))
			} else {
				if tc.Expect.CosineMin != nil && cos < *tc.Expect.CosineMin {
					annMismatches = append(annMismatches, fmt.Sprintf("dup.cosine: %.3f < min %.3f", cos, *tc.Expect.CosineMin))
				}
				if tc.Expect.CosineMax != nil && cos > *tc.Expect.CosineMax {
					annMismatches = append(annMismatches, fmt.Sprintf("dup.cosine: %.3f > max %.3f", cos, *tc.Expect.CosineMax))
				}
			}
		}
	}
	if tc.Expect.Veto != nil {
		got := annRec.Annotations[pipeline.AnnDupVeto]
		if got != *tc.Expect.Veto {
			annMismatches = append(annMismatches, fmt.Sprintf("dup.veto: want %q, got %q", *tc.Expect.Veto, got))
		}
	}

	if len(annMismatches) > 0 {
		res.AnnotationMismatches = annMismatches
		res.Failures = append(res.Failures, annMismatches...)
	}

	res.Passed = len(res.Failures) == 0
	return res
}

func computeMetrics(results []CaseResult) Metrics {
	var m Metrics
	m.Pairs = len(results)
	for _, r := range results {
		switch {
		case r.ExpectedDuplicate && r.GotDuplicate:
			m.TP++
		case r.ExpectedDuplicate && !r.GotDuplicate:
			m.FN++
		case !r.ExpectedDuplicate && r.GotDuplicate:
			m.FP++
		default:
			m.TN++
		}
		if r.WrongWayFold {
			m.WrongWayFolds++
		}
		if len(r.AnnotationMismatches) > 0 {
			m.AnnotationMismatches++
		}
	}
	switch {
	case m.TP+m.FP > 0:
		m.Precision = float64(m.TP) / float64(m.TP+m.FP)
	default:
		m.Precision = 1.0
	}
	switch {
	case m.TP+m.FN > 0:
		m.Recall = float64(m.TP) / float64(m.TP+m.FN)
	default:
		m.Recall = 1.0
	}
	if m.Precision+m.Recall > 0 {
		m.F1 = 2 * m.Precision * m.Recall / (m.Precision + m.Recall)
	}
	if m.FP+m.TN > 0 {
		m.FalseMergeRate = float64(m.FP) / float64(m.FP+m.TN)
	}
	return m
}

func checkGate(scope string, m Metrics, g StratumGate) []string {
	var failures []string
	if m.Precision+1e-9 < g.MinPrecision {
		failures = append(failures, fmt.Sprintf("%s: precision %.4f < min %.4f", scope, m.Precision, g.MinPrecision))
	}
	if m.Recall+1e-9 < g.MinRecall {
		failures = append(failures, fmt.Sprintf("%s: recall %.4f < min %.4f", scope, m.Recall, g.MinRecall))
	}
	if m.FalseMergeRate-1e-9 > g.MaxFalseMergeRate {
		failures = append(failures, fmt.Sprintf("%s: false_merge_rate %.4f > max %.4f", scope, m.FalseMergeRate, g.MaxFalseMergeRate))
	}
	if m.WrongWayFolds > g.MaxWrongWayFolds {
		failures = append(failures, fmt.Sprintf("%s: wrong_way_folds %d > max %d", scope, m.WrongWayFolds, g.MaxWrongWayFolds))
	}
	if m.AnnotationMismatches > g.MaxAnnotationMismatches {
		failures = append(failures, fmt.Sprintf("%s: annotation_mismatches %d > max %d", scope, m.AnnotationMismatches, g.MaxAnnotationMismatches))
	}
	return failures
}

func aggregateAndGate(results []CaseResult, cfg GateConfig) (Metrics, []StratumScore, GateResult) {
	overall := computeMetrics(results)

	byStratum := map[string][]CaseResult{}
	for _, r := range results {
		byStratum[r.Stratum] = append(byStratum[r.Stratum], r)
	}

	// Deterministic stratum ordering: RequiredStrata first, then any additional sorted.
	var names []string
	seen := map[string]bool{}
	for _, req := range cfg.RequiredStrata {
		if _, ok := byStratum[req]; ok {
			names = append(names, req)
			seen[req] = true
		}
	}
	var extras []string
	for name := range byStratum {
		if !seen[name] {
			extras = append(extras, name)
		}
	}
	slices.SortFunc(extras, cmp.Compare)
	names = append(names, extras...)

	var gateFailures []string
	strata := make([]StratumScore, 0, len(names))
	for _, name := range names {
		m := computeMetrics(byStratum[name])
		sg, ok := cfg.Strata[name]
		if !ok {
			sg = cfg.Overall
		}
		fails := checkGate(fmt.Sprintf("stratum %q", name), m, sg)
		strata = append(strata, StratumScore{
			Stratum:  name,
			Metrics:  m,
			Passed:   len(fails) == 0,
			Failures: fails,
		})
		gateFailures = append(gateFailures, fails...)
	}

	overallFails := checkGate("overall", overall, cfg.Overall)
	gateFailures = append(gateFailures, overallFails...)

	return overall, strata, GateResult{
		Passed:   len(gateFailures) == 0,
		Failures: gateFailures,
	}
}

// CompareBaseline computes current minus baseline deltas for overall and each stratum.
func CompareBaseline(path string, base, cur Scorecard) *BaselineDiff {
	diff := &BaselineDiff{
		BaselinePath: path,
		Overall:      deltaOf(base.Overall, cur.Overall),
		Strata:       map[string]MetricDelta{},
	}
	baseStrata := map[string]Metrics{}
	for _, s := range base.Strata {
		baseStrata[s.Stratum] = s.Metrics
	}
	for _, s := range cur.Strata {
		if bm, ok := baseStrata[s.Stratum]; ok {
			diff.Strata[s.Stratum] = deltaOf(bm, s.Metrics)
		}
	}
	return diff
}

func deltaOf(base, cur Metrics) MetricDelta {
	return MetricDelta{
		Precision:            cur.Precision - base.Precision,
		Recall:               cur.Recall - base.Recall,
		F1:                   cur.F1 - base.F1,
		FalseMergeRate:       cur.FalseMergeRate - base.FalseMergeRate,
		WrongWayFolds:        cur.WrongWayFolds - base.WrongWayFolds,
		AnnotationMismatches: cur.AnnotationMismatches - base.AnnotationMismatches,
	}
}

// DupTextHash returns the lowercase hex SHA-256 of semantic.DupText(title, desc),
// used as the lookup key in ReplayVectors.Vectors.
func DupTextHash(title, desc string) string {
	return hashText(semantic.DupText(title, desc))
}

func hashText(text string) string {
	sum := sha256.Sum256([]byte(text))
	return hex.EncodeToString(sum[:])
}

type replayEmbedder struct {
	rv *ReplayVectors
}

func (r *replayEmbedder) Model() string {
	if r.rv.Model != "" {
		return r.rv.Model
	}
	return "dedup-eval-replay"
}

func (r *replayEmbedder) Embed(ctx context.Context, texts []string, _ semantic.Kind) ([][]float32, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	out := make([][]float32, len(texts))
	for i, text := range texts {
		h := hashText(text)
		v, ok := r.rv.Vectors[h]
		if !ok {
			return nil, fmt.Errorf("dedupeval: replay vector miss for sha256=%s", h[:16])
		}
		out[i] = normalizeCopy(v)
	}
	return out, nil
}

func (r *replayEmbedder) cachedVector(title, desc string) ([]float32, bool) {
	h := DupTextHash(title, desc)
	v, ok := r.rv.Vectors[h]
	if !ok {
		return nil, false
	}
	return normalizeCopy(v), true
}

func normalizeCopy(v []float32) []float32 {
	var sq float64
	for _, x := range v {
		sq += float64(x) * float64(x)
	}
	if sq == 0 {
		return append([]float32(nil), v...)
	}
	inv := float32(1.0 / math.Sqrt(sq))
	out := make([]float32, len(v))
	for i, x := range v {
		out[i] = x * inv
	}
	return out
}
