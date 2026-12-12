package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/bharathvbcr/Vani/internal/autofill"
	"github.com/bharathvbcr/Vani/internal/config"
	"github.com/bharathvbcr/Vani/internal/contacts"
	"github.com/bharathvbcr/Vani/internal/jarvisio"
	"github.com/bharathvbcr/Vani/internal/track"
)

// errJarvisUnavailable is wrapped by Jarvis contact load errors so commands
// can map them to jarvisio.CodeUnavailable and fail closed.
var errJarvisUnavailable = errors.New("jarvis contacts unavailable")

// autofillJarvisTimeout bounds all Jarvis contact reads (List + Gets) for one
// run (autofill, draft, suggest, or resume) so a hung jarvis serve cannot push
// a job past its ceiling. Tests replace it.
var autofillJarvisTimeout = 15 * time.Second

// autofillJarvisStore returns the Jarvis contact store when any VANI_JARVIS_*
// environment variable is set. Tests replace it with a fake store.
var autofillJarvisStore = func() (contacts.Store, bool) {
	bin := os.Getenv("VANI_JARVIS_BINARY")
	root := os.Getenv("VANI_JARVIS_ROOT")
	bank := os.Getenv("VANI_JARVIS_BANK")
	if bin == "" && root == "" && bank == "" {
		return nil, false
	}
	return jarvisio.Client{
		Binary:  bin,
		Root:    root,
		Bank:    bank,
		Timeout: 8 * time.Second,
	}, true
}

// loadJarvisContactMap reads all stored Jarvis contact values when Jarvis is
// configured. Returns (nil, nil) when Jarvis is not configured. Fails closed on
// any List or Get error other than a missing key (jarvisio.NotStored). Contact
// values are never logged or included in errors.
func loadJarvisContactMap(ctx context.Context) (map[string]string, error) {
	store, configured := autofillJarvisStore()
	if !configured || store == nil {
		return nil, nil
	}
	jctx, cancel := context.WithTimeout(ctx, autofillJarvisTimeout)
	defer cancel()
	keys, err := store.List(jctx)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", errJarvisUnavailable, err)
	}
	values := make(map[string]string, len(keys))
	for _, key := range keys {
		text, err := store.Get(jctx, key)
		if err != nil {
			if jarvisio.NotStored(err) {
				continue
			}
			return nil, fmt.Errorf("%w: %w", errJarvisUnavailable, err)
		}
		if strings.TrimSpace(text) != "" {
			values[key] = text
		}
	}
	return values, nil
}

// loadJarvisContacts reads stored Jarvis contact values for local PII
// containment when Jarvis is configured. Returns (nil, nil) when Jarvis is not
// configured. Fails closed on any List or Get error other than a missing key
// (jarvisio.NotStored). Contact values are never logged or included in errors.
func loadJarvisContacts(ctx context.Context, caller string) ([]autofill.Answer, error) {
	values, err := loadJarvisContactMap(ctx)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", caller, err)
	}
	if len(values) == 0 {
		return nil, nil
	}
	return autofill.ContactAnswers(values), nil
}

// jarvisOwnerStrings returns deduplicated owner scrub strings extracted from a
// Jarvis contact map in deterministic order. For multi-word name keys, each
// letter word of at least 3 runes is also included so partial name mentions are
// redacted.
func jarvisOwnerStrings(values map[string]string) []string {
	if len(values) == 0 {
		return nil
	}
	keys := make([]string, 0, len(values))
	for k := range values {
		keys = append(keys, k)
	}
	slices.Sort(keys)

	seen := make(map[string]bool, len(keys))
	out := make([]string, 0, len(keys))
	add := func(s string) {
		s = strings.TrimSpace(s)
		if s == "" {
			return
		}
		low := strings.ToLower(s)
		if seen[low] {
			return
		}
		seen[low] = true
		out = append(out, s)
	}
	for _, k := range keys {
		raw := strings.TrimSpace(values[k])
		if raw == "" {
			continue
		}
		add(raw)
		if isJarvisNameKey(k) && utf8.RuneCountInString(raw) <= 60 {
			for _, w := range strings.FieldsFunc(raw, func(r rune) bool { return !unicode.IsLetter(r) }) {
				if utf8.RuneCountInString(w) >= 3 {
					add(w)
				}
			}
		}
	}
	return out
}

func isJarvisNameKey(key string) bool {
	k := strings.ToLower(strings.TrimSpace(key))
	return k == "given_name" || k == "family_name" || k == "full_name" || k == "name" ||
		strings.Contains(k, "_name") || strings.Contains(k, "name_")
}

// loadJarvisOwnerStrings reads stored Jarvis contact values and returns them as
// owner scrub strings. Returns (nil, nil) when Jarvis is not configured; fails
// closed on any read error other than jarvisio.NotStored.
func loadJarvisOwnerStrings(ctx context.Context) ([]string, error) {
	values, err := loadJarvisContactMap(ctx)
	if err != nil {
		return nil, err
	}
	return jarvisOwnerStrings(values), nil
}

// ownerWordTokens normalizes text into space-separated lowercase letter/digit
// tokens for whole-word matching ("Ada" does not match "Adapt").
func ownerWordTokens(s string) string {
	return strings.Join(strings.FieldsFunc(strings.ToLower(s), func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsNumber(r)
	}), " ")
}

// jarvisWordMatcher returns a whole-word predicate for extra owner strings, or
// nil when none are usable (shorter than 3 runes).
func jarvisWordMatcher(extra []string) func(string) bool {
	if len(extra) == 0 {
		return nil
	}
	seen := make(map[string]bool, len(extra))
	var terms []string
	for _, raw := range extra {
		tok := ownerWordTokens(raw)
		if utf8.RuneCountInString(tok) < 3 || seen[tok] {
			continue
		}
		seen[tok] = true
		terms = append(terms, " "+tok+" ")
	}
	if len(terms) == 0 {
		return nil
	}
	return func(s string) bool {
		if strings.TrimSpace(s) == "" {
			return false
		}
		padded := " " + ownerWordTokens(s) + " "
		for _, t := range terms {
			if strings.Contains(padded, t) {
				return true
			}
		}
		return false
	}
}

// combineIdentifyingMatchers returns a predicate matching either a or b, or nil
// when neither predicate is set.
func combineIdentifyingMatchers(a, b func(string) bool) func(string) bool {
	switch {
	case a == nil:
		return b
	case b == nil:
		return a
	default:
		return func(s string) bool { return a(s) || b(s) }
	}
}

// loadIdentifyingMatcher combines owner identifying words from
// identifying-words.txt (when present) with Jarvis contact identifying words
// (when VANI_JARVIS_* is configured). Fails closed with jarvisio.CodeUnavailable
// when Jarvis is configured and unreadable, and with codeConfig when
// identifying-words.txt is unreadable.
func (e *env) loadIdentifyingMatcher(ctx context.Context, cfg config.Config, caller string) (func(string) bool, string, error) {
	words, err := track.LoadWords(track.Dir(cfg, e.stateDir))
	if err != nil {
		return nil, codeConfig, fmt.Errorf("%s: %w", caller, err)
	}
	values, err := loadJarvisContactMap(ctx)
	if err != nil {
		return nil, jarvisio.CodeUnavailable, fmt.Errorf("%s: %w", caller, err)
	}
	ownerMatch := ownerWordsMatcher(words, jarvisOwnerStrings(values)...)
	jarvisMatch := autofill.IdentifyingMatcher(autofill.ContactAnswers(values))
	return combineIdentifyingMatchers(ownerMatch, jarvisMatch), "", nil
}
