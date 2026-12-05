package semantic

import (
	"bytes"
	"context"
	"errors"
	"io/fs"
	"math"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// countEmbedder wraps an Embedder and records every text and kind it is given.
type countEmbedder struct {
	Embedder
	mu    sync.Mutex
	texts []string
	kinds []Kind
	err   error
}

func (c *countEmbedder) Embed(ctx context.Context, texts []string, kind Kind) ([][]float32, error) {
	c.mu.Lock()
	c.texts = append(c.texts, texts...)
	for range texts {
		c.kinds = append(c.kinds, kind)
	}
	err := c.err
	c.mu.Unlock()
	if err != nil {
		return nil, err
	}
	return c.Embedder.Embed(ctx, texts, kind)
}

func (c *countEmbedder) seen() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]string(nil), c.texts...)
}

func synEmbedder() *countEmbedder {
	return &countEmbedder{Embedder: NewFakeEmbedder(256, [][]string{{"education", "degree", "diploma"}, {"kubernetes", "k8s"}})}
}

func TestRankScoresSynonymsAboveUnrelatedWording(t *testing.T) {
	e := synEmbedder()
	r := NewRanker(e, "", KindQuery, KindDocument)
	docs := []string{"favourite colour", "highest degree", "phone number"}
	got, err := r.Rank(context.Background(), "level of education", docs)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != len(docs) {
		t.Fatalf("%d scores for %d docs", len(got), len(docs))
	}
	if !(got[1] > got[0] && got[1] > got[2]) {
		t.Fatalf("synonym doc did not score highest: %v", got)
	}
	for i, s := range got {
		if math.IsNaN(s) || s < -1.0001 || s > 1.0001 {
			t.Errorf("score %d = %v is not a cosine", i, s)
		}
	}
	for i, k := range e.kinds {
		want := KindDocument
		if e.texts[i] == "level of education" {
			want = KindQuery
		}
		if k != want {
			t.Errorf("text %d embedded as %q, want %q", i, k, want)
		}
	}
}

func TestRankFailsClosedAndNeverReturnsZeroScoresForAFailure(t *testing.T) {
	ctx := context.Background()
	for name, err := range map[string]error{
		"unavailable": ErrUnavailable,
		"embed":       ErrEmbed,
		"other":       errors.New("boom"),
	} {
		e := synEmbedder()
		e.err = err
		got, rerr := NewRanker(e, "", KindQuery, KindDocument).Rank(ctx, "level of education", []string{"degree", "colour"})
		if rerr == nil || got != nil {
			t.Errorf("%s: scores %v err %v, want nil and an error", name, got, rerr)
		}
		if err == ErrUnavailable && !errors.Is(rerr, ErrUnavailable) {
			t.Errorf("%s: err %v does not wrap ErrUnavailable", name, rerr)
		}
	}
	// A nil embedder is unavailable, not an empty ranking.
	if _, err := NewRanker(nil, "", KindQuery, KindDocument).Rank(ctx, "q", []string{"d"}); !errors.Is(err, ErrUnavailable) {
		t.Errorf("nil embedder: %v", err)
	}
	// A canceled context stops the call.
	cctx, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := NewRanker(synEmbedder(), "", KindQuery, KindDocument).Rank(cctx, "q", []string{"d"}); err == nil {
		t.Error("canceled context ranked anyway")
	}
}

func TestRankBounds(t *testing.T) {
	ctx := context.Background()
	r := NewRanker(synEmbedder(), "", KindQuery, KindDocument)
	if got, err := r.Rank(ctx, "q", nil); err != nil || len(got) != 0 {
		t.Errorf("no docs: %v %v", got, err)
	}
	if _, err := r.Rank(ctx, "   ", []string{"d"}); !errors.Is(err, ErrBounds) {
		t.Errorf("blank query: %v", err)
	}
	if _, err := r.Rank(ctx, "q", make([]string, MaxSimilarTexts+1)); !errors.Is(err, ErrBounds) {
		t.Errorf("too many docs: %v", err)
	}
	// An over-long text is cut, not refused, and still ranks.
	long := strings.Repeat("degree ", 400)
	got, err := r.Rank(ctx, long, []string{long})
	if err != nil || len(got) != 1 {
		t.Fatalf("long text: %v %v", got, err)
	}
	// A blank doc ranks last and is never embedded.
	e := synEmbedder()
	got, err = NewRanker(e, "", KindQuery, KindDocument).Rank(ctx, "degree", []string{"", "diploma"})
	if err != nil || got[0] >= got[1] {
		t.Fatalf("blank doc: %v %v", got, err)
	}
	for _, s := range e.seen() {
		if strings.TrimSpace(s) == "" {
			t.Error("a blank text reached the embedder")
		}
	}
}

func TestRankCachesDocumentVectorsOnlyAndStoresNoText(t *testing.T) {
	dir := t.TempDir()
	ctx := context.Background()
	e := synEmbedder()
	r := NewRanker(e, dir, KindQuery, KindDocument)
	docs := []string{"ZQXV-doc-alpha", "ZQXV-doc-beta"}
	first, err := r.Rank(ctx, "ZQXV-query-one", docs)
	if err != nil {
		t.Fatal(err)
	}
	n := len(e.seen())
	second, err := r.Rank(ctx, "ZQXV-query-two", docs)
	if err != nil {
		t.Fatal(err)
	}
	if got := len(e.seen()) - n; got != 1 {
		t.Fatalf("second rank embedded %d texts, want only the new query", got)
	}
	_ = first
	_ = second
	c, err := OpenVectorCache(dir, 0)
	if err != nil {
		t.Fatal(err)
	}
	if got := len(c.entries); got != len(docs) {
		t.Fatalf("cache holds %d vectors, want %d (documents, not queries)", got, len(docs))
	}
	files := 0
	_ = filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		files++
		raw, _ := os.ReadFile(p)
		if bytes.Contains(raw, []byte("ZQXV")) {
			t.Errorf("seeded text found in %s", filepath.Base(p))
		}
		return nil
	})
	if files == 0 {
		t.Fatal("nothing was cached: the test is not exercising the cache")
	}
}

func TestLazyRankerOpensAndWritesNothingUntilRanked(t *testing.T) {
	dir := t.TempDir()
	opened := 0
	r := newRanker(func(context.Context) (Embedder, func() error, error) {
		opened++
		return synEmbedder(), func() error { return nil }, nil
	}, dir, KindQuery, KindDocument)
	if opened != 0 {
		t.Fatal("constructing a ranker opened the embedder")
	}
	if ents, _ := os.ReadDir(dir); len(ents) != 0 {
		t.Fatalf("constructing a ranker wrote %d files", len(ents))
	}
	if err := r.Close(); err != nil || opened != 0 {
		t.Fatalf("Close before use: %v opened=%d", err, opened)
	}
	r2 := newRanker(func(context.Context) (Embedder, func() error, error) {
		opened++
		return synEmbedder(), func() error { return nil }, nil
	}, dir, KindQuery, KindDocument)
	for i := 0; i < 3; i++ {
		if _, err := r2.Rank(context.Background(), "degree", []string{"diploma"}); err != nil {
			t.Fatal(err)
		}
	}
	if opened != 1 {
		t.Fatalf("embedder opened %d times, want once", opened)
	}
}

func TestRankerOpenFailureIsUnavailableAndRetries(t *testing.T) {
	calls := 0
	r := newRanker(func(context.Context) (Embedder, func() error, error) {
		calls++
		return nil, nil, errors.New("no snapshot at /secret/path")
	}, "", KindQuery, KindDocument)
	for i := 0; i < 2; i++ {
		if _, err := r.Rank(context.Background(), "q", []string{"d"}); !errors.Is(err, ErrUnavailable) {
			t.Fatalf("open failure: %v", err)
		}
	}
	if calls != 2 {
		t.Fatalf("open attempted %d times; a failure must not be remembered as success", calls)
	}
}

func TestStubTesslRankerIsUnavailable(t *testing.T) {
	if TesslBuilt {
		t.Skip("this build carries the real embedder")
	}
	r := NewTesslRanker(TesslConfig{Snapshot: "/nonexistent/snapshot"}, "", KindQuery, KindDocument)
	if _, err := r.Rank(context.Background(), "q", []string{"d"}); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("%v", err)
	}
}

// blockEmbedder signals each call on started and then waits for release or
// for the call's own context to end.
type blockEmbedder struct {
	Embedder
	started chan struct{}
	release chan struct{}
}

func (b *blockEmbedder) Embed(ctx context.Context, texts []string, kind Kind) ([][]float32, error) {
	select {
	case b.started <- struct{}{}:
	default:
	}
	select {
	case <-b.release:
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	return b.Embedder.Embed(ctx, texts, kind)
}

// A Rank waiting behind another one keeps its own deadline: it returns when
// its context ends, not when the Rank ahead of it lets go.
func TestRankWaitingForAnotherRankKeepsItsOwnDeadline(t *testing.T) {
	b := &blockEmbedder{Embedder: NewFakeEmbedder(64, nil), started: make(chan struct{}, 1), release: make(chan struct{})}
	defer close(b.release)
	r := NewRanker(b, "", KindQuery, KindDocument)
	first, cancelFirst := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancelFirst()
	done := make(chan struct{})
	go func() {
		defer close(done)
		_, _ = r.Rank(first, "query", []string{"held doc"})
	}()
	<-b.started

	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	start := time.Now()
	_, err := r.Rank(ctx, "query", []string{"waiting doc"})
	if waited := time.Since(start); waited > time.Second {
		t.Errorf("the second Rank waited %v for the first to let go; its deadline was 100ms", waited)
	}
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("err = %v, want the waiting Rank's deadline", err)
	}
	cancelFirst()
	<-done
}
