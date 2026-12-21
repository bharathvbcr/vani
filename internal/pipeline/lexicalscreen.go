package pipeline

import (
	"crypto/sha256"
	"encoding/binary"
	"fmt"
	"strconv"

	"github.com/bharathvbcr/Vani/internal/ledger"
	"github.com/bharathvbcr/Vani/internal/posting"
	"github.com/bharathvbcr/Vani/internal/semantic"
)

// Annotations and skip cause for Stage 1 lexical screening. All annotation keys
// sit under ledger.AnnTriagePrefix so a description change or retriage clears
// them cleanly.
const (
	// CauseLexicalScreened is the AnnTriageSkipped value recorded when Stage 1
	// lexical screening skips paid triage for a posting below the lexical floor.
	CauseLexicalScreened = "lexical_screened"
	// AnnLexicalScore records the calibrated [0,1] Stage 1 lexical score.
	AnnLexicalScore = ledger.AnnTriagePrefix + "lexical_score"
	// AnnLexicalScreen records the Stage 1 lexical verdict ("screened" or "holdout").
	AnnLexicalScreen = ledger.AnnTriagePrefix + "lexical_screen"
	// AnnLexicalHoldout is "true" when a below-floor posting was routed to paid
	// triage via deterministic holdout sampling for recall auditing.
	AnnLexicalHoldout = ledger.AnnTriagePrefix + "lexical_holdout"
)

// LexicalOutcome classifies the Stage 1 lexical screening decision for a posting.
type LexicalOutcome int

const (
	// LexicalPass means the gate is off or the posting met/exceeded the floor.
	LexicalPass LexicalOutcome = iota
	// LexicalScreened means the posting fell below the floor and skips paid triage.
	LexicalScreened
	// LexicalHoldout means the posting fell below the floor but was sampled into
	// the deterministic holdout audit and proceeds to paid triage.
	LexicalHoldout
	// LexicalFailOpen means the posting could not be scored (too few tokens,
	// empty profile, or generic target) and proceeds to paid triage with a
	// FailOpen count.
	LexicalFailOpen
	// LexicalBypassProtected means the posting is protected (marked) and always
	// bypasses lexical screening.
	LexicalBypassProtected
	// LexicalBypassIncluded means the posting matched an explicit user filter
	// inclusion rule and always bypasses lexical screening.
	LexicalBypassIncluded
)

// LexicalDecision is the deterministic Stage 1 lexical gate verdict.
type LexicalDecision struct {
	Outcome       LexicalOutcome
	Score         float64
	Reason        string
	FailOpenCause string
}

// LexicalGate evaluates Stage 1 pure-Go BM25/TF-IDF relevance screening before
// paid triage. Safe for concurrent use once constructed.
type LexicalGate struct {
	// Scorer is the calibrated pure-Go BM25/TF-IDF scorer. When nil with
	// ProfileEmpty true (or MinScore > 0), the gate fails open and counts
	// CauseLexicalUnscoreable.
	Scorer *semantic.LexicalScorer
	// MinScore is the calibrated [0,1] floor. Values <= 0 disable the gate.
	MinScore float64
	// HoldoutPct is the deterministic percentage (0-100) of below-floor
	// postings routed to paid triage for recall auditing.
	HoldoutPct float64
	// IncludeMatch reports whether a posting matches an explicit user filter
	// inclusion rule (for example, TitleSignals.Rank(p.Title) > 0). Matching
	// postings are never screened out.
	IncludeMatch func(posting.Posting) bool
	// ProfileEmpty records that the configured knowledge base produced an empty
	// or uncalibratable profile, so the gate fails open and counts
	// CauseLexicalUnscoreable.
	ProfileEmpty bool
}

// Holdout reports whether key is deterministically sampled into the recall
// audit holdout set under g.HoldoutPct.
func (g *LexicalGate) Holdout(key posting.Key) bool {
	if g == nil || g.HoldoutPct <= 0 {
		return false
	}
	if g.HoldoutPct >= 100 {
		return true
	}
	sum := sha256.Sum256([]byte("lexical_holdout\x00" + string(key)))
	bucket := float64(binary.BigEndian.Uint64(sum[:8])%10000) / 100.0
	return bucket < g.HoldoutPct
}

// Evaluate runs the Stage 1 lexical screen on a posting.
func (g *LexicalGate) Evaluate(key posting.Key, p posting.Posting, protect func(posting.Key) bool) LexicalDecision {
	if g == nil || g.MinScore <= 0 {
		return LexicalDecision{Outcome: LexicalPass}
	}
	if protect != nil && protect(key) {
		return LexicalDecision{Outcome: LexicalBypassProtected}
	}
	if g.IncludeMatch != nil && g.IncludeMatch(p) {
		return LexicalDecision{Outcome: LexicalBypassIncluded}
	}
	if g.ProfileEmpty || g.Scorer == nil {
		return LexicalDecision{
			Outcome:       LexicalFailOpen,
			Reason:        "lexical screen failed open: profile empty or unavailable",
			FailOpenCause: CauseLexicalUnscoreable,
		}
	}
	if g.Scorer.GenericTarget() {
		return LexicalDecision{
			Outcome:       LexicalFailOpen,
			Reason:        "lexical screen failed open: generic target",
			FailOpenCause: CauseLexicalUnscoreable,
		}
	}
	m := g.Scorer.Score(p.Title, p.Description)
	if m.Unscoreable {
		return LexicalDecision{
			Outcome:       LexicalFailOpen,
			Reason:        "lexical screen failed open: " + m.Reason,
			FailOpenCause: CauseLexicalUnscoreable,
		}
	}
	if m.Score >= g.MinScore {
		return LexicalDecision{Outcome: LexicalPass, Score: m.Score}
	}
	if g.Holdout(key) {
		return LexicalDecision{
			Outcome: LexicalHoldout,
			Score:   m.Score,
			Reason:  fmt.Sprintf("lexical screen score %.3f below floor %.3f; routed to triage via holdout audit", m.Score, g.MinScore),
		}
	}
	return LexicalDecision{
		Outcome: LexicalScreened,
		Score:   m.Score,
		Reason:  fmt.Sprintf("lexical screen score %.3f below floor %.3f; triage skipped", m.Score, g.MinScore),
	}
}

// ScreenedForStarvation reports whether rec should be excluded from starvation
// promotion because it is lexically screened below the floor (either already
// annotated as CauseLexicalScreened or deterministically screened now).
// Protected, explicitly included, fail-open, passing, and holdout postings
// return false so starvation protection is preserved for them.
func (g *LexicalGate) ScreenedForStarvation(rec ledger.Record, protect func(posting.Key) bool) bool {
	if rec.Annotations[AnnTriageSkipped] == CauseLexicalScreened {
		return true
	}
	if g == nil {
		return false
	}
	return g.Evaluate(rec.Key, rec.Posting, protect).Outcome == LexicalScreened
}

func formatLexicalScore(score float64) string {
	return strconv.FormatFloat(score, 'f', 4, 64)
}
