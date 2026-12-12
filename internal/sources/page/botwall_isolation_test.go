package page

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/bharathvbcr/Vani/internal/sources"
	"github.com/bharathvbcr/Vani/internal/sources/srcutil"
)

func TestShortSecurityPostingsAcceptedAndRealWAFsRejected(t *testing.T) {
	accepted := []struct {
		name string
		doc  string
	}{
		{
			name: "short security role in main mentioning ddos protection and bot protection",
			doc:  `<html><head><title>Security Engineer</title></head><body><main><h1>Security Engineer</h1><p>Design and operate DDoS protection and bot protection systems for our edge.</p></main></body></html>`,
		},
		{
			name: "short security role in article mentioning captcha",
			doc:  `<html><head><title>Anti-Abuse Engineer</title></head><body><article><h1>Anti-Abuse Engineer</h1><p>Own our CAPTCHA pipeline and risk scoring for high-volume endpoints.</p></article></body></html>`,
		},
		{
			name: "short security role with apply link mentioning access denied",
			doc:  `<html><head><title>IAM Security Engineer</title></head><body><div><p>Audit access denied policies and zero-trust rules.</p><a href="https://apply.example.com/1">Apply now</a></div></body></html>`,
		},
		{
			name: "short security role with title containing ddos protection and main body",
			doc:  `<html><head><title>Staff Engineer — DDoS Protection</title></head><body><main><h1>Staff Engineer</h1><p>Lead global DDoS protection engineering for our cloud network.</p></main></body></html>`,
		},
	}

	for _, tc := range accepted {
		t.Run("accept/"+tc.name, func(t *testing.T) {
			if looksLikeBotWall(tc.doc) {
				t.Fatalf("looksLikeBotWall = true, want false for short security posting")
			}
		})
	}

	rejected := []struct {
		name string
		doc  string
	}{
		{
			name: "standalone access denied title with links",
			doc:  `<html><head><title>Access Denied</title></head><body><main><p>You do not have permission to view this resource on this server.</p><a href="https://example.com/help">Help</a></main></body></html>`,
		},
		{
			name: "unstructured access denied waf page",
			doc:  `<html><head><title>Error 403</title></head><body><div><h1>Access Denied</h1><p>Reference #18.abc123</p></div></body></html>`,
		},
		{
			name: "unstructured ddos protection interstitial",
			doc:  `<html><head><title>Security</title></head><body><div><p>DDoS protection by ExampleWAF</p></div></body></html>`,
		},
		{
			name: "unstructured captcha interstitial",
			doc:  `<html><head><title>Blocked</title></head><body><div><p>CAPTCHA required to continue.</p></div></body></html>`,
		},
		{
			name: "high confidence cloudflare interstitial",
			doc:  `<html><head><title>Just a moment...</title></head><body><main><p>Verify you are human before continuing to this careers page.</p><a href="https://www.cloudflare.com/">Cloudflare</a></main></body></html>`,
		},
		{
			name: "high confidence complete the captcha",
			doc:  `<html><head><title>Security Check</title></head><body><main><p>Please complete the CAPTCHA below to access this site and continue browsing.</p><a href="/support">Support</a></main></body></html>`,
		},
	}

	for _, tc := range rejected {
		t.Run("reject/"+tc.name, func(t *testing.T) {
			if !looksLikeBotWall(tc.doc) {
				t.Fatalf("looksLikeBotWall = false, want true for WAF interstitial")
			}
		})
	}
}

func TestExtractedDescriptionEvaluatedBeforeBotWall(t *testing.T) {
	const jobURL = "https://careers.example.com/jobs/sec-1"
	b := board()
	b.Extract = &sources.PageExtract{Title: "h1", Description: ".desc"}
	r := &fakeRichBrowser{pages: map[string]PageDoc{
		listURL: {HTML: []byte(listing("/jobs/sec-1"))},
		jobURL: {
			// Raw doc has no <main> and no link and mentions ambiguous security terms,
			// so inspectShell.isBotWall() would return true; owner Extract returns the
			// real description and must succeed.
			HTML: []byte(`<html><head><title>Security Role</title></head><body><div class="desc">Own DDoS protection, bot protection, CAPTCHA, and access denied policies.</div></body></html>`),
			Extracted: map[string]string{
				"title":       "Security Engineer",
				"description": "Own DDoS protection, bot protection, CAPTCHA, and access denied policies.",
			},
		},
	}}

	got, err := newSrc(r).List(context.Background(), b)
	if err != nil {
		t.Fatalf("List failed: %v", err)
	}
	if len(got) != 1 || got[0].Title != "Security Engineer" {
		t.Fatalf("got = %+v", got)
	}
}

func TestBotChallengeIsolationWithBadRowSink(t *testing.T) {
	makeBoard := func(n int, challengeIdx ...int) (*fakeRichBrowser, []string) {
		badSet := map[int]bool{}
		for _, idx := range challengeIdx {
			badSet[idx] = true
		}
		paths := make([]string, n)
		pages := map[string]PageDoc{}
		for i := range n {
			p := fmt.Sprintf("/jobs/role-%d", i+1)
			paths[i] = p
			u := "https://careers.example.com" + p
			if badSet[i] {
				pages[u] = PageDoc{
					HTML: []byte(`<html><head><title>Just a moment...</title></head><body><main><p>Verify you are human.</p></main></body></html>`),
				}
			} else {
				pages[u] = PageDoc{
					HTML: []byte(ldPage(fmt.Sprintf("Role %d", i+1), fmt.Sprintf(`{"@type":"JobPosting","title":"Role %d","description":"Real job %d"}`, i+1, i+1))),
				}
			}
		}
		pages[listURL] = PageDoc{HTML: []byte(listing(paths...))}
		return &fakeRichBrowser{pages: pages}, paths
	}

	t.Run("single posting ErrBotChallenge isolated within MaxGone when sink is set", func(t *testing.T) {
		r, _ := makeBoard(10, 3)
		var sinkCalls []int
		ctx := srcutil.WithBadRowSink(context.Background(), func(_ sources.Board, skipped int, _ string) {
			sinkCalls = append(sinkCalls, skipped)
		})
		ctx, count := srcutil.CountBadRows(ctx)

		got, err := newSrc(r).List(ctx, board())
		if err != nil {
			t.Fatalf("List failed: %v", err)
		}
		if len(got) != 9 {
			t.Fatalf("len(got) = %d, want 9", len(got))
		}
		if len(sinkCalls) != 1 || sinkCalls[0] != 1 {
			t.Fatalf("sinkCalls = %v, want [1]", sinkCalls)
		}
		if lc := count(); lc.Total != 10 || lc.Skipped != 1 || !lc.Used {
			t.Fatalf("CountBadRows = %+v, want Total=10 Skipped=1 Used=true", lc)
		}
	})

	t.Run("posting ErrBotChallenge exceeding MaxGone fails board and does not call sink", func(t *testing.T) {
		// MaxGone(10) == 1, so 2 challenged postings exceed the bound.
		r, _ := makeBoard(10, 1, 2)
		var sinkCalls []int
		ctx := srcutil.WithBadRowSink(context.Background(), func(_ sources.Board, skipped int, _ string) {
			sinkCalls = append(sinkCalls, skipped)
		})

		got, err := newSrc(r).List(ctx, board())
		if !errors.Is(err, ErrBotChallenge) || got != nil {
			t.Fatalf("got=%+v err=%v, want nil and ErrBotChallenge", got, err)
		}
		if len(sinkCalls) != 0 {
			t.Fatalf("sinkCalls = %v, want none on board failure", sinkCalls)
		}
	})

	t.Run("posting ErrBotChallenge without sink fails fast", func(t *testing.T) {
		r, _ := makeBoard(10, 3)
		got, err := newSrc(r).List(context.Background(), board())
		if !errors.Is(err, ErrBotChallenge) || got != nil {
			t.Fatalf("got=%+v err=%v, want nil and ErrBotChallenge", got, err)
		}
	})

	t.Run("listing page ErrBotChallenge still fails fast even with sink", func(t *testing.T) {
		r := &fakeRichBrowser{pages: map[string]PageDoc{
			listURL: {HTML: []byte(`<html><head><title>Attention Required! | Cloudflare</title></head><body><main><p>Sorry, you have been blocked.</p></main></body></html>`)},
		}}
		var sinkCalls []int
		ctx := srcutil.WithBadRowSink(context.Background(), func(_ sources.Board, skipped int, _ string) {
			sinkCalls = append(sinkCalls, skipped)
		})
		got, err := newSrc(r).List(ctx, board())
		if !errors.Is(err, ErrBotChallenge) || got != nil || len(sinkCalls) != 0 {
			t.Fatalf("got=%+v err=%v sink=%v, want nil, ErrBotChallenge, no sink", got, err, sinkCalls)
		}
	})
}
