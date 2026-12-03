package ownermode

import (
	"runtime"
	"testing"
)

func TestEnforcedFollowsTheHost(t *testing.T) {
	if got, want := Enforced(t), runtime.GOOS != "windows"; got != want {
		t.Fatalf("Enforced = %v on %s, want %v", got, runtime.GOOS, want)
	}
	// A second call in the same test answers the same and adds no second skip.
	if got, want := Enforced(t), runtime.GOOS != "windows"; got != want {
		t.Fatalf("second Enforced = %v, want %v", got, want)
	}
}

func TestDeniesAccessFollowsTheHost(t *testing.T) {
	want := runtime.GOOS != "windows"
	for i := range 2 { // a second call answers the same and adds no second skip
		if got := DeniesAccess(t); got != want {
			t.Fatalf("call %d: DeniesAccess = %v on %s, want %v", i, got, runtime.GOOS, want)
		}
	}
	// Each guard records its own skip: a mode check and an access check in one
	// test are two checks that did not run.
	if got := Enforced(t); got != want {
		t.Fatalf("Enforced after DeniesAccess = %v, want %v", got, want)
	}
}

func TestRequireEnforcedSkipsOnlyWhereModesDoNotBind(t *testing.T) {
	ran := false
	t.Run("inner", func(t *testing.T) {
		RequireEnforced(t)
		ran = true
	})
	if want := runtime.GOOS != "windows"; ran != want {
		t.Fatalf("body ran = %v on %s, want %v", ran, runtime.GOOS, want)
	}
}
