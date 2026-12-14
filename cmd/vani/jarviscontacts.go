package main

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/bharathvbcr/Vani/internal/autofill"
	"github.com/bharathvbcr/Vani/internal/config"
	"github.com/bharathvbcr/Vani/internal/contacts"
	"github.com/bharathvbcr/Vani/internal/decide/llmbackend"
	"github.com/bharathvbcr/Vani/internal/jarvisio"
	"github.com/bharathvbcr/Vani/internal/track"
)

const (
	minJarvisScrubRunes = 3
	maxJarvisScrubRunes = 300
)

// autofillJarvisTimeout bounds all Jarvis contact reads (List + Gets) for one
// run (autofill, draft, suggest or resume) so a hung jarvis serve cannot push a
// job past its ceiling. Tests replace it.
var autofillJarvisTimeout = 15 * time.Second

// jarvisClientConfigured reports whether a jarvisio.Client has any path set.
func jarvisClientConfigured(c jarvisio.Client) bool {
	return c.Binary != "" || c.Root != "" || c.Bank != ""
}

// jarvisStoreConfigured reports whether cat represents a configured Jarvis
// store. A nil store or an unconfigured jarvisio.Client (all paths empty) is
// treated as absent; any partially or fully populated Client (or non-Client
// test double) is treated as configured and must fail closed on read errors.
func jarvisStoreConfigured(cat contacts.Store) bool {
	switch c := cat.(type) {
	case nil:
		return false
	case jarvisio.Client:
		return jarvisClientConfigured(c)
	case *jarvisio.Client:
		return c != nil && jarvisClientConfigured(*c)
	default:
		return true
	}
}

// autofillJarvisStore returns the Jarvis contact store when any VANI_JARVIS_*
// environment variable is set. Tests replace it with a fake store.
var autofillJarvisStore = func() (contacts.Store, bool) {
	c := jarvisFromEnv()
	if !jarvisClientConfigured(c) {
		return nil, false
	}
	return c, true
}

// loadJarvisContactMap reads stored Jarvis contact values for local PII
// containment and scrubbing when Jarvis is configured. Returns (nil, nil) when
// Jarvis is not configured. Fails closed on any List or Get error other than a
// missing key (jarvisio.NotStored). Contact values are never logged or included
// in errors.
func loadJarvisContactMap(ctx context.Context) (map[string]string, error) {
	store, configured := autofillJarvisStore()
	if !configured || store == nil {
		return nil, nil
	}
	jctx, cancel := context.WithTimeout(ctx, autofillJarvisTimeout)
	defer cancel()
	keys, err := store.List(jctx)
	if err != nil {
		return nil, fmt.Errorf("jarvis contacts unavailable: %w", err)
	}
	values := make(map[string]string, len(keys))
	for _, key := range keys {
		text, err := store.Get(jctx, key)
		if err != nil {
			if jarvisio.NotStored(err) {
				continue
			}
			return nil, fmt.Errorf("jarvis contacts unavailable: %w", err)
		}
		values[key] = text
	}
	return values, nil
}

// loadJarvisContacts reads stored Jarvis contact values as autofill answers
// for local PII containment (loadJarvisContactMap); caller prefixes the error.
func loadJarvisContacts(ctx context.Context, caller string) ([]autofill.Answer, error) {
	values, err := loadJarvisContactMap(ctx)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", caller, err)
	}
	return autofill.ContactAnswers(values), nil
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
	jarvisValues, err := loadJarvisContactMap(ctx)
	if err != nil {
		return nil, jarvisio.CodeUnavailable, fmt.Errorf("%s: %w", caller, err)
	}
	return identifyingMatcher(words, jarvisValues), "", nil
}

// identifyingMatcherFor is loadIdentifyingMatcher over Jarvis values the caller
// already read, so one command reads Jarvis once.
func (e *env) identifyingMatcherFor(cfg config.Config, caller string, jarvisValues map[string]string) (func(string) bool, string, error) {
	words, err := track.LoadWords(track.Dir(cfg, e.stateDir))
	if err != nil {
		return nil, codeConfig, fmt.Errorf("%s: %w", caller, err)
	}
	return identifyingMatcher(words, jarvisValues), "", nil
}

// identifyingMatcher matches the owner's words (identifying-words.txt), the
// Jarvis values as autofill reads them, and the Jarvis owner strings
// (jarvisContactStrings: values, name parts, profile URLs without their scheme)
// as the transport scrubber reads them, so a field is held back on whatever the
// scrubber would redact.
func identifyingMatcher(words track.Words, jarvisValues map[string]string) func(string) bool {
	m := combineIdentifyingMatchers(ownerWordsMatcher(words), autofill.IdentifyingMatcher(autofill.ContactAnswers(jarvisValues)))
	if strs := jarvisContactStrings(jarvisValues); len(strs) > 0 {
		m = combineIdentifyingMatchers(m, llmbackend.NewScrubber(strs).MatchesOwner)
	}
	return m
}

// jarvisContactStrings extracts deterministic, deduplicated owner scrubbing
// strings from a Jarvis key->value map: each non-empty value, the combined
// given+family name when both are present, scheme/www-stripped profile URL
// forms, and individual name tokens of at least 3 runes.
func jarvisContactStrings(values map[string]string) []string {
	if len(values) == 0 {
		return nil
	}
	keys := make([]string, 0, len(values))
	for k := range values {
		keys = append(keys, k)
	}
	slices.Sort(keys)

	seen := map[string]bool{}
	var out []string
	add := func(raw string) {
		s := strings.TrimSpace(raw)
		n := utf8.RuneCountInString(s)
		if n < minJarvisScrubRunes || n > maxJarvisScrubRunes {
			return
		}
		key := strings.ToLower(s)
		if seen[key] {
			return
		}
		seen[key] = true
		out = append(out, s)
	}

	given := strings.TrimSpace(values["given_name"])
	family := strings.TrimSpace(values["family_name"])
	if given != "" && family != "" {
		add(given + " " + family)
	}

	for _, k := range keys {
		v := strings.TrimSpace(values[k])
		if v == "" {
			continue
		}
		add(v)
		if stripped := stripURLPrefix(v); stripped != "" && stripped != v {
			add(stripped)
		}
		if isJarvisNameKey(k) {
			for _, tok := range strings.FieldsFunc(v, func(r rune) bool {
				return !unicode.IsLetter(r) && !unicode.IsNumber(r)
			}) {
				add(tok)
			}
		}
	}
	return out
}

func isJarvisNameKey(key string) bool {
	return strings.Contains(strings.ToLower(key), "name")
}

func stripURLPrefix(s string) string {
	lower := strings.ToLower(s)
	var rest string
	switch {
	case strings.HasPrefix(lower, "https://"):
		rest = s[len("https://"):]
	case strings.HasPrefix(lower, "http://"):
		rest = s[len("http://"):]
	default:
		return ""
	}
	if strings.HasPrefix(strings.ToLower(rest), "www.") {
		rest = rest[len("www."):]
	}
	return strings.TrimRight(rest, "/")
}

// combineOwnerStrings concatenates primary (e.g. Jarvis contacts) ahead of
// secondary (e.g. letterhead lines) without mutating either input slice.
func combineOwnerStrings(primary, secondary []string) []string {
	if len(primary) == 0 {
		return secondary
	}
	if len(secondary) == 0 {
		return primary
	}
	out := make([]string, 0, len(primary)+len(secondary))
	out = append(out, primary...)
	out = append(out, secondary...)
	return out
}
