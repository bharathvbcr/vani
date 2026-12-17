package pipeline

import (
	"crypto/sha256"
	"encoding/binary"
	"fmt"
	"math"
	"strconv"

	"github.com/bharathvbcr/Vani/internal/ledger"
	"github.com/bharathvbcr/Vani/internal/posting"
	"github.com/bharathvbcr/Vani/internal/semantic"
)

// Annotations written by Stage 1 semantic screening. All sit under
// ledger.AnnTriagePrefix so a retriage or text change forgets them with the
// reading they describe, and none ever carry personal data.
const (
	// AnnSemanticGate records the Stage 1 semantic gate decision for a posting
	// that scored below the calibrated floor: "screened", "holdout", or
	// "shadow_screen".
	AnnSemanticGate = ledger.AnnTriagePrefix + "semantic_gate"
	// AnnSemanticGateScore records the calibrated [0,1] semantic score used by
	// the gate decision.
	AnnSemanticGateScore = ledger.AnnTriagePrefix + "semantic_gate_score"
	// AnnSemanticGateFloor records the calibrated floor the score was compared
	// against.
	AnnSemanticGateFloor = ledger.AnnTriagePrefix + "semantic_gate_floor"

	// SemanticGateSkipCause is the AnnTriageSkipped value written when
	// enforcement skips paid triage for a below-floor posting.
	SemanticGateSkipCause = "semantic_screened"

	// Values of AnnSemanticGate.
	SemanticGateScreened = "screened"
	SemanticGateHoldout  = "holdout"
	SemanticGateShadow   = "shadow_screen"
)

// SemanticGate screens live postings against cached local semantic.Match
// scores before paid triage. It runs zero LLM inference: only cached local
// embedding scores and deterministic rules. A nil *SemanticGate or Enabled ==
// false disables the gate.
type SemanticGate struct {
	Enabled    bool
	Floor      float64
	HoldoutPct float64
	Shadow     bool

	// Lookup reads the cached semantic.Match for rec. If failOpenCause is
	// non-empty, the gate fails open and records that cause in FailOpen.
	// Otherwise ok == false fails open with CauseSemanticUncached, and
	// match.Thin == true fails open with CauseSemanticThin.
	Lookup func(rec ledger.Record) (match semantic.Match, ok bool, failOpenCause string)

	// BypassTitle reports whether title matches an explicit positive user
	// title signal (e.g. TitleSignals.Rank(title) > 0). Matched postings
	// always bypass the gate.
	BypassTitle func(title string) bool
}

type semanticGateDecision struct {
	skip   bool
	reason string
	ann    map[string]string
}

// InSemanticHoldout deterministically selects pct% (0..100) of posting keys
// for the holdout sample so weekly audits can measure false-negative recall.
func InSemanticHoldout(key posting.Key, pct float64) bool {
	if math.IsNaN(pct) || pct <= 0 {
		return false
	}
	if pct >= 100 {
		return true
	}
	sum := sha256.Sum256([]byte("semantic-gate-holdout\x00" + string(key)))
	// Map the top 53 bits uniformly into [0, 100).
	u := binary.BigEndian.Uint64(sum[:8]) >> 11
	frac := float64(u) / float64(uint64(1)<<53) * 100.0
	return frac < pct
}

// evaluate runs the Stage 1 semantic screening gate for one live posting.
func (g *SemanticGate) evaluate(key posting.Key, rec ledger.Record, protect func(posting.Key) bool, fo *FailOpen) semanticGateDecision {
	if g == nil || !g.Enabled {
		return semanticGateDecision{}
	}
	// Protected postings and explicit positive user title signals always bypass.
	if protect != nil && protect(key) {
		return semanticGateDecision{}
	}
	if g.BypassTitle != nil && g.BypassTitle(rec.Posting.Title) {
		return semanticGateDecision{}
	}
	if g.Lookup == nil {
		fo.Note(CauseSemanticUnavailable)
		return semanticGateDecision{}
	}
	mt, ok, failCause := g.Lookup(rec)
	if failCause != "" {
		fo.Note(failCause)
		return semanticGateDecision{}
	}
	if !ok {
		fo.Note(CauseSemanticUncached)
		return semanticGateDecision{}
	}
	if mt.Thin {
		fo.Note(CauseSemanticThin)
		return semanticGateDecision{}
	}
	if math.IsNaN(mt.Score) || math.IsInf(mt.Score, 0) || math.IsNaN(g.Floor) || math.IsInf(g.Floor, 0) {
		fo.Note(CauseSemanticCacheUnreadable)
		return semanticGateDecision{}
	}
	if mt.Score >= g.Floor {
		return semanticGateDecision{}
	}

	scoreStr := strconv.FormatFloat(mt.Score, 'f', 4, 64)
	floorStr := strconv.FormatFloat(g.Floor, 'f', 4, 64)
	ann := map[string]string{
		AnnSemanticGateScore: scoreStr,
		AnnSemanticGateFloor: floorStr,
	}
	if g.Shadow {
		ann[AnnSemanticGate] = SemanticGateShadow
		return semanticGateDecision{ann: ann}
	}
	if InSemanticHoldout(key, g.HoldoutPct) {
		ann[AnnSemanticGate] = SemanticGateHoldout
		return semanticGateDecision{ann: ann}
	}
	ann[AnnSemanticGate] = SemanticGateScreened
	ann[AnnTriageSkipped] = SemanticGateSkipCause
	reason := fmt.Sprintf("semantic score %s below floor %s; triage skipped, kept unread", scoreStr, floorStr)
	return semanticGateDecision{skip: true, reason: reason, ann: ann}
}
