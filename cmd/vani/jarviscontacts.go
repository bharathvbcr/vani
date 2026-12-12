package main

import (
	"context"
	"fmt"
	"os"
	"time"

	"github.com/bharathvbcr/Vani/internal/autofill"
	"github.com/bharathvbcr/Vani/internal/config"
	"github.com/bharathvbcr/Vani/internal/contacts"
	"github.com/bharathvbcr/Vani/internal/jarvisio"
	"github.com/bharathvbcr/Vani/internal/track"
)

// autofillJarvisTimeout bounds all Jarvis contact reads (List + Gets) for one
// run (autofill, draft, or suggest) so a hung jarvis serve cannot push a job
// past its ceiling. Tests replace it.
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

// loadJarvisContacts reads stored Jarvis contact values for local PII
// containment when Jarvis is configured. Returns (nil, nil) when Jarvis is not
// configured. Fails closed on any List or Get error other than a missing key
// (jarvisio.NotStored). Contact values are never logged or included in errors.
func loadJarvisContacts(ctx context.Context, caller string) ([]autofill.Answer, error) {
	store, configured := autofillJarvisStore()
	if !configured || store == nil {
		return nil, nil
	}
	jctx, cancel := context.WithTimeout(ctx, autofillJarvisTimeout)
	defer cancel()
	keys, err := store.List(jctx)
	if err != nil {
		return nil, fmt.Errorf("%s: jarvis contacts unavailable: %w", caller, err)
	}
	values := make(map[string]string, len(keys))
	for _, key := range keys {
		text, err := store.Get(jctx, key)
		if err != nil {
			if jarvisio.NotStored(err) {
				continue
			}
			return nil, fmt.Errorf("%s: jarvis contacts unavailable: %w", caller, err)
		}
		values[key] = text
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
	jarvisAnswers, err := loadJarvisContacts(ctx, caller)
	if err != nil {
		return nil, jarvisio.CodeUnavailable, err
	}
	return combineIdentifyingMatchers(ownerWordsMatcher(words), autofill.IdentifyingMatcher(jarvisAnswers)), "", nil
}
