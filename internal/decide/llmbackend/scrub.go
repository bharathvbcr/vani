package llmbackend

import (
	"context"
	"regexp"
	"sort"
	"strings"
	"unicode/utf8"

	"github.com/bharathvbcr/Manvi/manvi/llm"
	"github.com/bharathvbcr/Manvi/manvi/llm/budget"
	"github.com/bharathvbcr/Manvi/manvi/llm/transport"
	"github.com/bharathvbcr/Vani/internal/decide/fieldtriage"
)

// RedactedMask replaces contact shapes and owner header strings inside
// untrusted message frames before outbound LLM requests leave the process.
const RedactedMask = "[redacted]"

const (
	minOwnerScrubRunes = 3
	maxOwnerScrubRunes = 300
	maxOwnerScrubItems = 256
)

// Scrubber redacts contact-shaped tokens (fieldtriage.ContactShape) and
// configured owner header strings inside untrusted content. Its zero value
// redacts contact shapes only.
type Scrubber struct {
	ownerRE *regexp.Regexp
}

// NewScrubber compiles a Scrubber that redacts contact shapes and any of
// ownerStrings (longest first, case-insensitive). Strings shorter than 3 runes
// or longer than 300 runes are ignored so ordinary short tokens are not mangled.
// Pipe/bullet-separated header lines are also split into segments so individual
// header values (e.g. a name or phone segment) are matched independently.
// At most maxOwnerScrubItems unique entries are retained in input order before
// sorting longest-first, so callers that list Jarvis contacts ahead of
// letterhead lines never have Jarvis entries truncated behind letterhead segments.
func NewScrubber(ownerStrings []string) *Scrubber {
	seen := map[string]bool{}
	var keep []string
	add := func(raw string) {
		if len(keep) >= maxOwnerScrubItems {
			return
		}
		s := strings.TrimSpace(raw)
		if n := utf8.RuneCountInString(s); n < minOwnerScrubRunes || n > maxOwnerScrubRunes {
			return
		}
		key := strings.ToLower(s)
		if seen[key] {
			return
		}
		seen[key] = true
		keep = append(keep, s)
	}
	for _, raw := range ownerStrings {
		add(raw)
		for _, sep := range []string{"|", "•", "·"} {
			if strings.Contains(raw, sep) {
				for _, seg := range strings.Split(raw, sep) {
					add(seg)
				}
			}
		}
	}
	if len(keep) == 0 {
		return &Scrubber{}
	}
	sort.Slice(keep, func(i, j int) bool {
		if len(keep[i]) != len(keep[j]) {
			return len(keep[i]) > len(keep[j])
		}
		return keep[i] < keep[j]
	})
	parts := make([]string, len(keep))
	for i, s := range keep {
		parts[i] = regexp.QuoteMeta(s)
	}
	return &Scrubber{ownerRE: regexp.MustCompile(`(?i)` + strings.Join(parts, "|"))}
}

// Scrub redacts contact shapes and owner header strings from untrusted text.
// It is idempotent: Scrub(Scrub(x)) == Scrub(x).
func (s *Scrubber) Scrub(text string) string {
	if text == "" {
		return text
	}
	// Contacts first: an owner string can be part of a contact (a header domain such as
	// "ada.dev"), and replacing it first would leave "jordan.rivera@[redacted]", which the
	// contact shapes no longer match, so the identifying local part would reach the model.
	text = fieldtriage.ScrubContacts(text, RedactedMask)
	if s != nil && s.ownerRE != nil {
		text = s.ownerRE.ReplaceAllLiteralString(text, RedactedMask)
		// An owner replacement can join neighbouring text into a new contact shape.
		text = fieldtriage.ScrubContacts(text, RedactedMask)
	}
	return text
}

// ScrubUntrusted redacts contact shapes (emails and phone numbers) from
// untrusted text using the same rule as ScrubbingProvider.
func ScrubUntrusted(text string) string {
	return (*Scrubber)(nil).Scrub(text)
}

// ScrubFrames redacts contact shapes and owner header strings strictly inside
// untrusted frame blocks delimited by BeginMarker and EndMarker. Everything
// outside those markers (trusted instructions, JSON schemas, evidence bullets)
// is preserved byte-for-byte. An unclosed BeginMarker fails closed by scrubbing
// to the end of text.
func (s *Scrubber) ScrubFrames(text string) string {
	if text == "" || !strings.Contains(text, BeginMarker) {
		return text
	}
	var out strings.Builder
	out.Grow(len(text))
	pos := 0
	for {
		relBegin := strings.Index(text[pos:], BeginMarker)
		if relBegin < 0 {
			out.WriteString(text[pos:])
			break
		}
		beginEnd := pos + relBegin + len(BeginMarker)
		// Preserve trusted text up to and including BeginMarker byte-for-byte.
		out.WriteString(text[pos:beginEnd])

		relEnd := strings.Index(text[beginEnd:], EndMarker)
		if relEnd < 0 {
			// Unclosed untrusted frame: fail closed and scrub the remainder.
			out.WriteString(s.Scrub(text[beginEnd:]))
			break
		}
		frameEnd := beginEnd + relEnd
		out.WriteString(s.Scrub(text[beginEnd:frameEnd]))
		// Preserve EndMarker byte-for-byte.
		out.WriteString(EndMarker)
		pos = frameEnd + len(EndMarker)
	}
	return out.String()
}

// ScrubbingProvider wraps an llm.Provider and scrubs untrusted message frames
// (BeginMarker .. EndMarker) on every outbound Stream call before delegating to
// the underlying provider. Trusted system prompts, JSON schemas, and text
// outside untrusted markers are never modified.
type ScrubbingProvider struct {
	inner    llm.Provider
	scrubber *Scrubber
}

// WrapScrubbing wraps inner in a ScrubbingProvider that redacts contact shapes
// and ownerStrings inside untrusted frames. Returns nil if inner is nil.
func WrapScrubbing(inner llm.Provider, ownerStrings []string) *ScrubbingProvider {
	if inner == nil {
		return nil
	}
	return &ScrubbingProvider{
		inner:    inner,
		scrubber: NewScrubber(ownerStrings),
	}
}

func (p *ScrubbingProvider) Name() string { return p.inner.Name() }

func (p *ScrubbingProvider) Capability(model string) (llm.Capability, bool) {
	return p.inner.Capability(model)
}

// Stream scrubs untrusted frames inside req.Messages without mutating the
// caller's slices, then delegates streaming to the inner provider.
func (p *ScrubbingProvider) Stream(ctx context.Context, req llm.Request) (llm.Stream, error) {
	if len(req.Messages) > 0 {
		var copiedMsgs []llm.Message
		for i, m := range req.Messages {
			var copiedBlocks []llm.ContentBlock
			for j, blk := range m.Content {
				tb, ok := blk.(llm.TextBlock)
				if !ok {
					continue
				}
				scrubbed := p.scrubber.ScrubFrames(tb.Text)
				if scrubbed == tb.Text {
					continue
				}
				if copiedBlocks == nil {
					copiedBlocks = make([]llm.ContentBlock, len(m.Content))
					copy(copiedBlocks, m.Content)
				}
				tb.Text = scrubbed
				copiedBlocks[j] = tb
			}
			if copiedBlocks != nil {
				if copiedMsgs == nil {
					copiedMsgs = make([]llm.Message, len(req.Messages))
					copy(copiedMsgs, req.Messages)
				}
				copiedMsgs[i].Content = copiedBlocks
			}
		}
		if copiedMsgs != nil {
			req.Messages = copiedMsgs
		}
	}
	return p.inner.Stream(ctx, req)
}

// AttemptGateSupported forwards transport.AttemptGatedProvider so budget.Provider
// can wrap ScrubbingProvider without refusing requests.
func (p *ScrubbingProvider) AttemptGateSupported() bool {
	g, ok := p.inner.(transport.AttemptGatedProvider)
	return ok && g.AttemptGateSupported()
}

// AppliedMaxTokens forwards budget.MaxTokensReporter.
func (p *ScrubbingProvider) AppliedMaxTokens(req llm.Request) int {
	if r, ok := p.inner.(budget.MaxTokensReporter); ok {
		return r.AppliedMaxTokens(req)
	}
	if req.MaxTokens > 0 {
		return req.MaxTokens
	}
	c, _ := p.inner.Capability(req.Model)
	return c.MaxOutputTokens
}

// RejectionUnbilled forwards budget.UnbilledRejector.
func (p *ScrubbingProvider) RejectionUnbilled(status int) bool {
	r, ok := p.inner.(budget.UnbilledRejector)
	return ok && r.RejectionUnbilled(status)
}

// ReplayableOn forwards llm.ReasoningReplayer.
func (p *ScrubbingProvider) ReplayableOn(fromModel, toModel string) bool {
	if r, ok := p.inner.(llm.ReasoningReplayer); ok {
		return r.ReplayableOn(fromModel, toModel)
	}
	return fromModel == toModel
}

// PriceOf forwards budget.Pricer.
func (p *ScrubbingProvider) PriceOf(model string) (budget.Prices, bool) {
	if pr, ok := p.inner.(budget.Pricer); ok {
		return pr.PriceOf(model)
	}
	return budget.Prices{}, false
}
