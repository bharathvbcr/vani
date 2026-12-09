package ashby

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/bharathvbcr/Vani/internal/posting"
	"github.com/bharathvbcr/Vani/internal/sources"
	"github.com/bharathvbcr/Vani/internal/sources/srctest"
	"github.com/bharathvbcr/Vani/internal/sources/srcutil"
)

// TestJobBoardConcurrentOverlapAndOrder verifies that listJobBoard overlaps
// readDetail calls in flight, preserves exact listing order when responses
// complete out of order, and fails if execution reverts to sequential.
func TestJobBoardConcurrentOverlapAndOrder(t *testing.T) {
	const total = 8
	var listItems []string
	for i := range total {
		listItems = append(listItems, fmt.Sprintf(`{"id":"j%d","title":"Role %d","workplaceType":"Remote"}`, i, i))
	}
	list := gqlList("["+strings.Join(listItems, ",")+"]", "")

	var inFlight, maxInFlight atomic.Int32
	allEntered := make(chan struct{})
	var closeOnce sync.Once

	d := srctest.NewFunc(func(r srctest.Request) (srctest.Reply, bool) {
		switch r.URL {
		case boardURL:
			return srctest.Reply{Status: 404, Body: []byte(`{}`)}, true
		case graphQLURL(jobBoardOp):
			return srctest.Reply{Status: 200, Body: []byte(list)}, true
		case graphQLURL(jobPostingOp):
			var req struct {
				Variables struct {
					ID string `json:"jobPostingId"`
				} `json:"variables"`
			}
			if json.Unmarshal(r.Body, &req) != nil {
				return srctest.Reply{}, false
			}
			cur := inFlight.Add(1)
			defer inFlight.Add(-1)
			for {
				prev := maxInFlight.Load()
				if cur <= prev || maxInFlight.CompareAndSwap(prev, cur) {
					break
				}
			}
			if cur >= int32(detailFanOut) {
				closeOnce.Do(func() { close(allEntered) })
			}
			select {
			case <-allEntered:
			case <-time.After(2 * time.Second):
				return srctest.Reply{Err: errors.New("readDetail calls did not overlap concurrently")}, true
			}
			// Delay lower indices slightly so responses finish out of order.
			if req.Variables.ID == "j0" || req.Variables.ID == "j1" {
				time.Sleep(15 * time.Millisecond)
			}
			body := gqlDetail(jobJSON(req.Variables.ID, "Title "+req.Variables.ID, "", "", "Remote", "<p>desc</p>", "", true))
			return srctest.Reply{Status: 200, Body: []byte(body)}, true
		}
		return srctest.Reply{}, false
	})

	s := &source{d: d, now: func() time.Time { return fixedNow }}
	got, err := s.List(context.Background(), board)
	if err != nil {
		t.Fatalf("List failed: %v", err)
	}
	if n := maxInFlight.Load(); n < 2 || int(n) > detailFanOut {
		t.Fatalf("maxInFlight = %d, want 2..%d", n, detailFanOut)
	}
	if len(got) != total {
		t.Fatalf("got %d postings, want %d", len(got), total)
	}
	for i := range total {
		want := posting.Key(fmt.Sprintf("ab:ashby:j%d", i))
		if got[i].Key != want {
			t.Fatalf("got[%d].Key = %s, want %s", i, got[i].Key, want)
		}
	}
}

// TestJobBoardCancelOnError verifies that an error on one detail cancels
// in-flight sibling workers and returns the error.
func TestJobBoardCancelOnError(t *testing.T) {
	list := gqlList(`[{"id":"a","title":"A"},{"id":"b","title":"B"},{"id":"c","title":"C"},{"id":"d","title":"D"}]`, "")
	var bStarted sync.WaitGroup
	bStarted.Add(1)
	var bCancelled atomic.Bool

	d := &cancelCheckDoer{
		list:       list,
		bStarted:   &bStarted,
		bCancelled: &bCancelled,
	}
	s := &source{d: d, now: func() time.Time { return fixedNow }}
	got, err := s.List(context.Background(), board)
	if err == nil || got != nil {
		t.Fatalf("got %v, err %v; want error", got, err)
	}
	if !bCancelled.Load() {
		t.Fatal("in-flight sibling worker was not cancelled on error")
	}
}

type cancelCheckDoer struct {
	list       string
	bStarted   *sync.WaitGroup
	bCancelled *atomic.Bool
}

func (c *cancelCheckDoer) Do(ctx context.Context, req *http.Request) (*http.Response, error) {
	switch req.URL.String() {
	case boardURL:
		return srctest.New(map[string]srctest.Reply{boardURL: {Status: 404, Body: []byte(`{}`)}}).Do(ctx, req)
	case graphQLURL(jobBoardOp):
		return srctest.New(map[string]srctest.Reply{graphQLURL(jobBoardOp): {Status: 200, Body: []byte(c.list)}}).Do(ctx, req)
	case graphQLURL(jobPostingOp):
		var q struct {
			Variables struct {
				ID string `json:"jobPostingId"`
			} `json:"variables"`
		}
		if err := json.NewDecoder(req.Body).Decode(&q); err != nil {
			return nil, err
		}
		if q.Variables.ID == "a" {
			c.bStarted.Wait()
			return srctest.New(map[string]srctest.Reply{graphQLURL(jobPostingOp): {Status: 500, Body: []byte(`{}`)}}).Do(ctx, req)
		}
		if q.Variables.ID == "b" {
			c.bStarted.Done()
			<-ctx.Done()
			c.bCancelled.Store(true)
			return nil, ctx.Err()
		}
		<-ctx.Done()
		return nil, ctx.Err()
	}
	return nil, errors.New("unexpected url")
}

// TestFormsConcurrentOverlap verifies that formReader.read overlaps fetchForm
// calls in flight up to formFanOut and fails if execution reverts to sequential.
func TestFormsConcurrentOverlap(t *testing.T) {
	const total = 8
	ids := make([]string, total)
	forms := make(map[string]srctest.Reply, total)
	for i := range total {
		id := fmt.Sprintf("p%d", i)
		ids[i] = id
		forms[id] = formReply(id, sponsorForm)
	}

	var inFlight, maxInFlight atomic.Int32
	allEntered := make(chan struct{})
	var closeOnce sync.Once

	fd := &formDoer{
		body:  apiBody(ids...),
		forms: forms,
		onPost: func(string) {
			cur := inFlight.Add(1)
			defer inFlight.Add(-1)
			for {
				prev := maxInFlight.Load()
				if cur <= prev || maxInFlight.CompareAndSwap(prev, cur) {
					break
				}
			}
			if cur >= int32(formFanOut) {
				closeOnce.Do(func() { close(allEntered) })
			}
			select {
			case <-allEntered:
			case <-time.After(2 * time.Second):
				t.Error("fetchForm calls did not overlap concurrently")
			}
		},
	}

	var stats FormStats
	s := newFormSource(t, fd, FormOptions{Report: func(_ sources.Board, st FormStats) { stats = st }})
	got, err := s.List(context.Background(), board)
	if err != nil {
		t.Fatalf("List failed: %v", err)
	}
	if n := maxInFlight.Load(); n < 2 || int(n) > formFanOut {
		t.Fatalf("maxInFlight = %d, want 2..%d", n, formFanOut)
	}
	if stats.Fetched != total || len(got) != total {
		t.Fatalf("stats %+v, len %d", stats, len(got))
	}
	for i, p := range got {
		if p.Form == nil {
			t.Fatalf("posting %d missing form", i)
		}
	}
}

// pacedSlowDoer routes Ashby requests to a local slow httptest.Server with
// start-slot pacing.
type pacedSlowDoer struct {
	srv   *httptest.Server
	pacer *srcutil.Pacer
}

func (d *pacedSlowDoer) Do(ctx context.Context, req *http.Request) (*http.Response, error) {
	if req.URL.String() == graphQLURL(jobPostingOp) {
		if err := d.pacer.Wait(ctx); err != nil {
			return nil, err
		}
	}
	cloned := req.Clone(ctx)
	cloned.URL.Scheme = "http"
	cloned.URL.Host = strings.TrimPrefix(d.srv.URL, "http://")
	cloned.Host = cloned.URL.Host
	return d.srv.Client().Do(cloned)
}

// BenchmarkAshbyJobBoardConcurrency compares detailFanOut=1 vs detailFanOut=4
// on a mock slow HTTP server (16 postings, 200ms server delay, 10ms pacing).
func BenchmarkAshbyJobBoardConcurrency(b *testing.B) {
	const (
		pages       = 16
		serverDelay = 200 * time.Millisecond
		paceEvery   = 10 * time.Millisecond
	)
	var listItems []string
	for i := range pages {
		listItems = append(listItems, fmt.Sprintf(`{"id":"j%d","title":"Role %d","workplaceType":"Remote"}`, i, i))
	}
	listBody := gqlList("["+strings.Join(listItems, ",")+"]", "")

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasPrefix(r.URL.Path, "/posting-api/"):
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{}`))
		case r.URL.Query().Get("op") == jobBoardOp:
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(listBody))
		case r.URL.Query().Get("op") == jobPostingOp:
			var req struct {
				Variables struct {
					ID string `json:"jobPostingId"`
				} `json:"variables"`
			}
			_ = json.NewDecoder(r.Body).Decode(&req)
			time.Sleep(serverDelay)
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(gqlDetail(jobJSON(req.Variables.ID, "Title", "", "", "Remote", "<p>d</p>", "", true))))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	old := detailFanOut
	b.Cleanup(func() { detailFanOut = old })

	for _, conc := range []int{1, 4} {
		b.Run(fmt.Sprintf("fanout=%d", conc), func(b *testing.B) {
			detailFanOut = conc
			for b.Loop() {
				s := &source{
					d:   &pacedSlowDoer{srv: srv, pacer: &srcutil.Pacer{Every: paceEvery, Budget: time.Minute}},
					now: func() time.Time { return fixedNow },
				}
				if _, err := s.List(context.Background(), board); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}

// BenchmarkAshbyFormsConcurrency compares formFanOut=1 vs formFanOut=4 on a
// mock slow HTTP server (16 postings, 200ms server delay, 10ms pacing).
func BenchmarkAshbyFormsConcurrency(b *testing.B) {
	const (
		pages       = 16
		serverDelay = 200 * time.Millisecond
		paceEvery   = 10 * time.Millisecond
	)
	ids := make([]string, pages)
	for i := range pages {
		ids[i] = fmt.Sprintf("p%d", i)
	}
	listBody := apiBody(ids...)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasPrefix(r.URL.Path, "/posting-api/"):
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(listBody))
		case r.URL.Query().Get("op") == jobPostingOp:
			var req struct {
				Variables struct {
					ID string `json:"jobPostingId"`
				} `json:"variables"`
			}
			_ = json.NewDecoder(r.Body).Decode(&req)
			time.Sleep(serverDelay)
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write(formReply(req.Variables.ID, sponsorForm).Body)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	old := formFanOut
	b.Cleanup(func() { formFanOut = old })

	for _, conc := range []int{1, 4} {
		b.Run(fmt.Sprintf("fanout=%d", conc), func(b *testing.B) {
			formFanOut = conc
			for b.Loop() {
				src, err := NewWithForms(
					&pacedSlowDoer{srv: srv, pacer: &srcutil.Pacer{Every: paceEvery, Budget: time.Minute}},
					FormOptions{Known: func(posting.Key) (posting.Posting, bool) { return posting.Posting{}, false }},
				)
				if err != nil {
					b.Fatal(err)
				}
				if _, err := src.List(context.Background(), board); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}
