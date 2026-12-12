package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/bharathvbcr/Vani/internal/config"
	"github.com/bharathvbcr/Vani/internal/ledger"
	"github.com/bharathvbcr/Vani/internal/posting"
	"github.com/bharathvbcr/Vani/internal/sources"
	"github.com/bharathvbcr/Vani/internal/sources/page"
	"github.com/bharathvbcr/Vani/internal/sources/srcutil"
)

type pageTestBrowser struct {
	pages map[string]page.PageDoc
}

func (b *pageTestBrowser) Load(_ context.Context, rawURL string) ([]byte, error) {
	pd, ok := b.pages[rawURL]
	if !ok {
		return nil, fmt.Errorf("unexpected url %s", rawURL)
	}
	return pd.HTML, nil
}

func (b *pageTestBrowser) LoadPage(_ context.Context, rawURL string, _ page.LoadOptions) (page.PageDoc, error) {
	pd, ok := b.pages[rawURL]
	if !ok {
		return page.PageDoc{}, fmt.Errorf("unexpected url %s", rawURL)
	}
	return pd, nil
}

func (b *pageTestBrowser) Reset() error { return nil }

func makePageBoardFixture(total, challenged int) (sources.Board, sources.Source, []string) {
	const listURL = "https://careers.example.com/jobs"
	const wallHTML = `<html><head><title>Just a moment...</title></head><body><main><h1>Verify you are human</h1><p>Checking your browser before accessing careers.example.com.</p></main></body></html>`

	var links strings.Builder
	links.WriteString("<html><body>")
	pages := make(map[string]page.PageDoc, total+1)
	urls := make([]string, total)
	for i := 0; i < total; i++ {
		path := fmt.Sprintf("/jobs/role-%d", i+1)
		u := "https://careers.example.com" + path
		urls[i] = u
		fmt.Fprintf(&links, `<a href="%s">Role %d</a>`, path, i+1)
		if i < challenged {
			pages[u] = page.PageDoc{HTML: []byte(wallHTML)}
		} else {
			pages[u] = page.PageDoc{HTML: []byte(fmt.Sprintf(
				`<html><head><title>Role %d</title><script type="application/ld+json">{"@type":"JobPosting","title":"Role %d","description":"Real job %d"}</script></head><body></body></html>`,
				i+1, i+1, i+1,
			))}
		}
	}
	links.WriteString("</body></html>")
	pages[listURL] = page.PageDoc{HTML: []byte(links.String())}

	b := sources.Board{
		ATS:         posting.Page,
		Token:       "acme",
		Company:     "Acme",
		URL:         listURL,
		LinkPattern: `^https://careers\.example\.com/jobs/role-\d+$`,
	}
	src := page.New(&pageTestBrowser{pages: pages}, page.ProxyInfo{})
	return b, src, urls
}

func TestListOneBoardPageBadRowSinkIsolation(t *testing.T) {
	t.Run("12-posting page board isolates 1 ErrBotChallenge without double-counting in storableListing", func(t *testing.T) {
		b, src, _ := makePageBoardFixture(12, 1)
		var sk w1aSink
		ctx := srcutil.WithBadRowSink(context.Background(), sk.sink)

		listed, err := listOneBoard(ctx, src, b)
		if err != nil {
			t.Fatalf("listOneBoard failed: %v", err)
		}
		if len(listed) != 11 {
			t.Fatalf("listed %d postings, want 11", len(listed))
		}
		if sk.skipped["acme"] != 1 || sk.calls["acme"] != 1 {
			t.Fatalf("sink skipped=%d calls=%d, want 1 and 1", sk.skipped["acme"], sk.calls["acme"])
		}
	})

	t.Run("12-posting page board fails closed on 2 ErrBotChallenge postings", func(t *testing.T) {
		b, src, _ := makePageBoardFixture(12, 2)
		var sk w1aSink
		ctx := srcutil.WithBadRowSink(context.Background(), sk.sink)

		listed, err := listOneBoard(ctx, src, b)
		if !errors.Is(err, page.ErrBotChallenge) || listed != nil {
			t.Fatalf("listed=%d err=%v, want nil and ErrBotChallenge", len(listed), err)
		}
		if sk.calls["acme"] != 0 {
			t.Fatalf("sink called %d times on failed board, want 0", sk.calls["acme"])
		}
	})

	t.Run("page board without BadRowSink fails closed on 1 ErrBotChallenge posting", func(t *testing.T) {
		b, src, _ := makePageBoardFixture(12, 1)
		listed, err := listOneBoard(context.Background(), src, b)
		if !errors.Is(err, page.ErrBotChallenge) || listed != nil {
			t.Fatalf("listed=%d err=%v, want nil and ErrBotChallenge", len(listed), err)
		}
	})

	t.Run("reconciler holds skipped stored posting when page reports shortfall", func(t *testing.T) {
		l := newTestLedger(t)
		b, src, urls := makePageBoardFixture(12, 1)
		t0 := time.Date(2026, 11, 1, 9, 0, 0, 0, time.UTC)

		var challengedKey posting.Key
		for i, u := range urls {
			key, err := posting.PageKey(b.Token, u)
			if err != nil {
				t.Fatal(err)
			}
			if i == 0 {
				challengedKey = key
			}
			p := posting.Posting{
				Key: key, ATS: posting.Page, Company: b.Company,
				Title: fmt.Sprintf("Role %d", i+1), URL: u,
			}
			if err := l.Append(context.Background(), ledger.Event{
				V: ledger.SchemaVersion, At: t0, Key: p.Key, Status: posting.Live, Posting: &p,
			}); err != nil {
				t.Fatal(err)
			}
		}

		warn := &bytes.Buffer{}
		w := &wired{cfg: config.Default(), stateDir: t.TempDir(), led: l, warn: warn, live: &liveNote{}}
		ctx := srcutil.WithBadRowSink(context.Background(), w.badRowSink)

		listed, err := listOneBoard(ctx, src, b)
		if err != nil {
			t.Fatalf("listOneBoard failed: %v", err)
		}
		if len(listed) != 11 {
			t.Fatalf("listed %d postings, want 11", len(listed))
		}
		if got := w.boardShort(b); got != 1 {
			t.Fatalf("boardShort = %d, want 1", got)
		}

		at := t0.Add(24 * time.Hour)
		rec, finish, err := w.runReconciler(nil, at)
		if err != nil {
			t.Fatal(err)
		}
		sum, err := w.reconcileBoard(ctx, rec, b, listed, at)
		finish()
		if err != nil {
			t.Fatal(err)
		}
		if sum.Dead != 0 || !sum.Mass {
			t.Fatalf("skipped posting must be held, not aged/dead: %+v", sum)
		}
		if st, _ := ledgerStatusOf(t, w, challengedKey); st != posting.Live {
			t.Fatalf("challenged posting status = %s, want Live", st)
		}
	})
}
