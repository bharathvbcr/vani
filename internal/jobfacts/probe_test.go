package jobfacts

import (
	"strings"
	"testing"

	"github.com/bharathvbcr/Vani/internal/expyears"
)

// The stored StaffLevel recomputes only when Version moves, and Version hashes
// the probe's derived facts: the company-history rules need a probe posting each.
func TestVersionProbeCoversCompanyHistoryRules(t *testing.T) {
	v := vocab(t)
	for _, marker := range []string{"20+ years in business.", "About Us\n30+ years on the market."} {
		found := false
		for _, p := range probe {
			if !strings.Contains(p.Description, marker) {
				continue
			}
			found = true
			if got := Derive(v, p).StaffLevel; got != expyears.ValueSenior {
				t.Errorf("probe %q: StaffLevel = %q, want %q", marker, got, expyears.ValueSenior)
			}
		}
		if !found {
			t.Errorf("no probe posting holds %q", marker)
		}
	}
}
