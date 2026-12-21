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
	"slices"
	"strconv"
	"strings"
	"sync"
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
	// maxReworkTimeout bounds one live rework turn (BridgeOptions.ReworkTimeout).
	maxReworkTimeout = 10 * time.Minute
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
	// ReworkAsker, in ModeLive, answers /autofill with a real model instead of the replay.
	ReworkAsker PortalAsker
	// ReworkTimeout is the longest one live rework turn may take. It is required with
	// ReworkAsker: the server's write deadline is raised to cover it, or a slow model turn
	// would be cut off mid-reply and read by the extension as an unreachable bridge.
	ReworkTimeout time.Duration
}

// reworkRecorder captures raw live rework model replies keyed by portal and step.
type reworkRecorder struct {
	mu      sync.Mutex
	replies map[string]map[int]string
}

func newReworkRecorder() *reworkRecorder {
	return &reworkRecorder{replies: make(map[string]map[int]string)}
}

func (r *reworkRecorder) record(portal string, step int, reply string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.replies[portal] == nil {
		r.replies[portal] = make(map[int]string)
	}
	r.replies[portal][step] = reply
}

func (r *reworkRecorder) snapshot(portal string) (map[int]string, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	steps, ok := r.replies[portal]
	if !ok || len(steps) == 0 {
		return nil, false
	}
	out := make(map[int]string, len(steps))
	for k, v := range steps {
		out[k] = v
	}
	return out, true
}

// EvalBridgeServer serves deterministic /similar and /autofill loopback endpoints for
// extension/test/live-bg.ts during unpacked-extension CDP evaluation runs.
type EvalBridgeServer struct {
	SimilarURL  string
	AutofillURL string
	srv         *http.Server
	ln          net.Listener
	recorder    *reworkRecorder
}

// RecordedReworkAsker returns a PortalAsker that replays the raw live rework replies
// captured by /autofill during the browser pass, merging multi-step replies by
// prefixing each step's field IDs with "s<step>_" when step > 0 (reversing
// stepReplayReply). Replies are returned directly to autofill.Run without running
// ValidateReworkPromptContract so autofill.Check records the same rejected proposals
// the browser pass produced.
func (s *EvalBridgeServer) RecordedReworkAsker() PortalAsker {
	return func(portal string) (autofill.Asker, error) {
		if s == nil || s.recorder == nil {
			return nil, fmt.Errorf("eval bridge: no recorded rework reply for portal %q", portal)
		}
		steps, ok := s.recorder.snapshot(portal)
		if !ok {
			return nil, fmt.Errorf("eval bridge: no recorded rework reply for portal %q", portal)
		}
		reply, err := mergeRecordedReworkReplies(portal, steps)
		if err != nil {
			return nil, err
		}
		return func(_ context.Context, _, _ string, _ json.RawMessage) (string, error) {
			return reply, nil
		}, nil
	}
}

// mergeRecordedReworkReplies merges per-step recorded replies for a single portal.
// Single-step portals (step 0 only) return the raw reply verbatim. Multi-step portals
// merge step replies in ascending step order and prefix non-empty string field IDs with
// "s<step>_" for every step > 0, reversing stepReplayReply.
func mergeRecordedReworkReplies(portal string, steps map[int]string) (string, error) {
	if len(steps) == 1 {
		if raw, ok := steps[0]; ok {
			return raw, nil
		}
	}
	stepNums := make([]int, 0, len(steps))
	for step := range steps {
		stepNums = append(stepNums, step)
	}
	slices.Sort(stepNums)

	merged := make([]json.RawMessage, 0)
	for _, step := range stepNums {
		raw := steps[step]
		body := []byte(raw)
		if obj, ok := autofill.FirstObject(raw); ok {
			body = obj
		}
		var env replayFieldsEnvelope
		if err := json.Unmarshal(body, &env); err != nil {
			return "", fmt.Errorf("eval bridge: parse recorded reply for portal %q step %d: %w", portal, step, err)
		}
		prefix := ""
		if step > 0 {
			prefix = fmt.Sprintf("s%d_", step)
		}
		for _, item := range env.Fields {
			if prefix == "" {
				merged = append(merged, item)
				continue
			}
			var obj map[string]json.RawMessage
			if err := json.Unmarshal(item, &obj); err != nil {
				// Preserve malformed entries verbatim so autofill.Check rejects them identically.
				merged = append(merged, item)
				continue
			}
			if rawID, hasID := obj["id"]; hasID {
				var id string
				if err := json.Unmarshal(rawID, &id); err == nil && id != "" {
					encID, err := json.Marshal(prefix + id)
					if err != nil {
						return "", fmt.Errorf("eval bridge: marshal recorded field id: %w", err)
					}
					obj["id"] = encID
					enc, err := json.Marshal(obj)
					if err != nil {
						return "", fmt.Errorf("eval bridge: marshal recorded field: %w", err)
					}
					merged = append(merged, enc)
					continue
				}
			}
			merged = append(merged, item)
		}
	}
	out, err := json.Marshal(replayFieldsEnvelope{Fields: merged})
	if err != nil {
		return "", fmt.Errorf("eval bridge: marshal merged recorded reply for portal %q: %w", portal, err)
	}
	return string(out), nil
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

	var liveReworkAsker PortalAsker
	if opts.ReworkAsker != nil {
		if opts.Mode != ModeLive {
			return nil, fmt.Errorf("eval bridge: a live rework asker needs --mode %s, not %q", ModeLive, opts.Mode)
		}
		if opts.ReworkTimeout <= 0 || opts.ReworkTimeout > maxReworkTimeout {
			return nil, fmt.Errorf("eval bridge: live rework timeout %s outside (0, %s]", opts.ReworkTimeout, maxReworkTimeout)
		}
		liveReworkAsker = opts.ReworkAsker
	}

	recorder := newReworkRecorder()
	handler := newBridgeHandler(similarLookup, reworkReplay, opts.LiveSimilarURL, proxy, liveReworkAsker, recorder)

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, fmt.Errorf("eval bridge: listen: %w", err)
	}
	srv := newBridgeHTTPServer(handler)
	if liveReworkAsker != nil {
		// The /autofill reply is written only after the model turn ends.
		srv.WriteTimeout = max(srv.WriteTimeout, opts.ReworkTimeout+30*time.Second)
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
		recorder:    recorder,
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

// writeBridgeError writes a JSON {error, code} response for every bridge error path.
func writeBridgeError(w http.ResponseWriter, status int, code, msg string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]string{
		"error": msg,
		"code":  code,
	})
}

// loopbackOnly refuses a caller that is not on this machine, and a request whose Host is not a
// loopback name or literal (a page that rebinds its own name to 127.0.0.1 still sends its own
// name as Host). The listener binds 127.0.0.1 already; this is the second, request-level check.
func loopbackOnly(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		remote, _, err := net.SplitHostPort(r.RemoteAddr)
		if err != nil || !egress.IsLoopbackHost(remote) {
			writeBridgeError(w, http.StatusForbidden, "forbidden", "eval bridge answers loopback callers only")
			return
		}
		host := r.Host
		if h, _, err := net.SplitHostPort(host); err == nil {
			host = h
		}
		if !egress.IsLoopbackHost(host) {
			writeBridgeError(w, http.StatusMisdirectedRequest, "misdirected_request", "eval bridge answers loopback hosts only")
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

func newBridgeHandler(similarLookup map[string]SimilarReplayEntry, reworkReplay ReplayReworkFile, liveSimilarURL string, proxy *egress.Loopback, liveReworkAsker PortalAsker, recorder *reworkRecorder) http.Handler {
	mux := http.NewServeMux()

	mux.HandleFunc("/similar", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			writeBridgeError(w, http.StatusMethodNotAllowed, "method_not_allowed", "method not allowed")
			return
		}
		body, tooLarge, err := readBounded(r.Body, maxSimilarBodyBytes)
		if err != nil {
			writeBridgeError(w, http.StatusBadRequest, "bad_request", "read body failed")
			return
		}
		if tooLarge {
			writeBridgeError(w, http.StatusRequestEntityTooLarge, "request_too_large", "request too large")
			return
		}
		var req similarReq
		if err := json.Unmarshal(body, &req); err != nil {
			writeBridgeError(w, http.StatusBadRequest, "bad_request", "invalid json")
			return
		}
		if err := validSimilarReq(req); err != nil {
			writeBridgeError(w, http.StatusBadRequest, "bad_request", err.Error())
			return
		}
		if proxy != nil {
			upReq, err := http.NewRequestWithContext(r.Context(), http.MethodPost, liveSimilarURL, bytes.NewReader(body))
			if err != nil {
				writeBridgeError(w, http.StatusInternalServerError, "internal_error", "build live similar request failed")
				return
			}
			upReq.Header.Set("Content-Type", "application/json")
			upResp, err := proxy.Do(r.Context(), upReq)
			if err != nil {
				writeBridgeError(w, http.StatusBadGateway, "bad_gateway", "live similar server unreachable")
				return
			}
			defer upResp.Body.Close()
			// Read the whole reply before answering: a capped or failed read is a 502, never a
			// truncated 200 the extension would try to parse.
			reply, err := io.ReadAll(upResp.Body)
			if err != nil {
				writeBridgeError(w, http.StatusBadGateway, "bad_gateway", "live similar reply unreadable or too large")
				return
			}
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(upResp.StatusCode)
			_, _ = w.Write(reply)
			return
		}
		resp, err := answerSimilarReplay(similarLookup, req)
		if err != nil {
			writeBridgeError(w, http.StatusRequestEntityTooLarge, "request_too_large", err.Error())
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(resp)
	})

	mux.HandleFunc("/autofill", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			writeBridgeError(w, http.StatusMethodNotAllowed, "method_not_allowed", "method not allowed")
			return
		}
		portal := strings.TrimSpace(r.URL.Query().Get("portal"))
		var rawReplay json.RawMessage
		if liveReworkAsker == nil {
			var ok bool
			rawReplay, ok = reworkReplay.Portals[portal]
			if !ok {
				writeBridgeError(w, http.StatusNotFound, "bad_request", fmt.Sprintf("no recorded rework reply for portal %q", portal))
				return
			}
		}
		step := 0
		if s := strings.TrimSpace(r.URL.Query().Get("step")); s != "" {
			n, err := strconv.Atoi(s)
			if err != nil || n < 0 {
				writeBridgeError(w, http.StatusBadRequest, "bad_request", "invalid step parameter")
				return
			}
			step = n
		}
		body, err := io.ReadAll(io.LimitReader(r.Body, autofill.MaxRequestBytes+1))
		if err != nil {
			writeBridgeError(w, http.StatusBadRequest, "bad_request", "read body failed")
			return
		}
		if len(body) > autofill.MaxRequestBytes {
			writeBridgeError(w, http.StatusRequestEntityTooLarge, "request_too_large", "request too large")
			return
		}
		var req autofill.Request
		if err := json.Unmarshal(body, &req); err != nil {
			writeBridgeError(w, http.StatusBadRequest, "bad_request", "invalid autofill request json")
			return
		}
		var (
			ask           autofill.Asker
			recordedReply string
			hasLiveReply  bool
		)
		if liveReworkAsker != nil {
			rawAsk, err := liveReworkAsker(portal)
			if err != nil {
				writeBridgeError(w, http.StatusBadRequest, "bad_request", err.Error())
				return
			}
			ask = func(ctx context.Context, system, user string, schema json.RawMessage) (string, error) {
				reply, err := rawAsk(ctx, system, user, schema)
				if err != nil {
					return "", err
				}
				recordedReply = reply
				hasLiveReply = true
				return reply, nil
			}
		} else {
			reply, err := stepReplayReply(rawReplay, step)
			if err != nil {
				writeBridgeError(w, http.StatusInternalServerError, "internal_error", err.Error())
				return
			}
			reqCopy := req
			ask = func(_ context.Context, system, user string, schema json.RawMessage) (string, error) {
				if err := ValidateReworkPromptContract(system, user, schema, reply, &reqCopy); err != nil {
					return "", fmt.Errorf("eval bridge: portal %q %w", portal, err)
				}
				return reply, nil
			}
		}
		res, err := autofill.Run(r.Context(), req, ask)
		if err != nil {
			writeBridgeError(w, http.StatusBadRequest, "bad_request", err.Error())
			return
		}
		if hasLiveReply && recorder != nil {
			recorder.record(portal, step, recordedReply)
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(res)
	})

	return loopbackOnly(mux)
}
