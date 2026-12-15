package textsim

import (
	"math"
	"reflect"
	"strings"
	"testing"
	"time"
)

func TestWords(t *testing.T) {
	for _, tc := range []struct {
		name string
		in   string
		max  int
		want []string
	}{
		{"empty", "", 100, nil},
		{"only separators", " \t\n--,,", 100, []string{}},
		{"case and punctuation", "Senior C++ Engineer, (Remote)!", 100, []string{"senior", "c", "engineer", "remote"}},
		{"digits", "Go 1.26 and R-12345", 100, []string{"go", "1", "26", "and", "r", "12345"}},
		{"unicode", "Ünïcode Straße ΑΒΓ 東京都 São", 100, []string{"ünïcode", "straße", "αβγ", "東京都", "são"}},
		{"invalid utf-8 separates", "ab\xffcd", 100, []string{"ab", "cd"}},
		{"no bytes allowed", "abc", 0, nil},
		{"negative bound", "abc", -5, nil},
		{"cut at a rune boundary", "abc 東京", 6, []string{"abc"}}, // byte 6 is inside 東
		{"cut keeps whole runes", "abc 東京", 7, []string{"abc", "東"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := Words(tc.in, tc.max)
			if len(got) == 0 && len(tc.want) == 0 {
				return
			}
			if !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("Words(%q, %d) = %q, want %q", tc.in, tc.max, got, tc.want)
			}
		})
	}
}

func TestWordsBoundsOversizedInput(t *testing.T) {
	huge := strings.Repeat("lorem ipsum dolor ", 1<<20) // ~18 MiB
	start := time.Now()
	got := Words(huge, DefaultMaxBytes)
	if n := len(strings.Join(got, " ")); n > DefaultMaxBytes {
		t.Fatalf("read %d bytes, bound is %d", n, DefaultMaxBytes)
	}
	if n := len(strings.Join(Words(huge, 1<<40), " ")); n > HardMaxBytes || n < HardMaxBytes-64 {
		t.Fatal("a caller's bound went past HardMaxBytes")
	}
	if d := time.Since(start); d > 2*time.Second {
		t.Fatalf("oversized input took %v", d)
	}
}

func TestShingles(t *testing.T) {
	w := Words("a b c d e f", 100)
	if got := len(Shingles(w, 3)); got != 4 {
		t.Fatalf("6 words in 3-shingles: %d, want 4", got)
	}
	if got := len(Shingles(w, 6)); got != 1 {
		t.Fatalf("6 words in 6-shingles: %d, want 1", got)
	}
	for _, k := range []int{7, 0, -1} {
		if got := Shingles(w, k); len(got) != 0 {
			t.Fatalf("k=%d gave %d shingles", k, len(got))
		}
	}
	if len(Shingles(nil, 5)) != 0 {
		t.Fatal("no words gave shingles")
	}
	// Word boundaries matter: "ab c" is not "a bc".
	if Jaccard(Shingles([]string{"ab", "c"}, 2), Shingles([]string{"a", "bc"}, 2)) != 0 {
		t.Fatal("shingles ran words together")
	}
}

func TestJaccard(t *testing.T) {
	a := Shingles(Words("one two three four five six seven eight", 100), 2) // 7
	b := Shingles(Words("one two three four five six seven nine", 100), 2)  // 6 shared, 8 total... see below
	if got := Jaccard(a, a); got != 1 {
		t.Fatalf("self similarity %v", got)
	}
	// a and b share 6 of 7 shingles each; the union is 8.
	if got, want := Jaccard(a, b), 6.0/8.0; math.Abs(got-want) > 1e-12 {
		t.Fatalf("Jaccard = %v, want %v", got, want)
	}
	if Jaccard(a, b) != Jaccard(b, a) {
		t.Fatal("Jaccard is not symmetric")
	}
	disjoint := Shingles(Words("x y z w v u t s", 100), 2)
	if got := Jaccard(a, disjoint); got != 0 {
		t.Fatalf("disjoint = %v", got)
	}
}

func TestJaccardOfEmptyIsNeverOne(t *testing.T) {
	var nilSet Set
	full := TokenSet([]string{"a", "b"})
	for name, pair := range map[string][2]Set{
		"nil nil":     {nilSet, nilSet},
		"empty empty": {{}, {}},
		"nil full":    {nilSet, full},
		"full empty":  {full, {}},
	} {
		if got := Jaccard(pair[0], pair[1]); got != 0 {
			t.Errorf("%s: %v, want 0", name, got)
		}
	}
}

func TestTokenSetIgnoresOrderAndRepeats(t *testing.T) {
	a := TokenSet(Words("Senior Software Engineer", 100))
	b := TokenSet(Words("engineer SOFTWARE senior senior", 100))
	if Jaccard(a, b) != 1 {
		t.Fatal("a token set depends on order or repeats")
	}
}

func TestWindowWordsShortParityWithWords(t *testing.T) {
	cases := []struct {
		name string
		in   string
	}{
		{"empty", ""},
		{"only separators", " \t\n--,,"},
		{"case and punctuation", "Senior C++ Engineer, (Remote)!"},
		{"digits", "Go 1.26 and R-12345"},
		{"unicode", "Ünïcode Straße ΑΒΓ 東京都 São"},
		{"invalid utf-8", "ab\xffcd\xfeef"},
		{"exact DefaultMaxBytes", strings.Repeat("word ", DefaultMaxBytes/5) + strings.Repeat("x", DefaultMaxBytes%5)},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if len(tc.in) > DefaultMaxBytes {
				t.Fatalf("fixture len %d exceeds DefaultMaxBytes %d", len(tc.in), DefaultMaxBytes)
			}
			wantWords := Words(tc.in, DefaultMaxBytes)
			gotWins := WindowWords(tc.in, DefaultMaxBytes, HardMaxBytes)
			if len(wantWords) == 0 {
				if len(gotWins) != 0 {
					t.Fatalf("WindowWords(%q) = %q, want nil/empty", tc.in, gotWins)
				}
			} else {
				if len(gotWins) != 1 || !reflect.DeepEqual(gotWins[0], wantWords) {
					t.Fatalf("WindowWords(%q) = %q, want single window %q", tc.in, gotWins, wantWords)
				}
			}
			wantSh := Shingles(wantWords, 5)
			gotSh := WindowShingles(gotWins, 5)
			if !reflect.DeepEqual(gotSh, wantSh) {
				t.Fatalf("WindowShingles parity mismatch: got %d, want %d", len(gotSh), len(wantSh))
			}
		})
	}
}

func TestWindowWordsBoundsAndEdgeAlignment(t *testing.T) {
	t.Run("non-positive bounds return nil", func(t *testing.T) {
		for _, tc := range [][2]int{{0, 100}, {-1, 100}, {100, 0}, {100, -5}} {
			if got := WindowWords("alpha beta gamma", tc[0], tc[1]); got != nil {
				t.Fatalf("WindowWords(%d, %d) = %q, want nil", tc[0], tc[1], got)
			}
		}
	})

	t.Run("no mid-token split at head end or tail start", func(t *testing.T) {
		// "alpha beta gamma delta epsilon" (30 bytes) with windowBytes=14:
		// head byte 14 lands inside "gamma", so head backs up to "alpha beta".
		// tailStart = 30-14 = 16 lands inside "gamma", so tail advances to "delta epsilon".
		s := "alpha beta gamma delta epsilon"
		got := WindowWords(s, 14, 100)
		want := [][]string{{"alpha", "beta"}, {"delta", "epsilon"}}
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("WindowWords = %q, want %q", got, want)
		}
	})

	t.Run("disjoint coverage when len is between windowBytes and 2*windowBytes", func(t *testing.T) {
		// "alpha beta infrastructure gamma" (31 bytes), windowBytes=18:
		// byte 18 is inside "infrastructure", so head backs up before it to ["alpha", "beta"].
		// tailStart = max(headEnd=11, 31-18=13) -> 13 is inside "infrastructure", advances to ["gamma"].
		// When len is 25 and windowBytes=18, tailStart = max(headEnd=11, 25-18=7) = 11:
		// byte 10 is ' ', so "infrastructure" is preserved whole in the tail window.
		s := "alpha beta infrastructure"
		got := WindowWords(s, 18, 100)
		want := [][]string{{"alpha", "beta"}, {"infrastructure"}}
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("WindowWords = %q, want %q", got, want)
		}
	})

	t.Run("utf-8 multi-byte rune alignment at both edges", func(t *testing.T) {
		// Each CJK rune is 3 bytes.
		// "abc 東京 midwords 大阪 xyz"
		// "abc " = 4 bytes, "東京" = 6 bytes (4..10), " midwords " = 10 bytes (10..20),
		// "大阪" = 6 bytes (20..26), " xyz" = 4 bytes (26..30). Total = 30 bytes.
		s := "abc 東京 midwords 大阪 xyz"
		// windowBytes = 8: headEnd=8 lands inside 京 (bytes 7..10), backs up to 7 (still word rune 東),
		// backs up past 東 to 4 -> head = ["abc"].
		// tailStart = 30-8 = 22 lands inside 大 (bytes 20..23), advances to 23 (word rune 阪),
		// advances past 阪 to 26 -> tail = ["xyz"].
		got := WindowWords(s, 8, 100)
		want := [][]string{{"abc"}, {"xyz"}}
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("WindowWords(utf-8) = %q, want %q", got, want)
		}
	})

	t.Run("malformed utf-8 bytes at window edges do not panic or loop", func(t *testing.T) {
		s := "one two " + strings.Repeat("\x80", 20) + " three four " + strings.Repeat("\xff", 20) + " five six"
		got := WindowWords(s, 15, 200)
		if len(got) != 2 {
			t.Fatalf("got %d windows (%q), want 2", len(got), got)
		}
		if !reflect.DeepEqual(got[0], []string{"one", "two"}) || !reflect.DeepEqual(got[1], []string{"five", "six"}) {
			t.Fatalf("WindowWords(malformed) = %q", got)
		}
	})

	t.Run("single unbroken word longer than windowBytes", func(t *testing.T) {
		s := strings.Repeat("a", 50) + " beta gamma"
		got := WindowWords(s, 20, 200)
		want := [][]string{{"beta", "gamma"}}
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("WindowWords(giant word) = %q, want %q", got, want)
		}
	})

	t.Run("maxBytes cap prevents reading past limit", func(t *testing.T) {
		s := "headone headtwo " + strings.Repeat("middle ", 30) + "tailone tailtwo " + strings.Repeat("beyond ", 30) + "secretend"
		maxB := strings.Index(s, "beyond")
		wins := WindowWords(s, 40, maxB)
		for _, ws := range wins {
			for _, w := range ws {
				if w == "beyond" || w == "secretend" {
					t.Fatalf("WindowWords read past maxBytes: found %q in %q", w, wins)
				}
			}
		}
	})
}

func TestWindowShinglesNoCrossBoundarySyntheticShingles(t *testing.T) {
	head := "h1 h2 h3 h4 h5 h6"
	middle := strings.Repeat("mid ", 20)
	tail := "t1 t2 t3 t4 t5 t6"
	s := head + " " + middle + tail

	wins := WindowWords(s, len(head)+1, 1000)
	if len(wins) != 2 {
		t.Fatalf("got %d windows (%q), want 2", len(wins), wins)
	}
	got := WindowShingles(wins, 5)

	// Genuine shingles from head and tail must be present.
	headSh := Shingles(wins[0], 5)
	tailSh := Shingles(wins[1], 5)
	if len(headSh) == 0 || len(tailSh) == 0 {
		t.Fatalf("expected non-empty head (%d) and tail (%d) shingles", len(headSh), len(tailSh))
	}
	if len(got) != len(headSh)+len(tailSh) {
		t.Fatalf("got %d shingles, want %d (head %d + tail %d)", len(got), len(headSh)+len(tailSh), len(headSh), len(tailSh))
	}

	// Synthetic shingle bridging last words of head and first words of tail must NOT be present.
	bridge := Shingles([]string{"h4", "h5", "h6", "t1", "t2"}, 5)
	if Jaccard(got, bridge) != 0 {
		t.Fatal("WindowShingles created a synthetic shingle across the head/tail boundary")
	}

	// Non-positive k or empty windows return empty set.
	if len(WindowShingles(wins, 0)) != 0 || len(WindowShingles(nil, 5)) != 0 {
		t.Fatal("invalid k or empty windows produced shingles")
	}
}

func TestWindowWordsBoundsOversizedInput(t *testing.T) {
	huge := strings.Repeat("lorem ipsum dolor ", 1<<20) // ~18 MiB
	start := time.Now()
	wins := WindowWords(huge, DefaultMaxBytes, HardMaxBytes)
	if len(wins) != 2 {
		t.Fatalf("got %d windows, want 2", len(wins))
	}
	for i, ws := range wins {
		if n := len(strings.Join(ws, " ")); n > DefaultMaxBytes {
			t.Fatalf("window %d read %d bytes, bound is %d", i, n, DefaultMaxBytes)
		}
	}
	if d := time.Since(start); d > 2*time.Second {
		t.Fatalf("oversized input took %v", d)
	}
}
