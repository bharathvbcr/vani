package himalayas

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/bharathvbcr/Vani/internal/discover"
	"github.com/bharathvbcr/Vani/internal/egress"
	"github.com/bharathvbcr/Vani/internal/posting"
	"github.com/bharathvbcr/Vani/internal/sources"
	shimalayas "github.com/bharathvbcr/Vani/internal/sources/himalayas"
	"github.com/bharathvbcr/Vani/internal/sources/srcutil"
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

func TestProviderAttachesDiscoverSearchFromRegistry(t *testing.T) {
	sampleURLs := map[posting.ATS]string{
		posting.Workday:      "https://netflix.wd108.myworkdayjobs.com/Netflix/job/1",
		posting.OracleHCM:    "https://jpmc.fa.oraclecloud.com/sites/CX_1001/job/123",
		posting.Amazon:       "https://www.amazon.jobs/en/jobs/123456/ml-engineer",
		posting.Google:       "https://careers.google.com/jobs/results/12345",
		posting.Apple:        "https://jobs.apple.com/en-us/details/12345/ml-engineer",
		posting.IBM:          "https://careers.ibm.com/job/123456/ml-engineer",
		posting.ZipRecruiter: "https://www.ziprecruiter.com/jobs/acme-123",
		posting.Dice:         "https://www.dice.com/job-detail/abc123",
		posting.Adzuna:       "https://www.adzuna.com/details/123456",
	}
	for _, spec := range sources.Registry() {
		if !spec.DiscoverSearch || spec.MatchURL == nil || spec.ATS == posting.Himalayas {
			continue
		}
		raw, ok := sampleURLs[spec.ATS]
		if !ok {
			t.Fatalf("missing sample URL for DiscoverSearch ATS %s", spec.ATS)
		}
		b, reason := boardFromLink(raw, "ml engineer")
		if reason != "" {
			t.Errorf("%s (%s): unexpected unreadable reason %q", spec.ATS, raw, reason)
			continue
		}
		if b.ATS != spec.ATS || b.Search != "ml engineer" {
			t.Errorf("%s: got board %+v, want Search=%q", spec.ATS, b, "ml engineer")
		}
	}
}

func TestProviderBearerAuthScrubsSecretAndExplains429(t *testing.T) {
	const dummyKey = "vani-test-himalayas-dummy-secret-999"

	t.Run("sends bearer token when credentials configured", func(t *testing.T) {
		var gotAuth string
		d := doerFunc(func(r *http.Request) (*http.Response, error) {
			gotAuth = r.Header.Get("Authorization")
			return jsonResp(200, `{"totalCount": 0, "jobs": []}`), nil
		})
		p := Provider{
			Doer:        d,
			Credentials: func(context.Context) (string, error) { return dummyKey, nil },
			Sleep:       func(context.Context, time.Duration) error { return nil },
		}
		if _, err := p.Search(context.Background(), discover.Query{Search: "ml engineer"}); err != nil {
			t.Fatalf("Search: %v", err)
		}
		if gotAuth != "Bearer "+dummyKey {
			t.Fatalf("Authorization = %q, want Bearer token", gotAuth)
		}
	})

	t.Run("scrubs token on auth error and reports ErrAuth", func(t *testing.T) {
		d := doerFunc(func(r *http.Request) (*http.Response, error) {
			return nil, fmt.Errorf("request leaked %s: %w", dummyKey, &egress.StatusError{
				Code:   http.StatusUnauthorized,
				Method: r.Method,
				Host:   r.URL.Host,
			})
		})
		p := Provider{
			Doer:        d,
			Credentials: func(context.Context) (string, error) { return dummyKey, nil },
			Sleep:       func(context.Context, time.Duration) error { return nil },
		}
		_, err := p.Search(context.Background(), discover.Query{Search: "ml engineer"})
		if err == nil {
			t.Fatal("expected error on 401")
		}
		if !errors.Is(err, shimalayas.ErrAuth) {
			t.Errorf("err = %v, want errors.Is(_, ErrAuth)", err)
		}
		if strings.Contains(err.Error(), dummyKey) {
			t.Errorf("error leaked secret: %q", err.Error())
		}
		if !strings.Contains(err.Error(), "VANI_HIMALAYAS_API_KEY") {
			t.Errorf("error lacks setup guidance: %q", err.Error())
		}
	})

	t.Run("keyless 429 reports actionable setup guidance", func(t *testing.T) {
		d := doerFunc(func(r *http.Request) (*http.Response, error) {
			if r.Header.Get("Authorization") != "" {
				t.Errorf("unexpected Authorization header on keyless request")
			}
			return nil, &srcutil.RateLimitedError{
				Host:     r.URL.Host,
				Method:   r.Method,
				Path:     r.URL.Path,
				Attempts: 1,
				Why:      "rate limited",
				Status:   &egress.StatusError{Code: http.StatusTooManyRequests, Method: r.Method, Host: r.URL.Host},
			}
		})
		p := Provider{
			Doer:        d,
			Credentials: func(context.Context) (string, error) { return "", nil },
			Sleep:       func(context.Context, time.Duration) error { return nil },
		}
		_, err := p.Search(context.Background(), discover.Query{Search: "ml engineer"})
		if err == nil {
			t.Fatal("expected error on 429")
		}
		if !errors.Is(err, srcutil.ErrRateLimited) {
			t.Errorf("err = %v, want ErrRateLimited", err)
		}
		if !strings.Contains(err.Error(), "VANI_HIMALAYAS_API_KEY") || !strings.Contains(err.Error(), "himalayas-api-key") {
			t.Errorf("keyless 429 error lacks setup guidance: %q", err.Error())
		}
	})
}
