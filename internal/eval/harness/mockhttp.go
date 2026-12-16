package harness

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/bharathvbcr/Manvi/manvi/llm"
	"github.com/bharathvbcr/Manvi/manvi/llm/openaicompat"
	"github.com/bharathvbcr/Vani/internal/decide/jdtriage"
	"github.com/bharathvbcr/Vani/internal/decide/llmbackend"
	"github.com/bharathvbcr/Vani/internal/egress"
	"github.com/bharathvbcr/decide/jev"
)

const (
	decisionsPath       = "/api/alpha/decisions"
	chatCompletionsPath = "/v1" + openaicompat.ChatCompletionsPath
	mockHTTPTimeout     = 10 * time.Second
	mockMaxBodyBytes    = 2 << 20
)

// MockTransport serves recorded OpenRouter Decisions and Manvi streaming LLM
// responses on a loopback-only http.Server, with every outbound client call
// forced through an egress.Loopback Doer.
type MockTransport struct {
	srv  *http.Server
	ln   net.Listener
	url  string
	doer *countingDoer

	mu         sync.RWMutex
	openRouter map[string]OpenRouterWireReply
	llmReplies map[string]LLMWireReply

	openRouterReqs atomic.Int64
	llmReqs        atomic.Int64
}

// NewMockTransport starts a loopback-only (127.0.0.1:0) mock HTTP server wired
// to an egress.Loopback Doer.
func NewMockTransport() (*MockTransport, error) {
	lb, err := egress.NewLoopback(mockHTTPTimeout, mockMaxBodyBytes)
	if err != nil {
		return nil, fmt.Errorf("harness: loopback doer: %w", err)
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, fmt.Errorf("harness: listen 127.0.0.1: %w", err)
	}
	m := &MockTransport{
		doer:       &countingDoer{inner: lb},
		openRouter: map[string]OpenRouterWireReply{},
		llmReplies: map[string]LLMWireReply{},
	}
	mux := http.NewServeMux()
	mux.HandleFunc(decisionsPath, m.handleDecisions)
	mux.HandleFunc(chatCompletionsPath, m.handleChatCompletions)

	// Serve on the one listener already bound (httptest would bind another,
	// and panics when that fails). The deadlines bound a local client that
	// stalls mid-request; they leave room for the client's own timeout.
	srv := &http.Server{
		Handler:           mux,
		ReadHeaderTimeout: mockHTTPTimeout,
		ReadTimeout:       mockHTTPTimeout,
		WriteTimeout:      2 * mockHTTPTimeout,
		IdleTimeout:       mockHTTPTimeout,
	}
	m.srv, m.ln, m.url = srv, ln, "http://"+ln.Addr().String()
	go func() { _ = srv.Serve(ln) }()
	return m, nil
}

// Close shuts down the loopback server, closing every connection at once
// rather than waiting on a handler a stalled client holds.
func (m *MockTransport) Close() {
	if m.srv != nil {
		_ = m.srv.Close()
	}
}

// Doer returns the egress.Doer that enforces loopback-only routing and counts
// every outbound HTTP call.
func (m *MockTransport) Doer() egress.Doer { return m.doer }

// DecisionsURL returns the loopback OpenRouter Decisions endpoint URL.
func (m *MockTransport) DecisionsURL() string { return m.url + decisionsPath }

// LLMBaseURL returns the loopback Manvi OpenAI-compatible base URL.
func (m *MockTransport) LLMBaseURL() string { return m.url + "/v1" }

// Stats returns wire-transport counters for the scorecard.
func (m *MockTransport) Stats() WireStats {
	addr := ""
	if m.ln != nil {
		addr = m.ln.Addr().String()
	}
	return WireStats{
		ListenAddr:         addr,
		DoerRequests:       m.doer.requests.Load(),
		OpenRouterRequests: m.openRouterReqs.Load(),
		ManviLLMRequests:   m.llmReqs.Load(),
		ExternalRequests:   m.doer.external.Load(),
	}
}

// RegisterOpenRouter associates a posting title with a recorded OpenRouter
// Decisions wire reply.
func (m *MockTransport) RegisterOpenRouter(title string, reply OpenRouterWireReply) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.openRouter[title] = reply
}

// RegisterLLM associates a posting title with a recorded Manvi SSE streaming
// wire reply.
func (m *MockTransport) RegisterLLM(title string, reply LLMWireReply) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.llmReplies[title] = reply
}

// NewJevBackend constructs a decide/jev Backend wired to this MockTransport
// through its egress.Doer, carrying both fixture and domain_fit descriptions.
func (m *MockTransport) NewJevBackend(name string) (*jev.Backend, error) {
	descs := jdtriage.Descriptions()
	descs[jdtriage.SlotDomainFit] = jdtriage.DomainFitDescriptions()
	instr := map[string]string{
		jdtriage.SlotDomainFit: jdtriage.DomainFitPrompt,
	}
	return jev.New(jev.Config{
		Endpoint:     m.DecisionsURL(),
		Model:        "liquid/d1.3-ultra-synthetic",
		Name:         name,
		Timeout:      mockHTTPTimeout,
		MaxAttempts:  1,
		Descriptions: descs,
		Instructions: instr,
	}, m.doer)
}

// NewLLMBackend constructs an llmbackend.Backend backed by Manvi's
// openaicompat.Adapter whose HTTP transport delegates every request through
// this MockTransport's egress.Doer.
func (m *MockTransport) NewLLMBackend(name, model string) (*llmbackend.Backend, error) {
	adapter := openaicompat.New(openaicompat.Options{
		Name:             "mock-manvi",
		BaseURL:          m.LLMBaseURL(),
		DefaultMaxTokens: llmbackend.DefaultMaxTokens,
		Validate: func(req llm.Request) error {
			if req.Model != model {
				return fmt.Errorf("unknown model %q", req.Model)
			}
			return nil
		},
		Header: func() (http.Header, error) {
			return http.Header{}, nil
		},
		HeaderTimeout: mockHTTPTimeout,
		StallTimeout:  mockHTTPTimeout,
	})
	// Route Manvi's HTTP calls exclusively through egress.Doer.
	adapter.Client().HTTP = &http.Client{
		Transport: doerRoundTripper{doer: m.doer},
		Timeout:   mockHTTPTimeout,
	}
	adapter.Client().Retry.MaxAttempts = 1
	prov := &mockManviProvider{
		Adapter: adapter,
		model:   model,
	}
	return llmbackend.New(prov, llmbackend.Config{
		Model:     model,
		Name:      name,
		MaxTokens: llmbackend.DefaultMaxTokens,
		Timeout:   mockHTTPTimeout,
	})
}

func (m *MockTransport) handleDecisions(w http.ResponseWriter, r *http.Request) {
	m.openRouterReqs.Add(1)
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, mockMaxBodyBytes))
	if err != nil {
		http.Error(w, "read body failed", http.StatusBadRequest)
		return
	}
	var req struct {
		Model     string         `json:"model"`
		State     map[string]any `json:"state"`
		Questions map[string]any `json:"questions"`
	}
	if err := json.Unmarshal(body, &req); err != nil {
		http.Error(w, "invalid json", http.StatusBadRequest)
		return
	}
	stateText, _ := req.State["text"].(string)
	title := extractTitle(stateText)

	m.mu.RLock()
	reply, ok := m.openRouter[title]
	m.mu.RUnlock()
	if !ok {
		http.Error(w, fmt.Sprintf("no mock OpenRouter fixture for title %q", title), http.StatusNotFound)
		return
	}

	status := reply.HTTPStatus
	if status == 0 {
		status = http.StatusOK
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	if reply.RawBody != "" {
		_, _ = io.WriteString(w, reply.RawBody)
		return
	}
	type wireAns struct {
		Choice        string             `json:"choice"`
		Probabilities map[string]float64 `json:"probabilities,omitempty"`
		Confidence    *float64           `json:"confidence,omitempty"`
	}
	answers := make(map[string]wireAns, len(reply.Answers))
	for slot, a := range reply.Answers {
		answers[slot] = wireAns{
			Choice:        a.Choice,
			Probabilities: maps.Clone(a.Probabilities),
			Confidence:    a.Confidence,
		}
	}
	resp := struct {
		Answers map[string]wireAns `json:"answers"`
		Usage   struct {
			InputTokens int     `json:"input_tokens,omitempty"`
			Cost        float64 `json:"cost,omitempty"`
		} `json:"usage"`
	}{
		Answers: answers,
	}
	resp.Usage.InputTokens = reply.InputToks
	resp.Usage.Cost = reply.CostUSD
	_ = json.NewEncoder(w).Encode(resp)
}

func (m *MockTransport) handleChatCompletions(w http.ResponseWriter, r *http.Request) {
	m.llmReqs.Add(1)
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, mockMaxBodyBytes))
	if err != nil {
		http.Error(w, "read body failed", http.StatusBadRequest)
		return
	}
	var req struct {
		Model    string `json:"model"`
		Messages []struct {
			Role    string `json:"role"`
			Content string `json:"content"`
		} `json:"messages"`
	}
	if err := json.Unmarshal(body, &req); err != nil {
		http.Error(w, "invalid json", http.StatusBadRequest)
		return
	}
	var userText string
	for _, msg := range req.Messages {
		if msg.Role == "user" {
			userText = msg.Content
			break
		}
	}
	title := extractTitle(userText)

	m.mu.RLock()
	reply, ok := m.llmReplies[title]
	m.mu.RUnlock()
	if !ok {
		http.Error(w, fmt.Sprintf("no mock LLM fixture for title %q", title), http.StatusNotFound)
		return
	}

	status := reply.HTTPStatus
	if status == 0 {
		status = http.StatusOK
	}
	if status != http.StatusOK {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		errBody := reply.ErrorBody
		if errBody == "" {
			errBody = fmt.Sprintf(`{"error":{"message":"mock http %d"}}`, status)
		}
		_, _ = io.WriteString(w, errBody)
		return
	}

	finishReason := reply.FinishReason
	if finishReason == "" {
		finishReason = "stop"
	}
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.WriteHeader(http.StatusOK)

	flusher, _ := w.(http.Flusher)
	for i, chunk := range reply.Chunks {
		payload := map[string]any{
			"id":      fmt.Sprintf("mock-cmpl-%d", i),
			"object":  "chat.completion.chunk",
			"model":   req.Model,
			"choices": []map[string]any{{"index": 0, "delta": map[string]any{"role": "assistant", "content": chunk}}},
		}
		b, _ := json.Marshal(payload)
		_, _ = fmt.Fprintf(w, "data: %s\n\n", b)
		if flusher != nil {
			flusher.Flush()
		}
	}
	finalPayload := map[string]any{
		"id":      "mock-cmpl-final",
		"object":  "chat.completion.chunk",
		"model":   req.Model,
		"choices": []map[string]any{{"index": 0, "delta": map[string]any{}, "finish_reason": finishReason}},
		"usage":   map[string]any{"prompt_tokens": 120, "completion_tokens": 32},
	}
	b, _ := json.Marshal(finalPayload)
	_, _ = fmt.Fprintf(w, "data: %s\n\n", b)
	_, _ = fmt.Fprintf(w, "data: %s\n\n", openaicompat.DoneSentinel)
	if flusher != nil {
		flusher.Flush()
	}
}

// extractTitle extracts the posting title from jdtriage's rendered context
// ("Title: <title>\n...") whether bare or framed inside llmbackend's untrusted
// content markers.
func extractTitle(text string) string {
	for _, line := range strings.Split(text, "\n") {
		if after, ok := strings.CutPrefix(line, "Title: "); ok {
			return strings.TrimSpace(after)
		}
	}
	return ""
}

// countingDoer wraps egress.Loopback, counting total requests and flagging any
// non-loopback host attempt.
type countingDoer struct {
	inner    egress.Doer
	requests atomic.Int64
	external atomic.Int64
}

func (d *countingDoer) Do(ctx context.Context, req *http.Request) (*http.Response, error) {
	d.requests.Add(1)
	if req == nil || req.URL == nil || !egress.IsLoopbackHost(req.URL.Hostname()) {
		d.external.Add(1)
		return nil, egress.ErrNotLoopback
	}
	return d.inner.Do(ctx, req)
}

// doerRoundTripper adapts egress.Doer to http.RoundTripper so Manvi's
// transport.Client sends every HTTP request through egress.Doer.
type doerRoundTripper struct {
	doer egress.Doer
}

func (rt doerRoundTripper) RoundTrip(req *http.Request) (*http.Response, error) {
	if rt.doer == nil {
		return nil, errors.New("harness: nil egress.Doer")
	}
	return rt.doer.Do(req.Context(), req)
}

// mockManviProvider wraps openaicompat.Adapter to implement llm.Provider for
// the configured synthetic model.
type mockManviProvider struct {
	*openaicompat.Adapter
	model string
}

var _ llm.Provider = (*mockManviProvider)(nil)

func (p *mockManviProvider) Capability(model string) (llm.Capability, bool) {
	if model != p.model {
		return llm.Capability{}, false
	}
	return llm.Capability{
		Provider:        "mock-manvi",
		Model:           p.model,
		ContextWindow:   128000,
		MaxOutputTokens: 4096,
	}, true
}
