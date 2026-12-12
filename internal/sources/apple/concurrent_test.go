package apple

import (
	"context"
	"fmt"
	"net/http"
	"strings"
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
	if strings.Contains(req.URL.Path, "/details/") {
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
	jd := fixture(t)
	slug := jd["transformedPostingTitle"].(string)
	const n = 6
	rows := make([][3]string, n)
	replies := map[string]srctest.Reply{}
	for i := range n {
		id := fmt.Sprintf("2006779%02d", i)
		rows[i] = [3]string{id, "3760", slug}
		replies[detailURL(id, "3760", slug)] = srctest.Reply{
			Status: 200,
			Body:   []byte(detailsPage(t, with(jd, "id", id+"-3760", "positionId", id))),
		}
	}
	replies[pageURL("LLM inference", nil, 1)] = srctest.Reply{
		Status: 200,
		Body:   []byte(searchPage(fmt.Sprint(n), rows...)),
	}
	od := &overlapDoer{inner: srctest.New(replies), want: 4, reached: make(chan struct{})}
	s := &source{d: od, now: func() time.Time { return fixedNow }}

	got, err := s.List(context.Background(), board("LLM inference"))
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != n {
		t.Fatalf("got %d postings, want %d", len(got), n)
	}
	if od.maxInFlight.Load() < 4 {
		t.Fatalf("max in-flight details = %d, want >= 4 (apple reverted to sequential)", od.maxInFlight.Load())
	}
}
