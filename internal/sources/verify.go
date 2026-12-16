package sources

import (
	"context"
	"time"

	"github.com/bharathvbcr/Vani/internal/egress"
	"github.com/bharathvbcr/Vani/internal/posting"
)

const (
	// DefaultVerifyQuery is the default bounded search term used by live
	// verification probes when VerifyOptions.Query is empty.
	DefaultVerifyQuery = "software engineer"
	// DefaultAdzunaCountry is the default Adzuna country code used by live
	// verification probes when VerifyOptions.Country is empty.
	DefaultAdzunaCountry = "us"
)

// VerifyCheck is the outcome of one live verification check.
type VerifyCheck struct {
	Name   string `json:"name"`
	OK     bool   `json:"ok"`
	Detail string `json:"detail,omitempty"`
}

// VerifyResult is the outcome of running a live verification probe against a
// multi-employer job board adapter.
type VerifyResult struct {
	ATS        posting.ATS   `json:"ats"`
	Name       string        `json:"name"`
	OK         bool          `json:"ok"`
	Tier       ReadinessTier `json:"tier"`
	Checks     []VerifyCheck `json:"checks"`
	Error      string        `json:"error,omitempty"`
	VerifiedAt time.Time     `json:"verified_at,omitzero"`
}

// VerifyOptions configure a bounded, read-only live verification probe.
// Credential lookups, Wait, and Now are injected by the caller so adapter
// packages never read environment variables or Keychain directly and tests run
// without wall-clock sleeps.
type VerifyOptions struct {
	Query       string
	Country     string
	AdzunaCreds func(ctx context.Context) (string, string, error)
	HmlCreds    func(ctx context.Context) (string, error)
	Wait        func(ctx context.Context, d time.Duration) error
	Now         func() time.Time
}

// Verifier runs a bounded, read-only live verification probe for a job board
// adapter through an egress.Doer.
type Verifier interface {
	Verify(ctx context.Context, d egress.Doer, opts VerifyOptions) VerifyResult
}

// FinalizeVerifyResult computes res.OK from res.Checks and res.Error and sets
// res.Tier to ReadinessVerified when all checks passed.
func FinalizeVerifyResult(res *VerifyResult) {
	allOK := len(res.Checks) > 0 && res.Error == ""
	for _, c := range res.Checks {
		if !c.OK {
			allOK = false
			break
		}
	}
	res.OK = allOK
	if res.OK {
		res.Tier = ReadinessVerified
	}
}
