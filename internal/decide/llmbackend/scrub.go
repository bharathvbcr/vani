package llmbackend

import (
	"context"
	"regexp"
	"sort"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/bharathvbcr/Manvi/manvi/llm"
	"github.com/bharathvbcr/Manvi/manvi/llm/budget"
	"github.com/bharathvbcr/Manvi/manvi/llm/transport"
	"github.com/bharathvbcr/Vani/internal/decide/fieldtriage"
	"github.com/bharathvbcr/Vani/internal/textfold"
)

// RedactedMask replaces contact shapes and owner header strings inside
// untrusted message frames before outbound LLM requests leave the process.
const RedactedMask = "[redacted]"

const (
	minOwnerScrubRunes = 3
	maxOwnerScrubRunes = 300
	maxOwnerScrubItems = 64
)

// Scrubber redacts contact-shaped tokens (fieldtriage.ContactShape) and
// configured owner header strings inside untrusted content. Its zero value
// redacts contact shapes only.
type Scrubber struct {
	fullRE   *regexp.Regexp
	wordRE   *regexp.Regexp
	overflow bool
}

// NewScrubber compiles a Scrubber that redacts contact shapes and any of
// ownerStrings (longest first, case-insensitive, compatibility- and
// accent-folded). Strings shorter than 3 runes or longer than 300 runes are
// ignored so ordinary short tokens are not mangled. Pipe/bullet-separated
// header lines are split into segments, and multi-word segments are also split
// into individual word tokens matched on word boundaries. If the unique pattern
// count exceeds maxOwnerScrubItems, the Scrubber fails closed and redacts the
// entire untrusted frame.
func NewScrubber(ownerStrings []string) *Scrubber {
	fullSeen := map[string]bool{}
	var fullKeep []string
	addFull := func(raw string) {
		s := strings.TrimSpace(textfold.Fold(raw))
		if n := utf8.RuneCountInString(s); n < minOwnerScrubRunes || n > maxOwnerScrubRunes {
			return
		}
		key := strings.ToLower(s)
		if fullSeen[key] {
			return
		}
		fullSeen[key] = true
		fullKeep = append(fullKeep, s)
	}

	splitSegments := func(raw string) []string {
		return strings.FieldsFunc(raw, func(r rune) bool {
			return r == '|' || r == '•' || r == '·'
		})
	}

	var segments []string
	for _, raw := range ownerStrings {
		addFull(raw)
		segs := splitSegments(raw)
		for _, seg := range segs {
			addFull(seg)
		}
		segments = append(segments, segs...)
	}

	wordSeen := map[string]bool{}
	var wordKeep []string
	for _, seg := range segments {
		fields := strings.Fields(seg)
		if len(fields) <= 1 {
			continue
		}
		for _, f := range fields {
			tok := strings.TrimFunc(textfold.Fold(f), func(r rune) bool {
				return !unicode.IsLetter(r) && !unicode.IsNumber(r)
			})
			if n := utf8.RuneCountInString(tok); n < minOwnerScrubRunes || n > maxOwnerScrubRunes {
				continue
			}
			key := strings.ToLower(tok)
			if fullSeen[key] || wordSeen[key] {
				continue
			}
			wordSeen[key] = true
			wordKeep = append(wordKeep, tok)
		}
	}

	if len(fullKeep)+len(wordKeep) > maxOwnerScrubItems {
		return &Scrubber{overflow: true}
	}
	if len(fullKeep) == 0 && len(wordKeep) == 0 {
		return &Scrubber{}
	}
	return &Scrubber{
		fullRE: compilePatterns(fullKeep),
		wordRE: compilePatterns(wordKeep),
	}
}

func compilePatterns(items []string) *regexp.Regexp {
	if len(items) == 0 {
		return nil
	}
	sort.Slice(items, func(i, j int) bool {
		if len(items[i]) != len(items[j]) {
			return len(items[i]) > len(items[j])
		}
		return items[i] < items[j]
	})
	parts := make([]string, len(items))
	for i, s := range items {
		parts[i] = regexp.QuoteMeta(s)
	}
	return regexp.MustCompile(`(?i)` + strings.Join(parts, "|"))
}

func isWordRune(r rune) bool {
	return unicode.IsLetter(r) || unicode.IsNumber(r) || r == '_'
}

func isHexDigit(b byte) bool {
	return (b >= '0' && b <= '9') || (b >= 'a' && b <= 'f') || (b >= 'A' && b <= 'F')
}

func hasOddTrailingBackslashes(s string) bool {
	n := 0
	for i := len(s) - 1; i >= 0 && s[i] == '\\'; i-- {
		n++
	}
	return n%2 == 1
}

// isJSONEscapeBefore reports whether s[:start] ends with a JSON escape sequence
// (\n, \r, \t, \b, \f, or \uXXXX) so tokens immediately following escaped
// whitespace or punctuation inside JSON payloads still match on word boundaries.
func isJSONEscapeBefore(s string, start int) bool {
	if start >= 2 {
		switch s[start-1] {
		case 'n', 'r', 't', 'b', 'f':
			if hasOddTrailingBackslashes(s[:start-1]) {
				return true
			}
		}
	}
	if start >= 6 && s[start-5] == 'u' &&
		isHexDigit(s[start-4]) && isHexDigit(s[start-3]) &&
		isHexDigit(s[start-2]) && isHexDigit(s[start-1]) &&
		hasOddTrailingBackslashes(s[:start-5]) {
		return true
	}
	return false
}

func isWordBoundary(s string, start, end int) bool {
	if start > 0 {
		r, _ := utf8.DecodeLastRuneInString(s[:start])
		if isWordRune(r) && !isJSONEscapeBefore(s, start) {
			return false
		}
	}
	if end < len(s) {
		r, _ := utf8.DecodeRuneInString(s[end:])
		if isWordRune(r) {
			return false
		}
	}
	return true
}

// scrubFolded matches re against compatibility- and accent-folded text and
// replaces the corresponding original byte spans with RedactedMask.
func scrubFolded(text string, re *regexp.Regexp, wholeWord bool) string {
	if re == nil || text == "" {
		return text
	}
	folded, starts, ends := textfold.FoldWithOffsets(text)
	var matches [][2]int
	if !wholeWord {
		for _, m := range re.FindAllStringIndex(folded, -1) {
			matches = append(matches, [2]int{m[0], m[1]})
		}
	} else {
		pos := 0
		for pos < len(folded) {
			loc := re.FindStringIndex(folded[pos:])
			if loc == nil {
				break
			}
			start, end := pos+loc[0], pos+loc[1]
			if isWordBoundary(folded, start, end) {
				matches = append(matches, [2]int{start, end})
				pos = end
			} else {
				_, n := utf8.DecodeRuneInString(folded[start:])
				pos = start + n
			}
		}
	}
	if len(matches) == 0 {
		return text
	}
	var out strings.Builder
	out.Grow(len(text))
	last := 0
	for _, m := range matches {
		origStart := starts[m[0]]
		origEnd := ends[m[1]-1]
		if origStart < last {
			origStart = last
		}
		if origEnd <= origStart {
			continue
		}
		out.WriteString(text[last:origStart])
		out.WriteString(RedactedMask)
		last = origEnd
	}
	out.WriteString(text[last:])
	return out.String()
}

// Scrub redacts contact shapes and owner header strings from untrusted text.
// It is idempotent: Scrub(Scrub(x)) == Scrub(x).
func (s *Scrubber) Scrub(text string) string {
	if text == "" {
		return text
	}
	if s != nil && s.overflow {
		return RedactedMask
	}
	// Contacts first: an owner string can be part of a contact (a header domain such as
	// "ada.dev"), and replacing it first would leave "jordan.rivera@[redacted]", which the
	// contact shapes no longer match, so the identifying local part would reach the model.
	text = fieldtriage.ScrubContacts(text, RedactedMask)
	if s != nil && (s.fullRE != nil || s.wordRE != nil) {
		text = scrubFolded(text, s.fullRE, false)
		text = scrubFolded(text, s.wordRE, true)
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
