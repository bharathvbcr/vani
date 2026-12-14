package sitemaputil

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/bharathvbcr/Vani/internal/egress"
	"github.com/bharathvbcr/Vani/internal/posting"
	"github.com/bharathvbcr/Vani/internal/sources"
	"github.com/bharathvbcr/Vani/internal/sources/page"
	"github.com/bharathvbcr/Vani/internal/sources/srcutil"
)

var (
	// ErrShape is returned when a sitemap or detail page does not match the
	// expected structure.
	ErrShape = errors.New("sitemaputil: unexpected response")
	// ErrDetailGone is returned when a job detail page returns HTTP 404, HTTP
	// 410, or redirects to the site's home/search page.
	ErrDetailGone = errors.New("detail is gone (HTTP 404/410, or sent to the home page)")
	// ErrBotChallenge is returned when a host responds with a WAF or bot
	// challenge (HTTP 403, cf-mitigated: challenge, or an HTTP 200 bot-wall
	// page without valid job data). It is never treated as gone or transient
	// and fails the board closed.
	ErrBotChallenge = errors.New("bot challenge response")
)

// IsGoneStatus reports whether err indicates a closed detail page (HTTP 404 or
// HTTP 410 Gone).
func IsGoneStatus(err error) bool {
	if errors.Is(err, srcutil.ErrBoardNotFound) {
		return true
	}
	var se *egress.StatusError
	return errors.As(err, &se) && se.Code == http.StatusGone
}

// SentHome reports whether a detail request's final URL landed on host's home
// page ("", "/") or any of extraPrefixes (exact match or prefix followed by "/").
func SentHome(final *url.URL, host string, extraPrefixes ...string) bool {
	if final == nil || !strings.EqualFold(final.Hostname(), host) {
		return false
	}
	p := final.EscapedPath()
	if p == "" || p == "/" {
		return true
	}
	for _, pref := range extraPrefixes {
		if pref == "" {
			continue
		}
		trimmed := strings.TrimSuffix(pref, "/")
		if p == trimmed || strings.HasPrefix(p, trimmed+"/") {
			return true
		}
	}
	return false
}

// FetchDetail fetches one job detail page through d, paced by pace, tracking
// redirects via srcutil.NewTracker.
//
// HTTP 404, HTTP 410, and redirects to the host's home page (or extraGonePrefixes)
// return ErrDetailGone. HTTP 403, cf-mitigated: challenge, and HTTP 202 WAF
// challenges return ErrBotChallenge so the board fails closed.
func FetchDetail(ctx context.Context, d egress.Doer, pace *srcutil.Pacer, detailURL, host string, extraGonePrefixes ...string) ([]byte, *url.URL, error) {
	if pace != nil {
		if err := pace.Wait(ctx); err != nil {
			return nil, nil, err
		}
	}
	tr := srcutil.NewTracker(d)
	x, err := srcutil.GetExchange(ctx, tr, detailURL, nil, "text/html,application/xhtml+xml", MaxDetailBody, func(code int) bool {
		return code == http.StatusOK || code == http.StatusForbidden || code == http.StatusAccepted
	})
	if err != nil {
		if IsGoneStatus(err) {
			return nil, tr.Final(), ErrDetailGone
		}
		return nil, tr.Final(), err
	}
	cfChallenge := strings.Contains(strings.ToLower(x.Header.Get("Cf-Mitigated")), "challenge")
	switch x.Status {
	case http.StatusForbidden:
		if cfChallenge {
			return nil, tr.Final(), fmt.Errorf("%w (HTTP 403, cf-mitigated: challenge)", ErrBotChallenge)
		}
		return nil, tr.Final(), fmt.Errorf("%w (HTTP 403)", ErrBotChallenge)
	case http.StatusAccepted:
		if cfChallenge || x.Header.Get("X-Amzn-Waf-Action") != "" || page.LooksLikeBotWall(string(x.Body)) {
			return nil, tr.Final(), fmt.Errorf("%w (HTTP 202)", ErrBotChallenge)
		}
		return nil, tr.Final(), &egress.StatusError{Code: x.Status, Method: http.MethodGet, Host: host}
	}
	if cfChallenge {
		return nil, tr.Final(), fmt.Errorf("%w (cf-mitigated: challenge)", ErrBotChallenge)
	}
	if SentHome(tr.Final(), host, extraGonePrefixes...) {
		return nil, tr.Final(), ErrDetailGone
	}
	return x.Body, tr.Final(), nil
}

// CheckBotWall returns ErrBotChallenge when an HTTP 200 HTML page that yielded
// no valid job data looks like a bot-challenge or WAF interstitial.
func CheckBotWall(doc string) error {
	if page.LooksLikeBotWall(doc) {
		return fmt.Errorf("%w (HTTP 200 bot wall)", ErrBotChallenge)
	}
	return nil
}

// DetailOptions configures bounded detail fetching for sitemap-driven adapters.
type DetailOptions struct {
	Stored     func(b sources.Board) []posting.Posting
	Unusable   func(k posting.Key) bool
	DropListed func(p posting.Posting) bool
	Report     func(sources.Board, srcutil.DetailStats)
	Wait       func(ctx context.Context, d time.Duration) error
}

// DetailRunConfig parameterizes RunDetails for a sitemap-driven adapter.
type DetailRunConfig[T any] struct {
	Board         sources.Board
	Rows          []T
	MaxDetails    int
	Now           func() time.Time
	Opt           *DetailOptions
	ID            func(T) string
	Key           func(T) (posting.Key, error)
	ListedPosting func(T) posting.Posting
	Fetch         func(ctx context.Context, row T, key posting.Key, seen time.Time) (*posting.Posting, error)
	Gone          error
	GoneErr       func(gone, fetch int) error
	FetchErr      func(row T, err error) error
	TooManyErr    func(total, limit int) error
}

// RunDetails executes the standard bounded-detail loop (stored reuse, rolling
// refresh, DropListed pre-filtering, MaxDetails deferral, and srcutil.DetailStep).
func RunDetails[T any](ctx context.Context, cfg DetailRunConfig[T]) ([]posting.Posting, srcutil.DetailStats, error) {
	maxDetails := cfg.MaxDetails
	if maxDetails <= 0 {
		maxDetails = MaxDetails
	}
	nowFn := cfg.Now
	if nowFn == nil {
		nowFn = time.Now
	}
	seen := nowFn()
	stored := map[posting.Key]posting.Posting{}
	if cfg.Opt != nil && cfg.Opt.Stored != nil {
		for _, p := range cfg.Opt.Stored(cfg.Board) {
			stored[p.Key] = p
		}
	}
	keys := make([]posting.Key, len(cfg.Rows))
	plan := make([]srcutil.DetailRow, len(cfg.Rows))
	for i, r := range cfg.Rows {
		key, err := cfg.Key(r)
		if err != nil {
			return nil, srcutil.DetailStats{Listed: len(cfg.Rows)}, err
		}
		keys[i] = key
		_, ok := stored[key]
		plan[i] = srcutil.DetailRow{
			ID:       cfg.ID(r),
			Stored:   ok,
			Unusable: ok && cfg.Opt != nil && srcutil.Marked(cfg.Opt.Unusable, key),
		}
		if !ok && cfg.Opt != nil && cfg.Opt.DropListed != nil && cfg.ListedPosting != nil {
			plan[i].Drop = cfg.Opt.DropListed(cfg.ListedPosting(r))
		}
	}
	pl := srcutil.PlanDetails(plan, srcutil.Day(seen), maxDetails)
	if cfg.Opt == nil && pl.Deferred > 0 {
		total := pl.New + pl.Deferred
		if cfg.TooManyErr != nil {
			return nil, srcutil.DetailStats{Listed: len(cfg.Rows), Deferred: pl.Deferred, Prefiltered: pl.Prefiltered}, cfg.TooManyErr(total, maxDetails)
		}
		return nil, srcutil.DetailStats{Listed: len(cfg.Rows), Deferred: pl.Deferred, Prefiltered: pl.Prefiltered},
			fmt.Errorf("%w: the site lists %d jobs and each costs a detail request, over the %d limit",
				srcutil.ErrTooManyPostings, total, maxDetails)
	}
	gone := cfg.Gone
	if gone == nil {
		gone = ErrDetailGone
	}
	goneErr := cfg.GoneErr
	if goneErr == nil {
		goneErr = func(g, fetch int) error {
			return fmt.Errorf("%d of %d job pages are gone (HTTP 404/410, or sent to the home page); the site is not answering", g, fetch)
		}
	}
	var fetchErr func(i int, err error) error
	if cfg.FetchErr != nil {
		fetchErr = func(i int, err error) error { return cfg.FetchErr(cfg.Rows[i], err) }
	} else {
		fetchErr = func(i int, err error) error { return fmt.Errorf("job %s: %w", cfg.ID(cfg.Rows[i]), err) }
	}
	res, err := srcutil.DetailStep{
		Board:    cfg.Board,
		Rows:     len(cfg.Rows),
		Plan:     pl,
		CanDefer: cfg.Opt != nil,
		Fetch: func(ctx context.Context, i int) (*posting.Posting, error) {
			return cfg.Fetch(ctx, cfg.Rows[i], keys[i], seen)
		},
		Reuse: func(i int) posting.Posting {
			p := stored[keys[i]]
			p.SeenAt = seen
			return p
		},
		Gone:     gone,
		GoneErr:  goneErr,
		FetchErr: fetchErr,
	}.Run(ctx)
	st := res.Stats(len(cfg.Rows), pl.Deferred, pl.Prefiltered)
	if err != nil {
		return nil, st, err
	}
	return srcutil.Postings(res.Slots), st, nil
}
