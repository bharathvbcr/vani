package page

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"
)

type plainBrowser struct {
	pages map[string][]byte
}

func (b *plainBrowser) Load(_ context.Context, u string) ([]byte, error) {
	raw, ok := b.pages[u]
	if !ok {
		return nil, errors.New("unexpected URL: " + u)
	}
	return raw, nil
}

func (*plainBrowser) Reset() error { return nil }

func TestShortSecurityPostingsSucceedWithoutBotChallenge(t *testing.T) {
	const jobURL = "https://careers.example.com/jobs/sec-1"
	cases := []struct {
		name string
		html string
	}{
		{
			name: "short main posting mentioning ddos protection and bot protection",
			html: `<html><head><title>Security Engineer</title></head><body><main><h1>Security Engineer</h1><p>Own DDoS protection and bot protection rules for our edge fleet.</p></main></body></html>`,
		},
		{
			name: "short article posting mentioning captcha and access denied",
			html: `<html><head><title>Trust & Safety Engineer</title></head><body><article><h1>Trust &amp; Safety Engineer</h1><p>Tune CAPTCHA thresholds and triage access denied reports.</p></article></body></html>`,
		},
		{
			name: "short heading plus body without main or article",
			html: `<html><head><title>Edge Defense</title></head><body><div><h2>Edge Defense Engineer</h2><p>Build DDoS protection, bot protection, CAPTCHA scoring, and access denied telemetry.</p></div></body></html>`,
		},
		{
			name: "short bare paragraph with security terms only",
			html: `<html><head><title>Security Role</title></head><body><p>We are hiring engineers for DDoS protection, bot protection, CAPTCHA, and access denied response.</p></body></html>`,
		},
	}

	for _, tc := range cases {
		t.Run("RichBrowser/"+tc.name, func(t *testing.T) {
			if isPostingBotWall(tc.html, http.StatusOK) {
				t.Fatalf("isPostingBotWall returned true for genuine short security posting")
			}
			r := &fakeRichBrowser{pages: map[string]PageDoc{
				listURL: {HTML: []byte(listing("/jobs/sec-1")), StatusCode: http.StatusOK},
				jobURL:  {HTML: []byte(tc.html), StatusCode: http.StatusOK},
			}}
			got, err := newSrc(r).List(context.Background(), board())
			if err != nil {
				t.Fatalf("List failed with %v, want success", err)
			}
			if len(got) != 1 || strings.TrimSpace(got[0].Description) == "" {
				t.Fatalf("unexpected posting: %+v", got)
			}
		})

		t.Run("PlainBrowser/"+tc.name, func(t *testing.T) {
			// StatusCode 0 fallback when test double implements Browser instead of RichBrowser.
			pb := &plainBrowser{pages: map[string][]byte{
				listURL: []byte(listing("/jobs/sec-1")),
				jobURL:  []byte(tc.html),
			}}
			got, err := newSrc(pb).List(context.Background(), board())
			if err != nil {
				t.Fatalf("plain Browser List failed with %v, want success", err)
			}
			if len(got) != 1 {
				t.Fatalf("got %d postings, want 1", len(got))
			}
		})
	}
}

func TestConfirmedWAFAndChallengeSignalsFailFast(t *testing.T) {
	const (
		goodURL = "https://careers.example.com/jobs/good-1"
		wallURL = "https://careers.example.com/jobs/wall-2"
	)
	goodPage := ldPage("Good Role", `{"@type":"JobPosting","title":"Good Role","description":"Real job"}`)

	cases := []struct {
		name string
		doc  PageDoc
	}{
		{
			name: "captcha iframe inside main",
			doc: PageDoc{
				StatusCode: http.StatusOK,
				HTML:       []byte(`<html><head><title>Security</title></head><body><main><h1>Verification</h1><iframe src="https://challenges.cloudflare.com/turnstile/v0/api"></iframe></main></body></html>`),
			},
		},
		{
			name: "challenge form",
			doc: PageDoc{
				StatusCode: http.StatusOK,
				HTML:       []byte(`<html><head><title>Careers</title></head><body><main><form id="challenge-form" action="/cdn-cgi/challenge-platform"><p>Continue</p></form></main></body></html>`),
			},
		},
		{
			name: "meta http-equiv refresh gate",
			doc: PageDoc{
				StatusCode: http.StatusOK,
				HTML:       []byte(`<html><head><meta http-equiv="refresh" content="5;url=/verify"><title>Careers</title></head><body><main><p>Redirecting...</p></main></body></html>`),
			},
		},
		{
			name: "non-200 challenge status 202 AWS WAF",
			doc: PageDoc{
				StatusCode: http.StatusAccepted,
				HTML:       []byte(`<html><head><title>Careers</title></head><body><main><h1>Security Engineer</h1><p>Short body.</p></main></body></html>`),
			},
		},
		{
			name: "non-200 challenge status 403",
			doc: PageDoc{
				StatusCode: http.StatusForbidden,
				HTML:       []byte(`<html><head><title>Careers</title></head><body><main><h1>Security Engineer</h1><p>Short body.</p></main></body></html>`),
			},
		},
		{
			name: "non-200 challenge status 429",
			doc: PageDoc{
				StatusCode: http.StatusTooManyRequests,
				HTML:       []byte(`<html><head><title>Careers</title></head><body><main><h1>Security Engineer</h1><p>Short body.</p></main></body></html>`),
			},
		},
		{
			name: "non-200 challenge status 503",
			doc: PageDoc{
				StatusCode: http.StatusServiceUnavailable,
				HTML:       []byte(`<html><head><title>Careers</title></head><body><main><h1>Security Engineer</h1><p>Short body.</p></main></body></html>`),
			},
		},
		{
			name: "confirmed interstitial without semantic job content",
			doc: PageDoc{
				StatusCode: http.StatusOK,
				HTML:       []byte(`<html><head><title>Attention Required!</title></head><body><div><p>Sorry, you have been blocked. Verify you are human to proceed.</p></div></body></html>`),
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if !isPostingBotWall(string(tc.doc.HTML), tc.doc.StatusCode) {
				t.Fatalf("isPostingBotWall = false, want true")
			}
			r := &fakeRichBrowser{pages: map[string]PageDoc{
				listURL: {HTML: []byte(listing("/jobs/good-1", "/jobs/wall-2")), StatusCode: http.StatusOK},
				goodURL: {HTML: []byte(goodPage), StatusCode: http.StatusOK},
				wallURL: tc.doc,
			}}
			got, err := newSrc(r).List(context.Background(), board())
			if !errors.Is(err, ErrBotChallenge) || got != nil {
				t.Fatalf("got=%+v err=%v, want nil and ErrBotChallenge", got, err)
			}
			if n := countRichCalls(r, wallURL); n != 1 {
				t.Fatalf("wall page fetched %d times, want 1 (fail-fast without retry)", n)
			}
		})
	}
}

func TestMCPLoadPagePopulatesStatusCodeAndFinalURL(t *testing.T) {
	body := `<html><head><title>Role</title></head><body><main><h1>Role</h1><p>` + strings.Repeat("Build distributed systems. ", 8) + `</p></main></body></html>`
	b, _ := fakeLP(t, map[string]fakePage{
		pageA: {HTML: body, Status: http.StatusOK},
	}, 5*time.Second)

	pd, err := b.LoadPage(context.Background(), pageA, LoadOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if pd.StatusCode != http.StatusOK {
		t.Errorf("StatusCode = %d, want %d", pd.StatusCode, http.StatusOK)
	}
	if pd.FinalURL != pageA {
		t.Errorf("FinalURL = %q, want %q", pd.FinalURL, pageA)
	}
}
