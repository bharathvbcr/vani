package ashby

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/bharathvbcr/Vani/internal/egress"
	"github.com/bharathvbcr/Vani/internal/posting"
	"github.com/bharathvbcr/Vani/internal/sources/srctest"
)

type overlapDoer struct {
	inner       egress.Doer
	matchURL    string
	want        int32
	inFlight    atomic.Int32
	maxInFlight atomic.Int32
	reached     chan struct{}
	once        sync.Once
}

func (o *overlapDoer) Do(ctx context.Context, req *http.Request) (*http.Response, error) {
	if req.URL.String() == o.matchURL {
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

func TestJobBoardDetailsFetchConcurrentlyAndKeepOrder(t *testing.T) {
	ids := []string{"j1", "j2", "j3", "j4", "j5", "j6"}
	var listItems []string
	details := map[string]srctest.Reply{}
	for _, id := range ids {
		listItems = append(listItems, fmt.Sprintf(`{"id":%q,"title":"Role %s"}`, id, id))
		details[id] = srctest.Reply{
			Status: 200,
			Body:   []byte(gqlDetail(jobJSON(id, "Role "+id, "Eng", "Remote", "Remote", "<p>Desc</p>", "", true))),
		}
	}
	baseSrc, _ := gqlDoer(gqlList("["+strings.Join(listItems, ",")+"]", ""), details)
	od := &overlapDoer{
		inner:    baseSrc.d,
		matchURL: graphQLURL(jobPostingOp),
		want:     4,
		reached:  make(chan struct{}),
	}
	s := &source{d: od, now: func() time.Time { return fixedNow }}
	got, err := s.List(context.Background(), board)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != len(ids) {
		t.Fatalf("got %d postings, want %d", len(got), len(ids))
	}
	for i, id := range ids {
		if want := posting.Key("ab:ashby:" + id); got[i].Key != want {
			t.Fatalf("posting %d key = %s, want %s", i, got[i].Key, want)
		}
	}
	if od.maxInFlight.Load() < 4 {
		t.Fatalf("max in-flight job-board details = %d, want >= 4 (ashby listJobBoard reverted to sequential)", od.maxInFlight.Load())
	}
}

func TestFormsFetchConcurrently(t *testing.T) {
	ids := []string{"a", "b", "c", "d", "e", "f"}
	forms := map[string]srctest.Reply{}
	for _, id := range ids {
		forms[id] = formReply(id, sponsorForm)
	}
	fd := &formDoer{body: apiBody(ids...), forms: forms}
	od := &overlapDoer{
		inner:    fd,
		matchURL: graphQLURL(jobPostingOp),
		want:     4,
		reached:  make(chan struct{}),
	}
	s := newFormSource(t, od, FormOptions{})
	got, err := s.List(context.Background(), board)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != len(ids) {
		t.Fatalf("got %d postings, want %d", len(got), len(ids))
	}
	for i, p := range got {
		if p.Form == nil {
			t.Fatalf("posting %d missing form", i)
		}
	}
	if od.maxInFlight.Load() < 4 {
		t.Fatalf("max in-flight form requests = %d, want >= 4 (ashby formReader reverted to sequential)", od.maxInFlight.Load())
	}
}

// rewriteDoer routes requests to a local httptest.Server while preserving path,
// query, method, and body.
type rewriteDoer struct {
	srv *httptest.Server
}

func (r rewriteDoer) Do(ctx context.Context, req *http.Request) (*http.Response, error) {
	target, err := url.Parse(r.srv.URL)
	if err != nil {
		return nil, err
	}
	u := *req.URL
	u.Scheme = target.Scheme
	u.Host = target.Host
	var body io.Reader
	if req.Body != nil {
		b, err := io.ReadAll(req.Body)
		if err != nil {
			return nil, err
		}
		body = bytes.NewReader(b)
	}
	out, err := http.NewRequestWithContext(ctx, req.Method, u.String(), body)
	if err != nil {
		return nil, err
	}
	out.Header = req.Header.Clone()
	return r.srv.Client().Do(out)
}

func newSlowAshbyServer(delay time.Duration, ids []string, jobBoardMode bool) *httptest.Server {
	var listItems []string
	for _, id := range ids {
		listItems = append(listItems, fmt.Sprintf(`{"id":%q,"title":"Role %s"}`, id, id))
	}
	gqlListBody := gqlList("["+strings.Join(listItems, ",")+"]", "")
	apiListBody := apiBody(ids...)

	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if strings.HasPrefix(r.URL.Path, "/posting-api/") {
			if jobBoardMode {
				w.WriteHeader(http.StatusNotFound)
				_, _ = w.Write([]byte(`{"error":"not found"}`))
				return
			}
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(apiListBody))
			return
		}
		op := r.URL.Query().Get("op")
		if op == jobBoardOp {
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(gqlListBody))
			return
		}
		if op == jobPostingOp {
			var q struct {
				Variables struct {
					ID string `json:"jobPostingId"`
				} `json:"variables"`
			}
			_ = json.NewDecoder(r.Body).Decode(&q)
			time.Sleep(delay)
			w.WriteHeader(http.StatusOK)
			if jobBoardMode {
				_, _ = w.Write([]byte(gqlDetail(jobJSON(q.Variables.ID, "Role "+q.Variables.ID, "Eng", "Remote", "Remote", "<p>Desc</p>", "", true))))
			} else {
				_, _ = w.Write([]byte(`{"data":{"jobPosting":{"id":"` + q.Variables.ID + `","applicationForm":` + sponsorForm + `}}}`))
			}
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
}

func TestAshbySlowHTTPSpeedup(t *testing.T) {
	const delay = 25 * time.Millisecond
	minSpeedup := 3.0
	if raceEnabled {
		minSpeedup = 2.0
	}
	ids := make([]string, 12)
	for i := range ids {
		ids[i] = fmt.Sprintf("j%d", i)
	}

	t.Run("listJobBoard", func(t *testing.T) {
		srv := newSlowAshbyServer(delay, ids, true)
		defer srv.Close()
		prev := detailFanOut
		t.Cleanup(func() { detailFanOut = prev })

		run := func(fanOut int) time.Duration {
			detailFanOut = fanOut
			s := &source{d: rewriteDoer{srv: srv}, now: func() time.Time { return fixedNow }}
			start := time.Now()
			got, err := s.List(context.Background(), board)
			elapsed := time.Since(start)
			if err != nil || len(got) != len(ids) {
				t.Fatalf("fanOut=%d: len=%d err=%v", fanOut, len(got), err)
			}
			return elapsed
		}
		seq := run(1)
		par := run(4)
		if speedup := float64(seq) / float64(par); speedup < minSpeedup {
			t.Fatalf("listJobBoard speedup %.2fx < %.1fx (seq=%v, par=%v)", speedup, minSpeedup, seq, par)
		}
	})

	t.Run("formReader", func(t *testing.T) {
		srv := newSlowAshbyServer(delay, ids, false)
		defer srv.Close()
		prev := formFanOut
		t.Cleanup(func() { formFanOut = prev })

		run := func(fanOut int) time.Duration {
			formFanOut = fanOut
			s := newFormSource(t, rewriteDoer{srv: srv}, FormOptions{})
			start := time.Now()
			got, err := s.List(context.Background(), board)
			elapsed := time.Since(start)
			if err != nil || len(got) != len(ids) {
				t.Fatalf("fanOut=%d: len=%d err=%v", fanOut, len(got), err)
			}
			return elapsed
		}
		seq := run(1)
		par := run(4)
		if speedup := float64(seq) / float64(par); speedup < minSpeedup {
			t.Fatalf("formReader speedup %.2fx < %.1fx (seq=%v, par=%v)", speedup, minSpeedup, seq, par)
		}
	})
}

func BenchmarkAshbyFanOut(b *testing.B) {
	const delay = 20 * time.Millisecond
	ids := make([]string, 12)
	for i := range ids {
		ids[i] = fmt.Sprintf("j%d", i)
	}

	b.Run("ListJobBoard", func(b *testing.B) {
		srv := newSlowAshbyServer(delay, ids, true)
		defer srv.Close()
		prev := detailFanOut
		b.Cleanup(func() { detailFanOut = prev })
		for _, fanOut := range []int{1, 4} {
			b.Run(fmt.Sprintf("FanOut%d", fanOut), func(b *testing.B) {
				detailFanOut = fanOut
				s := &source{d: rewriteDoer{srv: srv}, now: func() time.Time { return fixedNow }}
				for b.Loop() {
					got, err := s.List(context.Background(), board)
					if err != nil || len(got) != len(ids) {
						b.Fatalf("len=%d err=%v", len(got), err)
					}
				}
			})
		}
	})

	b.Run("FormReader", func(b *testing.B) {
		srv := newSlowAshbyServer(delay, ids, false)
		defer srv.Close()
		prev := formFanOut
		b.Cleanup(func() { formFanOut = prev })
		for _, fanOut := range []int{1, 4} {
			b.Run(fmt.Sprintf("FanOut%d", fanOut), func(b *testing.B) {
				formFanOut = fanOut
				for b.Loop() {
					src, err := NewWithForms(rewriteDoer{srv: srv}, FormOptions{
						Known: func(posting.Key) (posting.Posting, bool) { return posting.Posting{}, false },
					})
					if err != nil {
						b.Fatal(err)
					}
					s := src.(*source)
					s.now = func() time.Time { return fixedNow }
					got, err := s.List(context.Background(), board)
					if err != nil || len(got) != len(ids) {
						b.Fatalf("len=%d err=%v", len(got), err)
					}
				}
			})
		}
	})
}
