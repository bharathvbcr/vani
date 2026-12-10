package draft

import (
	"encoding/json"
	"io"
	"regexp"
	"slices"
	"sort"
	"strings"
	"unicode/utf8"

	"github.com/bharathvbcr/Vani/internal/atomicfile"
	"github.com/bharathvbcr/Vani/internal/decide/fieldtriage"
	"github.com/bharathvbcr/Vani/internal/kbsync"
)

// Window bounds for scanning untrusted posting text, matching
// internal/autofill/personal.go: windows of fieldtriage.MaxLabelRunes that
// overlap by half, capped at MaxPostingRunes. Text that is not valid UTF-8 or
// exceeds the bound fails closed.
const (
	sanitizeWindow = fieldtriage.MaxLabelRunes
	sanitizeStep   = sanitizeWindow / 2

	minHeaderRunes = 3
	maxHeaderRunes = 300
	maxHeaderItems = 64
)

// Sanitizer screens untrusted job-posting fields, questions, and choice options
// before they enter a model prompt. A nil or zero-value Sanitizer still
// enforces windowed fieldtriage.ContactShape, fieldtriage.PersonalShape, UTF-8
// validity, and window bounds.
type Sanitizer struct {
	ownerMatch func(string) bool
	headerRE   *regexp.Regexp
}

// NewSanitizer builds a Sanitizer from an optional owner-words predicate
// (typically backed by track.LoadWords(...).OwnerOnly()) and optional bank
// header strings (BankHeaderStrings).
func NewSanitizer(ownerMatch func(string) bool, headerStrings []string) *Sanitizer {
	return &Sanitizer{
		ownerMatch: ownerMatch,
		headerRE:   compileHeaderRE(headerStrings),
	}
}

func compileHeaderRE(strs []string) *regexp.Regexp {
	seen := map[string]bool{}
	var keep []string
	for _, s := range strs {
		s = strings.TrimSpace(s)
		if !utf8.ValidString(s) {
			continue
		}
		if n := utf8.RuneCountInString(s); n < minHeaderRunes || n > maxHeaderRunes || seen[s] {
			continue
		}
		seen[s] = true
		keep = append(keep, s)
	}
	if len(keep) == 0 {
		return nil
	}
	sort.Slice(keep, func(i, j int) bool {
		if len(keep[i]) != len(keep[j]) {
			return len(keep[i]) > len(keep[j])
		}
		return keep[i] < keep[j]
	})
	if len(keep) > maxHeaderItems {
		keep = keep[:maxHeaderItems]
	}
	parts := make([]string, len(keep))
	for i, s := range keep {
		parts[i] = regexp.QuoteMeta(s)
	}
	return regexp.MustCompile(`(?i)` + strings.Join(parts, "|"))
}

// windowedShape applies shape across s in overlapping windows of sanitizeWindow
// runes (step sanitizeStep). Invalid UTF-8 or text exceeding maxRunes fails
// closed (returns true).
func windowedShape(s string, maxRunes int, shape func(string) bool) bool {
	if !utf8.ValidString(s) {
		return true
	}
	if len(s) > maxRunes*utf8.UTFMax {
		return true
	}
	r := []rune(s)
	if len(r) > maxRunes {
		return true
	}
	if len(r) <= sanitizeWindow {
		return shape(s)
	}
	for start := 0; ; start += sanitizeStep {
		end := min(start+sanitizeWindow, len(r))
		if shape(string(r[start:end])) {
			return true
		}
		if end == len(r) {
			return false
		}
	}
}

func (s *Sanitizer) matchesOwnerOrHeader(text string) bool {
	if s == nil || text == "" {
		return false
	}
	if s.ownerMatch != nil && s.ownerMatch(text) {
		return true
	}
	if s.headerRE != nil && s.headerRE.MatchString(text) {
		return true
	}
	return false
}

// LeaksJobText reports whether a job company, title, or posting line carries a
// contact shape (email or phone, preserving company URLs), an owner identifying
// word, a bank header string, invalid UTF-8, or exceeds MaxPostingRunes.
func (s *Sanitizer) LeaksJobText(text string) bool {
	if windowedShape(text, MaxPostingRunes, fieldtriage.ContactShape) {
		return true
	}
	return s.matchesOwnerOrHeader(text)
}

// LeaksQuestion reports whether a question label carries a personal contact
// shape (email, URL, or phone), an owner identifying word, a bank header
// string, invalid UTF-8, or exceeds fieldtriage.MaxLabelRunes.
func (s *Sanitizer) LeaksQuestion(text string) bool {
	if !utf8.ValidString(text) || utf8.RuneCountInString(text) > fieldtriage.MaxLabelRunes {
		return true
	}
	if fieldtriage.PersonalShape(text) {
		return true
	}
	return s.matchesOwnerOrHeader(text)
}

// LeaksOption reports whether a choice option carries a personal contact shape
// (email, URL, or phone), an owner identifying word, a bank header string,
// invalid UTF-8, or exceeds fieldtriage.MaxLabelRunes.
func (s *Sanitizer) LeaksOption(text string) bool {
	return s.LeaksQuestion(text)
}

var sanitizeLineEnds = strings.NewReplacer("\r\n", "\n", "\r", "\n")

// SanitizeJob blanks leaking Company and Title fields and drops every leaking
// line from Description.
func (s *Sanitizer) SanitizeJob(j Job) Job {
	if s.LeaksJobText(j.Company) {
		j.Company = ""
	}
	if s.LeaksJobText(j.Title) {
		j.Title = ""
	}
	if j.Description != "" {
		lines := strings.Split(sanitizeLineEnds.Replace(j.Description), "\n")
		lines = slices.DeleteFunc(lines, s.LeaksJobText)
		j.Description = strings.Join(lines, "\n")
	}
	return j
}

// BankHeaderStrings reads optional header strings (name, contact details, etc.)
// from an rkb bank.json file for scrubbing only; they are never sent anywhere.
// Generic "headline" values (such as "Software Engineer") are skipped so they
// do not blank ordinary job titles or posting lines. Missing or unreadable
// files return nil.
func BankHeaderStrings(bankPath string) []string {
	if bankPath == "" {
		return nil
	}
	f, err := atomicfile.Open(bankPath)
	if err != nil {
		return nil
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, kbsync.MaxBankBytes+1))
	if err != nil || len(data) > kbsync.MaxBankBytes {
		return nil
	}
	var top struct {
		Headers map[string]json.RawMessage `json:"headers"`
	}
	if json.Unmarshal(data, &top) != nil || len(top.Headers) == 0 {
		return nil
	}
	var out []string
	var walk func(key string, v any)
	walk = func(key string, v any) {
		if strings.EqualFold(key, "headline") {
			return
		}
		switch x := v.(type) {
		case string:
			out = append(out, x)
		case []any:
			for _, e := range x {
				walk("", e)
			}
		case map[string]any:
			for k, e := range x {
				walk(k, e)
			}
		}
	}
	for _, raw := range top.Headers {
		var v any
		if json.Unmarshal(raw, &v) == nil {
			walk("", v)
		}
	}
	return out
}
