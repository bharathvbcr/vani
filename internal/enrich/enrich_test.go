package enrich_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/bharathvbcr/Vani/internal/enrich"
	"github.com/bharathvbcr/Vani/internal/ledger"
	"github.com/bharathvbcr/Vani/internal/pipeline"
	"github.com/bharathvbcr/Vani/internal/posting"
	"github.com/bharathvbcr/Vani/internal/sources/adzuna"
	"github.com/bharathvbcr/Vani/internal/sources/srcutil"
)

type funcDoer struct {
	fn func(ctx context.Context, req *http.Request) (*http.Response, error)
}

func (f funcDoer) Do(ctx context.Context, req *http.Request) (*http.Response, error) {
	return f.fn(ctx, req)
}

func openTestLedger(t *testing.T) *ledger.File {
	t.Helper()
	led, err := ledger.Open(filepath.Join(t.TempDir(), "ledger"))
	if err != nil {
		t.Fatalf("ledger.Open: %v", err)
	}
	t.Cleanup(func() { _ = led.Close() })
	return led
}

func seedPosting(t *testing.T, led ledger.Ledger, p posting.Posting, at time.Time) {
	t.Helper()
	err := led.Append(context.Background(), ledger.Event{
		V:       ledger.SchemaVersion,
		At:      at,
		SeenAt:  at,
		Key:     p.Key,
		Status:  posting.Live,
		Posting: &p,
		Annotations: map[string]string{
			ledger.AnnDescHash: p.DescriptionHash(),
		},
		Reason: "new",
	})
	if err != nil {
		t.Fatalf("seedPosting %s: %v", p.Key, err)
	}
}

func mockResp(req *http.Request, code int, headers map[string]string, body string) *http.Response {
	h := make(http.Header)
	for k, v := range headers {
		h.Set(k, v)
	}
	return &http.Response{
		StatusCode: code,
		Header:     h,
		Body:       io.NopCloser(strings.NewReader(body)),
		Request:    req,
	}
}

func noWait(_ context.Context, _ time.Duration) error { return nil }

func TestDisabledByDefaultSendsNoRequests(t *testing.T) {
	led := openTestLedger(t)
	now := time.Date(2026, 12, 15, 10, 0, 0, 0, time.UTC)
	adKey := posting.Key("ad:us:12345")
	seedPosting(t, led, posting.Posting{
		Key:         adKey,
		ATS:         posting.Adzuna,
		Company:     "Acme",
		Title:       "Senior Go Engineer",
		Location:    "Austin, TX",
		URL:         "https://www.adzuna.com/land/ad/12345",
		ApplyURL:    "https://www.adzuna.com/land/ad/12345",
		Description: "Short 500-char Adzuna snippet.",
		SeenAt:      now,
	}, now)

	var calls atomic.Int32
	doer := funcDoer{fn: func(_ context.Context, _ *http.Request) (*http.Response, error) {
		calls.Add(1)
		return nil, errors.New("must not be called")
	}}

	// Zero Options (Enabled: false).
	rep := enrich.Run(context.Background(), led, enrich.Options{Doer: doer})
	if calls.Load() != 0 || rep.Requests != 0 || rep.Enriched != 0 || rep.Examined != 0 {
		t.Fatalf("disabled enrichment sent calls=%d rep=%+v", calls.Load(), rep)
	}

	// Enabled: true but both source opt-ins false.
	rep2 := enrich.Run(context.Background(), led, enrich.Options{Enabled: true, Doer: doer})
	if calls.Load() != 0 || rep2.Requests != 0 || rep2.Enriched != 0 || rep2.Examined != 0 {
		t.Fatalf("enabled without source opt-ins sent calls=%d rep=%+v", calls.Load(), rep2)
	}
}

func TestAdzunaRedirectGreenhouseFoldsExactIdentity(t *testing.T) {
	led := openTestLedger(t)
	now := time.Date(2026, 12, 15, 10, 0, 0, 0, time.UTC)

	empKey := posting.Key("gh:acme:4012345")
	seedPosting(t, led, posting.Posting{
		Key:         empKey,
		ATS:         posting.Greenhouse,
		Company:     "Acme",
		Title:       "Senior Backend Engineer",
		Location:    "Austin, TX",
		URL:         "https://boards.greenhouse.io/acme/jobs/4012345",
		ApplyURL:    "https://boards.greenhouse.io/acme/jobs/4012345",
		Description: "Full employer description for Acme Senior Backend Engineer in Austin.",
		SeenAt:      now,
	}, now)

	adKey := posting.Key("ad:us:999001")
	adURL := "https://www.adzuna.com/land/ad/999001"
	seedPosting(t, led, posting.Posting{
		Key:         adKey,
		ATS:         posting.Adzuna,
		Company:     "Acme",
		Title:       "Senior Backend Engineer",
		Location:    "Austin, TX",
		URL:         adURL,
		ApplyURL:    adURL,
		Description: "Short truncated snippet from Adzuna.",
		SeenAt:      now.Add(time.Minute),
	}, now.Add(time.Minute))

	var methods []string
	doer := funcDoer{fn: func(_ context.Context, req *http.Request) (*http.Response, error) {
		methods = append(methods, req.Method)
		switch req.URL.String() {
		case adURL:
			return mockResp(req, http.StatusFound, map[string]string{
				"Location": "https://job-boards.greenhouse.io/acme/jobs/4012345?utm_source=adzuna&gh_src=xyz",
			}, ""), nil
		case "https://job-boards.greenhouse.io/acme/jobs/4012345?utm_source=adzuna&gh_src=xyz":
			return mockResp(req, http.StatusOK, nil, ""), nil
		default:
			return nil, fmt.Errorf("unexpected URL %s", req.URL)
		}
	}}

	rep := enrich.Run(context.Background(), led, enrich.Options{
		Enabled:           true,
		AdzunaRedirects:   true,
		Doer:              doer,
		AllowedFetchHosts: []string{"www.adzuna.com", "*.greenhouse.io"},
		Wait:              noWait,
		Now:               func() time.Time { return now.Add(2 * time.Minute) },
	})
	if rep.Enriched != 1 || rep.AdzunaResolved != 1 || rep.Failures != 0 || rep.Requests != 2 {
		t.Fatalf("unexpected report: %+v", rep)
	}
	if len(methods) != 2 || methods[0] != http.MethodHead || methods[1] != http.MethodHead {
		t.Fatalf("expected HEAD requests, got %v", methods)
	}

	adRec, ok := led.Get(adKey)
	if !ok {
		t.Fatalf("missing Adzuna record")
	}
	if adRec.Posting.URL != adURL {
		t.Fatalf("Posting.URL changed: got %q, want %q", adRec.Posting.URL, adURL)
	}
	wantApply := "https://boards.greenhouse.io/acme/jobs/4012345"
	if adRec.Posting.ApplyURL != wantApply {
		t.Fatalf("Posting.ApplyURL = %q, want %q", adRec.Posting.ApplyURL, wantApply)
	}

	nd, err := pipeline.AnnotateNearDuplicates(context.Background(), led, now.Add(3*time.Minute), pipeline.NearDupOptions{})
	if err != nil {
		t.Fatalf("AnnotateNearDuplicates: %v", err)
	}
	if nd.Duplicates != 1 {
		t.Fatalf("NearDup Duplicates = %d, want 1", nd.Duplicates)
	}
	after, _ := led.Get(adKey)
	if after.Status != posting.Duplicate {
		t.Fatalf("Adzuna status = %s, want duplicate", after.Status)
	}
	if got := after.Annotations[pipeline.DuplicateOfKey]; got != string(empKey) {
		t.Fatalf("duplicate_of = %q, want %q", got, empKey)
	}
	if got := after.Annotations[pipeline.AnnDupMethod]; got != pipeline.DupMethodExactIdentity {
		t.Fatalf("dup_method = %q, want %q", got, pipeline.DupMethodExactIdentity)
	}
}

func TestAdzunaRedirect405FallsBackToBoundedGET(t *testing.T) {
	led := openTestLedger(t)
	now := time.Date(2026, 12, 15, 10, 0, 0, 0, time.UTC)

	empKey := posting.Key("lv:acme:11111111-2222-3333-4444-555555555555")
	leverURL := "https://jobs.lever.co/acme/11111111-2222-3333-4444-555555555555"
	seedPosting(t, led, posting.Posting{
		Key:         empKey,
		ATS:         posting.Lever,
		Company:     "Acme",
		Title:       "Platform Engineer",
		Location:    "Remote, US",
		URL:         leverURL,
		ApplyURL:    leverURL,
		Description: "Full employer description.",
		SeenAt:      now,
	}, now)

	adKey := posting.Key("ad:us:888001")
	adURL := "https://www.adzuna.com/land/ad/888001"
	seedPosting(t, led, posting.Posting{
		Key:         adKey,
		ATS:         posting.Adzuna,
		Company:     "Acme",
		Title:       "Platform Engineer",
		Location:    "Remote, US",
		URL:         adURL,
		ApplyURL:    adURL,
		Description: "Truncated snippet.",
		SeenAt:      now.Add(time.Minute),
	}, now.Add(time.Minute))

	var methods []string
	doer := funcDoer{fn: func(_ context.Context, req *http.Request) (*http.Response, error) {
		methods = append(methods, req.Method)
		switch req.URL.String() {
		case adURL:
			if req.Method == http.MethodHead {
				return mockResp(req, http.StatusMethodNotAllowed, nil, ""), nil
			}
			return mockResp(req, http.StatusFound, map[string]string{"Location": leverURL}, "redirecting"), nil
		case leverURL:
			return mockResp(req, http.StatusOK, nil, ""), nil
		default:
			return nil, fmt.Errorf("unexpected URL %s", req.URL)
		}
	}}

	rep := enrich.Run(context.Background(), led, enrich.Options{
		Enabled:           true,
		AdzunaRedirects:   true,
		Doer:              doer,
		AllowedFetchHosts: []string{"www.adzuna.com", "jobs.lever.co"},
		Wait:              noWait,
		Now:               func() time.Time { return now.Add(2 * time.Minute) },
	})
	if rep.Enriched != 1 || rep.AdzunaResolved != 1 || rep.Failures != 0 {
		t.Fatalf("unexpected report: %+v", rep)
	}
	if want := []string{http.MethodHead, http.MethodGet, http.MethodHead}; strings.Join(methods, ",") != strings.Join(want, ",") {
		t.Fatalf("methods = %v, want %v", methods, want)
	}

	nd, err := pipeline.AnnotateNearDuplicates(context.Background(), led, now.Add(3*time.Minute), pipeline.NearDupOptions{})
	if err != nil {
		t.Fatalf("AnnotateNearDuplicates: %v", err)
	}
	if nd.Duplicates != 1 {
		t.Fatalf("Duplicates = %d, want 1", nd.Duplicates)
	}
	after, _ := led.Get(adKey)
	if after.Status != posting.Duplicate || after.Annotations[pipeline.AnnDupMethod] != pipeline.DupMethodExactIdentity {
		t.Fatalf("expected exact identity duplicate, got status=%s method=%s", after.Status, after.Annotations[pipeline.AnnDupMethod])
	}
}

func TestAdzunaRedirectAllowedApplyHostAndRejectedAggregator(t *testing.T) {
	led := openTestLedger(t)
	now := time.Date(2026, 12, 15, 10, 0, 0, 0, time.UTC)

	kAllowed := posting.Key("ad:us:101")
	kUnknown := posting.Key("ad:us:102")
	kAgg := posting.Key("ad:us:103")
	seedPosting(t, led, posting.Posting{
		Key: kAllowed, ATS: posting.Adzuna, Company: "Acme", Title: "Role A",
		URL: "https://www.adzuna.com/land/ad/101", ApplyURL: "https://www.adzuna.com/land/ad/101", SeenAt: now,
	}, now)
	seedPosting(t, led, posting.Posting{
		Key: kUnknown, ATS: posting.Adzuna, Company: "Beta", Title: "Role B",
		URL: "https://www.adzuna.com/land/ad/102", ApplyURL: "https://www.adzuna.com/land/ad/102", SeenAt: now,
	}, now)
	seedPosting(t, led, posting.Posting{
		Key: kAgg, ATS: posting.Adzuna, Company: "Gamma", Title: "Role C",
		URL: "https://www.adzuna.com/land/ad/103", ApplyURL: "https://www.adzuna.com/land/ad/103", SeenAt: now,
	}, now)

	doer := funcDoer{fn: func(_ context.Context, req *http.Request) (*http.Response, error) {
		switch req.URL.String() {
		case "https://www.adzuna.com/land/ad/101":
			return mockResp(req, http.StatusFound, map[string]string{"Location": "https://careers.acme.com/jobs/101"}, ""), nil
		case "https://www.adzuna.com/land/ad/102":
			return mockResp(req, http.StatusFound, map[string]string{"Location": "https://random.example.org/jobs/102"}, ""), nil
		case "https://www.adzuna.com/land/ad/103":
			return mockResp(req, http.StatusFound, map[string]string{"Location": "https://www.indeed.com/viewjob?jk=103"}, ""), nil
		default:
			return mockResp(req, http.StatusOK, nil, ""), nil
		}
	}}

	rep := enrich.Run(context.Background(), led, enrich.Options{
		Enabled:           true,
		AdzunaRedirects:   true,
		Doer:              doer,
		AllowedApplyHosts: []string{"careers.acme.com", "www.indeed.com"},
		AllowedFetchHosts: []string{"www.adzuna.com", "careers.acme.com", "random.example.org", "www.indeed.com"},
		Wait:              noWait,
	})
	if rep.Enriched != 1 || rep.Skipped != 2 {
		t.Fatalf("unexpected report: %+v", rep)
	}
	if r, _ := led.Get(kAllowed); r.Posting.ApplyURL != "https://careers.acme.com/jobs/101" {
		t.Fatalf("allowed host ApplyURL = %q", r.Posting.ApplyURL)
	}
	if r, _ := led.Get(kUnknown); r.Posting.ApplyURL != r.Posting.URL {
		t.Fatalf("unknown host should keep original ApplyURL, got %q", r.Posting.ApplyURL)
	}
	if r, _ := led.Get(kAgg); r.Posting.ApplyURL != r.Posting.URL {
		t.Fatalf("aggregator destination must never populate ApplyURL, got %q", r.Posting.ApplyURL)
	}
}

func TestZipRecruiterFullTextEnrichmentFoldsViaContainment(t *testing.T) {
	led := openTestLedger(t)
	now := time.Date(2026, 12, 15, 10, 0, 0, 0, time.UTC)

	// Build a realistic 140+ word job description so it exceeds NearDupMinWords (30)
	// and NearDupContainMinWords (100) and folds via existing lexical rules.
	var sb strings.Builder
	sb.WriteString("Acme Robotics is hiring a Staff Distributed Systems Engineer to architect and scale our real-time telemetry ingestion platform across global regions. ")
	for i := 1; i <= 18; i++ {
		fmt.Fprintf(&sb, "You will design fault-tolerant Go microservices, optimize storage throughput stage %d, review production reliability runbooks, and mentor engineers on consensus protocols. ", i)
	}
	fullText := strings.TrimSpace(sb.String())

	empKey := posting.Key("gh:acmerobotics:777001")
	seedPosting(t, led, posting.Posting{
		Key:         empKey,
		ATS:         posting.Greenhouse,
		Company:     "Acme Robotics",
		Title:       "Staff Distributed Systems Engineer",
		Location:    "Austin, TX",
		URL:         "https://boards.greenhouse.io/acmerobotics/jobs/777001",
		ApplyURL:    "https://boards.greenhouse.io/acmerobotics/jobs/777001",
		Description: fullText,
		SeenAt:      now,
	}, now)

	zrKey := posting.Key("zr:ziprecruiter:deadbeef01")
	zrURL := "https://www.ziprecruiter.com/jobs//j?lvk=abc123"
	seedPosting(t, led, posting.Posting{
		Key:         zrKey,
		ATS:         posting.ZipRecruiter,
		Company:     "Acme Robotics",
		Title:       "Staff Distributed Systems Engineer",
		Location:    "Austin, TX",
		URL:         zrURL,
		Description: "Pay range: USD 180000 – 220000 per year\nRole: full-time",
		SeenAt:      now.Add(time.Minute),
	}, now.Add(time.Minute))

	var fetched []string
	doer := funcDoer{fn: func(_ context.Context, req *http.Request) (*http.Response, error) {
		fetched = append(fetched, req.URL.String())
		htmlPage := `<!doctype html><html><head><title>Job</title></head><body>` +
			`<nav><a href="https://evil.example.com/trap">Ignore</a></nav>` +
			`<main><h1>Staff Distributed Systems Engineer</h1><p>` + fullText + `</p>` +
			`<a href="https://evil.example.com/apply">Untrusted link</a></main></body></html>`
		return mockResp(req, http.StatusOK, nil, htmlPage), nil
	}}

	rep := enrich.Run(context.Background(), led, enrich.Options{
		Enabled:              true,
		ZipRecruiterFullText: true,
		Doer:                 doer,
		AllowedFetchHosts:    []string{"www.ziprecruiter.com"},
		Wait:                 noWait,
		Now:                  func() time.Time { return now.Add(2 * time.Minute) },
	})
	if rep.Enriched != 1 || rep.ZipRecruiterEnriched != 1 || rep.Failures != 0 {
		t.Fatalf("unexpected report: %+v", rep)
	}
	if len(fetched) != 1 || fetched[0] != zrURL {
		t.Fatalf("must only fetch Posting.URL and never embedded links; fetched=%v", fetched)
	}

	zrRec, _ := led.Get(zrKey)
	if !strings.HasPrefix(zrRec.Posting.Description, "Pay range: USD 180000 – 220000 per year\nRole: full-time\n\n") {
		t.Fatalf("lead lines were not preserved: %q", zrRec.Posting.Description[:min(80, len(zrRec.Posting.Description))])
	}
	if len(zrRec.Posting.Description) > srcutil.MaxDescription {
		t.Fatalf("description exceeds 64 KiB cap: %d", len(zrRec.Posting.Description))
	}
	if words := len(strings.Fields(srcutil.SourceText(zrRec.Posting.Description))); words < 100 {
		t.Fatalf("expected >= 100 source words, got %d", words)
	}

	nd, err := pipeline.AnnotateNearDuplicates(context.Background(), led, now.Add(3*time.Minute), pipeline.NearDupOptions{})
	if err != nil {
		t.Fatalf("AnnotateNearDuplicates: %v", err)
	}
	if nd.Duplicates != 1 {
		t.Fatalf("NearDup Duplicates = %d, want 1", nd.Duplicates)
	}
	after, _ := led.Get(zrKey)
	if after.Status != posting.Duplicate || after.Annotations[pipeline.DuplicateOfKey] != string(empKey) {
		t.Fatalf("expected ZipRecruiter duplicate of %s, got status=%s dup_of=%s", empKey, after.Status, after.Annotations[pipeline.DuplicateOfKey])
	}
}

func TestCachePreventsRedundantHTTPCalls(t *testing.T) {
	cachePath := filepath.Join(t.TempDir(), "enrich", "cache.json")
	now := time.Date(2026, 12, 15, 10, 0, 0, 0, time.UTC)
	adKey := posting.Key("ad:us:55501")
	adURL := "https://www.adzuna.com/land/ad/55501"
	ghURL := "https://boards.greenhouse.io/acme/jobs/55501"

	var calls atomic.Int32
	doer := funcDoer{fn: func(_ context.Context, req *http.Request) (*http.Response, error) {
		calls.Add(1)
		if req.URL.String() == adURL {
			return mockResp(req, http.StatusFound, map[string]string{"Location": ghURL}, ""), nil
		}
		return mockResp(req, http.StatusOK, nil, ""), nil
	}}

	// Run 1: fetches and caches.
	led1 := openTestLedger(t)
	seedPosting(t, led1, posting.Posting{
		Key: adKey, ATS: posting.Adzuna, Company: "Acme", Title: "Engineer",
		URL: adURL, ApplyURL: adURL, SeenAt: now,
	}, now)
	rep1 := enrich.Run(context.Background(), led1, enrich.Options{
		Enabled:           true,
		AdzunaRedirects:   true,
		Doer:              doer,
		AllowedFetchHosts: []string{"www.adzuna.com", "boards.greenhouse.io"},
		CachePath:         cachePath,
		Wait:              noWait,
		Now:               func() time.Time { return now },
	})
	if rep1.Enriched != 1 || rep1.Requests != 2 || rep1.CacheHits != 0 {
		t.Fatalf("run 1 report = %+v", rep1)
	}

	// Run 2: fresh ledger with same posting key -> zero HTTP requests!
	led2 := openTestLedger(t)
	seedPosting(t, led2, posting.Posting{
		Key: adKey, ATS: posting.Adzuna, Company: "Acme", Title: "Engineer",
		URL: adURL, ApplyURL: adURL, SeenAt: now.Add(time.Hour),
	}, now.Add(time.Hour))
	callsBefore := calls.Load()
	rep2 := enrich.Run(context.Background(), led2, enrich.Options{
		Enabled:           true,
		AdzunaRedirects:   true,
		Doer:              doer,
		AllowedFetchHosts: []string{"www.adzuna.com", "boards.greenhouse.io"},
		CachePath:         cachePath,
		Wait:              noWait,
		Now:               func() time.Time { return now.Add(time.Hour) },
	})
	if calls.Load() != callsBefore || rep2.Requests != 0 || rep2.CacheHits != 1 || rep2.Enriched != 1 {
		t.Fatalf("run 2 should hit cache with 0 requests; calls delta=%d rep=%+v", calls.Load()-callsBefore, rep2)
	}
	if r, _ := led2.Get(adKey); r.Posting.ApplyURL != ghURL {
		t.Fatalf("run 2 ApplyURL = %q, want %q", r.Posting.ApplyURL, ghURL)
	}

	// Corrupt cache file fails open.
	if err := os.WriteFile(cachePath, []byte("{corrupt json"), 0o600); err != nil {
		t.Fatalf("write corrupt cache: %v", err)
	}
	led3 := openTestLedger(t)
	seedPosting(t, led3, posting.Posting{
		Key: adKey, ATS: posting.Adzuna, Company: "Acme", Title: "Engineer",
		URL: adURL, ApplyURL: adURL, SeenAt: now.Add(2 * time.Hour),
	}, now.Add(2*time.Hour))
	rep3 := enrich.Run(context.Background(), led3, enrich.Options{
		Enabled:           true,
		AdzunaRedirects:   true,
		Doer:              doer,
		AllowedFetchHosts: []string{"www.adzuna.com", "boards.greenhouse.io"},
		CachePath:         cachePath,
		Wait:              noWait,
		Now:               func() time.Time { return now.Add(2 * time.Hour) },
	})
	if rep3.CacheError == "" || rep3.Enriched != 1 {
		t.Fatalf("corrupt cache should fail open and still enrich; rep=%+v", rep3)
	}
}

func TestAdversarialRedirectLoopAndHopLimit(t *testing.T) {
	now := time.Date(2026, 12, 15, 10, 0, 0, 0, time.UTC)

	t.Run("redirect_loop", func(t *testing.T) {
		led := openTestLedger(t)
		k := posting.Key("ad:us:7001")
		u1 := "https://www.adzuna.com/land/ad/7001"
		u2 := "https://www.adzuna.com/land/ad/7001-b"
		seedPosting(t, led, posting.Posting{
			Key: k, ATS: posting.Adzuna, Company: "Acme", Title: "Loop",
			URL: u1, ApplyURL: u1, SeenAt: now,
		}, now)

		var calls atomic.Int32
		doer := funcDoer{fn: func(_ context.Context, req *http.Request) (*http.Response, error) {
			calls.Add(1)
			if req.URL.String() == u1 {
				return mockResp(req, http.StatusFound, map[string]string{"Location": u2}, ""), nil
			}
			return mockResp(req, http.StatusFound, map[string]string{"Location": u1}, ""), nil
		}}

		rep := enrich.Run(context.Background(), led, enrich.Options{
			Enabled:           true,
			AdzunaRedirects:   true,
			Doer:              doer,
			AllowedFetchHosts: []string{"www.adzuna.com"},
			MaxHops:           5,
			Wait:              noWait,
		})
		if rep.Failures != 1 || rep.Enriched != 0 || calls.Load() != 2 {
			t.Fatalf("expected loop failure in 2 calls, got calls=%d rep=%+v", calls.Load(), rep)
		}
		if r, _ := led.Get(k); r.Posting.ApplyURL != u1 {
			t.Fatalf("original posting should remain intact, got %q", r.Posting.ApplyURL)
		}
	})

	t.Run("too_many_hops", func(t *testing.T) {
		led := openTestLedger(t)
		k := posting.Key("ad:us:7002")
		u0 := "https://www.adzuna.com/land/ad/hop0"
		seedPosting(t, led, posting.Posting{
			Key: k, ATS: posting.Adzuna, Company: "Acme", Title: "Deep",
			URL: u0, ApplyURL: u0, SeenAt: now,
		}, now)

		var hop atomic.Int32
		doer := funcDoer{fn: func(_ context.Context, req *http.Request) (*http.Response, error) {
			n := hop.Add(1)
			next := fmt.Sprintf("https://www.adzuna.com/land/ad/hop%d", n)
			return mockResp(req, http.StatusFound, map[string]string{"Location": next}, ""), nil
		}}

		rep := enrich.Run(context.Background(), led, enrich.Options{
			Enabled:           true,
			AdzunaRedirects:   true,
			Doer:              doer,
			AllowedFetchHosts: []string{"www.adzuna.com"},
			MaxHops:           5,
			Wait:              noWait,
		})
		if rep.Failures != 1 || rep.Enriched != 0 || hop.Load() != 6 {
			t.Fatalf("expected hop limit failure after 6 calls (initial + 5 hops), got calls=%d rep=%+v", hop.Load(), rep)
		}
	})
}

func TestAdversarialDisallowedHostPrivateIPAndScheme(t *testing.T) {
	now := time.Date(2026, 12, 15, 10, 0, 0, 0, time.UTC)
	cases := []struct {
		name     string
		location string
	}{
		{"disallowed_host", "https://evil.example.com/phish"},
		{"loopback_ipv4", "https://127.0.0.1/admin"},
		{"private_ipv4", "https://10.0.0.1/internal"},
		{"loopback_name", "https://localhost/admin"},
		{"non_https", "http://boards.greenhouse.io/acme/jobs/12345"},
		{"userinfo", "https://user:pass@boards.greenhouse.io/acme/jobs/12345"},
		{"non_443_port", "https://boards.greenhouse.io:8443/acme/jobs/12345"},
	}

	for i, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			led := openTestLedger(t)
			k := posting.Key(fmt.Sprintf("ad:us:81%02d", i))
			start := fmt.Sprintf("https://www.adzuna.com/land/ad/81%02d", i)
			seedPosting(t, led, posting.Posting{
				Key: k, ATS: posting.Adzuna, Company: "Acme", Title: "Role",
				URL: start, ApplyURL: start, SeenAt: now,
			}, now)

			var calls atomic.Int32
			doer := funcDoer{fn: func(_ context.Context, req *http.Request) (*http.Response, error) {
				calls.Add(1)
				if req.URL.String() != start {
					t.Errorf("must never send request to rejected redirect target %s", req.URL)
				}
				return mockResp(req, http.StatusFound, map[string]string{"Location": tc.location}, ""), nil
			}}

			rep := enrich.Run(context.Background(), led, enrich.Options{
				Enabled:           true,
				AdzunaRedirects:   true,
				Doer:              doer,
				AllowedFetchHosts: []string{"www.adzuna.com", "boards.greenhouse.io"},
				Wait:              noWait,
			})
			if rep.Failures != 1 || rep.Enriched != 0 || calls.Load() != 1 {
				t.Fatalf("case %s: expected 1 failure and 1 call, got calls=%d rep=%+v", tc.name, calls.Load(), rep)
			}
		})
	}
}

func TestAdversarialOversizedResponses(t *testing.T) {
	now := time.Date(2026, 12, 15, 10, 0, 0, 0, time.UTC)
	led := openTestLedger(t)

	adKey := posting.Key("ad:us:9001")
	adURL := "https://www.adzuna.com/land/ad/9001"
	seedPosting(t, led, posting.Posting{
		Key: adKey, ATS: posting.Adzuna, Company: "Acme", Title: "Role A",
		URL: adURL, ApplyURL: adURL, SeenAt: now,
	}, now)

	zrKey := posting.Key("zr:ziprecruiter:9002")
	zrURL := "https://www.ziprecruiter.com/jobs//j?lvk=huge"
	seedPosting(t, led, posting.Posting{
		Key: zrKey, ATS: posting.ZipRecruiter, Company: "Acme", Title: "Role B",
		URL: zrURL, Description: "Role: full-time", SeenAt: now,
	}, now)

	bigBody := string(bytes.Repeat([]byte("A"), 2048))
	doer := funcDoer{fn: func(_ context.Context, req *http.Request) (*http.Response, error) {
		if req.URL.String() == adURL && req.Method == http.MethodHead {
			return mockResp(req, http.StatusMethodNotAllowed, nil, ""), nil
		}
		return mockResp(req, http.StatusOK, nil, bigBody), nil
	}}

	rep := enrich.Run(context.Background(), led, enrich.Options{
		Enabled:              true,
		AdzunaRedirects:      true,
		ZipRecruiterFullText: true,
		Doer:                 doer,
		AllowedFetchHosts:    []string{"www.adzuna.com", "www.ziprecruiter.com"},
		MaxBodyBytes:         512,
		Wait:                 noWait,
	})
	if rep.Failures != 2 || rep.Enriched != 0 {
		t.Fatalf("expected 2 oversized failures, got %+v", rep)
	}
}

func TestAdversarialTimeoutAndBotBlocks(t *testing.T) {
	now := time.Date(2026, 12, 15, 10, 0, 0, 0, time.UTC)
	led := openTestLedger(t)

	k403 := posting.Key("ad:us:9101")
	k429 := posting.Key("ad:us:9102")
	kTimeout := posting.Key("ad:us:9103")
	seedPosting(t, led, posting.Posting{
		Key: k403, ATS: posting.Adzuna, Company: "Acme", Title: "A",
		URL: "https://www.adzuna.com/land/ad/9101", ApplyURL: "https://www.adzuna.com/land/ad/9101", SeenAt: now,
	}, now)
	seedPosting(t, led, posting.Posting{
		Key: k429, ATS: posting.Adzuna, Company: "Acme", Title: "B",
		URL: "https://www.adzuna.com/land/ad/9102", ApplyURL: "https://www.adzuna.com/land/ad/9102", SeenAt: now,
	}, now)
	seedPosting(t, led, posting.Posting{
		Key: kTimeout, ATS: posting.Adzuna, Company: "Acme", Title: "C",
		URL: "https://www.adzuna.com/land/ad/9103", ApplyURL: "https://www.adzuna.com/land/ad/9103", SeenAt: now,
	}, now)

	cachePath := filepath.Join(t.TempDir(), "cache.json")
	doer := funcDoer{fn: func(ctx context.Context, req *http.Request) (*http.Response, error) {
		switch req.URL.Path {
		case "/land/ad/9101":
			return mockResp(req, http.StatusForbidden, nil, "blocked"), nil
		case "/land/ad/9102":
			return mockResp(req, http.StatusTooManyRequests, nil, "slow down"), nil
		case "/land/ad/9103":
			<-ctx.Done()
			return nil, ctx.Err()
		default:
			return mockResp(req, http.StatusOK, nil, ""), nil
		}
	}}

	rep := enrich.Run(context.Background(), led, enrich.Options{
		Enabled:           true,
		AdzunaRedirects:   true,
		Doer:              doer,
		AllowedFetchHosts: []string{"www.adzuna.com"},
		Timeout:           30 * time.Millisecond,
		Concurrency:       3,
		CachePath:         cachePath,
		Wait:              noWait,
	})
	if rep.Failures != 3 || rep.Enriched != 0 {
		t.Fatalf("expected 3 failures (403, 429, timeout), got %+v", rep)
	}
	// Transient failures must not be cached as permanent no_match.
	if _, err := os.Stat(cachePath); err == nil {
		t.Fatalf("cache file should not be written when only transient failures occurred")
	}
}

func TestAdversarialRequestBudgetCapAndPacing(t *testing.T) {
	now := time.Date(2026, 12, 15, 10, 0, 0, 0, time.UTC)
	led := openTestLedger(t)
	for i := 0; i < 5; i++ {
		k := posting.Key(fmt.Sprintf("ad:us:920%d", i))
		u := fmt.Sprintf("https://www.adzuna.com/land/ad/920%d", i)
		seedPosting(t, led, posting.Posting{
			Key: k, ATS: posting.Adzuna, Company: "Acme", Title: fmt.Sprintf("Role %d", i),
			URL: u, ApplyURL: u, SeenAt: now,
		}, now)
	}

	var mu sync.Mutex
	var waits []time.Duration
	var calls atomic.Int32
	doer := funcDoer{fn: func(_ context.Context, req *http.Request) (*http.Response, error) {
		calls.Add(1)
		return mockResp(req, http.StatusOK, nil, ""), nil
	}}

	rep := enrich.Run(context.Background(), led, enrich.Options{
		Enabled:           true,
		AdzunaRedirects:   true,
		Doer:              doer,
		AllowedFetchHosts: []string{"www.adzuna.com"},
		MaxRequests:       2,
		Concurrency:       1,
		Now:               func() time.Time { return now },
		Wait: func(_ context.Context, d time.Duration) error {
			mu.Lock()
			waits = append(waits, d)
			mu.Unlock()
			return nil
		},
	})
	if calls.Load() != 2 || rep.Requests != 2 || rep.BudgetCapped != 3 {
		t.Fatalf("expected 2 requests and 3 budget-capped, got calls=%d rep=%+v", calls.Load(), rep)
	}
	if len(waits) != 1 || waits[0] != adzuna.MinGap {
		t.Fatalf("expected 1 pacing wait of %s, got %v", adzuna.MinGap, waits)
	}
}

func TestAdversarialSecretScrubbing(t *testing.T) {
	now := time.Date(2026, 12, 15, 10, 0, 0, 0, time.UTC)
	led := openTestLedger(t)
	k := posting.Key("ad:us:9301")
	u := "https://www.adzuna.com/land/ad/9301"
	seedPosting(t, led, posting.Posting{
		Key: k, ATS: posting.Adzuna, Company: "Acme", Title: "Role",
		URL: u, ApplyURL: u, SeenAt: now,
	}, now)

	appID := "id-secret+1/2"
	appKey := "key-secret=abc&def"
	sec := srcutil.NewSecrets(appID, appKey)

	doer := funcDoer{fn: func(_ context.Context, req *http.Request) (*http.Response, error) {
		return nil, &url.Error{
			Op:  "Head",
			URL: "https://www.adzuna.com/land/ad/9301?app_id=" + url.QueryEscape(appID) + "&app_key=" + url.QueryEscape(appKey),
			Err: fmt.Errorf("upstream failed for %s / %s", appID, appKey),
		}
	}}

	var warnings []string
	rep := enrich.Run(context.Background(), led, enrich.Options{
		Enabled:           true,
		AdzunaRedirects:   true,
		Doer:              doer,
		AllowedFetchHosts: []string{"www.adzuna.com"},
		Secrets:           sec,
		Wait:              noWait,
		Warn: func(format string, args ...any) {
			warnings = append(warnings, fmt.Sprintf(format, args...))
		},
	})
	if rep.Failures != 1 || len(warnings) == 0 {
		t.Fatalf("expected 1 failure and warning, got rep=%+v warnings=%v", rep, warnings)
	}
	joined := strings.Join(warnings, "\n")
	for _, leak := range []string{appID, appKey, url.QueryEscape(appID), url.QueryEscape(appKey)} {
		if strings.Contains(joined, leak) {
			t.Fatalf("secret %q leaked into warning: %s", leak, joined)
		}
	}
	if !strings.Contains(joined, "REDACTED") {
		t.Fatalf("expected REDACTED marker in scrubbed warning: %s", joined)
	}
}
