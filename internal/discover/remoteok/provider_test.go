package remoteok

import (
	"context"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/bharathvbcr/Vani/internal/discover"
	"github.com/bharathvbcr/Vani/internal/posting"
	"github.com/bharathvbcr/Vani/internal/sources"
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

func TestProviderAttachesDiscoverSearchFromRegistry(t *testing.T) {
	sampleURLs := map[posting.ATS]string{
		posting.Workday:      "https://netflix.wd108.myworkdayjobs.com/Netflix/job/1",
		posting.OracleHCM:    "https://jpmc.fa.oraclecloud.com/sites/CX_1001/job/123",
		posting.Amazon:       "https://www.amazon.jobs/en/jobs/123456/ml-engineer",
		posting.Google:       "https://careers.google.com/jobs/results/12345",
		posting.Apple:        "https://jobs.apple.com/en-us/details/12345/ml-engineer",
		posting.IBM:          "https://careers.ibm.com/job/123456/ml-engineer",
		posting.Himalayas:    "https://himalayas.app/companies/acme/jobs/ml-engineer",
		posting.ZipRecruiter: "https://www.ziprecruiter.com/jobs/acme-123",
		posting.Dice:         "https://www.dice.com/job-detail/abc123",
		posting.Adzuna:       "https://www.adzuna.com/details/123456",
	}
	for _, spec := range sources.Registry() {
		if !spec.DiscoverSearch || spec.MatchURL == nil || spec.ATS == posting.RemoteOK {
			continue
		}
		raw, ok := sampleURLs[spec.ATS]
		if !ok {
			t.Fatalf("missing sample URL for DiscoverSearch ATS %s", spec.ATS)
		}
		b, reason := boardFromApplyURL(raw, "ml engineer")
		if reason != "" {
			t.Errorf("%s (%s): unexpected unreadable reason %q", spec.ATS, raw, reason)
			continue
		}
		if b.ATS != spec.ATS || b.Search != "ml engineer" {
			t.Errorf("%s: got board %+v, want Search=%q", spec.ATS, b, "ml engineer")
		}
	}
}
