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
	flags := []string{"min-precision", "min-recall", "min-portal-recall", "min-portal-emb-recall", "min-portal-held-out-recall", "min-held-out-recall", "min-det-recall", "min-emb-recall", "min-file-attach-recall", "min-complex-widget-accuracy"}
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

// CI never reaches live mode: --mode live is refused before any server starts when CI or
// GITHUB_ACTIONS is set, and stays available locally when neither is.
func TestRunRefusesLiveModeInCI(t *testing.T) {
	missing := filepath.Join(t.TempDir(), "no-payloads")
	for _, env := range []struct{ name, val string }{{"CI", "true"}, {"GITHUB_ACTIONS", "true"}, {"CI", "1"}} {
		t.Run(env.name+"="+env.val, func(t *testing.T) {
			t.Setenv("CI", "")
			t.Setenv("GITHUB_ACTIONS", "")
			t.Setenv(env.name, env.val)
			err := run([]string{"--payloads", missing, "--fixtures", missing, "--mode", "live", "--run-browser"})
			if err == nil || !strings.Contains(err.Error(), "refused in CI") {
				t.Fatalf("want live mode refused in CI, got %v", err)
			}
		})
	}
	t.Run("local", func(t *testing.T) {
		t.Setenv("CI", "")
		t.Setenv("GITHUB_ACTIONS", "")
		// Without --run-browser, live mode only scores (missing) payloads: it must fail there, not on CI.
		err := run([]string{"--payloads", missing, "--fixtures", missing, "--mode", "live"})
		if err != nil && strings.Contains(err.Error(), "refused in CI") {
			t.Fatalf("live mode refused outside CI: %v", err)
		}
	})
	t.Run("replay in CI", func(t *testing.T) {
		t.Setenv("CI", "true")
		err := run([]string{"--payloads", missing, "--fixtures", missing, "--mode", "replay"})
		if err != nil && strings.Contains(err.Error(), "refused in CI") {
			t.Fatalf("replay refused in CI: %v", err)
		}
	})
}
