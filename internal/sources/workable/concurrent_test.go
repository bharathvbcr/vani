package workable

import (
	"context"
	"net/http"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/bharathvbcr/Vani/internal/egress"
	"github.com/bharathvbcr/Vani/internal/sources/srctest"
)

type overlapDoer struct {
	inner       egress.Doer
	want        int32
	inFlight    atomic.Int32
	maxInFlight atomic.Int32
	reached     chan struct{}
	once        sync.Once
}

func (o *overlapDoer) Do(ctx context.Context, req *http.Request) (*http.Response, error) {
	if req.URL.String() != listURL {
		cur := o.inFlight.Add(1)
		for {
			prev := o.maxInFlight.Load()
			if cur <= prev || o.maxInFlight.CompareAndSwap(prev, cur) {
				break
			}
		}
		if cur >= o.want {
			o.once.Do(func() { close(o.reached) })
		}
		select {
		case <-o.reached:
		case <-time.After(2 * time.Second):
		case <-ctx.Done():
			o.inFlight.Add(-1)
			return nil, ctx.Err()
		}
		defer o.inFlight.Add(-1)
	}
	return o.inner.Do(ctx, req)
}

func TestDetailsFetchConcurrently(t *testing.T) {
	od := &overlapDoer{
		inner:   srctest.New(replies("j1", "j2", "j3", "j4", "j5", "j6")),
		want:    4,
		reached: make(chan struct{}),
	}
	s := &source{d: od, now: func() time.Time { return fixedNow }}
	got, err := s.List(context.Background(), board)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 6 {
		t.Fatalf("got %d postings, want 6", len(got))
	}
	if od.maxInFlight.Load() < 4 {
		t.Fatalf("max in-flight details = %d, want >= 4 (workable reverted to sequential)", od.maxInFlight.Load())
	}
}
