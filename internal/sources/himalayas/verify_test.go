package himalayas

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/bharathvbcr/Vani/internal/sources"
)

type verifyFuncDoer func(*http.Request) (*http.Response, error)

func (f verifyFuncDoer) Do(_ context.Context, req *http.Request) (*http.Response, error) {
	return f(req)
}

func verifyJSONResp(status int, body string) *http.Response {
	return &http.Response{
		StatusCode: status,
		Header:     http.Header{"Content-Type": []string{"application/json"}},
		Body:       io.NopCloser(strings.NewReader(body)),
	}
}

func TestVerifyFailsOnHmlCredsErrorWithoutFallback(t *testing.T) {
	called := false
	doer := verifyFuncDoer(func(req *http.Request) (*http.Response, error) {
		called = true
		return verifyJSONResp(200, `{"totalCount":0,"jobs":[]}`), nil
	})
	res := Verifier().Verify(context.Background(), doer, sources.VerifyOptions{
		HmlCreds: func(context.Context) (string, error) {
			return "", errors.New("keychain read denied")
		},
	})
	if res.OK {
		t.Fatalf("expected failure when HmlCreds returns an error")
	}
	if called {
		t.Fatalf("expected no HTTP request when HmlCreds fails, but request was sent")
	}
	if !strings.Contains(res.Error, "keychain read denied") {
		t.Errorf("error = %q, want keychain read denied", res.Error)
	}
}

func TestVerifyEnforcesStrictGUIDAndCompanySlugRules(t *testing.T) {
	overlongSlug := strings.Repeat("a", 301)
	for _, tc := range []struct {
		name        string
		guid        string
		companySlug string
		wantOK      bool
	}{
		{
			name:        "valid guid and matching companySlug",
			guid:        "https://himalayas.app/companies/cloudco/jobs/platform_engineer-1",
			companySlug: "cloudco",
			wantOK:      true,
		},
		{
			name:        "trailing hyphen in job slug rejected",
			guid:        "https://himalayas.app/companies/cloudco/jobs/platform-engineer-",
			companySlug: "cloudco",
			wantOK:      false,
		},
		{
			name:        "trailing underscore in company slug rejected",
			guid:        "https://himalayas.app/companies/cloudco_/jobs/platform-engineer",
			companySlug: "cloudco_",
			wantOK:      false,
		},
		{
			name:        "slug over 300 chars rejected",
			guid:        "https://himalayas.app/companies/cloudco/jobs/" + overlongSlug,
			companySlug: "cloudco",
			wantOK:      false,
		},
		{
			name:        "companySlug mismatch rejected",
			guid:        "https://himalayas.app/companies/cloudco/jobs/platform-engineer",
			companySlug: "otherco",
			wantOK:      false,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			doer := verifyFuncDoer(func(req *http.Request) (*http.Response, error) {
				if req.URL.Query().Get("page") == "1" {
					return verifyJSONResp(200, fmt.Sprintf(`{
						"totalCount": 1,
						"jobs": [{
							"guid": %q,
							"title": "Platform Engineer",
							"companyName": "CloudCo",
							"companySlug": %q,
							"applicationLink": "https://himalayas.app/companies/cloudco/jobs/platform-engineer"
						}]
					}`, tc.guid, tc.companySlug)), nil
				}
				return verifyJSONResp(200, `{"totalCount": 1, "jobs": []}`), nil
			})
			res := Verify(context.Background(), doer, sources.VerifyOptions{})
			if res.OK != tc.wantOK {
				t.Fatalf("Verify().OK = %v, want %v (err=%q checks=%+v)", res.OK, tc.wantOK, res.Error, res.Checks)
			}
		})
	}
}

func TestVerifyFailsPagingOnUndecodablePage2Rows(t *testing.T) {
	const page1 = `{
		"totalCount": 2,
		"jobs": [{
			"guid": "https://himalayas.app/companies/cloudco/jobs/platform-engineer",
			"title": "Platform Engineer",
			"companyName": "CloudCo",
			"companySlug": "cloudco",
			"applicationLink": "https://himalayas.app/companies/cloudco/jobs/platform-engineer"
		}]
	}`
	for _, tc := range []struct {
		name   string
		page2  string
		wantOK bool
	}{
		{"numeric guid on page 2", `{"totalCount":2,"jobs":[{"guid":123}]}`, false},
		{"non-object row on page 2", `{"totalCount":2,"jobs":[7]}`, false},
		{"valid empty page 2", `{"totalCount":2,"jobs":[]}`, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			doer := verifyFuncDoer(func(req *http.Request) (*http.Response, error) {
				if req.URL.Query().Get("page") == "1" {
					return verifyJSONResp(200, page1), nil
				}
				return verifyJSONResp(200, tc.page2), nil
			})
			res := Verify(context.Background(), doer, sources.VerifyOptions{})
			if res.OK != tc.wantOK {
				t.Fatalf("OK = %v, want %v (err=%q checks=%+v)", res.OK, tc.wantOK, res.Error, res.Checks)
			}
			for _, c := range res.Checks {
				if c.Name == "paging" && c.OK != tc.wantOK {
					t.Errorf("paging check = %+v, want OK=%v", c, tc.wantOK)
				}
			}
		})
	}
}

func TestVerifyExplainErrOnAuthAndKeyless429(t *testing.T) {
	t.Run("keyless 429 explains VANI_HIMALAYAS_API_KEY", func(t *testing.T) {
		doer := verifyFuncDoer(func(req *http.Request) (*http.Response, error) {
			resp := verifyJSONResp(429, `{"error":"rate limited"}`)
			resp.Header.Set("Retry-After", "0")
			return resp, nil
		})
		res := Verify(context.Background(), doer, sources.VerifyOptions{
			HmlCreds: func(context.Context) (string, error) { return "", nil },
		})
		if res.OK {
			t.Fatalf("expected failure on 429")
		}
		if !strings.Contains(res.Error, "VANI_HIMALAYAS_API_KEY") {
			t.Errorf("error = %q, want VANI_HIMALAYAS_API_KEY guidance", res.Error)
		}
	})

	t.Run("authenticated 401 explains ErrAuth", func(t *testing.T) {
		doer := verifyFuncDoer(func(req *http.Request) (*http.Response, error) {
			return verifyJSONResp(401, `{"error":"unauthorized"}`), nil
		})
		res := Verify(context.Background(), doer, sources.VerifyOptions{
			HmlCreds: func(context.Context) (string, error) { return "hml_bad_key", nil },
		})
		if res.OK {
			t.Fatalf("expected failure on 401")
		}
		if !strings.Contains(res.Error, ErrAuth.Error()) {
			t.Errorf("error = %q, want %q", res.Error, ErrAuth.Error())
		}
		if strings.Contains(res.Error, "hml_bad_key") {
			t.Errorf("API key leaked in error: %q", res.Error)
		}
	})
}
