package main

import (
	"strings"
	"testing"
)

// A suggested removal command names the token unquoted only when a shell reads it as written:
// a leading ~ would expand to a home directory and a leading - would read as an option.
func TestGoneAdviceQuotesNothingAShellRewrites(t *testing.T) {
	for _, c := range []struct {
		token   string
		command bool
	}{
		{"acme", true}, {"acme-corp", true}, {"a.b_c~d", true},
		{"~acme", false}, {"~", false}, {"-acme", false}, {"", false}, {"acme corp", false}, {"acme;rm", false},
	} {
		got := strings.Contains(goneAdvice("gh", c.token), "vani watchlist remove")
		if got != c.command {
			t.Errorf("goneAdvice(gh, %q) suggests a command: %v, want %v", c.token, got, c.command)
		}
	}
}
