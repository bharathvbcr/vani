package semantic

import (
	"context"
	"strings"
	"testing"
)

func attackSim(t *testing.T, titleA, descA, titleB, descB string) (float64, bool, error) {
	t.Helper()
	return NewTitledSimilarity(labelSpy(), nil)(context.Background(), titleA, descA, titleB, descB)
}

func TestAttackIdenticalPostingsStillReadOne(t *testing.T) {
	d := strings.Repeat("Build things. ", 200)
	cos, ok, err := attackSim(t, "Engineer", d, "Engineer", d)
	if err != nil || !ok || cos < 0.999 {
		t.Fatalf("identical: %v %v %v", cos, ok, err)
	}
	// Short identical description, untitled adapter.
	cos, ok, err = NewSimilarity(labelSpy(), nil)(context.Background(), "Engineer", "same text", "Engineer", "same text")
	if err != nil || !ok || cos != 1 {
		t.Fatalf("identical, untitled: %v %v %v", cos, ok, err)
	}
}

func TestAttackSameDescriptionDifferentTitleReadsDirectly(t *testing.T) {
	d := "one shared description"
	cos, ok, err := attackSim(t, "Backend Engineer", d, "Pastry Chef", d)
	if err != nil || !ok {
		t.Fatalf("same description, different titles: %v %v %v", cos, ok, err)
	}
	if cos >= 1 {
		t.Errorf("different titles with shared description read as identical: %.3f", cos)
	}
	// Same title and same description still reads 1.
	cos, ok, err = attackSim(t, "Backend Engineer", d, "Backend Engineer", d)
	if err != nil || !ok || cos < 0.999 {
		t.Errorf("identical posting: %v %v %v", cos, ok, err)
	}
}

func TestAttackWhitespaceOnlyDifferences(t *testing.T) {
	a, b := "Build payment services", "Build payment services "
	// Within the embedded prefix the texts differ, so there is a reading.
	if _, ok, err := attackSim(t, "Engineer", a, "Engineer", b); err != nil || !ok {
		t.Errorf("within-prefix whitespace difference: ok=%v err=%v", ok, err)
	}
	// Past the embedded prefix the texts are equal: no reading, never an error.
	pre := strings.Repeat("x ", MaxDupTextBytes)
	cos, ok, err := attackSim(t, "Engineer", pre+"A", "Engineer", pre+"A ")
	if err != nil || ok || cos != 0 {
		t.Errorf("tail-only difference: %v %v %v", cos, ok, err)
	}
	// Titles differing only past MaxDupTitleBytes with identical descriptions also give no reading.
	longTitle := strings.Repeat("t", MaxDupTitleBytes)
	cos, ok, err = attackSim(t, longTitle+"A", a, longTitle+"B", a)
	if err != nil || ok || cos != 0 {
		t.Errorf("title-tail-only difference: %v %v %v", cos, ok, err)
	}
}

func TestAttackBlankAndUnicodeInputs(t *testing.T) {
	for _, s := range []string{"", " ", "\u00a0", "\t\n", "\x7f"} {
		if _, ok, err := attackSim(t, "T", s, "T", "desc"); err != nil || ok {
			t.Errorf("blank desc %q gave reading: ok=%v err=%v", s, ok, err)
		}
		// Blank title is allowed (falls back to description-only DupText).
		if _, ok, err := attackSim(t, s, "alpha text", "T", "beta text"); err != nil || !ok {
			t.Errorf("blank title %q failed: ok=%v err=%v", s, ok, err)
		}
	}
	// A multi-byte description cut mid-rune at the embed boundary, and invalid UTF-8.
	d := strings.Repeat("\u00e9", MaxDupTextBytes) // 2 bytes each: 2048 bytes
	bad := string([]byte{0xff, 0xfe, 'a'})
	long := strings.Repeat("\u6f22", 200) // title 600 bytes: clipped to 256 on a rune boundary
	if got := DupText(long, d); len(got) > MaxDupTitleBytes+1+MaxDupTextBytes {
		t.Errorf("DupText %d bytes", len(got))
	}
	if _, ok, err := attackSim(t, long, d, long, bad); err != nil || !ok {
		t.Errorf("unicode pair: ok=%v err=%v", ok, err)
	}
}

func TestAttackSimilarityContextCancelled(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, ok, err := NewTitledSimilarity(labelSpy(), nil)(ctx, "A", "alpha text", "B", "beta text")
	if ok && err == nil {
		t.Error("a cancelled context produced a reading")
	}
}
