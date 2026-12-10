// Package promptframe owns the untrusted-content boundary markers and
// neutralization rules shared across Vani's LLM prompt builders.
//
// It depends only on the Go standard library so low-level packages such as
// internal/decide/llmbackend, internal/decide/fmbackend, and internal/agentcli
// can import it without cycles.
package promptframe

import (
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"
)

const (
	// BeginMarker opens an untrusted-content block in a model prompt.
	BeginMarker = "--- BEGIN UNTRUSTED CONTENT ---"
	// EndMarker closes an untrusted-content block in a model prompt.
	EndMarker = "--- END UNTRUSTED CONTENT ---"
	// MarkerRemoved replaces anything Unmark or UnmarkTags neutralizes.
	MarkerRemoved = "[marker removed]"
)

// markerRE is a frame marker as a reader sees it, once fold has run: two or more
// hyphens, begin or end, "untrusted content", two or more hyphens. It is matched
// on folded text only, so \s here is the one space fold writes.
var markerRE = regexp.MustCompile(`(?i)-{2,}\s*(begin|end)\s+untrusted\s+content\s*-{2,}`)

// foldRune is how a reader (or a model) reads r when it decides whether text is
// a frame marker or boundary tag. keep is false for characters that draw nothing:
// format characters (zero width space and joiners, soft hyphen, BOM, bidi controls,
// tags), combining marks and non-whitespace control characters. Any Unicode space
// or separator is one space, the full-width forms are their ASCII originals, and
// the dash family is a hyphen. Letters are left alone: the regex (?i) does case
// folding, and look-alike letters of other scripts are not folded.
func foldRune(r rune) (out rune, keep bool) {
	switch {
	case unicode.IsSpace(r) || unicode.Is(unicode.Z, r):
		return ' ', true
	case unicode.Is(unicode.Cf, r), unicode.Is(unicode.Mn, r), unicode.Is(unicode.Me, r), unicode.Is(unicode.Cc, r):
		return 0, false
	case r >= 0xFF01 && r <= 0xFF5E:
		return foldDash(r - 0xFEE0), true
	}
	return foldDash(r), true
}

// foldDash maps the dashes and minus signs that draw like a hyphen to '-'.
func foldDash(r rune) rune {
	switch {
	case r >= 0x2010 && r <= 0x2015, r == 0x2212, r == 0xFE58, r == 0xFE63, r == 0xFF0D:
		return '-'
	}
	return r
}

// replaceFolded runs re against a folded view of s and replaces every matched
// span in the original string with MarkerRemoved, preserving non-matching bytes
// verbatim.
func replaceFolded(s string, re *regexp.Regexp) string {
	var folded strings.Builder
	folded.Grow(len(s))
	// For each byte of folded, the original byte range of the rune it came from.
	starts := make([]int, 0, len(s))
	ends := make([]int, 0, len(s))
	for i := 0; i < len(s); {
		r, n := utf8.DecodeRuneInString(s[i:])
		i += n
		f, keep := foldRune(r)
		if !keep {
			continue
		}
		before := folded.Len()
		folded.WriteRune(f)
		for j := before; j < folded.Len(); j++ {
			starts = append(starts, i-n)
			ends = append(ends, i)
		}
	}
	matches := re.FindAllStringIndex(folded.String(), -1)
	if len(matches) == 0 {
		return s
	}
	var out strings.Builder
	last := 0
	for _, m := range matches {
		out.WriteString(s[last:starts[m[0]]])
		out.WriteString(MarkerRemoved)
		last = ends[m[1]-1]
	}
	out.WriteString(s[last:])
	return out.String()
}

// Unmark neutralizes anything in s that could pass for a frame marker
// (BeginMarker or EndMarker): the markers themselves in any case, with any run
// of Unicode spaces, invisible characters, full-width forms or dash variants
// between and around their words. Each match becomes MarkerRemoved. Matching is
// on the folded text but the replaced span is the original one, so everything
// that is not a marker is kept byte for byte.
func Unmark(s string) string {
	return replaceFolded(s, markerRE)
}

// UnmarkTags neutralizes opening, closing, and self-closing XML-like tags for
// each name in tags (for example "page" or "instructions"), including case
// variants, Unicode whitespace, invisible characters, and full-width angle
// brackets or letters. Empty tag names are ignored.
func UnmarkTags(s string, tags ...string) string {
	var escaped []string
	for _, t := range tags {
		t = strings.TrimSpace(t)
		if t == "" {
			continue
		}
		escaped = append(escaped, regexp.QuoteMeta(t))
	}
	if len(escaped) == 0 {
		return s
	}
	re := regexp.MustCompile(`(?i)<\s*/?\s*(?:` + strings.Join(escaped, "|") + `)(?:\s[^>]*)?\s*/?>`)
	return replaceFolded(s, re)
}

// Sanitize neutralizes frame markers and any named XML boundary tags in s.
func Sanitize(s string, tags ...string) string {
	out := Unmark(s)
	if len(tags) > 0 {
		out = UnmarkTags(out, tags...)
	}
	return out
}

// Untrusted wraps untrusted text so callers explicitly neutralize or frame it
// before inserting it into a model prompt.
type Untrusted struct {
	raw string
}

// From wraps untrusted text from a string.
func From(s string) Untrusted { return Untrusted{raw: s} }

// FromBytes wraps untrusted text from a byte slice.
func FromBytes(b []byte) Untrusted { return Untrusted{raw: string(b)} }

// Unmarked returns the text with frame markers neutralized.
func (u Untrusted) Unmarked() string { return Unmark(u.raw) }

// Sanitized returns the text with frame markers and any named XML tags neutralized.
func (u Untrusted) Sanitized(tags ...string) string { return Sanitize(u.raw, tags...) }

// Framed wraps the unmarked text between BeginMarker and EndMarker.
func (u Untrusted) Framed() string {
	return BeginMarker + "\n" + Unmark(u.raw) + "\n" + EndMarker
}

// FramedWithTags wraps the sanitized text between BeginMarker and EndMarker,
// neutralizing both frame markers and the named XML tags.
func (u Untrusted) FramedWithTags(tags ...string) string {
	return BeginMarker + "\n" + Sanitize(u.raw, tags...) + "\n" + EndMarker
}

// Frame neutralizes frame markers in untrusted and wraps it between BeginMarker
// and EndMarker.
func Frame(untrusted string) string {
	return From(untrusted).Framed()
}

// FrameBytes neutralizes frame markers in untrusted and wraps it between
// BeginMarker and EndMarker.
func FrameBytes(untrusted []byte) string {
	return FromBytes(untrusted).Framed()
}

// FrameSanitized neutralizes frame markers and the named XML tags in untrusted
// and wraps it between BeginMarker and EndMarker.
func FrameSanitized(untrusted string, tags ...string) string {
	return From(untrusted).FramedWithTags(tags...)
}
