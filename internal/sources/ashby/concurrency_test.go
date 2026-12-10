package ashby

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/bharathvbcr/Vani/internal/sources/srctest"
)

func TestJobBoardConcurrentOverlapAndOrderedCommit(t *testing.T) {
	const n = 10
	var listItems []string
	for i := range n {
		listItems = append(listItems, fmt.Sprintf(`{"id":"j%d","title":"Title %d"}`, i, i))
	}
	list := gqlList("["+strings.Join(listItems, ",")+"]", "")

	var cur, peak atomic.Int32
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
			if err := json.Unmarshal(r.Body, &req); err != nil {
				return srctest.Reply{}, false
			}
			c := cur.Add(1)
			for {
				p := peak.Load()
				if c <= p || peak.CompareAndSwap(p, c) {
					break
				}
			}
			var idx int
			_, _ = fmt.Sscanf(req.Variables.ID, "j%d", &idx)
			// Reverse latency so later postings return first.
			time.Sleep(time.Duration(n-idx) * 4 * time.Millisecond)
			cur.Add(-1)
			body := gqlDetail(jobJSON(req.Variables.ID, fmt.Sprintf("Role %d", idx), "Eng", "Remote", "Remote", "<p>desc</p>", "", true))
			return srctest.Reply{Status: 200, Body: []byte(body)}, true
		}
		return srctest.Reply{}, false
	})

	s := &source{d: d, now: func() time.Time { return fixedNow }}
	got, err := s.List(context.Background(), board)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != n {
		t.Fatalf("got %d postings, want %d", len(got), n)
	}
	if peak.Load() < 2 {
		t.Fatalf("expected concurrent detail overlap in Ashby listJobBoard, got peak=%d", peak.Load())
	}
	if peak.Load() > maxAshbyWorkers {
		t.Fatalf("peak=%d exceeded maxAshbyWorkers=%d", peak.Load(), maxAshbyWorkers)
	}
	for i := range n {
		wantTitle := fmt.Sprintf("Role %d", i)
		if got[i].Title != wantTitle {
			t.Fatalf("posting %d title = %q, want %q (order violated)", i, got[i].Title, wantTitle)
		}
	}
}

func TestFormReaderConcurrentOverlapAndOrderedCommit(t *testing.T) {
	const n = 10
	ids := make([]string, n)
	for i := range n {
		ids[i] = fmt.Sprintf("p%d", i)
	}
	var cur, peak atomic.Int32
	fd := &formDoer{
		body: apiBody(ids...),
		forms: map[string]srctest.Reply{},
		onPost: func(id string) {
			c := cur.Add(1)
			for {
				p := peak.Load()
				if c <= p || peak.CompareAndSwap(p, c) {
					break
				}
			}
			var idx int
			_, _ = fmt.Sscanf(id, "p%d", &idx)
			time.Sleep(time.Duration(n-idx) * 4 * time.Millisecond)
			cur.Add(-1)
		},
	}
	for _, id := range ids {
		fd.forms[id] = formReply(id, sponsorForm)
	}

	s := newFormSource(t, fd, FormOptions{})
	got, err := s.List(context.Background(), board)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != n {
		t.Fatalf("got %d postings, want %d", len(got), n)
	}
	if peak.Load() < 2 {
		t.Fatalf("expected concurrent overlap in Ashby formReader.read, got peak=%d", peak.Load())
	}
	if peak.Load() > maxAshbyWorkers {
		t.Fatalf("peak=%d exceeded maxAshbyWorkers=%d", peak.Load(), maxAshbyWorkers)
	}
	for i, p := range got {
		if p.Form == nil || p.Title != fmt.Sprintf("T p%d", i) {
			t.Fatalf("posting %d = %+v", i, p)
		}
	}
	_ = http.StatusOK
}
