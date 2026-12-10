// Package piiscrub applies deterministic, synchronous PII and contact-shape
// scrubbing to untrusted page text before it enters any model prompt.
//
// It reuses fieldtriage.ContactShape (email and phone shapes, preserving
// company URLs in job postings) and fieldtriage.PersonalShape (email, phone,
// and URL shapes, for form labels and choice options), failing closed on
// invalid UTF-8 or over-limit strings.
package piiscrub

import (
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/bharathvbcr/Vani/internal/decide/fieldtriage"
)

const (
	// MaxLineRunes is the default upper bound on a single line scanned by
	// ContactToken and PersonalToken, matching autofill.MaxDescriptionChars and
	// extension/src/legal.ts MAX_LINE_READ_RUNES. Longer lines fail closed.
	MaxLineRunes = 20_000

	readWindow = fieldtriage.MaxLabelRunes
	readStep   = readWindow / 2
)

// windowed applies shape to s, or to overlapping windows of readWindow runes
// (stepping by readStep) when s is longer than one window. Invalid UTF-8 or
// strings longer than maxRunes fail closed (return true).
func windowed(s string, maxRunes int, shape func(string) bool) bool {
	if !utf8.ValidString(s) {
		return true
	}
	r := []rune(s)
	if len(r) <= readWindow {
		return shape(s)
	}
	if len(r) > maxRunes {
		return true
	}
	for start := 0; ; start += readStep {
		end := min(start+readWindow, len(r))
		if shape(string(r[start:end])) {
			return true
		}
		if end == len(r) {
			return false
		}
	}
}

// ContactToken reports whether s contains an email or phone contact shape
// (fieldtriage.ContactShape), or is invalid UTF-8 or longer than MaxLineRunes.
// Web addresses are not flagged so company URLs inside job postings survive.
func ContactToken(s string) bool {
	return ContactTokenBounded(s, MaxLineRunes)
}

// ContactTokenBounded is ContactToken with an explicit rune ceiling.
func ContactTokenBounded(s string, maxRunes int) bool {
	if maxRunes <= 0 {
		maxRunes = MaxLineRunes
	}
	return windowed(s, maxRunes, fieldtriage.ContactShape)
}

// PersonalToken reports whether s contains a contact shape (email, phone, or
// web address via fieldtriage.PersonalShape), or is invalid UTF-8 or longer
// than MaxLineRunes.
func PersonalToken(s string) bool {
	return windowed(s, MaxLineRunes, fieldtriage.PersonalShape)
}

// Line returns "" if s carries a contact token (email/phone) or cannot be read,
// otherwise s unchanged. Matches autofill's posting company/title scrubbing.
func Line(s string) string {
	if ContactToken(s) {
		return ""
	}
	return s
}

// Lines splits s on "\n", drops every line matching ContactToken, and rejoins
// the surviving lines with "\n". Matches internal/autofill/personal.go posting
// line filtering while preserving company URLs.
func Lines(s string) string {
	return LinesBounded(s, MaxLineRunes)
}

// LinesBounded is Lines with an explicit per-line rune ceiling (for pipelines
// whose posting ceiling exceeds MaxLineRunes, such as draft's 60,000 runes).
func LinesBounded(s string, maxRunes int) string {
	if s == "" {
		return ""
	}
	lines := strings.Split(s, "\n")
	kept := slices.DeleteFunc(lines, func(line string) bool {
		return ContactTokenBounded(line, maxRunes)
	})
	return strings.Join(kept, "\n")
}

// Options returns a new slice with contact-shaped options (email, phone, URL,
// or unreadable via PersonalToken) omitted.
func Options(opts []string) []string {
	if len(opts) == 0 {
		return nil
	}
	out := make([]string, 0, len(opts))
	for _, o := range opts {
		if PersonalToken(o) {
			continue
		}
		out = append(out, o)
	}
	return out
}
