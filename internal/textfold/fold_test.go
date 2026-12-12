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
		{"José García", "Jose Garcia"},
		{"Jose\u0301 Garci\u0301a", "Jose Garcia"},
		{"\uFF21\uFF44\uFF41 \U0001D40B\U0001D428\U0001D42F\U0001D41E", "Ada Love"},
		{"\uFB01le", "file"},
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
	in := "Jose\u0301!"
	folded, starts, ends := FoldWithOffsets(in)
	if folded != "Jose!" {
		t.Fatalf("folded = %q, want %q", folded, "Jose!")
	}
	if orig := in[starts[0]:ends[3]]; orig != "Jose\u0301" {
		t.Errorf("original span for \"Jose\" = %q, want %q", orig, "Jose\u0301")
	}
	if tail := in[ends[3]:]; tail != "!" {
		t.Errorf("remaining tail = %q, want %q", tail, "!")
	}
}
