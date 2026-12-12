package llmbackend

import (
	"context"
	"strings"
	"unicode/utf8"

	"github.com/bharathvbcr/Vani/internal/decide/fieldtriage"
	"github.com/bharathvbcr/decide"
)

// contactKeyTask matches contacts.Task ("career.contact_key") without importing
// internal/contacts. kbMatchTask and kbMatchPostingSep match kbmatch's framing
// so track.Words redaction applies to the owner KB section without rewriting
// the employer's job posting section (which is still scrubbed for contact
// shapes, letterhead lines, and Jarvis entries).
const (
	contactKeyTask    = "career.contact_key"
	kbMatchTask       = "career.kb_match"
	kbMatchPostingSep = "\nJOB POSTING:\n"
)

// formLabelHeaderSep is the fixed line separating the field-type header from
// the untrusted form label in fieldtriage.Question and contacts.Question.
const formLabelHeaderSep = "\nQuestion label (untrusted text copied from a job site):\n"

// ScrubBackendConfig configures a ScrubbingBackend.
type ScrubBackendConfig struct {
	// OwnerStrings are literal owner identity strings (for example from
	// cover.LetterheadLines and available Jarvis catalog entries) compiled into
	// a Scrubber.
	OwnerStrings []string
	// HasOwner, when non-nil, reports whether text contains an owner-identifying
	// term (e.g. from track.Words.OwnerOnly().Found).
	HasOwner func(string) bool
	// ScrubOwner, when non-nil, redacts owner-identifying terms from text
	// (e.g. from track.Words.OwnerOnly().Redact).
	ScrubOwner func(string) string
}

// ScrubbingBackend wraps a decide.Backend and enforces the zero-personal-data
// privacy rule on Question.Context before delegating to the inner backend.
//
// For form-label tasks (career.contact_key and career.form_field), any
// Question.Context that is invalid UTF-8, oversized, contains mixed-script
// confusables, matches fieldtriage.PersonalShape, or contains any owner
// identity string is refused with decide.Refused and
// decide.DetailPrivacyRefused without invoking the inner backend.
//
// For all other tasks (such as job-description triage, reasons, and kbmatch),
// contact shapes and owner identity strings in Question.Context are scrubbed
// with RedactedMask before delegating to the inner backend.
type ScrubbingBackend struct {
	inner      decide.Backend
	scrubber   *Scrubber
	hasOwner   func(string) bool
	scrubOwner func(string) string
}

var _ decide.Backend = (*ScrubbingBackend)(nil)

// WrapBackend wraps inner in a ScrubbingBackend configured with ownerStrings.
// Returns nil if inner is nil.
func WrapBackend(inner decide.Backend, ownerStrings []string) *ScrubbingBackend {
	return NewScrubbingBackend(inner, ScrubBackendConfig{OwnerStrings: ownerStrings})
}

// NewScrubbingBackend wraps inner in a ScrubbingBackend configured with cfg.
// Returns nil if inner is nil.
func NewScrubbingBackend(inner decide.Backend, cfg ScrubBackendConfig) *ScrubbingBackend {
	if inner == nil {
		return nil
	}
	return &ScrubbingBackend{
		inner:      inner,
		scrubber:   NewScrubber(cfg.OwnerStrings),
		hasOwner:   cfg.HasOwner,
		scrubOwner: cfg.ScrubOwner,
	}
}

func (b *ScrubbingBackend) Name() string            { return b.inner.Name() }
func (b *ScrubbingBackend) Serves(task string) bool { return b.inner.Serves(task) }

// ChargeErrors forwards decide/jev's ChargeErrors counter when the inner
// backend implements it, so outer decorators (such as errorLogged) keep
// metering unrecorded charges.
func (b *ScrubbingBackend) ChargeErrors() int64 {
	type chargeCounter interface{ ChargeErrors() int64 }
	if cc, ok := b.inner.(chargeCounter); ok {
		return cc.ChargeErrors()
	}
	return 0
}

// Decide enforces transport privacy on q.Context before delegating to inner.
func (b *ScrubbingBackend) Decide(ctx context.Context, q decide.Question) (decide.Answer, error) {
	if isFormLabelTask(q.Task) {
		if b.shouldRefuseFormLabel(q.Context) {
			return b.refusedAnswer(q), nil
		}
		return b.inner.Decide(ctx, q)
	}
	if len(q.Context) > 0 {
		q.Context = b.scrubContext(q.Task, q.Context)
	}
	return b.inner.Decide(ctx, q)
}

func isFormLabelTask(task string) bool {
	return task == contactKeyTask || task == fieldtriage.Task
}

func (b *ScrubbingBackend) shouldRefuseFormLabel(raw []byte) bool {
	if !utf8.Valid(raw) {
		return true
	}
	text := string(raw)
	if formContextHasPersonalShape(text) {
		return true
	}
	if fieldtriage.HasMixedScript(text) {
		return true
	}
	if b.scrubber.HasOwner(text) {
		return true
	}
	if b.hasOwner != nil && b.hasOwner(text) {
		return true
	}
	return false
}

// formContextHasPersonalShape checks fieldtriage.PersonalShape on a form-label
// Question.Context. When text carries the standard "Field type: ...\nQuestion
// label (untrusted text copied from a job site):\n<label>" envelope, both the
// header and the label are checked individually so a valid MaxLabelRunes label
// is not rejected merely because of the fixed header length.
func formContextHasPersonalShape(text string) bool {
	if strings.HasPrefix(text, "Field type: ") {
		if header, label, ok := strings.Cut(text, formLabelHeaderSep); ok {
			return fieldtriage.PersonalShape(header) || fieldtriage.PersonalShape(label)
		}
	}
	return fieldtriage.PersonalShape(text)
}

func (b *ScrubbingBackend) scrubContext(task string, raw []byte) []byte {
	text := string(raw)
	scrubbed := b.scrubber.Scrub(text)
	if b.scrubOwner != nil {
		if task == kbMatchTask {
			if ownerPart, postingPart, ok := strings.Cut(scrubbed, kbMatchPostingSep); ok {
				scrubbed = b.scrubOwner(ownerPart) + kbMatchPostingSep + postingPart
			} else {
				scrubbed = b.scrubOwner(scrubbed)
			}
		} else {
			scrubbed = b.scrubOwner(scrubbed)
		}
		// Re-run contact scrubbing in case owner redaction joined neighboring
		// text into a new contact shape.
		scrubbed = fieldtriage.ScrubContacts(scrubbed, RedactedMask)
	}
	if scrubbed == text {
		return raw
	}
	return []byte(scrubbed)
}

func (b *ScrubbingBackend) refusedAnswer(q decide.Question) decide.Answer {
	slots := make(map[string]decide.SlotReading, len(q.Slots))
	for _, s := range q.Slots {
		slots[s.Name] = decide.SlotReading{
			Reading: decide.Refused,
			Detail:  decide.DetailPrivacyRefused,
		}
	}
	return decide.Answer{
		Backend: b.inner.Name(),
		Slots:   slots,
	}
}
