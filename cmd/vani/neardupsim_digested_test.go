package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/bharathvbcr/Vani/internal/config"
	"github.com/bharathvbcr/Vani/internal/jobview"
	"github.com/bharathvbcr/Vani/internal/ledger"
	"github.com/bharathvbcr/Vani/internal/marks"
	"github.com/bharathvbcr/Vani/internal/pipeline"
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

	// 1. CLI batch warm populates dup-vectors.log (not semantic-vectors.json).
	out, _ := mustCode(t, 0, "semantic", "warm", "--dup-vectors", "--json")
	var warmResp semanticWarmReply
	if err := json.Unmarshal([]byte(out), &warmResp); err != nil {
		t.Fatalf("warm --dup-vectors json: %v\n%s", err, out)
	}
	if !warmResp.Report.Ran || warmResp.Report.Scored != 4 || warmResp.Report.Failed != 0 {
		t.Fatalf("warm report = %+v", warmResp.Report)
	}
	if _, err := os.Stat(filepath.Join(semanticDir(stateDir), semantic.DupVectorLogFileName)); err != nil {
		t.Fatalf("dup-vectors.log not created: %v", err)
	}
	if _, err := os.Stat(filepath.Join(semanticDir(stateDir), "semantic-vectors.json")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("warm --dup-vectors should not write semantic-vectors.json, got err=%v", err)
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

func TestDupWarmDocsSortsNewestAndInterleaves(t *testing.T) {
	base := time.Date(2026, 10, 1, 0, 0, 0, 0, time.UTC)
	var recs []ledger.Record
	// 5 employer postings (oldest to newest) and 3 digested board postings (oldest to newest),
	// plus terminal/evicted records that must be excluded.
	for i := 0; i < 5; i++ {
		k, _ := posting.GreenhouseKey("acme", fmt.Sprintf("emp-%d", i))
		recs = append(recs, ledger.Record{
			Key:       k,
			Status:    posting.Live,
			FirstSeen: base.Add(time.Duration(i) * time.Hour),
			Posting:   posting.Posting{Key: k, Company: "Acme", Title: fmt.Sprintf("Emp %d", i), Description: "desc"},
		})
	}
	for i := 0; i < 3; i++ {
		k := posting.Key(fmt.Sprintf("dc:apex:board-%d", i))
		recs = append(recs, ledger.Record{
			Key:       k,
			Status:    posting.Digested,
			FirstSeen: base.Add(time.Duration(i) * time.Hour),
			Posting:   posting.Posting{Key: k, Company: "Apex", Title: fmt.Sprintf("Board %d", i), Description: "desc"},
		})
	}
	// Non-digested board posting, dead employer, and evicted employer must be skipped.
	recs = append(recs,
		ledger.Record{Key: posting.Key("dc:apex:live-board"), Status: posting.Live, FirstSeen: base.Add(100 * time.Hour), Posting: posting.Posting{Company: "Apex", Title: "Skip", Description: "desc"}},
		ledger.Record{Key: posting.Key("gh:acme:dead"), Status: posting.Dead, FirstSeen: base.Add(100 * time.Hour), Posting: posting.Posting{Company: "Acme", Title: "Skip", Description: "desc"}},
		ledger.Record{Key: posting.Key("gh:acme:evicted"), Status: posting.Live, BodyEvicted: true, FirstSeen: base.Add(100 * time.Hour), Posting: posting.Posting{Company: "Acme", Title: "Skip", Description: "desc"}},
	)

	docs := dupWarmDocs(recs)
	wantKeys := []string{
		"dc:apex:board-2", "gh:acme:emp-4",
		"dc:apex:board-1", "gh:acme:emp-3",
		"dc:apex:board-0", "gh:acme:emp-2",
		"gh:acme:emp-1",
		"gh:acme:emp-0",
	}
	if len(docs) != len(wantKeys) {
		t.Fatalf("len(docs) = %d, want %d", len(docs), len(wantKeys))
	}
	for i, want := range wantKeys {
		if docs[i].Key != want {
			t.Fatalf("docs[%d].Key = %q, want %q (all=%v)", i, docs[i].Key, want, docs)
		}
	}

	// Verify O(n log n) performance on 10,000 reverse-sorted records.
	large := make([]ledger.Record, 0, 10000)
	for i := 0; i < 10000; i++ {
		k := posting.Key(fmt.Sprintf("gh:acme:%05d", i))
		large = append(large, ledger.Record{
			Key:       k,
			Status:    posting.Live,
			FirstSeen: base.Add(time.Duration(i) * time.Second),
			Posting:   posting.Posting{Key: k, Company: "Acme", Title: "Eng", Description: "desc"},
		})
	}
	start := time.Now()
	sorted := dupWarmDocs(large)
	if elapsed := time.Since(start); elapsed > 2*time.Second {
		t.Fatalf("dupWarmDocs on 10,000 records took %v (expected O(n log n))", elapsed)
	}
	if len(sorted) != 10000 || sorted[0].Key != "gh:acme:09999" || sorted[9999].Key != "gh:acme:00000" {
		t.Fatalf("large sort order wrong: first=%q last=%q len=%d", sorted[0].Key, sorted[len(sorted)-1].Key, len(sorted))
	}
}

func TestRunAndPublishAutoWarmsDupVectorsForDigestedBoard(t *testing.T) {
	stateDir := t.TempDir()
	led, err := ledger.Open(filepath.Join(stateDir, "ledger"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = led.Close() })

	empUS, _ := posting.GreenhouseKey("stripe", "us-1")
	diceUS := posting.Key("dc:apex:dice-1")
	add := func(k posting.Key, company, title, loc, desc string, at time.Time) {
		t.Helper()
		p := posting.Posting{Key: k, ATS: k.ATS(), Company: company, Title: title, Location: loc, Description: desc, URL: "https://example.com/" + string(k)}
		if err := led.Append(context.Background(), ledger.Event{
			V: ledger.SchemaVersion, At: at, Key: k, Status: posting.Digested, Posting: &p,
		}); err != nil {
			t.Fatal(err)
		}
	}
	add(empUS, "Stripe", "Staff Backend Engineer", "Seattle, WA, USA", "Build core payment rails in Go and distributed databases.", ndT0)
	add(diceUS, "Apex Staffing", "Staff Backend Developer", "United States", "Architect distributed payment pipelines in Golang.", ndT0.Add(time.Hour))

	cfg := config.Default()
	cfg.Semantic.Snapshot = filepath.Join(stateDir, "fake-snapshot")
	cfg.KB.Bank = filepath.Join(stateDir, "fake-bank.json")

	oldOpen, oldSem, oldLimit, oldTimeout := openEmbedder, warmSemanticRun, dailyDupWarmLimit, dailyDupWarmTimeout
	t.Cleanup(func() {
		openEmbedder, warmSemanticRun, dailyDupWarmLimit, dailyDupWarmTimeout = oldOpen, oldSem, oldLimit, oldTimeout
	})
	warmSemanticRun = func(_ context.Context, _ config.Config, _ string, _ []ledger.Record, _ map[posting.Key]marks.Mark, _ int) semanticReport {
		return semanticReport{Ran: true}
	}
	emb := &fixedEmbedder{
		model: "daily-fake-gemma",
		vecs: map[string][]float32{
			"Staff Backend Engineer":  {1, 0, 0},
			"Staff Backend Developer": {0.96, 0.28, 0},
		},
	}
	closed := 0
	openEmbedder = fakeOpener(emb, &closed)
	dailyDupWarmLimit = 50
	dailyDupWarmTimeout = 10 * time.Second

	var stdout, stderr bytes.Buffer
	e := &env{stateDir: stateDir, stdout: &stdout, stderr: &stderr}
	app := &App{
		Ledger:  led,
		RunOnce: func(context.Context) error { return nil },
	}
	var rec runRecord
	if _, err := e.runAndPublish(context.Background(), app, cfg, runOptions{}, &rec); err != nil {
		t.Fatalf("runAndPublish: %v", err)
	}

	// Verify dup-vectors.log was automatically populated during runAndPublish.
	dupLog, err := semantic.OpenDupVectorLog(semanticDir(stateDir), emb.Model())
	if err != nil {
		t.Fatalf("OpenDupVectorLog after runAndPublish: %v", err)
	}
	if dupLog.Len() != 2 {
		t.Fatalf("dup-vectors.log len = %d, want 2", dupLog.Len())
	}

	// Now annotateNearDups finds the semantic candidate for the paraphrased Dice posting.
	warn := &bytes.Buffer{}
	w := &wired{cfg: cfg, stateDir: stateDir, led: led, warn: warn}
	ndRep, err := w.annotateNearDups(context.Background(), nil, ndT0.Add(2*time.Hour))
	if err != nil {
		t.Fatalf("annotateNearDups: %v", err)
	}
	if ndRep.DigestedSemanticCandidates != 1 {
		t.Fatalf("expected 1 digested semantic candidate, got %+v", ndRep)
	}
	r, ok := led.Get(diceUS)
	if !ok || r.Annotations[pipeline.AnnDupCandidateOf] != string(empUS) {
		t.Fatalf("diceUS annotations = %v, want candidate_of=%s", r.Annotations, empUS)
	}
}

func TestWarmDupVectorsConcurrentWithAnnotateNearDups(t *testing.T) {
	f := ndSetup(t)
	emb := semantic.NewFakeEmbedder(64, nil)
	var closed sync.Mutex
	closedCount := 0
	openEmbedder = func(context.Context, config.Config) (semantic.Embedder, func() error, error) {
		return emb, func() error {
			closed.Lock()
			closedCount++
			closed.Unlock()
			return nil
		}, nil
	}

	// Extra records for the concurrent CLI warm to append while annotateNearDups runs.
	extra := make([]ledger.Record, 0, 20)
	for i := 0; i < 20; i++ {
		k := posting.Key(fmt.Sprintf("dc:apex:concurrent-%d", i))
		extra = append(extra, ledger.Record{
			Key:       k,
			Status:    posting.Digested,
			FirstSeen: ndT0.Add(time.Duration(i) * time.Minute),
			Posting:   posting.Posting{Key: k, Company: "Apex", Title: fmt.Sprintf("Role %d", i), Description: fmt.Sprintf("Build concurrent systems %d.", i)},
		})
	}

	var wg sync.WaitGroup
	wg.Add(2)
	var warmRep semanticReport
	go func() {
		defer wg.Done()
		warmRep = warmDupVectors(context.Background(), f.w.cfg, f.stateDir, extra, 50)
	}()
	var ndErr error
	go func() {
		defer wg.Done()
		_, ndErr = f.w.annotateNearDups(context.Background(), nil, ndT0.Add(3*time.Hour))
	}()
	wg.Wait()

	if ndErr != nil {
		t.Fatalf("annotateNearDups: %v", ndErr)
	}
	if !warmRep.Ran || warmRep.Failed != 0 || warmRep.Note != "" {
		t.Fatalf("warmDupVectors failed under concurrency: %+v", warmRep)
	}
	// Verify all 20 CLI-warmed vectors plus the near-dup candidate vectors survived.
	dupLog, err := semantic.OpenDupVectorLog(semanticDir(f.stateDir), emb.Model())
	if err != nil {
		t.Fatalf("OpenDupVectorLog: %v", err)
	}
	for _, r := range extra {
		if _, ok := semantic.CachedDupVector(dupLog, emb.Model(), r.Posting.Title, r.Posting.Description); !ok {
			t.Fatalf("missing CLI-warmed vector for %s after concurrent annotateNearDups", r.Key)
		}
	}
	if !slices.Contains(whatIfCopied, semantic.DupVectorLogFileName) {
		t.Fatalf("whatIfCopied = %v, expected %q", whatIfCopied, semantic.DupVectorLogFileName)
	}
}
