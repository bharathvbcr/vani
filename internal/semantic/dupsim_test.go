package semantic

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"testing"
)

// Two roles behind the same company introduction share their first kilobyte.
// Each keeps its own title, so the embedded texts differ and the cosine is a
// real reading, not 1.000.
func TestTitleIndexKeepsRolesBehindOneIntroductionApart(t *testing.T) {
	intro := strings.Repeat("About the company. ", 80) // well over MaxDupTextBytes
	if len(intro) <= MaxDupTextBytes {
		t.Fatal("fixture too short")
	}
	a, b := intro+"You will build payment services.", intro+"You will bake the bread."
	x := NewTitleIndex()
	x.Add("Backend Engineer", a)
	x.Add("Pastry Chef", b)
	if got := x.Title(a); got != "Backend Engineer" {
		t.Errorf("a: %q", got)
	}
	if got := x.Title(b); got != "Pastry Chef" {
		t.Errorf("b: %q", got)
	}
	cos, ok, err := NewTitledSimilarity(labelSpy(), nil, x)(context.Background(), a, b)
	if err != nil || !ok {
		t.Fatal(ok, err)
	}
	if cos >= 1 {
		t.Errorf("two different roles read as identical: %.3f", cos)
	}
}

// Different descriptions that reduce to the same embedded text give no
// reading rather than a cosine of 1.000; identical descriptions still do.
func TestSimilarityOfSameEmbeddedTextIsNoReading(t *testing.T) {
	intro := strings.Repeat("About the company. ", 80)
	a, b := intro+" tail one", intro+" tail two"
	sim := NewSimilarity(labelSpy(), nil)
	cos, ok, err := sim(context.Background(), a, b)
	if err != nil || ok || cos != 0 {
		t.Errorf("same embedded text: cos=%v ok=%v err=%v; want no reading", cos, ok, err)
	}
	if cos, ok, err := sim(context.Background(), a, a); err != nil || !ok || cos != 1 {
		t.Errorf("identical: %v %v %v", cos, ok, err)
	}
}

func TestTitleIndexReportsItsBound(t *testing.T) {
	x := NewBoundedTitleIndex(2)
	if !x.Add("A", "d1") || !x.Add("B", "d2") {
		t.Fatal("adds under the bound refused")
	}
	if x.Full() {
		t.Fatal("full before any refusal")
	}
	if x.Add("", "d3") || x.Add("C", " ") {
		t.Error("blank input recorded")
	}
	if x.Full() {
		t.Error("a blank refusal counted as full")
	}
	if !x.Add("A", "d1") {
		t.Error("a repeat of a held description is not new and must succeed")
	}
	if x.Add("C", "d3") {
		t.Error("add past the bound succeeded")
	}
	if !x.Full() {
		t.Error("Full not set after a refusal")
	}
	if x.Title("d1") != "A" || x.Title("d3") != "" {
		t.Error("held entries changed or the refused one was recorded")
	}
}

func TestTitleIndexDefaultBound(t *testing.T) {
	if got := NewBoundedTitleIndex(0).max; got != MaxTitleIndex {
		t.Errorf("max < 1 gave %d", got)
	}
}

func TestTitleIndexFullIsSafeConcurrently(t *testing.T) {
	x := NewBoundedTitleIndex(10)
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			for j := 0; j < 50; j++ {
				x.Add("T", strings.Repeat("d", i*50+j+1))
				_ = x.Full()
				_ = x.Title("d")
			}
		}(i)
	}
	wg.Wait()
	if !x.Full() || len(x.t) != 10 {
		t.Errorf("full=%v held=%d", x.Full(), len(x.t))
	}
}

func TestWarmDupVectorsAndCachedLookup(t *testing.T) {
	dir := t.TempDir()
	c, err := OpenVectorCache(dir, 0)
	if err != nil {
		t.Fatal(err)
	}
	e := NewFakeEmbedder(64, nil)
	docs := []Doc{
		{Key: "gh:acme:1", Title: "Platform Engineer", Description: "Build distributed services in Go."},
		{Key: "dc:acme:2", Title: "Platform Engineer", Description: "Build distributed services in Go and Rust."},
		{Key: "dc:acme:3", Title: "Blank", Description: "   "},
		{Key: "dc:acme:4", Title: "Extra Role", Description: "Manage cloud infrastructure."},
	}
	// Cap at 2 uncached docs: 2 scored, 2 skipped (1 blank + 1 over cap).
	rep, err := WarmDupVectors(context.Background(), e, c, docs, 2)
	if err != nil {
		t.Fatal(err)
	}
	if rep.Scored != 2 || rep.Cached != 0 || rep.Skipped != 2 || rep.Failed != 0 {
		t.Fatalf("first warm report = %+v", rep)
	}
	// Reopen cache from disk and verify cached lookup finds the warmed docs without embedding.
	c2, err := OpenVectorCache(dir, 0)
	if err != nil {
		t.Fatal(err)
	}
	lookup := NewCachedDupVectorLookup(e, c2)
	if lookup == nil {
		t.Fatal("NewCachedDupVectorLookup returned nil")
	}
	if v, ok := lookup(docs[0].Title, docs[0].Description); !ok || len(v) != 64 {
		t.Fatalf("expected cached vector for doc 0, ok=%v len=%d", ok, len(v))
	}
	if _, ok := lookup(docs[3].Title, docs[3].Description); ok {
		t.Fatal("expected cache miss for doc 3 past cap")
	}
	if _, ok := lookup("Blank", "   "); ok {
		t.Fatal("expected cache miss for blank description")
	}
	// Second warm with higher cap hits cache for the first 2 and embeds the 3rd.
	rep2, err := WarmDupVectors(context.Background(), e, c2, docs, 10)
	if err != nil {
		t.Fatal(err)
	}
	if rep2.Cached != 2 || rep2.Scored != 1 || rep2.Skipped != 1 {
		t.Fatalf("second warm report = %+v", rep2)
	}
}

func TestWarmDupVectorsUnavailableAndCanceled(t *testing.T) {
	c, err := OpenVectorCache(t.TempDir(), 0)
	if err != nil {
		t.Fatal(err)
	}
	if rep, err := WarmDupVectors(context.Background(), nil, c, nil, 10); err == nil || !rep.Unavailable {
		t.Fatalf("nil embedder: rep=%+v err=%v", rep, err)
	}
	if NewCachedDupVectorLookup(nil, c) != nil || NewCachedDupVectorLookup(NewFakeEmbedder(8, nil), nil) != nil {
		t.Fatal("expected nil lookup for nil embedder or cache")
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	docs := []Doc{{Key: "dc:a:1", Title: "Engineer", Description: "Build systems."}}
	if rep, err := WarmDupVectors(ctx, NewFakeEmbedder(8, nil), c, docs, 10); err == nil || !rep.Canceled {
		t.Fatalf("canceled warm: rep=%+v err=%v", rep, err)
	}
}

func makePoolDocs(prefix string, start, count int) []Doc {
	out := make([]Doc, count)
	for i := 0; i < count; i++ {
		n := start + i
		out[i] = Doc{
			Key:         fmt.Sprintf("%s:%04d", prefix, n),
			Title:       fmt.Sprintf("%s Role %04d", prefix, n),
			Description: fmt.Sprintf("Description for %s posting %04d in distributed systems.", prefix, n),
		}
	}
	return out
}

// Acceptance Criterion 1: 1,500 uncached open employer postings, 1,000 already-cached
// recent digested board postings, 1,000 older uncached digested board postings, and
// max = 1000 embeds 500 employer postings and 500 older digested board postings.
func TestWarmDupPoolsReservesBoardQuotaPastCachedRecent(t *testing.T) {
	dir := t.TempDir()
	c, err := OpenVectorCache(dir, 0)
	if err != nil {
		t.Fatal(err)
	}
	e := NewFakeEmbedder(16, nil)

	employer := makePoolDocs("gh:acme", 0, 1500)
	recentBoard := makePoolDocs("dc:acme:recent", 0, 1000)
	olderBoard := makePoolDocs("dc:acme:older", 0, 1000)

	// Pre-populate the cache with the 1,000 recent digested board postings.
	preRep, err := WarmDupVectors(context.Background(), e, c, recentBoard, 1000)
	if err != nil || preRep.Scored != 1000 {
		t.Fatalf("pre-warm recent board: rep=%+v err=%v", preRep, err)
	}

	board := make([]Doc, 0, len(recentBoard)+len(olderBoard))
	board = append(board, recentBoard...)
	board = append(board, olderBoard...)

	rep, err := WarmDupPools(context.Background(), e, c, employer, board, 1000, 0)
	if err != nil {
		t.Fatalf("WarmDupPools: %v", err)
	}
	if rep.Scored != 1000 || rep.Cached != 1000 || rep.Skipped != 1500 || rep.Failed != 0 {
		t.Fatalf("totals = %+v, want scored=1000 cached=1000 skipped=1500 failed=0", rep)
	}
	if rep.EmployerPool == nil || rep.BoardPool == nil {
		t.Fatalf("expected non-nil pool reports: %+v", rep)
	}
	if *rep.EmployerPool != (DupPoolReport{Scored: 500, Cached: 0, Failed: 0, Skipped: 1000}) {
		t.Errorf("EmployerPool = %+v, want scored=500 cached=0 skipped=1000", *rep.EmployerPool)
	}
	if *rep.BoardPool != (DupPoolReport{Scored: 500, Cached: 1000, Failed: 0, Skipped: 500}) {
		t.Errorf("BoardPool = %+v, want scored=500 cached=1000 skipped=500", *rep.BoardPool)
	}

	// Verify the first 500 older board postings and first 500 employer postings are now cached.
	reopened, err := OpenVectorCache(dir, 0)
	if err != nil {
		t.Fatal(err)
	}
	lookup := NewCachedDupVectorLookup(e, reopened)
	for i := 0; i < 500; i++ {
		if _, ok := lookup(olderBoard[i].Title, olderBoard[i].Description); !ok {
			t.Fatalf("olderBoard[%d] not cached", i)
		}
		if _, ok := lookup(employer[i].Title, employer[i].Description); !ok {
			t.Fatalf("employer[%d] not cached", i)
		}
	}
	if _, ok := lookup(olderBoard[500].Title, olderBoard[500].Description); ok {
		t.Errorf("olderBoard[500] should have been skipped past quota")
	}
	if _, ok := lookup(employer[500].Title, employer[500].Description); ok {
		t.Errorf("employer[500] should have been skipped past quota")
	}
}

// Acceptance Criterion 2: 1,500 uncached open employer postings, 100 uncached
// digested board postings, and max = 1000 embeds all 100 digested board
// postings and spills 900 slots to employer postings (and vice versa).
func TestWarmDupPoolsSpillsUnusedQuotaBothDirections(t *testing.T) {
	t.Run("board_spills_to_employer", func(t *testing.T) {
		c, err := OpenVectorCache(t.TempDir(), 0)
		if err != nil {
			t.Fatal(err)
		}
		e := NewFakeEmbedder(16, nil)
		employer := makePoolDocs("gh:acme", 0, 1500)
		board := makePoolDocs("dc:acme", 0, 100)

		rep, err := WarmDupPools(context.Background(), e, c, employer, board, 1000, 50)
		if err != nil {
			t.Fatalf("WarmDupPools: %v", err)
		}
		if rep.Scored != 1000 || rep.Skipped != 600 || rep.Cached != 0 || rep.Failed != 0 {
			t.Fatalf("totals = %+v, want scored=1000 skipped=600", rep)
		}
		if *rep.BoardPool != (DupPoolReport{Scored: 100}) {
			t.Errorf("BoardPool = %+v, want scored=100", *rep.BoardPool)
		}
		if *rep.EmployerPool != (DupPoolReport{Scored: 900, Skipped: 600}) {
			t.Errorf("EmployerPool = %+v, want scored=900 skipped=600", *rep.EmployerPool)
		}
	})

	t.Run("employer_spills_to_board", func(t *testing.T) {
		c, err := OpenVectorCache(t.TempDir(), 0)
		if err != nil {
			t.Fatal(err)
		}
		e := NewFakeEmbedder(16, nil)
		employer := makePoolDocs("gh:acme", 0, 100)
		board := makePoolDocs("dc:acme", 0, 1500)

		rep, err := WarmDupPools(context.Background(), e, c, employer, board, 1000, 50)
		if err != nil {
			t.Fatalf("WarmDupPools: %v", err)
		}
		if rep.Scored != 1000 || rep.Skipped != 600 || rep.Cached != 0 || rep.Failed != 0 {
			t.Fatalf("totals = %+v, want scored=1000 skipped=600", rep)
		}
		if *rep.EmployerPool != (DupPoolReport{Scored: 100}) {
			t.Errorf("EmployerPool = %+v, want scored=100", *rep.EmployerPool)
		}
		if *rep.BoardPool != (DupPoolReport{Scored: 900, Skipped: 600}) {
			t.Errorf("BoardPool = %+v, want scored=900 skipped=600", *rep.BoardPool)
		}
	})
}

// Acceptance Criterion 3: duplicate DupText across both pools embeds that text
// once and does not double-count it against max.
func TestWarmDupPoolsDeduplicatesAcrossPools(t *testing.T) {
	c, err := OpenVectorCache(t.TempDir(), 0)
	if err != nil {
		t.Fatal(err)
	}
	e := NewFakeEmbedder(16, nil)

	shared := Doc{Key: "shared", Title: "Staff Go Engineer", Description: "Build reliable distributed storage systems."}
	employer := []Doc{
		{Key: "gh:acme:1", Title: "Emp 1", Description: "Employer unique description 1."},
		{Key: "gh:acme:2", Title: "Emp 2", Description: "Employer unique description 2."},
		{Key: "gh:acme:shared", Title: shared.Title, Description: shared.Description},
	}
	board := []Doc{
		{Key: "dc:acme:shared", Title: shared.Title, Description: shared.Description},
		{Key: "dc:acme:1", Title: "Board 1", Description: "Board unique description 1."},
	}

	// 4 distinct texts total across 5 docs, max = 4: all 4 must be embedded once.
	rep, err := WarmDupPools(context.Background(), e, c, employer, board, 4, 50)
	if err != nil {
		t.Fatalf("WarmDupPools: %v", err)
	}
	if rep.Scored != 4 || rep.Skipped != 0 || rep.Cached != 0 || rep.Failed != 0 {
		t.Fatalf("totals = %+v, want scored=4 skipped=0", rep)
	}
	if rep.BoardPool.Scored+rep.EmployerPool.Scored != 4 {
		t.Errorf("pool scored sum = %d, want 4 (board=%+v emp=%+v)", rep.BoardPool.Scored+rep.EmployerPool.Scored, *rep.BoardPool, *rep.EmployerPool)
	}

	// Second warm with the same inputs must count the shared text as cached once, not twice.
	rep2, err := WarmDupPools(context.Background(), e, c, employer, board, 4, 50)
	if err != nil {
		t.Fatalf("second WarmDupPools: %v", err)
	}
	if rep2.Cached != 4 || rep2.Scored != 0 || rep2.Skipped != 0 {
		t.Fatalf("second totals = %+v, want cached=4 scored=0 skipped=0", rep2)
	}
	if rep2.BoardPool.Cached+rep2.EmployerPool.Cached != 4 {
		t.Errorf("pool cached sum = %d, want 4", rep2.BoardPool.Cached+rep2.EmployerPool.Cached)
	}
}

func TestWarmDupPoolsShareBoundsAndErrors(t *testing.T) {
	c, err := OpenVectorCache(t.TempDir(), 0)
	if err != nil {
		t.Fatal(err)
	}
	if rep, err := WarmDupPools(context.Background(), nil, c, nil, nil, 10, 50); err == nil || !rep.Unavailable {
		t.Fatalf("nil embedder: rep=%+v err=%v", rep, err)
	}
	if _, err := WarmDupPools(context.Background(), NewFakeEmbedder(8, nil), nil, nil, nil, 10, 50); err == nil {
		t.Fatal("expected error for nil cache")
	}

	// Custom boardShare=20 with max=10 => 2 board, 8 employer.
	e := NewFakeEmbedder(8, nil)
	emp := makePoolDocs("gh:b", 0, 10)
	board := makePoolDocs("dc:b", 0, 10)
	rep, err := WarmDupPools(context.Background(), e, c, emp, board, 10, 20)
	if err != nil {
		t.Fatalf("WarmDupPools(share=20): %v", err)
	}
	if rep.BoardPool.Scored != 2 || rep.EmployerPool.Scored != 8 {
		t.Errorf("share=20: board=%+v emp=%+v, want 2 and 8", *rep.BoardPool, *rep.EmployerPool)
	}

	// Canceled context propagates Canceled and Failed counts to pools.
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	repC, err := WarmDupPools(ctx, e, c, makePoolDocs("gh:c", 0, 3), makePoolDocs("dc:c", 0, 3), 4, 50)
	if err == nil || !repC.Canceled {
		t.Fatalf("canceled warm: rep=%+v err=%v", repC, err)
	}
	if repC.BoardPool.Failed+repC.EmployerPool.Failed != repC.Failed || repC.Failed != 4 {
		t.Errorf("canceled pool failed = %d+%d, total=%d", repC.BoardPool.Failed, repC.EmployerPool.Failed, repC.Failed)
	}
}
