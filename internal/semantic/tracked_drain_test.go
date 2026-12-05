package semantic

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"
)

// drainEmbedder blocks every Embed until release is closed, ignoring ctx.
type drainEmbedder struct {
	release chan struct{}
	entered chan struct{}
	inside  atomic.Int32
}

func (d *drainEmbedder) Model() string { return "drain/dim=2" }
func (d *drainEmbedder) Embed(_ context.Context, texts []string, _ Kind) ([][]float32, error) {
	d.inside.Add(1)
	defer d.inside.Add(-1)
	select {
	case d.entered <- struct{}{}:
	default:
	}
	<-d.release
	rows := make([][]float32, len(texts))
	for i := range rows {
		rows[i] = []float32{1, 0}
	}
	return rows, nil
}

// With nothing pinned or in flight, AfterDrain runs f promptly, once.
func TestTrackedAfterDrainIdleRunsAtOnce(t *testing.T) {
	tr := TrackEmbedder(NewFakeEmbedder(8, nil))
	ran := make(chan struct{}, 2)
	tr.AfterDrain(func() { ran <- struct{}{} })
	select {
	case <-ran:
	case <-time.After(5 * time.Second):
		t.Fatal("f did not run within 5s with nothing in flight")
	}
	select {
	case <-ran:
		t.Fatal("f ran twice")
	case <-time.After(50 * time.Millisecond):
	}
}

// AfterDrain does not wait itself, does not run f while an abandoned Embed is
// inside, and runs f exactly once after it returns.
func TestTrackedAfterDrainWaitsForAbandonedEmbed(t *testing.T) {
	d := &drainEmbedder{release: make(chan struct{}), entered: make(chan struct{}, 1)}
	released := false
	letGo := func() {
		if !released {
			released = true
			close(d.release)
		}
	}
	t.Cleanup(letGo)
	tr := TrackEmbedder(d)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Millisecond)
	_, err := callEmbed(ctx, tr, []string{"held"}, KindQuery)
	cancel()
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("err %v, want the deadline", err)
	}
	select {
	case <-d.entered:
	case <-time.After(5 * time.Second):
		t.Fatal("Embed did not start")
	}

	var runs, under atomic.Int32
	returned := make(chan struct{})
	go func() {
		tr.AfterDrain(func() {
			if d.inside.Load() > 0 {
				under.Add(1)
			}
			runs.Add(1)
		})
		close(returned)
	}()
	select {
	case <-returned:
	case <-time.After(5 * time.Second):
		t.Fatal("AfterDrain waited instead of returning")
	}
	time.Sleep(100 * time.Millisecond)
	if runs.Load() != 0 {
		t.Fatal("f ran while the abandoned Embed was inside")
	}
	letGo()
	deadline := time.Now().Add(5 * time.Second)
	for runs.Load() == 0 {
		if time.Now().After(deadline) {
			t.Fatal("f did not run within 5s of the Embed returning")
		}
		time.Sleep(5 * time.Millisecond)
	}
	time.Sleep(50 * time.Millisecond)
	if runs.Load() != 1 || under.Load() != 0 {
		t.Fatalf("f ran %d time(s), %d under an Embed; want 1, 0", runs.Load(), under.Load())
	}
}
