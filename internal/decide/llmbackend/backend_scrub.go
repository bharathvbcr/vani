package llmbackend

import (
	"context"
	"unicode/utf8"

	"github.com/bharathvbcr/decide"
)

// ScrubMode selects how ScrubbingBackend scrubs decide.Question.Context.
type ScrubMode int

const (
	// ScrubModeAuto selects ScrubModeForm for form-label tasks
	// ("career.contact_key" and "career.form_field") and
	// ScrubModeJobDescription for all other tasks.
	ScrubModeAuto ScrubMode = iota
	// ScrubModeForm redacts emails, phone numbers, URLs, and owner strings.
	ScrubModeForm
	// ScrubModeJobDescription preserves company URLs while redacting emails,
	// phone numbers, and owner strings.
	ScrubModeJobDescription
)

// ScrubbingBackend wraps a decide.Backend and scrubs decide.Question.Context
// before delegating to the inner backend, without mutating caller buffers.
type ScrubbingBackend struct {
	inner    decide.Backend
	scrubber *Scrubber
	mode     ScrubMode
}

// WrapBackendScrubbing wraps inner in a ScrubbingBackend using ScrubModeAuto
// and a Scrubber compiled from ownerStrings. Returns nil if inner is nil.
func WrapBackendScrubbing(inner decide.Backend, ownerStrings []string) *ScrubbingBackend {
	return WrapBackendWithScrubber(inner, NewScrubber(ownerStrings), ScrubModeAuto)
}

// WrapBackendWithScrubber wraps inner in a ScrubbingBackend using sc and mode.
// Returns nil if inner is nil. A nil sc redacts contact/personal shapes only.
func WrapBackendWithScrubber(inner decide.Backend, sc *Scrubber, mode ScrubMode) *ScrubbingBackend {
	if inner == nil {
		return nil
	}
	if sc == nil {
		sc = &Scrubber{}
	}
	return &ScrubbingBackend{
		inner:    inner,
		scrubber: sc,
		mode:     mode,
	}
}

// Unwrap returns the wrapped backend, or nil if b is nil.
func (b *ScrubbingBackend) Unwrap() decide.Backend {
	if b == nil {
		return nil
	}
	return b.inner
}

// Name forwards the inner backend's name.
func (b *ScrubbingBackend) Name() string { return b.inner.Name() }

// Serves forwards whether the inner backend serves task.
func (b *ScrubbingBackend) Serves(task string) bool { return b.inner.Serves(task) }

// Decide copies q, scrubs q.Context into a newly allocated buffer according to
// the configured ScrubMode, and delegates to the inner backend without mutating
// the caller's Context slice.
func (b *ScrubbingBackend) Decide(ctx context.Context, q decide.Question) (decide.Answer, error) {
	if len(q.Context) > 0 {
		if !utf8.Valid(q.Context) {
			q.Context = []byte(RedactedMask)
		} else {
			mode := b.mode
			if mode == ScrubModeAuto {
				if q.Task == "career.contact_key" || q.Task == "career.form_field" {
					mode = ScrubModeForm
				} else {
					mode = ScrubModeJobDescription
				}
			}
			var scrubbed string
			if mode == ScrubModeForm {
				scrubbed = b.scrubber.ScrubForm(string(q.Context))
			} else {
				scrubbed = b.scrubber.Scrub(string(q.Context))
			}
			q.Context = []byte(scrubbed)
		}
	}
	return b.inner.Decide(ctx, q)
}
