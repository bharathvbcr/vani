package main

import (
	"path/filepath"
	"strings"
	"testing"
)

// A threshold that is not a finite rate in [0, 1] is a malformed flag, refused before
// any payload is read: NaN makes every comparison false, so a NaN floor would let a
// portal with zero recall pass.
func TestRunRejectsNonFiniteOrOutOfRangeThresholds(t *testing.T) {
	missing := filepath.Join(t.TempDir(), "no-payloads")
	flags := []string{"min-precision", "min-recall", "min-portal-recall", "min-held-out-recall", "min-det-recall", "min-emb-recall"}
	for _, name := range flags {
		for _, bad := range []string{"NaN", "nan", "+Inf", "-Inf", "-0.1", "1.5"} {
			err := run([]string{"--payloads", missing, "--fixtures", missing, "--" + name + "=" + bad})
			if err == nil || !strings.Contains(err.Error(), "--"+name) {
				t.Errorf("--%s=%s: want an error naming the flag, got %v", name, bad, err)
			}
		}
		// Zero is the explicit off switch, and 1 the strictest floor: both are accepted, so the
		// run goes on to read the (missing) payloads and fails there instead.
		for _, ok := range []string{"0", "1"} {
			err := run([]string{"--payloads", missing, "--fixtures", missing, "--" + name + "=" + ok})
			if err != nil && strings.Contains(err.Error(), "--"+name) {
				t.Errorf("--%s=%s refused: %v", name, ok, err)
			}
		}
	}
}
