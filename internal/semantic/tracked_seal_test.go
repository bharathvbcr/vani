package semantic

import (
	"context"
	"errors"
	"math/rand"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// countingEmbedder counts the Embed calls that reach it.
type countingEmbedder struct {
	Embedder
	calls atomic.Int32
}

func (c *countingEmbedder) Embed(ctx context.Context, texts []string, k Kind) ([][]float32, error) {
	c.calls.Add(1)
	return c.Embedder.Embed(ctx, texts, k)
}

// counts reads a tracker's pins and holds.
func counts(t *TrackedEmbedder) (pins, holds int) {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.pins, t.holds
}

// An idle tracker seals; after that neither callEmbed nor Embed reaches the
// inner embedder, both answer ErrUnavailable, and the tracker stays drained.
func TestTrackedSealIfIdleRefusesLaterEmbeds(t *testing.T) {
	inner := &countingEmbedder{Embedder: NewFakeEmbedder(8, nil)}
	tr := TrackEmbedder(inner)
	if !tr.SealIfIdle() {
		t.Fatal("an idle tracker did not seal")
	}
	if _, err := callEmbed(context.Background(), tr, []string{"one synthetic text"}, KindDocument); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("callEmbed after the seal: err %v, want ErrUnavailable", err)
	}
	if _, err := tr.Embed(context.Background(), []string{"one synthetic text"}, KindDocument); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("Embed after the seal: err %v, want ErrUnavailable", err)
	}
	if n := inner.calls.Load(); n != 0 {
		t.Fatalf("%d Embed calls reached the inner embedder after the seal", n)
	}
	if p, h := counts(tr); p != 0 || h != 0 || !tr.Wait(0) {
		t.Fatalf("after refused calls: pins %d holds %d, want a drained tracker", p, h)
	}
	if !tr.SealIfIdle() {
		t.Fatal("a sealed tracker did not report itself sealed")
	}
}

// With a call inside, SealIfIdle refuses and changes nothing: once the call
// returns, a new call still reaches the inner embedder.
func TestTrackedSealIfIdleWithCallInsideChangesNothing(t *testing.T) {
	tr, _, release := abandonedTracker(t)
	if tr.SealIfIdle() {
		t.Fatal("sealed with an Embed inside")
	}
	release()
	if !tr.Wait(5 * time.Second) {
		t.Fatal("not drained 5s after the Embed returned")
	}
	if _, err := callEmbed(context.Background(), tr, []string{"one synthetic text"}, KindDocument); err != nil {
		t.Fatalf("a call after a refused seal: %v", err)
	}
}

// orderEmbedder's first Embed blocks until release; every Embed that starts
// after closing is set counts as a violation.
type orderEmbedder struct {
	first      atomic.Bool
	release    chan struct{}
	entered    chan struct{}
	closing    atomic.Bool
	violations atomic.Int32
	starts     atomic.Int32
}

func (o *orderEmbedder) Model() string { return "order/dim=2" }
func (o *orderEmbedder) Embed(_ context.Context, texts []string, _ Kind) ([][]float32, error) {
	if o.closing.Load() {
		o.violations.Add(1)
	}
	o.starts.Add(1)
	if o.first.CompareAndSwap(false, true) {
		close(o.entered)
		<-o.release
	}
	rows := make([][]float32, len(texts))
	for i := range rows {
		rows[i] = []float32{1, 0}
	}
	return rows, nil
}

// SealAtDrain seals at the instant the count reaches zero: while other
// goroutines keep calling, no Embed starts once the callback has begun, and
// the callers then get ErrUnavailable.
func TestTrackedSealAtDrainNoEmbedAfterCallback(t *testing.T) {
	o := &orderEmbedder{release: make(chan struct{}), entered: make(chan struct{})}
	var once sync.Once
	release := func() { once.Do(func() { close(o.release) }) }
	t.Cleanup(release)
	tr := TrackEmbedder(o)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	_, err := callEmbed(ctx, tr, []string{"held"}, KindQuery)
	cancel()
	if err == nil {
		t.Fatal("the abandoned call returned without an error")
	}
	select {
	case <-o.entered:
	case <-time.After(5 * time.Second):
		t.Fatal("Embed did not start")
	}

	began := make(chan struct{})
	var runs atomic.Int32
	tr.SealAtDrain(func() {
		o.closing.Store(true)
		runs.Add(1)
		close(began)
	})
	stop := make(chan struct{})
	var (
		wg       sync.WaitGroup
		stopOnce sync.Once
		refused  atomic.Int32
	)
	stopWorkers := func() { stopOnce.Do(func() { close(stop); wg.Wait() }) }
	for w := 0; w < 4; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			rng := rand.New(rand.NewSource(int64(w)))
			for {
				select {
				case <-stop:
					return
				default:
				}
				if _, err := callEmbed(context.Background(), tr, []string{"one synthetic text"}, KindDocument); errors.Is(err, ErrUnavailable) {
					refused.Add(1)
				}
				time.Sleep(time.Duration(rng.Intn(200)) * time.Microsecond)
			}
		}()
	}
	defer stopWorkers() // every exit path, a t.Fatal included
	time.Sleep(20 * time.Millisecond)
	release()
	select {
	case <-began:
	case <-time.After(10 * time.Second):
		t.Fatal("the seal-at-drain callback did not run within 10s")
	}
	time.Sleep(20 * time.Millisecond)
	stopWorkers()
	if v := o.violations.Load(); v != 0 {
		t.Fatalf("%d Embed calls started after the callback began", v)
	}
	if refused.Load() == 0 {
		t.Fatal("no call was refused after the seal")
	}
	if r := runs.Load(); r != 1 {
		t.Fatalf("callback ran %d times, want 1", r)
	}
	if p, h := counts(tr); p != 0 || h != 0 {
		t.Fatalf("pins %d holds %d after the seal, want 0 0", p, h)
	}
}

// An outer tracker over a sealed inner one stays balanced: pin then Embed
// returns ErrUnavailable, pin then unpin does nothing harmful, callEmbed is
// refused, and both trackers end with no pin or hold and no panic.
func TestTrackedNestedOverSealedInnerStaysBalanced(t *testing.T) {
	base := &countingEmbedder{Embedder: NewFakeEmbedder(8, nil)}
	inner := TrackEmbedder(base)
	outer := &TrackedEmbedder{Embedder: inner}
	if !inner.SealIfIdle() {
		t.Fatal("the idle inner tracker did not seal")
	}
	check := func(step string) {
		t.Helper()
		for name, tr := range map[string]*TrackedEmbedder{"inner": inner, "outer": outer} {
			if p, h := counts(tr); p != 0 || h != 0 || !tr.Wait(0) {
				t.Fatalf("%s: %s tracker has pins %d holds %d, want 0 0", step, name, p, h)
			}
		}
	}

	outer.pin()
	if _, err := outer.Embed(context.Background(), []string{"one synthetic text"}, KindDocument); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("pin+Embed over a sealed inner: err %v, want ErrUnavailable", err)
	}
	check("pin+Embed")

	outer.pin()
	outer.unpin()
	check("pin+unpin")

	if _, err := callEmbed(context.Background(), outer, []string{"one synthetic text"}, KindDocument); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("callEmbed over a sealed inner: err %v, want ErrUnavailable", err)
	}
	check("callEmbed")

	if n := base.calls.Load(); n != 0 {
		t.Fatalf("%d Embed calls reached the embedder under the sealed tracker", n)
	}
}
