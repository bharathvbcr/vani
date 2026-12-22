package main

import (
	"bufio"
	"encoding/json"
	"net"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"

	"github.com/bharathvbcr/Vani/internal/config"
	"github.com/bharathvbcr/Vani/internal/decide/jdtriage"
)

// fakeLappiAgent listens on a short Unix socket and answers each routed Lappi
// triage slot with its first option (or abstains when abstain[slot] is true).
func fakeLappiAgent(t *testing.T, abstain map[string]bool) (string, *atomic.Int64) {
	t.Helper()
	dir, err := os.MkdirTemp("", "vl-*")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	sock := filepath.Join(dir, "l.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	firstOpt := map[string]string{}
	for _, s := range jdtriage.Slots {
		firstOpt[s.Name] = s.Options[0].Value
	}
	var calls atomic.Int64
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go func() {
				defer func() { _ = conn.Close() }()
				line, err := bufio.NewReader(conn).ReadBytes('\n')
				if err != nil {
					return
				}
				var req struct {
					Slots []struct {
						Name string `json:"name"`
					} `json:"slots"`
				}
				if json.Unmarshal(line, &req) != nil || len(req.Slots) != 1 {
					return
				}
				calls.Add(1)
				name := req.Slots[0].Name
				var out string
				if abstain[name] {
					out = `{"status":"ok","schema_version":1,"backend":"qd-metal/test","degraded":false,"slots":{"` + name + `":{"value":null,"conformal_set":null,"score":0.01,"noul":true,"degraded":false}}}`
				} else {
					v := firstOpt[name]
					out = `{"status":"ok","schema_version":1,"backend":"qd-metal/test","degraded":false,"slots":{"` + name + `":{"value":"` + v + `","conformal_set":["` + v + `"],"score":0.9,"noul":false,"degraded":false}}}`
				}
				_, _ = conn.Write([]byte(out + "\n"))
			}()
		}
	}()
	return sock, &calls
}

// lappiPrimaryConfig returns a valid config whose Stage 1 triage backend is
// Lappi on sock (no OpenRouter, no LLM).
func lappiPrimaryConfig(t *testing.T, sock string) config.Config {
	t.Helper()
	clearKeys(t)
	cfg := config.Default()
	cfg.Decide.OpenRouterModel = ""
	cfg.LLM = config.LLM{}
	cfg.Decide.Lappi = &config.Lappi{Socket: sock, Primary: true}
	cfg.Watchlist = nil
	if err := cfg.Validate(); err != nil {
		t.Fatal(err)
	}
	return cfg
}
