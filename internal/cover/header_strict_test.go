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
