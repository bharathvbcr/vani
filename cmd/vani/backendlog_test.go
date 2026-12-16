package main

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"unicode/utf8"

	"github.com/bharathvbcr/Vani/internal/decide/llmbackend"
	"github.com/bharathvbcr/decide"
)

type failingBackend struct{ errs []error }

func (f *failingBackend) Name() string       { return "llm" }
func (f *failingBackend) Serves(string) bool { return true }
func (f *failingBackend) Decide(context.Context, decide.Question) (decide.Answer, error) {
	err := f.errs[0]
	if len(f.errs) > 1 {
		f.errs = f.errs[1:]
	}
	return decide.Answer{Backend: "llm"}, err
}

func TestBackendErrorsAreLoggedOnceEachAndBounded(t *testing.T) {
	var lines []string
	warnf := func(format string, a ...any) { lines = append(lines, fmt.Sprintf(format, a...)) }
	auth := errors.New("anthropic: HTTP 401 authentication_error: invalid x-api-key")
	var errs []error
	for i := 0; i < 3; i++ {
		errs = append(errs, auth)
	}
	for i := 0; i < 10; i++ {
		errs = append(errs, fmt.Errorf("distinct %d", i))
	}
	b := withoutBreaker(logErrors(&failingBackend{errs: errs}, warnf, nil))
	for i := 0; i < len(errs); i++ {
		if _, err := b.Decide(context.Background(), decide.Question{}); err == nil {
			t.Fatal("the error must pass through unchanged")
		}
	}
	if len(lines) != maxLoggedBackendErrors {
		t.Fatalf("%d lines logged, want %d: %v", len(lines), maxLoggedBackendErrors, lines)
	}
	if !strings.Contains(lines[0], "llm backend error: anthropic: HTTP 401") {
		t.Errorf("first line = %q", lines[0])
	}
	if strings.Count(strings.Join(lines, "\n"), "401") != 1 {
		t.Error("a repeated error was logged twice")
	}
	if b.Name() != "llm" || !b.Serves("x") {
		t.Error("the wrapper must keep the backend's identity")
	}
}

// The run record keeps every failed call, not only the five printed: 1,098
// refused calls left nothing but a stderr line that nobody kept.
func TestBackendErrorsAreCountedForTheRunRecord(t *testing.T) {
	sink := newBackendErrors()
	if sink.report() != nil {
		t.Fatal("a run with no failed call reports errors")
	}
	var errs []error
	for i := 0; i < 1098; i++ {
		errs = append(errs, fmt.Errorf("anthropic: http 429 (request req_%06d): rate_limit_error", i))
	}
	errs = append(errs, errors.New("openrouter: http 402: insufficient credits"))
	llm := withoutBreaker(logErrors(&failingBackend{errs: errs}, func(string, ...any) {}, sink))
	for range errs {
		llm.Decide(context.Background(), decide.Question{})
	}
	r := sink.report()
	if r == nil || len(r.Causes) != 2 || r.Unrecorded != 0 {
		t.Fatalf("report %+v", r)
	}
	if c := r.Causes[0]; c.Backend != "llm" || c.Count != 1098 || !strings.Contains(c.Example, "req_000000") {
		t.Fatalf("most frequent cause %+v; want 1098 calls with the first request id kept", c)
	}
	if r.Causes[1].Count != 1 {
		t.Fatalf("second cause %+v", r.Causes[1])
	}
}

// Distinct causes are bounded; calls past the bound are counted, never lost.
func TestBackendErrorCausesAreBounded(t *testing.T) {
	sink := newBackendErrors()
	var errs []error
	for i := 0; i < maxRecordedBackendErrors+7; i++ {
		errs = append(errs, fmt.Errorf("cause %d", i))
	}
	b := withoutBreaker(logErrors(&failingBackend{errs: errs}, func(string, ...any) {}, sink))
	for range errs {
		b.Decide(context.Background(), decide.Question{})
	}
	r := sink.report()
	if len(r.Causes) != maxRecordedBackendErrors || r.Unrecorded != 7 {
		t.Fatalf("%d causes, %d unrecorded", len(r.Causes), r.Unrecorded)
	}
}

// An oversized message is cut on a rune boundary, and a nil sink (commands
// outside a run) only prints.
func TestBackendErrorMessagesAreBoundedAndNilSinkIsSafe(t *testing.T) {
	long := strings.Repeat("é", 2*maxBackendErrorRunes)
	sink := newBackendErrors()
	logErrors(&failingBackend{errs: []error{errors.New(long)}}, func(string, ...any) {}, sink).Decide(context.Background(), decide.Question{})
	ex := sink.report().Causes[0].Example
	if n := len([]rune(ex)); n != maxBackendErrorRunes || !utf8.ValidString(ex) {
		t.Fatalf("example has %d runes, valid utf-8 %v", n, utf8.ValidString(ex))
	}
	var printed int
	nilSink := logErrors(&failingBackend{errs: []error{errors.New("x")}}, func(string, ...any) { printed++ }, nil)
	if _, err := nilSink.Decide(context.Background(), decide.Question{}); err == nil || printed != 1 {
		t.Fatalf("nil sink: err %v, %d printed", err, printed)
	}
	var none *backendErrors
	if none.report() != nil {
		t.Fatal("nil sink reports")
	}
}

// Backends are asked concurrently; the sink must count every call.
func TestBackendErrorsCountConcurrentCalls(t *testing.T) {
	sink := newBackendErrors()
	var wg sync.WaitGroup
	for g := 0; g < 8; g++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			b := withoutBreaker(logErrors(&failingBackend{errs: []error{errors.New("down")}}, func(string, ...any) {}, sink))
			for i := 0; i < 100; i++ {
				b.Decide(context.Background(), decide.Question{})
			}
		}()
	}
	wg.Wait()
	if r := sink.report(); len(r.Causes) != 1 || r.Causes[0].Count != 800 {
		t.Fatalf("report %+v", r)
	}
}

type telemetryStubBackend struct {
	name         string
	serves       bool
	authDisabled bool
	chargeErrors int64
	ans          decide.Answer
	err          error
}

func (b *telemetryStubBackend) Name() string       { return b.name }
func (b *telemetryStubBackend) Serves(string) bool { return b.serves }
func (b *telemetryStubBackend) AuthDisabled() bool { return b.authDisabled }
func (b *telemetryStubBackend) ChargeErrors() int64 {
	return b.chargeErrors
}
func (b *telemetryStubBackend) Decide(context.Context, decide.Question) (decide.Answer, error) {
	return b.ans, b.err
}

type selfUnwrapBackend struct{ name string }

func (s *selfUnwrapBackend) Name() string       { return s.name }
func (s *selfUnwrapBackend) Serves(string) bool { return true }
func (s *selfUnwrapBackend) Decide(context.Context, decide.Question) (decide.Answer, error) {
	return decide.Answer{Backend: s.name}, nil
}
func (s *selfUnwrapBackend) Unwrap() decide.Backend { return s }

type nilInnerUnwrapBackend struct{ name string }

func (n *nilInnerUnwrapBackend) Name() string       { return n.name }
func (n *nilInnerUnwrapBackend) Serves(string) bool { return true }
func (n *nilInnerUnwrapBackend) Decide(context.Context, decide.Question) (decide.Answer, error) {
	return decide.Answer{Backend: n.name}, nil
}
func (n *nilInnerUnwrapBackend) Unwrap() decide.Backend { return nil }

func TestUnwrapAndChargeErrorsThroughWrappers(t *testing.T) {
	var nilLogged *errorLogged
	if nilLogged.Unwrap() != nil {
		t.Fatal("(*errorLogged)(nil).Unwrap() != nil")
	}

	inner := &telemetryStubBackend{
		name:         "d1-ultra",
		serves:       true,
		chargeErrors: 2,
		ans: decide.Answer{
			Backend: "d1-ultra",
			Slots:   map[string]decide.SlotReading{"a": {Reading: decide.Answered, Value: "a1"}},
		},
	}
	scrubbed := llmbackend.WrapBackendScrubbing(inner, []string{"Ada Lovelace"})
	filtered := onlySlots(scrubbed, []string{"a"})
	if u, ok := filtered.(backendUnwrapper); !ok || u.Unwrap() != scrubbed {
		t.Fatalf("slotFilter.Unwrap() = %v, want scrubbed", filtered)
	}

	sink := newBackendErrors()
	logged := logErrors(filtered, func(string, ...any) {}, sink)
	if u, ok := logged.Unwrap().(backendUnwrapper); !ok || u.Unwrap() != scrubbed {
		t.Fatalf("errorLogged.Unwrap() = %T, want wrapper around scrubbed", logged.Unwrap())
	}

	q := decide.Question{
		Task:   "career.jd_triage",
		Prompt: "p",
		Slots:  []decide.Slot{{Name: "a", Options: []string{"a1", "a2"}}},
	}
	if _, err := logged.Decide(context.Background(), q); err != nil {
		t.Fatal(err)
	}
	if got := sink.stats()["d1-ultra"].ChargeErrors; got != 2 {
		t.Fatalf("ChargeErrors through slotFilter+ScrubbingBackend = %d, want 2", got)
	}

	// Incremental delta on subsequent call.
	inner.chargeErrors = 5
	if _, err := logged.Decide(context.Background(), q); err != nil {
		t.Fatal(err)
	}
	if got := sink.stats()["d1-ultra"].ChargeErrors; got != 5 {
		t.Fatalf("ChargeErrors after delta = %d, want 5", got)
	}

	// Malformed/deep wrapper chains terminate safely without panicking.
	for _, b := range []decide.Backend{
		&selfUnwrapBackend{name: "self"},
		&nilInnerUnwrapBackend{name: "nilwrap"},
		func() decide.Backend {
			var cur decide.Backend = inner
			for range maxBackendUnwrapDepth + 2 {
				cur = onlySlots(cur, []string{"a"})
			}
			return cur
		}(),
	} {
		s := newBackendErrors()
		if _, err := logErrors(b, func(string, ...any) {}, s).Decide(context.Background(), q); err != nil {
			t.Fatal(err)
		}
		if got := totalChargeErrors(s.stats()); got != 0 {
			t.Fatalf("unexpected ChargeErrors = %d for %s", got, b.Name())
		}
	}
}

func TestRouterAuthDisabledThroughAllWrappers(t *testing.T) {
	inner := &telemetryStubBackend{
		name:         "d1-ultra",
		serves:       false,
		authDisabled: true,
	}
	scrubbed := llmbackend.WrapBackendScrubbing(inner, []string{"Ada Lovelace"})
	logged := logErrors(scrubbed, func(string, ...any) {}, newBackendErrors())
	filtered := exceptSlots(logged, []string{"other"})

	ra, err := decide.NewRouter(filtered).Route(context.Background(), decide.Question{
		Task:   "career.jd_triage",
		Prompt: "p",
		Slots:  []decide.Slot{{Name: "a", Options: []string{"a1", "a2"}}},
	})
	if err != nil {
		t.Fatal(err)
	}
	got := ra.Slots["a"]
	if got.Reading != decide.NotAsked || got.NotAskedReason != decide.ReasonAuth || got.Detail != "auth;backend=d1-ultra" {
		t.Fatalf("wrapped auth-disabled slot = %+v, want NotAsked/ReasonAuth", got)
	}
}

func TestSlotFilterPreservesErrorCostAndKeepsSlotsEmpty(t *testing.T) {
	q := decide.Question{
		Task:   "career.jd_triage",
		Prompt: "p",
		Slots: []decide.Slot{
			{Name: "a", Options: []string{"a1", "a2"}},
			{Name: "b", Options: []string{"b1", "b2"}},
		},
	}

	t.Run("preserves CostUSD and non-empty ans.Backend with empty Slots", func(t *testing.T) {
		inner := &telemetryStubBackend{
			name:   "d1-ultra",
			serves: true,
			ans: decide.Answer{
				Backend: "d1-ultra-custom",
				CostUSD: 0.0042,
				Slots:   map[string]decide.SlotReading{"a": {Reading: decide.Answered, Value: "a1"}},
			},
			err: errors.New("boom"),
		}
		ans, err := onlySlots(inner, []string{"a"}).Decide(context.Background(), q)
		if err == nil {
			t.Fatal("expected error")
		}
		if ans.CostUSD != 0.0042 {
			t.Fatalf("CostUSD = %v, want 0.0042", ans.CostUSD)
		}
		if ans.Backend != "d1-ultra-custom" {
			t.Fatalf("Backend = %q, want %q", ans.Backend, "d1-ultra-custom")
		}
		if len(ans.Slots) != 0 {
			t.Fatalf("Slots = %+v, want empty on error", ans.Slots)
		}
	})

	t.Run("falls back to wrapper Name when ans.Backend is empty and accumulates in Router", func(t *testing.T) {
		inner := &telemetryStubBackend{
			name:   "d1-ultra",
			serves: true,
			ans:    decide.Answer{CostUSD: 0.0042},
			err:    errors.New("boom"),
		}
		sink := newBackendErrors()
		wrapped := exceptSlots(logErrors(llmbackend.WrapBackendScrubbing(inner, nil), func(string, ...any) {}, sink), []string{"b"})

		ans, err := wrapped.Decide(context.Background(), q)
		if err == nil {
			t.Fatal("expected error")
		}
		if ans.Backend != "d1-ultra" || ans.CostUSD != 0.0042 || len(ans.Slots) != 0 {
			t.Fatalf("direct Decide on error = %+v", ans)
		}

		ra, err := decide.NewRouter(wrapped).Route(context.Background(), q)
		if err != nil {
			t.Fatal(err)
		}
		if ra.CostUSD != 0.0042 {
			t.Fatalf("Router CostUSD = %v, want 0.0042", ra.CostUSD)
		}
	})
}
