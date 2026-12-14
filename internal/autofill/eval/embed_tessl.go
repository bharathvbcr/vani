//go:build tessl && darwin && arm64

package eval

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"time"

	"github.com/bharathvbcr/Vani/internal/semantic"
)

// LiveSimilarServer serves real embeddinggemma-2 cosines over loopback for eval-runner.ts --mode live.
type LiveSimilarServer struct {
	URL    string
	srv    *http.Server
	engine *semantic.Tessl
}

// Close stops the HTTP server and closes the Tessl engine.
func (s *LiveSimilarServer) Close() error {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_ = s.srv.Shutdown(ctx)
	if s.engine != nil {
		return s.engine.Close()
	}
	return nil
}

func resolveSnapshot() (string, error) {
	if snap := os.Getenv("VANI_TESSL_SNAPSHOT"); snap != "" {
		return snap, nil
	}
	home, err := os.UserHomeDir()
	if err == nil {
		matches, _ := filepath.Glob(filepath.Join(home, ".cache", "huggingface", "hub", "models--google--embeddinggemma-2", "snapshots", "*"))
		if len(matches) == 1 {
			return matches[0], nil
		}
	}
	return "", fmt.Errorf("no embeddinggemma-2 snapshot found; set VANI_TESSL_SNAPSHOT")
}

// StartLiveSimilarServer opens embeddinggemma-2 via internal/semantic.OpenTessl and starts a loopback
// HTTP endpoint answering POST /similar with real cosines and lexical-veto tiers.
func StartLiveSimilarServer(ctx context.Context) (*LiveSimilarServer, error) {
	snap, err := resolveSnapshot()
	if err != nil {
		if os.Getenv("VANI_EMBED_REQUIRE") == "1" {
			return nil, fmt.Errorf("eval: VANI_EMBED_REQUIRE=1: %w", err)
		}
		return nil, fmt.Errorf("eval: %w", err)
	}
	openCtx, cancel := context.WithTimeout(ctx, 3*time.Minute)
	defer cancel()
	engine, err := semantic.OpenTessl(openCtx, semantic.TesslConfig{Snapshot: snap})
	if err != nil {
		return nil, fmt.Errorf("eval: open tessl: %w", err)
	}

	mux := http.NewServeMux()
	mux.HandleFunc("/similar", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		raw, err := io.ReadAll(io.LimitReader(r.Body, 1<<20))
		if err != nil {
			http.Error(w, "read body failed", http.StatusBadRequest)
			return
		}
		var req struct {
			Texts   []string `json:"texts"`
			Split   int      `json:"split"`
			Private bool     `json:"private"`
			MinCos  float64  `json:"minCos"`
		}
		if err := json.Unmarshal(raw, &req); err != nil {
			http.Error(w, "invalid json", http.StatusBadRequest)
			return
		}
		callCtx, stop := context.WithTimeout(r.Context(), 30*time.Second)
		defer stop()
		pairs, _, err := semantic.SimilarCross(callCtx, engine, nil, req.Texts, req.Split, req.MinCos)
		if err != nil {
			_ = json.NewEncoder(w).Encode(map[string]any{"available": false, "reason": err.Error()})
			return
		}
		type wirePair struct {
			A    int     `json:"a"`
			B    int     `json:"b"`
			Cos  float64 `json:"cos"`
			Tier string  `json:"tier"`
		}
		outPairs := make([]wirePair, 0, len(pairs))
		for _, p := range pairs {
			tier := semantic.TierPair(req.Texts[p.A], req.Texts[p.B], p.Cos)
			if tier == "" {
				tier = "possible"
			}
			outPairs = append(outPairs, wirePair{A: p.A, B: p.B, Cos: p.Cos, Tier: tier})
		}
		w.Header().Set("content-type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"available": true,
			"split":     req.Split,
			"private":   req.Private,
			"pairs":     outPairs,
		})
	})

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		_ = engine.Close()
		return nil, fmt.Errorf("eval: listen loopback: %w", err)
	}
	srv := &http.Server{Handler: mux, ReadHeaderTimeout: 10 * time.Second}
	go func() { _ = srv.Serve(ln) }()

	return &LiveSimilarServer{
		URL:    "http://" + ln.Addr().String() + "/similar",
		srv:    srv,
		engine: engine,
	}, nil
}
