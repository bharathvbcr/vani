// Package harness implements the offline evaluation harness with a loopback
// mock HTTP transport. It orchestrates four deterministic stages from one
// declarative suite definition with zero external network calls:
//
//  1. Triage replay through egress.Doer, decide.Router, jev.Backend,
//     llmbackend.Backend, jdtriage.Triager (including domain_fit), and
//     pipeline.Runner.
//  2. Calibration and digest relevance evaluation across role_fit and
//     domain_fit, asserting explicit BackendRow.Brier() ceilings alongside
//     P@k and NDCG@k floors.
//  3. Platt calibration (FitPlattWithOptions, FitPlattFallback) and pairwise
//     weight fitting (rankfit.Fit, rankfit.File.Apply) on >= 150 judged
//     postings, asserting held-out Brier improvement and fitted digest
//     relevance floors.
//  4. Full daily digest assembly via digest.RenderShown with production-parity
//     options, asserting SectionTopOpen relevance and fit-only/max-age rules,
//     canonical cross-board company diversity capping, SectionExplore stratum
//     validity, stale-board suppression, and RankContext parity.
package harness

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/url"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/bharathvbcr/Vani/internal/config"
	"github.com/bharathvbcr/Vani/internal/decide/jdtriage"
	"github.com/bharathvbcr/Vani/internal/eval"
	"github.com/bharathvbcr/Vani/internal/jobinsight"
	"github.com/bharathvbcr/Vani/internal/marks"
	"github.com/bharathvbcr/Vani/internal/posting"
	"github.com/bharathvbcr/Vani/internal/rankfit"
	"github.com/bharathvbcr/Vani/internal/sources"
)

// SuiteSchemaVersion is the current declarative suite schema version.
const SuiteSchemaVersion = 1

// Suite is the declarative offline evaluation suite loaded from JSON.
type Suite struct {
	SchemaVersion       int                    `json:"schema_version"`
	Name                string                 `json:"name"`
	Description         string                 `json:"description"`
	PrimaryBackend      string                 `json:"primary_backend"`
	LLMBackendName      string                 `json:"llm_backend_name"`
	LLMModel            string                 `json:"llm_model"`
	TargetSummary       string                 `json:"target_summary"`
	Exclude             config.Exclude         `json:"exclude"`
	TitleSignals        config.TitleSignals    `json:"title_signals"`
	DropRules           []DropRuleSpec         `json:"drop_rules"`
	Watchlist           []sources.Board        `json:"watchlist,omitempty"`
	StaleBoards         []string               `json:"stale_boards,omitempty"`
	AgeNeutralCompanies []string               `json:"age_neutral_companies,omitempty"`
	EscalateBelowP      float64                `json:"escalate_below_p,omitempty"`
	DigestAssembly      DigestAssemblyConfig   `json:"digest_assembly,omitempty"`
	Thresholds          Thresholds             `json:"thresholds"`
	PrefilterListings   []PrefilterListingSpec `json:"prefilter_listings,omitempty"`
	TriagePostings      []TriagePostingSpec    `json:"triage_postings"`
	WireLLMCases        []WireLLMCase          `json:"wire_llm_cases"`
	AuxiliaryMarked     []AuxiliaryMarkedSpec  `json:"auxiliary_marked"`
	GoldenPostings      []GoldenPostingSpec    `json:"golden_postings"`
}

// DigestAssemblyConfig configures production-parity digest assembly options
// used across Stages 2, 3, and 4.
type DigestAssemblyConfig struct {
	TopOpen                 int     `json:"top_open,omitempty"`
	ExploreBelowFold        int     `json:"explore_below_fold,omitempty"`
	ExploreDropped          int     `json:"explore_dropped,omitempty"`
	TopOpenMaxAgeDays       int     `json:"top_open_max_age_days,omitempty"`
	PartialFreshnessTTLDays int     `json:"partial_freshness_ttl_days,omitempty"`
	HalfLifeDays            float64 `json:"half_life_days,omitempty"`
}

// EscalateSlotSpec records an escalation-tier shadow reading for one triage slot.
type EscalateSlotSpec struct {
	Reading string `json:"reading"`         // "answered" or "abstained"
	Value   string `json:"value,omitempty"` // required when Reading == "answered"
}

// DropRuleSpec declares one triage drop rule for Stage 1 and Stage 2/3.
type DropRuleSpec struct {
	Slot              string   `json:"slot"`
	Values            []string `json:"values"`
	MinOpenRouterProb float64  `json:"min_openrouter_prob,omitempty"`
	MinLappiScore     float64  `json:"min_lappi_score,omitempty"`
}

// Thresholds defines the pass/fail floors and ceilings for all four stages.
type Thresholds struct {
	// Stage 1: Triage replay.
	MinDropRecall            float64            `json:"min_drop_recall"`
	MinPrefilterWantedRecall float64            `json:"min_prefilter_wanted_recall,omitempty"`
	MinPrefilterExpectedDrop float64            `json:"min_prefilter_expected_drop,omitempty"`
	MinSlotAccuracy          map[string]float64 `json:"min_slot_accuracy"`
	MinWireLLMCasePassRate   float64            `json:"min_wire_llm_case_pass_rate"`

	// Stage 2: Calibration and relevance under DefaultWeights().
	MaxRoleFitBrier   float64        `json:"max_role_fit_brier"`
	MaxDomainFitBrier float64        `json:"max_domain_fit_brier"`
	BaseRelevance     RelevanceFloor `json:"base_relevance"`

	// Stage 3: Platt calibration and fitted-weight relevance.
	MinPlattBrierImprovement float64        `json:"min_platt_brier_improvement"`
	MinRankFitHeldOutAcc     float64        `json:"min_rankfit_heldout_accuracy"`
	FittedRelevance          RelevanceFloor `json:"fitted_relevance"`

	// Stage 4: Full digest assembly (Top open, Explore, canonical diversity, stale boards).
	TopOpenRelevance            TopOpenRelevanceFloor `json:"top_open_relevance,omitempty"`
	MaxCanonicalCompanyInWindow int                   `json:"max_canonical_company_in_window,omitempty"`
	MinExploreBelowFold         int                   `json:"min_explore_below_fold,omitempty"`
	MinExploreDropped           int                   `json:"min_explore_dropped,omitempty"`
}

// TopOpenRelevanceFloor defines P@5, P@10, NDCG@10, and NDCG@20 floors for SectionTopOpen.
type TopOpenRelevanceFloor struct {
	P5     float64 `json:"p5"`
	P10    float64 `json:"p10"`
	NDCG10 float64 `json:"ndcg10"`
	NDCG20 float64 `json:"ndcg20"`
}

// RelevanceFloor defines P@k and NDCG@k minimum floors.
type RelevanceFloor struct {
	P5     float64 `json:"p5"`
	P10    float64 `json:"p10"`
	P20    float64 `json:"p20"`
	NDCG10 float64 `json:"ndcg10"`
	NDCG20 float64 `json:"ndcg20"`
}

// ListedLocationCapsSpec mirrors pipeline.ListedLocationCaps for declarative
// listing-only prefilter test cases.
type ListedLocationCapsSpec struct {
	MissingCountry        bool `json:"missing_country,omitempty"`
	MayHaveExtraLocations bool `json:"may_have_extra_locations,omitempty"`
	MayBeRemote           bool `json:"may_be_remote,omitempty"`
}

// PrefilterListingSpec is one synthetic listing-only row (empty Description)
// evaluated through DropPolicy.ListedDropsFor before detail fetch in Stage 1.
type PrefilterListingSpec struct {
	Key          posting.Key             `json:"key"`
	ATS          posting.ATS             `json:"ats,omitempty"`
	Company      string                  `json:"company"`
	Title        string                  `json:"title"`
	Location     string                  `json:"location"`
	Remote       bool                    `json:"remote,omitempty"`
	LocationCaps *ListedLocationCapsSpec `json:"location_caps,omitempty"`
	WouldApply   string                  `json:"would_apply"`
	ExpectedDrop bool                    `json:"expected_drop,omitempty"`
	ExpectedRule string                  `json:"expected_rule,omitempty"`
}

// TriagePostingSpec is one synthetic labeled posting replayed through the
// mock HTTP transport, jdtriage.Triager, decide.Router, and pipeline.Runner.
type TriagePostingSpec struct {
	Key            posting.Key          `json:"key"`
	Company        string               `json:"company"`
	Title          string               `json:"title"`
	Location       string               `json:"location"`
	Remote         bool                 `json:"remote,omitempty"`
	Description    string               `json:"description"`
	WouldApply     string               `json:"would_apply"`
	ExpectedStatus posting.Status       `json:"expected_status,omitempty"`
	ExpectedDrop   bool                 `json:"expected_drop,omitempty"`
	TriageLabels   map[string]string    `json:"triage_labels,omitempty"`
	OpenRouterWire *OpenRouterWireReply `json:"openrouter_wire,omitempty"`
	LLMWire        *LLMWireReply        `json:"llm_wire,omitempty"`
}

// OpenRouterWireReply is the recorded OpenRouter Decisions wire payload served
// by MockTransport for a posting.
type OpenRouterWireReply struct {
	HTTPStatus int                           `json:"http_status,omitempty"` // default 200
	RawBody    string                        `json:"raw_body,omitempty"`    // overrides structured answers
	Answers    map[string]OpenRouterSlotWire `json:"answers,omitempty"`
	InputToks  int                           `json:"input_tokens,omitempty"`
	CostUSD    float64                       `json:"cost_usd,omitempty"`
}

// OpenRouterSlotWire is one slot in an OpenRouter Decisions JSON reply.
type OpenRouterSlotWire struct {
	Choice        string             `json:"choice"`
	Probabilities map[string]float64 `json:"probabilities,omitempty"`
	Confidence    *float64           `json:"confidence,omitempty"`
}

// LLMWireReply is the recorded Manvi OpenAI-compatible SSE streaming payload
// served by MockTransport for llmbackend.Backend.
type LLMWireReply struct {
	HTTPStatus   int      `json:"http_status,omitempty"`   // default 200
	Chunks       []string `json:"chunks,omitempty"`        // streamed as delta.content chunks
	FinishReason string   `json:"finish_reason,omitempty"` // default "stop"; "length" exercises truncation
	ErrorBody    string   `json:"error_body,omitempty"`
}

// WireLLMCase tests a specific llmbackend.parse / streaming wire scenario
// end-to-end through MockTransport and egress.Doer.
type WireLLMCase struct {
	Name            string            `json:"name"`
	Key             posting.Key       `json:"key"`
	Title           string            `json:"title"`
	Location        string            `json:"location"`
	Description     string            `json:"description"`
	LLMWire         LLMWireReply      `json:"llm_wire"`
	ExpectedReading map[string]string `json:"expected_reading"` // slot -> "answered"|"abstained"|"failed"
	ExpectedValue   map[string]string `json:"expected_value,omitempty"`
	ExpectedDetail  map[string]string `json:"expected_detail,omitempty"`
	ExpectUnsure    bool              `json:"expect_unsure,omitempty"`
}

// AuxiliaryMarkedSpec is a previously digested posting used to populate
// company mark history for digest ranking.
type AuxiliaryMarkedSpec struct {
	Key     posting.Key    `json:"key"`
	Company string         `json:"company"`
	Title   string         `json:"title"`
	Status  posting.Status `json:"status"`
	Mark    marks.Mark     `json:"mark"`
	AgeDays int            `json:"age_days"`
}

// GoldenPostingSpec is one judged posting in the >=150-posting golden corpus
// used by Stage 2 (Brier + relevance) and Stage 3 (Platt + rankfit.Fit).
type GoldenPostingSpec struct {
	Key               posting.Key                 `json:"key"`
	Company           string                      `json:"company"`
	Title             string                      `json:"title"`
	Location          string                      `json:"location"`
	Remote            bool                        `json:"remote,omitempty"`
	Description       string                      `json:"description"`
	Status            posting.Status              `json:"status"`
	Unsure            bool                        `json:"unsure,omitempty"`
	WouldApply        string                      `json:"would_apply"`
	Grade             int                         `json:"grade"`
	Source            string                      `json:"source"`
	AgeDays           int                         `json:"age_days"`
	Undated           bool                        `json:"undated,omitempty"`
	SeenDays          int                         `json:"seen_days,omitempty"`
	RoleFit           string                      `json:"role_fit"`
	RoleFitP          *float64                    `json:"role_fit_p,omitempty"`
	DomainFit         string                      `json:"domain_fit"`
	DomainFitP        *float64                    `json:"domain_fit_p,omitempty"`
	Seniority         string                      `json:"seniority"`
	SeniorityP        *float64                    `json:"seniority_p,omitempty"`
	WorkMode          string                      `json:"work_mode"`
	WorkModeP         *float64                    `json:"work_mode_p,omitempty"`
	Sponsorship       string                      `json:"sponsorship"`
	SponsorshipP      *float64                    `json:"sponsorship_p,omitempty"`
	TriageLabels      map[string]string           `json:"triage_labels"`
	Coverage          float64                     `json:"coverage,omitempty"`
	CoverageUnknown   bool                        `json:"coverage_unknown,omitempty"`
	PreferredEmployer bool                        `json:"preferred_employer,omitempty"`
	HasSemantic       bool                        `json:"has_semantic,omitempty"`
	Semantic          float64                     `json:"semantic,omitempty"`
	KBMatch           string                      `json:"kb_match,omitempty"`
	KBMatchP          *float64                    `json:"kb_match_p,omitempty"`
	Manual            map[string]string           `json:"manual,omitempty"`
	Escalate          map[string]EscalateSlotSpec `json:"escalate,omitempty"`
}

// LoadSuite reads, validates PII hygiene, and decodes a declarative Suite file.
func LoadSuite(path string) (Suite, []byte, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return Suite{}, nil, fmt.Errorf("harness: read suite %s: %w", path, err)
	}
	if err := CheckPersonalDataHygiene(raw); err != nil {
		return Suite{}, nil, fmt.Errorf("harness: pii hygiene %s: %w", path, err)
	}
	var s Suite
	if err := json.Unmarshal(raw, &s); err != nil {
		return Suite{}, nil, fmt.Errorf("harness: decode suite %s: %w", path, err)
	}
	if err := s.Validate(); err != nil {
		return Suite{}, nil, fmt.Errorf("harness: validate suite %s: %w", path, err)
	}
	return s, raw, nil
}

// Validate checks structural invariants of the declarative suite.
func (s Suite) Validate() error {
	if s.SchemaVersion != SuiteSchemaVersion {
		return fmt.Errorf("schema_version = %d, want %d", s.SchemaVersion, SuiteSchemaVersion)
	}
	if strings.TrimSpace(s.PrimaryBackend) == "" {
		return errors.New("primary_backend is required")
	}
	if strings.TrimSpace(s.LLMBackendName) == "" {
		return errors.New("llm_backend_name is required")
	}
	if strings.TrimSpace(s.LLMModel) == "" {
		return errors.New("llm_model is required")
	}
	if strings.TrimSpace(s.TargetSummary) == "" {
		return errors.New("target_summary is required")
	}
	if _, err := jdtriage.NormalizeSummary(s.TargetSummary); err != nil {
		return err
	}
	if s.EscalateBelowP < 0 || s.EscalateBelowP > 1 {
		return fmt.Errorf("escalate_below_p = %g, want in [0, 1]", s.EscalateBelowP)
	}
	// Day counts become durations (buildProductionDigestOptions): bound them by
	// the production config's maxima so a large count cannot overflow into a
	// negative duration, which reads as "disabled". Zero (default) and a
	// negative (disable) stay allowed.
	if n := s.DigestAssembly.TopOpenMaxAgeDays; n > config.MaxDigestTopOpenMaxAgeDays {
		return fmt.Errorf("digest_assembly.top_open_max_age_days = %d, want at most %d (0 default, negative disables)", n, config.MaxDigestTopOpenMaxAgeDays)
	}
	if n := s.DigestAssembly.PartialFreshnessTTLDays; n > config.MaxPartialFreshnessDays {
		return fmt.Errorf("digest_assembly.partial_freshness_ttl_days = %d, want at most %d (0 default, negative disables)", n, config.MaxPartialFreshnessDays)
	}
	for i, b := range s.Watchlist {
		if b.ATS == "" || strings.TrimSpace(b.Token) == "" {
			return fmt.Errorf("watchlist[%d] missing valid ats/token", i)
		}
	}
	for i, p := range s.StaleBoards {
		if strings.TrimSpace(p) == "" || !strings.HasSuffix(p, ":") {
			return fmt.Errorf("stale_boards[%d] %q must be a non-empty board prefix ending in ':'", i, p)
		}
	}
	if len(s.TriagePostings) == 0 {
		return errors.New("triage_postings must not be empty")
	}
	if len(s.GoldenPostings) < rankfit.MinJudged {
		return fmt.Errorf("golden_postings has %d items, need at least %d (rankfit.MinJudged)", len(s.GoldenPostings), rankfit.MinJudged)
	}
	if len(s.GoldenPostings) < rankfit.MinPlattPostings {
		return fmt.Errorf("golden_postings has %d items, need at least %d (rankfit.MinPlattPostings)", len(s.GoldenPostings), rankfit.MinPlattPostings)
	}
	seenPrefilter := make(map[posting.Key]bool, len(s.PrefilterListings))
	wantedListings := 0
	expectedPrefilterDrops := 0
	for i, pl := range s.PrefilterListings {
		if pl.Key == "" || strings.TrimSpace(pl.Title) == "" {
			return fmt.Errorf("prefilter_listings[%d] missing key or title", i)
		}
		if seenPrefilter[pl.Key] {
			return fmt.Errorf("duplicate prefilter_listings key %q", pl.Key)
		}
		seenPrefilter[pl.Key] = true
		if !slices.Contains([]string{"yes", "maybe", "no"}, pl.WouldApply) {
			return fmt.Errorf("prefilter_listings[%d] (%s) invalid would_apply %q", i, pl.Key, pl.WouldApply)
		}
		if pl.ExpectedRule != "" && !pl.ExpectedDrop {
			return fmt.Errorf("prefilter_listings[%d] (%s) sets expected_rule %q without expected_drop", i, pl.Key, pl.ExpectedRule)
		}
		if pl.WouldApply == "yes" || pl.WouldApply == "maybe" {
			wantedListings++
		}
		if pl.ExpectedDrop {
			expectedPrefilterDrops++
		}
	}
	seenTriage := make(map[posting.Key]bool, len(s.TriagePostings))
	seenTitle := make(map[string]bool, len(s.TriagePostings)+len(s.WireLLMCases))
	for i, p := range s.TriagePostings {
		if p.Key == "" || strings.TrimSpace(p.Title) == "" {
			return fmt.Errorf("triage_postings[%d] missing key or title", i)
		}
		if seenTriage[p.Key] {
			return fmt.Errorf("duplicate triage_postings key %q", p.Key)
		}
		seenTriage[p.Key] = true
		if !canonicalTitle(p.Title) {
			return fmt.Errorf("triage_postings[%d] (%s) title must be one trimmed line (the mock keys replies by it)", i, p.Key)
		}
		if seenTitle[p.Title] {
			return fmt.Errorf("duplicate triage posting title %q (titles uniquely key wire fixtures)", p.Title)
		}
		seenTitle[p.Title] = true
		if !slices.Contains([]string{"yes", "maybe", "no"}, p.WouldApply) {
			return fmt.Errorf("triage_postings[%d] (%s) invalid would_apply %q", i, p.Key, p.WouldApply)
		}
		if p.WouldApply == "yes" || p.WouldApply == "maybe" {
			wantedListings++
		}
	}
	if s.Thresholds.MinPrefilterWantedRecall > 0 && wantedListings == 0 {
		return errors.New("min_prefilter_wanted_recall is set but no wanted listings exist: the gate would not run")
	}
	if s.Thresholds.MinPrefilterExpectedDrop > 0 && expectedPrefilterDrops == 0 {
		return errors.New("min_prefilter_expected_drop is set but no prefilter_listings have expected_drop: the gate would not run")
	}
	for i, c := range s.WireLLMCases {
		if c.Name == "" || c.Key == "" || strings.TrimSpace(c.Title) == "" {
			return fmt.Errorf("wire_llm_cases[%d] missing name, key, or title", i)
		}
		// runWireLLMCase asserts only expected_reading and expect_unsure: a
		// case with neither passes whatever the reply is.
		if len(c.ExpectedReading) == 0 && !c.ExpectUnsure {
			return fmt.Errorf("wire_llm_cases[%d] (%s) asserts nothing: set expected_reading or expect_unsure", i, c.Name)
		}
		if !canonicalTitle(c.Title) {
			return fmt.Errorf("wire_llm_cases[%d] (%s) title must be one trimmed line (the mock keys replies by it)", i, c.Name)
		}
		if seenTitle[c.Title] {
			return fmt.Errorf("duplicate wire_llm_cases title %q", c.Title)
		}
		seenTitle[c.Title] = true
		// runWireLLMCase checks value and detail only for slots it reads.
		for slot := range c.ExpectedValue {
			if _, ok := c.ExpectedReading[slot]; !ok {
				return fmt.Errorf("wire_llm_cases[%d] (%s) expected_value for %q has no expected_reading", i, c.Name, slot)
			}
		}
		for slot := range c.ExpectedDetail {
			if _, ok := c.ExpectedReading[slot]; !ok {
				return fmt.Errorf("wire_llm_cases[%d] (%s) expected_detail for %q has no expected_reading", i, c.Name, slot)
			}
		}
	}
	if s.Thresholds.MinWireLLMCasePassRate > 0 && len(s.WireLLMCases) == 0 {
		return errors.New("min_wire_llm_case_pass_rate is set but wire_llm_cases is empty: the gate would not run")
	}
	seenGolden := make(map[posting.Key]bool, len(s.GoldenPostings)+len(s.AuxiliaryMarked))
	for i, a := range s.AuxiliaryMarked {
		if a.Key == "" {
			return fmt.Errorf("auxiliary_marked[%d] missing key", i)
		}
		if seenGolden[a.Key] {
			return fmt.Errorf("duplicate auxiliary_marked key %q", a.Key)
		}
		seenGolden[a.Key] = true
	}
	for i, g := range s.GoldenPostings {
		if g.Key == "" {
			return fmt.Errorf("golden_postings[%d] missing key", i)
		}
		if seenGolden[g.Key] {
			return fmt.Errorf("duplicate golden_postings key %q", g.Key)
		}
		seenGolden[g.Key] = true
		if !slices.Contains([]string{"yes", "maybe", "no"}, g.WouldApply) {
			return fmt.Errorf("golden_postings[%d] (%s) invalid would_apply %q", i, g.Key, g.WouldApply)
		}
		if g.Grade < 0 || g.Grade > 3 {
			return fmt.Errorf("golden_postings[%d] (%s) invalid grade %d", i, g.Key, g.Grade)
		}
		if _, ok := g.TriageLabels[eval.WouldApply]; ok {
			return fmt.Errorf("golden_postings[%d] (%s) triage_labels must not set %q (use would_apply)", i, g.Key, eval.WouldApply)
		}
		if g.KBMatch != "" && !slices.Contains(jobinsight.KBMatchOrder[:], g.KBMatch) {
			return fmt.Errorf("golden_postings[%d] (%s) invalid kb_match %q", i, g.Key, g.KBMatch)
		}
		if g.KBMatchP != nil && (*g.KBMatchP < 0 || *g.KBMatchP > 1) {
			return fmt.Errorf("golden_postings[%d] (%s) invalid kb_match_p %g", i, g.Key, *g.KBMatchP)
		}
		for slot, esc := range g.Escalate {
			switch esc.Reading {
			case "answered":
				if strings.TrimSpace(esc.Value) == "" {
					return fmt.Errorf("golden_postings[%d] (%s) escalate[%s] reading=answered requires non-empty value", i, g.Key, slot)
				}
			case "abstained":
			default:
				return fmt.Errorf("golden_postings[%d] (%s) escalate[%s] invalid reading %q", i, g.Key, slot, esc.Reading)
			}
		}
	}
	return nil
}

// canonicalTitle reports whether title is already the key the mock looks a
// reply up by (extractTitle: one line, trimmed), so registration and lookup
// agree and two titles cannot collide after normalization.
func canonicalTitle(title string) bool {
	return title == strings.TrimSpace(title) && !strings.ContainsAny(title, "\r\n")
}

// JobInsightDropRules converts suite DropRules to jobinsight.DropRule slice.
func (s Suite) JobInsightDropRules() []jobinsight.DropRule {
	out := make([]jobinsight.DropRule, len(s.DropRules))
	for i, r := range s.DropRules {
		out[i] = jobinsight.DropRule{
			Slot:   r.Slot,
			Values: slices.Clone(r.Values),
		}
	}
	return out
}

var (
	piiEmailRE = regexp.MustCompile(`[A-Za-z0-9._%+\-]+@[A-Za-z0-9.\-]+\.[A-Za-z]{2,}`)
	piiPhoneRE = regexp.MustCompile(`(?:\+?1[\s.\-]?)?\(?\d{3}\)?[\s.\-]\d{3}[\s.\-]\d{4}`)
	piiSSNRE   = regexp.MustCompile(`\b\d{3}-\d{2}-\d{4}\b`)
	piiURLRE   = regexp.MustCompile(`https?://[^\s"'<>]+`)
)

// CheckPersonalDataHygiene verifies that a fixture contains zero emails,
// phone numbers, SSNs, non-synthetic URLs, real ATS/job-board hosts, or
// personal-data JSON keys. It checks the raw bytes and then every key and
// string json.Unmarshal decodes, so JSON escapes cannot hide a value from it.
// Its errors name the kind of violation and where it is, never the matched
// text: the error reaches test logs.
func CheckPersonalDataHygiene(raw []byte) error {
	if err := hygieneText(string(raw), "raw fixture"); err != nil {
		return err
	}
	var doc any
	if err := json.Unmarshal(raw, &doc); err != nil {
		return errors.New("fixture is not JSON, so its decoded values cannot be checked")
	}
	return hygieneWalk(doc, "$")
}

// hygieneWalk applies hygieneText to every decoded object key and string.
// A key is checked as decoded (a tab or newline a pattern needs is still one)
// and quoted (the forbidden field names are matched with their quotes). The
// reported path names keys by their sorted position, never by their text:
// keys that each pass can still spell a phone number once joined.
func hygieneWalk(v any, path string) error {
	switch t := v.(type) {
	case map[string]any:
		for i, k := range slices.Sorted(maps.Keys(t)) {
			where := fmt.Sprintf("key %d of %s", i, path)
			if err := hygieneText(k, where); err != nil {
				return err
			}
			if err := hygieneText(strconv.Quote(k), where); err != nil {
				return err
			}
			if err := hygieneWalk(t[k], fmt.Sprintf("%s.<key %d>", path, i)); err != nil {
				return err
			}
		}
	case []any:
		for i, child := range t {
			if err := hygieneWalk(child, fmt.Sprintf("%s[%d]", path, i)); err != nil {
				return err
			}
		}
	case string:
		return hygieneText(t, path)
	}
	return nil
}

var (
	forbiddenHosts = []string{
		"greenhouse.io", "lever.co", "ashbyhq.com", "myworkdayjobs.com",
		"linkedin.com", "indeed.com", "glassdoor.com",
	}
	forbiddenFields = []string{
		`"email"`, `"phone"`, `"ssn"`, `"passport"`, `"home_address"`,
		`"street_address"`, `"full_name"`, `"first_name"`, `"last_name"`,
		`"applicant_name"`, `"candidate_name"`, `"date_of_birth"`,
		`"work_authorization_status"`, `"visa_status"`,
	}
)

// hygieneText checks one text; where names it in the error.
func hygieneText(text, where string) error {
	if piiEmailRE.MatchString(text) {
		return fmt.Errorf("contains an email-like string (%s)", where)
	}
	if piiPhoneRE.MatchString(text) {
		return fmt.Errorf("contains a phone-like string (%s)", where)
	}
	if piiSSNRE.MatchString(text) {
		return fmt.Errorf("contains an SSN-like string (%s)", where)
	}
	for _, rawURL := range piiURLRE.FindAllString(text, -1) {
		u, err := url.Parse(rawURL)
		if err != nil || !strings.EqualFold(u.Hostname(), "example.invalid") {
			return fmt.Errorf("contains a non-synthetic URL (%s)", where)
		}
	}
	lower := strings.ToLower(text)
	for _, host := range forbiddenHosts {
		if strings.Contains(lower, host) {
			return fmt.Errorf("contains real employer/ATS host %q (%s)", host, where)
		}
	}
	for _, field := range forbiddenFields {
		if strings.Contains(lower, field) {
			return fmt.Errorf("contains forbidden personal field %s (%s)", field, where)
		}
	}
	return nil
}
