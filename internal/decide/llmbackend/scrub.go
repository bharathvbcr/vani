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
)

// RedactedMask replaces contact shapes and owner header strings inside
// untrusted message frames before outbound LLM requests leave the process.
const RedactedMask = "[redacted]"

const (
	minOwnerScrubRunes = 3
	maxOwnerScrubRunes = 300
	maxOwnerScrubItems = 2000
)

// Scrubber redacts contact-shaped tokens (fieldtriage.ContactShape or
// fieldtriage.PersonalShape) and configured owner strings inside untrusted
// content. Its zero value redacts contact shapes only. When the identity list
// overflows maxOwnerScrubItems, overflow is set and every non-empty text fails
// closed.
type Scrubber struct {
	ownerRE *regexp.Regexp
	// byRunes indexes the owner strings by rune count and then by foldKey, and
	// runeLens lists those counts longest first, so a match rejected at a word
	// edge can retry the shorter owner strings that start at the same position
	// with one walk of the rejected match and one lookup per shorter length,
	// whatever the number of owner strings.
	byRunes  map[int]map[string]struct{}
	runeLens []int
	overflow bool
}

// ownerFoldRune maps r to the smallest rune of its unicode.SimpleFold orbit, so two
// strings are equal under strings.EqualFold (and (?i)) exactly when their
// foldKey bytes are equal.
func ownerFoldRune(r rune) rune {
	m := r
	for f := unicode.SimpleFold(r); f != r; f = unicode.SimpleFold(f) {
		if f < m {
			m = f
		}
	}
	return m
}

// foldKey appends the case-folded key of s to b.
func foldKey(b []byte, s string) []byte {
	for _, r := range s {
		b = utf8.AppendRune(b, ownerFoldRune(r))
	}
	return b
}

func isASCIILetter(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z')
}

// NewScrubber compiles a Scrubber that redacts contact shapes and any of
// ownerStrings (longest first, case-insensitive). Strings shorter than 3 runes
// or longer than 300 runes are ignored so ordinary short tokens are not mangled.
// Pipe/bullet-separated header lines are also split into segments so individual
// header values (e.g. a name or phone segment) are matched independently.
// If the distinct owner terms exceed maxOwnerScrubItems, NewScrubber fails
// closed (Overflow() == true) so non-empty text is always redacted/matched.
func NewScrubber(ownerStrings []string) *Scrubber {
	seen := map[string]bool{}
	var keep []string
	overflow := false
	add := func(raw string) {
		if overflow {
			return
		}
		s := strings.TrimSpace(raw)
		if !utf8.ValidString(s) {
			return
		}
		if n := utf8.RuneCountInString(s); n < minOwnerScrubRunes || n > maxOwnerScrubRunes {
			return
		}
		key := strings.ToLower(s)
		if seen[key] {
			return
		}
		if len(keep) >= maxOwnerScrubItems {
			overflow = true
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
	if overflow {
		return &Scrubber{overflow: true}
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
	byRunes := map[int]map[string]struct{}{}
	var runeLens []int
	for _, s := range keep {
		n := utf8.RuneCountInString(s)
		if byRunes[n] == nil {
			byRunes[n] = map[string]struct{}{}
			runeLens = append(runeLens, n)
		}
		byRunes[n][string(foldKey(nil, s))] = struct{}{}
	}
	sort.Sort(sort.Reverse(sort.IntSlice(runeLens)))
	return &Scrubber{ownerRE: regexp.MustCompile(`(?i)` + strings.Join(parts, "|")), byRunes: byRunes, runeLens: runeLens}
}

// NewFailClosedScrubber returns a Scrubber that always operates in fail-closed
// overflow mode, redacting/matching every non-whitespace input.
func NewFailClosedScrubber() *Scrubber {
	return &Scrubber{overflow: true}
}

// Overflow reports whether the scrubber's owner-identity list exceeded its cap
// and is operating in fail-closed mode.
func (s *Scrubber) Overflow() bool {
	return s != nil && s.overflow
}

// MatchesOwner reports whether text contains any configured owner string, or
// fails closed (true for any non-whitespace text) when Overflow() is true or
// text is not valid UTF-8.
func (s *Scrubber) MatchesOwner(text string) bool {
	if text == "" {
		return false
	}
	if !utf8.ValidString(text) {
		return true
	}
	if s == nil {
		return false
	}
	if s.overflow {
		return strings.TrimSpace(text) != ""
	}
	return s.ownerRE != nil && len(s.ownerMatches(text)) > 0
}

// ownerMatches returns the owner-string matches in text that are not inside
// a longer ASCII word: a match is skipped only when an ASCII letter touches a
// letter at its edge ("Ada" in "adapt"). Digits, '_' and every other byte are
// boundaries, so owner text glued to an identifier ("ada_dev", "ada2026") is
// still a match: the scrubber errs toward redacting. When the leftmost
// (longest) match is rejected, the shorter owner strings that match at the same
// start are tried before the search resumes one rune later, so "Ada" in
// "Ada Lovelacey" is still found when "Ada Lovelace" is rejected, and an
// overlapping owner string later in the text is still found.
func (s *Scrubber) ownerMatches(text string) [][2]int {
	var out [][2]int
	for pos := 0; pos < len(text); {
		loc := s.ownerRE.FindStringIndex(text[pos:])
		if loc == nil {
			break
		}
		start, end := pos+loc[0], pos+loc[1]
		if end == start {
			break
		}
		if inOwnerWord(text, start, end) {
			end = s.shorterOwnerAt(text, start, end)
		}
		if end < 0 {
			_, size := utf8.DecodeRuneInString(text[start:])
			pos = start + size
			continue
		}
		out = append(out, [2]int{start, end})
		pos = end
	}
	return out
}

// inOwnerWord reports whether text[start:end] touches an ASCII letter at an
// edge where the match itself has a letter, i.e. it sits inside a longer word.
func inOwnerWord(text string, start, end int) bool {
	return (isASCIILetter(text[start]) && start > 0 && isASCIILetter(text[start-1])) ||
		(isASCIILetter(text[end-1]) && end < len(text) && isASCIILetter(text[end]))
}

// shorterOwnerAt returns the end of the longest owner string, shorter than the
// rejected match text[start:rejected], that matches case-insensitively at start
// and is not inside a longer word; -1 when there is none. (?i) folds rune for
// rune, so such a string ends at a rune boundary inside the rejected match: the
// match (at most maxOwnerScrubRunes runes) is walked once, and each shorter
// owner-string length costs one map lookup of the folded prefix. The work is
// bounded by the rejected match, not by the number of owner strings.
func (s *Scrubber) shorterOwnerAt(text string, start, rejected int) int {
	var endsBuf, keyEndsBuf [maxOwnerScrubRunes + 1]int
	var keyBuf [4 * maxOwnerScrubRunes]byte
	ends := append(endsBuf[:0], start)
	keyEnds := append(keyEndsBuf[:0], 0)
	key := keyBuf[:0]
	for end := start; end < rejected && len(ends) <= maxOwnerScrubRunes; {
		r, size := utf8.DecodeRuneInString(text[end:])
		end += size
		key = utf8.AppendRune(key, ownerFoldRune(r))
		ends = append(ends, end)
		keyEnds = append(keyEnds, len(key))
	}
	// ends[k] and keyEnds[k] are the text and key offsets after k runes; the
	// last entry is the rejected end itself, so only k < len(ends)-1 is shorter.
	for _, n := range s.runeLens {
		if n >= len(ends)-1 {
			continue
		}
		end := ends[n]
		if inOwnerWord(text, start, end) {
			continue
		}
		if _, ok := s.byRunes[n][string(key[:keyEnds[n]])]; ok {
			return end
		}
	}
	return -1
}

// replaceOwner replaces every ownerMatches match with RedactedMask.
func (s *Scrubber) replaceOwner(text string) string {
	ms := s.ownerMatches(text)
	if len(ms) == 0 {
		return text
	}
	var b strings.Builder
	last := 0
	for _, m := range ms {
		b.WriteString(text[last:m[0]])
		b.WriteString(RedactedMask)
		last = m[1]
	}
	b.WriteString(text[last:])
	return b.String()
}

// Scrub redacts contact shapes (emails and phone numbers, preserving URLs) and
// owner strings from untrusted text. It is idempotent: Scrub(Scrub(x)) == Scrub(x).
func (s *Scrubber) Scrub(text string) string {
	if text == "" {
		return text
	}
	if !utf8.ValidString(text) {
		return RedactedMask
	}
	if s != nil && s.overflow {
		if strings.TrimSpace(text) != "" {
			return RedactedMask
		}
		return text
	}
	// Contacts first: an owner string can be part of a contact (a header domain such as
	// "ada.dev"), and replacing it first would leave "jordan.rivera@[redacted]", which the
	// contact shapes no longer match, so the identifying local part would reach the model.
	text = fieldtriage.ScrubContacts(text, RedactedMask)
	if s != nil && s.ownerRE != nil {
		text = s.replaceOwner(text)
		// An owner replacement can join neighbouring text into a new contact shape.
		text = fieldtriage.ScrubContacts(text, RedactedMask)
	}
	return text
}

// ScrubForm redacts personal shapes (URLs, emails, and phone numbers) and owner
// strings from untrusted form-label text. It is idempotent:
// ScrubForm(ScrubForm(x)) == ScrubForm(x).
func (s *Scrubber) ScrubForm(text string) string {
	if text == "" {
		return text
	}
	if !utf8.ValidString(text) {
		return RedactedMask
	}
	if s != nil && s.overflow {
		if strings.TrimSpace(text) != "" {
			return RedactedMask
		}
		return text
	}
	text = fieldtriage.ScrubPersonalShapes(text, RedactedMask)
	if s != nil && s.ownerRE != nil {
		text = s.replaceOwner(text)
		// An owner replacement can join neighbouring text into a new personal shape.
		text = fieldtriage.ScrubPersonalShapes(text, RedactedMask)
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
	return WrapScrubbingWithScrubber(inner, NewScrubber(ownerStrings))
}

// WrapScrubbingWithScrubber wraps inner in a ScrubbingProvider using an
// already-compiled Scrubber. A nil scrubber defaults to contact-shape redaction.
// Returns nil if inner is nil.
func WrapScrubbingWithScrubber(inner llm.Provider, sc *Scrubber) *ScrubbingProvider {
	if inner == nil {
		return nil
	}
	if sc == nil {
		sc = &Scrubber{}
	}
	return &ScrubbingProvider{
		inner:    inner,
		scrubber: sc,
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
