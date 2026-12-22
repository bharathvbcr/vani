package llmbackend

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/bharathvbcr/decide"
)

type spyBackend struct {
	name   string
	serves bool
	seen   []decide.Question
}

func (s *spyBackend) Name() string { return s.name }
func (s *spyBackend) Serves(string) bool {
	return s.serves
}
func (s *spyBackend) Decide(_ context.Context, q decide.Question) (decide.Answer, error) {
	qCopy := q
	qCopy.Context = append([]byte(nil), q.Context...)
	s.seen = append(s.seen, qCopy)
	return decide.Answer{
		Backend: s.name,
		Slots:   map[string]decide.SlotReading{"k": {Reading: decide.Answered, Value: "v"}},
	}, nil
}

func TestWrapBackendScrubbingNilReturnsNil(t *testing.T) {
	if WrapBackendScrubbing(nil, []string{"Ada Lovelace"}) != nil {
		t.Fatal("WrapBackendScrubbing(nil) != nil")
	}
	if WrapBackendWithScrubber(nil, NewScrubber(nil), ScrubModeAuto) != nil {
		t.Fatal("WrapBackendWithScrubber(nil) != nil")
	}
}

func TestScrubbingBackendModesAndNoCallerMutation(t *testing.T) {
	spy := &spyBackend{name: "spy", serves: true}
	wrapped := WrapBackendScrubbing(spy, []string{"Ada", "Ada Lovelace", "github.com/adalovelace"})

	if wrapped.Name() != "spy" || !wrapped.Serves("career.form_field") {
		t.Fatalf("forwarding failed: name=%q serves=%v", wrapped.Name(), wrapped.Serves("career.form_field"))
	}

	// 1. Form-label tasks redact URLs, emails, phones, and owner strings while
	// preserving non-owner words like "adapt" and "Canada".
	for _, task := range []string{"career.contact_key", "career.form_field"} {
		raw := "Field for Ada (Ada Lovelace) https://linkedin.com/in/ada www.ada.dev ada@example.com +1 415-555-0199 adapt Canada"
		buf := []byte(raw)
		q := decide.Question{
			Task:    task,
			Prompt:  "prompt",
			Context: buf,
			Slots:   []decide.Slot{{Name: "k", Options: []string{"v"}}},
		}
		if _, err := wrapped.Decide(context.Background(), q); err != nil {
			t.Fatalf("%s: %v", task, err)
		}
		if string(buf) != raw {
			t.Fatalf("%s mutated caller Context buffer: got %q", task, string(buf))
		}
		got := string(spy.seen[len(spy.seen)-1].Context)
		for _, forbidden := range []string{"Ada", "Lovelace", "https://", "linkedin.com", "www.ada.dev", "ada@example.com", "415-555-0199"} {
			if strings.Contains(got, forbidden) {
				t.Errorf("%s leaked %q in %q", task, forbidden, got)
			}
		}
		for _, kept := range []string{"adapt", "Canada", RedactedMask} {
			if !strings.Contains(got, kept) {
				t.Errorf("%s dropped %q in %q", task, kept, got)
			}
		}
	}

	// 2. Job-description tasks preserve company URLs while redacting emails,
	// phones, and owner strings.
	jdRaw := "Join Acme at https://acme.example/jobs. Contact Ada Lovelace at ada@example.com or 650-555-0123."
	jdBuf := []byte(jdRaw)
	if _, err := wrapped.Decide(context.Background(), decide.Question{
		Task:    "career.jd_triage",
		Prompt:  "prompt",
		Context: jdBuf,
		Slots:   []decide.Slot{{Name: "k", Options: []string{"v"}}},
	}); err != nil {
		t.Fatalf("jd_triage: %v", err)
	}
	if string(jdBuf) != jdRaw {
		t.Fatalf("jd_triage mutated caller Context buffer")
	}
	jdGot := string(spy.seen[len(spy.seen)-1].Context)
	for _, forbidden := range []string{"Ada Lovelace", "ada@example.com", "650-555-0123"} {
		if strings.Contains(jdGot, forbidden) {
			t.Errorf("jd_triage leaked %q in %q", forbidden, jdGot)
		}
	}
	if !strings.Contains(jdGot, "https://acme.example/jobs") {
		t.Errorf("jd_triage dropped company URL: %q", jdGot)
	}
}

func TestScrubbingBackendAdversarialInputsAndOverflowFailClosed(t *testing.T) {
	// Malformed UTF-8 fails closed to RedactedMask.
	spy := &spyBackend{name: "spy", serves: true}
	wrapped := WrapBackendScrubbing(spy, []string{"Ada Lovelace"})
	if _, err := wrapped.Decide(context.Background(), decide.Question{
		Task:    "career.contact_key",
		Context: []byte("Ada \xff\xfe Lovelace"),
	}); err != nil {
		t.Fatal(err)
	}
	if got := string(spy.seen[0].Context); got != RedactedMask {
		t.Errorf("malformed UTF-8 = %q, want %q", got, RedactedMask)
	}

	// Empty context stays empty.
	if _, err := wrapped.Decide(context.Background(), decide.Question{
		Task:    "career.form_field",
		Context: nil,
	}); err != nil {
		t.Fatal(err)
	}
	if len(spy.seen[1].Context) != 0 {
		t.Errorf("empty context changed: %q", string(spy.seen[1].Context))
	}

	// Oversized context still scrubs PII at the tail.
	big := strings.Repeat("clean prose ", 5000) + "ada@example.com https://ada.dev/cv +1 415-555-0199 Ada Lovelace"
	if _, err := wrapped.Decide(context.Background(), decide.Question{
		Task:    "career.form_field",
		Context: []byte(big),
	}); err != nil {
		t.Fatal(err)
	}
	bigGot := string(spy.seen[2].Context)
	for _, forbidden := range []string{"ada@example.com", "https://ada.dev/cv", "415-555-0199", "Ada Lovelace"} {
		if strings.Contains(bigGot, forbidden) {
			t.Errorf("oversized context leaked %q", forbidden)
		}
	}

	// Overflow (> maxOwnerScrubItems) fails closed like IDENT_OVERFLOW.
	many := make([]string, maxOwnerScrubItems+1)
	for i := range many {
		many[i] = fmt.Sprintf("ownerterm%05d", i)
	}
	sc := NewScrubber(many)
	if !sc.Overflow() {
		t.Fatal("expected Overflow() == true past cap")
	}
	if !sc.MatchesOwner("anything") || sc.MatchesOwner("   ") || sc.MatchesOwner("") {
		t.Fatal("overflow MatchesOwner did not match IDENT_OVERFLOW semantics")
	}
	if got := sc.Scrub("clean job text"); got != RedactedMask {
		t.Errorf("overflow Scrub = %q, want %q", got, RedactedMask)
	}
	if got := sc.ScrubForm("clean label"); got != RedactedMask {
		t.Errorf("overflow ScrubForm = %q, want %q", got, RedactedMask)
	}
	overSpy := &spyBackend{name: "spy", serves: true}
	overWrapped := WrapBackendWithScrubber(overSpy, sc, ScrubModeAuto)
	if _, err := overWrapped.Decide(context.Background(), decide.Question{
		Task:    "career.form_field",
		Context: []byte("Field type: text\nQuestion label:\nWhy Acme?"),
	}); err != nil {
		t.Fatal(err)
	}
	if got := string(overSpy.seen[0].Context); got != RedactedMask {
		t.Errorf("overflow backend Decide = %q, want %q", got, RedactedMask)
	}
}

func TestScrubbingBackendUnwrap(t *testing.T) {
	var nilWrapped *ScrubbingBackend
	if got := nilWrapped.Unwrap(); got != nil {
		t.Fatalf("(*ScrubbingBackend)(nil).Unwrap() = %v, want nil", got)
	}

	inner := &spyBackend{name: "spy", serves: true}
	once := WrapBackendScrubbing(inner, []string{"Ada Lovelace"})
	if got := once.Unwrap(); got != inner {
		t.Fatalf("once.Unwrap() = %v, want inner %v", got, inner)
	}

	twice := WrapBackendScrubbing(once, []string{"Ada Lovelace"})
	if got := twice.Unwrap(); got != once {
		t.Fatalf("twice.Unwrap() = %v, want once %v", got, once)
	}
	u, ok := twice.Unwrap().(interface{ Unwrap() decide.Backend })
	if !ok || u.Unwrap() != inner {
		t.Fatalf("nested Unwrap() = %v, want inner %v", u, inner)
	}
}
