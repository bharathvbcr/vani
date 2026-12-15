package remoteok

import (
	"context"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/bharathvbcr/Vani/internal/discover"
	"github.com/bharathvbcr/Vani/internal/posting"
)

type doerFunc func(*http.Request) (*http.Response, error)

func (f doerFunc) Do(_ context.Context, r *http.Request) (*http.Response, error) { return f(r) }

func TestProviderSkipsNoticeFiltersQueryAndExtractsBoards(t *testing.T) {
	body := `[
		{"last_updated": 1700000000, "legal": "API Terms of Service: Please link back to Remote OK"},
		{"id": "1", "company": "Acme AI", "position": "Senior ML Engineer", "tags": ["python", "ml"], "apply_url": "https://jobs.lever.co/acme/abc-123"},
		{"id": "2", "company": "Beta Co", "position": "ML Platform Engineer", "tags": ["go"], "apply_url": "https://remoteok.com/l/2"},
		{"id": "3", "company": "Gamma", "position": "Frontend Designer", "tags": ["figma"], "apply_url": "https://boards.greenhouse.io/gamma/jobs/9"}
	]`
	d := doerFunc(func(r *http.Request) (*http.Response, error) {
		if r.URL.String() != APIURL {
			t.Fatalf("unexpected URL: %s", r.URL)
		}
		return &http.Response{
			StatusCode: 200,
			Header:     http.Header{"Content-Type": {"application/json"}},
			Body:       io.NopCloser(strings.NewReader(body)),
		}, nil
	})

	p := Provider{Doer: d}
	res, err := p.Search(context.Background(), discover.Query{Search: "ml engineer"})
	if err != nil {
		t.Fatalf("Search: %v", err)
	}
	if res.Meta.Fetched != 3 || res.Meta.Total != 2 || res.Meta.Pages != 1 {
		t.Errorf("meta = %+v, want fetched=3 total=2 pages=1", res.Meta)
	}
	if !strings.Contains(res.Meta.Attribution, "Remote OK") {
		t.Errorf("attribution = %q", res.Meta.Attribution)
	}
	if len(res.Boards) != 1 || res.Boards[0].Board.ATS != posting.Lever || res.Boards[0].Board.Token != "acme" || res.Boards[0].Board.Company != "Acme AI" {
		t.Errorf("boards = %+v, want lever/acme", res.Boards)
	}
	if len(res.Unreadable) != 1 || res.Unreadable[0].Count != 1 {
		t.Errorf("unreadable = %+v, want 1 unreadable (remoteok.com redirect)", res.Unreadable)
	}
}

func TestProviderCachesFeedAcrossMultipleSearchesAndHandlesDiscoverSearchAdapters(t *testing.T) {
	body := `[
		{"legal": "Remote OK"},
		{"id": "1", "company": "Amazon", "position": "Senior ML Engineer", "location": "United States", "tags": ["ml"], "apply_url": "https://www.amazon.jobs/en/jobs/101/ml"},
		{"id": "2", "company": "Google", "position": "Rust Systems Engineer", "location": "Remote", "tags": ["rust"], "apply_url": "https://www.google.com/about/careers/applications/jobs/results/202-rust"},
		{"id": "3", "company": "IBM", "position": "Inference Engineer", "location": "US", "tags": ["ai"], "apply_url": "https://careers.ibm.com/job/303/inference-engineer"}
	]`
	calls := 0
	d := doerFunc(func(r *http.Request) (*http.Response, error) {
		calls++
		return &http.Response{
			StatusCode: 200,
			Header:     http.Header{"Content-Type": {"application/json"}},
			Body:       io.NopCloser(strings.NewReader(body)),
		}, nil
	})

	p := NewProvider(d)
	res1, err := p.Search(context.Background(), discover.Query{Search: "ml engineer"})
	if err != nil {
		t.Fatalf("Search 1: %v", err)
	}
	res2, err := p.Search(context.Background(), discover.Query{Search: "rust"})
	if err != nil {
		t.Fatalf("Search 2: %v", err)
	}
	res3, err := p.Search(context.Background(), discover.Query{Search: "inference"})
	if err != nil {
		t.Fatalf("Search 3: %v", err)
	}

	if calls != 1 {
		t.Fatalf("feed fetched %d times across 3 searches, want 1", calls)
	}
	if res1.Meta.Pages != 1 || res2.Meta.Pages != 0 || res3.Meta.Pages != 0 {
		t.Errorf("pages: %d, %d, %d; want 1, 0, 0", res1.Meta.Pages, res2.Meta.Pages, res3.Meta.Pages)
	}
	if len(res1.Boards) != 1 || res1.Boards[0].Board.ATS != posting.Amazon || res1.Boards[0].Board.Search != "ml engineer" {
		t.Errorf("res1 boards = %+v", res1.Boards)
	}
	if len(res2.Boards) != 1 || res2.Boards[0].Board.ATS != posting.Google || res2.Boards[0].Board.Search != "rust" {
		t.Errorf("res2 boards = %+v", res2.Boards)
	}
	if len(res3.Boards) != 1 || res3.Boards[0].Board.ATS != posting.IBM || res3.Boards[0].Board.Search != "inference" {
		t.Errorf("res3 boards = %+v", res3.Boards)
	}
	if len(res1.Postings) != 1 || res1.Postings[0].Title != "Senior ML Engineer" || res1.Postings[0].Location != "United States" || res1.Postings[0].Provider != ProviderName {
		t.Errorf("res1 postings = %+v", res1.Postings)
	}
}
