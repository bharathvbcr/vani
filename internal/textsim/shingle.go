// Package textsim measures how much two texts overlap: word tokens, k-word
// shingles and the Jaccard index of their sets. It is stdlib only and bounds
// every input, because the text it reads is untrusted posting content.
//
// A similarity here is a measurement for an engine rule or an annotation to
// read. It never opens, follows or executes anything in the text.
package textsim

import (
	"strings"
	"unicode"
	"unicode/utf8"
)

const (
	// DefaultMaxBytes is how much of a description the pipeline compares.
	DefaultMaxBytes = 4096
	// HardMaxBytes caps any caller's bound, so one careless argument cannot
	// make a comparison read megabytes.
	HardMaxBytes = 1 << 20
)

// Set is a set of hashed tokens or shingles. The hash is 64-bit FNV-1a, so a
// false match needs a collision among the few hundred elements one bounded
// text holds.
type Set map[uint64]struct{}

func isWordRune(r rune) bool {
	return unicode.IsLetter(r) || unicode.IsDigit(r)
}

func tokenize(s string) []string {
	return strings.FieldsFunc(strings.ToLower(s), func(r rune) bool {
		return !isWordRune(r)
	})
}

// Words lowercases s and splits it into runs of letters and digits, reading at
// most maxBytes of s (cut back to a rune boundary; maxBytes over HardMaxBytes
// is HardMaxBytes). A maxBytes of zero or less reads nothing. Bytes that are
// not valid UTF-8 separate words.
func Words(s string, maxBytes int) []string {
	if maxBytes <= 0 || s == "" {
		return nil
	}
	maxBytes = min(maxBytes, HardMaxBytes)
	if len(s) > maxBytes {
		for maxBytes > 0 && !utf8.RuneStart(s[maxBytes]) {
			maxBytes--
		}
		s = s[:maxBytes]
	}
	return tokenize(s)
}

// WindowWords bounds s to at most maxBytes (capped at HardMaxBytes, cut back
// to a UTF-8 rune boundary) and splits it into word windows of at most
// windowBytes each. When the bounded text fits within windowBytes, it returns
// a single window matching Words(s, windowBytes). When it is longer, it
// returns up to two disjoint UTF-8-aligned windows (head and tail) trimmed so
// words are not split mid-token at the interior window edges.
func WindowWords(s string, windowBytes, maxBytes int) [][]string {
	if windowBytes <= 0 || maxBytes <= 0 || s == "" {
		return nil
	}
	maxBytes = min(maxBytes, HardMaxBytes)
	windowBytes = min(windowBytes, maxBytes)
	if len(s) > maxBytes {
		end := maxBytes
		for end > 0 && !utf8.RuneStart(s[end]) {
			end--
		}
		s = s[:end]
	}
	if len(s) <= windowBytes {
		if ws := tokenize(s); len(ws) > 0 {
			return [][]string{ws}
		}
		return nil
	}

	// Head window: [0, headEnd), aligned backward to a UTF-8 rune boundary
	// and trimmed back if it cuts through the middle of a word.
	headEnd := windowBytes
	for headEnd > 0 && !utf8.RuneStart(s[headEnd]) {
		headEnd--
	}
	if headEnd < len(s) {
		if next, _ := utf8.DecodeRuneInString(s[headEnd:]); isWordRune(next) {
			for headEnd > 0 {
				prev, size := utf8.DecodeLastRuneInString(s[:headEnd])
				if !isWordRune(prev) {
					break
				}
				headEnd -= size
			}
		}
	}

	// Tail window: [tailStart, len(s)), disjoint from head, at most
	// windowBytes, aligned forward to a UTF-8 rune boundary and trimmed
	// forward if it starts in the middle of a word.
	tailStart := max(headEnd, len(s)-windowBytes)
	for tailStart < len(s) && !utf8.RuneStart(s[tailStart]) {
		tailStart++
	}
	if tailStart > 0 && tailStart < len(s) {
		if prev, _ := utf8.DecodeLastRuneInString(s[:tailStart]); isWordRune(prev) {
			for tailStart < len(s) {
				cur, size := utf8.DecodeRuneInString(s[tailStart:])
				if !isWordRune(cur) {
					break
				}
				tailStart += size
			}
		}
	}

	var out [][]string
	if headEnd > 0 {
		if ws := tokenize(s[:headEnd]); len(ws) > 0 {
			out = append(out, ws)
		}
	}
	if tailStart < len(s) {
		if ws := tokenize(s[tailStart:]); len(ws) > 0 {
			out = append(out, ws)
		}
	}
	return out
}

const (
	fnvOffset = 14695981039346656037
	fnvPrime  = 1099511628211
)

func hashWords(ws []string) uint64 {
	h := uint64(fnvOffset)
	for _, w := range ws {
		for i := 0; i < len(w); i++ {
			h = (h ^ uint64(w[i])) * fnvPrime
		}
		h = (h ^ 0xff) * fnvPrime // a byte no UTF-8 word holds, so ["ab","c"] and ["a","bc"] differ
	}
	return h
}

// TokenSet is the set of distinct words.
func TokenSet(words []string) Set {
	out := make(Set, len(words))
	for _, w := range words {
		out[hashWords([]string{w})] = struct{}{}
	}
	return out
}

// Shingles is the set of every run of k consecutive words. A text of fewer
// than k words, or a k below one, has none: there is nothing to compare, which
// is not the same as nothing in common.
func Shingles(words []string, k int) Set {
	if k < 1 || len(words) < k {
		return Set{}
	}
	out := make(Set, len(words)-k+1)
	for i := 0; i+k <= len(words); i++ {
		out[hashWords(words[i:i+k])] = struct{}{}
	}
	return out
}

// WindowShingles computes k-word shingles independently for each window in
// windows so synthetic shingles never bridge across window boundaries, then
// merges the hashed sets.
func WindowShingles(windows [][]string, k int) Set {
	if k < 1 || len(windows) == 0 {
		return Set{}
	}
	total := 0
	for _, ws := range windows {
		if len(ws) >= k {
			total += len(ws) - k + 1
		}
	}
	if total == 0 {
		return Set{}
	}
	out := make(Set, total)
	for _, ws := range windows {
		for i := 0; i+k <= len(ws); i++ {
			out[hashWords(ws[i:i+k])] = struct{}{}
		}
	}
	return out
}
