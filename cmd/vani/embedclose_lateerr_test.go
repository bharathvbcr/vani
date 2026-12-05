package main

import (
	"errors"
	"strings"
	"sync"
	"testing"
	"time"
)

// lockedBuffer is a bytes.Buffer safe for the late close's goroutine.
type lockedBuffer struct {
	mu sync.Mutex
	b  strings.Builder
}

func (l *lockedBuffer) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *lockedBuffer) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}

// A deferred close whose inner close fails is counted and reported in one
// bounded line carrying only the close error, once; it is not retried.
func TestEmbedCloseLateCloseErrorCountedAndReported(t *testing.T) {
	notes := &lockedBuffer{}
	restore := setEmbedLateCloseNotes(notes)
	t.Cleanup(restore)
	j := newJoinEmbedder(t)
	j.closeErr = errors.New("synthetic close failure\nsecond line " + strings.Repeat("x", 4096))
	emb, closeEmb := openWithJoin(t, j, func() time.Duration { return 30 * time.Millisecond })
	abandonOne(t, emb, j)
	before := embedLateCloseErrors.Load()
	if err, _ := closeBounded(t, closeEmb, 5*time.Second); !errors.Is(err, errEmbedStillRunning) {
		t.Fatalf("close err %v, want errEmbedStillRunning", err)
	}
	if n := embedLateCloseErrors.Load() - before; n != 0 {
		t.Fatalf("%d late close errors counted before the Embed returned", n)
	}
	j.letGo()
	j.waitIdle(t)
	j.waitClosedOnce(t)
	waitFor(t, 5*time.Second, "the late close error count", func() bool { return embedLateCloseErrors.Load()-before == 1 })
	time.Sleep(50 * time.Millisecond)
	if n := embedLateCloseErrors.Load() - before; n != 1 {
		t.Fatalf("%d late close errors counted, want 1", n)
	}
	out := notes.String()
	lines := strings.Split(strings.TrimSuffix(out, "\n"), "\n")
	if len(lines) != 1 || !strings.HasSuffix(out, "\n") {
		t.Fatalf("want one line, got %q", out)
	}
	if !strings.Contains(lines[0], "deferred close failed") || !strings.Contains(lines[0], "synthetic close failure") {
		t.Fatalf("line %q does not report the close error", lines[0])
	}
	if len(lines[0]) > 300 {
		t.Fatalf("line is %d bytes, want it bounded", len(lines[0]))
	}
	if err, _ := closeBounded(t, closeEmb, 5*time.Second); err != nil || j.closes.Load() != 1 {
		t.Fatalf("a later call: err %v, %d closes, want nil and 1", err, j.closes.Load())
	}
	if n := embedLateCloseErrors.Load() - before; n != 1 || strings.Count(notes.String(), "\n") != 1 {
		t.Fatalf("a later call reported again: %d counted, notes %q", n, notes.String())
	}
}
