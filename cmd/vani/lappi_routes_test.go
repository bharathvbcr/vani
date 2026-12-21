package main

import (
	"bufio"
	"context"
	"encoding/base64"
	"encoding/json"
	"net"
	"path/filepath"
	"strings"
	"testing"

	"github.com/bharathvbcr/Vani/internal/config"
	"github.com/bharathvbcr/Vani/internal/decide/jdtriage"
	"github.com/bharathvbcr/Vani/internal/decide/kbmatch"
	"github.com/bharathvbcr/Vani/internal/posting"
	"github.com/bharathvbcr/Vani/internal/semantic"
)

func TestLappiTriageRoutesOptInDomainFit(t *testing.T) {
	// Default (v1-4slot): 4 routes, domain_fit omitted even when Decide.DomainFit is false.
	d := config.Decide{Lappi: &config.Lappi{}}
	routes := lappiTriageRoutes(d)
	if len(routes) != len(jdtriage.Families) {
		t.Fatalf("default routes = %d, want %d", len(routes), len(jdtriage.Families))
	}
	for _, r := range routes {
		if r.Slot == jdtriage.SlotDomainFit {
			t.Fatalf("domain_fit must not be routed by default")
		}
	}

	// Decide.DomainFit alone without v2-5slot keeps v1-4slot byte-identical.
	d.DomainFit = true
	routes = lappiTriageRoutes(d)
	if len(routes) != len(jdtriage.Families) {
		t.Fatalf("domain_fit without v2-5slot routes = %d, want %d", len(routes), len(jdtriage.Families))
	}

	// v2-5slot without Decide.DomainFit still keeps 4 routes.
	d.DomainFit = false
	d.Lappi.SlotContract = config.LappiSlotContractV2
	routes = lappiTriageRoutes(d)
	if len(routes) != len(jdtriage.Families) {
		t.Fatalf("v2-5slot without domain_fit routes = %d, want %d", len(routes), len(jdtriage.Families))
	}

	// Opt-in: Decide.DomainFit + v2-5slot appends the 5th domain_fit route.
	d.DomainFit = true
	routes = lappiTriageRoutes(d)
	if len(routes) != len(jdtriage.Families)+1 {
		t.Fatalf("v2-5slot + domain_fit routes = %d, want %d", len(routes), len(jdtriage.Families)+1)
	}
	last := routes[len(routes)-1]
	if last.Task != jdtriage.Task || last.Slot != jdtriage.SlotDomainFit || last.Family != jdtriage.FamilyDomainFit || last.Question != jdtriage.DomainFitPrompt {
		t.Fatalf("unexpected domain_fit route: %+v", last)
	}
}

func TestConfigAllowsKBMatchLappiAndV2FiveSlotOptIn(t *testing.T) {
	// kbmatch.backend = "lappi" with decide.lappi configured (no shadow/primary) validates cleanly.
	k := twoPostings(t)
	k.cfg.LLM = config.LLM{}
	k.cfg.Decide.DailyUSD.LLM = 0
	k.cfg.Decide.Lappi = &config.Lappi{Socket: filepath.Join(t.TempDir(), "qd.sock")}
	k.cfg.KBMatch = config.KBMatch{Backend: config.KBMatchLappi}
	if err := k.cfg.Validate(); err != nil {
		t.Fatalf("kbmatch.backend=lappi with decide.lappi should be valid: %v", err)
	}

	// v2-5slot + domain_fit allows promoting domain_fit in primary_slots.
	k.cfg.Decide.DomainFit = true
	k.cfg.Decide.Lappi.SlotContract = config.LappiSlotContractV2
	k.cfg.Decide.Lappi.PrimarySlots = []string{jdtriage.SlotDomainFit}
	if err := k.cfg.Validate(); err != nil {
		t.Fatalf("v2-5slot + domain_fit primary_slots should be valid: %v", err)
	}
	promoted := k.cfg.Decide.Lappi.PromotedSlots()
	if len(promoted) != 1 || promoted[0] != jdtriage.SlotDomainFit {
		t.Fatalf("PromotedSlots() = %v, want [%s]", promoted, jdtriage.SlotDomainFit)
	}
}

func TestKBMatchAsksLocalLappiSocket(t *testing.T) {
	k := twoPostings(t)
	sockPath := filepath.Join(t.TempDir(), "qd.sock")
	ln, err := net.Listen("unix", sockPath)
	if err != nil {
		t.Fatalf("listen unix: %v", err)
	}
	defer ln.Close()

	type wireReq struct {
		Task       string `json:"task"`
		ContextB64 string `json:"context_b64"`
		Slots      []struct {
			Name    string   `json:"name"`
			Options []string `json:"options"`
		} `json:"slots"`
	}
	var gotReqs []wireReq
	done := make(chan struct{})
	go func() {
		defer close(done)
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			sc := bufio.NewScanner(conn)
			sc.Buffer(make([]byte, 0, 64*1024), 1024*1024)
			for sc.Scan() {
				var req wireReq
				if err := json.Unmarshal(sc.Bytes(), &req); err != nil {
					_ = conn.Close()
					return
				}
				gotReqs = append(gotReqs, req)
				reply := `{"schema_version":1,"status":"answered","backend":"qd-metal","degraded":false,"slots":{"kb_match":{"value":"core","conformal_set":["core"],"score":0.91,"noul":false,"degraded":false}}}` + "\n"
				_, _ = conn.Write([]byte(reply))
			}
			_ = conn.Close()
		}
	}()

	k.cfg.LLM = config.LLM{}
	k.cfg.Decide.DailyUSD.LLM = 0
	k.cfg.Decide.Lappi = &config.Lappi{Socket: sockPath, TimeoutMS: 2000}
	k.cfg.KBMatch = config.KBMatch{Backend: config.KBMatchLappi}
	k.save(t)

	// Dry run succeeds with local lappi socket text and zero cloud spend.
	dryOut, _ := mustCode(t, 0, "kbmatch", "run", "--dry-run")
	if !strings.Contains(dryOut, "local lappi socket") {
		t.Fatalf("dry-run output missing local lappi socket:\n%s", dryOut)
	}

	// Real run in compact+focus mode sends career.kb_match over the Lappi socket and stores answers.
	origFocus := kbmatchFocus
	kbmatchFocus = func(_ context.Context, _ config.Config, _ string, _ semantic.Profile) (func(context.Context, posting.Posting) ([]kbmatch.Focus, error), func() error, error) {
		return func(_ context.Context, _ posting.Posting) ([]kbmatch.Focus, error) {
			return []kbmatch.Focus{{Label: "Systems Engineer", Text: "Built local Metal inference kernels"}}, nil
		}, func() error { return nil }, nil
	}
	t.Cleanup(func() { kbmatchFocus = origFocus })

	// Enable semantic flag via fake snapshot path so retrieve=true triggers compact+focus mode
	// (keeping k.cfg.KB.Bank from twoPostings(t)).
	k.cfg.Semantic.Snapshot = t.TempDir()
	k.save(t)

	out, _ := mustCode(t, 0, "kbmatch", "run")
	_ = ln.Close()
	<-done

	if !strings.Contains(out, "local lappi socket") {
		t.Fatalf("run output missing local lappi socket:\n%s", out)
	}
	if len(gotReqs) == 0 {
		t.Fatalf("expected at least one career.kb_match request over Lappi socket")
	}
	for i, req := range gotReqs {
		if req.Task != kbmatch.Task {
			t.Errorf("req[%d].task = %q, want %q", i, req.Task, kbmatch.Task)
		}
		if len(req.Slots) != 1 || req.Slots[0].Name != kbmatch.Slot {
			t.Errorf("req[%d].slots = %+v, want single %q slot", i, req.Slots, kbmatch.Slot)
		}
		raw, err := base64.StdEncoding.DecodeString(req.ContextB64)
		if err != nil {
			t.Fatalf("req[%d] decode context_b64: %v", i, err)
		}
		ctxStr := string(raw)
		if !strings.Contains(ctxStr, "JOB SEEKER'S EXPERIENCE (stack terms and entry titles):\n") {
			t.Errorf("req[%d] missing compact digest header:\n%s", i, ctxStr)
		}
		if !strings.Contains(ctxStr, "THE JOB SEEKER'S EXPERIENCE CLOSEST TO THIS POSTING (picked by an embedding model):\n") {
			t.Errorf("req[%d] missing focus header:\n%s", i, ctxStr)
		}
	}
}
