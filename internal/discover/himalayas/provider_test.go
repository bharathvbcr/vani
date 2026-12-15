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

func TestProviderAttachesBearerAuthAndNormalizesPostings(t *testing.T) {
	var gotAuth string
	d := doerFunc(func(r *http.Request) (*http.Response, error) {
		gotAuth = r.Header.Get("Authorization")
		return jsonResp(200, `{
			"totalCount": 2,
			"jobs": [
				{
					"guid": "g1",
					"title": "Senior Inference Engineer",
					"companyName": "Amazon",
					"locationRestrictions": ["United States", "Canada"],
					"applicationLink": "https://www.amazon.jobs/en/jobs/12345/senior-inference-engineer"
				},
				{
					"guid": "g2",
					"title": "ML Systems Engineer",
					"companyName": "Apple",
					"locationRestrictions": [],
					"applicationLink": "https://jobs.apple.com/en-us/details/200555/ml-systems-engineer"
				}
			]
		}`), nil
	})
	p := Provider{
		Doer:        d,
		Credentials: func(context.Context) (string, error) { return "hml_test_secret_token", nil },
		Sleep:       func(context.Context, time.Duration) error { return nil },
	}
	res, err := p.Search(context.Background(), discover.Query{Search: "inference", Pages: 1})
	if err != nil {
		t.Fatalf("Search: %v", err)
	}
	if gotAuth != "Bearer hml_test_secret_token" {
		t.Errorf("Authorization = %q, want Bearer token", gotAuth)
	}
	if len(res.Boards) != 2 {
		t.Fatalf("boards = %+v, want 2 (amazon, apple)", res.Boards)
	}
	for _, c := range res.Boards {
		if c.Board.Search != "inference" {
			t.Errorf("board %s/%s missing Search: %+v", c.Board.ATS, c.Board.Token, c.Board)
		}
	}
	if len(res.Postings) != 2 {
		t.Fatalf("postings = %+v, want 2", res.Postings)
	}
	if res.Postings[0].Title != "Senior Inference Engineer" || res.Postings[0].Location != "United States, Canada" || res.Postings[0].Provider != ProviderName {
		t.Errorf("postings[0] = %+v", res.Postings[0])
	}
	if res.Postings[1].Title != "ML Systems Engineer" || res.Postings[1].Location != "" {
		t.Errorf("postings[1] = %+v", res.Postings[1])
	}
}

func TestProviderAuthErrorsAndKeyless429Guidance(t *testing.T) {
	// 1. Keyless 429 surfaces actionable guidance while preserving ErrRateLimited.
	keyless429 := doerFunc(func(r *http.Request) (*http.Response, error) {
		if r.Header.Get("Authorization") != "" {
			t.Errorf("keyless request should not carry Authorization: %q", r.Header.Get("Authorization"))
		}
		resp := jsonResp(429, `{"error":"rate limited"}`)
		resp.Header.Set("Retry-After", "3600")
		return resp, nil
	})
	p := Provider{
		Doer:        keyless429,
		Credentials: func(context.Context) (string, error) { return "", nil },
		Sleep:       func(context.Context, time.Duration) error { return nil },
	}
	_, err := p.Search(context.Background(), discover.Query{Search: "ml engineer"})
	if err == nil || !strings.Contains(err.Error(), "VANI_HIMALAYAS_API_KEY") || !strings.Contains(err.Error(), "himalayas-api-key") {
		t.Fatalf("keyless 429 err = %v, want actionable key guidance", err)
	}

	// 2. Authenticated 401 and 403 surface ErrAuth and guidance without leaking the key.
	for _, code := range []int{http.StatusUnauthorized, http.StatusForbidden} {
		authFail := doerFunc(func(r *http.Request) (*http.Response, error) {
			return jsonResp(code, `{"error":"invalid token hml_super_secret"}`), nil
		})
		pAuth := Provider{
			Doer:        authFail,
			Credentials: func(context.Context) (string, error) { return "hml_super_secret", nil },
			Sleep:       func(context.Context, time.Duration) error { return nil },
		}
		_, err := pAuth.Search(context.Background(), discover.Query{Search: "ml engineer"})
		if err == nil || !strings.Contains(err.Error(), ErrAuth.Error()) || !strings.Contains(err.Error(), "VANI_HIMALAYAS_API_KEY") {
			t.Errorf("HTTP %d err = %v, want ErrAuth with guidance", code, err)
		}
		if strings.Contains(err.Error(), "hml_super_secret") {
			t.Errorf("HTTP %d err leaked secret: %v", code, err)
		}
	}

	// 3. Malformed key is refused before any HTTP call.
	called := false
	pBad := Provider{
		Doer: doerFunc(func(r *http.Request) (*http.Response, error) {
			called = true
			return jsonResp(200, `{"totalCount":0,"jobs":[]}`), nil
		}),
		Credentials: func(context.Context) (string, error) { return "bad\nkey", nil },
		Sleep:       func(context.Context, time.Duration) error { return nil },
	}
	if _, err := pBad.Search(context.Background(), discover.Query{Search: "ml"}); err == nil || !strings.Contains(err.Error(), ErrBadCredentials.Error()) || called {
		t.Errorf("malformed key: err=%v called=%v", err, called)
	}
}
