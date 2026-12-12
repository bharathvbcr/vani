package textfold

import (
	"encoding/json"
	"os"
	"testing"
)

// TestCompatFoldVector pins CompatFold to the JavaScript engine's NFKC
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
		if got := CompatFold(c.In); got != c.NFKC {
			t.Errorf("CompatFold(%q U+%04X) = %q, want %q", c.In, []rune(c.In)[0], got, c.NFKC)
		}
	}
}

func TestCompatFoldLeavesOtherText(t *testing.T) {
	for _, s := range []string{"", "plain ascii", "Zoë Müller", "東京", "é"} {
		if got := CompatFold(s); got != s {
			t.Errorf("CompatFold(%q) = %q", s, got)
		}
	}
}

func TestFoldAndFoldWithOffsets(t *testing.T) {
	cases := []struct {
		in   string
		want string
	}{
		{"", ""},
		{"plain ascii", "plain ascii"},
		{"Zqéda Zqgarcía", "Zqeda Zqgarcia"},
		{"Zqe\u0301da Zqgarci\u0301a", "Zqeda Zqgarcia"},
		{"\uFF3A\uFF51\uFF4F\uFF57 \U0001D419\U0001D42A\U0001D41A\U0001D41B", "Zqow Zqab"},
		{"\uFB01le", "file"},
		{"Zq\u200Bow\u00ADner", "Zqowner"},
	}
	for _, tc := range cases {
		if got := Fold(tc.in); got != tc.want {
			t.Errorf("Fold(%q) = %q, want %q", tc.in, got, tc.want)
		}
		folded, starts, ends := FoldWithOffsets(tc.in)
		if folded != tc.want {
			t.Errorf("FoldWithOffsets(%q) folded = %q, want %q", tc.in, folded, tc.want)
		}
		if len(starts) != len(folded) || len(ends) != len(folded) {
			t.Fatalf("FoldWithOffsets(%q) len(starts)=%d len(ends)=%d len(folded)=%d", tc.in, len(starts), len(ends), len(folded))
		}
	}

	// Verify decomposed combining marks extend the preceding character's end offset.
	in := "Zqe\u0301!"
	folded, starts, ends := FoldWithOffsets(in)
	if folded != "Zqe!" {
		t.Fatalf("folded = %q, want %q", folded, "Zqe!")
	}
	if orig := in[starts[0]:ends[2]]; orig != "Zqe\u0301" {
		t.Errorf("original span for \"Zqe\" = %q, want %q", orig, "Zqe\u0301")
	}
	if tail := in[ends[2]:]; tail != "!" {
		t.Errorf("remaining tail = %q, want %q", tail, "!")
	}

	// Verify embedded zero-width format characters are included in the original span.
	zw := "Zq\u200Bda!"
	zfolded, zstarts, zends := FoldWithOffsets(zw)
	if zfolded != "Zqda!" {
		t.Fatalf("zfolded = %q, want %q", zfolded, "Zqda!")
	}
	if orig := zw[zstarts[0]:zends[3]]; orig != "Zq\u200Bda" {
		t.Errorf("original span for \"Zqda\" = %q, want %q", orig, "Zq\u200Bda")
	}
	if tail := zw[zends[3]:]; tail != "!" {
		t.Errorf("remaining tail = %q, want %q", tail, "!")
	}

	// Verify the 10 newer Unicode base mappings from main are preserved in accentBase.
	for _, r := range []rune{0xA7F1, 0x105C9, 0x105E4, 0x11383, 0x11385, 0x1138E, 0x11391, 0x16D68, 0x16D69, 0x16D6A} {
		if accentBase[r] == "" {
			t.Errorf("accentBase missing U+%04X", r)
		}
	}
}
