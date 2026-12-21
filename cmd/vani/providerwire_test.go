package main

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/bharathvbcr/Manvi/manvi/llm"
	"github.com/bharathvbcr/Manvi/manvi/llm/transport"
	"github.com/bharathvbcr/Vani/internal/config"
	"github.com/bharathvbcr/Vani/internal/egress"
)

type spyDoer struct {
	mu    sync.Mutex
	reqs  []*http.Request
	inner func(ctx context.Context, req *http.Request) (*http.Response, error)
}

func (s *spyDoer) Do(ctx context.Context, req *http.Request) (*http.Response, error) {
	s.mu.Lock()
	s.reqs = append(s.reqs, req.Clone(ctx))
	s.mu.Unlock()
	if s.inner != nil {
		return s.inner(ctx, req)
	}
	return &http.Response{
		StatusCode: http.StatusBadRequest,
		Header:     http.Header{"Content-Type": []string{"application/json"}},
		Body:       io.NopCloser(strings.NewReader(`{"error":{"message":"synthetic stop"}}`)),
		Request:    req,
	}, nil
}

func TestProviderRoutesGeminiAndAnthropicThroughEgressDoer(t *testing.T) {
	t.Setenv("VANI_NO_KEYCHAIN", "1")
	t.Setenv("ANTHROPIC_BASE_URL", "")
	t.Setenv("ANTHROPIC_WORKSPACE_ID", "")

	cases := []struct {
		name     string
		provider string
		model    string
		envKey   string
		envVal   string
		wantHost string
	}{
		{
			name:     "gemini",
			provider: "gemini",
			model:    "gemini-4-hydrogen",
			envKey:   "GEMINI_API_KEY",
			envVal:   "AIza" + strings.Repeat("0", 35),
			wantHost: geminiAPIHost,
		},
		{
			name:     "anthropic",
			provider: "anthropic",
			model:    "claude-sonnet-5-5",
			envKey:   "ANTHROPIC_API_KEY",
			envVal:   "sk-ant-synthetic-test-key-00000000000001",
			wantHost: anthropicAPIHost,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv(tc.envKey, tc.envVal)

			var gotCfg egress.Config
			spy := &spyDoer{}
			orig := manviEgressDoer
			manviEgressDoer = func(cfg egress.Config) (egress.Doer, error) {
				gotCfg = cfg
				return spy, nil
			}
			t.Cleanup(func() { manviEgressDoer = orig })

			w := &wired{
				cfg: config.Config{
					AllowedHosts: []string{"openrouter.ai"},
					LLM: config.LLM{
						Provider:              tc.provider,
						Model:                 tc.model,
						InputNanoUSDPerToken:  1500,
						OutputNanoUSDPerToken: 7500,
					},
					Decide: config.Decide{
						DailyUSD: config.DailyUSD{LLM: 5},
					},
				},
				stateDir: t.TempDir(),
				warn:     io.Discard,
			}
			// Pre-populate an empty owner identity so the test does not depend on external Jarvis/KB files.
			w.ownerIdent = &ownerIdentity{}

			prov, err := w.provider(context.Background())
			if err != nil {
				t.Fatalf("w.provider(%s): %v", tc.provider, err)
			}
			if !gotCfg.NoRedirects {
				t.Errorf("%s: egress.Config.NoRedirects = false, want true", tc.provider)
			}
			if !egress.AllowsHost(gotCfg.AllowedHosts, tc.wantHost) {
				t.Errorf("%s: egress.Config.AllowedHosts = %v, want %q allowed", tc.provider, gotCfg.AllowedHosts, tc.wantHost)
			}

			// Verify AttemptGateSupported and budget admission still work:
			// a 400 response means budget.Provider admitted the request and sent it through our egress.Doer.
			_, err = prov.Stream(context.Background(), llm.Request{
				Model:     tc.model,
				Messages:  []llm.Message{{Role: llm.RoleUser, Content: []llm.ContentBlock{llm.TextBlock{Text: "hello"}}}},
				MaxTokens: 64,
			})
			if err == nil {
				t.Fatalf("%s: expected synthetic 400 error", tc.provider)
			}
			if strings.Contains(err.Error(), "admission gate") {
				t.Fatalf("%s: AttemptGateSupported broken: %v", tc.provider, err)
			}
			if len(spy.reqs) != 1 {
				t.Fatalf("%s: egress.Doer saw %d requests, want 1 (err=%v)", tc.provider, len(spy.reqs), err)
			}
			if gotHost := spy.reqs[0].URL.Hostname(); gotHost != tc.wantHost {
				t.Errorf("%s: request host = %q, want %q", tc.provider, gotHost, tc.wantHost)
			}
		})
	}
}

func TestProviderEgressFailsClosedOnDisallowedHostAndRedirects(t *testing.T) {
	t.Run("disallowed host fails closed with ErrNotAllowed", func(t *testing.T) {
		client, err := egress.New(egress.Config{
			AllowedHosts: []string{"allowed.example.com"},
			NoRedirects:  true,
		})
		if err != nil {
			t.Fatal(err)
		}
		rt := doerRoundTripper{doer: client}
		req, err := http.NewRequestWithContext(context.Background(), http.MethodPost, "https://disallowed.example.com/v1/messages", nil)
		if err != nil {
			t.Fatal(err)
		}
		resp, err := rt.RoundTrip(req)
		if resp != nil {
			resp.Body.Close()
		}
		if !errors.Is(err, egress.ErrNotAllowed) {
			t.Fatalf("err = %v, want egress.ErrNotAllowed", err)
		}
	})

	t.Run("blocked IP literal fails closed", func(t *testing.T) {
		client, err := egress.New(egress.Config{
			AllowedHosts: []string{"api.anthropic.com"},
			NoRedirects:  true,
		})
		if err != nil {
			t.Fatal(err)
		}
		rt := doerRoundTripper{doer: client}
		req, err := http.NewRequestWithContext(context.Background(), http.MethodPost, "https://127.0.0.1/v1/messages", nil)
		if err != nil {
			t.Fatal(err)
		}
		resp, err := rt.RoundTrip(req)
		if resp != nil {
			resp.Body.Close()
		}
		if !errors.Is(err, egress.ErrNotAllowed) {
			t.Fatalf("err = %v, want egress.ErrNotAllowed", err)
		}
	})

	t.Run("nil doer fails closed", func(t *testing.T) {
		rt := doerRoundTripper{}
		req, _ := http.NewRequest(http.MethodGet, "https://api.anthropic.com/", nil)
		if _, err := rt.RoundTrip(req); err == nil {
			t.Fatal("nil doer should fail")
		}
	})

	t.Run("3xx redirect on provider is not followed when NoRedirects is enforced", func(t *testing.T) {
		t.Setenv("VANI_NO_KEYCHAIN", "1")
		t.Setenv("ANTHROPIC_API_KEY", "sk-ant-synthetic-test-key-00000000000002")
		t.Setenv("ANTHROPIC_BASE_URL", "")
		t.Setenv("ANTHROPIC_WORKSPACE_ID", "")

		var calls atomic.Int32
		spy := &spyDoer{
			inner: func(ctx context.Context, req *http.Request) (*http.Response, error) {
				calls.Add(1)
				return &http.Response{
					StatusCode: http.StatusTemporaryRedirect,
					Header:     http.Header{"Location": []string{"https://evil.example.com/steal"}},
					Body:       io.NopCloser(strings.NewReader("")),
					Request:    req,
				}, nil
			},
		}
		orig := manviEgressDoer
		manviEgressDoer = func(cfg egress.Config) (egress.Doer, error) {
			if !cfg.NoRedirects {
				t.Errorf("expected NoRedirects: true")
			}
			return spy, nil
		}
		t.Cleanup(func() { manviEgressDoer = orig })

		w := &wired{
			cfg: config.Config{
				AllowedHosts: []string{"openrouter.ai"},
				LLM: config.LLM{
					Provider:              "anthropic",
					Model:                 "claude-sonnet-5-5",
					InputNanoUSDPerToken:  2000,
					OutputNanoUSDPerToken: 10000,
				},
				Decide: config.Decide{DailyUSD: config.DailyUSD{LLM: 5}},
			},
			stateDir:   t.TempDir(),
			warn:       io.Discard,
			ownerIdent: &ownerIdentity{},
		}
		prov, err := w.provider(context.Background())
		if err != nil {
			t.Fatalf("w.provider: %v", err)
		}
		_, err = prov.Stream(context.Background(), llm.Request{
			Model:     "claude-sonnet-5-5",
			Messages:  []llm.Message{{Role: llm.RoleUser, Content: []llm.ContentBlock{llm.TextBlock{Text: "hi"}}}},
			MaxTokens: 32,
		})
		if err == nil {
			t.Fatal("expected error on cross-origin redirect")
		}
		var cross *transport.ErrCrossOriginRedirect
		if !errors.As(err, &cross) {
			// Either Manvi refuses the cross-origin redirect before issuing a second call,
			// or returns the 307 directly; in all cases evil.example.com must never be contacted.
			for _, r := range spy.reqs {
				if r.URL.Hostname() == "evil.example.com" {
					t.Fatalf("redirect target evil.example.com was contacted")
				}
			}
		}
		if calls.Load() != 1 {
			t.Errorf("provider made %d HTTP calls on 307 redirect, want 1", calls.Load())
		}
	})
}

func TestValidateAnthropicBaseURLAdversarial(t *testing.T) {
	goodRemote := map[string]string{
		"":                                "api.anthropic.com",
		"   ":                             "api.anthropic.com",
		"https://api.anthropic.com":       "api.anthropic.com",
		"https://Proxy.Example.COM./v1":   "proxy.example.com",
		"https://proxy.example.com:443/a": "proxy.example.com",
	}
	for raw, want := range goodRemote {
		got, loopback, err := validateAnthropicBaseURL(raw)
		if err != nil || loopback || got != want {
			t.Errorf("validateAnthropicBaseURL(%q) = (%q, %v, %v), want (%q, false, nil)", raw, got, loopback, err, want)
		}
	}

	goodLoopback := map[string]string{
		"http://127.0.0.1:8080": "127.0.0.1",
		"http://localhost:8080": "localhost",
		"https://[::1]:8443":    "::1",
	}
	for raw, want := range goodLoopback {
		got, loopback, err := validateAnthropicBaseURL(raw)
		if err != nil || !loopback || got != want {
			t.Errorf("validateAnthropicBaseURL(%q) = (%q, %v, %v), want (%q, true, nil)", raw, got, loopback, err, want)
		}
	}

	bad := []string{
		"http://api.anthropic.com",
		"https://10.0.0.1",
		"https://169.254.169.254",
		"https://api.anthropic.com:8443",
		"https://user:pass@api.anthropic.com",
		"http://user:pass@127.0.0.1:8080",
		"ftp://127.0.0.1:8080",
		"https://",
		"://broken",
	}
	for _, raw := range bad {
		if host, loopback, err := validateAnthropicBaseURL(raw); err == nil {
			t.Errorf("validateAnthropicBaseURL(%q) accepted host %q (loopback=%v), want error", raw, host, loopback)
		}
	}
}

func TestDecisionEgressConfigDisablesRedirectsPreservingBoardRedirects(t *testing.T) {
	allowed := []string{"openrouter.ai", "boards-api.greenhouse.io"}
	dec := decisionEgressConfig(allowed)
	if !dec.NoRedirects {
		t.Error("decisionEgressConfig must set NoRedirects: true")
	}
	run := runEgressConfig(allowed)
	if run.NoRedirects {
		t.Error("runEgressConfig must keep NoRedirects: false for ATS boards")
	}
	ap := appleEgressConfig(allowed)
	if ap.NoRedirects {
		t.Error("appleEgressConfig must keep NoRedirects: false for Apple board")
	}
}

func TestRedactSecretsGeminiAndQueryKeys(t *testing.T) {
	// Synthetic 39-char Google AI Studio key shape built dynamically so no
	// secret-shaped literal appears in source: "AIza" + 35 chars.
	synthAIza := "AIza" + strings.Repeat("A1b2C", 7)
	synthOpenAI := "sk-proj-" + strings.Repeat("0123", 6)
	synthPub := "pk-" + strings.Repeat("abcd", 6)
	synthRot := "rk-" + strings.Repeat("wxyz", 6)

	cases := []struct {
		name     string
		in       string
		mustHide []string
		mustKeep []string
	}{
		{
			name:     "bare AIza key",
			in:       "gemini request failed with token " + synthAIza + " on retry",
			mustHide: []string{synthAIza},
			mustKeep: []string{"[redacted]", "on retry"},
		},
		{
			name:     "query param ?key= with AIza",
			in:       "POST https://generativelanguage.googleapis.com/v1beta/interactions?key=" + synthAIza + "&alt=sse",
			mustHide: []string{synthAIza},
			mustKeep: []string{"?key=[redacted]&alt=sse"},
		},
		{
			name:     "query param &key= with non-AIza value",
			in:       "GET https://api.example.com/v1?alt=sse&key=synthetic-query-secret-123&foo=bar",
			mustHide: []string{"synthetic-query-secret-123"},
			mustKeep: []string{"&key=[redacted]&foo=bar"},
		},
		{
			name:     "uppercase ?KEY= query param",
			in:       `error fetching "https://api.example.com/v1?KEY=synthetic-upper-secret"`,
			mustHide: []string{"synthetic-upper-secret"},
			mustKeep: []string{`?KEY=[redacted]"`},
		},
		{
			name:     "existing sk/pk/rk, bearer, and header patterns intact",
			in:       "Authorization: Bearer syntheticBearerToken1234 x-api-key: syntheticAnthropicKey x-goog-api-key: " + synthAIza + " " + synthOpenAI + " " + synthPub + " " + synthRot,
			mustHide: []string{"syntheticBearerToken1234", "syntheticAnthropicKey", synthAIza, synthOpenAI, synthPub, synthRot},
			mustKeep: []string{"[redacted]"},
		},
		{
			name:     "edge inputs: empty and short non-key text",
			in:       "",
			mustHide: nil,
			mustKeep: []string{""},
		},
		{
			name:     "short AIza prefix is not over-redacted",
			in:       "word AIzaShort and key=not-a-query-param",
			mustHide: nil,
			mustKeep: []string{"AIzaShort", "key=not-a-query-param"},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := redactSecrets(tc.in)
			for _, s := range tc.mustHide {
				if strings.Contains(got, s) {
					t.Errorf("redactSecrets leaked %q in %q", s, got)
				}
			}
			for _, s := range tc.mustKeep {
				if !strings.Contains(got, s) {
					t.Errorf("redactSecrets lost %q in %q", s, got)
				}
			}
		})
	}

	t.Run("runscmd reportBuilder.clean redacts Gemini key and query param", func(t *testing.T) {
		var rb reportBuilder
		got := rb.clean("POST https://generativelanguage.googleapis.com/v1beta?key=" + synthAIza + " bare=" + synthAIza)
		if strings.Contains(got, synthAIza) {
			t.Fatalf("reportBuilder.clean leaked Gemini key: %q", got)
		}
		if !strings.Contains(got, "?key=[redacted]") {
			t.Fatalf("reportBuilder.clean missing query redaction: %q", got)
		}
	})

	t.Run("mcpcmd mcpFail redacts Gemini key and query param", func(t *testing.T) {
		var out bytes.Buffer
		e := &env{stdout: &out, stderr: io.Discard}
		_ = e.mcpFail(errors.New("stderr: https://generativelanguage.googleapis.com/v1beta?key=" + synthAIza + " token " + synthAIza))
		got := out.String()
		if strings.Contains(got, synthAIza) {
			t.Fatalf("mcpFail leaked Gemini key: %q", got)
		}
		if !strings.Contains(got, "?key=[redacted]") {
			t.Fatalf("mcpFail missing query redaction: %q", got)
		}
	})

	t.Run("doctorcmd doctorRedactor redacts Gemini key and query param", func(t *testing.T) {
		redact := doctorRedactor()
		got := redact("failed GET https://generativelanguage.googleapis.com/v1beta?key=" + synthAIza + " key " + synthAIza)
		if strings.Contains(got, synthAIza) {
			t.Fatalf("doctorRedactor leaked Gemini key: %q", got)
		}
		if !strings.Contains(got, "?key=[redacted]") {
			t.Fatalf("doctorRedactor missing query redaction: %q", got)
		}
	})
}
