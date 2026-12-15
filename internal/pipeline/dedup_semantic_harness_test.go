package pipeline

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/bharathvbcr/Vani/internal/ledger"
	"github.com/bharathvbcr/Vani/internal/posting"
	"github.com/bharathvbcr/Vani/internal/semantic"
)

const (
	// SemanticReplayCorpusVersion is the schema version of the synthetic semantic corpus.
	SemanticReplayCorpusVersion = "dedup-semantic-replay.v1"
	// SemanticEvalMetricsSchema identifies the structured SEMANTIC_DEDUP_EVAL_METRICS payload.
	SemanticEvalMetricsSchema = "dedup-semantic-eval-metrics.v1"
	// SemanticEvalBaselineSchema identifies the committed semantic baseline JSON file.
	SemanticEvalBaselineSchema = "dedup-semantic-eval-baseline.v1"
)

// SemanticReplayCorpus is a hand-written synthetic corpus for offline evaluation
// of semantic.NewSimilarity, semantic.NewTitledSimilarity, semantic.TitleIndex,
// semantic.NewCachedDupVectorLookup, contrast vetoes, circuit-breaker limits,
// and strict Rule 7 non-demotion invariants.
type SemanticReplayCorpus struct {
	Version             string                  `json:"version"`
	Description         string                  `json:"description,omitempty"`
	EmbedderDim         int                     `json:"embedder_dim"`
	Synonyms            [][]string              `json:"synonyms,omitempty"`
	OpenPairs           []SemanticOpenPair      `json:"open_pairs"`
	TitleIndexCases     SemanticTitleIndexCases `json:"title_index_cases"`
	DigestedPairs       []SemanticDigestedPair  `json:"digested_pairs"`
	CircuitBreakerPairs int                     `json:"circuit_breaker_pairs"`
}

// SemanticPostingSpec is a synthetic posting entry in SemanticReplayCorpus.
type SemanticPostingSpec struct {
	Key         posting.Key `json:"key"`
	ATS         posting.ATS `json:"ats"`
	Company     string      `json:"company"`
	Title       string      `json:"title"`
	Location    string      `json:"location,omitempty"`
	Remote      bool        `json:"remote,omitempty"`
	Description string      `json:"description"`
}

// SemanticOpenPair exercises open lexical candidate cosine scoring under both
// semantic.NewSimilarity and semantic.NewTitledSimilarity.
type SemanticOpenPair struct {
	Name            string              `json:"name"`
	ExpectCandidate bool                `json:"expect_candidate"`
	ExpectCosine    bool                `json:"expect_cosine"`
	ExpectVeto      string              `json:"expect_veto,omitempty"`
	Employer        SemanticPostingSpec `json:"employer"`
	Candidate       SemanticPostingSpec `json:"candidate"`
}

// SemanticTitleIndexCases exercises TitleIndex disambiguation of shared >1 KiB
// intros and ambiguity suppression when two titles share an exact description.
type SemanticTitleIndexCases struct {
	SharedIntroPrefix    string `json:"shared_intro_prefix"`
	SharedIntroRepeats   int    `json:"shared_intro_repeats"`
	DistinctTitleA       string `json:"distinct_title_a"`
	DistinctTailA        string `json:"distinct_tail_a"`
	DistinctTitleB       string `json:"distinct_title_b"`
	DistinctTailB        string `json:"distinct_tail_b"`
	AmbiguousTitleA      string `json:"ambiguous_title_a"`
	AmbiguousTitleB      string `json:"ambiguous_title_b"`
	AmbiguousDescription string `json:"ambiguous_description"`
}

// SemanticDigestedPair exercises digested job-board semantic candidate search
// via semantic.WarmDupVectors and semantic.NewCachedDupVectorLookup.
type SemanticDigestedPair struct {
	Name            string              `json:"name"`
	ExpectCandidate bool                `json:"expect_candidate"`
	ExpectVeto      string              `json:"expect_veto,omitempty"`
	Employer        SemanticPostingSpec `json:"employer"`
	Board           SemanticPostingSpec `json:"board"`
}

// LoadSemanticReplayCorpus reads and validates a SemanticReplayCorpus JSON file.
func LoadSemanticReplayCorpus(path string) (*SemanticReplayCorpus, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("semantic replay: read %s: %w", path, err)
	}
	var c SemanticReplayCorpus
	if err := json.Unmarshal(raw, &c); err != nil {
		return nil, fmt.Errorf("semantic replay: decode %s: %w", path, err)
	}
	if err := c.Validate(); err != nil {
		return nil, err
	}
	return &c, nil
}

// Validate checks structural invariants on a SemanticReplayCorpus.
func (c *SemanticReplayCorpus) Validate() error {
	if c == nil {
		return errors.New("semantic replay: nil corpus")
	}
	if c.Version != SemanticReplayCorpusVersion {
		return fmt.Errorf("semantic replay: unsupported version %q (want %q)", c.Version, SemanticReplayCorpusVersion)
	}
	if len(c.OpenPairs) == 0 {
		return errors.New("semantic replay: corpus has no open_pairs")
	}
	if len(c.DigestedPairs) == 0 {
		return errors.New("semantic replay: corpus has no digested_pairs")
	}
	if c.CircuitBreakerPairs <= NearDupSimilarityBreaker {
		return fmt.Errorf("semantic replay: circuit_breaker_pairs (%d) must exceed NearDupSimilarityBreaker (%d)", c.CircuitBreakerPairs, NearDupSimilarityBreaker)
	}
	return nil
}

// SemanticModeMetrics holds candidate and contrast-veto confusion counts for one
// semantic evaluation slice.
type SemanticModeMetrics struct {
	Cases        int     `json:"cases"`
	TP           int     `json:"tp"`
	FP           int     `json:"fp"`
	TN           int     `json:"tn"`
	FN           int     `json:"fn"`
	Precision    float64 `json:"precision"`
	Recall       float64 `json:"recall"`
	F1           float64 `json:"f1"`
	VetoChecked  int     `json:"veto_checked"`
	VetoCorrect  int     `json:"veto_correct"`
	VetoAccuracy float64 `json:"veto_accuracy"`
}

func (m *SemanticModeMetrics) finalize() {
	if m.TP+m.FP > 0 {
		m.Precision = roundMetric(float64(m.TP) / float64(m.TP+m.FP))
	} else if m.FN == 0 {
		m.Precision = 1.0
	}
	if m.TP+m.FN > 0 {
		m.Recall = roundMetric(float64(m.TP) / float64(m.TP+m.FN))
	} else if m.FP == 0 {
		m.Recall = 1.0
	}
	if m.Precision+m.Recall > 0 {
		m.F1 = roundMetric(2 * m.Precision * m.Recall / (m.Precision + m.Recall))
	}
	m.VetoAccuracy = 1.0
	if m.VetoChecked > 0 {
		m.VetoAccuracy = roundMetric(float64(m.VetoCorrect) / float64(m.VetoChecked))
	}
}

// SemanticEvalMetrics is the structured metrics payload emitted as
// `SEMANTIC_DEDUP_EVAL_METRICS <json>` by TestNearDupSemanticReplayEval.
type SemanticEvalMetrics struct {
	Schema                  string              `json:"schema"`
	CorpusVersion           string              `json:"corpus_version"`
	Overall                 SemanticModeMetrics `json:"overall"`
	OpenSimilarity          SemanticModeMetrics `json:"open_similarity"`
	OpenTitledSimilarity    SemanticModeMetrics `json:"open_titled_similarity"`
	DigestedCachedLookup    SemanticModeMetrics `json:"digested_cached_lookup"`
	TitleIndexDisambiguated bool                `json:"title_index_disambiguated"`
	TitleIndexAmbiguitySafe bool                `json:"title_index_ambiguity_safe"`
	CircuitBreakerTripped   bool                `json:"circuit_breaker_tripped"`
	CircuitBreakerErrors    int                 `json:"circuit_breaker_errors"`
	CircuitBreakerSkipped   int                 `json:"circuit_breaker_skipped"`
	Rule7Violations         int                 `json:"rule7_violations"`
}

// SemanticEvalTolerances bounds allowed semantic metric regressions against baseline.
type SemanticEvalTolerances struct {
	CandidatePrecisionDrop float64 `json:"candidate_precision_drop"`
	CandidateRecallDrop    float64 `json:"candidate_recall_drop"`
	VetoAccuracyDrop       float64 `json:"veto_accuracy_drop"`
}

// SemanticEvalBaseline is the committed versioned semantic baseline JSON file.
type SemanticEvalBaseline struct {
	Schema     string                 `json:"schema"`
	Tolerances SemanticEvalTolerances `json:"tolerances"`
	Metrics    SemanticEvalMetrics    `json:"metrics"`
}

// SemanticCaseMismatch records a candidate, veto, or Rule 7 mismatch for diagnostics.
type SemanticCaseMismatch struct {
	Mode     string      `json:"mode"`
	CaseName string      `json:"case_name"`
	Key      posting.Key `json:"key"`
	Detail   string      `json:"detail"`
}

// SemanticReplayResult holds full metrics and any mismatches from ReplaySemanticCorpus.
type SemanticReplayResult struct {
	Metrics    SemanticEvalMetrics    `json:"metrics"`
	Mismatches []SemanticCaseMismatch `json:"mismatches,omitempty"`
}

// SemanticBaselineDiff summarizes deltas and regressions against SemanticEvalBaseline.
type SemanticBaselineDiff struct {
	Passed      bool                `json:"passed"`
	Regressions []string            `json:"regressions,omitempty"`
	Current     SemanticEvalMetrics `json:"current"`
	Baseline    SemanticEvalMetrics `json:"baseline"`
}

type failingSemanticEmbedder struct {
	model string
	err   error
}

func (f failingSemanticEmbedder) Model() string { return f.model }

func (f failingSemanticEmbedder) Embed(context.Context, []string, semantic.Kind) ([][]float32, error) {
	return nil, f.err
}

// ReplaySemanticCorpus executes the offline semantic evaluation suite against
// AnnotateNearDuplicates and the semantic.NewSimilarity, semantic.NewTitledSimilarity,
// semantic.TitleIndex, and semantic.NewCachedDupVectorLookup adapters.
func ReplaySemanticCorpus(ctx context.Context, corpus *SemanticReplayCorpus) (*SemanticReplayResult, error) {
	if err := corpus.Validate(); err != nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	embedder := semantic.NewFakeEmbedder(corpus.EmbedderDim, corpus.Synonyms)
	baseTime := time.Date(2026, 3, 1, 9, 0, 0, 0, time.UTC)

	var (
		openSimMetrics    SemanticModeMetrics
		openTitledMetrics SemanticModeMetrics
		digestedMetrics   SemanticModeMetrics
		overallMetrics    SemanticModeMetrics
		mismatches        []SemanticCaseMismatch
		rule7Violations   int
	)

	recordPair := func(mode, name string, key posting.Key, wantCand, gotCand bool, wantVeto, gotVeto string, checkVeto bool, m *SemanticModeMetrics) {
		m.Cases++
		overallMetrics.Cases++
		switch {
		case wantCand && gotCand:
			m.TP++
			overallMetrics.TP++
		case !wantCand && gotCand:
			m.FP++
			overallMetrics.FP++
			mismatches = append(mismatches, SemanticCaseMismatch{
				Mode: mode, CaseName: name, Key: key, Detail: "unexpected candidate annotation (FP)",
			})
		case wantCand && !gotCand:
			m.FN++
			overallMetrics.FN++
			mismatches = append(mismatches, SemanticCaseMismatch{
				Mode: mode, CaseName: name, Key: key, Detail: "missed expected candidate annotation (FN)",
			})
		default:
			m.TN++
			overallMetrics.TN++
		}
		if checkVeto {
			m.VetoChecked++
			overallMetrics.VetoChecked++
			if gotVeto == wantVeto {
				m.VetoCorrect++
				overallMetrics.VetoCorrect++
			} else {
				mismatches = append(mismatches, SemanticCaseMismatch{
					Mode: mode, CaseName: name, Key: key,
					Detail: fmt.Sprintf("veto mismatch: got %q, want %q", gotVeto, wantVeto),
				})
			}
		}
	}

	appendPosting := func(led *ledger.File, at time.Time, spec SemanticPostingSpec, st posting.Status) error {
		p := posting.Posting{
			Key:         spec.Key,
			ATS:         spec.ATS,
			Company:     spec.Company,
			Title:       spec.Title,
			Location:    spec.Location,
			Remote:      spec.Remote,
			Description: spec.Description,
			SeenAt:      at,
		}
		return led.Append(ctx, ledger.Event{
			V:       ledger.SchemaVersion,
			At:      at,
			SeenAt:  at,
			Key:     spec.Key,
			Status:  st,
			Posting: &p,
		})
	}

	// 1. Open lexical candidate pairs under BOTH NewSimilarity and NewTitledSimilarity.
	for _, mode := range []string{"open_similarity", "open_titled_similarity"} {
		for _, tc := range corpus.OpenPairs {
			tmpDir, err := os.MkdirTemp("", "vani-sem-open-*")
			if err != nil {
				return nil, err
			}
			led, err := ledger.Open(tmpDir)
			if err != nil {
				os.RemoveAll(tmpDir)
				return nil, err
			}
			if err := appendPosting(led, baseTime, tc.Employer, posting.Live); err != nil {
				led.Close()
				os.RemoveAll(tmpDir)
				return nil, err
			}
			if err := appendPosting(led, baseTime.Add(time.Hour), tc.Candidate, posting.Live); err != nil {
				led.Close()
				os.RemoveAll(tmpDir)
				return nil, err
			}
			var simFn func(context.Context, string, string) (float64, bool, error)
			if mode == "open_similarity" {
				simFn = semantic.NewSimilarity(embedder, nil)
			} else {
				titleIdx := semantic.NewTitleIndex()
				titleIdx.Add(tc.Employer.Title, tc.Employer.Description)
				titleIdx.Add(tc.Candidate.Title, tc.Candidate.Description)
				simFn = semantic.NewTitledSimilarity(embedder, nil, titleIdx)
			}
			rep, err := AnnotateNearDuplicates(ctx, led, baseTime.Add(2*time.Hour), NearDupOptions{
				Similarity: simFn,
				Deadline:   10 * time.Second,
			})
			if err != nil {
				led.Close()
				os.RemoveAll(tmpDir)
				return nil, fmt.Errorf("semantic replay (%s/%s): %w", mode, tc.Name, err)
			}
			if rep.Partial {
				led.Close()
				os.RemoveAll(tmpDir)
				return nil, fmt.Errorf("semantic replay (%s/%s): stage cut (Partial)", mode, tc.Name)
			}
			recByKey := map[posting.Key]ledger.Record{}
			for _, r := range led.All() {
				recByKey[r.Key] = r
				if r.Status == posting.Duplicate {
					rule7Violations++
					mismatches = append(mismatches, SemanticCaseMismatch{
						Mode: mode, CaseName: tc.Name, Key: r.Key,
						Detail: "Rule 7 violation: semantic-only open pair demoted to Duplicate",
					})
				}
			}
			candRec := recByKey[tc.Candidate.Key]
			gotCand := candRec.Annotations[AnnDupCandidateOf] == string(tc.Employer.Key) && (!tc.ExpectCosine || candRec.Annotations[AnnDupCosine] != "")
			targetMetrics := &openSimMetrics
			if mode == "open_titled_similarity" {
				targetMetrics = &openTitledMetrics
			}
			recordPair(mode, tc.Name, tc.Candidate.Key, tc.ExpectCandidate, gotCand, tc.ExpectVeto, candRec.Annotations[AnnDupVeto], tc.ExpectCandidate && gotCand, targetMetrics)

			led.Close()
			os.RemoveAll(tmpDir)
		}
	}

	// 2. TitleIndex disambiguation (>1 KiB shared intro) and ambiguity handling.
	tic := corpus.TitleIndexCases
	sharedIntro := strings.Repeat(tic.SharedIntroPrefix, tic.SharedIntroRepeats)
	descA := sharedIntro + tic.DistinctTailA
	descB := sharedIntro + tic.DistinctTailB
	titleIdx := semantic.NewTitleIndex()
	titleIdx.Add(tic.DistinctTitleA, descA)
	titleIdx.Add(tic.DistinctTitleB, descB)
	titleIdx.Add(tic.AmbiguousTitleA, tic.AmbiguousDescription)
	titleIdx.Add(tic.AmbiguousTitleB, tic.AmbiguousDescription)

	_, untitledOK, untitledErr := semantic.NewSimilarity(embedder, nil)(ctx, descA, descB)
	if untitledErr != nil {
		return nil, fmt.Errorf("semantic replay (title_index untitled): %w", untitledErr)
	}
	titledCos, titledOK, titledErr := semantic.NewTitledSimilarity(embedder, nil, titleIdx)(ctx, descA, descB)
	if titledErr != nil {
		return nil, fmt.Errorf("semantic replay (title_index titled): %w", titledErr)
	}
	titleIndexDisambiguated := !untitledOK && titledOK && titledCos < 1.0
	if !titleIndexDisambiguated {
		mismatches = append(mismatches, SemanticCaseMismatch{
			Mode: "title_index", CaseName: "shared_intro_disambiguation",
			Detail: fmt.Sprintf("untitledOK=%v titledOK=%v titledCos=%.3f (want untitledOK=false, titledOK=true, titledCos<1)", untitledOK, titledOK, titledCos),
		})
	}
	titleIndexAmbiguitySafe := titleIdx.Title(tic.AmbiguousDescription) == "" &&
		titleIdx.Title(descA) == tic.DistinctTitleA &&
		titleIdx.Title(descB) == tic.DistinctTitleB
	if !titleIndexAmbiguitySafe {
		mismatches = append(mismatches, SemanticCaseMismatch{
			Mode: "title_index", CaseName: "ambiguous_description_handling",
			Detail: fmt.Sprintf("Title(ambiguous)=%q (want empty)", titleIdx.Title(tic.AmbiguousDescription)),
		})
	}

	// 3. Digested job-board semantic candidate search via WarmDupVectors + NewCachedDupVectorLookup.
	for _, tc := range corpus.DigestedPairs {
		tmpDir, err := os.MkdirTemp("", "vani-sem-dig-*")
		if err != nil {
			return nil, err
		}
		led, err := ledger.Open(tmpDir)
		if err != nil {
			os.RemoveAll(tmpDir)
			return nil, err
		}
		cache, err := semantic.OpenVectorCache(tmpDir, 0)
		if err != nil {
			led.Close()
			os.RemoveAll(tmpDir)
			return nil, err
		}
		if err := appendPosting(led, baseTime, tc.Employer, posting.Digested); err != nil {
			led.Close()
			os.RemoveAll(tmpDir)
			return nil, err
		}
		if err := appendPosting(led, baseTime.Add(time.Hour), tc.Board, posting.Digested); err != nil {
			led.Close()
			os.RemoveAll(tmpDir)
			return nil, err
		}
		docs := []semantic.Doc{
			{Key: string(tc.Employer.Key), Title: tc.Employer.Title, Description: tc.Employer.Description},
			{Key: string(tc.Board.Key), Title: tc.Board.Title, Description: tc.Board.Description},
		}
		if _, err := semantic.WarmDupVectors(ctx, embedder, cache, docs, len(docs)); err != nil {
			led.Close()
			os.RemoveAll(tmpDir)
			return nil, fmt.Errorf("semantic replay (warm %s): %w", tc.Name, err)
		}
		lookup := semantic.NewCachedDupVectorLookup(embedder, cache)
		if lookup == nil {
			led.Close()
			os.RemoveAll(tmpDir)
			return nil, fmt.Errorf("semantic replay (%s): NewCachedDupVectorLookup returned nil", tc.Name)
		}
		rep, err := AnnotateNearDuplicates(ctx, led, baseTime.Add(2*time.Hour), NearDupOptions{
			CachedVector: lookup,
			Deadline:     10 * time.Second,
		})
		if err != nil {
			led.Close()
			os.RemoveAll(tmpDir)
			return nil, fmt.Errorf("semantic replay (digested/%s): %w", tc.Name, err)
		}
		if rep.Partial {
			led.Close()
			os.RemoveAll(tmpDir)
			return nil, fmt.Errorf("semantic replay (digested/%s): stage cut (Partial)", tc.Name)
		}
		recByKey := map[posting.Key]ledger.Record{}
		for _, r := range led.All() {
			recByKey[r.Key] = r
			if r.Status == posting.Duplicate {
				rule7Violations++
				mismatches = append(mismatches, SemanticCaseMismatch{
					Mode: "digested_cached_lookup", CaseName: tc.Name, Key: r.Key,
					Detail: "Rule 7 violation: digested semantic-only pair demoted to Duplicate",
				})
			}
		}
		boardRec := recByKey[tc.Board.Key]
		gotCand := boardRec.Annotations[AnnDupCandidateOf] == string(tc.Employer.Key) && boardRec.Annotations[AnnDupCosine] != ""
		recordPair("digested_cached_lookup", tc.Name, tc.Board.Key, tc.ExpectCandidate, gotCand, tc.ExpectVeto, boardRec.Annotations[AnnDupVeto], tc.ExpectCandidate, &digestedMetrics)

		led.Close()
		os.RemoveAll(tmpDir)
	}

	// 4. Circuit-breaker evaluation with deterministic failing embedder.
	cbDir, err := os.MkdirTemp("", "vani-sem-cb-*")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(cbDir)
	cbLed, err := ledger.Open(cbDir)
	if err != nil {
		return nil, err
	}
	defer cbLed.Close()

	baseDesc := words("circuitbreaker", 100)
	candDesc := shares(80, 100)
	// shares(80, 100) uses words("duty", ...), so match baseDesc to words("duty", 100)
	baseDesc = words("duty", 100)
	for i := range corpus.CircuitBreakerPairs {
		co := fmt.Sprintf("BreakerCo%02d", i)
		empSpec := SemanticPostingSpec{
			Key: posting.Key(fmt.Sprintf("gh:cb%02d:emp", i)), ATS: posting.Greenhouse,
			Company: co, Title: "Systems Engineer", Location: "Remote", Remote: true,
			Description: baseDesc,
		}
		candSpec := SemanticPostingSpec{
			Key: posting.Key(fmt.Sprintf("dc:dice:cb%02d", i)), ATS: posting.Dice,
			Company: co, Title: "Systems Engineer", Location: "Remote", Remote: true,
			Description: candDesc,
		}
		if err := appendPosting(cbLed, baseTime.Add(time.Duration(i)*time.Minute), empSpec, posting.Live); err != nil {
			return nil, err
		}
		if err := appendPosting(cbLed, baseTime.Add(time.Hour+time.Duration(i)*time.Minute), candSpec, posting.Live); err != nil {
			return nil, err
		}
	}
	failSim := semantic.NewSimilarity(failingSemanticEmbedder{
		model: "failing-test-embedder",
		err:   errors.New("synthetic embedder outage"),
	}, nil)
	cbRep, err := AnnotateNearDuplicates(ctx, cbLed, baseTime.Add(2*time.Hour), NearDupOptions{
		Similarity: failSim,
		Deadline:   10 * time.Second,
	})
	if err != nil {
		return nil, fmt.Errorf("semantic replay (circuit_breaker): %w", err)
	}
	if cbRep.Partial {
		return nil, errors.New("semantic replay (circuit_breaker): stage cut (Partial)")
	}
	for _, r := range cbLed.All() {
		if r.Status == posting.Duplicate {
			rule7Violations++
			mismatches = append(mismatches, SemanticCaseMismatch{
				Mode: "circuit_breaker", CaseName: "breaker_pass", Key: r.Key,
				Detail: "Rule 7 violation: circuit-breaker candidate demoted to Duplicate",
			})
		}
	}

	openSimMetrics.finalize()
	openTitledMetrics.finalize()
	digestedMetrics.finalize()
	overallMetrics.finalize()

	metrics := SemanticEvalMetrics{
		Schema:                  SemanticEvalMetricsSchema,
		CorpusVersion:           corpus.Version,
		Overall:                 overallMetrics,
		OpenSimilarity:          openSimMetrics,
		OpenTitledSimilarity:    openTitledMetrics,
		DigestedCachedLookup:    digestedMetrics,
		TitleIndexDisambiguated: titleIndexDisambiguated,
		TitleIndexAmbiguitySafe: titleIndexAmbiguitySafe,
		CircuitBreakerTripped:   cbRep.SimilarityBreakerOpen,
		CircuitBreakerErrors:    cbRep.SimilarityErrors,
		CircuitBreakerSkipped:   cbRep.SimilaritySkipped,
		Rule7Violations:         rule7Violations,
	}
	return &SemanticReplayResult{
		Metrics:    metrics,
		Mismatches: mismatches,
	}, nil
}

// LoadSemanticEvalBaseline reads and validates a committed semantic baseline JSON file.
func LoadSemanticEvalBaseline(path string) (SemanticEvalBaseline, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return SemanticEvalBaseline{}, fmt.Errorf("semantic baseline: read %s: %w", path, err)
	}
	var b SemanticEvalBaseline
	if err := json.Unmarshal(raw, &b); err != nil {
		return SemanticEvalBaseline{}, fmt.Errorf("semantic baseline: decode %s: %w", path, err)
	}
	if b.Schema != SemanticEvalBaselineSchema {
		return SemanticEvalBaseline{}, fmt.Errorf("semantic baseline: unsupported schema %q (want %q)", b.Schema, SemanticEvalBaselineSchema)
	}
	return b, nil
}

// CompareSemanticBaseline compares current semantic replay metrics against
// baseline and enforces candidate precision/recall, contrast veto accuracy,
// TitleIndex / circuit-breaker invariants, and strict Rule 7 non-demotion.
func CompareSemanticBaseline(baseline SemanticEvalBaseline, current SemanticEvalMetrics) SemanticBaselineDiff {
	const eps = 1e-9
	tol := baseline.Tolerances
	diff := SemanticBaselineDiff{
		Passed:   true,
		Current:  current,
		Baseline: baseline.Metrics,
	}

	fail := func(msg string) {
		diff.Passed = false
		diff.Regressions = append(diff.Regressions, msg)
	}

	if current.Rule7Violations > 0 {
		fail(fmt.Sprintf("Rule 7 violation: %d semantic-only posting(s) demoted to Duplicate", current.Rule7Violations))
	}

	checkMode := func(scope string, base, curr SemanticModeMetrics) {
		if base.Precision-curr.Precision > tol.CandidatePrecisionDrop+eps {
			fail(fmt.Sprintf("%s candidate precision dropped %.4f (%.4f -> %.4f, tol %.4f)", scope, base.Precision-curr.Precision, base.Precision, curr.Precision, tol.CandidatePrecisionDrop))
		}
		if base.Recall-curr.Recall > tol.CandidateRecallDrop+eps {
			fail(fmt.Sprintf("%s candidate recall dropped %.4f (%.4f -> %.4f, tol %.4f)", scope, base.Recall-curr.Recall, base.Recall, curr.Recall, tol.CandidateRecallDrop))
		}
		if base.VetoAccuracy-curr.VetoAccuracy > tol.VetoAccuracyDrop+eps {
			fail(fmt.Sprintf("%s veto_accuracy dropped %.4f (%.4f -> %.4f, tol %.4f)", scope, base.VetoAccuracy-curr.VetoAccuracy, base.VetoAccuracy, curr.VetoAccuracy, tol.VetoAccuracyDrop))
		}
	}

	checkMode("overall", baseline.Metrics.Overall, current.Overall)
	checkMode("open_similarity", baseline.Metrics.OpenSimilarity, current.OpenSimilarity)
	checkMode("open_titled_similarity", baseline.Metrics.OpenTitledSimilarity, current.OpenTitledSimilarity)
	checkMode("digested_cached_lookup", baseline.Metrics.DigestedCachedLookup, current.DigestedCachedLookup)

	if baseline.Metrics.TitleIndexDisambiguated && !current.TitleIndexDisambiguated {
		fail("TitleIndex failed to disambiguate shared >1 KiB company intro")
	}
	if baseline.Metrics.TitleIndexAmbiguitySafe && !current.TitleIndexAmbiguitySafe {
		fail("TitleIndex ambiguity handling regressed")
	}
	if baseline.Metrics.CircuitBreakerTripped && !current.CircuitBreakerTripped {
		fail("similarity circuit breaker did not trip on consecutive embedder errors")
	}
	if current.CircuitBreakerErrors != NearDupSimilarityBreaker {
		fail(fmt.Sprintf("circuit_breaker_errors = %d, want %d", current.CircuitBreakerErrors, NearDupSimilarityBreaker))
	}
	if baseline.Metrics.CircuitBreakerSkipped > 0 && current.CircuitBreakerSkipped < baseline.Metrics.CircuitBreakerSkipped {
		fail(fmt.Sprintf("circuit_breaker_skipped dropped (%d -> %d)", baseline.Metrics.CircuitBreakerSkipped, current.CircuitBreakerSkipped))
	}

	return diff
}

// FormatSemanticDiffMarkdown renders a Markdown summary of semantic replay
// metrics and baseline deltas.
func FormatSemanticDiffMarkdown(diff SemanticBaselineDiff) string {
	var b strings.Builder
	status := "PASS"
	if !diff.Passed {
		status = "FAIL (regression detected)"
	}
	fmt.Fprintf(&b, "## Deduplication Semantic Replay Evaluation — %s\n\n", status)
	fmt.Fprintf(&b, "- **Corpus**: `%s` (Rule 7 violations: `%d`)\n", diff.Current.CorpusVersion, diff.Current.Rule7Violations)
	fmt.Fprintf(&b, "- **Overall**: Precision `%.4f` (%s), Recall `%.4f` (%s), F1 `%.4f` (%s), Veto Accuracy `%.4f` (%s)\n",
		diff.Current.Overall.Precision, fmtDelta(diff.Current.Overall.Precision-diff.Baseline.Overall.Precision),
		diff.Current.Overall.Recall, fmtDelta(diff.Current.Overall.Recall-diff.Baseline.Overall.Recall),
		diff.Current.Overall.F1, fmtDelta(diff.Current.Overall.F1-diff.Baseline.Overall.F1),
		diff.Current.Overall.VetoAccuracy, fmtDelta(diff.Current.Overall.VetoAccuracy-diff.Baseline.Overall.VetoAccuracy),
	)
	fmt.Fprintf(&b, "- **Invariants**: title_index_disambiguated=%v, title_index_ambiguity_safe=%v, circuit_breaker_tripped=%v (errors=%d, skipped=%d)\n\n",
		diff.Current.TitleIndexDisambiguated, diff.Current.TitleIndexAmbiguitySafe,
		diff.Current.CircuitBreakerTripped, diff.Current.CircuitBreakerErrors, diff.Current.CircuitBreakerSkipped,
	)

	b.WriteString("| Slice | Precision (Δ) | Recall (Δ) | F1 (Δ) | Veto Acc (Δ) |\n")
	b.WriteString("|---|---:|---:|---:|---:|\n")
	rows := []struct {
		name string
		base SemanticModeMetrics
		curr SemanticModeMetrics
	}{
		{"overall", diff.Baseline.Overall, diff.Current.Overall},
		{"open_similarity", diff.Baseline.OpenSimilarity, diff.Current.OpenSimilarity},
		{"open_titled_similarity", diff.Baseline.OpenTitledSimilarity, diff.Current.OpenTitledSimilarity},
		{"digested_cached_lookup", diff.Baseline.DigestedCachedLookup, diff.Current.DigestedCachedLookup},
	}
	for _, r := range rows {
		fmt.Fprintf(&b, "| `%s` | %.4f (%s) | %.4f (%s) | %.4f (%s) | %.4f (%s) |\n",
			r.name,
			r.curr.Precision, fmtDelta(r.curr.Precision-r.base.Precision),
			r.curr.Recall, fmtDelta(r.curr.Recall-r.base.Recall),
			r.curr.F1, fmtDelta(r.curr.F1-r.base.F1),
			r.curr.VetoAccuracy, fmtDelta(r.curr.VetoAccuracy-r.base.VetoAccuracy),
		)
	}

	if len(diff.Regressions) > 0 {
		b.WriteString("\n### Regressions\n\n")
		for _, msg := range diff.Regressions {
			fmt.Fprintf(&b, "- %s\n", msg)
		}
	}
	return b.String()
}
