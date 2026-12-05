package semantic

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"
)

// The tests below drive a Ranker whose embedder never honours its context:
// the worst case callEmbed abandons. They pin what the Ranker owes then: the
// caller still returns by its deadline, no second Embed runs beside the
// abandoned one, and the model is not closed while that Embed is inside it.

// waitBound bounds every wait in these tests, so a broken Ranker fails a test
// instead of hanging it.
const waitBound = 2 * time.Second

// rankSlack is how far past its deadline a Rank may return. Over 480 timed-out
// Ranks (-race -count=30 on a loaded host) the worst overshoot was 3.5 ms
// (median 2.0 ms); 500 ms leaves a wide margin for slow CI.
const rankSlack = 500 * time.Millisecond

// stuckEmbedder blocks every Embed of kind block (every kind when block is "")
// until release is closed, whatever its context says. It records how many
// calls are inside at once and the order of the calls' exits.
type stuckEmbedder struct {
	Embedder
	block   Kind
	release chan struct{}
	freed   sync.Once
	entered chan struct{}

	mu      sync.Mutex
	in      int
	maxIn   int
	calls   int
	events  []string
	closes  int
	badClos int // closes that ran while an Embed was inside
}

func newStuck(block Kind) *stuckEmbedder {
	return &stuckEmbedder{
		Embedder: NewFakeEmbedder(64, nil),
		block:    block,
		release:  make(chan struct{}),
		entered:  make(chan struct{}, 64),
	}
}

func (s *stuckEmbedder) Embed(_ context.Context, texts []string, kind Kind) ([][]float32, error) {
	s.mu.Lock()
	s.in++
	s.calls++
	s.maxIn = max(s.maxIn, s.in)
	s.mu.Unlock()
	if s.block == "" || kind == s.block {
		s.entered <- struct{}{}
		<-s.release // ignores ctx: the worst case
	}
	rows, err := s.Embedder.Embed(context.Background(), texts, kind)
	s.mu.Lock()
	s.in--
	s.events = append(s.events, "embed-exit")
	s.mu.Unlock()
	return rows, err
}

// free lets every held and later Embed through. Safe to call twice.
func (s *stuckEmbedder) free() { s.freed.Do(func() { close(s.release) }) }

func (s *stuckEmbedder) close() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.closes++
	if s.in > 0 {
		s.badClos++
	}
	s.events = append(s.events, "close")
	return nil
}

type stuckStats struct{ in, maxIn, calls, closes, badClos int }

func (s *stuckEmbedder) stats() stuckStats {
	s.mu.Lock()
	defer s.mu.Unlock()
	return stuckStats{s.in, s.maxIn, s.calls, s.closes, s.badClos}
}

func (s *stuckEmbedder) lastEvents() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.events...)
}

// stuckRanker is a Ranker over s whose close is s.close; opens counts opens.
func stuckRanker(t *testing.T, s *stuckEmbedder) (*Ranker, *int) {
	t.Helper()
	var mu sync.Mutex
	opens := 0
	r := newRanker(func(context.Context) (Embedder, func() error, error) {
		mu.Lock()
		opens++
		mu.Unlock()
		return s, s.close, nil
	}, "", KindQuery, KindDocument)
	t.Cleanup(s.free)
	return r, &opens
}

// rankBy runs one Rank with a timeout of d. It fails the test if Rank returns
// more than rankSlack after its deadline, and stops it (a hang watchdog) if
// Rank has not returned within d plus waitBound.
func rankBy(t *testing.T, r *Ranker, d time.Duration, doc string) ([]float64, error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), d)
	defer cancel()
	type res struct {
		got []float64
		err error
	}
	ch := make(chan res, 1)
	start := time.Now()
	go func() {
		got, err := r.Rank(ctx, "query wording", []string{doc})
		ch <- res{got, err}
	}()
	select {
	case x := <-ch:
		if took := time.Since(start); took > d+rankSlack {
			t.Errorf("Rank took %v with a %v deadline (slack %v)", took, d, rankSlack)
		}
		return x.got, x.err
	case <-time.After(d + waitBound):
		t.Fatalf("Rank did not return within %v of its %v deadline", waitBound, d)
		return nil, nil
	}
}

func waitEntered(t *testing.T, s *stuckEmbedder) {
	t.Helper()
	select {
	case <-s.entered:
	case <-time.After(waitBound):
		t.Fatal("Embed was never entered")
	}
}

// abandon runs one Rank that times out with its Embed still inside s.
func abandon(t *testing.T, r *Ranker, s *stuckEmbedder) {
	t.Helper()
	got, err := rankBy(t, r, 50*time.Millisecond, "held doc")
	if got != nil || !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("abandoned Rank: scores %v err %v, want none and the deadline", got, err)
	}
	waitEntered(t, s)
	if st := s.stats(); st.in != 1 {
		t.Fatalf("%d Embed calls inside after the abandoned Rank, want 1", st.in)
	}
}

var abandonPhases = map[string]Kind{"documents": KindDocument, "query": KindQuery}

// After a Rank times out, Close does not close the model under the Embed it
// abandoned: the close comes after that Embed returns.
func TestRankerCloseWaitsForAbandonedEmbed(t *testing.T) {
	for name, kind := range abandonPhases {
		t.Run(name, func(t *testing.T) {
			s := newStuck(kind)
			r, _ := stuckRanker(t, s)
			abandon(t, r, s)

			closed := make(chan error, 1)
			go func() { closed <- r.Close() }()
			select {
			case err := <-closed:
				// A Close that gave up must not have closed anything.
				if st := s.stats(); st.closes != 0 || err == nil {
					t.Fatalf("Close returned %v with %d close(s) while Embed was inside", err, st.closes)
				}
			case <-time.After(100 * time.Millisecond):
			}
			if st := s.stats(); st.closes != 0 || st.badClos != 0 {
				t.Fatalf("model closed while the abandoned Embed was inside (closes %d, under a call %d)", st.closes, st.badClos)
			}
			s.free()
			select {
			case <-closed:
			case <-time.After(waitBound):
				t.Fatal("Close did not return after the abandoned Embed did")
			}
			if st := s.stats(); st.badClos != 0 || st.closes > 1 {
				t.Fatalf("closes %d, under a call %d", st.closes, st.badClos)
			}
			// Whichever Close ran it, the model ends closed exactly once, and
			// after the Embed left.
			if s.stats().closes == 0 {
				if err := r.Close(); err != nil {
					t.Fatalf("Close after the Embed returned: %v", err)
				}
			}
			ev := s.lastEvents()
			if st := s.stats(); st.closes != 1 || len(ev) == 0 || ev[len(ev)-1] != "close" {
				t.Fatalf("closes %d, events %v: want one close after the last Embed", st.closes, ev)
			}
		})
	}
}

// After a Rank times out, the next Rank does not enter Embed beside the
// abandoned call: it fails closed by its own deadline, never with zeros.
func TestRankAfterAbandonedEmbedRunsNoSecondCall(t *testing.T) {
	for name, kind := range abandonPhases {
		t.Run(name, func(t *testing.T) {
			s := newStuck(kind)
			r, _ := stuckRanker(t, s)
			abandon(t, r, s)
			got, err := rankBy(t, r, 100*time.Millisecond, "second doc")
			if got != nil || err == nil {
				t.Fatalf("second Rank: scores %v err %v, want none and an error", got, err)
			}
			// It waited its turn behind the abandoned call, so only its own
			// deadline can end it.
			if !errors.Is(err, context.DeadlineExceeded) {
				t.Fatalf("second Rank err %v, want its deadline", err)
			}
			if st := s.stats(); st.maxIn != 1 {
				t.Fatalf("%d Embed calls ran at once on one embedder, want 1", st.maxIn)
			}
		})
	}
}

// Repeated timeouts leave at most one call in the embedder, not one per Rank.
func TestRepeatedRankTimeoutsDoNotPileUpCalls(t *testing.T) {
	s := newStuck("")
	r, _ := stuckRanker(t, s)
	abandon(t, r, s)
	for i := 0; i < 5; i++ {
		if got, err := rankBy(t, r, 30*time.Millisecond, "again"); got != nil || err == nil {
			t.Fatalf("Rank %d: scores %v err %v, want none and an error", i, got, err)
		}
	}
	if st := s.stats(); st.in > 1 || st.maxIn != 1 || st.calls != 1 {
		t.Fatalf("inside %d, at most %d at once, %d calls: want one call in all", st.in, st.maxIn, st.calls)
	}
}

// Once the abandoned Embed returns, the Ranker works again: the next Rank
// scores, Close closes exactly once, a second Close is a no-op, and a Rank
// after Close opens the embedder again.
func TestRankerRecoversAfterAbandonedEmbedReturns(t *testing.T) {
	s := newStuck(KindDocument)
	r, opens := stuckRanker(t, s)
	abandon(t, r, s)
	s.free()
	got, err := rankBy(t, r, waitBound, "fresh doc")
	if err != nil || len(got) != 1 {
		t.Fatalf("Rank after the Embed returned: %v %v", got, err)
	}
	if err := r.Close(); err != nil {
		t.Fatal(err)
	}
	if err := r.Close(); err != nil {
		t.Fatalf("second Close: %v", err)
	}
	if st := s.stats(); st.closes != 1 || st.badClos != 0 || st.maxIn != 1 {
		t.Fatalf("closes %d (under a call %d), at most %d at once", st.closes, st.badClos, st.maxIn)
	}
	if _, err := rankBy(t, r, waitBound, "after close"); err != nil {
		t.Fatalf("Rank after Close: %v", err)
	}
	if *opens != 2 {
		t.Fatalf("opened %d times, want 2 (Rank after Close opens again)", *opens)
	}
	if err := r.Close(); err != nil || s.stats().closes != 2 {
		t.Fatalf("Close of the reopened embedder: %v, closes %d", err, s.stats().closes)
	}
}

// An idle Ranker closes exactly once, and a second Close is a no-op.
func TestIdleRankerClosesOnce(t *testing.T) {
	s := newStuck("")
	s.free()
	r, _ := stuckRanker(t, s)
	if _, err := rankBy(t, r, waitBound, "doc"); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 2; i++ {
		if err := r.Close(); err != nil {
			t.Fatalf("Close %d: %v", i, err)
		}
	}
	if st := s.stats(); st.closes != 1 {
		t.Fatalf("closes %d, want 1", st.closes)
	}
}

// A Close that cannot get the gate within its bound closes nothing and says so;
// a later Close, after the abandoned Embed returned, closes the model once.
func TestRankerCloseGivesUpWithoutClosingUnderEmbed(t *testing.T) {
	s := newStuck(KindDocument)
	r, _ := stuckRanker(t, s)
	r.closeWait = 50 * time.Millisecond
	abandon(t, r, s)
	start := time.Now()
	if err := r.Close(); err == nil {
		t.Fatal("Close returned nil while the abandoned Embed was still inside")
	}
	if took := time.Since(start); took > waitBound {
		t.Fatalf("Close took %v with a %v bound", took, r.closeWait)
	}
	if st := s.stats(); st.closes != 0 {
		t.Fatalf("Close closed the model %d time(s) under a running Embed", st.closes)
	}
	s.free()
	r.closeWait = waitBound
	if err := r.Close(); err != nil {
		t.Fatalf("Close after the Embed returned: %v", err)
	}
	if st := s.stats(); st.closes != 1 || st.badClos != 0 {
		t.Fatalf("closes %d, under a call %d: want one close after the Embed", st.closes, st.badClos)
	}
}

// An embedder that is already tracked and shared with another user: that
// user's call does not hold the Ranker's gate or Close, while the Ranker's own
// abandoned call still does.
func TestRankerGateIgnoresASharedTrackersOtherCalls(t *testing.T) {
	s := newStuck(KindDocument)
	shared := TrackEmbedder(s)
	shared.pin() // another user's call, still running for the whole test
	t.Cleanup(shared.unpin)
	r := newRanker(func(context.Context) (Embedder, func() error, error) {
		return shared, s.close, nil
	}, "", KindQuery, KindDocument)
	t.Cleanup(s.free)
	r.closeWait = 50 * time.Millisecond

	abandon(t, r, s)
	if got, err := rankBy(t, r, 100*time.Millisecond, "behind"); got != nil || !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("Rank behind the Ranker's own abandoned call: %v %v, want its deadline", got, err)
	}
	if err := r.Close(); err == nil || s.stats().closes != 0 {
		t.Fatalf("Close under the Ranker's own abandoned call: %v, closes %d", err, s.stats().closes)
	}

	s.free()
	if got, err := rankBy(t, r, waitBound, "after"); err != nil || len(got) != 1 {
		t.Fatalf("the shared tracker's other call held the gate: %v %v", got, err)
	}
	r.closeWait = waitBound
	if err := r.Close(); err != nil {
		t.Fatalf("the shared tracker's other call held Close: %v", err)
	}
	if st := s.stats(); st.closes != 1 || st.badClos != 0 || st.maxIn != 1 {
		t.Fatalf("closes %d, under a call %d, at most %d at once", st.closes, st.badClos, st.maxIn)
	}
}

// A Ranker built on a tracker another user shares never takes that user's
// reservation: its own call reserves on the shared tracker too, so the
// shared tracker's Wait stays false until the other user's pinned call has
// entered and returned, and true once everything has returned.
func TestRankerDoesNotConsumeASharedTrackersPin(t *testing.T) {
	shared := TrackEmbedder(NewFakeEmbedder(64, nil))
	shared.pin() // another user's call: reserved, not yet inside Embed
	r := NewRanker(shared, "", KindQuery, KindDocument)
	if got, err := rankBy(t, r, waitBound, "doc"); err != nil || len(got) != 1 {
		t.Fatalf("Rank: %v %v", got, err)
	}
	if shared.Wait(30 * time.Millisecond) {
		t.Fatal("the shared tracker reports idle while another user's pinned call has not entered Embed")
	}
	// The other user's call enters, consuming its own pin, and returns.
	if _, err := shared.Embed(context.Background(), []string{"other user"}, KindDocument); err != nil {
		t.Fatal(err)
	}
	if !shared.Wait(waitBound) {
		t.Fatal("the shared tracker holds a reservation after every call returned")
	}
	if err := r.Close(); err != nil {
		t.Fatal(err)
	}
}

// A pin on a wrapper whose call never enters Embed is dropped from the
// wrapped tracker too, and an extra unpin is a no-op on both.
func TestNestedTrackerUnpinDropsBothReservations(t *testing.T) {
	inner := TrackEmbedder(NewFakeEmbedder(8, nil))
	outer := &TrackedEmbedder{Embedder: inner}
	outer.pin()
	if inner.Wait(10*time.Millisecond) || outer.Wait(10*time.Millisecond) {
		t.Fatal("a pin on the wrapper did not reserve on both trackers")
	}
	outer.unpin()
	outer.unpin()
	if !inner.Wait(waitBound) || !outer.Wait(waitBound) {
		t.Fatal("unpin left a reservation behind")
	}
	// A pinned call through the wrapper leaves no hold on either. Fresh
	// trackers: a WaitGroup is not re-armed after a Wait that timed out.
	inner = TrackEmbedder(NewFakeEmbedder(8, nil))
	outer = &TrackedEmbedder{Embedder: inner}
	outer.pin()
	if _, err := outer.Embed(context.Background(), []string{"x"}, KindQuery); err != nil {
		t.Fatal(err)
	}
	if !inner.Wait(waitBound) || !outer.Wait(waitBound) {
		t.Fatal("a pinned call left a reservation behind")
	}
}
