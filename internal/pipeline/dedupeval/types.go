// Package dedupeval evaluates Vani's deduplication stages (exact-identity
// reconciliation, near-duplicate shingling, cross-board widening, digested
// handoffs, candidate-cap contention, and semantic similarity/veto) against a
// versioned, anonymized JSONL pair corpus and enforces per-stratum quality gates.
package dedupeval

import (
	"time"

	"github.com/bharathvbcr/Vani/internal/posting"
)

const (
	// ModeReplay runs semantic evaluations deterministically from checked-in
	// unit vectors with zero network or model calls.
	ModeReplay = "replay"
	// ModeLive runs semantic evaluations against a real local Tessl embedder.
	ModeLive = "live"

	// CorpusSchemaVersion is the current schema version for corpus records.
	CorpusSchemaVersion = "dedup-eval.v1"
	// ScorecardSchemaVersion is the schema version for emitted JSON scorecards.
	ScorecardSchemaVersion = "dedup-eval-scorecard.v1"
	// ReplayVectorsSchemaVersion is the schema version for checked-in replay vectors.
	ReplayVectorsSchemaVersion = "dedup-eval-vectors.v1"

	// StageNearDup evaluates a pair through pipeline.AnnotateNearDuplicates.
	StageNearDup = "neardup"
	// StageReconcile evaluates a pair through pipeline.Reconciler.Reconcile.
	StageReconcile = "reconcile"

	// MaxCorpusBytes bounds the size of pairs.jsonl loaded from disk.
	MaxCorpusBytes = 16 << 20
	// MaxVectorsBytes bounds the size of vectors.json loaded from disk.
	MaxVectorsBytes = 16 << 20
	// MaxBaselineBytes bounds the size of a baseline scorecard JSON file.
	MaxBaselineBytes = 8 << 20
)

// RequiredStrata lists every deduplication stratum that must be present in a
// valid corpus. The gate fails closed if any stratum is missing.
var RequiredStrata = []string{
	StratumExactIdentity,
	StratumStrictShingle,
	StratumCrossBoardWiden,
	StratumDigestedHandoff,
	StratumCandidateCap,
	StratumSemanticVeto,
	StratumHardNegatives,
}

const (
	StratumExactIdentity   = "exact_identity"
	StratumStrictShingle   = "strict_shingle"
	StratumCrossBoardWiden = "cross_board_widen"
	StratumDigestedHandoff = "digested_handoff"
	StratumCandidateCap    = "candidate_cap"
	StratumSemanticVeto    = "semantic_veto"
	StratumHardNegatives   = "hard_negatives"
)

// PairCase is one labeled evaluation pair in pairs.jsonl.
type PairCase struct {
	Version     string          `json:"version"`
	ID          string          `json:"id"`
	Stratum     string          `json:"stratum"`
	Stage       string          `json:"stage,omitempty"` // "neardup" (default) or "reconcile"
	Description string          `json:"description,omitempty"`
	A           PostingSpec     `json:"a"`
	B           PostingSpec     `json:"b"`
	Distractors *DistractorSpec `json:"distractors,omitempty"`
	Expect      Expectation     `json:"expect"`
	Tags        []string        `json:"tags,omitempty"`
}

// PostingSpec defines one synthetic, anonymized posting in a PairCase.
type PostingSpec struct {
	ATS         posting.ATS    `json:"ats"`
	Board       string         `json:"board"`                  // board token, or "tenant/site" for Workday, or "country" for Adzuna
	ID          string         `json:"id"`                     // posting id (or job slug for Himalayas; base64url key for ZipRecruiter)
	CompanySlug string         `json:"company_slug,omitempty"` // Himalayas company slug (defaults to Board if empty)
	Company     string         `json:"company"`
	Title       string         `json:"title"`
	Location    string         `json:"location,omitempty"`
	Remote      bool           `json:"remote,omitempty"`
	URL         string         `json:"url,omitempty"`
	ApplyURL    string         `json:"apply_url,omitempty"`
	Description string         `json:"description"`
	SourceHost  string         `json:"source_host,omitempty"`
	Status      posting.Status `json:"status,omitempty"` // defaults to posting.Live
	OffsetMins  int            `json:"offset_mins,omitempty"`
	Protected   bool           `json:"protected,omitempty"`
	WorkedOn    bool           `json:"worked_on,omitempty"`
	CarryOver   bool           `json:"carry_over,omitempty"`
}

// DistractorSpec generates N same-company open distractor postings to exercise
// NearDupMaxCandidates contention without inflating pairs.jsonl.
type DistractorSpec struct {
	Count       int         `json:"count"`
	ATS         posting.ATS `json:"ats"`
	Board       string      `json:"board"`
	Company     string      `json:"company"`
	TitlePrefix string      `json:"title_prefix"`
	Location    string      `json:"location"`
	Remote      bool        `json:"remote,omitempty"`
	Description string      `json:"description"`
}

// Expectation defines the ground-truth outcome for a PairCase.
type Expectation struct {
	// Duplicate indicates whether one posting must be marked posting.Duplicate
	// pointing to the other via duplicate_of.
	Duplicate bool `json:"duplicate"`
	// Survivor names which side ("A" or "B") must survive when Duplicate is true.
	// Required whenever Duplicate is true.
	Survivor string `json:"survivor,omitempty"`
	// Method checks AnnDupMethod on the duplicate posting (when non-empty).
	Method string `json:"method,omitempty"`
	// Widened checks AnnDupWidened exact value on the duplicate posting (when non-nil).
	Widened *string `json:"widened,omitempty"`
	// CandidateOf checks whether the lower-ranked side ("A" or "B") carries
	// AnnDupCandidateOf pointing to the other side.
	CandidateOf string `json:"candidate_of,omitempty"`
	// NoCandidateOf when true asserts neither side carries AnnDupCandidateOf.
	NoCandidateOf bool `json:"no_candidate_of,omitempty"`
	// SiblingOf checks whether the lower-ranked side ("A" or "B") carries
	// AnnDupSiblingOf pointing to the other side.
	SiblingOf string `json:"sibling_of,omitempty"`
	// CosinePresent when true asserts AnnDupCosine is set on the annotated side.
	CosinePresent bool `json:"cosine_present,omitempty"`
	// CosineMin and CosineMax optionally bound the parsed AnnDupCosine value.
	CosineMin *float64 `json:"cosine_min,omitempty"`
	CosineMax *float64 `json:"cosine_max,omitempty"`
	// Veto checks AnnDupVeto on the annotated side (when non-nil; pointer to ""
	// asserts no veto is set).
	Veto *string `json:"veto,omitempty"`
}

// ReplayVectors stores deterministic unit vectors keyed by sha256 hex of
// semantic.DupText(title, description).
type ReplayVectors struct {
	Version string               `json:"version"`
	Model   string               `json:"model"`
	Dim     int                  `json:"dim"`
	Vectors map[string][]float32 `json:"vectors"`
}

// Options configures Evaluate.
type Options struct {
	CorpusDir    string
	Mode         string // ModeReplay or ModeLive
	VectorsFile  string // optional; defaults to <CorpusDir>/vectors.json in replay mode
	BaselineFile string // optional path to baseline scorecard JSON
	Gate         GateConfig
	Now          time.Time // optional fixed clock for deterministic runs
}

// StratumGate defines threshold bounds for one stratum or overall aggregate.
type StratumGate struct {
	MinPrecision            float64 `json:"min_precision"`
	MinRecall               float64 `json:"min_recall"`
	MaxFalseMergeRate       float64 `json:"max_false_merge_rate"`
	MaxWrongWayFolds        int     `json:"max_wrong_way_folds"`
	MaxAnnotationMismatches int     `json:"max_annotation_mismatches"`
}

// GateConfig defines overall and per-stratum quality thresholds.
type GateConfig struct {
	Overall        StratumGate            `json:"overall"`
	Strata         map[string]StratumGate `json:"strata,omitempty"`
	RequiredStrata []string               `json:"required_strata,omitempty"`
}

// DefaultGateConfig returns strict zero-regression defaults for CI gating.
func DefaultGateConfig() GateConfig {
	strict := StratumGate{
		MinPrecision:            1.0,
		MinRecall:               1.0,
		MaxFalseMergeRate:       0.0,
		MaxWrongWayFolds:        0,
		MaxAnnotationMismatches: 0,
	}
	strata := make(map[string]StratumGate, len(RequiredStrata))
	for _, s := range RequiredStrata {
		strata[s] = strict
	}
	return GateConfig{
		Overall:        strict,
		Strata:         strata,
		RequiredStrata: append([]string(nil), RequiredStrata...),
	}
}

// Metrics summarizes classification and invariant counts for a set of pairs.
type Metrics struct {
	Pairs                int     `json:"pairs"`
	TP                   int     `json:"tp"`
	FP                   int     `json:"fp"`
	TN                   int     `json:"tn"`
	FN                   int     `json:"fn"`
	Precision            float64 `json:"precision"`
	Recall               float64 `json:"recall"`
	F1                   float64 `json:"f1"`
	FalseMergeRate       float64 `json:"false_merge_rate"`
	WrongWayFolds        int     `json:"wrong_way_folds"`
	AnnotationMismatches int     `json:"annotation_mismatches"`
}

// StratumScore holds the metrics and gate result for one stratum.
type StratumScore struct {
	Stratum  string   `json:"stratum"`
	Metrics  Metrics  `json:"metrics"`
	Passed   bool     `json:"passed"`
	Failures []string `json:"failures,omitempty"`
}

// CaseResult records the observed outcome of a single PairCase.
type CaseResult struct {
	ID                   string            `json:"id"`
	Stratum              string            `json:"stratum"`
	Stage                string            `json:"stage"`
	KeyA                 posting.Key       `json:"key_a"`
	KeyB                 posting.Key       `json:"key_b"`
	ExpectedDuplicate    bool              `json:"expected_duplicate"`
	GotDuplicate         bool              `json:"got_duplicate"`
	ExpectedSurvivor     string            `json:"expected_survivor,omitempty"`
	GotSurvivor          string            `json:"got_survivor,omitempty"`
	WrongWayFold         bool              `json:"wrong_way_fold,omitempty"`
	AnnotationMismatches []string          `json:"annotation_mismatches,omitempty"`
	ObservedAnnotations  map[string]string `json:"observed_annotations,omitempty"`
	Passed               bool              `json:"passed"`
	Failures             []string          `json:"failures,omitempty"`
}

// GateResult summarizes pass/fail status and every failing threshold.
type GateResult struct {
	Passed   bool     `json:"passed"`
	Failures []string `json:"failures,omitempty"`
}

// MetricDelta captures current minus baseline metric deltas.
type MetricDelta struct {
	Precision            float64 `json:"precision"`
	Recall               float64 `json:"recall"`
	F1                   float64 `json:"f1"`
	FalseMergeRate       float64 `json:"false_merge_rate"`
	WrongWayFolds        int     `json:"wrong_way_folds"`
	AnnotationMismatches int     `json:"annotation_mismatches"`
}

// BaselineDiff compares a Scorecard against a previous baseline Scorecard.
type BaselineDiff struct {
	BaselinePath string                 `json:"baseline_path"`
	Overall      MetricDelta            `json:"overall"`
	Strata       map[string]MetricDelta `json:"strata,omitempty"`
}

// Scorecard is the complete structured output emitted by dedupeval and cmd/dedup-eval.
type Scorecard struct {
	Schema       string         `json:"schema"`
	Mode         string         `json:"mode"`
	CorpusDir    string         `json:"corpus_dir"`
	DurationMS   int64          `json:"duration_ms"`
	Overall      Metrics        `json:"overall"`
	Strata       []StratumScore `json:"strata"`
	Gate         GateResult     `json:"gate"`
	BaselineDiff *BaselineDiff  `json:"baseline_diff,omitempty"`
	Cases        []CaseResult   `json:"cases"`
}
