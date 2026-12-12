package llmbackend

import (
	"fmt"
	"strings"
	"testing"
	"time"
)

// A match rejected inside a word ("Ada" in "adapt") must not cost a walk of
// the text per configured owner string. With a short letterhead name and many
// long owner strings, a description full of "adapt " used to walk 55 runes
// for each of the 1000 owner strings at every rejected match. The rejected
// path is compared with the same scrubber on text whose matches are accepted
// ("Ada. "), which runs the same regexp searches without the retry, so host
// load cancels out of the ratio; min of several runs damps scheduling noise.
func TestScrubberRejectedMatchCostDoesNotScaleWithOwnerStrings(t *testing.T) {
	owners := []string{"Ada"}
	for i := 0; i < 1000; i++ {
		owners = append(owners, fmt.Sprintf("Track term number %04d padded out to fifty-five runes", i))
	}
	s := NewScrubber(owners)
	if s.Overflow() {
		t.Fatal("setup overflowed the owner list")
	}
	rejected := strings.Repeat("adapt ", 3000) // about 18 KB, 3000 rejected matches
	accepted := strings.Repeat("Ada. ", 3600)  // same size, every match accepted
	if s.MatchesOwner(rejected) {
		t.Fatal("adapt matched the owner name")
	}
	if !s.MatchesOwner(accepted) {
		t.Fatal("standalone Ada did not match")
	}
	best := func(text string) time.Duration {
		min := time.Duration(1<<63 - 1)
		for i := 0; i < 5; i++ {
			t0 := time.Now()
			s.Scrub(text)
			if d := time.Since(t0); d < min {
				min = d
			}
		}
		return min
	}
	rej, acc := best(rejected), best(accepted)
	if rej > 10*acc+5*time.Millisecond {
		t.Fatalf("rejected matches took %v against %v for accepted ones over the same text size: the retry scales with the owner strings", rej, acc)
	}
	t.Logf("rejected %v, accepted %v", rej, acc)
}

// The retry still finds a shorter owner string under case folding beyond
// ASCII (the Kelvin sign folds with k) and prefers the longest shorter one.
func TestScrubberRetryFoldsLikeTheRegexp(t *testing.T) {
	s := NewScrubber([]string{"Kade Love Inc", "Kade Love", "Kade"})
	for _, tc := range []struct{ in, want string }{
		{"\u212Aade Love Incx", "[redacted] Incx"},
		{"kade lovelyness", "[redacted] lovelyness"},
		{"KADE LOVE", "[redacted]"},
		{"\u212Aade", "[redacted]"},
		{"kadence", "kadence"},
	} {
		if got := s.Scrub(tc.in); got != tc.want {
			t.Errorf("Scrub(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}
