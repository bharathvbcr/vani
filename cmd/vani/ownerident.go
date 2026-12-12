package main

import (
	"context"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/bharathvbcr/Vani/internal/config"
	"github.com/bharathvbcr/Vani/internal/contacts"
	"github.com/bharathvbcr/Vani/internal/cover"
	"github.com/bharathvbcr/Vani/internal/decide/llmbackend"
	"github.com/bharathvbcr/Vani/internal/track"
)

const jarvisIdentityTimeout = 5 * time.Second

// ownerIdentity unifies owner-identifying terms across track.WordsFile,
// resume letterhead lines (cover.LetterheadLines), and Jarvis catalog values.
// Raw values collected here must never be logged, printed, or persisted.
type ownerIdentity struct {
	trackOwner track.Words
	scrubber   *llmbackend.Scrubber
	failClosed bool
}

// loadOwnerIdentity collects owner terms from track.LoadWords,
// cover.LetterheadLines, and Jarvis catalog values when Jarvis is available.
// A missing track.WordsFile or unavailable Jarvis is not an error; a corrupt
// or oversized track.WordsFile returns an error so callers can refuse or fail
// closed.
func loadOwnerIdentity(ctx context.Context, cfg config.Config, stateDir string, cat contacts.Store) (*ownerIdentity, error) {
	words, err := track.LoadWords(track.Dir(cfg, stateDir))
	if err != nil {
		return nil, err
	}
	var terms []string
	terms = append(terms, words.OwnerTerms()...)
	terms = append(terms, cover.LetterheadLines(cfg.KB.BaseSelection, cfg.KB.Bank)...)
	if cat != nil {
		terms = append(terms, loadJarvisIdentityValues(ctx, cat)...)
	}
	return &ownerIdentity{
		trackOwner: words.OwnerOnly(),
		scrubber:   llmbackend.NewScrubber(terms),
	}, nil
}

func loadJarvisIdentityValues(ctx context.Context, cat contacts.Store) []string {
	if ctx == nil {
		ctx = context.Background()
	}
	jctx, cancel := context.WithTimeout(ctx, jarvisIdentityTimeout)
	defer cancel()
	keys, err := cat.List(jctx)
	if err != nil {
		return nil
	}
	var out []string
	seen := map[string]bool{}
	for _, k := range keys {
		if !contacts.Known(k) || seen[k] {
			continue
		}
		seen[k] = true
		v, err := cat.Get(jctx, k)
		if err != nil {
			continue
		}
		if strings.TrimSpace(v) != "" {
			out = append(out, v)
		}
	}
	return out
}

func failClosedOwnerIdentity() *ownerIdentity {
	return &ownerIdentity{
		scrubber:   llmbackend.NewFailClosedScrubber(),
		failClosed: true,
	}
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
