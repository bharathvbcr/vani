package main

import (
	"bufio"
	"context"
	"encoding/json"
	"io"
	"math"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/bharathvbcr/Vani/internal/config"
	"github.com/bharathvbcr/Vani/internal/decide/jdtriage"
	"github.com/bharathvbcr/Vani/internal/egress"
	"github.com/bharathvbcr/Vani/internal/jobcategory"
	"github.com/bharathvbcr/Vani/internal/jobinsight"
	"github.com/bharathvbcr/Vani/internal/ledger"
	"github.com/bharathvbcr/Vani/internal/posting"
	"github.com/bharathvbcr/Vani/internal/rankfit"
	"github.com/bharathvbcr/decide"
)

func TestDecisionProfileParityAcrossBackends(t *testing.T) {
	// OpenRouter preserves Instructions == nil (byte-identical requests).
	orProf := NewDecisionProfile(config.Decide{OpenRouterModel: "liquid/d1.3-ultra", DomainFit: true})
	if orProf.Instructions() != nil {
		t.Fatalf("OpenRouter Instructions = %v, want nil", orProf.Instructions())
	}
	if len(orProf.ExtraSlots()) != 2 || orProf.ExtraSlots()[0].Name != jobcategory.Slot || orProf.ExtraSlots()[1].Name != jdtriage.SlotDomainFit {
		t.Fatalf("ExtraSlots = %+v, want [category, domain_fit]", orProf.ExtraSlots())
	}
	desc := orProf.Descriptions()
	if desc[jobcategory.Slot] == nil || desc[jdtriage.SlotDomainFit] == nil {
		t.Fatalf("Descriptions missing category or domain_fit: keys=%v", desc)
	}
	// PerSlotInstructions always includes category and domain_fit when enabled.
	perSlot := orProf.PerSlotInstructions()
	if perSlot[jobcategory.Slot] == "" || perSlot[jdtriage.SlotDomainFit] != jdtriage.DomainFitPrompt {
		t.Fatalf("PerSlotInstructions missing category or domain_fit: %v", perSlot)
	}

	// localBackendNamed forwards both category and domain_fit descriptions and per_slot instructions.
	var gotBody map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer r.Body.Close()
		b, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(b, &gotBody)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"decisions":{}}`))
	}))
	defer srv.Close()

	lb, err := localBackendNamed(&config.Local{Model: "local-d1", Questions: "per_slot", TimeoutMS: 5000}, srv.URL, "local-test", orProf)
	if err != nil {
		t.Fatalf("localBackendNamed: %v", err)
	}
	tr := orProf.Triager(lb, "ML inference systems")
	_, _ = tr.Triage(context.Background(), posting.Posting{Key: "gh:a:1", Title: "ML Engineer", Description: "Build inference."})
	if gotBody == nil {
		t.Fatal("local server received no request")
	}
	raw, _ := json.Marshal(gotBody)
	bodyStr := string(raw)
	for _, want := range []string{jobcategory.Slot, jdtriage.SlotDomainFit, jdtriage.DomainFitPrompt} {
		if !strings.Contains(bodyStr, want) {
			t.Errorf("localBackendNamed per_slot request missing %q", want)
		}
	}

	// ApplyAnswer maps role_fit, seniority, AND domain_fit into jobinsight.Inputs.
	ans := decide.Answer{
		Backend: "d1.3-ultra",
		Slots: map[string]decide.SlotReading{
			"role_fit":             {Reading: decide.Answered, Value: "mismatch_seniority", Jev: &decide.JevCalib{Probability: 0.85}},
			"seniority":            {Reading: decide.Answered, Value: "senior", Jev: &decide.JevCalib{Probability: 0.90}},
			jdtriage.SlotDomainFit: {Reading: decide.Answered, Value: "strong_fit", Jev: &decide.JevCalib{Probability: 0.88}},
		},
	}
	gotIn := orProf.ApplyAnswer(jobinsight.Inputs{}, ans)
	if !gotIn.DomainFit.Answered || gotIn.DomainFit.Value != "strong_fit" || !gotIn.DomainFit.HasP || gotIn.DomainFit.P != 0.88 || gotIn.DomainFit.Backend != "d1.3-ultra" {
		t.Fatalf("ApplyAnswer did not map domain_fit: %+v", gotIn.DomainFit)
	}
	if !gotIn.RoleFit.Answered || gotIn.RoleFit.Value != "mismatch_seniority" {
		t.Fatalf("ApplyAnswer did not map role_fit: %+v", gotIn.RoleFit)
	}
	if !gotIn.Seniority.Answered || gotIn.Seniority.Value != "senior" {
		t.Fatalf("ApplyAnswer did not map seniority: %+v", gotIn.Seniority)
	}
}

func TestTriageModelIDWithLappiVersionStagingAndFallback(t *testing.T) {
	base := config.Default()
	base.TargetSummary = "ML systems"
	base.Decide.Lappi = &config.Lappi{Primary: true}

	// Staged opt-in: without VersionInModelID, live version does not change the key.
	prior := triageModelID(base)
	if got := triageModelIDWithLappiVersion(base, "ckpt-v2"); got != prior {
		t.Fatalf("VersionInModelID=false changed model ID: got %q, want %q", got, prior)
	}

	// Opted in, but older daemon returns empty version -> preserves prior key.
	opted := base
	opted.Decide.Lappi = &config.Lappi{Primary: true, VersionInModelID: true}
	if got := triageModelIDWithLappiVersion(opted, ""); got != prior {
		t.Fatalf("empty daemon version changed model ID: got %q, want %q", got, prior)
	}

	// Opted in + live version -> folded into lappi= segment and changes on retrain.
	v1 := triageModelIDWithLappiVersion(opted, "ckpt-v1")
	v2 := triageModelIDWithLappiVersion(opted, "ckpt-v2")
	if !strings.Contains(v1, "lappi=primary@ckpt-v1;") {
		t.Fatalf("v1 = %q, want lappi=primary@ckpt-v1;", v1)
	}
	if v1 == v2 || v1 == prior {
		t.Fatalf("checkpoint version change did not invalidate model ID: prior=%q v1=%q v2=%q", prior, v1, v2)
	}
}

func TestRunnerStartupProbesLappiCheckpointVersionIntoModelID(t *testing.T) {
	t.Setenv("VANI_NO_KEYCHAIN", "1")
	sockDir, err := os.MkdirTemp("/tmp", "vanilp")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(sockDir) })
	sockPath := filepath.Join(sockDir, "qd.sock")

	ln, err := net.Listen("unix", sockPath)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func(conn net.Conn) {
				defer func() { _ = conn.Close() }()
				_, _ = bufio.NewReader(conn).ReadBytes('\n')
				_, _ = conn.Write([]byte(`{"status":"ok","schema_version":1,"checkpoint_version":"ckpt-live-42"}` + "\n"))
			}(c)
		}
	}()

	stateDir := t.TempDir()
	led, err := ledger.Open(filepath.Join(stateDir, "ledger"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = led.Close() })

	cfg := config.Default()
	cfg.Decide.OpenRouterModel = ""
	cfg.Decide.Lappi = &config.Lappi{Socket: sockPath, TimeoutMS: 2000, Primary: true, VersionInModelID: true}
	w := &wired{cfg: cfg, stateDir: stateDir, led: led, warn: io.Discard}
	d, err := egress.NewLoopback(2*time.Second, 0)
	if err != nil {
		t.Fatal(err)
	}
	r, err := w.runnerFor(context.Background(), d, false)
	if err != nil {
		t.Fatalf("runnerFor: %v", err)
	}
	if !strings.Contains(r.Funnel.ModelID, "lappi=primary@ckpt-live-42;") {
		t.Fatalf("Runner.Funnel.ModelID = %q, want lappi=primary@ckpt-live-42;", r.Funnel.ModelID)
	}
}

func TestDropPolicyLoadsCalibrationResolverFromRankWeightsFile(t *testing.T) {
	dir := t.TempDir()
	wfPath := filepath.Join(dir, "rank_weights.json")
	f := rankfit.File{
		V:        rankfit.FileVersion,
		FittedAt: time.Date(2026, 12, 16, 0, 0, 0, 0, time.UTC),
		SlotCalibration: map[string]map[string]jobinsight.Calibration{
			"d1-ultra": {
				"work_mode": {B: math.Log(0.60 / 0.40)}, // pulls 0.95 down to 0.60
			},
		},
	}
	if err := rankfit.Write(wfPath, f); err != nil {
		t.Fatalf("rankfit.Write: %v", err)
	}

	cfg := config.Default()
	cfg.RankWeightsFile = wfPath
	cfg.DropRules = []config.DropRule{
		{Slot: "work_mode", Values: []string{"onsite"}, MinOpenRouterProb: 0.85},
	}
	p := dropPolicy(cfg, "d1-ultra")
	ans := decide.Answer{
		Backend: "d1-ultra",
		Slots: map[string]decide.SlotReading{
			"work_mode": {Reading: decide.Answered, Value: "onsite", Jev: &decide.JevCalib{Probability: 0.95}},
		},
	}
	if st, _ := p.Evaluate(ans); st != posting.Triaged {
		t.Fatalf("calibrated dropPolicy dropped posting despite 0.60 < 0.85: status = %s", st)
	}
}
