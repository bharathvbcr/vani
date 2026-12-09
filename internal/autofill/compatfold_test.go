package autofill

import (
	"encoding/json"
	"os"
	"testing"
)

// TestCompatFoldVector pins compatFold to the JavaScript engine's NFKC
// (extension/test/vectors/compat-fold.json), which the extension's words reads
// text through: a lookalike spelling of a saved name reads the same on both sides.
func TestCompatFoldVector(t *testing.T) {
	raw, err := os.ReadFile("../../extension/test/vectors/compat-fold.json")
	if err != nil {
		t.Fatal(err)
	}
	var v struct {
		Cases []struct {
			In   string `json:"in"`
			NFKC string `json:"nfkc"`
		} `json:"cases"`
	}
	if err := json.Unmarshal(raw, &v); err != nil || len(v.Cases) < 800 {
		t.Fatalf("vector: %v (%d cases)", err, len(v.Cases))
	}
	for _, c := range v.Cases {
		if got := compatFold(c.In); got != c.NFKC {
			t.Errorf("compatFold(%q U+%04X) = %q, want %q", c.In, []rune(c.In)[0], got, c.NFKC)
		}
	}
}

func TestCompatFoldLeavesOtherText(t *testing.T) {
	for _, s := range []string{"", "plain ascii", "Zoë Müller", "東京", "é"} {
		if got := compatFold(s); got != s {
			t.Errorf("compatFold(%q) = %q", s, got)
		}
	}
	if got := words("Hello \uFF3A\uFF51\uFF41\uFF44\uFF41"); got != "hello zqada" {
		t.Errorf("words of a fullwidth spelling = %q", got)
	}
}
