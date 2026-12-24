package main

import (
	"context"
	"errors"
	"io"
	"net/http"
	"path/filepath"
	"strings"
	"time"

	"github.com/bharathvbcr/Manvi/manvi/llm"
	"github.com/bharathvbcr/Manvi/manvi/llm/budget"
	"github.com/bharathvbcr/Manvi/manvi/llm/transport"
)

// scriptedRate is the scripted provider's price of a token in nano-USD, and so
// the smallest amount chargeLLM can record.
const scriptedRate = 1000

// chargeLLM records usd against today's language-model cap in Manvi's own
// ledger format, by metering one scripted answer that costs it. The ledger's
// direct calls are newer than the Manvi scripts/deps.lock pins; its metered
// provider is in both.
func chargeLLM(ctx context.Context, l layout, now time.Time, usd float64) error {
	path := filepath.Join(l.state(), "budget", "llm-"+now.UTC().Format("2006-01-02")+".json")
	led, err := budget.Open(ctx, path, 1000*1e9)
	if err != nil {
		return err
	}
	p := &budget.Provider{Inner: scriptedProvider{tokens: int(usd * 1e9 / scriptedRate)}, Ledger: led}
	s, err := p.Stream(ctx, llm.Request{Model: demoResumeModel})
	if err != nil {
		return err
	}
	_, err = s.Response()
	return errors.Join(err, s.Close())
}

// scriptedProvider answers one request with nothing and reports tokens of usage.
// Its one attempt goes through Manvi's transport, which is what the ledger
// admits, over a round tripper that opens no connection.
type scriptedProvider struct{ tokens int }

func (scriptedProvider) Name() string               { return "anthropic" }
func (scriptedProvider) AttemptGateSupported() bool { return true }

func (p scriptedProvider) Capability(model string) (llm.Capability, bool) {
	return llm.Capability{Provider: p.Name(), Model: model, ContextWindow: 1_000_000, MaxOutputTokens: p.tokens}, p.tokens > 1
}

func (scriptedProvider) PriceOf(string) (budget.Prices, bool) {
	return budget.Prices{Rates: budget.Rates{Input: scriptedRate, Output: scriptedRate, CacheWrite: scriptedRate, CacheRead: scriptedRate}}, true
}

func (p scriptedProvider) Stream(ctx context.Context, _ llm.Request) (llm.Stream, error) {
	c := transport.New(p.Name(), "https://demo.invalid", func() (http.Header, error) { return http.Header{}, nil })
	c.HTTP = &http.Client{Transport: noNetwork{}}
	resp, err := c.Post(ctx, "/demo", struct{}{})
	if err != nil {
		return nil, err
	}
	return scriptedStream{tokens: p.tokens}, resp.Body.Close()
}

// noNetwork answers every request with an empty 200.
type noNetwork struct{}

func (noNetwork) RoundTrip(r *http.Request) (*http.Response, error) {
	if r.Body != nil {
		_ = r.Body.Close()
	}
	return &http.Response{StatusCode: http.StatusOK, Status: "200 OK", Header: http.Header{}, Body: io.NopCloser(strings.NewReader("{}")), Request: r}, nil
}

type scriptedStream struct{ tokens int }

func (scriptedStream) Next() (llm.Chunk, error) { return llm.Chunk{}, io.EOF }
func (scriptedStream) Close() error             { return nil }
func (s scriptedStream) Response() (llm.Response, error) {
	return llm.Response{StopReason: llm.StopEndTurn, Usage: llm.Usage{InputTokens: 1, OutputTokens: s.tokens - 1}}, nil
}
