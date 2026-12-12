package main

import (
	"context"
	"fmt"
	"os"
	"time"

	"github.com/bharathvbcr/Vani/internal/autofill"
	"github.com/bharathvbcr/Vani/internal/contacts"
	"github.com/bharathvbcr/Vani/internal/jarvisio"
)

// jarvisContactsTimeout bounds all Jarvis contact reads (List + Gets) for one
// CLI run so a hung jarvis serve cannot stall job slots.
var jarvisContactsTimeout = 15 * time.Second

// jarvisContactsStore returns the Jarvis contact store when any VANI_JARVIS_*
// environment variable is set. Tests replace it with a fake store.
var jarvisContactsStore = func() (contacts.Store, bool) {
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
func loadJarvisContacts(ctx context.Context, cmd string) ([]autofill.Answer, error) {
	store, configured := jarvisContactsStore()
	if !configured || store == nil {
		return nil, nil
	}
	jctx, cancel := context.WithTimeout(ctx, jarvisContactsTimeout)
	defer cancel()
	keys, err := store.List(jctx)
	if err != nil {
		return nil, fmt.Errorf("%s: jarvis contacts unavailable: %w", cmd, err)
	}
	values := make(map[string]string, len(keys))
	for _, key := range keys {
		text, err := store.Get(jctx, key)
		if err != nil {
			if jarvisio.NotStored(err) {
				continue
			}
			return nil, fmt.Errorf("%s: jarvis contacts unavailable: %w", cmd, err)
		}
		values[key] = text
	}
	return autofill.ContactAnswers(values), nil
}
