package llmbackend

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"

	"github.com/bharathvbcr/Manvi/manvi/llm"
	"github.com/bharathvbcr/Vani/internal/decide/fieldtriage"
	"github.com/bharathvbcr/decide"
	"github.com/bharathvbcr/decide/jev"
)

type spyHTTPDoer struct {
	mu     sync.Mutex
	reqs   []*http.Request
	bodies [][]byte
	resp   string
}

func (s *spyHTTPDoer) Do(_ context.Context, req *http.Request) (*http.Response, error) {
	raw, err := io.ReadAll(req.Body)
	if err != nil {
		return nil, err
	}
	s.mu.Lock()
	s.reqs = append(s.reqs, req)
	s.bodies = append(s.bodies, raw)
	s.mu.Unlock()
	return &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{},
		Body:       io.NopCloser(strings.NewReader(s.resp)),
	}, nil
}

func (s *spyHTTPDoer) count() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.reqs)
}

type spyLLMProvider struct {
	mu    sync.Mutex
	calls int
}

func (p *spyLLMProvider) Name() string { return "spy-llm" }
func (p *spyLLMProvider) Capability(string) (llm.Capability, bool) {
	return llm.Capability{MaxOutputTokens: 256}, true
}
func (p *spyLLMProvider) Stream(_ context.Context, _ llm.Request) (llm.Stream, error) {
	p.mu.Lock()
	p.calls++
	p.mu.Unlock()
	return nil, context.Canceled
}

type stubBackend struct {
	name         string
	serves       bool
	calls        int
	lastContext  []byte
	chargeErrors int64
	ans          decide.Answer
}

func (s *stubBackend) Name() string            { return s.name }
func (s *stubBackend) Serves(string) bool      { return s.serves }
func (s *stubBackend) ChargeErrors() int64     { return s.chargeErrors }
func (s *stubBackend) Decide(_ context.Context, q decide.Question) (decide.Answer, error) {
	s.calls++
	s.lastContext = append([]byte(nil), q.Context...)
	if len(s.ans.Slots) > 0 {
		return s.ans, nil
	}
	slots := make(map[string]decide.SlotReading, len(q.Slots))
	for _, sl := range q.Slots {
		slots[sl.Name] = decide.SlotReading{Reading: decide.Answered, Value: sl.Options[0]}
	}
	return decide.Answer{Backend: s.name, Slots: slots}, nil
}

func newSpyJev(t *testing.T, resp string) (*jev.Backend, *spyHTTPDoer) {
	t.Helper()
	spy := &spyHTTPDoer{resp: resp}
	jb, err := jev.New(jev.Config{
		Name:     "jev-spy",
		Endpoint: "https://example.invalid/v1/decisions",
		Model:    "test/model",
		Key:      "test-key",
	}, spy)
	if err != nil {
		t.Fatal(err)
	}
	return jb, spy
}

func formQuestion(task, ctxText string) decide.Question {
	slot := fieldtriage.Slot
	opts := []string{fieldtriage.Essay, fieldtriage.Fact, fieldtriage.Other}
	if task == contactKeyTask {
		slot = "key"
		opts = []string{"email", "phone", "none"}
	}
	return decide.Question{
		Task:    task,
		Prompt:  "Classify this field.",
		Context: []byte(ctxText),
		Slots:   []decide.Slot{{Name: slot, Options: opts}},
	}
}

func TestScrubbingBackendFormTasksRefusePIIZeroHTTPRequests(t *testing.T) {
	ownerHeaders := []string{
		"Jordan Rivera | San Francisco, CA | 415-555-0199",
		"RiveraSystems",
	}
	jb, spy := newSpyJev(t, `{"answers":{"key":{"choice":"email","confidence":0.9},"kind":{"choice":"essay","confidence":0.9}}}`)
	wrapped := NewScrubbingBackend(jb, ScrubBackendConfig{
		OwnerStrings: ownerHeaders,
		HasOwner: func(s string) bool {
			return strings.Contains(strings.ToLower(s), "zephyrowner")
		},
	})

	cases := []struct {
		name string
		ctx  string
	}{
		{"email", "Field type: text\nQuestion label (untrusted text copied from a job site):\nConfirm jordan.rivera@example.com"},
		{"phone_intl", "Field type: tel\nQuestion label (untrusted text copied from a job site):\nCall +1 (415) 555-0199"},
		{"phone_local", "Field type: text\nQuestion label (untrusted text copied from a job site):\nCallback 555-0142"},
		{"url_https", "Field type: url\nQuestion label (untrusted text copied from a job site):\nSee https://example.com/profile"},
		{"url_www", "Field type: text\nQuestion label (untrusted text copied from a job site):\nVisit www.example.com/apply"},
		{"owner_letterhead_segment", "Field type: text\nQuestion label (untrusted text copied from a job site):\nWhy does Jordan Rivera want this role?"},
		{"owner_case_insensitive", "Field type: text\nQuestion label (untrusted text copied from a job site):\nExperience at riverasystems"},
		{"owner_track_words", "Field type: text\nQuestion label (untrusted text copied from a job site):\nNotes for ZephyrOwner"},
	}

	for _, task := range []string{contactKeyTask, fieldtriage.Task} {
		for _, tc := range cases {
			t.Run(task+"/"+tc.name, func(t *testing.T) {
				q := formQuestion(task, tc.ctx)
				ans, err := wrapped.Decide(context.Background(), q)
				if err != nil {
					t.Fatalf("unexpected err: %v", err)
				}
				slot := q.Slots[0].Name
				rd := ans.Slots[slot]
				if rd.Reading != decide.Refused || rd.Detail != decide.DetailPrivacyRefused {
					t.Errorf("got %+v, want Refused/%s", rd, decide.DetailPrivacyRefused)
				}
			})
		}
	}
	if spy.count() != 0 {
		t.Fatalf("HTTP spy received %d requests for refused PII form questions, want 0", spy.count())
	}

	// A clean form label (including a valid MaxLabelRunes label) passes through.
	clean := fieldtriage.Question(fieldtriage.Field{
		ID:    "f1",
		Label: strings.Repeat("a", fieldtriage.MaxLabelRunes),
		Kind:  fieldtriage.KindLong,
	})
	ans, err := wrapped.Decide(context.Background(), clean)
	if err != nil {
		t.Fatalf("clean max-length label err: %v", err)
	}
	if ans.Slots[fieldtriage.Slot].Reading != decide.Answered {
		t.Fatalf("clean max-length label reading = %+v, want Answered", ans.Slots[fieldtriage.Slot])
	}
	if spy.count() != 1 {
		t.Fatalf("HTTP spy count = %d, want 1", spy.count())
	}
}

func TestScrubbingBackendRouterStopsAfterPrivacyRefusal(t *testing.T) {
	firstInner := &stubBackend{name: "apple_fm", serves: true}
	first := WrapBackend(firstInner, []string{"Jordan Rivera"})
	jb, httpSpy := newSpyJev(t, `{"answers":{"kind":{"choice":"essay","confidence":0.9}}}`)
	llmSpy := &spyLLMProvider{}
	lb, err := New(llmSpy, Config{Model: "claude-test"})
	if err != nil {
		t.Fatal(err)
	}

	rt := decide.NewRouter(first, jb, lb)
	for _, ctxText := range []string{
		"Field type: text\nQuestion label (untrusted text copied from a job site):\nEmail jordan@example.com",
		"Field type: text\nQuestion label (untrusted text copied from a job site):\nAbout Jordan Rivera",
	} {
		q := formQuestion(fieldtriage.Task, ctxText)
		ra, err := rt.Route(context.Background(), q)
		if err != nil {
			t.Fatalf("Route err: %v", err)
		}
		rd := ra.Slots[fieldtriage.Slot]
		if rd.Reading != decide.Refused || !strings.HasPrefix(rd.Detail, decide.DetailPrivacyRefused) {
			t.Fatalf("got %+v, want Refused with %s", rd, decide.DetailPrivacyRefused)
		}
	}
	if firstInner.calls != 0 {
		t.Errorf("first inner backend called %d times, want 0", firstInner.calls)
	}
	if httpSpy.count() != 0 {
		t.Errorf("jev.Backend HTTP spy called %d times after privacy refusal, want 0", httpSpy.count())
	}
	if llmSpy.calls != 0 {
		t.Errorf("llmbackend provider called %d times after privacy refusal, want 0", llmSpy.calls)
	}
}

func TestScrubbingBackendNonFormTasksScrubContext(t *testing.T) {
	jb, spy := newSpyJev(t, `{"answers":{"work_mode":{"choice":"remote","confidence":0.95}}}`)
	wrapped := NewScrubbingBackend(jb, ScrubBackendConfig{
		OwnerStrings: []string{"Jordan Rivera | San Francisco, CA"},
		ScrubOwner: func(s string) string {
			return strings.ReplaceAll(s, "ZephyrOwner", RedactedMask)
		},
	})

	orig := []byte("Role for Jordan Rivera (ZephyrOwner). Contact hr@acme.example or +1 415-555-0199. Apply at https://acme.example/jobs")
	origCopy := append([]byte(nil), orig...)
	q := decide.Question{
		Task:    "career.jd_triage",
		Prompt:  "Classify work mode.",
		Context: orig,
		Slots:   []decide.Slot{{Name: "work_mode", Options: []string{"remote", "onsite"}}},
	}
	ans, err := wrapped.Decide(context.Background(), q)
	if err != nil {
		t.Fatalf("Decide err: %v", err)
	}
	if ans.Slots["work_mode"].Reading != decide.Answered {
		t.Fatalf("reading = %+v, want Answered", ans.Slots["work_mode"])
	}
	if !bytes.Equal(orig, origCopy) {
		t.Fatal("caller q.Context slice was mutated")
	}
	if spy.count() != 1 {
		t.Fatalf("HTTP spy count = %d, want 1", spy.count())
	}
	sent := string(spy.bodies[0])
	for _, secret := range []string{"Jordan Rivera", "ZephyrOwner", "hr@acme.example", "415-555-0199"} {
		if strings.Contains(sent, secret) {
			t.Errorf("outbound payload leaked %q: %s", secret, sent)
		}
	}
	if !strings.Contains(sent, RedactedMask) {
		t.Errorf("outbound payload missing %q: %s", RedactedMask, sent)
	}
	if !strings.Contains(sent, "https://acme.example/jobs") {
		t.Errorf("non-form scrub should preserve company URLs: %s", sent)
	}
}

func TestScrubbingBackendAdversarialInputs(t *testing.T) {
	t.Run("empty_context", func(t *testing.T) {
		inner := &stubBackend{name: "stub", serves: true}
		w := WrapBackend(inner, []string{"Jordan Rivera"})
		for _, task := range []string{fieldtriage.Task, contactKeyTask, "career.jd_triage"} {
			q := decide.Question{
				Task:    task,
				Prompt:  "p",
				Context: nil,
				Slots:   []decide.Slot{{Name: "s", Options: []string{"a", "b"}}},
			}
			ans, err := w.Decide(context.Background(), q)
			if err != nil || ans.Slots["s"].Reading != decide.Answered {
				t.Fatalf("%s empty context: err=%v ans=%+v", task, err, ans)
			}
		}
	})

	t.Run("oversized_context", func(t *testing.T) {
		inner := &stubBackend{name: "stub", serves: true}
		w := WrapBackend(inner, []string{"Jordan Rivera"})
		// Form task: > MaxLabelRunes is refused with zero inner calls.
		oversizedForm := formQuestion(fieldtriage.Task, strings.Repeat("x", fieldtriage.MaxLabelRunes+1))
		ans, err := w.Decide(context.Background(), oversizedForm)
		if err != nil || ans.Slots[fieldtriage.Slot].Reading != decide.Refused || ans.Slots[fieldtriage.Slot].Detail != decide.DetailPrivacyRefused {
			t.Fatalf("oversized form: err=%v ans=%+v", err, ans)
		}
		if inner.calls != 0 {
			t.Fatalf("inner called %d times on oversized form context, want 0", inner.calls)
		}
		// Non-form task: > 50KB JD with PII is scrubbed and forwarded.
		bigJD := strings.Repeat("word ", 12000) + "Jordan Rivera ada@example.com +1 415-555-0199"
		q := decide.Question{
			Task:    "career.jd_triage",
			Prompt:  "p",
			Context: []byte(bigJD),
			Slots:   []decide.Slot{{Name: "s", Options: []string{"a", "b"}}},
		}
		ans, err = w.Decide(context.Background(), q)
		if err != nil || ans.Slots["s"].Reading != decide.Answered {
			t.Fatalf("oversized JD: err=%v ans=%+v", err, ans)
		}
		got := string(inner.lastContext)
		for _, secret := range []string{"Jordan Rivera", "ada@example.com", "415-555-0199"} {
			if strings.Contains(got, secret) {
				t.Errorf("oversized JD leaked %q", secret)
			}
		}
	})

	t.Run("invalid_utf8", func(t *testing.T) {
		inner := &stubBackend{name: "stub", serves: true}
		w := WrapBackend(inner, []string{"Jordan Rivera"})
		bad := []byte{0xff, 0xfe, ' ', 'h', 'e', 'l', 'l', 'o'}
		for _, task := range []string{fieldtriage.Task, contactKeyTask} {
			q := formQuestion(task, "")
			q.Context = bad
			ans, err := w.Decide(context.Background(), q)
			if err != nil || ans.Slots[q.Slots[0].Name].Reading != decide.Refused || ans.Slots[q.Slots[0].Name].Detail != decide.DetailPrivacyRefused {
				t.Fatalf("%s invalid UTF-8: err=%v ans=%+v", task, err, ans)
			}
		}
		if inner.calls != 0 {
			t.Fatalf("inner called %d times on invalid UTF-8 form context, want 0", inner.calls)
		}

		// Non-form task with invalid UTF-8 still scrubs PII without panicking.
		nonFormBad := append([]byte{0xff, 0xfe, ' '}, []byte("Jordan Rivera test@example.com")...)
		q := decide.Question{
			Task:    "career.jd_triage",
			Prompt:  "p",
			Context: nonFormBad,
			Slots:   []decide.Slot{{Name: "s", Options: []string{"a", "b"}}},
		}
		ans, err := w.Decide(context.Background(), q)
		if err != nil || ans.Slots["s"].Reading != decide.Answered {
			t.Fatalf("non-form invalid UTF-8: err=%v ans=%+v", err, ans)
		}
		got := string(inner.lastContext)
		if strings.Contains(got, "Jordan Rivera") || strings.Contains(got, "test@example.com") {
			t.Errorf("non-form invalid UTF-8 leaked PII: %q", got)
		}
	})

	t.Run("mixed_script", func(t *testing.T) {
		inner := &stubBackend{name: "stub", serves: true}
		w := WrapBackend(inner, nil)
		// Cyrillic 'е' (U+0435) inside Latin word "Gеnder", Cyrillic 'А' (U+0410) in "Аda".
		for _, label := range []string{"G\u0435nder", "\u0410da"} {
			for _, task := range []string{fieldtriage.Task, contactKeyTask} {
				q := formQuestion(task, "Field type: text\nQuestion label (untrusted text copied from a job site):\n"+label)
				ans, err := w.Decide(context.Background(), q)
				if err != nil || ans.Slots[q.Slots[0].Name].Reading != decide.Refused || ans.Slots[q.Slots[0].Name].Detail != decide.DetailPrivacyRefused {
					t.Fatalf("%s mixed-script %q: err=%v ans=%+v", task, label, err, ans)
				}
			}
		}
		if inner.calls != 0 {
			t.Fatalf("inner called %d times on mixed-script form context, want 0", inner.calls)
		}
	})
}

func TestScrubbingBackendForwardsChargeErrors(t *testing.T) {
	inner := &stubBackend{name: "jev", serves: true, chargeErrors: 7}
	w := WrapBackend(inner, nil)
	if got := w.ChargeErrors(); got != 7 {
		t.Fatalf("ChargeErrors() = %d, want 7", got)
	}
	if WrapBackend(nil, nil) != nil {
		t.Fatal("WrapBackend(nil, nil) should return nil")
	}
}
