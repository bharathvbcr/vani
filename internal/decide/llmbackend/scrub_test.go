package llmbackend

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"testing"

	"github.com/bharathvbcr/Manvi/manvi/llm"
	"github.com/bharathvbcr/Manvi/manvi/llm/budget"
	"github.com/bharathvbcr/Manvi/manvi/llm/transport"
)

func TestScrubberRedactsContactShapesAndOwnerHeaders(t *testing.T) {
	sc := NewScrubber([]string{
		"Ada Lovelace",
		"ada.lovelace@example.com | +1 415-555-0199 | linkedin.com/in/adalovelace",
		"US", // shorter than minOwnerScrubRunes, must not be scrubbed
	})
	in := "Applicant Ada Lovelace (ADA LOVELACE) at other@test.org or 650-555-0123 or linkedin.com/in/adalovelace. US role in 2021-2025 at https://acme.example/jobs."
	got := sc.Scrub(in)
	for _, forbidden := range []string{"Ada Lovelace", "ADA LOVELACE", "other@test.org", "650-555-0123", "linkedin.com/in/adalovelace"} {
		if strings.Contains(got, forbidden) {
			t.Errorf("Scrub left %q in output: %q", forbidden, got)
		}
	}
	for _, kept := range []string{"US role", "2021-2025", "https://acme.example/jobs", RedactedMask} {
		if !strings.Contains(got, kept) {
			t.Errorf("Scrub dropped %q from output: %q", kept, got)
		}
	}
	if again := sc.Scrub(got); again != got {
		t.Errorf("Scrub is not idempotent:\nfirst:  %q\nsecond: %q", got, again)
	}
}

func TestScrubFramesOnlyTouchesUntrustedBlocks(t *testing.T) {
	sc := NewScrubber([]string{"Ada Lovelace"})
	trustedPrefix := "System schema: {\"ok\":true}\nTrusted evidence: built 415-555-0199 scale demo for Ada Lovelace (trusted@example.com).\n\n"
	trustedMid := "\nMiddle trusted instructions for Ada Lovelace (mid@example.com).\n"
	trustedSuffix := "\nReply with JSON only."

	msg := trustedPrefix +
		BeginMarker + "\nQuestion: Why Acme?\nLeaked Ada Lovelace, leak@example.com, +1 415-555-0199.\n" + EndMarker +
		trustedMid +
		BeginMarker + "\nSecond untrusted block: 555-0100 and ada lovelace.\n" + EndMarker +
		trustedSuffix

	got := sc.ScrubFrames(msg)

	if !strings.HasPrefix(got, trustedPrefix+BeginMarker) {
		t.Fatalf("trusted prefix was modified:\ngot:  %q\nwant prefix: %q", got, trustedPrefix+BeginMarker)
	}
	if !strings.HasSuffix(got, EndMarker+trustedSuffix) {
		t.Fatalf("trusted suffix was modified:\ngot:  %q\nwant suffix: %q", got, EndMarker+trustedSuffix)
	}
	if !strings.Contains(got, EndMarker+trustedMid+BeginMarker) {
		t.Fatalf("trusted middle section was modified: %q", got)
	}
	for _, forbidden := range []string{"leak@example.com", "555-0100", "ada lovelace"} {
		if strings.Contains(got, forbidden) {
			t.Errorf("untrusted token %q survived ScrubFrames: %q", forbidden, got)
		}
	}
}

func TestScrubFramesUnclosedMarkerFailsClosedAndNoMarkerUnchanged(t *testing.T) {
	sc := NewScrubber([]string{"Ada Lovelace"})
	plain := "Trusted only: Ada Lovelace at ada@example.com (415-555-0199)."
	if got := sc.ScrubFrames(plain); got != plain {
		t.Errorf("text without markers changed:\ngot:  %q\nwant: %q", got, plain)
	}

	unclosed := "Trusted prefix.\n" + BeginMarker + "\nLeaked Ada Lovelace at ada@example.com"
	got := sc.ScrubFrames(unclosed)
	if !strings.HasPrefix(got, "Trusted prefix.\n"+BeginMarker) {
		t.Errorf("trusted prefix before unclosed marker changed: %q", got)
	}
	if strings.Contains(got, "Ada Lovelace") || strings.Contains(got, "ada@example.com") {
		t.Errorf("unclosed marker did not fail closed: %q", got)
	}
}

type captureProvider struct {
	lastReq llm.Request
	gated   bool
	priced  bool
}

func (c *captureProvider) Name() string { return "capture" }
func (c *captureProvider) Capability(model string) (llm.Capability, bool) {
	return llm.Capability{Provider: "capture", Model: model, MaxOutputTokens: 4096}, true
}
func (c *captureProvider) Stream(_ context.Context, req llm.Request) (llm.Stream, error) {
	c.lastReq = req
	return &oneShotStream{text: "ok"}, nil
}
func (c *captureProvider) AttemptGateSupported() bool       { return c.gated }
func (c *captureProvider) AppliedMaxTokens(llm.Request) int { return 2048 }
func (c *captureProvider) RejectionUnbilled(s int) bool     { return s == 400 }
func (c *captureProvider) ReplayableOn(a, b string) bool    { return a == b }
func (c *captureProvider) PriceOf(string) (budget.Prices, bool) {
	if !c.priced {
		return budget.Prices{}, false
	}
	return budget.Prices{Rates: budget.Rates{Input: 1000, Output: 2000, CacheWrite: 1000, CacheRead: 1000}}, true
}

type oneShotStream struct {
	text string
	done bool
}

func (s *oneShotStream) Next() (llm.Chunk, error) {
	if s.done {
		return llm.Chunk{}, io.EOF
	}
	s.done = true
	return llm.Chunk{Kind: llm.ChunkText, Text: s.text}, nil
}
func (s *oneShotStream) Response() (llm.Response, error) {
	return llm.Response{Message: llm.Message{Role: llm.RoleAssistant, Content: []llm.ContentBlock{llm.TextBlock{Text: s.text}}}}, nil
}
func (s *oneShotStream) Close() error { return nil }

func TestScrubbingProviderInterceptsStreamWithoutMutatingCallerAndForwardsContracts(t *testing.T) {
	inner := &captureProvider{gated: true, priced: true}
	wrapped := WrapScrubbing(inner, []string{"Ada Lovelace"})

	origUser := "Trusted evidence.\n" + BeginMarker + "\nAda Lovelace ada@example.com 415-555-0199\n" + EndMarker + "\nTrusted end."
	req := llm.Request{
		Model:  "test-model",
		System: "Trusted system prompt mentioning Ada Lovelace and support@example.com",
		Messages: []llm.Message{
			{Role: llm.RoleUser, Content: []llm.ContentBlock{llm.TextBlock{Text: origUser}}},
		},
	}

	reply, err := Turn(context.Background(), wrapped, req)
	if err != nil || reply != "ok" {
		t.Fatalf("Turn = (%q, %v), want (ok, nil)", reply, err)
	}
	// Caller's original request slice must not have been mutated.
	if got := req.Messages[0].Content[0].(llm.TextBlock).Text; got != origUser {
		t.Fatalf("caller request was mutated in place: %q", got)
	}
	// System prompt must be byte-for-byte unchanged.
	if inner.lastReq.System != req.System {
		t.Errorf("System prompt changed: %q", inner.lastReq.System)
	}
	sent := inner.lastReq.Messages[0].Content[0].(llm.TextBlock).Text
	for _, forbidden := range []string{"Ada Lovelace", "ada@example.com", "415-555-0199"} {
		if strings.Contains(sent, forbidden) {
			t.Errorf("PII %q reached underlying provider: %q", forbidden, sent)
		}
	}
	if !strings.HasPrefix(sent, "Trusted evidence.\n"+BeginMarker) || !strings.HasSuffix(sent, EndMarker+"\nTrusted end.") {
		t.Errorf("trusted frame boundaries altered: %q", sent)
	}

	// Verify optional Manvi/Vani provider contracts are forwarded.
	var p any = wrapped
	if g, ok := p.(transport.AttemptGatedProvider); !ok || !g.AttemptGateSupported() {
		t.Error("AttemptGateSupported not forwarded")
	}
	if r, ok := p.(budget.MaxTokensReporter); !ok || r.AppliedMaxTokens(req) != 2048 {
		t.Error("AppliedMaxTokens not forwarded")
	}
	if r, ok := p.(budget.UnbilledRejector); !ok || !r.RejectionUnbilled(400) {
		t.Error("RejectionUnbilled not forwarded")
	}
	if r, ok := p.(llm.ReasoningReplayer); !ok || !r.ReplayableOn("m", "m") || r.ReplayableOn("a", "b") {
		t.Error("ReplayableOn not forwarded")
	}
	if pr, ok := p.(budget.Pricer); !ok {
		t.Error("PriceOf not forwarded")
	} else if _, ok := pr.PriceOf("test-model"); !ok {
		t.Error("PriceOf returned false")
	}
}

// An owner string that is part of a contact (a header domain such as "ada.dev")
// must not break the contact before it is redacted: the local part of
// jordan.rivera@ada.dev is identifying on its own.
func TestScrubRedactsWholeContactWhenOwnerStringOverlapsIt(t *testing.T) {
	s := NewScrubber([]string{"ada.dev"})
	for _, in := range []string{
		"reach jordan.rivera@ada.dev today",
		"reach JORDAN.RIVERA@ADA.DEV today",
		"site ada.dev, mail jordan.rivera@ada.dev",
	} {
		got := s.Scrub(in)
		if strings.Contains(strings.ToLower(got), "jordan.rivera") || strings.Contains(strings.ToLower(got), "ada.dev") {
			t.Errorf("Scrub(%q) = %q: contact or owner string survived", in, got)
		}
		if again := s.Scrub(got); again != got {
			t.Errorf("Scrub not idempotent: %q then %q", got, again)
		}
	}
	frame := BeginMarker + "contact jordan.rivera@ada.dev" + EndMarker
	if got := s.ScrubFrames(frame); strings.Contains(got, "jordan.rivera") {
		t.Errorf("ScrubFrames leaked the local part: %q", got)
	}
}

func TestScrubberSplitsMultiWordAndPunctuationJoinedOwnerStrings(t *testing.T) {
	// The name parts come from the caller (cmd/vani jarvisContactStrings lists a
	// name's parts); NewScrubber itself never splits a string into words.
	sc := NewScrubber([]string{"Zqalpha-Zqbeta Zqgamma", "Zqalpha", "Zqbeta", "Zqgamma", "Al Bo"}) // "Al" and "Bo" are < minOwnerScrubRunes
	in := "Thanks, Zqalpha! Also Zqbeta and Zqgamma were here. Zqalphable and xzqbeta stay intact; al and bo separately too, but Al Bo together goes."
	got := sc.Scrub(in)

	for _, forbidden := range []string{"Zqalpha!", "Zqbeta ", "Zqgamma", "Al Bo"} {
		if strings.Contains(got, forbidden) {
			t.Errorf("Scrub left owner token %q in output: %q", forbidden, got)
		}
	}
	for _, kept := range []string{"Zqalphable", "xzqbeta", "al and bo separately", RedactedMask} {
		if !strings.Contains(got, kept) {
			t.Errorf("Scrub corrupted non-matching word %q in output: %q", kept, got)
		}
	}
	if again := sc.Scrub(got); again != got {
		t.Errorf("Scrub not idempotent:\nfirst:  %q\nsecond: %q", got, again)
	}
}

func TestScrubberFoldsUnicodeAccentsAndFormatCharsPreservingOffsets(t *testing.T) {
	sc := NewScrubber([]string{"Zqéda Zqgarcía", "Zqéda", "Zqgarcía", "Zqowner"})
	// Includes precomposed accents, NFD combining marks, fullwidth ASCII, mathematical bold, and U+200B zero-width space.
	in := "Hello Zq\u00e9da, Zqe\u0301da, Zqgarc\u00eda, Zqgarci\u0301a, \uFF3A\uFF51\uFF4F\uFF57\uFF4E\uFF45\uFF52, \U0001D419\U0001D42A\U0001D428\U0001D430\U0001D427\U0001D41E\U0001D42B, and Zq\u200Bow\u200Bner. Keep café and 東京."
	got := sc.Scrub(in)

	for _, forbidden := range []string{"Zqéda", "Zqe\u0301da", "Zqgarc", "\uFF3A", "\U0001D419", "\u0301", "\u200B"} {
		if strings.Contains(got, forbidden) {
			t.Errorf("Scrub left folded owner variant %q in output: %q", forbidden, got)
		}
	}
	for _, kept := range []string{"Hello ", "Keep café and 東京.", RedactedMask} {
		if !strings.Contains(got, kept) {
			t.Errorf("Scrub corrupted surrounding UTF-8 text %q in output: %q", kept, got)
		}
	}
	if !sc.MatchesOwner("Zq\u200Bowner") || !sc.MatchesOwner("Zqe\u0301da") {
		t.Error("MatchesOwner did not match folded/zero-width owner token")
	}
	if again := sc.Scrub(got); again != got {
		t.Errorf("Scrub not idempotent:\nfirst:  %q\nsecond: %q", got, again)
	}
}

func TestScrubFramesPreservesPageJSONKeysAndFieldIDsAndDecodesUnicodeEscapes(t *testing.T) {
	// Owner tokens deliberately collide with JSON member names ("title", "name", "fields")
	// and a field ID ("field_title_1") to verify JSON structure and IDs are preserved.
	sc := NewScrubber([]string{"Title Name", "Fields Zqowner", "Title", "Name", "Fields", "Zqowner"})
	pageJSON := "{\n" +
		" \"today\": \"2026-12-02\",\n" +
		" \"posting\": {\n" +
		"  \"company\": \"Acme\",\n" +
		"  \"title\": \"Staff Engineer\",\n" +
		"  \"description\": \"Role for \\u005Aqowner and Zq\\u200Bowner\"\n" +
		" },\n" +
		" \"fields\": [\n" +
		"  {\n" +
		"   \"id\": \"field_title_1\",\n" +
		"   \"question\": \"Why Acme, Zqowner?\",\n" +
		"   \"kind\": \"text\",\n" +
		"   \"name\": \"applicant_note\"\n" +
		"  }\n" +
		" ]\n" +
		"}\n"
	msg := "Review this form.\n" + BeginMarker + "\n<page>\n" + pageJSON + "</page>\n" + EndMarker
	got := sc.ScrubFrames(msg)

	if strings.Contains(got, "Zqowner") || strings.Contains(got, `\u005Aqowner`) {
		t.Fatalf("ScrubFrames leaked owner token in page JSON:\n%s", got)
	}
	// Extract <page> JSON and verify it is still valid JSON with intact keys and field ID.
	const open, shut = "<page>\n", "</page>"
	start := strings.Index(got, open)
	end := strings.LastIndex(got, shut)
	if start < 0 || end <= start {
		t.Fatalf("missing <page> wrapper:\n%s", got)
	}
	body := got[start+len(open) : end]
	var decoded struct {
		Posting struct {
			Title       string `json:"title"`
			Description string `json:"description"`
		} `json:"posting"`
		Fields []struct {
			ID       string `json:"id"`
			Question string `json:"question"`
			Name     string `json:"name"`
		} `json:"fields"`
	}
	if err := json.Unmarshal([]byte(body), &decoded); err != nil {
		t.Fatalf("scrubbed <page> is not valid JSON: %v\n%s", err, body)
	}
	if len(decoded.Fields) != 1 || decoded.Fields[0].ID != "field_title_1" {
		t.Errorf("field ID was altered: %+v", decoded.Fields)
	}
	if !strings.Contains(decoded.Posting.Description, RedactedMask) || !strings.Contains(decoded.Fields[0].Question, RedactedMask) {
		t.Errorf("expected scrubbed values in decoded page: %+v", decoded)
	}
	if again := sc.ScrubFrames(got); again != got {
		t.Errorf("ScrubFrames not idempotent on page JSON:\nfirst:  %q\nsecond: %q", got, again)
	}
}

func TestScrubberOverflowFailsClosedAndProviderReturnsError(t *testing.T) {
	owners := make([]string, maxOwnerScrubItems+1)
	for i := range owners {
		owners[i] = fmt.Sprintf("zqitem%05d", i)
	}
	sc := NewScrubber(owners)
	if !sc.Overflow() {
		t.Fatal("expected Overflow() == true")
	}

	if got := sc.Scrub(""); got != "" {
		t.Errorf("Scrub empty on overflow = %q, want empty", got)
	}
	got := sc.Scrub("arbitrary untrusted text with zqitem02000")
	if got != RedactedMask {
		t.Errorf("Scrub on overflow = %q, want %q", got, RedactedMask)
	}
	if again := sc.Scrub(got); again != got {
		t.Errorf("Scrub on overflow not idempotent: %q then %q", got, again)
	}

	trustedHead := "Trusted instructions.\n"
	trustedTail := "\nTrusted footer."
	framed := trustedHead + BeginMarker + "\nSecret zqitem02000 and everything else\n" + EndMarker + trustedTail
	scrubbed := sc.ScrubFrames(framed)
	want := trustedHead + BeginMarker + RedactedMask + EndMarker + trustedTail
	if scrubbed != want {
		t.Errorf("ScrubFrames on overflow:\ngot:  %q\nwant: %q", scrubbed, want)
	}
	if again := sc.ScrubFrames(scrubbed); again != scrubbed {
		t.Errorf("ScrubFrames on overflow not idempotent: %q then %q", scrubbed, again)
	}

	// ScrubbingProvider.Stream must refuse to forward an untrusted frame on overflow.
	inner := &captureProvider{}
	wrapped := WrapScrubbingWithScrubber(inner, sc)
	_, err := wrapped.Stream(context.Background(), llm.Request{
		Model: "test-model",
		Messages: []llm.Message{{
			Role:    llm.RoleUser,
			Content: []llm.ContentBlock{llm.TextBlock{Text: framed}},
		}},
	})
	if !errors.Is(err, ErrScrubberOverflow) {
		t.Fatalf("Stream on overflow error = %v, want ErrScrubberOverflow", err)
	}
	if len(inner.lastReq.Messages) != 0 {
		t.Fatalf("inner provider was called despite scrubber overflow")
	}
}

func TestNewScrubberPrioritizesPrimaryEntriesOverManyLetterheadSegments(t *testing.T) {
	// Put short Jarvis contact entries ahead of 300 longer letterhead segments so
	// they would have been truncated if length-sorted before applying the cap.
	entries := []string{
		"Ada",
		"Lovelace",
		"742 Evergreen Terrace",
		"linkedin.com/in/adalovelace",
	}
	for i := 0; i < 300; i++ {
		entries = append(entries, "very-long-letterhead-segment-number-"+strings.Repeat("x", 20)+string(rune('a'+i%26))+string(rune('0'+i%10)))
	}
	sc := NewScrubber(entries)
	in := "Applicant Ada Lovelace at 742 Evergreen Terrace (linkedin.com/in/adalovelace) applied."
	got := sc.Scrub(in)
	for _, forbidden := range []string{"Ada", "Lovelace", "742 Evergreen Terrace", "linkedin.com/in/adalovelace"} {
		if strings.Contains(got, forbidden) {
			t.Errorf("Scrub truncated primary entry %q: %q", forbidden, got)
		}
	}
}

// An owner string is redacted whole, and is never broken into its words: a
// letterhead location ("New York, NY") or a Jarvis country ("United States")
// would otherwise redact every "new" or "united" in a posting. Name parts are
// redacted when the source that knows a value is a name lists them
// (jarvisContactStrings in cmd/vani).
func TestScrubberDoesNotSplitOwnerStringsIntoCommonWords(t *testing.T) {
	sc := NewScrubber([]string{"Zqada Zqlove | New York, NY", "United States", "Zqada", "Zqlove"})
	in := "We ship new features weekly. United applies to us. Zqada works in New York, NY."
	got := sc.Scrub(in)
	for _, kept := range []string{"We ship new features weekly.", "United applies to us."} {
		if !strings.Contains(got, kept) {
			t.Errorf("Scrub redacted common words of an owner string: %q missing from %q", kept, got)
		}
	}
	for _, forbidden := range []string{"Zqada", "New York, NY"} {
		if strings.Contains(got, forbidden) {
			t.Errorf("Scrub left owner text %q: %q", forbidden, got)
		}
	}
	if sc.MatchesOwner("Build new tools") {
		t.Error("MatchesOwner matched a common word taken from an owner string")
	}
}
