package fakepath

import (
	"path/filepath"
	"runtime"
	"testing"
)

func TestAbsIsAbsoluteOnThisOS(t *testing.T) {
	for _, p := range []string{"/fake/rkb", "/opt/devprism/devprism", "/tmp/x.sock"} {
		got := Abs(p)
		if !filepath.IsAbs(got) {
			t.Errorf("Abs(%q) = %q, not absolute on %s", p, got, runtime.GOOS)
		}
		if runtime.GOOS != "windows" && got != p {
			t.Errorf("Abs(%q) = %q, want it unchanged off Windows", p, got)
		}
	}
	if got := Abs("relative/x"); got != "relative/x" {
		t.Errorf("Abs of a relative path = %q, want it unchanged", got)
	}
}
