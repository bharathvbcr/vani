package himalayas

import (
	"context"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/bharathvbcr/Vani/internal/discover"
	"github.com/bharathvbcr/Vani/internal/posting"
)

type doerFunc func(*http.Request) (*http.Response, error)

func (f doerFunc) Do(_ context.Context, r *http.Request) (*http.Response, error) { return f(r) }

func jsonResp(status int, body string) *http.Response {
	return &http.Response{
		StatusCode: status,
		Header:     http.Header{"Content-Type": {"application/json"}},
		Body:       io.NopCloser(strings.NewReader(body)),
	}
}

func TestProviderExtractsEmployerBoardsAndCountsUnreadable(t *testing.T) {
	body := `{
		"totalCount": 4,
		"jobs": [
			{"guid": "g1", "companyName": "Acme Corp", "applicationLink": "https://boards.greenhouse.io/acme/jobs/123"},
			{"guid": "g2", "companyName": "Acme Corp", "applicationLink": "https://job-boards.eu.greenhouse.io/acme/jobs/456"},
			{"guid": "g3", "companyName": "Beta Labs", "applicationLink": "https://jobs.ashbyhq.com/beta/uuid-1"},
			{"guid": "g4", "companyName": "Opaque Co", "applicationLink": "https://himalayas.app/companies/opaque/jobs/role"}
		]
	}`
	d := doerFunc(func(r *http.Request) (*http.Response, error) {
		if r.URL.Host != Host || r.URL.Path != "/jobs/api/search" {
			t.Fatalf("unexpected request: %s", r.URL)
		}
		if r.URL.Query().Get("q") != "ml engineer" || r.URL.Query().Get("page") != "1" {
			t.Fatalf("unexpected query: %s", r.URL.RawQuery)
		}
		return jsonResp(200, body), nil
	})

	p := Provider{
		Doer:  d,
		Sleep: func(ctx context.Context, d time.Duration) error { return nil },
	}
	res, err := p.Search(context.Background(), discover.Query{Search: "ml engineer", Pages: 1})
	if err != nil {
		t.Fatalf("Search: %v", err)
	}
	if res.Meta.Total != 4 || res.Meta.Fetched != 4 || res.Meta.Pages != 1 || res.Meta.Capped {
		t.Errorf("meta = %+v", res.Meta)
	}
	if !strings.Contains(res.Meta.Attribution, "Himalayas") {
		t.Errorf("attribution = %q", res.Meta.Attribution)
	}
	if len(res.Boards) != 2 {
		t.Fatalf("boards = %+v, want 2", res.Boards)
	}
	if res.Boards[0].Board.ATS != posting.Greenhouse || res.Boards[0].Board.Token != "acme" || res.Boards[0].Postings != 2 {
		t.Errorf("boards[0] = %+v, want greenhouse/acme postings=2", res.Boards[0])
	}
	if res.Boards[1].Board.ATS != posting.Ashby || res.Boards[1].Board.Token != "beta" || res.Boards[1].Postings != 1 {
		t.Errorf("boards[1] = %+v, want ashby/beta postings=1", res.Boards[1])
	}
	if len(res.Unreadable) != 1 || res.Unreadable[0].Count != 1 {
		t.Errorf("unreadable = %+v, want 1 unreadable", res.Unreadable)
	}
}

func TestProviderCapsPagesAndHandlesWorkdaySearch(t *testing.T) {
	calls := 0
	d := doerFunc(func(r *http.Request) (*http.Response, error) {
		calls++
		return jsonResp(200, `{
			"totalCount": 50,
			"jobs": [
				{"guid": "w1", "companyName": "Netflix", "applicationLink": "https://netflix.wd108.myworkdayjobs.com/Netflix/job/1"}
			]
		}`), nil
	})
	p := Provider{
		Doer:  d,
		Sleep: func(ctx context.Context, d time.Duration) error { return nil },
	}
	res, err := p.Search(context.Background(), discover.Query{Search: "staff engineer", Pages: 1})
	if err != nil {
		t.Fatalf("Search: %v", err)
	}
	if calls != 1 || !res.Meta.Capped {
		t.Errorf("calls=%d capped=%v", calls, res.Meta.Capped)
	}
	if len(res.Boards) != 1 || res.Boards[0].Board.ATS != posting.Workday || res.Boards[0].Board.Search != "staff engineer" {
		t.Errorf("boards = %+v, want workday with search", res.Boards)
	}
}
