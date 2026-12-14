package config

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
)

func TestReadinessDefaultsAndOverrides(t *testing.T) {
	cfg := Default()
	if err := cfg.Validate(); err != nil {
		t.Fatalf("Default().Validate() failed: %v", err)
	}
	if got := cfg.ReadinessVerifiedTTL(); got != 14*24*time.Hour {
		t.Fatalf("ReadinessVerifiedTTL = %v, want 14d", got)
	}
	if !cfg.ReadinessAutoProbe() {
		t.Fatalf("ReadinessAutoProbe = false, want true")
	}
	if got := cfg.ReadinessQuarantineAfterFailures(); got != 3 {
		t.Fatalf("ReadinessQuarantineAfterFailures = %d, want 3", got)
	}
	if got := cfg.ReadinessProbeTimeout(); got != 15*time.Second {
		t.Fatalf("ReadinessProbeTimeout = %v, want 15s", got)
	}

	raw := `{
		"version": 1,
		"watchlist": [],
		"allowed_hosts": ["openrouter.ai"],
		"schedule": {"daily_at": "08:30", "timezone": "America/Los_Angeles"},
		"decide": {"openrouter_model": "liquid/d1.3-ultra", "openrouter_key_env": "OPENROUTER_API_KEY", "daily_usd": {"openrouter": 0.25, "llm": 1.0}},
		"drop_rules": [],
		"readiness": {
			"verified_ttl_days": 7,
			"auto_probe": false,
			"quarantine_after_failures": 5,
			"probe_timeout_seconds": 30
		}
	}`
	var parsed Config
	if err := json.Unmarshal([]byte(raw), &parsed); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if err := parsed.Validate(); err != nil {
		t.Fatalf("Validate() failed: %v", err)
	}
	if got := parsed.ReadinessVerifiedTTL(); got != 7*24*time.Hour {
		t.Fatalf("ReadinessVerifiedTTL = %v, want 7d", got)
	}
	if parsed.ReadinessAutoProbe() {
		t.Fatalf("ReadinessAutoProbe = true, want false")
	}
	if got := parsed.ReadinessQuarantineAfterFailures(); got != 5 {
		t.Fatalf("ReadinessQuarantineAfterFailures = %d, want 5", got)
	}
	if got := parsed.ReadinessProbeTimeout(); got != 30*time.Second {
		t.Fatalf("ReadinessProbeTimeout = %v, want 30s", got)
	}
}

func TestReadinessValidationBounds(t *testing.T) {
	intPtr := func(v int) *int { return &v }
	for _, tc := range []struct {
		name string
		r    Readiness
		want string
	}{
		{"ttl zero", Readiness{VerifiedTTLDays: intPtr(0)}, "readiness.verified_ttl_days"},
		{"ttl too large", Readiness{VerifiedTTLDays: intPtr(MaxReadinessVerifiedTTLDays + 1)}, "readiness.verified_ttl_days"},
		{"quarantine zero", Readiness{QuarantineAfterFailures: intPtr(0)}, "readiness.quarantine_after_failures"},
		{"quarantine too large", Readiness{QuarantineAfterFailures: intPtr(MaxReadinessQuarantineAfterFailures + 1)}, "readiness.quarantine_after_failures"},
		{"timeout zero", Readiness{ProbeTimeoutSeconds: intPtr(0)}, "readiness.probe_timeout_seconds"},
		{"timeout too large", Readiness{ProbeTimeoutSeconds: intPtr(MaxReadinessProbeTimeoutSeconds + 1)}, "readiness.probe_timeout_seconds"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := Default()
			cfg.Readiness = tc.r
			err := cfg.Validate()
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("Validate() = %v, want error mentioning %q", err, tc.want)
			}
		})
	}
}
