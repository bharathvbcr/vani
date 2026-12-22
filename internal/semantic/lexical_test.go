package semantic

import (
	"errors"
	"math"
	"strings"
	"testing"
	"time"

	"github.com/bharathvbcr/Vani/internal/kbsync"
	"github.com/bharathvbcr/Vani/internal/testutil/timelimit"
)

func testLexicalBank() kbsync.Bank {
	return kbsync.Bank{
		Entries: map[string]kbsync.Entry{
			"e1": {
				Title: "ML Systems Engineer",
				Stack: `["Go", "Python", "PyTorch", "Kubernetes", "CUDA", "gRPC", "PostgreSQL"]`,
				Bullets: []string{
					"b1", "b2", "b3",
				},
			},
			"e2": {
				Title: "Backend Software Engineer",
				Stack: `["Go", "Docker", "Distributed Systems", "Redis", "Linux"]`,
				Bullets: []string{
					"b4", "b5",
				},
			},
		},
		Bullets: map[string]kbsync.Bullet{
			"b1": {Text: "Built distributed LLM inference serving pipelines in Go and Python on Kubernetes."},
			"b2": {Text: "Implemented custom CUDA kernels and quantization to cut GPU serving latency."},
			"b3": {Text: "Trained and evaluated retrieval-augmented generation models using PyTorch."},
			"b4": {Text: "Designed low-latency gRPC microservices backed by PostgreSQL and Redis."},
			"b5": {Text: "Automated CI/CD deployment workflows and Linux container observability."},
		},
	}
}

func testLexicalProfile(t *testing.T) Profile {
	t.Helper()
	p, err := ProfileFromBank(testLexicalBank(), "Early-career software, ML or systems engineering roles building distributed systems and LLM infrastructure.")
	if err != nil {
		t.Fatalf("ProfileFromBank: %v", err)
	}
	return p
}

func TestLexicalScorerAnchorCalibration(t *testing.T) {
	p := testLexicalProfile(t)
	sc, err := NewLexicalScorer(p)
	if err != nil {
		t.Fatalf("NewLexicalScorer: %v", err)
	}
	cal := sc.Calibration()
	if cal.Ceil-cal.Floor < minSpread {
		t.Fatalf("calibration spread too narrow: floor=%.4f ceil=%.4f", cal.Floor, cal.Ceil)
	}

	// Off-domain anchors must score near 0.
	for _, a := range offDomainAnchors {
		m := sc.Score(a.title, a.desc)
		if m.Unscoreable {
			t.Fatalf("off-domain anchor %q marked unscoreable: %s", a.title, m.Reason)
		}
		if m.Score > 0.15 {
			t.Errorf("off-domain anchor %q scored %.4f (raw=%.4f), want near 0 (<= 0.15)", a.title, m.Score, m.Raw)
		}
	}

	// Strong on-domain posting must score near 1.
	onTitle := "Software Engineer, ML Systems Infrastructure"
	onDesc := strings.Join([]string{
		"Requirements:",
		"- Build distributed LLM inference serving systems in Go and Python.",
		"- Deploy and scale ML services on Kubernetes and Linux containers.",
		"- Optimize GPU inference latency using PyTorch and CUDA kernels.",
		"- Design low-latency gRPC microservices with PostgreSQL and Redis.",
		"- Improve CI/CD pipelines and observability for production backend services.",
		"- Collaborate on retrieval-augmented generation and model evaluation.",
		"- Debug distributed systems bottlenecks across multi-node clusters.",
		"- Write clean, well-tested Go and Python backend infrastructure code.",
	}, "\n")
	m := sc.Score(onTitle, onDesc)
	if m.Unscoreable {
		t.Fatalf("on-domain posting marked unscoreable: %s", m.Reason)
	}
	if m.Score < 0.70 {
		t.Errorf("on-domain posting scored %.4f (raw=%.4f, floor=%.4f, ceil=%.4f, distinct=%d), want near 1 (>= 0.70)",
			m.Score, m.Raw, cal.Floor, cal.Ceil, m.DistinctChunks)
	}
	if len(m.Evidence) == 0 {
		t.Error("expected non-empty evidence for on-domain posting")
	}
}

func TestLexicalScorerDeterminismAndSynonyms(t *testing.T) {
	sc, err := NewLexicalScorer(testLexicalProfile(t))
	if err != nil {
		t.Fatalf("NewLexicalScorer: %v", err)
	}
	title := "Machine Learning & Back-End Software Engineer"
	desc := "Build k8s microservices in Golang and PyTorch with Postgres and CI/CD pipelines for LLM serving."

	first := sc.Score(title, desc)
	for i := 0; i < 10; i++ {
		got := sc.Score(title, desc)
		if got.Score != first.Score || got.Raw != first.Raw || got.Tokens != first.Tokens {
			t.Fatalf("non-deterministic score on run %d: got %+v, want %+v", i, got, first)
		}
	}
	if first.Score < 0.35 {
		t.Errorf("synonym-rich on-domain posting scored too low: %.4f", first.Score)
	}
}

func TestLexicalScorerTrackAndSeniorityAlignment(t *testing.T) {
	sc, err := NewLexicalScorer(testLexicalProfile(t))
	if err != nil {
		t.Fatalf("NewLexicalScorer: %v", err)
	}
	desc := "Build distributed services in Go and Python on Kubernetes with PostgreSQL and gRPC."
	aligned := sc.Score("Junior ML Systems Engineer", desc)
	contrasting := sc.Score("VP of Sales", desc)
	if aligned.Score <= contrasting.Score {
		t.Errorf("aligned title (%.4f) should score above contrasting seniority/track title (%.4f)", aligned.Score, contrasting.Score)
	}
}

func TestLexicalScorerErrorsAndGenericTarget(t *testing.T) {
	if _, err := NewLexicalScorer(Profile{}); !errors.Is(err, ErrEmpty) {
		t.Fatalf("empty profile err = %v, want ErrEmpty", err)
	}
	// GenericTarget is preserved on the scorer.
	pGen, err := ProfileFromBank(testLexicalBank(), "")
	if err != nil {
		t.Fatalf("ProfileFromBank generic: %v", err)
	}
	if !pGen.GenericTarget {
		t.Fatal("expected Profile.GenericTarget = true")
	}
	scGen, err := NewLexicalScorer(pGen)
	if err != nil {
		t.Fatalf("NewLexicalScorer generic: %v", err)
	}
	if !scGen.GenericTarget() {
		t.Fatal("expected LexicalScorer.GenericTarget() = true")
	}

	// Degenerate calibration (target completely disjoint from profile vocabulary).
	pDisjoint := Profile{
		Target: "Quantum astrobotany hydroponics curator",
		Chunks: []Chunk{{Label: "skills", Text: "Skills: plumbing carpentry masonry welding", Weight: 1}},
	}
	if _, err := NewLexicalScorer(pDisjoint); !errors.Is(err, ErrCalibration) {
		t.Fatalf("disjoint profile err = %v, want ErrCalibration", err)
	}
}

func TestLexicalScorerAdversarialInputs(t *testing.T) {
	sc, err := NewLexicalScorer(testLexicalProfile(t))
	if err != nil {
		t.Fatalf("NewLexicalScorer: %v", err)
	}

	// Empty and sparse inputs fail open (Unscoreable).
	for _, tc := range []struct {
		name, title, desc string
	}{
		{"empty", "", ""},
		{"whitespace", "   ", "\t\n  "},
		{"punctuation only", "!!!", "??? --- ***"},
		{"too few tokens", "Hi", "a the of in"},
	} {
		m := sc.Score(tc.title, tc.desc)
		if !m.Unscoreable {
			t.Errorf("%s: expected Unscoreable=true, got %+v", tc.name, m)
		}
	}

	// Oversized HTML (> MaxDescriptionBytes) stays bounded in time and does not panic.
	hugeHTML := "<div>" + strings.Repeat("<p>Pastry chef baking croissants and decorating wedding cakes daily.</p>\n", 8000) + "</div>"
	start := time.Now()
	mHuge := sc.Score("Pastry Chef", hugeHTML)
	if elapsed := time.Since(start); elapsed > timelimit.Limit(5*time.Second) {
		t.Errorf("oversized HTML took %v, expected bounded time", elapsed)
	}
	if math.IsNaN(mHuge.Score) || mHuge.Score < 0 || mHuge.Score > 1 {
		t.Errorf("oversized HTML invalid score: %+v", mHuge)
	}
	if mHuge.Score > 0.15 {
		t.Errorf("oversized off-domain HTML scored %.4f, want <= 0.15", mHuge.Score)
	}

	// Repeated keyword stuffing cannot produce a full-evidence score of 1.
	stuffedLine := strings.Repeat("kubernetes ", 200)
	stuffedDesc := strings.Repeat(stuffedLine+"\n", 30)
	mStuff := sc.Score("Role", stuffedDesc)
	if mStuff.DistinctChunks > 2 {
		t.Errorf("stuffed repeated lines produced %d distinct chunks, expected deduplication <= 2", mStuff.DistinctChunks)
	}
	if !mStuff.Thin && mStuff.Score >= 0.9 {
		t.Errorf("keyword stuffing should not evade Thin/evidence discount: %+v", mStuff)
	}

	// Non-ASCII and invalid UTF-8 inputs never panic and return bounded scores.
	nonASCII := "\xff\xfe 日本語エンジニアリング 🚀 café naïve résumé " + strings.Repeat("患者ケア看護 ", 20)
	mUTF := sc.Score("看護師 \xff", nonASCII)
	if math.IsNaN(mUTF.Score) || mUTF.Score < 0 || mUTF.Score > 1 {
		t.Errorf("non-ASCII invalid score: %+v", mUTF)
	}
}

func BenchmarkLexicalScorerScore(b *testing.B) {
	p, err := ProfileFromBank(testLexicalBank(), "Early-career software, ML or systems engineering roles building distributed systems and LLM infrastructure.")
	if err != nil {
		b.Fatal(err)
	}
	sc, err := NewLexicalScorer(p)
	if err != nil {
		b.Fatal(err)
	}
	title := "Software Engineer, ML Infrastructure"
	desc := strings.Join([]string{
		"Responsibilities:",
		"- Build distributed LLM inference serving pipelines in Go and Python on Kubernetes.",
		"- Optimize CUDA kernels and PyTorch model serving latency across GPU clusters.",
		"- Maintain PostgreSQL, Redis, and gRPC backend microservices.",
		"- Improve observability and CI/CD automation on Linux.",
	}, "\n")

	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		_ = sc.Score(title, desc)
	}
}
