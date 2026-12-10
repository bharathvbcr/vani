package promptscrub

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/bharathvbcr/Vani/internal/decide/fieldtriage"
)

func TestHasContactAndPreservesURLs(t *testing.T) {
	cases := []struct {
		name string
		in   string
		want bool
	}{
		{"plain text", "Build distributed systems in Go.", false},
		{"company url", "Learn more at https://acme.example/careers or http://acme.example/about", false},
		{"email", "Reach me at applicant.test@example.invalid", true},
		{"phone", "Call +1 555 010 0199 for details", true},
		{"phone parens", "Phone: (555) 123-4567", true},
		{"invalid utf8", "bad \xff utf8", true},
		{"long clean paragraph", strings.Repeat("Build reliable services. ", 80), false},
		{"long paragraph with email near end", strings.Repeat("Build reliable services. ", 80) + "contact@example.invalid", true},
		{"long paragraph with email straddling window", strings.Repeat("a", fieldtriage.MaxLabelRunes-5) + "foo@bar.example" + strings.Repeat("b", 50), true},
		{"over max scan runes", strings.Repeat("a", MaxScanRunes+1), true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := HasContact(tc.in); got != tc.want {
				t.Errorf("HasContact(%q...) = %v, want %v", tc.in[:min(len(tc.in), 40)], got, tc.want)
			}
		})
	}
}

func TestScrubberFieldAndPosting(t *testing.T) {
	sc := New([]string{"Ada Lovelace", "ada@example.invalid", "github.com/adalovelace", "US"}) // "US" skipped (< 3 runes)

	if got := sc.Field("Modal"); got != "Modal" {
		t.Errorf("Field(clean) = %q, want Modal", got)
	}
	if got := sc.Field("https://modal.com/careers"); got != "https://modal.com/careers" {
		t.Errorf("Field(company url) = %q, want preserved", got)
	}
	if got := sc.Field("applicant@example.invalid"); got != "" {
		t.Errorf("Field(email) = %q, want empty", got)
	}
	if got := sc.Field("+1 555 010 0199"); got != "" {
		t.Errorf("Field(phone) = %q, want empty", got)
	}
	if got := sc.Field("Ada Lovelace"); got != "" {
		t.Errorf("Field(owner name) = %q, want empty", got)
	}
	if got := sc.Field("Why Modal, ada lovelace?"); got != "Why Modal, [redacted]?" {
		t.Errorf("Field(question with owner name) = %q, want redacted", got)
	}
	if got := sc.Field("US roles"); got != "US roles" {
		t.Errorf("Field(short token US) = %q, want untouched", got)
	}

	posting := strings.Join([]string{
		"About Acme",
		"Visit https://acme.example/careers for more.",
		"Signed in as Ada Lovelace (github.com/adalovelace)",
		"Email: applicant@example.invalid",
		"Phone: +1 (555) 010-0199",
		"Build Go backends in the US.",
	}, "\n") + "\n"

	got := sc.Posting(posting)
	for _, forbidden := range []string{"Ada Lovelace", "github.com/adalovelace", "applicant@example.invalid", "555"} {
		if strings.Contains(got, forbidden) {
			t.Errorf("Posting output still contains %q:\n%s", forbidden, got)
		}
	}
	for _, want := range []string{"About Acme", "https://acme.example/careers", "Signed in as [redacted] ([redacted])", "Build Go backends in the US."} {
		if !strings.Contains(got, want) {
			t.Errorf("Posting output missing %q:\n%s", want, got)
		}
	}
	if !strings.HasSuffix(got, "\n") {
		t.Errorf("Posting output lost trailing newline: %q", got)
	}

	if got := FilterLines("applicant@example.invalid\n+1 555 010 0199\n"); got != "" {
		t.Errorf("FilterLines(all leaking) = %q, want empty", got)
	}
}

func TestBankHeaderStrings(t *testing.T) {
	dir := t.TempDir()
	bankPath := filepath.Join(dir, "bank.json")
	content := `{
		"headers": {
			"default": {
				"name": "Synthetic Applicant",
				"contact": ["synthetic@example.invalid", "+1 555 010 0199", "San Francisco, CA"]
			},
			"alt": {
				"name": "Synthetic Applicant",
				"links": ["https://example.invalid/profile"]
			}
		},
		"entries": {},
		"bullets": {}
	}`
	if err := os.WriteFile(bankPath, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	got := BankHeaderStrings(bankPath)
	joined := strings.Join(got, "|")
	for _, want := range []string{"Synthetic Applicant", "synthetic@example.invalid", "+1 555 010 0199", "San Francisco, CA", "https://example.invalid/profile"} {
		if !strings.Contains(joined, want) {
			t.Errorf("BankHeaderStrings missing %q; got %v", want, got)
		}
	}

	if got := BankHeaderStrings(""); got != nil {
		t.Errorf("BankHeaderStrings(\"\") = %v, want nil", got)
	}
	if got := BankHeaderStrings(filepath.Join(dir, "missing.json")); got != nil {
		t.Errorf("BankHeaderStrings(missing) = %v, want nil", got)
	}
	badPath := filepath.Join(dir, "bad.json")
	_ = os.WriteFile(badPath, []byte("{not json"), 0o600)
	if got := BankHeaderStrings(badPath); got != nil {
		t.Errorf("BankHeaderStrings(malformed) = %v, want nil", got)
	}
}
