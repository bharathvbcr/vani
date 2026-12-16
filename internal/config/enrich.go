package config

import (
	"time"

	"github.com/bharathvbcr/Vani/internal/egress"
	"github.com/bharathvbcr/Vani/internal/sources/adzuna"
)

// Defaults and bounds for Enrich (opt-in aggregator enrichment).
const (
	DefaultEnrichMaxRequests = 50
	MaxEnrichMaxRequests     = adzuna.MaxRequests // respects adzuna.MaxRequests (100)
	DefaultEnrichMaxHops     = 5
	MaxEnrichMaxHops         = 5
	DefaultEnrichTimeoutSec  = 15
	MaxEnrichTimeoutSec      = 60
	DefaultEnrichConcurrency = 2
	MaxEnrichConcurrency     = 4
)

// Enrich configures opt-in post-listing enrichment for aggregator postings
// (internal/enrich). It is disabled by default; every source also requires
// explicit opt-in after verifying compliance with its terms of service.
type Enrich struct {
	// Enabled turns on the post-listing enrichment stage before
	// AnnotateNearDuplicates. Default false.
	Enabled bool `json:"enabled,omitempty"`
	// AdzunaRedirects resolves Adzuna redirect_url chains via bounded HEAD
	// (falling back to GET on 405) requests to recover canonical employer ATS
	// ApplyURLs while preserving Posting.URL for Adzuna attribution. Verify
	// Adzuna terms compliance before enabling (internal/sources/adzuna).
	// Default false.
	AdzunaRedirects bool `json:"adzuna_redirects,omitempty"`
	// ZipRecruiterFullText fetches ZipRecruiter Posting.URL pages to extract
	// plain text under the 64 KiB cap. Do NOT enable without explicit owner
	// review and updated ZipRecruiter terms (internal/sources/ziprecruiter).
	// Default false.
	ZipRecruiterFullText bool `json:"ziprecruiter_full_text,omitempty"`
	// AllowedApplyHosts lists optional additional employer destination hosts
	// (exact hostnames or "*.suffix" wildcards) accepted for ApplyURL beyond
	// recognized employer ATS hosts.
	AllowedApplyHosts []string `json:"allowed_apply_hosts,omitempty"`
	// MaxRequestsPerRun bounds total enrichment HTTP requests per run.
	// 0 means DefaultEnrichMaxRequests; at most MaxEnrichMaxRequests.
	MaxRequestsPerRun int `json:"max_requests_per_run,omitempty"`
	// MaxHops bounds redirect hops followed per Adzuna posting.
	// 0 means DefaultEnrichMaxHops; at most MaxEnrichMaxHops.
	MaxHops int `json:"max_hops,omitempty"`
	// TimeoutSeconds bounds each enrichment HTTP request.
	// 0 means DefaultEnrichTimeoutSec; at most MaxEnrichTimeoutSec.
	TimeoutSeconds int `json:"timeout_seconds,omitempty"`
	// Concurrency bounds parallel enrichment workers.
	// 0 means DefaultEnrichConcurrency; at most MaxEnrichConcurrency.
	Concurrency int `json:"concurrency,omitempty"`
}

// MaxRequests returns MaxRequestsPerRun with zero read as DefaultEnrichMaxRequests.
func (e Enrich) MaxRequests() int {
	if e.MaxRequestsPerRun == 0 {
		return DefaultEnrichMaxRequests
	}
	return e.MaxRequestsPerRun
}

// Hops returns MaxHops with zero read as DefaultEnrichMaxHops.
func (e Enrich) Hops() int {
	if e.MaxHops == 0 {
		return DefaultEnrichMaxHops
	}
	return e.MaxHops
}

// Timeout returns TimeoutSeconds as a Duration with zero read as DefaultEnrichTimeoutSec.
func (e Enrich) Timeout() time.Duration {
	if e.TimeoutSeconds == 0 {
		return DefaultEnrichTimeoutSec * time.Second
	}
	return time.Duration(e.TimeoutSeconds) * time.Second
}

// Workers returns Concurrency with zero read as DefaultEnrichConcurrency.
func (e Enrich) Workers() int {
	if e.Concurrency == 0 {
		return DefaultEnrichConcurrency
	}
	return e.Concurrency
}

func (e Enrich) validate(add func(string, ...any)) {
	for i, h := range e.AllowedApplyHosts {
		if err := egress.ValidAllowedHost(h); err != nil {
			add("enrich.allowed_apply_hosts[%d]: %v", i, err)
		}
	}
	if e.MaxRequestsPerRun < 0 || e.MaxRequestsPerRun > MaxEnrichMaxRequests {
		add("enrich.max_requests_per_run %d must be within 0..%d (0 means %d)", e.MaxRequestsPerRun, MaxEnrichMaxRequests, DefaultEnrichMaxRequests)
	}
	if e.MaxHops < 0 || e.MaxHops > MaxEnrichMaxHops {
		add("enrich.max_hops %d must be within 0..%d (0 means %d)", e.MaxHops, MaxEnrichMaxHops, DefaultEnrichMaxHops)
	}
	if e.TimeoutSeconds < 0 || e.TimeoutSeconds > MaxEnrichTimeoutSec {
		add("enrich.timeout_seconds %d must be within 0..%d (0 means %d)", e.TimeoutSeconds, MaxEnrichTimeoutSec, DefaultEnrichTimeoutSec)
	}
	if e.Concurrency < 0 || e.Concurrency > MaxEnrichConcurrency {
		add("enrich.concurrency %d must be within 0..%d (0 means %d)", e.Concurrency, MaxEnrichConcurrency, DefaultEnrichConcurrency)
	}
}
