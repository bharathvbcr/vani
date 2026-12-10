package piiscrub

import (
	"reflect"
	"strings"
	"testing"
)

func TestContactTokenAndLines(t *testing.T) {
	if !ContactToken("reach me at ada@example.com") {
		t.Error("expected email to trigger ContactToken")
	}
	if !ContactToken("call 415-555-0199 today") {
		t.Error("expected phone to trigger ContactToken")
	}
	if ContactToken("Visit https://acme.example/careers for details") {
		t.Error("expected company URL not to trigger ContactToken")
	}
	if !ContactToken(string([]byte{0xff, 0xfe})) {
		t.Error("expected invalid UTF-8 to fail closed")
	}
	if !ContactToken(strings.Repeat("a", MaxLineRunes+1)) {
		t.Error("expected over-limit string to fail closed")
	}

	in := strings.Join([]string{
		"Build Go services at scale.",
		"Contact recruiter@acme.example for questions.",
		"Call +1 (415) 555-0199 for support.",
		"Engineering blog: https://acme.example/blog",
	}, "\n")
	got := Lines(in)
	want := "Build Go services at scale.\nEngineering blog: https://acme.example/blog"
	if got != want {
		t.Fatalf("Lines() =\n%q\nwant:\n%q", got, want)
	}
}

func TestLine(t *testing.T) {
	if got := Line("Acme Corp"); got != "Acme Corp" {
		t.Errorf("Line(Acme Corp) = %q", got)
	}
	if got := Line("Acme ada@example.com"); got != "" {
		t.Errorf("Line(email) = %q, want empty", got)
	}
	if got := Line("415-555-0199"); got != "" {
		t.Errorf("Line(phone) = %q, want empty", got)
	}
}

func TestOptionsDropsContactShapesAndURLs(t *testing.T) {
	opts := []string{
		"Referral",
		"ada@example.com",
		"415-555-0199",
		"https://profile.example.com/ada",
		"Careers Page",
		string([]byte{0xff}),
	}
	got := Options(opts)
	want := []string{"Referral", "Careers Page"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("Options() = %#v, want %#v", got, want)
	}
}
