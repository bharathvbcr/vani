package digest

import (
	"strings"
	"testing"

	"github.com/bharathvbcr/Vani/internal/ledger"
)

// A posting is semantically unsure when a ruled slot is missing from the
// answer: no slot carries a non-answered reading, so the reading list is empty.
// WhyUnsure must then name the triage's recorded reason, not claim that no
// reading was recorded.
func TestWhyUnsureFallsBackToTheRecordedReason(t *testing.T) {
	got := WhyUnsure(map[string]string{
		"triage.role_fit.reading": "answered",
		ledger.AnnTriageUnsure:    `slot "work_mode" missing from answer`,
	})
	if strings.Contains(got, "no triage reading recorded") || !strings.Contains(got, "missing from answer") {
		t.Fatalf("WhyUnsure = %q, want the recorded triage.unsure reason", got)
	}
	// A reading that did not answer still wins over the reason.
	got = WhyUnsure(map[string]string{
		"triage.sponsorship.reading": "abstained",
		ledger.AnnTriageUnsure:       "something else",
	})
	if got != "sponsorship read as abstained" {
		t.Fatalf("WhyUnsure = %q, want the abstained slot", got)
	}
	// Oversized reasons are bounded.
	long := strings.Repeat("x", 5000)
	if got := WhyUnsure(map[string]string{ledger.AnnTriageUnsure: long}); len([]rune(got)) > 200 {
		t.Fatalf("WhyUnsure returned %d runes for an oversized reason", len([]rune(got)))
	}
}
