package llmbackend

import (
	"strings"
	"testing"
)

// Owner text glued to an identifier by '_' or digits is still personal data
// and is redacted; only a match inside a longer ASCII word ("Ada" in "adapt")
// is left alone.
func TestScrubberRedactsOwnerTextGluedByDigitsOrUnderscore(t *testing.T) {
	s := NewScrubber([]string{"Zqowner"})
	for _, tc := range []struct {
		in      string
		redacts bool
	}{
		{"handle zqowner_dev on the board", true},
		{"repo dev_zqowner here", true},
		{"zqowner2026 posted", true},
		{"2026zqowner posted", true},
		{"(zqowner)", true},
		{"ZQOWNER", true},
		{"the zqownership clause", false},
		{"azqowner word", false},
		{"no owner text", false},
	} {
		got := s.Scrub(tc.in)
		redacted := strings.Contains(got, RedactedMask)
		if redacted != tc.redacts {
			t.Errorf("Scrub(%q) = %q, redacted %v, want %v", tc.in, got, redacted, tc.redacts)
		}
		if m := s.MatchesOwner(tc.in); m != tc.redacts {
			t.Errorf("MatchesOwner(%q) = %v, want %v", tc.in, m, tc.redacts)
		}
		if f := s.ScrubForm(tc.in); strings.Contains(f, RedactedMask) != tc.redacts {
			t.Errorf("ScrubForm(%q) = %q, want redacted %v", tc.in, f, tc.redacts)
		}
	}
}

// A match skipped inside a word does not hide an overlapping owner string
// that does stand on its own.
func TestScrubberSkippedMatchDoesNotHideOverlap(t *testing.T) {
	s := NewScrubber([]string{"Adam", "Damsel"})
	got := s.Scrub("xadamsel")
	if strings.Contains(got, RedactedMask) {
		t.Fatalf("Scrub(%q) = %q: both owner strings sit inside the word", "xadamsel", got)
	}
	got = s.Scrub("xa damsel_1")
	if !strings.Contains(got, RedactedMask) || strings.Contains(strings.ToLower(got), "damsel") {
		t.Fatalf("Scrub(%q) = %q, want damsel redacted", "xa damsel_1", got)
	}
	if again := s.Scrub(got); again != got {
		t.Fatalf("Scrub is not idempotent: %q then %q", got, again)
	}
}
