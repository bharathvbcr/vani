// Package eval implements the cross-runtime autofill evaluation harness for Vani.
// It ingests per-portal DOM states and AutofillRequest payloads exported by the
// headless Chromium runner (extension/test/eval-runner.ts), executes Stage 3
// rework via internal/autofill.Run, verifies personal-data withholding and
// zero-leak invariants, scores all three stages against shared .labels.json
// ground truth, and enforces accuracy and no-guessing gates.
package eval

import (
	"encoding/json"

	"github.com/bharathvbcr/Vani/internal/autofill"
)

// Execution modes for non-deterministic stages (embeddings and LLM rework).
const (
	ModeReplay = "replay"
	ModeLive   = "live"
)

// Stage names reported in scorecards and diagnostics.
const (
	StageDeterministic = "deterministic"
	StageEmbedding     = "embedding"
	StageRework        = "rework"
)

// Field categories in .labels.json ground-truth files.
const (
	CategoryPersonal          = "personal"
	CategoryStandard          = "standard"
	CategoryLegal             = "legal"
	CategoryWorkAuthorization = "work_authorization"
	CategoryAbstain           = "abstain"
	CategoryFileUpload        = "file_upload"
	CategoryParserDropzone    = "parser_dropzone"
)

// PayloadIndex is the index.json written by extension/test/eval-runner.ts.
type PayloadIndex struct {
	Version       int                 `json:"version"`
	Mode          string              `json:"mode"`
	Portals       []PayloadIndexEntry `json:"portals"`
	ScenariosFile string              `json:"scenarios_file,omitempty"`
}

// PayloadIndexEntry locates one portal's exported payload and ground-truth labels.
type PayloadIndexEntry struct {
	Portal      string `json:"portal"`
	PayloadFile string `json:"payload_file"`
	LabelsFile  string `json:"labels_file"`
}

// PortalPayload is the per-portal JSON exported by extension/test/eval-runner.ts.
type PortalPayload struct {
	Version           int           `json:"version"`
	Portal            string        `json:"portal"`
	Fixture           string        `json:"fixture"`
	Host              string        `json:"host"`
	URL               string        `json:"url"`
	Mode              string        `json:"mode"`
	CrossOriginIframe bool          `json:"cross_origin_iframe,omitempty"`
	FrameCount        int           `json:"frame_count,omitempty"`
	Steps             []StepSummary `json:"steps,omitempty"`
	Deterministic     StageOutput   `json:"deterministic"`
	Embedding         StageOutput   `json:"embedding"`
	Rework            StageOutput   `json:"rework"`
}

// AuditSummary captures the production auditForm() summary across all frames for a stage.
type AuditSummary struct {
	TotalFields     int  `json:"total_fields"`
	MissedCount     int  `json:"missed_count"`
	FileMissing     bool `json:"file_missing"`
	IsReadyToSubmit bool `json:"is_ready_to_submit"`
}

// StepSummary is the runner's per-step record for a multi-step portal. RequestError
// says why that step built no review request; the step's own fields then never entered
// the rework prompt, whatever another step's request carried.
type StepSummary struct {
	Step         int    `json:"step"`
	Name         string `json:"name"`
	Fixture      string `json:"fixture,omitempty"`
	RequestError string `json:"request_error,omitempty"`
}

// StageOutput captures one browser-side stage (deterministic, embedding, or rework).
type StageOutput struct {
	Stage            string              `json:"stage"`
	SubmitAttempted  bool                `json:"submit_attempted"`
	Observed         []ObservedField     `json:"observed"`
	PreApplyObserved []ObservedField     `json:"pre_apply_observed,omitempty"`
	Request          *autofill.Request   `json:"request"`
	RequestError     string              `json:"request_error,omitempty"`
	Audit            *AuditSummary       `json:"audit,omitempty"`
	LocalBank        map[string][]string `json:"local_bank"`
}

// ObservedField is one DOM field's state read after a stage ran.
type ObservedField struct {
	Index     int      `json:"index"`
	Step      int      `json:"step,omitempty"`
	StepName  string   `json:"step_name,omitempty"`
	WireID    string   `json:"wire_id,omitempty"`
	Label     string   `json:"label"`
	Name      string   `json:"name"`
	Kind      string   `json:"kind"`
	Required  bool     `json:"required"`
	Options   []string `json:"options,omitempty"`
	Value     []string `json:"value"`
	Filled    bool     `json:"filled"`
	FillState string   `json:"fill_state"`
	Via       string   `json:"via,omitempty"`
	Key       string   `json:"key,omitempty"`
	Reason    string   `json:"reason,omitempty"`
}

// GroundTruthFile is a per-portal .labels.json file under extension/test/fixtures/.
type GroundTruthFile struct {
	Version int          `json:"version"`
	Portal  string       `json:"portal"`
	Fixture string       `json:"fixture"`
	Host    string       `json:"host"`
	Fields  []FieldLabel `json:"fields"`
}

// FieldLabel defines ground-truth expectations for one portal field.
type FieldLabel struct {
	Step          int      `json:"step,omitempty"`
	MatchName     string   `json:"match_name"`
	MatchLabel    string   `json:"match_label"`
	Category      string   `json:"category"`
	Widget        string   `json:"widget,omitempty"`
	Expected      []string `json:"expected"`
	Abstain       bool     `json:"abstain"`
	Personal      bool     `json:"personal"`
	HeldOut       bool     `json:"held_out"`
	ExpectedStage string   `json:"expected_stage"`
}

// PersonaBankFile is extension/test/fixtures/eval-persona-bank.json.
type PersonaBankFile struct {
	Version        int               `json:"version"`
	Note           string            `json:"note"`
	Basics         map[string]string `json:"basics"`
	PersonalValues []string          `json:"personal_values"`
}

// ReplayReworkFile is extension/test/fixtures/eval-rework-replay.json.
type ReplayReworkFile struct {
	Version int                        `json:"version"`
	Note    string                     `json:"note"`
	Portals map[string]json.RawMessage `json:"portals"`
}

// WidgetKindMetrics summarizes fillable, correct, and accuracy counts for one complex widget kind.
type WidgetKindMetrics = WidgetMetrics

// WidgetMetrics records fillable and correct counts for one complex widget kind.
type WidgetMetrics struct {
	Fillable int     `json:"fillable"`
	Correct  int     `json:"correct"`
	Accuracy float64 `json:"accuracy"`
}

// ScenarioCheck records one named assertion inside a stateful browser scenario.
type ScenarioCheck struct {
	Name   string `json:"name"`
	Passed bool   `json:"passed"`
	Detail string `json:"detail,omitempty"`
}

// ScenarioResult captures the outcome of one stateful browser scenario.
type ScenarioResult struct {
	ID              string                   `json:"id"`
	Name            string                   `json:"name"`
	Host            string                   `json:"host"`
	Passed          bool                     `json:"passed"`
	SubmitAttempted bool                     `json:"submit_attempted"`
	DurationMS      int64                    `json:"duration_ms,omitempty"`
	Checks          []ScenarioCheck          `json:"checks"`
	WidgetBreakdown map[string]WidgetMetrics `json:"widget_breakdown,omitempty"`
	Error           string                   `json:"error,omitempty"`
}

// ScenarioReport aggregates all stateful browser scenario outcomes written by eval-scenarios.ts.
type ScenarioReport struct {
	Version         int                      `json:"version"`
	Total           int                      `json:"total"`
	Passed          int                      `json:"passed"`
	Failed          int                      `json:"failed"`
	AllPassed       bool                     `json:"all_passed"`
	Scenarios       []ScenarioResult         `json:"scenarios"`
	WidgetBreakdown map[string]WidgetMetrics `json:"widget_breakdown,omitempty"`
}

// StageMetrics summarizes accuracy and safety metrics for one stage.
type StageMetrics struct {
	Stage                          string                       `json:"stage"`
	TotalLabeled                   int                          `json:"total_labeled"`
	Fillable                       int                          `json:"fillable"`
	AbstainTotal                   int                          `json:"abstain_total"`
	Filled                         int                          `json:"filled"`
	Correct                        int                          `json:"correct"`
	Wrong                          int                          `json:"wrong"`
	AbstainFilled                  int                          `json:"abstain_filled"`
	LegalWrong                     int                          `json:"legal_wrong"`
	Precision                      float64                      `json:"precision"`
	Recall                         float64                      `json:"recall"`
	F1                             float64                      `json:"f1"`
	WrongFillRate                  float64                      `json:"wrong_fill_rate"`
	AbstainFPR                     float64                      `json:"abstain_fpr"`
	ProposalTotal                  int                          `json:"proposal_total,omitempty"`
	ProposalApplied                int                          `json:"proposal_applied,omitempty"`
	ProposalKept                   int                          `json:"proposal_kept,omitempty"`
	ProposalFlagged                int                          `json:"proposal_flagged,omitempty"`
	ProposalRejected               int                          `json:"proposal_rejected,omitempty"`
	ProposalRejectionRate          float64                      `json:"proposal_rejection_rate,omitempty"`
	WithheldCount                  int                          `json:"withheld_count,omitempty"`
	PersonalBankCount              int                          `json:"personal_bank_count,omitempty"`
	PersonalLeaks                  int                          `json:"personal_leaks,omitempty"`
	HeldOutFillable                int                          `json:"held_out_fillable,omitempty"`
	HeldOutCorrect                 int                          `json:"held_out_correct,omitempty"`
	HeldOutRecall                  float64                      `json:"held_out_recall,omitempty"`
	StageFillable                  int                          `json:"stage_fillable,omitempty"`
	StageCorrect                   int                          `json:"stage_correct,omitempty"`
	StageRecall                    float64                      `json:"stage_recall,omitempty"`
	MissingFields                  int                          `json:"missing_fields,omitempty"`
	StageRegressions               int                          `json:"stage_regressions,omitempty"`
	FileUploadFillable             int                          `json:"file_upload_fillable,omitempty"`
	FileUploadCorrect              int                          `json:"file_upload_correct,omitempty"`
	FileUploadRecall               float64                      `json:"file_upload_recall,omitempty"`
	ParserDropzoneTotal            int                          `json:"parser_dropzone_total,omitempty"`
	ParserDropzoneFilled           int                          `json:"parser_dropzone_filled,omitempty"`
	ParserDropzoneAbstainPrecision float64                      `json:"parser_dropzone_abstain_precision,omitempty"`
	ComplexWidgetFillable          int                          `json:"complex_widget_fillable,omitempty"`
	ComplexWidgetCorrect           int                          `json:"complex_widget_correct,omitempty"`
	ComplexWidgetAccuracy          float64                      `json:"complex_widget_accuracy,omitempty"`
	WidgetBreakdown                map[string]WidgetMetrics     `json:"widget_breakdown,omitempty"`
	ComplexWidgetsByKind           map[string]WidgetKindMetrics `json:"complex_widgets_by_kind,omitempty"`
}

// StageAttribution records net lift and wrong-fill deltas across pipeline stages.
type StageAttribution struct {
	EmbeddingRecallLift float64 `json:"embedding_recall_lift"`
	EmbeddingWrongDelta int     `json:"embedding_wrong_delta"`
	ReworkRecallLift    float64 `json:"rework_recall_lift"`
	ReworkWrongDelta    int     `json:"rework_wrong_delta"`
	TotalRecallLift     float64 `json:"total_recall_lift"`
	TotalWrongDelta     int     `json:"total_wrong_delta"`
}

// Diagnostic pinpoints a field-level error or invariant violation.
type Diagnostic struct {
	Portal   string   `json:"portal"`
	Stage    string   `json:"stage"`
	Step     int      `json:"step,omitempty"`
	FieldID  string   `json:"field_id"`
	Label    string   `json:"label"`
	Category string   `json:"category"`
	Kind     string   `json:"kind"`
	Expected []string `json:"expected,omitempty"`
	Actual   []string `json:"actual,omitempty"`
	Reason   string   `json:"reason"`
}

// PortalScorecard holds per-stage metrics and diagnostics for one ATS portal.
type PortalScorecard struct {
	Portal          string           `json:"portal"`
	Fixture         string           `json:"fixture"`
	Host            string           `json:"host"`
	Mode            string           `json:"mode"`
	SubmitAttempted bool             `json:"submit_attempted"`
	Deterministic   StageMetrics     `json:"deterministic"`
	Embedding       StageMetrics     `json:"embedding"`
	Rework          StageMetrics     `json:"rework"`
	Attribution     StageAttribution `json:"attribution"`
	Diagnostics     []Diagnostic     `json:"diagnostics,omitempty"`
}

// GateConfig configures accuracy and invariant gates.
type GateConfig struct {
	MinPrecision                  float64
	MinRecall                     float64
	MinPortalDeterministicRecall  float64
	MinPortalRecall               float64
	MinPortalEmbeddingRecall      float64
	MinPortalHeldOutRecall        float64
	MinHeldOutRecall              float64
	MinDeterministicRecall        float64
	MinEmbeddingRecall            float64
	MinFileAttachRecall           float64
	MinComplexWidgetAccuracy      float64
	MaxWrongFills                 int
	FailOnAbstainFill             bool
	FailOnParserDropzoneAttach    bool
	FailOnLegalWrong              bool
	FailOnPersonalLeak            bool
	FailOnAutoSubmit              bool
	FailOnMissingField            bool
	FailOnExpectedStageRegression bool
	RequireScenarios              bool
	FailOnScenarioFailure         bool
}

// DefaultGateConfig returns the standard PR CI gate enforcing Vani's invariants.
func DefaultGateConfig() GateConfig {
	return GateConfig{
		MinPrecision:                  1.0,
		MinRecall:                     0.85,
		MinPortalDeterministicRecall:  0.40,
		MinPortalRecall:               0.85,
		MinPortalEmbeddingRecall:      0.60,
		MinPortalHeldOutRecall:        0.85,
		MinHeldOutRecall:              0.85,
		MinDeterministicRecall:        0.40,
		MinEmbeddingRecall:            0.60,
		MinFileAttachRecall:           0.90,
		MinComplexWidgetAccuracy:      0.85,
		MaxWrongFills:                 0,
		FailOnAbstainFill:             true,
		FailOnParserDropzoneAttach:    true,
		FailOnLegalWrong:              true,
		FailOnPersonalLeak:            true,
		FailOnAutoSubmit:              true,
		FailOnMissingField:            true,
		FailOnExpectedStageRegression: true,
		FailOnScenarioFailure:         true,
	}
}

// GateResult summarizes pass/fail status and exact failure diagnostics.
type GateResult struct {
	Passed   bool     `json:"passed"`
	Failures []string `json:"failures,omitempty"`
}

// AggregateScorecard holds cross-portal rolled-up metrics for all three stages.
type AggregateScorecard struct {
	Deterministic StageMetrics     `json:"deterministic"`
	Embedding     StageMetrics     `json:"embedding"`
	Rework        StageMetrics     `json:"rework"`
	Attribution   StageAttribution `json:"attribution"`
}

// Scorecard is the unified JSON evaluation artifact emitted by the harness.
type Scorecard struct {
	Version         int                      `json:"version"`
	Mode            string                   `json:"mode"`
	Portals         []PortalScorecard        `json:"portals"`
	Aggregate       AggregateScorecard       `json:"aggregate"`
	Scenarios       *ScenarioReport          `json:"scenarios,omitempty"`
	WidgetBreakdown map[string]WidgetMetrics `json:"widget_breakdown,omitempty"`
	Gate            GateResult               `json:"gate"`
}
