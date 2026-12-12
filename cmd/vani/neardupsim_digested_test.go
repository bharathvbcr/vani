package main

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/bharathvbcr/Vani/internal/config"
	"github.com/bharathvbcr/Vani/internal/jobview"
	"github.com/bharathvbcr/Vani/internal/ledger"
	"github.com/bharathvbcr/Vani/internal/posting"
	"github.com/bharathvbcr/Vani/internal/semantic"
)

// fixedEmbedder returns deterministic unit vectors keyed by text substring so
// CLI end-to-end tests can verify exact cosine matching without a native model.
type fixedEmbedder struct {
	model string
	vecs  map[string][]float32
}

func (f *fixedEmbedder) Model() string { return f.model }
func (f *fixedEmbedder) Embed(_ context.Context, texts []string, _ semantic.Kind) ([][]float32, error) {
	out := make([][]float32, len(texts))
	for i, t := range texts {
		v := []float32{0, 0, 1}
		for sub, fv := range f.vecs {
			if strings.Contains(t, sub) {
				v = fv
				break
			}
		}
		out[i] = v
	}
	return out, nil
}

// End-to-end test: `vani semantic warm --dup-vectors` populates
// semantic-vectors.json, `annotateNearDups` annotates a paraphrased digested
// Dice posting against a same-country employer posting (never changing Status
// to Duplicate and excluding cross-country postings), and `vani jobs` +
// `vani audit --json` surface dup_candidate_of, dup_cosine, and dup_veto.
func TestDigestedBoardSemanticWarmAnnotateJobsAndAudit(t *testing.T) {
	cfgPath, stateDir := setup(t)
	mustCode(t, 0, "init")

	// Enable semantic.snapshot and kb.bank in config.
	rawCfg, err := os.ReadFile(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	var cfg config.Config
	if err := json.Unmarshal(rawCfg, &cfg); err != nil {
		t.Fatal(err)
	}
	cfg.Semantic.Snapshot = filepath.Join(stateDir, "fake-snapshot")
	cfg.KB.Bank = filepath.Join(stateDir, "fake-bank.json")
	cfgBytes, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(cfgPath, cfgBytes, 0o600); err != nil {
		t.Fatal(err)
	}

	led, err := ledger.Open(filepath.Join(stateDir, "ledger"))
	if err != nil {
		t.Fatal(err)
	}
	add := func(k posting.Key, company, title, loc, desc string, at time.Time) {
		t.Helper()
		p := posting.Posting{
			Key: k, ATS: k.ATS(), Company: company, Title: title,
			Location: loc, Description: desc, URL: "https://example.com/job/" + string(k),
		}
		if err := led.Append(context.Background(), ledger.Event{
			V: ledger.SchemaVersion, At: at, Key: k, Status: posting.Digested, Posting: &p,
			Annotations: map[string]string{
				ledger.AnnTriagePrefix + "role_fit": "strong_fit",
			},
		}); err != nil {
			t.Fatal(err)
		}
	}

	empUS, _ := posting.GreenhouseKey("stripe", "us-1")
	empUK, _ := posting.GreenhouseKey("stripe", "uk-1")
	diceUS := posting.Key("dc:apex:dice-1")
	diceVeto := posting.Key("dc:apex:dice-2")

	add(empUS, "Stripe", "Staff Backend Engineer", "Seattle, WA, USA", "Build core payment rails in Go and distributed databases.", ndT0)
	add(empUK, "Stripe", "Staff Backend Engineer", "London, United Kingdom", "Build core payment rails in Go for UK markets.", ndT0)
	// Paraphrased agency repost in the US -> matches empUS (same country), excludes empUK.
	add(diceUS, "Apex Staffing", "Staff Backend Developer", "United States", "Architect distributed payment pipelines in Golang.", ndT0.Add(time.Hour))
	// Seniority mismatch (Senior vs Staff) -> matches empUS with dup.veto = "seniority".
	add(diceVeto, "Apex Staffing", "Senior Backend Developer", "United States", "Maintain distributed payment pipelines in Golang.", ndT0.Add(2*time.Hour))
	if err := led.Close(); err != nil {
		t.Fatal(err)
	}

	oldOpen := openEmbedder
	t.Cleanup(func() { openEmbedder = oldOpen })
	emb := &fixedEmbedder{
		model: "fake-gemma",
		vecs: map[string][]float32{
			"Staff Backend Engineer":   {1, 0, 0},
			"Staff Backend Developer":  {0.96, 0.28, 0}, // dot = 0.96
			"Senior Backend Developer": {0.94, 0.34117, 0},
		},
	}
	closed := 0
	openEmbedder = fakeOpener(emb, &closed)

	// 1. CLI batch warm populates semantic-vectors.json.
	out, _ := mustCode(t, 0, "semantic", "warm", "--dup-vectors", "--json")
	var warmResp semanticWarmReply
	if err := json.Unmarshal([]byte(out), &warmResp); err != nil {
		t.Fatalf("warm --dup-vectors json: %v\n%s", err, out)
	}
	if !warmResp.Report.Ran || warmResp.Report.Scored != 4 || warmResp.Report.Failed != 0 {
		t.Fatalf("warm report = %+v", warmResp.Report)
	}
	if _, err := os.Stat(filepath.Join(semanticDir(stateDir), "semantic-vectors.json")); err != nil {
		t.Fatalf("semantic-vectors.json not created: %v", err)
	}
	// Second warm hits cache for all 4 postings.
	out2, _ := mustCode(t, 0, "semantic", "warm", "--dup-vectors", "--json")
	var warmResp2 semanticWarmReply
	if err := json.Unmarshal([]byte(out2), &warmResp2); err != nil {
		t.Fatal(err)
	}
	if warmResp2.Report.Cached != 4 || warmResp2.Report.Scored != 0 {
		t.Fatalf("second warm report = %+v", warmResp2.Report)
	}

	// 2. Run annotateNearDups: digested Dice postings receive dup.candidate_of,
	// dup.cosine, and dup.veto while keeping Status == Digested.
	led, err = ledger.Open(filepath.Join(stateDir, "ledger"))
	if err != nil {
		t.Fatal(err)
	}
	warn := &bytes.Buffer{}
	w := &wired{cfg: cfg, stateDir: stateDir, led: led, warn: warn}
	ndRep, err := w.annotateNearDups(context.Background(), nil, ndT0.Add(3*time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if err := led.Close(); err != nil {
		t.Fatal(err)
	}
	if ndRep.Partial || ndRep.Duplicates != 0 || ndRep.DigestedSemanticCandidates != 2 || ndRep.DigestedVetoed != 1 {
		t.Fatalf("near-dup report = %+v", ndRep)
	}

	// 3. `vani jobs show --json` and text output surface dup_candidate_of, dup_cosine, dup_veto.
	jobJSON, _ := mustCode(t, 0, "jobs", "show", "--json", string(diceVeto))
	var j jobview.Job
	if err := json.Unmarshal([]byte(jobJSON), &j); err != nil {
		t.Fatalf("jobs show json: %v\n%s", err, jobJSON)
	}
	if j.Status != posting.Digested || j.DupCandidateOf != string(empUS) || j.DupCosine == nil || *j.DupCosine != 0.94 || j.DupVeto != "seniority" {
		t.Fatalf("jobs show job = %+v", j)
	}
	jobText, _ := mustCode(t, 0, "jobs", "show", string(diceVeto))
	if !strings.Contains(jobText, "Possible duplicate of "+string(empUS)) || !strings.Contains(jobText, "cosine 0.940") || !strings.Contains(jobText, "veto: seniority") {
		t.Fatalf("jobs show text missing dup info:\n%s", jobText)
	}

	// 4. `vani audit --json` surfaces dup_candidate_of, dup_cosine, dup_veto when
	// not blind, and hides them when --blind is passed.
	auditOut, _ := mustCode(t, 0, append([]string{"audit", "--json"}, withNoOverlays("--scored", "4", "--dropped", "0", "--closed", "0", "--seed", "w1")...)...)
	var draw auditJSON
	if err := json.Unmarshal([]byte(auditOut), &draw); err != nil {
		t.Fatalf("audit --json: %v\n%s", err, auditOut)
	}
	foundDiceVeto := false
	for _, pk := range draw.Picks {
		if pk.Key == diceVeto {
			foundDiceVeto = true
			if pk.DupCandidateOf != string(empUS) || pk.DupCosine == nil || *pk.DupCosine != 0.94 || pk.DupVeto != "seniority" {
				t.Fatalf("audit pick for %s = %+v", diceVeto, pk)
			}
		}
	}
	if !foundDiceVeto {
		t.Fatalf("expected %s in audit draw picks %+v", diceVeto, draw.Picks)
	}

	blindOut, _ := mustCode(t, 0, append([]string{"audit", "--json", "--blind"}, withNoOverlays("--scored", "4", "--dropped", "0", "--closed", "0", "--seed", "w1")...)...)
	if strings.Contains(blindOut, "dup_candidate_of") || strings.Contains(blindOut, "dup_cosine") || strings.Contains(blindOut, "dup_veto") {
		t.Fatalf("blind audit --json leaked duplicate annotations:\n%s", blindOut)
	}
}
