package main

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/bharathvbcr/Vani/internal/config"
	"github.com/bharathvbcr/Vani/internal/contacts"
	"github.com/bharathvbcr/Vani/internal/cover"
	"github.com/bharathvbcr/Vani/internal/decide/llmbackend"
	"github.com/bharathvbcr/Vani/internal/jarvisio"
	"github.com/bharathvbcr/Vani/internal/track"
)

const jarvisIdentityTimeout = 5 * time.Second

// ownerIdentity unifies owner-identifying terms across track.WordsFile,
// resume letterhead terms (cover.LetterheadScrubTermsStrict), and Jarvis catalog values.
// Raw values collected here must never be logged, printed, or persisted.
type ownerIdentity struct {
	trackOwner track.Words
	scrubber   *llmbackend.Scrubber
	failClosed bool
}

// loadOwnerIdentity collects owner terms from track.LoadWords,
// cover.LetterheadScrubTermsStrict, and Jarvis catalog values when Jarvis is
// installed. A missing track.WordsFile, unconfigured letterhead, or absent
// Jarvis installation is not an error; unreadable/malformed configured
// letterhead, corrupt/oversized track.WordsFile, or Jarvis read failures
// return an error so callers can refuse or fail closed.
func loadOwnerIdentity(ctx context.Context, cfg config.Config, stateDir string, cat contacts.Store) (*ownerIdentity, error) {
	words, err := track.LoadWords(track.Dir(cfg, stateDir))
	if err != nil {
		return nil, err
	}
	letterhead, err := cover.LetterheadScrubTermsStrict(cfg.KB.BaseSelection, cfg.KB.Bank)
	if err != nil {
		return nil, err
	}
	var terms []string
	terms = append(terms, words.OwnerTerms()...)
	terms = append(terms, letterhead...)
	if cat != nil {
		jterms, err := loadJarvisIdentityValues(ctx, cat)
		if err != nil {
			return nil, err
		}
		terms = append(terms, jterms...)
	}
	return &ownerIdentity{
		trackOwner: words.OwnerOnly(),
		scrubber:   llmbackend.NewScrubber(terms),
	}, nil
}

// jarvisNotInstalled reports that Jarvis is not configured or its executable/bank
// is absent, so there are no stored Jarvis values that could be omitted.
func jarvisNotInstalled(err error) bool {
	if jarvisio.BankMissing(err) {
		return true
	}
	var je *jarvisio.Error
	if !errors.As(err, &je) || je.Code != jarvisio.CodeUnavailable {
		return false
	}
	switch je.Message {
	case "jarvis serve is not configured",
		"jarvis binary and root must be absolute paths",
		"jarvis executable is missing":
		return true
	default:
		return false
	}
}

func loadJarvisIdentityValues(ctx context.Context, cat contacts.Store) ([]string, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	jctx, cancel := context.WithTimeout(ctx, jarvisIdentityTimeout)
	defer cancel()
	keys, err := cat.List(jctx)
	if err != nil {
		if jarvisNotInstalled(err) {
			return nil, nil
		}
		return nil, fmt.Errorf("owner identity: jarvis list failed: %w", err)
	}
	values := map[string]string{}
	for _, k := range keys {
		if _, dup := values[k]; dup || !contacts.Known(k) {
			continue
		}
		v, err := cat.Get(jctx, k)
		if err != nil {
			// A listed key whose value is not stored has nothing to redact; every
			// other read failure fails closed.
			if jarvisio.NotStored(err) {
				continue
			}
			return nil, fmt.Errorf("owner identity: jarvis read failed for key %q", k)
		}
		values[k] = v
	}
	// The same owner strings the per-command Jarvis read gives the scrubber:
	// each value, the name parts and profile URLs without their scheme.
	return jarvisContactStrings(values), nil
}

// HasIdentifying reports whether text contains any owner-identifying term from
// track.WordsFile, resume letterhead, or Jarvis. It fails closed on malformed
// UTF-8 or identity-list overflow (matching IDENT_OVERFLOW).
func (o *ownerIdentity) HasIdentifying(text string) bool {
	if o == nil {
		return false
	}
	if o.failClosed || o.scrubber.Overflow() {
		return strings.TrimSpace(text) != ""
	}
	if text == "" {
		return false
	}
	if !utf8.ValidString(text) {
		return true
	}
	if o.trackOwner.Personal && len(o.trackOwner.Found(text)) > 0 {
		return true
	}
	return o.scrubber.MatchesOwner(text)
}

// Scrubber returns the compiled Scrubber for transport-level redaction.
func (o *ownerIdentity) Scrubber() *llmbackend.Scrubber {
	if o == nil {
		return &llmbackend.Scrubber{}
	}
	if o.failClosed {
		return llmbackend.NewFailClosedScrubber()
	}
	return o.scrubber
}
