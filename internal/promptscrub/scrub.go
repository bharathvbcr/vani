// Package promptscrub scrubs untrusted page text before it enters an outbound
// LLM prompt: it drops or blanks email- and phone-shaped contact details
// (fieldtriage.ContactShape, preserving company URLs) and redacts configured
// owner header strings loaded from the knowledge-base bank.
package promptscrub

import (
	"encoding/json"
	"io"
	"os"
	"regexp"
	"sort"
	"strings"
	"unicode/utf8"

	"github.com/bharathvbcr/Vani/internal/atomicfile"
	"github.com/bharathvbcr/Vani/internal/decide/fieldtriage"
)

const (
	// redactionMask replaces matched owner header strings in untrusted text.
	redactionMask = "[redacted]"

	// Bounds for owner header string matching (matching rkbresume/scrub.go).
	minHeaderRunes = 3
	maxHeaderRunes = 300
	maxHeaderItems = 64

	// MaxScanRunes caps the length of a single string scanned in overlapping
	// windows by HasContact; longer text fails closed.
	MaxScanRunes = 120_000

	// maxBankHeaderBytes caps bank.json reads when extracting owner headers.
	maxBankHeaderBytes = 8 << 20

	readWindow = fieldtriage.MaxLabelRunes
	readStep   = readWindow / 2
)

// HasContact reports whether s contains an email- or phone-shaped contact
// detail (fieldtriage.ContactShape, which preserves company URLs). Long strings
// are scanned in overlapping windows of fieldtriage.MaxLabelRunes so ordinary
// paragraphs are not dropped for length alone. Invalid UTF-8 or text longer
// than MaxScanRunes fails closed (returns true).
func HasContact(s string) bool {
	if !utf8.ValidString(s) {
		return true
	}
	if utf8.RuneCountInString(s) <= readWindow {
		return fieldtriage.ContactShape(s)
	}
	r := []rune(s)
	if len(r) > MaxScanRunes {
		return true
	}
	for start := 0; ; start += readStep {
		end := min(start+readWindow, len(r))
		if fieldtriage.ContactShape(string(r[start:end])) {
			return true
		}
		if end == len(r) {
			return false
		}
	}
}

// FilterLines drops every line of s that matches HasContact, preserving
// surviving lines and trailing newline semantics. Returns "" when no non-empty
// lines remain.
func FilterLines(s string) string {
	return Scrubber{}.Posting(s)
}

// Scrubber filters contact-shaped text and redacts configured owner header
// strings. Its zero value filters contact shapes and redacts no header strings.
type Scrubber struct {
	re *regexp.Regexp
}

// New compiles a Scrubber that redacts any of headerStrings (case-insensitive,
// longest match first), in addition to contact-shape filtering.
func New(headerStrings []string) Scrubber {
	seen := map[string]bool{}
	var keep []string
	for _, s := range headerStrings {
		s = strings.TrimSpace(s)
		key := strings.ToLower(s)
		if n := utf8.RuneCountInString(s); n < minHeaderRunes || n > maxHeaderRunes || seen[key] {
			continue
		}
		seen[key] = true
		keep = append(keep, s)
	}
	if len(keep) == 0 {
		return Scrubber{}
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
	return Scrubber{re: regexp.MustCompile(`(?i)` + strings.Join(parts, "|"))}
}

// Redact returns s with every configured owner header string replaced by
// redactionMask.
func (sc Scrubber) Redact(s string) string {
	if sc.re == nil || s == "" {
		return s
	}
	return sc.re.ReplaceAllLiteralString(s, redactionMask)
}

// Field scrubs a single untrusted field string (company, title, question, field
// label, or choice option): strings with contact shapes are blanked, and owner
// header strings are redacted (blanked if the entire trimmed string was a
// header value).
func (sc Scrubber) Field(s string) string {
	if s == "" {
		return ""
	}
	if HasContact(s) {
		return ""
	}
	cleaned := sc.Redact(s)
	if strings.TrimSpace(cleaned) == redactionMask {
		return ""
	}
	return cleaned
}

// Posting scrubs untrusted multi-line posting text: lines matching HasContact
// are dropped, and surviving lines have configured owner header strings
// redacted. Returns "" if no non-empty lines remain.
func (sc Scrubber) Posting(s string) string {
	if s == "" {
		return ""
	}
	lines := strings.Split(s, "\n")
	out := make([]string, 0, len(lines))
	for _, line := range lines {
		if HasContact(line) {
			continue
		}
		out = append(out, sc.Redact(line))
	}
	joined := strings.Join(out, "\n")
	if strings.TrimSpace(joined) == "" {
		return ""
	}
	return joined
}

// BankHeaderStrings reads all non-empty string leaves from the top-level
// "headers" object of a knowledge-base bank.json file so callers can redact the
// owner's name and contact details from untrusted page text. Returns nil on
// empty path, missing/unreadable/oversized file, or malformed JSON.
func BankHeaderStrings(bankPath string) []string {
	if strings.TrimSpace(bankPath) == "" {
		return nil
	}
	fi, err := os.Lstat(bankPath)
	if err != nil || !fi.Mode().IsRegular() || fi.Size() > maxBankHeaderBytes {
		return nil
	}
	f, err := atomicfile.Open(bankPath)
	if err != nil {
		return nil
	}
	defer f.Close()
	raw, err := io.ReadAll(io.LimitReader(f, maxBankHeaderBytes+1))
	if err != nil || len(raw) > maxBankHeaderBytes {
		return nil
	}
	var top struct {
		Headers map[string]json.RawMessage `json:"headers"`
	}
	if json.Unmarshal(raw, &top) != nil || len(top.Headers) == 0 {
		return nil
	}
	keys := make([]string, 0, len(top.Headers))
	for k := range top.Headers {
		keys = append(keys, k)
	}
	sort.Strings(keys)

	var out []string
	var walk func(v any)
	walk = func(v any) {
		switch x := v.(type) {
		case string:
			if s := strings.TrimSpace(x); s != "" {
				out = append(out, s)
			}
		case []any:
			for _, e := range x {
				walk(e)
			}
		case map[string]any:
			ks := make([]string, 0, len(x))
			for k := range x {
				ks = append(ks, k)
			}
			sort.Strings(ks)
			for _, k := range ks {
				walk(x[k])
			}
		}
	}
	for _, k := range keys {
		var v any
		if json.Unmarshal(top.Headers[k], &v) == nil {
			walk(v)
		}
	}
	return out
}
