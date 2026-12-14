package rkbresume

import (
	"fmt"
	"regexp"
	"sort"
	"strings"
	"unicode/utf8"

	"github.com/bharathvbcr/Vani/internal/decide/llmbackend"
)

// The owner's header (name, contact lines) is rkb's own: it goes from the bank
// into the page and nowhere else. rkb's messages are forwarded, clipped, to the
// model on a retry and to the caller in an error, so a message that quoted a
// header value would carry it out. ownerScrub is the last gate on that path.
//
// It is two passes. llmbackend's Scrubber redacts contact shapes and every owner
// term (whole header lines and the name's own words) where it stands as a word.
// Then every whole header line is masked again wherever it occurs, even glued to
// other letters: rkb's messages quote text without spaces around it, and the
// word-edge pass deliberately leaves an owner term glued to letters alone.
const (
	headerMask = "[header]"
	// A value shorter than this is left alone: replacing "US" would mangle
	// ordinary words and does not identify anyone.
	minScrubRunes = 3
	maxScrubRunes = 300
	// maxGluedLines bounds the glued pass. Past it the build fails closed
	// instead of masking only the first lines.
	maxGluedLines = 2000
)

// gluedScrubber's zero value replaces nothing.
type gluedScrubber struct{ re *regexp.Regexp }

// newGluedScrubber matches any of lines, longest first, ignoring case. It fails
// when there are more than maxGluedLines usable lines.
func newGluedScrubber(lines []string) (gluedScrubber, error) {
	seen := map[string]bool{}
	var keep []string
	for _, s := range lines {
		s = strings.TrimSpace(s)
		key := strings.ToLower(s)
		if n := utf8.RuneCountInString(s); n < minScrubRunes || n > maxScrubRunes || seen[key] {
			continue
		}
		seen[key] = true
		keep = append(keep, s)
	}
	if len(keep) > maxGluedLines {
		return gluedScrubber{}, fmt.Errorf("%d owner strings to scrub, more than %d", len(keep), maxGluedLines)
	}
	if len(keep) == 0 {
		return gluedScrubber{}, nil
	}
	sort.Slice(keep, func(i, j int) bool {
		if len(keep[i]) != len(keep[j]) {
			return len(keep[i]) > len(keep[j])
		}
		return keep[i] < keep[j]
	})
	parts := make([]string, len(keep))
	for i, s := range keep {
		parts[i] = regexp.QuoteMeta(s)
	}
	return gluedScrubber{re: regexp.MustCompile(`(?i)` + strings.Join(parts, "|"))}, nil
}

// clean returns s with every header line replaced by headerMask.
func (g gluedScrubber) clean(s string) string {
	if g.re == nil || s == "" {
		return s
	}
	return g.re.ReplaceAllLiteralString(s, headerMask)
}

// ownerScrub cleans text that came from rkb or from the owner's instruction.
// Its zero value replaces nothing.
type ownerScrub struct {
	words *llmbackend.Scrubber
	glued gluedScrubber
}

// Scrub returns s with contact shapes, owner terms and glued header lines masked.
func (o ownerScrub) Scrub(s string) string {
	return o.glued.clean(o.words.Scrub(s))
}
