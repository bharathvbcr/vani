package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/bharathvbcr/Vani/internal/config"
	"github.com/bharathvbcr/Vani/internal/jobview"
	"github.com/bharathvbcr/Vani/internal/ledger"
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

type fastConstEmbedder struct {
	model string
}

func (f *fastConstEmbedder) Model() string { return f.model }
func (f *fastConstEmbedder) Embed(_ context.Context, texts []string, _ semantic.Kind) ([][]float32, error) {
	out := make([][]float32, len(texts))
	vec := []float32{1, 0, 0}
	for i := range texts {
		out[i] = vec
	}
	return out, nil
}

func makeEmployerRecord(i int, at time.Time) ledger.Record {
	k := posting.Key(fmt.Sprintf("gh:acme:emp-%06d", i))
	return ledger.Record{
		Key:       k,
		Status:    posting.Digested,
		FirstSeen: at,
		Posting: posting.Posting{
			Key:         k,
			ATS:         k.ATS(),
			Company:     "Acme",
			Title:       fmt.Sprintf("Backend Engineer %d", i),
			Description: fmt.Sprintf("Build backend systems for job %d in Go.", i),
		},
	}
}

func makeDigestedBoardRecord(i int, at time.Time) ledger.Record {
	k := posting.Key(fmt.Sprintf("dc:apex:board-%06d", i))
	return ledger.Record{
		Key:       k,
		Status:    posting.Digested,
		FirstSeen: at,
		Posting: posting.Posting{
			Key:         k,
			ATS:         k.ATS(),
			Company:     "Apex Staffing",
			Title:       fmt.Sprintf("Backend Developer %d", i),
			Description: fmt.Sprintf("Staffing agency repost for role %d in Go.", i),
		},
	}
}

func TestDupWarmDocsQuotaRolloverAndFilters(t *testing.T) {
	t.Run("filters and deterministic key tiebreak", func(t *testing.T) {
		sameTime := ndT0
		evicted := makeEmployerRecord(1, sameTime.Add(time.Hour))
		evicted.BodyEvicted = true

		blankCompany := makeEmployerRecord(2, sameTime.Add(time.Hour))
		blankCompany.Posting.Company = ""

		blankTitle := makeEmployerRecord(3, sameTime.Add(time.Hour))
		blankTitle.Posting.Title = ""

		dead := makeEmployerRecord(4, sameTime.Add(time.Hour))
		dead.Status = posting.Dead

		dropped := makeEmployerRecord(5, sameTime.Add(time.Hour))
		dropped.Status = posting.Dropped

		dup := makeEmployerRecord(6, sameTime.Add(time.Hour))
		dup.Status = posting.Duplicate

		undigestedBoard := makeDigestedBoardRecord(7, sameTime.Add(time.Hour))
		undigestedBoard.Status = posting.Live

		empB := makeEmployerRecord(20, sameTime)
		empA := makeEmployerRecord(10, sameTime)
		boardB := makeDigestedBoardRecord(20, sameTime)
		boardA := makeDigestedBoardRecord(10, sameTime)

		recs := []ledger.Record{
			evicted, blankCompany, blankTitle, dead, dropped, dup, undigestedBoard,
			empB, empA, boardB, boardA,
		}
		docs := dupWarmDocs(recs)
		wantKeys := []string{
			string(boardA.Key),
			string(empA.Key),
			string(boardB.Key),
			string(empB.Key),
		}
		if len(docs) != len(wantKeys) {
			t.Fatalf("len(docs) = %d, want %d (%+v)", len(docs), len(wantKeys), docs)
		}
		for i, want := range wantKeys {
			if docs[i].Key != want {
				t.Fatalf("docs[%d].Key = %q, want %q", i, docs[i].Key, want)
			}
		}
	})

	t.Run("unused board capacity rolls over to employer", func(t *testing.T) {
		recs := make([]ledger.Record, 0, dupWarmMaxDocs+500)
		for i := range dupWarmMaxDocs + 500 {
			recs = append(recs, makeEmployerRecord(i, ndT0.Add(time.Duration(i)*time.Second)))
		}
		docs := boundDupWarmDocs(dupWarmDocs(recs), dupWarmMaxDocs)
		if len(docs) != dupWarmMaxDocs {
			t.Fatalf("len(docs) = %d, want %d", len(docs), dupWarmMaxDocs)
		}
		if len(docs) >= semantic.DefaultVectorEntries {
			t.Fatalf("len(docs) = %d, must stay below DefaultVectorEntries (%d)", len(docs), semantic.DefaultVectorEntries)
		}
		wantNewest := string(makeEmployerRecord(dupWarmMaxDocs+499, ndT0).Key)
		if docs[0].Key != wantNewest {
			t.Fatalf("docs[0].Key = %q, want newest %q", docs[0].Key, wantNewest)
		}
	})

	t.Run("unused employer capacity rolls over to board", func(t *testing.T) {
		recs := make([]ledger.Record, 0, dupWarmMaxDocs+500)
		for i := range dupWarmMaxDocs + 500 {
			recs = append(recs, makeDigestedBoardRecord(i, ndT0.Add(time.Duration(i)*time.Second)))
		}
		docs := boundDupWarmDocs(dupWarmDocs(recs), dupWarmMaxDocs)
		if len(docs) != dupWarmMaxDocs {
			t.Fatalf("len(docs) = %d, want %d", len(docs), dupWarmMaxDocs)
		}
		wantNewest := string(makeDigestedBoardRecord(dupWarmMaxDocs+499, ndT0).Key)
		if docs[0].Key != wantNewest {
			t.Fatalf("docs[0].Key = %q, want newest %q", docs[0].Key, wantNewest)
		}
	})

	t.Run("both groups above share respect balanced interleave and cap", func(t *testing.T) {
		const nEmp = dupWarmMaxDocs + 1000
		const nBoard = dupWarmMaxDocs/2 + 500
		recs := make([]ledger.Record, 0, nEmp+nBoard)
		for i := range nEmp {
			recs = append(recs, makeEmployerRecord(i, ndT0.Add(time.Duration(i)*time.Second)))
		}
		for i := range nBoard {
			recs = append(recs, makeDigestedBoardRecord(i, ndT0.Add(time.Duration(i)*time.Second)))
		}
		docs := boundDupWarmDocs(dupWarmDocs(recs), dupWarmMaxDocs)
		if len(docs) != dupWarmMaxDocs {
			t.Fatalf("len(docs) = %d, want %d", len(docs), dupWarmMaxDocs)
		}
		var boardCount, empCount int
		for _, d := range docs {
			if posting.SourceOf(posting.Key(d.Key)).Name != "" {
				boardCount++
			} else {
				empCount++
			}
		}
		wantBoard := (dupWarmMaxDocs + 1) / 2
		wantEmp := dupWarmMaxDocs - wantBoard
		if boardCount != wantBoard || empCount != wantEmp {
			t.Fatalf("counts = (%d board, %d emp), want (%d, %d)", boardCount, empCount, wantBoard, wantEmp)
		}
	})
}

func TestWarmDupVectorsBoardCoverageAndNoEvictionThrashing(t *testing.T) {
	const (
		nEmp   = semantic.DefaultVectorEntries + 500 // > MaxWarmDocs (5000) and > DefaultVectorEntries
		nBoard = 25
	)
	recs := make([]ledger.Record, 0, nEmp+nBoard)
	for i := range nEmp {
		recs = append(recs, makeEmployerRecord(i, ndT0.Add(time.Duration(i)*time.Second)))
	}
	boardRecs := make([]ledger.Record, nBoard)
	for i := range nBoard {
		r := makeDigestedBoardRecord(i, ndT0.Add(time.Duration(i)*time.Second))
		boardRecs[i] = r
		recs = append(recs, r)
	}

	oldOpen := openEmbedder
	t.Cleanup(func() { openEmbedder = oldOpen })
	emb := &fastConstEmbedder{model: "fake-gemma"}
	closed := 0
	openEmbedder = fakeOpener(emb, &closed)

	assertAllBoardsCached := func(t *testing.T, stateDir string) *semantic.VectorCache {
		t.Helper()
		cache, err := semantic.OpenVectorCache(semanticDir(stateDir), 0)
		if err != nil {
			t.Fatalf("OpenVectorCache: %v", err)
		}
		for _, r := range boardRecs {
			if _, ok := semantic.CachedDupVector(cache, emb.Model(), r.Posting.Title, r.Posting.Description); !ok {
				t.Fatalf("digested board posting %s missing from VectorCache", r.Key)
			}
		}
		return cache
	}

	t.Run("default warm limit covers boards and employers", func(t *testing.T) {
		stateDir := t.TempDir()
		cfg := config.Config{Semantic: config.Semantic{Snapshot: filepath.Join(stateDir, "fake-snapshot")}}
		rep := warmDupVectors(context.Background(), cfg, stateDir, recs, config.DefaultSemanticWarmPerRun)
		if !rep.Ran || rep.Failed != 0 || rep.Scored != config.DefaultSemanticWarmPerRun {
			t.Fatalf("default warm report = %+v, want Scored=%d", rep, config.DefaultSemanticWarmPerRun)
		}
		cache := assertAllBoardsCached(t, stateDir)
		newestEmp := recs[nEmp-1]
		if _, ok := semantic.CachedDupVector(cache, emb.Model(), newestEmp.Posting.Title, newestEmp.Posting.Description); !ok {
			t.Fatalf("newest employer posting %s missing from VectorCache", newestEmp.Key)
		}
	})

	t.Run("max warm limit populates boards and repeated runs do not evict", func(t *testing.T) {
		stateDir := t.TempDir()
		cfg := config.Config{Semantic: config.Semantic{Snapshot: filepath.Join(stateDir, "fake-snapshot")}}

		warmed := 0
		for run := 1; warmed < dupWarmMaxDocs; run++ {
			wantScored := min(semantic.MaxWarmDocs, dupWarmMaxDocs-warmed)
			rep := warmDupVectors(context.Background(), cfg, stateDir, recs, semantic.MaxWarmDocs)
			if !rep.Ran || rep.Failed != 0 || rep.Cached != warmed || rep.Scored != wantScored {
				t.Fatalf("run %d report = %+v, want Cached=%d Scored=%d", run, rep, warmed, wantScored)
			}
			warmed += rep.Scored
			cache := assertAllBoardsCached(t, stateDir)
			if cache.Len() != warmed {
				t.Fatalf("after run %d cache.Len() = %d, want %d", run, cache.Len(), warmed)
			}
			if cache.Len() >= semantic.DefaultVectorEntries {
				t.Fatalf("after run %d cache.Len() = %d, must stay below DefaultVectorEntries (%d)", run, cache.Len(), semantic.DefaultVectorEntries)
			}
		}

		// Final run hits cache for the entire bounded working set with zero re-embedding (no thrashing).
		repFinal := warmDupVectors(context.Background(), cfg, stateDir, recs, semantic.MaxWarmDocs)
		if !repFinal.Ran || repFinal.Failed != 0 || repFinal.Cached != dupWarmMaxDocs || repFinal.Scored != 0 {
			t.Fatalf("final run report = %+v, want Cached=%d Scored=0", repFinal, dupWarmMaxDocs)
		}
		assertAllBoardsCached(t, stateDir)
	})
}

func BenchmarkDupWarmDocs30900OldestFirst(b *testing.B) {
	const (
		total  = 30900
		nBoard = 500
		nEmp   = total - nBoard
	)
	recs := make([]ledger.Record, 0, total)
	for i := range nEmp {
		recs = append(recs, makeEmployerRecord(i, ndT0.Add(time.Duration(i)*time.Second)))
	}
	for i := range nBoard {
		recs = append(recs, makeDigestedBoardRecord(i, ndT0.Add(time.Duration(i)*time.Second)))
	}
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		docs := dupWarmDocs(recs)
		if len(docs) != total {
			b.Fatalf("len(docs) = %d, want %d", len(docs), total)
		}
	}
}

type recordingEmbedder struct {
	inner semantic.Embedder
	texts []string
}

func (r *recordingEmbedder) Model() string { return r.inner.Model() }
func (r *recordingEmbedder) Embed(ctx context.Context, texts []string, kind semantic.Kind) ([][]float32, error) {
	r.texts = append(r.texts, texts...)
	return r.inner.Embed(ctx, texts, kind)
}

// Regression test: a short (<1024 B) paraphrased Dice posting with a trailing
// Skills footer must warm under pipeline.NearDupDescription (Skills stripped)
// so CachedVector hits during annotateNearDups, annotating dup.candidate_of and
// dup.cosine while keeping Status == Digested and leaving the stored Skills
// footer intact.
func TestDiceSkillsFooterShortParaphrasedHitsCachedVector(t *testing.T) {
	stateDir := t.TempDir()
	led, err := ledger.Open(filepath.Join(stateDir, "ledger"))
	if err != nil {
		t.Fatal(err)
	}
	defer led.Close()

	empKey, _ := posting.GreenhouseKey("stripe", "us-skills-1")
	diceKey := posting.Key("dc:apex:dice-skills-short")
	skillsFooter := "\n\nSkills\nGo, Distributed Systems, Kubernetes, PostgreSQL"
	diceRawDesc := "Architect distributed payment pipelines in Golang for US financial rails." + skillsFooter
	if len(diceRawDesc) >= semantic.MaxDupTextBytes {
		t.Fatalf("fixture must be under MaxDupTextBytes (%d), got %d", semantic.MaxDupTextBytes, len(diceRawDesc))
	}

	add := func(k posting.Key, company, title, loc, desc string, at time.Time) {
		t.Helper()
		p := posting.Posting{
			Key: k, ATS: k.ATS(), Company: company, Title: title,
			Location: loc, Description: desc, URL: "https://example.com/job/" + string(k),
		}
		if err := led.Append(context.Background(), ledger.Event{
			V: ledger.SchemaVersion, At: at, Key: k, Status: posting.Digested, Posting: &p,
		}); err != nil {
			t.Fatal(err)
		}
	}
	add(empKey, "Stripe", "Staff Backend Engineer", "Seattle, WA, USA", "Build core payment rails in Go and distributed databases.", ndT0)
	add(diceKey, "Apex Staffing", "Staff Backend Developer", "United States", diceRawDesc, ndT0.Add(time.Hour))

	// dupWarmDocs must strip Dice's Skills footer via pipeline.NearDupDescription.
	docs := dupWarmDocs(led.All())
	for _, d := range docs {
		if d.Key == string(diceKey) && strings.Contains(d.Description, "Skills") {
			t.Fatalf("dupWarmDocs kept Dice Skills footer: %q", d.Description)
		}
	}

	cfg := config.Default()
	cfg.Semantic.Snapshot = filepath.Join(stateDir, "fake-snapshot")
	cfg.KB.Bank = filepath.Join(stateDir, "fake-bank.json")

	oldOpen := openEmbedder
	t.Cleanup(func() { openEmbedder = oldOpen })
	emb := &fixedEmbedder{
		model: "fake-gemma",
		vecs: map[string][]float32{
			"Staff Backend Engineer":  {1, 0, 0},
			"Staff Backend Developer": {0.96, 0.28, 0},
		},
	}
	closed := 0
	openEmbedder = fakeOpener(emb, &closed)

	wrep := warmDupVectors(context.Background(), cfg, stateDir, led.All(), semantic.MaxWarmDocs)
	if !wrep.Ran || wrep.Scored != 2 || wrep.Failed != 0 {
		t.Fatalf("warmDupVectors report = %+v", wrep)
	}

	warn := &bytes.Buffer{}
	w := &wired{cfg: cfg, stateDir: stateDir, led: led, warn: warn}
	ndRep, err := w.annotateNearDups(context.Background(), nil, ndT0.Add(2*time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if ndRep.Partial || ndRep.Duplicates != 0 || ndRep.DigestedSemanticCandidates != 1 {
		t.Fatalf("near-dup report = %+v, want DigestedSemanticCandidates=1", ndRep)
	}
	r, ok := led.Get(diceKey)
	if !ok {
		t.Fatalf("%s missing from ledger", diceKey)
	}
	if r.Status != posting.Digested {
		t.Fatalf("status = %s, want Digested (Rule 7)", r.Status)
	}
	if r.Annotations[pipeline.AnnDupCandidateOf] != string(empKey) || r.Annotations[pipeline.AnnDupCosine] != "0.960" {
		t.Fatalf("annotations = %v, want candidate_of=%s cosine=0.960", r.Annotations, empKey)
	}
	if !strings.Contains(r.Posting.Description, skillsFooter) {
		t.Fatalf("stored Posting.Description lost Skills footer: %q", r.Posting.Description)
	}
}

// Regression test: a long (>1024 B) Dice posting with a trailing Skills footer
// that matches an employer posting as a lexical candidate must pass its title
// directly to NewTitledSimilarity alongside the stripped description.
func TestDiceSkillsFooterLongLexicalCandidateEmbedsTitleDirectly(t *testing.T) {
	stateDir := t.TempDir()
	led, err := ledger.Open(filepath.Join(stateDir, "ledger"))
	if err != nil {
		t.Fatal(err)
	}
	defer led.Close()

	empKey, _ := posting.GreenhouseKey("acme", "us-long-1")
	diceKey := posting.Key("dc:acme:dice-skills-long")
	// Build >1024 B descriptions with high shingle overlap (~80%) so they form a lexical candidate pair.
	empDesc := ndWords("duty", 100)
	skillsFooter := "\n\nSkills\nGo, Kubernetes, Distributed Systems"
	diceDesc := ndWords("other", 20) + ndWords("duty", 80) + skillsFooter
	if len(diceDesc) <= semantic.MaxDupTextBytes {
		t.Fatalf("fixture must exceed MaxDupTextBytes (%d), got %d", semantic.MaxDupTextBytes, len(diceDesc))
	}

	add := func(k posting.Key, title, desc string, at time.Time) {
		t.Helper()
		p := posting.Posting{
			Key: k, ATS: k.ATS(), Company: "Acme", Title: title,
			Location: "Remote", Description: desc, URL: "https://example.com/job/" + string(k),
		}
		if err := led.Append(context.Background(), ledger.Event{
			V: ledger.SchemaVersion, At: at, Key: k, Status: posting.Live, Posting: &p,
		}); err != nil {
			t.Fatal(err)
		}
	}
	add(empKey, "Platform Engineer", empDesc, ndT0)
	add(diceKey, "Platform Engineer", diceDesc, ndT0.Add(time.Hour))

	cfg := config.Default()
	cfg.Semantic.Snapshot = filepath.Join(stateDir, "fake-snapshot")
	cfg.KB.Bank = filepath.Join(stateDir, "fake-bank.json")

	oldOpen := openEmbedder
	t.Cleanup(func() { openEmbedder = oldOpen })
	recEmb := &recordingEmbedder{inner: semantic.NewFakeEmbedder(64, nil)}
	closed := 0
	openEmbedder = fakeOpener(recEmb, &closed)

	warn := &bytes.Buffer{}
	w := &wired{cfg: cfg, stateDir: stateDir, led: led, warn: warn}
	ndRep, err := w.annotateNearDups(context.Background(), nil, ndT0.Add(2*time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if ndRep.Partial || ndRep.Candidates != 1 || ndRep.SimilarityErrors != 0 {
		t.Fatalf("near-dup report = %+v", ndRep)
	}
	r, ok := led.Get(diceKey)
	if !ok {
		t.Fatalf("%s missing from ledger", diceKey)
	}
	if r.Annotations[pipeline.AnnDupCandidateOf] != string(empKey) || r.Annotations[pipeline.AnnDupCosine] == "" {
		t.Fatalf("annotations = %v, want candidate_of=%s and non-empty cosine", r.Annotations, empKey)
	}
	if len(recEmb.texts) != 2 {
		t.Fatalf("embedded %d texts, want 2: %q", len(recEmb.texts), recEmb.texts)
	}
	for _, tx := range recEmb.texts {
		if !strings.HasPrefix(tx, "Platform Engineer\n") {
			t.Fatalf("embedded text missing direct title prefix: %q", tx)
		}
		if strings.Contains(tx, "Skills\n") {
			t.Fatalf("embedded text retained Dice Skills footer: %q", tx)
		}
	}
	if !strings.Contains(r.Posting.Description, skillsFooter) {
		t.Fatalf("stored Posting.Description lost Skills footer: %q", r.Posting.Description)
	}
}
