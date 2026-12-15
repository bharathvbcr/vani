package eval

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/bharathvbcr/Vani/internal/autofill"
)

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

func answerSimilarReplay(lookup map[string]SimilarReplayEntry, req similarReq) similarResp {
	pairs := make([]similarPair, 0)
	for a := 0; a < req.Split && a < len(req.Texts); a++ {
		for b := req.Split; b < len(req.Texts); b++ {
			key := strings.ToLower(req.Texts[a]) + "\x00" + strings.ToLower(req.Texts[b])
			if hit, ok := lookup[key]; ok && hit.Cos >= req.MinCos {
				pairs = append(pairs, similarPair{A: a, B: b, Cos: hit.Cos, Tier: hit.Tier})
			}
		}
	}
	return similarResp{
		Available: true,
		Split:     req.Split,
		Private:   req.Private,
		Pairs:     pairs,
	}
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

	proxyClient := &http.Client{Timeout: 30 * time.Second}
	mux := http.NewServeMux()

	mux.HandleFunc("/similar", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		body, err := io.ReadAll(io.LimitReader(r.Body, 512<<10))
		if err != nil {
			http.Error(w, "read body failed", http.StatusBadRequest)
			return
		}
		if opts.Mode == ModeLive && opts.LiveSimilarURL != "" {
			upReq, err := http.NewRequestWithContext(r.Context(), http.MethodPost, opts.LiveSimilarURL, bytes.NewReader(body))
			if err != nil {
				http.Error(w, err.Error(), http.StatusInternalServerError)
				return
			}
			upReq.Header.Set("Content-Type", "application/json")
			upResp, err := proxyClient.Do(upReq)
			if err != nil {
				http.Error(w, err.Error(), http.StatusBadGateway)
				return
			}
			defer upResp.Body.Close()
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(upResp.StatusCode)
			_, _ = io.Copy(w, io.LimitReader(upResp.Body, 1<<20))
			return
		}
		var req similarReq
		if err := json.Unmarshal(body, &req); err != nil {
			http.Error(w, "invalid json", http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(answerSimilarReplay(similarLookup, req))
	})

	mux.HandleFunc("/autofill", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		portal := strings.TrimSpace(r.URL.Query().Get("portal"))
		rawReplay, ok := reworkReplay.Portals[portal]
		if !ok {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusNotFound)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"error": fmt.Sprintf("no recorded rework reply for portal %q", portal),
				"code":  "bad_request",
			})
			return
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
		reply, err := stepReplayReply(rawReplay, step)
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		ask := func(_ context.Context, _, _ string, _ json.RawMessage) (string, error) {
			return reply, nil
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

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, fmt.Errorf("eval bridge: listen: %w", err)
	}
	srv := &http.Server{
		Handler:           mux,
		ReadHeaderTimeout: 10 * time.Second,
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
