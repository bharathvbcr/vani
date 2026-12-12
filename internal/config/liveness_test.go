package config

import (
	"math"
	"strings"
	"testing"
	"time"
)

func TestLivenessDefaultsAndBounds(t *testing.T) {
	var l Liveness
	if l.Share() != DefaultMassShare || l.MinOpen() != DefaultMassMinOpen || l.Hold() != 14*24*time.Hour || l.ScrapeExpiry() != 30*24*time.Hour {
		t.Fatalf("defaults wrong: %v %d %s %s", l.Share(), l.MinOpen(), l.Hold(), l.ScrapeExpiry())
	}
	zero, neg, nan, big, ok := 0.0, -0.1, math.NaN(), 1.01, 1.0
	for _, tc := range []struct {
		name string
		l    Liveness
		want string
	}{
		{"zero share", Liveness{MassShare: &zero}, "mass_share"},
		{"negative share", Liveness{MassShare: &neg}, "mass_share"},
		{"NaN share", Liveness{MassShare: &nan}, "mass_share"},
		{"share over one", Liveness{MassShare: &big}, "mass_share"},
		{"negative floor", Liveness{MassMinOpen: -1}, "mass_min_open"},
		{"huge floor", Liveness{MassMinOpen: MaxMassMinOpen + 1}, "mass_min_open"},
		{"hold under the ordinary hold", Liveness{MassHoldHours: MinMassHoldHours - 1}, "mass_hold_hours"},
		{"negative hold", Liveness{MassHoldHours: -5}, "mass_hold_hours"},
		{"hold over a year", Liveness{MassHoldHours: MaxMassHoldHours + 1}, "mass_hold_hours"},
		{"negative scrape expiry", Liveness{ScrapeExpiryDays: -1}, "scrape_expiry_days"},
		{"scrape expiry over a year", Liveness{ScrapeExpiryDays: MaxScrapeExpiryDays + 1}, "scrape_expiry_days"},
	} {
		var got []string
		tc.l.validate(func(format string, a ...any) { got = append(got, format) })
		if len(got) != 1 || !strings.Contains(got[0], tc.want) {
			t.Errorf("%s: %v", tc.name, got)
		}
	}
	var got []string
	Liveness{MassShare: &ok, MassMinOpen: 1, MassHoldHours: MinMassHoldHours, ScrapeExpiryDays: MinScrapeExpiryDays}.validate(func(format string, a ...any) { got = append(got, format) })
	if len(got) != 0 {
		t.Fatalf("the edges of the ranges are valid: %v", got)
	}
}

func TestDefaultConfigValidatesWithLiveness(t *testing.T) {
	c := Default()
	if err := c.Validate(); err != nil {
		t.Fatal(err)
	}
	c.Liveness.MassHoldHours = 3
	if err := c.Validate(); err == nil || !strings.Contains(err.Error(), "liveness.mass_hold_hours") {
		t.Fatalf("Validate did not reach liveness: %v", err)
	}
}

func TestLivenessGone404AndBoardPoliciesValidation(t *testing.T) {
	var l Liveness
	if l.Gone404Span() != DefaultGone404Days*24*time.Hour {
		t.Fatalf("Gone404Span default = %s, want %dd", l.Gone404Span(), DefaultGone404Days)
	}
	if l.Gone404Runs() != DefaultGone404MinRuns {
		t.Fatalf("Gone404Runs default = %d, want %d", l.Gone404Runs(), DefaultGone404MinRuns)
	}
	if l.Gone404AutoClose {
		t.Fatal("Gone404AutoClose default = true, want false")
	}

	for _, tc := range []struct {
		name string
		l    Liveness
		want string
	}{
		{"negative gone_404_days", Liveness{Gone404Days: -1}, "gone_404_days"},
		{"huge gone_404_days", Liveness{Gone404Days: MaxGone404Days + 1}, "gone_404_days"},
		{"negative gone_404_min_runs", Liveness{Gone404MinRuns: -1}, "gone_404_min_runs"},
		{"huge gone_404_min_runs", Liveness{Gone404MinRuns: MaxGone404MinRuns + 1}, "gone_404_min_runs"},
		{"empty board policy key", Liveness{BoardPolicies: map[string]BoardLivenessPolicy{"": {Windowed: true}}}, "board_policies"},
		{"board policy ordinary hold too small", Liveness{BoardPolicies: map[string]BoardLivenessPolicy{"dc:dice": {OrdinaryHoldHours: MinMassHoldHours - 1}}}, "ordinary_hold_hours"},
		{"board policy ordinary hold too large", Liveness{BoardPolicies: map[string]BoardLivenessPolicy{"dc:dice": {OrdinaryHoldHours: MaxMassHoldHours + 1}}}, "ordinary_hold_hours"},
		{"board policy mass hold too small", Liveness{BoardPolicies: map[string]BoardLivenessPolicy{"dc:dice": {MassHoldHours: MinMassHoldHours - 1}}}, "mass_hold_hours"},
		{"board policy mass hold too large", Liveness{BoardPolicies: map[string]BoardLivenessPolicy{"dc:dice": {MassHoldHours: MaxMassHoldHours + 1}}}, "mass_hold_hours"},
	} {
		var got []string
		tc.l.validate(func(format string, a ...any) { got = append(got, format) })
		if len(got) != 1 || !strings.Contains(got[0], tc.want) {
			t.Errorf("%s: got %v, want substring %q", tc.name, got, tc.want)
		}
	}

	var valid []string
	Liveness{
		Gone404Days:      7,
		Gone404MinRuns:   3,
		Gone404AutoClose: true,
		BoardPolicies: map[string]BoardLivenessPolicy{
			"dc:dice": {Windowed: true, OrdinaryHoldHours: 48, MassHoldHours: 168},
		},
	}.validate(func(format string, a ...any) { valid = append(valid, format) })
	if len(valid) != 0 {
		t.Fatalf("valid liveness config rejected: %v", valid)
	}
}
