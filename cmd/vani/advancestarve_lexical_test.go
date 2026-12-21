package main

import (
	"slices"
	"testing"
	"time"

	"github.com/bharathvbcr/Vani/internal/config"
	"github.com/bharathvbcr/Vani/internal/kbsync"
	"github.com/bharathvbcr/Vani/internal/ledger"
	"github.com/bharathvbcr/Vani/internal/pipeline"
	"github.com/bharathvbcr/Vani/internal/posting"
	"github.com/bharathvbcr/Vani/internal/semantic"
)

func testCmdLexicalGate(t *testing.T, cfg config.Config) *pipeline.LexicalGate {
	t.Helper()
	b := kbsync.Bank{
		Entries: map[string]kbsync.Entry{
			"e1": {
				Title:   "ML Systems Engineer",
				Stack:   `["Go", "Python", "PyTorch", "Kubernetes", "CUDA", "gRPC", "PostgreSQL"]`,
				Bullets: []string{"b1", "b2"},
			},
		},
		Bullets: map[string]kbsync.Bullet{
			"b1": {Text: "Built distributed LLM inference serving pipelines in Go and Python on Kubernetes."},
			"b2": {Text: "Designed low-latency gRPC microservices backed by PostgreSQL and CUDA kernels."},
		},
	}
	p, err := semantic.ProfileFromBank(b, "Early-career software, ML or systems engineering roles building distributed systems and LLM infrastructure.")
	if err != nil {
		t.Fatalf("ProfileFromBank: %v", err)
	}
	sc, err := semantic.NewLexicalScorer(p)
	if err != nil {
		t.Fatalf("NewLexicalScorer: %v", err)
	}
	return &pipeline.LexicalGate{
		Scorer:       sc,
		MinScore:     0.15,
		HoldoutPct:   0,
		IncludeMatch: lexicalIncludeMatch(cfg),
	}
}

func TestPromoteStarvedSkipsLexicallyScreenedAndPreservesSurviving(t *testing.T) {
	pinStarveClock(t)
	cfg := config.Default()
	cfg.TitleSignals.Include = []string{"Special Pastry"}
	gate := testCmdLexicalGate(t, cfg)

	// 10 fresh postings fill the 8-slot cap; 5 starved postings sit past the cap.
	var todo []ledger.Record
	for i := 0; i < 10; i++ {
		todo = append(todo, freshRec(i))
	}

	offDesc := "Prepare breads, croissants and plated desserts for daily bakery service.\nDecorate custom wedding cakes and manage bakery ovens."
	onDesc := "Build distributed LLM inference serving pipelines in Go and Python on Kubernetes.\nOptimize CUDA kernels and gRPC microservices with PostgreSQL."

	// Oldest (10 days): off-domain -> must be skipped by lexical starvation guard.
	rOff := starvedRec(0, 10*24*time.Hour)
	rOff.Posting.Title = "Pastry Chef"
	rOff.Posting.Description = offDesc

	// 9 days: already annotated as lexically screened -> must be skipped.
	rAnnotated := starvedRec(1, 9*24*time.Hour)
	rAnnotated.Posting.Title = "Software Engineer"
	rAnnotated.Posting.Description = onDesc
	rAnnotated.Annotations = map[string]string{pipeline.AnnTriageSkipped: pipeline.CauseLexicalScreened}

	// 8 days: on-domain surviving -> must be promoted!
	rOn := starvedRec(2, 8*24*time.Hour)
	rOn.Posting.Title = "Software Engineer, ML Systems"
	rOn.Posting.Description = onDesc

	// 7 days: sparse / unscoreable (fail-open) -> must preserve starvation protection!
	rSparse := starvedRec(3, 7*24*time.Hour)
	rSparse.Posting.Title = "   "
	rSparse.Posting.Description = "a the of in on at"

	// 6 days: off-domain but protected -> eligible if share allows.
	rProt := starvedRec(4, 6*24*time.Hour)
	rProt.Posting.Title = "Pastry Chef"
	rProt.Posting.Description = offDesc

	// 5 days: off-domain but explicitly included by title_signals.include -> eligible if share allows.
	rIncl := starvedRec(5, 5*24*time.Hour)
	rIncl.Posting.Title = "Special Pastry Chef"
	rIncl.Posting.Description = offDesc

	todo = append(todo, rOff, rAnnotated, rOn, rSparse, rProt, rIncl)
	all := slices.Clone(todo)

	protect := func(k posting.Key) bool { return k == rProt.Key }
	// With slots=16, share=4, all 4 eligible starved postings (rOn, rSparse, rProt, rIncl)
	// should be promoted while rOff and rAnnotated are excluded.
	for i := 10; i < 18; i++ {
		todo = append([]ledger.Record{freshRec(i)}, todo...)
	}
	all = slices.Clone(todo)

	orderAdvance(todo, all, nil, withSlots(16), withLexicalScreened(lexicalStarvationPredicate(gate, protect)))

	promoted := starveKeys(todo[:4])
	want := []posting.Key{rOn.Key, rSparse.Key, rProt.Key, rIncl.Key}
	if !slices.Equal(promoted, want) {
		t.Fatalf("promoted starved keys = %v, want %v (off-domain %s and annotated %s must be excluded)", promoted, want, rOff.Key, rAnnotated.Key)
	}
	for _, k := range starveKeys(todo[:16]) {
		if k == rOff.Key || k == rAnnotated.Key {
			t.Fatalf("lexically screened posting %s took an advance slot", k)
		}
	}
}
