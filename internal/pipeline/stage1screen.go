package pipeline

import (
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"fmt"
	"html"
	"maps"
	"math"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"unicode"

	"github.com/bharathvbcr/Vani/internal/ledger"
	"github.com/bharathvbcr/Vani/internal/posting"
	"github.com/bharathvbcr/Vani/internal/semantic"
)

// Stage 1 hybrid tiered screening gate.
//
// Runs deterministically before paid decision-model triage (r.Triager.Triage)
// with zero LLM inference and zero external network calls:
//   - Tier 1A: pure-Go calibrated Okapi BM25 combined with semantic/jobveto.go
//     track and seniority signals. Runs on all platforms with zero native deps.
//   - Tier 1B: cache-only calibrated semantic.Match from internal/semantic.
//     Runs on Tessl-enabled hosts when a non-thin embedding match is cached.
//
// Union-rescue fusion: when both tiers are available, a posting is screened out
// only when BOTH Tier 1A and Tier 1B fall below their calibrated floors. On
// non-Tessl builds (TesslBuilt == false), Tier 1A enforces a stricter
// conservative ultra-low floor while Tier 1B records FailOpen unavailability.
//
// Personal data never enters lexical indexes, shadow annotations, or reports.

// ScreenMode controls whether Stage 1 screening is off, annotating in shadow
// mode, or actively skipping paid triage in enforce mode.
type ScreenMode string

const (
	ScreenOff     ScreenMode = "off"
	ScreenShadow  ScreenMode = "shadow"
	ScreenEnforce ScreenMode = "enforce"

	// ScreenBackend names the deterministic Stage 1 screening backend on
	// postings dropped by the enforced gate.
	ScreenBackend = "stage1_screen"
	// CauseStage1Screen is AnnTriageSkipped's value when the enforced Stage 1
	// gate skipped paid triage.
	CauseStage1Screen = "stage1_screen"

	// Annotation keys recorded under ledger.AnnTriagePrefix so retriage and
	// reopen automatically forget them. None carry posting text or PII.
	AnnScreenPrefix       = ledger.AnnTriagePrefix + "screen."
	AnnScreenMode         = AnnScreenPrefix + "mode"
	AnnScreenVerdict      = AnnScreenPrefix + "verdict"
	AnnScreenTier1A       = AnnScreenPrefix + "tier1a"
	AnnScreenTier1B       = AnnScreenPrefix + "tier1b"
	AnnScreenTier1BStatus = AnnScreenPrefix + "tier1b_status"
	AnnScreenHoldout      = AnnScreenPrefix + "holdout"
	AnnScreenActual       = AnnScreenPrefix + "actual"
	AnnScreenAgree        = AnnScreenPrefix + "agree"

	// Screen verdicts recorded under AnnScreenVerdict.
	VerdictPass               = "pass"
	VerdictRescue1B           = "rescue_1b"
	VerdictScreenOut          = "screen_out"
	VerdictHoldout            = "holdout"
	VerdictBypassProtected    = "bypass_protected"
	VerdictBypassTitleInclude = "bypass_title_include"
	VerdictFailOpen           = "fail_open"

	// Tier 1B availability statuses recorded under AnnScreenTier1BStatus.
	Tier1BStatusOK               = "ok"
	Tier1BStatusTesslUnavailable = "tessl_unavailable"
	Tier1BStatusCacheMiss        = "cache_miss"
	Tier1BStatusThin             = "thin"
	Tier1BStatusUnconfigured     = "unconfigured"
	Tier1BStatusInvalid          = "invalid"

	// Default calibrated thresholds and holdout rate.
	DefaultTier1AFloor             = 0.15
	DefaultTier1AConservativeFloor = 0.05
	DefaultTier1BFloor             = 0.25
	DefaultHoldoutRate             = 0.05
	DefaultHoldoutSeed             = "stage1-holdout-v1"

	bm25K1          = 1.2
	bm25B           = 0.75
	bm25TitleWeight = 2
	bm25MinSpread   = 1e-6
)

// Tier1AResult is the pure-Go lexical and title-signal score for one posting.
type Tier1AResult struct {
	Score          float64 // calibrated score in [0, 1]
	RawBM25        float64 // raw Okapi BM25 score before calibration
	TrackMatch     int     // +1 aligned, -1 conflicting, 0 neutral
	SeniorityMatch int     // +1 aligned, -1 conflicting, 0 neutral
}

// Tier1AScorer evaluates Tier 1A (pure-Go lexical + jobveto.go signals).
// Returning ok == false signals that the posting could not be evaluated
// (unreadable description, degenerate profile) and must fail open.
type Tier1AScorer interface {
	Score(p posting.Posting) (Tier1AResult, bool)
}

// Tier1BLookup reads a cached calibrated semantic.Match without invoking any
// embedding model or network call. *semantic.Matcher satisfies this interface.
type Tier1BLookup interface {
	Lookup(key string, textHash string) (semantic.Match, bool)
}

// ScreenDecision is the deterministic Stage 1 verdict for one posting before
// any paid triage call.
type ScreenDecision struct {
	Mode           ScreenMode
	Verdict        string
	Reason         string
	Tier1AAvail    bool
	Tier1AScore    float64
	Tier1BAvail    bool
	Tier1BScore    float64
	Tier1BStatus   string
	Holdout        bool
	FailOpenCauses []string
}

// ScreenCalibration tallies Stage 1 shadow and holdout agreement against
// decision-model verdicts (Triaged vs Dropped) plus rescue and fail-open counts.
type ScreenCalibration struct {
	Evaluated        int `json:"evaluated"`
	TruePositives    int `json:"true_positives"`     // predicted screen_out, actual Dropped
	FalsePositives   int `json:"false_positives"`    // predicted screen_out, actual Triaged (recall loss)
	TrueNegatives    int `json:"true_negatives"`     // predicted keep, actual Triaged
	FalseNegatives   int `json:"false_negatives"`    // predicted keep, actual Dropped
	Rescued1B        int `json:"rescued_1b"`         // Tier 1A < floor, Tier 1B >= floor
	Rescued1BTriaged int `json:"rescued_1b_triaged"` // rescued by Tier 1B and actual Triaged
	UnsureActual     int `json:"unsure_actual"`      // actual Unsure (excluded from precision/recall)
	Bypassed         int `json:"bypassed"`           // protected or title-included
	FailOpen         int `json:"fail_open"`          // failed open due to tier unavailability
	Holdouts         int `json:"holdouts"`           // enforce-mode holdouts sent to triage
	ScreenedOut      int `json:"screened_out"`       // enforce-mode postings that skipped triage
}

// Precision is TP / (TP + FP): the fraction of predicted screen-outs that the
// decision model actually dropped. Returns (0, false) when no screen-outs have
// been compared against Triaged/Dropped verdicts yet.
func (c ScreenCalibration) Precision() (float64, bool) {
	denom := c.TruePositives + c.FalsePositives
	if denom == 0 {
		return 0, false
	}
	return float64(c.TruePositives) / float64(denom), true
}

// Recall is TP / (TP + FN): the fraction of decision-model drops caught by the
// Stage 1 gate. Returns (0, false) when no Dropped verdicts have been compared.
func (c ScreenCalibration) Recall() (float64, bool) {
	denom := c.TruePositives + c.FalseNegatives
	if denom == 0 {
		return 0, false
	}
	return float64(c.TruePositives) / float64(denom), true
}

// KeepRecall is TN / (TN + FP): the fraction of decision-model Triaged postings
// that Stage 1 kept (did not falsely screen out). Returns (0, false) when no
// Triaged verdicts have been compared.
func (c ScreenCalibration) KeepRecall() (float64, bool) {
	denom := c.TrueNegatives + c.FalsePositives
	if denom == 0 {
		return 0, false
	}
	return float64(c.TrueNegatives) / float64(denom), true
}

// Stage1Gate evaluates postings deterministically before paid triage, applying
// union-rescue fusion on Tessl builds and a conservative lexical floor on
// non-Tessl builds, with shadow calibration and deterministic holdout sampling.
type Stage1Gate struct {
	Mode                    ScreenMode
	Tier1A                  Tier1AScorer
	Tier1B                  Tier1BLookup
	TesslAvailable          *bool // nil defaults to semantic.TesslBuilt
	Tier1AFloor             float64
	Tier1AConservativeFloor float64
	Tier1BFloor             float64
	HoldoutRate             float64
	HoldoutSeed             string
	// TitleInclude reports whether a posting's title matches an explicit user
	// include filter and must never be screened out.
	TitleInclude func(title string) bool

	mu    sync.Mutex
	stats ScreenCalibration
}

// EffectiveMode returns Mode, defaulting empty to ScreenShadow.
func (g *Stage1Gate) EffectiveMode() ScreenMode {
	if g == nil {
		return ScreenOff
	}
	if g.Mode == "" {
		return ScreenShadow
	}
	return g.Mode
}

// Enforcing reports whether g actively skips paid triage for screened-out
// postings.
func (g *Stage1Gate) Enforcing() bool {
	return g != nil && g.EffectiveMode() == ScreenEnforce
}

func (g *Stage1Gate) tesslAvail() bool {
	if g.TesslAvailable != nil {
		return *g.TesslAvailable
	}
	return semantic.TesslBuilt
}

func (g *Stage1Gate) tier1AFloor() float64 {
	if g.Tier1AFloor <= 0 {
		return DefaultTier1AFloor
	}
	return g.Tier1AFloor
}

func (g *Stage1Gate) tier1AConservativeFloor() float64 {
	if g.Tier1AConservativeFloor <= 0 {
		return DefaultTier1AConservativeFloor
	}
	return g.Tier1AConservativeFloor
}

func (g *Stage1Gate) tier1BFloor() float64 {
	if g.Tier1BFloor <= 0 {
		return DefaultTier1BFloor
	}
	return g.Tier1BFloor
}

func (g *Stage1Gate) holdoutSeed() string {
	if g.HoldoutSeed == "" {
		return DefaultHoldoutSeed
	}
	return g.HoldoutSeed
}

// inHoldout returns a deterministic, order-independent holdout decision for
// key using sha256(seed + "\x00" + key).
func (g *Stage1Gate) inHoldout(key posting.Key) bool {
	rate := g.HoldoutRate
	if rate <= 0 || math.IsNaN(rate) {
		return false
	}
	if rate >= 1 {
		return true
	}
	sum := sha256.Sum256([]byte(g.holdoutSeed() + "\x00" + string(key)))
	// Map the top 53 bits uniformly into [0, 1).
	v := binary.BigEndian.Uint64(sum[:8]) >> 11
	u := float64(v) / float64(uint64(1)<<53)
	return u < rate
}

// Evaluate computes the deterministic Stage 1 screening decision for (key, p)
// without mutating counters or calling any LLM or network service.
func (g *Stage1Gate) Evaluate(key posting.Key, p posting.Posting, protect func(posting.Key) bool) ScreenDecision {
	mode := g.EffectiveMode()
	dec := ScreenDecision{Mode: mode}
	if mode == ScreenOff {
		dec.Verdict = VerdictPass
		return dec
	}

	// Explicit guardrails: protected postings and explicitly included titles
	// are never screened out.
	if protect != nil && protect(key) {
		dec.Verdict = VerdictBypassProtected
		dec.Reason = "stage1 screen bypassed: protected posting"
		return dec
	}
	if g.TitleInclude != nil && g.TitleInclude(p.Title) {
		dec.Verdict = VerdictBypassTitleInclude
		dec.Reason = "stage1 screen bypassed: explicitly included title"
		return dec
	}

	tessl := g.tesslAvail()

	// Tier 1A: pure-Go lexical BM25 + jobveto.go signals.
	if g.Tier1A != nil {
		res, ok := g.Tier1A.Score(p)
		if ok && !math.IsNaN(res.Score) && !math.IsInf(res.Score, 0) {
			dec.Tier1AAvail = true
			dec.Tier1AScore = min(max(res.Score, 0), 1)
		}
	}
	if !dec.Tier1AAvail {
		dec.FailOpenCauses = append(dec.FailOpenCauses, CauseScreenTier1AUnavailable)
		if !tessl {
			dec.Tier1BStatus = Tier1BStatusTesslUnavailable
			dec.FailOpenCauses = append(dec.FailOpenCauses, CauseScreenTier1BUnavailable)
		}
		dec.Verdict = VerdictFailOpen
		dec.Reason = "stage1 screen fail-open: tier1a unavailable"
		return dec
	}

	// Non-Tessl build: record Tier 1B unavailability as FailOpen and enforce
	// the conservative ultra-low Tier 1A floor.
	if !tessl {
		dec.Tier1BStatus = Tier1BStatusTesslUnavailable
		dec.FailOpenCauses = append(dec.FailOpenCauses, CauseScreenTier1BUnavailable)
		floor := g.tier1AConservativeFloor()
		if dec.Tier1AScore < floor {
			if mode == ScreenEnforce && g.inHoldout(key) {
				dec.Verdict = VerdictHoldout
				dec.Holdout = true
				dec.Reason = fmt.Sprintf("stage1 screen holdout (non-tessl): tier1a %.3f < %.3f", dec.Tier1AScore, floor)
				return dec
			}
			dec.Verdict = VerdictScreenOut
			dec.Reason = fmt.Sprintf("stage1 screen (non-tessl): tier1a %.3f < conservative floor %.3f", dec.Tier1AScore, floor)
			return dec
		}
		dec.Verdict = VerdictPass
		dec.Reason = fmt.Sprintf("stage1 screen pass (non-tessl): tier1a %.3f >= %.3f", dec.Tier1AScore, floor)
		return dec
	}

	// Tessl-enabled build: evaluate cached non-thin Tier 1B semantic.Match.
	if g.Tier1B == nil {
		dec.Tier1BStatus = Tier1BStatusUnconfigured
		dec.FailOpenCauses = append(dec.FailOpenCauses, CauseScreenTier1BUnavailable)
		dec.Verdict = VerdictFailOpen
		dec.Reason = "stage1 screen fail-open: tier1b unconfigured"
		return dec
	}
	th := semantic.TextHash(p.Title, p.Description)
	match, found := g.Tier1B.Lookup(string(key), th)
	switch {
	case !found:
		dec.Tier1BStatus = Tier1BStatusCacheMiss
		dec.FailOpenCauses = append(dec.FailOpenCauses, CauseScreenTier1BUnavailable)
		dec.Verdict = VerdictFailOpen
		dec.Reason = "stage1 screen fail-open: tier1b cache miss"
		return dec
	case match.Thin:
		dec.Tier1BStatus = Tier1BStatusThin
		dec.FailOpenCauses = append(dec.FailOpenCauses, CauseScreenTier1BUnavailable)
		dec.Verdict = VerdictFailOpen
		dec.Reason = "stage1 screen fail-open: tier1b thin match"
		return dec
	case math.IsNaN(match.Score) || math.IsInf(match.Score, 0):
		dec.Tier1BStatus = Tier1BStatusInvalid
		dec.FailOpenCauses = append(dec.FailOpenCauses, CauseScreenTier1BUnavailable)
		dec.Verdict = VerdictFailOpen
		dec.Reason = "stage1 screen fail-open: tier1b invalid score"
		return dec
	}
	dec.Tier1BAvail = true
	dec.Tier1BScore = min(max(match.Score, 0), 1)
	dec.Tier1BStatus = Tier1BStatusOK

	// Union-rescue fusion: screen out only when BOTH Tier 1A and Tier 1B fall
	// below their calibrated floors.
	floor1A := g.tier1AFloor()
	floor1B := g.tier1BFloor()
	pass1A := dec.Tier1AScore >= floor1A
	pass1B := dec.Tier1BScore >= floor1B
	switch {
	case pass1A:
		dec.Verdict = VerdictPass
		dec.Reason = fmt.Sprintf("stage1 screen pass: tier1a %.3f >= %.3f", dec.Tier1AScore, floor1A)
	case pass1B:
		dec.Verdict = VerdictRescue1B
		dec.Reason = fmt.Sprintf("stage1 screen rescued by tier1b: tier1a %.3f < %.3f, tier1b %.3f >= %.3f",
			dec.Tier1AScore, floor1A, dec.Tier1BScore, floor1B)
	default:
		if mode == ScreenEnforce && g.inHoldout(key) {
			dec.Verdict = VerdictHoldout
			dec.Holdout = true
			dec.Reason = fmt.Sprintf("stage1 screen holdout: tier1a %.3f < %.3f and tier1b %.3f < %.3f",
				dec.Tier1AScore, floor1A, dec.Tier1BScore, floor1B)
			return dec
		}
		dec.Verdict = VerdictScreenOut
		dec.Reason = fmt.Sprintf("stage1 screen: tier1a %.3f < %.3f and tier1b %.3f < %.3f",
			dec.Tier1AScore, floor1A, dec.Tier1BScore, floor1B)
	}
	return dec
}

// WouldScreenOut reports whether key/p fails the enforced Stage 1 gate and
// would skip paid triage. Returns false when g is nil or not in enforce mode.
// Side-effect-free so ordering passes (e.g. promoteStarved) can call it safely.
func (g *Stage1Gate) WouldScreenOut(key posting.Key, p posting.Posting, protect func(posting.Key) bool) bool {
	if !g.Enforcing() {
		return false
	}
	return g.Evaluate(key, p, protect).Verdict == VerdictScreenOut
}

// baseAnnotations produces the zero-PII screening annotations for dec.
func screenBaseAnnotations(dec ScreenDecision) map[string]string {
	ann := map[string]string{
		AnnScreenMode:    string(dec.Mode),
		AnnScreenVerdict: dec.Verdict,
	}
	if dec.Tier1AAvail {
		ann[AnnScreenTier1A] = strconv.FormatFloat(dec.Tier1AScore, 'f', 4, 64)
	} else {
		ann[AnnScreenTier1A] = "unavailable"
	}
	if dec.Tier1BAvail {
		ann[AnnScreenTier1B] = strconv.FormatFloat(dec.Tier1BScore, 'f', 4, 64)
	} else {
		ann[AnnScreenTier1B] = "unavailable"
	}
	if dec.Tier1BStatus != "" {
		ann[AnnScreenTier1BStatus] = dec.Tier1BStatus
	}
	if dec.Holdout {
		ann[AnnScreenHoldout] = "true"
	}
	return ann
}

// RecordScreenedOut records an enforce-mode triage skip and returns the ledger
// annotations for the dropped event.
func (g *Stage1Gate) RecordScreenedOut(dec ScreenDecision) map[string]string {
	g.mu.Lock()
	g.stats.Evaluated++
	g.stats.ScreenedOut++
	g.mu.Unlock()
	ann := screenBaseAnnotations(dec)
	ann[ledger.AnnTriagePrefix+"backend"] = ScreenBackend
	ann[AnnTriageSkipped] = CauseStage1Screen
	return ann
}

// RecordOutcome records a posting that proceeded to paid triage (shadow mode,
// holdout, pass, rescue, bypass, or fail-open), compares the Stage 1 verdict
// against the decision model's actual status, and returns the annotations to
// attach to the ledger event.
func (g *Stage1Gate) RecordOutcome(dec ScreenDecision, actual posting.Status) map[string]string {
	ann := screenBaseAnnotations(dec)
	ann[AnnScreenActual] = string(actual)

	g.mu.Lock()
	defer g.mu.Unlock()
	g.stats.Evaluated++
	if dec.Holdout {
		g.stats.Holdouts++
	}
	switch dec.Verdict {
	case VerdictBypassProtected, VerdictBypassTitleInclude:
		g.stats.Bypassed++
		return ann
	case VerdictFailOpen:
		g.stats.FailOpen++
		return ann
	}

	if dec.Verdict == VerdictRescue1B {
		g.stats.Rescued1B++
		if actual == posting.Triaged {
			g.stats.Rescued1BTriaged++
		}
	}

	predictedDrop := dec.Verdict == VerdictScreenOut || dec.Verdict == VerdictHoldout
	switch actual {
	case posting.Dropped:
		if predictedDrop {
			g.stats.TruePositives++
			ann[AnnScreenAgree] = "true"
		} else {
			g.stats.FalseNegatives++
			ann[AnnScreenAgree] = "false"
		}
	case posting.Triaged:
		if predictedDrop {
			g.stats.FalsePositives++
			ann[AnnScreenAgree] = "false"
		} else {
			g.stats.TrueNegatives++
			ann[AnnScreenAgree] = "true"
		}
	default:
		g.stats.UnsureActual++
	}
	return ann
}

// Calibration returns a thread-safe snapshot of the gate's shadow/holdout
// calibration counters.
func (g *Stage1Gate) Calibration() ScreenCalibration {
	if g == nil {
		return ScreenCalibration{}
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.stats
}

// SummarizeScreenAnnotations computes ScreenCalibration from persisted ledger
// records carrying triage.screen.* annotations.
func SummarizeScreenAnnotations(recs []ledger.Record) ScreenCalibration {
	var c ScreenCalibration
	for _, r := range recs {
		verdict := r.Annotations[AnnScreenVerdict]
		if verdict == "" {
			continue
		}
		c.Evaluated++
		if r.Annotations[AnnScreenHoldout] == "true" {
			c.Holdouts++
		}
		if r.Annotations[AnnTriageSkipped] == CauseStage1Screen {
			c.ScreenedOut++
			continue
		}
		switch verdict {
		case VerdictBypassProtected, VerdictBypassTitleInclude:
			c.Bypassed++
			continue
		case VerdictFailOpen:
			c.FailOpen++
			continue
		}
		actual := posting.Status(r.Annotations[AnnScreenActual])
		if verdict == VerdictRescue1B {
			c.Rescued1B++
			if actual == posting.Triaged {
				c.Rescued1BTriaged++
			}
		}
		predictedDrop := verdict == VerdictScreenOut || verdict == VerdictHoldout
		switch actual {
		case posting.Dropped:
			if predictedDrop {
				c.TruePositives++
			} else {
				c.FalseNegatives++
			}
		case posting.Triaged:
			if predictedDrop {
				c.FalsePositives++
			} else {
				c.TrueNegatives++
			}
		case posting.Unsure:
			c.UnsureActual++
		}
	}
	return c
}

// --- Tier 1A: Pure-Go calibrated BM25 + jobveto.go signals ---

// BM25Tier1AScorer implements Tier1AScorer using pure-Go Okapi BM25 calibrated
// against semantic.OffDomainAnchorDocs and the profile's own target/chunks,
// combined with semantic.ExtractTitleSignals track and seniority signals.
// It stores only domain vocabulary and IDF weights (zero PII).
type BM25Tier1AScorer struct {
	queryTerms      map[string]float64 // unique profile query term -> IDF weight
	avgDocLen       float64
	floor           float64
	ceil            float64
	profileTracks   map[string]bool
	profileSeniors  map[string]bool
	hasProfileTrack bool
}

var (
	htmlTagRe = regexp.MustCompile(`<[^>]+>`)
	// Common English stopwords excluded from BM25 scoring.
	bm25Stopwords = map[string]bool{
		"a": true, "an": true, "and": true, "are": true, "as": true, "at": true,
		"be": true, "by": true, "for": true, "from": true, "has": true, "have": true,
		"in": true, "is": true, "it": true, "of": true, "on": true, "or": true,
		"that": true, "the": true, "this": true, "to": true, "was": true, "we": true,
		"will": true, "with": true, "you": true, "your": true, "our": true, "their": true,
		"they": true, "who": true, "what": true, "where": true, "when": true, "which": true,
		"not": true, "but": true, "can": true, "all": true, "any": true, "more": true,
		"about": true, "into": true, "over": true, "such": true, "than": true, "then": true,
		"them": true, "these": true, "those": true, "through": true, "under": true,
		"using": true, "work": true, "working": true, "team": true, "role": true,
		"experience": true, "years": true, "strong": true, "ability": true,
	}
	// High-seniority buckets that contrast with early-career profiles.
	executiveSeniority = map[string]bool{
		"director": true, "vp": true, "svp": true, "evp": true,
		"principal": true, "distinguished": true, "fellow": true,
	}
	earlySeniority = map[string]bool{
		"intern": true, "junior": true, "associate": true, "level_1": true, "l3": true,
	}
)

// NewBM25Tier1AScorer builds a calibrated pure-Go Tier 1A scorer from prof.
// Returns an error if prof contains no indexable terms or calibration is
// degenerate.
func NewBM25Tier1AScorer(prof semantic.Profile) (*BM25Tier1AScorer, error) {
	var profDocs [][]string
	profileTracks := map[string]bool{}
	profileSeniors := map[string]bool{}

	if strings.TrimSpace(prof.Target) != "" {
		if toks := bm25Tokenize(prof.Target); len(toks) > 0 {
			profDocs = append(profDocs, toks)
		}
		sig := semantic.ExtractTitleSignals(prof.Target)
		maps.Copy(profileTracks, sig.Track)
		maps.Copy(profileSeniors, sig.Seniority)
	}
	for _, c := range prof.Chunks {
		if toks := bm25Tokenize(c.Text); len(toks) > 0 {
			profDocs = append(profDocs, toks)
		}
		if c.Label != "" && c.Label != "skills" && c.Label != "experience" {
			sig := semantic.ExtractTitleSignals(c.Label)
			maps.Copy(profileTracks, sig.Track)
			maps.Copy(profileSeniors, sig.Seniority)
		}
	}
	if len(profDocs) == 0 {
		return nil, errors.New("pipeline: tier1a profile has no indexable terms")
	}

	anchors := semantic.OffDomainAnchorDocs()
	anchorDocs := make([][]string, 0, len(anchors))
	for _, a := range anchors {
		toks := bm25PostingTokens(a.Title, a.Description)
		if len(toks) > 0 {
			anchorDocs = append(anchorDocs, toks)
		}
	}

	// Build corpus IDF over profile documents + off-domain anchor documents.
	totalDocs := len(profDocs) + len(anchorDocs)
	df := map[string]int{}
	totalLen := 0
	for _, doc := range profDocs {
		totalLen += len(doc)
		seen := map[string]bool{}
		for _, t := range doc {
			if !seen[t] {
				seen[t] = true
				df[t]++
			}
		}
	}
	for _, doc := range anchorDocs {
		totalLen += len(doc)
		seen := map[string]bool{}
		for _, t := range doc {
			if !seen[t] {
				seen[t] = true
				df[t]++
			}
		}
	}
	if totalDocs == 0 || totalLen == 0 {
		return nil, errors.New("pipeline: tier1a empty corpus")
	}
	avgDocLen := float64(totalLen) / float64(totalDocs)

	// Query terms are all unique terms present in the profile.
	queryTerms := map[string]float64{}
	for _, doc := range profDocs {
		for _, t := range doc {
			if _, exists := queryTerms[t]; exists {
				continue
			}
			n := float64(df[t])
			N := float64(totalDocs)
			// Standard Robertson-Sparck Jones BM25 IDF with +1 smoothing so
			// IDF is always strictly positive.
			idf := math.Log(1.0 + (N-n+0.5)/(n+0.5))
			queryTerms[t] = idf
		}
	}
	if len(queryTerms) == 0 {
		return nil, errors.New("pipeline: tier1a profile has no query terms")
	}

	s := &BM25Tier1AScorer{
		queryTerms:      queryTerms,
		avgDocLen:       avgDocLen,
		profileTracks:   profileTracks,
		profileSeniors:  profileSeniors,
		hasProfileTrack: len(profileTracks) > 0,
	}

	// Floor: mean raw BM25 of the off-domain anchors.
	var floorSum float64
	for _, doc := range anchorDocs {
		floorSum += s.rawBM25(doc)
	}
	if len(anchorDocs) > 0 {
		s.floor = floorSum / float64(len(anchorDocs))
	}

	// Ceiling: raw BM25 of a synthetic on-domain posting built from the
	// profile's target and top chunks (capped to typical posting size).
	var onDomain []string
	if strings.TrimSpace(prof.Target) != "" {
		tt := bm25Tokenize(prof.Target)
		for range bm25TitleWeight {
			onDomain = append(onDomain, tt...)
		}
	}
	const maxCeilTokens = 160
	for _, doc := range profDocs {
		for _, t := range doc {
			if len(onDomain) >= maxCeilTokens {
				break
			}
			onDomain = append(onDomain, t)
		}
		if len(onDomain) >= maxCeilTokens {
			break
		}
	}
	s.ceil = s.rawBM25(onDomain)
	if !isFinite(s.floor) || !isFinite(s.ceil) || s.ceil-s.floor < bm25MinSpread {
		return nil, fmt.Errorf("pipeline: tier1a calibration degenerate (floor=%.4f ceil=%.4f)", s.floor, s.ceil)
	}
	return s, nil
}

// Score computes the calibrated [0, 1] Tier 1A score for p using Okapi BM25
// and jobveto.go track/seniority signals. Returns ok == false when p has no
// readable tokens (unreadable or empty description and title).
func (s *BM25Tier1AScorer) Score(p posting.Posting) (Tier1AResult, bool) {
	if s == nil || len(s.queryTerms) == 0 {
		return Tier1AResult{}, false
	}
	descTokens := bm25Tokenize(p.Description)
	if len(descTokens) == 0 {
		// Unreadable description: fail open, never score as 0.
		return Tier1AResult{}, false
	}
	docTokens := make([]string, 0, len(descTokens)+32)
	titleTokens := bm25Tokenize(p.Title)
	for range bm25TitleWeight {
		docTokens = append(docTokens, titleTokens...)
	}
	docTokens = append(docTokens, descTokens...)

	raw := s.rawBM25(docTokens)
	cal := (raw - s.floor) / (s.ceil - s.floor)
	if !isFinite(cal) {
		return Tier1AResult{}, false
	}
	cal = min(max(cal, 0), 1)

	// Integrate jobveto.go track and seniority signals.
	sig := semantic.ExtractTitleSignals(p.Title)
	trackMatch := 0
	if s.hasProfileTrack && len(sig.Track) > 0 {
		overlap := false
		for tr := range sig.Track {
			if s.profileTracks[tr] {
				overlap = true
				break
			}
		}
		if overlap {
			trackMatch = 1
			cal += 0.15
		} else {
			trackMatch = -1
			cal -= 0.05
		}
	}

	seniorityMatch := 0
	if len(s.profileSeniors) > 0 && len(sig.Seniority) > 0 {
		overlap := false
		for sr := range sig.Seniority {
			if s.profileSeniors[sr] {
				overlap = true
				break
			}
		}
		if overlap {
			seniorityMatch = 1
			cal += 0.05
		} else if hasAny(s.profileSeniors, earlySeniority) && hasAny(sig.Seniority, executiveSeniority) {
			seniorityMatch = -1
			cal -= 0.10
		}
	}

	cal = min(max(cal, 0), 1)
	return Tier1AResult{
		Score:          cal,
		RawBM25:        raw,
		TrackMatch:     trackMatch,
		SeniorityMatch: seniorityMatch,
	}, true
}

func (s *BM25Tier1AScorer) rawBM25(doc []string) float64 {
	if len(doc) == 0 {
		return 0
	}
	tf := make(map[string]int, len(doc))
	for _, t := range doc {
		tf[t]++
	}
	dl := float64(len(doc))
	norm := 1.0 - bm25B + bm25B*(dl/s.avgDocLen)
	var score float64
	for term, freq := range tf {
		idf, ok := s.queryTerms[term]
		if !ok {
			continue
		}
		f := float64(freq)
		score += idf * (f * (bm25K1 + 1.0)) / (f + bm25K1*norm)
	}
	return score
}

func bm25PostingTokens(title, desc string) []string {
	tt := bm25Tokenize(title)
	dt := bm25Tokenize(desc)
	out := make([]string, 0, len(tt)*bm25TitleWeight+len(dt))
	for range bm25TitleWeight {
		out = append(out, tt...)
	}
	out = append(out, dt...)
	return out
}

func bm25Tokenize(s string) []string {
	if len(s) > semantic.MaxDescriptionBytes {
		s = s[:semantic.MaxDescriptionBytes]
	}
	s = strings.ToValidUTF8(s, " ")
	if strings.Contains(s, "<") || strings.Contains(s, "&") {
		s = html.UnescapeString(htmlTagRe.ReplaceAllString(s, " "))
	}
	var out []string
	var cur strings.Builder
	flush := func() {
		if cur.Len() == 0 {
			return
		}
		tok := cur.String()
		cur.Reset()
		if len(tok) < 2 && tok != "c" && tok != "r" {
			return
		}
		if bm25Stopwords[tok] {
			return
		}
		out = append(out, tok)
	}
	for _, r := range s {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			cur.WriteRune(unicode.ToLower(r))
		} else {
			flush()
		}
	}
	flush()
	return out
}

func hasAny(m, set map[string]bool) bool {
	for k := range m {
		if set[k] {
			return true
		}
	}
	return false
}

func isFinite(v float64) bool {
	return !math.IsNaN(v) && !math.IsInf(v, 0)
}
