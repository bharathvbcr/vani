package eval

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/bharathvbcr/Vani/internal/autofill"
	"github.com/bharathvbcr/Vani/internal/egress"
)

// Bounds on the loopback bridge. The browser harness is the only intended caller; these keep a
// stray or hostile local caller from tying the eval run up or exhausting memory.
const (
	maxSimilarBodyBytes  = 512 << 10
	maxSimilarTexts      = 4096
	maxSimilarReplyBytes = 1 << 20
	// maxSimilarPairs bounds the replay reply the way maxSimilarReplyBytes bounds a live one: an
	// encoded pair takes under 64 bytes, so a reply inside this count stays inside the byte cap.
	maxSimilarPairs    = maxSimilarReplyBytes / 64
	bridgeProxyTimeout = 30 * time.Second
)

// errTooManyPairs reports a replay /similar request whose matches exceed maxSimilarPairs.
var errTooManyPairs = fmt.Errorf("replay reply exceeds %d pairs", maxSimilarPairs)

// SimilarReplayEntry is one recorded cosine similarity pair in eval-similar-replay.json.
type SimilarReplayEntry struct {
	A    string  `json:"a"`
	B    string  `json:"b"`
	Cos  float64 `json:"cos"`
	Tier string  `json:"tier"`
}

// SimilarReplayFile is extension/test/fixtures/eval-similar-replay.json.
type SimilarReplayFile struct {
	Version int                  `json:"version"`
	Pairs   []SimilarReplayEntry `json:"pairs"`
}

// BridgeOptions configures the local loopback eval bridge server.
type BridgeOptions struct {
	FixturesDir       string
	Mode              string
	ReplayFile        string
	SimilarReplayFile string
	LiveSimilarURL    string
	LiveRework        bool
	ReworkAsker       autofill.Asker
	Persona           PersonaBankFile
	LiveReworkTimeout time.Duration
}

// EvalBridgeServer serves deterministic /similar and /autofill loopback endpoints for
// extension/test/live-bg.ts during unpacked-extension CDP evaluation runs.
type EvalBridgeServer struct {
	SimilarURL  string
	AutofillURL string
	srv         *http.Server
	ln          net.Listener
}

// Close shuts down the loopback bridge server.
func (s *EvalBridgeServer) Close() error {
	if s == nil || s.srv == nil {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	return s.srv.Shutdown(ctx)
}

type similarReq struct {
	Texts   []string `json:"texts"`
	Split   int      `json:"split"`
	Private bool     `json:"private"`
	MinCos  float64  `json:"minCos"`
}

type similarPair struct {
	A    int     `json:"a"`
	B    int     `json:"b"`
	Cos  float64 `json:"cos"`
	Tier string  `json:"tier"`
}

type similarResp struct {
	Available bool          `json:"available"`
	Split     int           `json:"split"`
	Private   bool          `json:"private"`
	Pairs     []similarPair `json:"pairs"`
}

// validSimilarReq refuses a malformed request with 400 instead of answering it: a split outside
// [0, len(texts)] (answered before as an empty 200, which hid a harness bug) or more texts than
// the bridge bounds (the pair loop is quadratic in them).
func validSimilarReq(req similarReq) error {
	if len(req.Texts) > maxSimilarTexts {
		return fmt.Errorf("too many texts (%d > %d)", len(req.Texts), maxSimilarTexts)
	}
	if req.Split < 0 || req.Split > len(req.Texts) {
		return fmt.Errorf("split %d outside [0, %d]", req.Split, len(req.Texts))
	}
	return nil
}

// answerSimilarReplay answers from the recorded pairs. Texts inside the request bounds can still
// match one recorded pair quadratically often, so it stops with errTooManyPairs as soon as the
// matches pass maxSimilarPairs, before the whole reply is allocated.
func answerSimilarReplay(lookup map[string]SimilarReplayEntry, req similarReq) (similarResp, error) {
	pairs := make([]similarPair, 0)
	for a := 0; a < req.Split && a < len(req.Texts); a++ {
		for b := req.Split; b < len(req.Texts); b++ {
			key := strings.ToLower(req.Texts[a]) + "\x00" + strings.ToLower(req.Texts[b])
			if hit, ok := lookup[key]; ok && hit.Cos >= req.MinCos {
				if len(pairs) >= maxSimilarPairs {
					return similarResp{}, errTooManyPairs
				}
				pairs = append(pairs, similarPair{A: a, B: b, Cos: hit.Cos, Tier: hit.Tier})
			}
		}
	}
	return similarResp{
		Available: true,
		Split:     req.Split,
		Private:   req.Private,
		Pairs:     pairs,
	}, nil
}

type replayFieldsEnvelope struct {
	Fields []json.RawMessage `json:"fields"`
}

// stepReplayReply filters a portal's recorded rework reply to a single step (stripping
// the "s<step>_" wire ID prefix used in multi-step eval-rework-replay.json so it matches
// the per-page wire IDs "a0", "a1", ... emitted by extension/src/content.ts).
func stepReplayReply(raw json.RawMessage, step int) (string, error) {
	if step <= 0 {
		return string(raw), nil
	}
	var env replayFieldsEnvelope
	if err := json.Unmarshal(raw, &env); err != nil {
		return "", fmt.Errorf("parse replay fields: %w", err)
	}
	prefix := fmt.Sprintf("s%d_", step)
	filtered := make([]json.RawMessage, 0, len(env.Fields))
	for _, item := range env.Fields {
		var obj map[string]any
		if err := json.Unmarshal(item, &obj); err != nil {
			continue
		}
		id, _ := obj["id"].(string)
		if !strings.HasPrefix(id, prefix) {
			continue
		}
		obj["id"] = strings.TrimPrefix(id, prefix)
		enc, err := json.Marshal(obj)
		if err != nil {
			return "", fmt.Errorf("marshal step replay field: %w", err)
		}
		filtered = append(filtered, enc)
	}
	out, err := json.Marshal(replayFieldsEnvelope{Fields: filtered})
	if err != nil {
		return "", fmt.Errorf("marshal step replay reply: %w", err)
	}
	return string(out), nil
}

// StartEvalBridgeServer starts a loopback-only HTTP server on 127.0.0.1:0 exposing
// POST /similar and POST /autofill for the unpacked extension test worker.
func StartEvalBridgeServer(ctx context.Context, opts BridgeOptions) (*EvalBridgeServer, error) {
	replayPath := opts.ReplayFile
	if replayPath == "" {
		replayPath = filepath.Join(opts.FixturesDir, "eval-rework-replay.json")
	}
	reworkReplay, err := readJSON[ReplayReworkFile](replayPath)
	if err != nil {
		return nil, fmt.Errorf("eval bridge: read rework replay: %w", err)
	}

	similarPath := opts.SimilarReplayFile
	if similarPath == "" {
		similarPath = filepath.Join(opts.FixturesDir, "eval-similar-replay.json")
	}
	similarReplay, err := readJSON[SimilarReplayFile](similarPath)
	if err != nil {
		return nil, fmt.Errorf("eval bridge: read similar replay: %w", err)
	}
	similarLookup := make(map[string]SimilarReplayEntry, len(similarReplay.Pairs)*2)
	for _, p := range similarReplay.Pairs {
		similarLookup[strings.ToLower(p.A)+"\x00"+strings.ToLower(p.B)] = p
		similarLookup[strings.ToLower(p.B)+"\x00"+strings.ToLower(p.A)] = p
	}

	var proxy *egress.Loopback
	if opts.Mode == ModeLive && opts.LiveSimilarURL != "" {
		u, err := url.Parse(opts.LiveSimilarURL)
		if err != nil || u.Scheme != "http" || !egress.IsLoopbackHost(u.Hostname()) || u.User != nil {
			return nil, fmt.Errorf("eval bridge: live similar URL %q is not a loopback http URL", opts.LiveSimilarURL)
		}
		proxy, err = egress.NewLoopback(bridgeProxyTimeout, maxSimilarReplyBytes)
		if err != nil {
			return nil, fmt.Errorf("eval bridge: %w", err)
		}
	}

	if opts.LiveRework && opts.ReworkAsker == nil {
		return nil, fmt.Errorf("eval bridge: LiveRework enabled without ReworkAsker")
	}
	persona := opts.Persona
	if opts.LiveRework && len(persona.PersonalValues) == 0 && opts.FixturesDir != "" {
		p, err := readJSON[PersonaBankFile](filepath.Join(opts.FixturesDir, "eval-persona-bank.json"))
		if err != nil {
			return nil, fmt.Errorf("eval bridge: read persona bank for live rework: %w", err)
		}
		persona = p
	}

	handler := newBridgeHandlerWithRework(similarLookup, reworkReplay, opts.LiveSimilarURL, proxy, liveReworkBridgeConfig{
		enabled: opts.LiveRework,
		asker:   opts.ReworkAsker,
		persona: persona,
	})

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, fmt.Errorf("eval bridge: listen: %w", err)
	}
	srv := newBridgeHTTPServer(handler)
	if opts.LiveRework {
		wt := opts.LiveReworkTimeout + 30*time.Second
		if opts.LiveReworkTimeout <= 0 {
			wt = DefaultLiveReworkTimeout + 30*time.Second
		}
		if wt > srv.WriteTimeout {
			srv.WriteTimeout = wt
		}
	}
	go func() {
		_ = srv.Serve(ln)
	}()
	go func() {
		<-ctx.Done()
		_ = srv.Close()
	}()
	base := "http://" + ln.Addr().String()
	return &EvalBridgeServer{
		SimilarURL:  base + "/similar",
		AutofillURL: base + "/autofill",
		srv:         srv,
		ln:          ln,
	}, nil
}

// newBridgeHTTPServer bounds every phase of a request: header and body reads, the reply write
// (an /autofill reply runs autofill.Run on a recorded reply, a live /similar waits on the
// loopback Tessl server), and idle keep-alives.
func newBridgeHTTPServer(h http.Handler) *http.Server {
	return &http.Server{
		Handler:           h,
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       30 * time.Second,
		WriteTimeout:      bridgeProxyTimeout + 30*time.Second,
		IdleTimeout:       60 * time.Second,
		MaxHeaderBytes:    64 << 10,
	}
}

// loopbackOnly refuses a caller that is not on this machine, and a request whose Host is not a
// loopback name or literal (a page that rebinds its own name to 127.0.0.1 still sends its own
// name as Host). The listener binds 127.0.0.1 already; this is the second, request-level check.
func loopbackOnly(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		remote, _, err := net.SplitHostPort(r.RemoteAddr)
		if err != nil || !egress.IsLoopbackHost(remote) {
			http.Error(w, "eval bridge answers loopback callers only", http.StatusForbidden)
			return
		}
		host := r.Host
		if h, _, err := net.SplitHostPort(host); err == nil {
			host = h
		}
		if !egress.IsLoopbackHost(host) {
			http.Error(w, "eval bridge answers loopback hosts only", http.StatusMisdirectedRequest)
			return
		}
		next.ServeHTTP(w, r)
	})
}

// readBounded reads at most limit bytes of body and reports whether the body was larger.
func readBounded(body io.Reader, limit int64) ([]byte, bool, error) {
	raw, err := io.ReadAll(io.LimitReader(body, limit+1))
	if err != nil {
		return nil, false, err
	}
	if int64(len(raw)) > limit {
		return nil, true, nil
	}
	return raw, false, nil
}

type liveReworkBridgeConfig struct {
	enabled bool
	asker   autofill.Asker
	persona PersonaBankFile
}

func newBridgeHandler(similarLookup map[string]SimilarReplayEntry, reworkReplay ReplayReworkFile, liveSimilarURL string, proxy *egress.Loopback) http.Handler {
	return newBridgeHandlerWithRework(similarLookup, reworkReplay, liveSimilarURL, proxy, liveReworkBridgeConfig{})
}

func newBridgeHandlerWithRework(similarLookup map[string]SimilarReplayEntry, reworkReplay ReplayReworkFile, liveSimilarURL string, proxy *egress.Loopback, liveRework liveReworkBridgeConfig) http.Handler {
	mux := http.NewServeMux()

	mux.HandleFunc("/similar", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		body, tooLarge, err := readBounded(r.Body, maxSimilarBodyBytes)
		if err != nil {
			http.Error(w, "read body failed", http.StatusBadRequest)
			return
		}
		if tooLarge {
			http.Error(w, "request too large", http.StatusRequestEntityTooLarge)
			return
		}
		var req similarReq
		if err := json.Unmarshal(body, &req); err != nil {
			http.Error(w, "invalid json", http.StatusBadRequest)
			return
		}
		if err := validSimilarReq(req); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		if proxy != nil {
			upReq, err := http.NewRequestWithContext(r.Context(), http.MethodPost, liveSimilarURL, bytes.NewReader(body))
			if err != nil {
				http.Error(w, "build live similar request failed", http.StatusInternalServerError)
				return
			}
			upReq.Header.Set("Content-Type", "application/json")
			upResp, err := proxy.Do(r.Context(), upReq)
			if err != nil {
				http.Error(w, "live similar server unreachable", http.StatusBadGateway)
				return
			}
			defer upResp.Body.Close()
			// Read the whole reply before answering: a capped or failed read is a 502, never a
			// truncated 200 the extension would try to parse.
			reply, err := io.ReadAll(upResp.Body)
			if err != nil {
				http.Error(w, "live similar reply unreadable or too large", http.StatusBadGateway)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(upResp.StatusCode)
			_, _ = w.Write(reply)
			return
		}
		resp, err := answerSimilarReplay(similarLookup, req)
		if err != nil {
			http.Error(w, err.Error(), http.StatusRequestEntityTooLarge)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(resp)
	})

	mux.HandleFunc("/autofill", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		portal := strings.TrimSpace(r.URL.Query().Get("portal"))
		var rawReplay json.RawMessage
		if !liveRework.enabled {
			var ok bool
			rawReplay, ok = reworkReplay.Portals[portal]
			if !ok {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusNotFound)
				_ = json.NewEncoder(w).Encode(map[string]any{
					"error": fmt.Sprintf("no recorded rework reply for portal %q", portal),
					"code":  "bad_request",
				})
				return
			}
		}
		step := 0
		if s := strings.TrimSpace(r.URL.Query().Get("step")); s != "" {
			n, err := strconv.Atoi(s)
			if err != nil || n < 0 {
				http.Error(w, "invalid step parameter", http.StatusBadRequest)
				return
			}
			step = n
		}
		body, err := io.ReadAll(io.LimitReader(r.Body, autofill.MaxRequestBytes+1))
		if err != nil {
			http.Error(w, "read body failed", http.StatusBadRequest)
			return
		}
		if len(body) > autofill.MaxRequestBytes {
			http.Error(w, "request too large", http.StatusRequestEntityTooLarge)
			return
		}
		var req autofill.Request
		if err := json.Unmarshal(body, &req); err != nil {
			http.Error(w, "invalid autofill request json", http.StatusBadRequest)
			return
		}
		var ask autofill.Asker
		if liveRework.enabled && liveRework.asker != nil {
			_, _, leaks, err := CheckPersonalIsolation(req, nil, liveRework.persona)
			if err != nil {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusBadRequest)
				_ = json.NewEncoder(w).Encode(map[string]any{
					"error": fmt.Sprintf("personal isolation check failed: %v", err),
					"code":  "bad_request",
				})
				return
			}
			if len(leaks) > 0 {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusBadRequest)
				_ = json.NewEncoder(w).Encode(map[string]any{
					"error": fmt.Sprintf("refusing live LLM call: %s", strings.Join(leaks, "; ")),
					"code":  "personal_leak",
				})
				return
			}
			ask = liveRework.asker
		} else {
			reply, err := stepReplayReply(rawReplay, step)
			if err != nil {
				http.Error(w, err.Error(), http.StatusInternalServerError)
				return
			}
			ask = func(_ context.Context, _, _ string, _ json.RawMessage) (string, error) {
				return reply, nil
			}
		}
		res, err := autofill.Run(r.Context(), req, ask)
		if err != nil {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusBadRequest)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"error": err.Error(),
				"code":  "bad_request",
			})
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(res)
	})

	return loopbackOnly(mux)
}
