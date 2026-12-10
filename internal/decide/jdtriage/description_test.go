package jdtriage

import "testing"

func TestDescriptionExtractsBodyAndSkipsHeaders(t *testing.T) {
	ctxWithTarget, _ := Render("Member of Technical Staff", "San Francisco, CA", "4+ years of Go experience.", "ML systems (3 years)")
	if got := Description(ctxWithTarget); got != "4+ years of Go experience." {
		t.Fatalf("with target: got %q", got)
	}

	ctxNoTarget, _ := Render("Staff Engineer", "Remote", "10+ years required.\n\nSecond paragraph.", "")
	if got := Description(ctxNoTarget); got != "10+ years required.\n\nSecond paragraph." {
		t.Fatalf("no target: got %q", got)
	}

	// Empty or malformed contexts return "".
	for _, raw := range [][]byte{nil, []byte(""), []byte("Target roles: only header"), []byte("no headers here")} {
		if got := Description(raw); got != "" {
			t.Errorf("Description(%q) = %q, want empty", raw, got)
		}
	}
}
