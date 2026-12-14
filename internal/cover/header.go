package cover

import (
	"encoding/json"
	"errors"
	"io"
	"os"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/bharathvbcr/Vani/internal/atomicfile"
)

// maxHeaderFile is how much of a base selection file is read for the
// letterhead. A larger file is not stamped.
const maxHeaderFile = 1 << 20

// maxBankFile caps the bank read for a named header; it matches
// kbsync.MaxBankBytes, the size the bank loader accepts.
const maxBankFile = 8 << 20

const (
	minScrubNameTokenRunes = 3
	maxScrubNameTokenRunes = 300
)

// preferredHeaderKeys is the order a header object is stamped in. Other keys
// follow, sorted, so two reads of the same file draw the same lines.
var preferredHeaderKeys = []string{"name", "email", "phone", "location", "url", "website", "links", "contact_lines"}

// LetterheadLines reads the base selection's header. A named header is looked
// up in the bank file. The lines are for the PDF only. A missing, unreadable,
// or oversized file returns no lines: the letter is still drawn, without a
// letterhead. The error is nil in every case, and nothing here is logged.
func LetterheadLines(basePath, bankPath string) []string {
	lines, _ := LetterheadLinesStrict(basePath, bankPath)
	return lines
}

// LetterheadLinesStrict reads the base selection's header like LetterheadLines,
// but returns an error when a configured base selection or referenced named
// header bank cannot be read or parsed. An empty basePath returns nil, nil.
func LetterheadLinesStrict(basePath, bankPath string) ([]string, error) {
	v, err := readHeaderValueStrict(basePath, bankPath)
	if err != nil || v == nil {
		return nil, err
	}
	return stringsOf(v), nil
}

// LetterheadScrubTermsStrict reads the base selection's header strictly like
// LetterheadLinesStrict and returns both the full header strings and standalone
// alphanumeric name tokens (3..300 runes) from name keys for privacy scrubbing.
// Non-name fields (such as location) are not split into individual words.
// An empty basePath returns nil, nil.
func LetterheadScrubTermsStrict(basePath, bankPath string) ([]string, error) {
	v, err := readHeaderValueStrict(basePath, bankPath)
	if err != nil || v == nil {
		return nil, err
	}
	seen := map[string]bool{}
	var out []string
	add := func(s string) {
		key := strings.ToLower(s)
		if s == "" || seen[key] {
			return
		}
		seen[key] = true
		out = append(out, s)
	}
	var walk func(val any, inName bool)
	walk = func(val any, inName bool) {
		switch x := val.(type) {
		case string:
			s := strings.TrimSpace(x)
			if s == "" {
				return
			}
			add(s)
			if inName {
				for _, tok := range strings.FieldsFunc(s, func(r rune) bool {
					return !unicode.IsLetter(r) && !unicode.IsNumber(r)
				}) {
					n := utf8.RuneCountInString(tok)
					if n >= minScrubNameTokenRunes && n <= maxScrubNameTokenRunes {
						add(tok)
					}
				}
			}
		case []any:
			for _, e := range x {
				walk(e, inName)
			}
		case map[string]any:
			for _, k := range orderedHeaderKeys(x) {
				walk(x[k], inName || isLetterheadNameKey(k))
			}
		}
	}
	walk(v, false)
	return out, nil
}

func isLetterheadNameKey(key string) bool {
	return strings.Contains(strings.ToLower(key), "name")
}

func readHeaderValueStrict(basePath, bankPath string) (any, error) {
	if strings.TrimSpace(basePath) == "" {
		return nil, nil
	}
	raw, ok := readRegular(basePath, maxHeaderFile)
	if !ok {
		return nil, errors.New("letterhead: base selection could not be read")
	}
	var top map[string]json.RawMessage
	if json.Unmarshal(raw, &top) != nil {
		return nil, errors.New("letterhead: base selection is not valid JSON")
	}
	header, ok := top["header"]
	if !ok {
		return nil, nil
	}
	var name string
	if json.Unmarshal(header, &name) == nil {
		name = strings.TrimSpace(name)
		if name == "" {
			return nil, nil
		}
		if strings.TrimSpace(bankPath) == "" {
			return nil, errors.New("letterhead: named header requires bank path")
		}
		bank, bok := readRegular(bankPath, maxBankFile)
		if !bok {
			return nil, errors.New("letterhead: bank file could not be read")
		}
		var headers struct {
			Headers map[string]json.RawMessage `json:"headers"`
		}
		if json.Unmarshal(bank, &headers) != nil {
			return nil, errors.New("letterhead: bank file is not valid JSON")
		}
		header = headers.Headers[name]
		if len(header) == 0 {
			return nil, nil
		}
	}
	var v any
	if json.Unmarshal(header, &v) != nil {
		return nil, errors.New("letterhead: header value is not valid JSON")
	}
	return v, nil
}

func readRegular(path string, limit int64) ([]byte, bool) {
	fi, err := os.Lstat(path)
	if err != nil || !fi.Mode().IsRegular() || fi.Size() > limit {
		return nil, false
	}
	f, err := atomicfile.Open(path)
	if err != nil {
		return nil, false
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err != nil || int64(len(b)) > limit {
		return nil, false
	}
	return b, true
}

func stringsOf(v any) []string {
	switch x := v.(type) {
	case string:
		s := strings.TrimSpace(x)
		if s == "" {
			return nil
		}
		return []string{s}
	case []any:
		var out []string
		for _, e := range x {
			out = append(out, stringsOf(e)...)
		}
		return out
	case map[string]any:
		var out []string
		for _, k := range orderedHeaderKeys(x) {
			out = append(out, stringsOf(x[k])...)
		}
		return out
	default:
		return nil
	}
}

func orderedHeaderKeys(x map[string]any) []string {
	seen := map[string]bool{}
	var ordered []string
	for _, k := range preferredHeaderKeys {
		if _, ok := x[k]; ok {
			ordered = append(ordered, k)
			seen[k] = true
		}
	}
	var rest []string
	for k := range x {
		if !seen[k] {
			rest = append(rest, k)
		}
	}
	slices.Sort(rest)
	return append(ordered, rest...)
}

// CodeOf is the Code of an *Error in err's chain, or "".
func CodeOf(err error) string {
	var ce *Error
	if errors.As(err, &ce) {
		return ce.Code
	}
	return ""
}
