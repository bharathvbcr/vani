package sources

import (
	"time"

	"github.com/bharathvbcr/Vani/internal/posting"
)

// ReadinessTier is the operational readiness state of a multi-employer job
// board adapter.
type ReadinessTier string

const (
	// ReadinessVerified means the adapter's live payload shape, paging, and
	// link stability have been verified.
	ReadinessVerified ReadinessTier = "verified"
	// ReadinessUnverified means the adapter is built from documentation only
	// and has not yet passed a live verification probe.
	ReadinessUnverified ReadinessTier = "unverified"
	// ReadinessQuarantined means the upstream service currently refuses
	// requests (for example HTTP 403/429 on handshake) and the adapter is held
	// out of scheduled runs until a live verification probe succeeds.
	ReadinessQuarantined ReadinessTier = "quarantined"
)

// Valid reports whether t is one of the documented readiness tiers.
func (t ReadinessTier) Valid() bool {
	switch t {
	case ReadinessVerified, ReadinessUnverified, ReadinessQuarantined:
		return true
	default:
		return false
	}
}

// BoardReadiness describes one multi-employer job board adapter's readiness
// tier, explanation, and actionable next step.
type BoardReadiness struct {
	ATS                 posting.ATS   `json:"ats"`
	Name                string        `json:"name"`
	Tier                ReadinessTier `json:"tier"`
	Reason              string        `json:"reason,omitempty"`
	NextStep            string        `json:"next_step,omitempty"`
	VerifiedAt          time.Time     `json:"verified_at,omitzero"`
	ConsecutiveFailures int           `json:"consecutive_failures,omitempty"`
	LastProbeAt         time.Time     `json:"last_probe_at,omitzero"`
	LastError           string        `json:"last_error,omitempty"`
}

// defaultJobBoardReadiness is the compiled-in baseline readiness table for
// Vani's five multi-employer job board adapters.
var defaultJobBoardReadiness = []BoardReadiness{
	{
		ATS:      posting.Himalayas,
		Name:     "Himalayas",
		Tier:     ReadinessVerified,
		Reason:   "live-verified; free API key recommended to avoid shared keyless 429s",
		NextStep: `set VANI_HIMALAYAS_API_KEY or login Keychain item "himalayas-api-key" if keyless quota returns HTTP 429`,
	},
	{
		ATS:    posting.RemoteOK,
		Name:   "Remote OK",
		Tier:   ReadinessVerified,
		Reason: "live-verified windowed feed",
	},
	{
		ATS:    posting.Dice,
		Name:   "Dice",
		Tier:   ReadinessVerified,
		Reason: "live-verified MCP search board",
	},
	{
		ATS:      posting.Adzuna,
		Name:     "Adzuna",
		Tier:     ReadinessUnverified,
		Reason:   "not yet verified live with an API key (200 shape, paging past last page, count exactness, redirect_url stability)",
		NextStep: `configure VANI_ADZUNA_APP_ID and VANI_ADZUNA_APP_KEY (or Keychain "adzuna-api-key") and run: vani source verify ad`,
	},
	{
		ATS:      posting.ZipRecruiter,
		Name:     "ZipRecruiter",
		Tier:     ReadinessQuarantined,
		Reason:   "api.ziprecruiter.com/mcp refuses initialize with HTTP 403/429",
		NextStep: "run: vani source verify zr to re-check live availability before enabling",
	},
}

// DefaultJobBoardReadiness returns a copy of the baseline readiness table for
// all five multi-employer job boards in deterministic order.
func DefaultJobBoardReadiness() []BoardReadiness {
	out := make([]BoardReadiness, len(defaultJobBoardReadiness))
	copy(out, defaultJobBoardReadiness)
	return out
}

// DefaultReadinessOf returns the baseline readiness record for ats, if ats is a
// multi-employer job board.
func DefaultReadinessOf(ats posting.ATS) (BoardReadiness, bool) {
	for _, r := range defaultJobBoardReadiness {
		if r.ATS == ats {
			return r, true
		}
	}
	return BoardReadiness{}, false
}

// IsMultiEmployerBoard reports whether ats is one of the five multi-employer
// job board adapters (hm, ro, dc, ad, zr).
func IsMultiEmployerBoard(ats posting.ATS) bool {
	_, ok := DefaultReadinessOf(ats)
	return ok
}
