package fieldtriage

import (
	"strings"
	"testing"
)

func TestContactShape(t *testing.T) {
	for text, want := range map[string]bool{
		"write to zq7@example.invalid":       true,
		"call +1 555 010 7777":               true,
		"555-0100":                           true,
		"https://acme.example.invalid/job":   false, // a link is allowed here, unlike PersonalShape
		"www.acme.example.invalid":           false,
		"Build things.":                      false,
		"2019-2023":                          false,
		"":                                   false,
		strings.Repeat("x", MaxLabelRunes+1): true, // unreadable
		"\xff\xfe":                           true, // not UTF-8
	} {
		if got := ContactShape(text); got != want {
			t.Errorf("ContactShape(%q) = %v, want %v", text[:min(len(text), 30)], got, want)
		}
	}
	if !PersonalShape("https://acme.example.invalid/job") {
		t.Error("PersonalShape reads a web address; ContactShape is the one that does not")
	}
}

func TestScrubPersonalShapes(t *testing.T) {
	in := "Profile https://linkedin.com/in/ada-example or www.ada.example/cv, mail ada@example.invalid, call +1 415-555-0199 or 555-0100. Clean 2021-2025."
	got := ScrubPersonalShapes(in, "[redacted]")
	for _, forbidden := range []string{"https://", "linkedin.com", "ada-example", "www.ada.example", "ada@example.invalid", "415-555-0199", "555-0100"} {
		if strings.Contains(got, forbidden) {
			t.Errorf("ScrubPersonalShapes left %q in %q", forbidden, got)
		}
	}
	if !strings.Contains(got, "Clean 2021-2025.") {
		t.Errorf("ScrubPersonalShapes mangled clean prose: %q", got)
	}
	if ScrubPersonalShapes("", "[redacted]") != "" {
		t.Error("empty string changed")
	}
}
