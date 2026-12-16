package config

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"
	"time"
)

func TestEnrichConfigDefaultsAndBounds(t *testing.T) {
	var e Enrich
	if e.Enabled || e.AdzunaRedirects || e.ZipRecruiterFullText {
		t.Fatalf("Enrich must be disabled by default: %+v", e)
	}
	if e.MaxRequests() != DefaultEnrichMaxRequests {
		t.Fatalf("MaxRequests() = %d, want %d", e.MaxRequests(), DefaultEnrichMaxRequests)
	}
	if e.Hops() != DefaultEnrichMaxHops {
		t.Fatalf("Hops() = %d, want %d", e.Hops(), DefaultEnrichMaxHops)
	}
	if e.Timeout() != DefaultEnrichTimeoutSec*time.Second {
		t.Fatalf("Timeout() = %s, want %s", e.Timeout(), DefaultEnrichTimeoutSec*time.Second)
	}
	if e.Workers() != DefaultEnrichConcurrency {
		t.Fatalf("Workers() = %d, want %d", e.Workers(), DefaultEnrichConcurrency)
	}

	var errs []string
	add := func(format string, a ...any) { errs = append(errs, format) }
	e.validate(add)
	if len(errs) != 0 {
		t.Fatalf("default Enrich should validate cleanly, got %v", errs)
	}

	bad := Enrich{
		Enabled:           true,
		AllowedApplyHosts: []string{"https://evil.com"},
		MaxRequestsPerRun: MaxEnrichMaxRequests + 1,
		MaxHops:           MaxEnrichMaxHops + 1,
		TimeoutSeconds:    MaxEnrichTimeoutSec + 1,
		Concurrency:       MaxEnrichConcurrency + 1,
	}
	bad.validate(add)
	if len(errs) != 5 {
		t.Fatalf("expected 5 validation errors, got %d: %v", len(errs), errs)
	}

	// Unknown JSON field must still be rejected by DisallowUnknownFields.
	dec := json.NewDecoder(bytes.NewBufferString(`{"enabled":true,"unknown_flag":true}`))
	dec.DisallowUnknownFields()
	var parsed Enrich
	if err := dec.Decode(&parsed); err == nil || !strings.Contains(err.Error(), "unknown_flag") {
		t.Fatalf("expected unknown field error, got %v", err)
	}
}
