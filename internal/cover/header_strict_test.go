package cover

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// A bank the bank loader accepts (up to 8 MiB) must not make the strict
// letterhead read fail: callers of LetterheadLinesStrict fail closed on error,
// so a false read failure stops Suggest and blocks every contact label.
func TestLetterheadLinesStrictReadsABankOverOneMiB(t *testing.T) {
	dir := t.TempDir()
	base := filepath.Join(dir, "base.json")
	bank := filepath.Join(dir, "bank.json")
	if err := os.WriteFile(base, []byte(`{"header":"main"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	pad := strings.Repeat("x", 2<<20)
	body := `{"headers":{"main":{"name":"Zq Example"}},"pad":"` + pad + `"}`
	if err := os.WriteFile(bank, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	lines, err := LetterheadLinesStrict(base, bank)
	if err != nil {
		t.Fatalf("strict read of a 2 MiB bank failed: %v", err)
	}
	if len(lines) != 1 || lines[0] != "Zq Example" {
		t.Fatalf("lines %q", lines)
	}
}

// A bank over the loader's cap still fails closed.
func TestLetterheadLinesStrictRefusesAnOversizedBank(t *testing.T) {
	dir := t.TempDir()
	base := filepath.Join(dir, "base.json")
	bank := filepath.Join(dir, "bank.json")
	if err := os.WriteFile(base, []byte(`{"header":"main"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	pad := strings.Repeat("x", 8<<20)
	body := `{"headers":{"main":{"name":"Zq Example"}},"pad":"` + pad + `"}`
	if err := os.WriteFile(bank, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := LetterheadLinesStrict(base, bank); err == nil {
		t.Fatal("oversized bank read without error")
	}
}

func TestLetterheadScrubTermsStrictSplitsNameOnlyAndPreservesVisualLines(t *testing.T) {
	dir := t.TempDir()
	base := filepath.Join(dir, "base.json")
	bank := filepath.Join(dir, "bank.json")
	longToken := strings.Repeat("a", 301)
	if err := os.WriteFile(base, []byte(`{"header":"primary"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	body := `{"headers":{"primary":{
		"name":"Ada Q. Lovelace-Byron Jo ` + longToken + `",
		"location":"New York, NY",
		"email":"ada@example.com",
		"contact_lines":["San Francisco, CA | https://ada.dev"]
	}}}`
	if err := os.WriteFile(bank, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}

	terms, err := LetterheadScrubTermsStrict(base, bank)
	if err != nil {
		t.Fatalf("LetterheadScrubTermsStrict failed: %v", err)
	}
	has := func(list []string, want string) bool {
		for _, item := range list {
			if item == want {
				return true
			}
		}
		return false
	}

	// Full header strings and standalone name tokens >= 3 and <= 300 runes are emitted.
	for _, want := range []string{
		"Ada Q. Lovelace-Byron Jo " + longToken,
		"Ada",
		"Lovelace",
		"Byron",
		"New York, NY",
		"ada@example.com",
		"San Francisco, CA | https://ada.dev",
	} {
		if !has(terms, want) {
			t.Errorf("LetterheadScrubTermsStrict missing %q in %q", want, terms)
		}
	}
	// Short name tokens (<3 runes), oversized tokens (>300 runes), and non-name words must not be emitted.
	for _, unwanted := range []string{"Q", "Jo", longToken, "New", "York", "NY", "San", "Francisco"} {
		if has(terms, unwanted) {
			t.Errorf("LetterheadScrubTermsStrict unexpectedly emitted %q in %q", unwanted, terms)
		}
	}

	// PDF rendering helpers must still return only whole visual lines without split name tokens.
	visualStrict, err := LetterheadLinesStrict(base, bank)
	if err != nil {
		t.Fatalf("LetterheadLinesStrict failed: %v", err)
	}
	visual := LetterheadLines(base, bank)
	for name, lines := range map[string][]string{"LetterheadLinesStrict": visualStrict, "LetterheadLines": visual} {
		if len(lines) != 4 {
			t.Errorf("%s returned %d lines (%q), want 4 whole visual lines", name, len(lines), lines)
		}
		for _, split := range []string{"Ada", "Lovelace", "Byron"} {
			if has(lines, split) {
				t.Errorf("%s unexpectedly split name token %q into visual lines: %q", name, split, lines)
			}
		}
	}
}

func TestLetterheadScrubTermsStrictErrorsOnMissingUnreadableOversizedOrMalformedBank(t *testing.T) {
	dir := t.TempDir()
	base := filepath.Join(dir, "base.json")
	if err := os.WriteFile(base, []byte(`{"header":"main"}`), 0o600); err != nil {
		t.Fatal(err)
	}

	// Empty base path is not configured -> nil, nil.
	if terms, err := LetterheadScrubTermsStrict("", ""); err != nil || terms != nil {
		t.Fatalf("empty basePath = (%q, %v), want (nil, nil)", terms, err)
	}
	// Missing base file.
	if _, err := LetterheadScrubTermsStrict(filepath.Join(dir, "missing-base.json"), ""); err == nil {
		t.Fatal("expected error for missing base selection")
	}
	// Named header with empty bank path.
	if _, err := LetterheadScrubTermsStrict(base, ""); err == nil {
		t.Fatal("expected error for named header without bank path")
	}
	// Missing bank file.
	if _, err := LetterheadScrubTermsStrict(base, filepath.Join(dir, "missing-bank.json")); err == nil {
		t.Fatal("expected error for missing bank file")
	}
	// Unreadable bank path (directory instead of regular file).
	bankDir := filepath.Join(dir, "bankdir")
	if err := os.Mkdir(bankDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := LetterheadScrubTermsStrict(base, bankDir); err == nil {
		t.Fatal("expected error for directory bank path")
	}
	// Malformed bank JSON.
	badBank := filepath.Join(dir, "bad-bank.json")
	if err := os.WriteFile(badBank, []byte(`{"headers":"not-a-map"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := LetterheadScrubTermsStrict(base, badBank); err == nil {
		t.Fatal("expected error for malformed bank headers JSON")
	}
	// Oversized bank file.
	bigBank := filepath.Join(dir, "big-bank.json")
	pad := strings.Repeat("x", 8<<20)
	if err := os.WriteFile(bigBank, []byte(`{"headers":{"main":{"name":"Ada Lovelace"}},"pad":"`+pad+`"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := LetterheadScrubTermsStrict(base, bigBank); err == nil {
		t.Fatal("expected error for oversized bank file")
	}
}
