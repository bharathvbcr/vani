package apple

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/bharathvbcr/Vani/internal/posting"
	"github.com/bharathvbcr/Vani/internal/sources"
	"github.com/bharathvbcr/Vani/internal/sources/srctest"
	"github.com/bharathvbcr/Vani/internal/sources/srcutil"
)

type redirectDoer struct {
	inner    *srctest.Doer
	finalFor func(reqURL string) string
}

func (d redirectDoer) Do(ctx context.Context, req *http.Request) (*http.Response, error) {
	resp, err := d.inner.Do(ctx, req)
	if err != nil || resp == nil {
		return resp, err
	}
	if dest := d.finalFor(req.URL.String()); dest != "" {
		u, perr := url.Parse(dest)
		if perr != nil {
			return nil, perr
		}
		clone := req.Clone(ctx)
		clone.URL = u
		resp.Request = clone
	}
	return resp, nil
}

func TestFollowedRedirects(t *testing.T) {
	t.Run("detail redirect to search or home is gone within MaxGone", func(t *testing.T) {
		for _, dest := range []string{
			site + "/en-us/search",
			site + "/en-us/",
			site + "/",
		} {
			s := goneSource(t, 12, map[int]srctest.Reply{
				3: {Status: http.StatusOK, Body: []byte("<html><body>Apple Careers Search</body></html>")},
			})
			var stats []Stats
			s.opt = &Options{Report: func(_ sources.Board, st Stats) { stats = append(stats, st) }}
			s.d = redirectDoer{
				inner: s.d.(*srctest.Doer),
				finalFor: func(reqURL string) string {
					if strings.Contains(reqURL, "/400000003-") {
						return dest
					}
					return ""
				},
			}
			ps, err := s.List(context.Background(), board("t"))
			if err != nil || len(ps) != 11 {
				t.Errorf("%s: got %d postings, err %v; want 11 and nil", dest, len(ps), err)
				continue
			}
			if len(stats) != 1 || stats[0].Gone != 1 {
				t.Errorf("%s: stats %+v, want Gone=1", dest, stats)
			}
		}
	})

	t.Run("detail gone redirects over MaxGone report search/home in GoneErr", func(t *testing.T) {
		s := goneSource(t, 12, map[int]srctest.Reply{
			3: {Status: http.StatusOK, Body: []byte("<html><body>Search</body></html>")},
			4: {Status: http.StatusOK, Body: []byte("<html><body>Search</body></html>")},
		})
		s.d = redirectDoer{
			inner: s.d.(*srctest.Doer),
			finalFor: func(reqURL string) string {
				if strings.Contains(reqURL, "/400000003-") || strings.Contains(reqURL, "/400000004-") {
					return site + "/en-us/search"
				}
				return ""
			},
		}
		_, err := s.List(context.Background(), board("t"))
		if err == nil || !strings.Contains(err.Error(), "are gone") || !strings.Contains(err.Error(), "search/home") {
			t.Fatalf("err = %v, want GoneErr mentioning search/home", err)
		}
	})

	t.Run("cross-job detail redirect is BadRow", func(t *testing.T) {
		s := goneSource(t, 10, nil)
		var stats []Stats
		s.opt = &Options{
			Stored: func(sources.Board) []posting.Posting { return nil },
			Report: func(_ sources.Board, st Stats) { stats = append(stats, st) },
		}
		s.now = func() time.Time { return fixedNow }
		s.d = redirectDoer{
			inner: s.d.(*srctest.Doer),
			finalFor: func(reqURL string) string {
				if strings.Contains(reqURL, "/400000002-") {
					return site + "/en-us/details/400000009-0001/role-400000009"
				}
				return ""
			},
		}
		var reported int
		ctx := srcutil.WithBadRowSink(context.Background(), func(_ sources.Board, n int, _ string) { reported += n })
		ps, err := s.List(ctx, board("t"))
		if err != nil || len(ps) != 9 {
			t.Fatalf("with sink: got %d postings, err %v; want 9 and nil", len(ps), err)
		}
		if reported != 1 || len(stats) != 1 || stats[0].Bad != 1 {
			t.Fatalf("reported=%d stats=%+v, want Bad=1", reported, stats)
		}

		// Without sink, cross-job redirect fails the board.
		if _, err := s.List(context.Background(), board("t")); !errors.Is(err, ErrShape) {
			t.Fatalf("without sink: err = %v, want ErrShape", err)
		}
	})

	t.Run("off-host detail redirects (200 and 404) fail board even with BadRowSink", func(t *testing.T) {
		for _, status := range []int{http.StatusOK, http.StatusNotFound} {
			s := goneSource(t, 12, map[int]srctest.Reply{
				3: {Status: status, Body: []byte("<html>off-host</html>")},
			})
			s.opt = &Options{Stored: func(sources.Board) []posting.Posting { return nil }}
			s.d = redirectDoer{
				inner: s.d.(*srctest.Doer),
				finalFor: func(reqURL string) string {
					if strings.Contains(reqURL, "/400000003-") {
						return "https://evil.example/en-us/details/400000003-0001/role-400000003"
					}
					return ""
				},
			}
			ctx := srcutil.WithBadRowSink(context.Background(), func(sources.Board, int, string) {})
			_, err := s.List(ctx, board("t"))
			if !errors.Is(err, ErrShape) || strings.Contains(err.Error(), "are gone") {
				t.Errorf("status %d: err = %v, want unmarked ErrShape", status, err)
			}
		}
	})

	t.Run("search redirect off-host or to unexpected path fails with ErrShape", func(t *testing.T) {
		for _, dest := range []string{
			"https://evil.example/en-us/search",
			site + "/en-us/",
		} {
			s := goneSource(t, 10, nil)
			s.d = redirectDoer{
				inner: s.d.(*srctest.Doer),
				finalFor: func(reqURL string) string {
					if strings.Contains(reqURL, "/en-us/search") {
						return dest
					}
					return ""
				},
			}
			_, err := s.List(context.Background(), board("t"))
			if !errors.Is(err, ErrShape) {
				t.Errorf("%s: err = %v, want ErrShape", dest, err)
			}
		}
	})
}
