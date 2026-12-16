package eval_test

import (
	"context"
	"encoding/json"
	"io"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/bharathvbcr/Manvi/manvi/llm"
	"github.com/bharathvbcr/Vani/internal/autofill/eval"
)

type fakeLLMProvider struct {
	name  string
	reply string
	delay time.Duration
	calls atomic.Int32
}

type fakeStream struct {
	ctx   context.Context
	reply string
	delay time.Duration
	done  bool
	err   error
}

func (s *fakeStream) Next() (llm.Chunk, error) {
	if s.delay > 0 && !s.done {
		select {
		case <-time.After(s.delay):
		case <-s.ctx.Done():
			s.done = true
			s.err = s.ctx.Err()
			return llm.Chunk{}, s.err
		}
	}
	s.done = true
	return llm.Chunk{}, io.EOF
}

func (s *fakeStream) Response() (llm.Response, error) {
	if s.err != nil {
		return llm.Response{}, s.err
	}
	return llm.Response{
		Message: llm.Message{
			Role:    llm.RoleAssistant,
			Content: []llm.ContentBlock{llm.TextBlock{Text: s.reply}},
		},
		StopReason: llm.StopEndTurn,
	}, nil
}

func (s *fakeStream) Close() error { return nil }

func (f *fakeLLMProvider) Name() string { return f.name }

func (f *fakeLLMProvider) Capability(model string) (llm.Capability, bool) {
	return llm.Capability{
		Provider:          f.name,
		Model:             model,
		ContextWindow:     128000,
		MaxOutputTokens:   16384,
		SupportsStreaming: true,
	}, true
}

func (f *fakeLLMProvider) Stream(ctx context.Context, _ llm.Request) (llm.Stream, error) {
	f.calls.Add(1)
	return &fakeStream{ctx: ctx, reply: f.reply, delay: f.delay}, nil
}

func TestLiveReworkAskerEnforcesBudgetPIIAndTimeout(t *testing.T) {
	fake := &fakeLLMProvider{
		name:  "fake",
		reply: `{"fields":[]}`,
	}
	ask, err := eval.NewLiveReworkAsker(eval.LiveReworkConfig{
		Provider:       "anthropic",
		Model:          "claude-haiku-4-5-20251001",
		MaxRequests:    2,
		RequestTimeout: 2 * time.Second,
		Persona:        samplePersona(),
		CustomProvider: fake,
	})
	if err != nil {
		t.Fatalf("NewLiveReworkAsker: %v", err)
	}

	// 1. PII leak is blocked before hitting the provider.
	if _, err := ask(context.Background(), "sys", "applicant email is alex.sample@example.invalid", json.RawMessage(`{}`)); err == nil || !strings.Contains(err.Error(), "personal value") {
		t.Fatalf("expected PII leak to be refused, got %v", err)
	}
	if fake.calls.Load() != 0 {
		t.Fatalf("provider should not have been called on PII leak, calls=%d", fake.calls.Load())
	}

	// 2. Clean calls succeed up to MaxRequests.
	for i := range 2 {
		out, err := ask(context.Background(), "sys", "safe prompt", json.RawMessage(`{}`))
		if err != nil {
			t.Fatalf("call %d failed: %v", i+1, err)
		}
		if out != `{"fields":[]}` {
			t.Fatalf("call %d got %q", i+1, out)
		}
	}

	// 3. Call exceeding MaxRequests is refused before hitting the provider.
	if _, err := ask(context.Background(), "sys", "safe prompt", json.RawMessage(`{}`)); err == nil || !strings.Contains(err.Error(), "budget exceeded") {
		t.Fatalf("expected budget exceeded error, got %v", err)
	}
	if fake.calls.Load() != 2 {
		t.Fatalf("provider calls=%d, want 2", fake.calls.Load())
	}

	// 4. Slow provider hits per-request timeout.
	slow := &fakeLLMProvider{name: "slow", reply: `{"fields":[]}`, delay: 500 * time.Millisecond}
	slowAsk, err := eval.NewLiveReworkAsker(eval.LiveReworkConfig{
		Provider:       "anthropic",
		Model:          "claude-haiku-4-5-20251001",
		MaxRequests:    2,
		RequestTimeout: 50 * time.Millisecond,
		Persona:        samplePersona(),
		CustomProvider: slow,
	})
	if err != nil {
		t.Fatalf("NewLiveReworkAsker(slow): %v", err)
	}
	if _, err := slowAsk(context.Background(), "sys", "safe prompt", json.RawMessage(`{}`)); err == nil {
		t.Fatalf("expected timeout error from slow provider")
	}
}
