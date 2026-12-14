// Package icims lists postings from a classic iCIMS careers portal
// ({token}.icims.com) through unauthenticated GETs, verified live on
// 2026-12-11 (careers-simventions.icims.com, careers-lmi.icims.com):
//
//	GET https://{token}.icims.com/sitemap.xml
//	GET https://{token}.icims.com/jobs/{id}/{slug}/job?in_iframe=1
//
// The board token is the portal's subdomain label (e.g. "careers-simventions",
// "careers-lmi"), validated by srcutil.CheckTenant so requests never leave
// {token}.icims.com.
//
// robots.txt is checked via page.RobotsAllowsPaths for /sitemap.xml and /jobs/
// before any listing or detail request; unreadable robots.txt, Crawl-delay > 10s,
// or disallowed paths fail the board closed.
//
// The sitemap is a standard <urlset> (or bounded <sitemapindex> of up to
// maxSitemaps child sitemaps) whose job entries match
// https://{host}/jobs/{id}/{slug}/job. Each job page is fetched with
// ?in_iframe=1 (44 KB vs >100 KB for the outer shell) and carries one
// <script type="application/ld+json"> JobPosting block.
//
// A closed job answers HTTP 410 Gone (observed live on job 1650 at
// careers-simventions.icims.com), HTTP 404 Not Found, or redirects to the
// portal's search/home page. Those count as "gone" and are bounded by
// srcutil.MaxGone. Detail volume is bounded by srcutil.PlanDetails (MaxDetails
// per board per run), reusing stored postings and prefiltering new rows via
// DropListed.
package icims

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"strings"
	"time"

	"github.com/bharathvbcr/Vani/internal/egress"
	"github.com/bharathvbcr/Vani/internal/posting"
	"github.com/bharathvbcr/Vani/internal/sources"
	"github.com/bharathvbcr/Vani/internal/sources/sitemaputil"
	"github.com/bharathvbcr/Vani/internal/sources/srcutil"
)

// ErrBoardNotFound is returned when the portal has no sitemap.
var ErrBoardNotFound = srcutil.ErrBoardNotFound

// ErrShape is a response whose layout is not the one this source knows.
var ErrShape = errors.New("icims: unexpected response")

const (
	hostSuffix = ".icims.com"

	// MaxDetails bounds detail requests per board per run.
	MaxDetails = sitemaputil.MaxDetails
	paceEvery  = sitemaputil.PaceEvery
	paceBudget = sitemaputil.PaceBudget

	maxSitemapBody = sitemaputil.MaxSitemapBody
	maxDetailBody  = sitemaputil.MaxDetailBody
	maxEntries     = sitemaputil.MaxEntries
	maxSitemaps    = sitemaputil.MaxSitemaps
	maxLocLen      = sitemaputil.MaxLocLen
	maxPlaces      = sitemaputil.MaxPlaces
)

var (
	// jobPath matches /jobs/{id}/{slug}/job (slug may be percent-encoded UTF-8).
	jobPath = regexp.MustCompile(`^/jobs/([0-9]{1,20})/([A-Za-z0-9%._~()!'*+,-]{1,1000})/job/?$`)

	errDetailGone = sitemaputil.ErrDetailGone
)

// Stats counts what one List did.
type Stats struct {
	Listed      int `json:"listed"`
	Reused      int `json:"reused"`
	Fetched     int `json:"fetched"`
	Refreshed   int `json:"refreshed,omitempty"`
	Prefiltered int `json:"prefiltered,omitempty"`
	Deferred    int `json:"deferred,omitempty"`
	Gone        int `json:"gone,omitempty"`
	Unanswered  int `json:"unanswered,omitempty"`
}

// Options turn on the bounded detail step (NewWith).
type Options struct {
	Stored     func(b sources.Board) []posting.Posting
	Unusable   func(k posting.Key) bool
	DropListed func(p posting.Posting) bool
	Report     func(sources.Board, Stats)
	Wait       func(ctx context.Context, d time.Duration) error
}

type source struct {
	d    egress.Doer
	now  func() time.Time
	wait func(ctx context.Context, d time.Duration) error
	opt  *Options
}

// New returns the classic iCIMS source, sending requests through d.
func New(d egress.Doer) sources.Source {
	return &source{d: d, now: time.Now, wait: srcutil.Sleep}
}

// NewWith returns the classic iCIMS source with bounded detail reuse.
func NewWith(d egress.Doer, o Options) (sources.Source, error) {
	if o.Stored == nil {
		return nil, errors.New("icims: the bounded detail step needs the stored postings (Options.Stored)")
	}
	wait := o.Wait
	if wait == nil {
		wait = srcutil.Sleep
	}
	return &source{d: d, now: time.Now, wait: wait, opt: &o}, nil
}

func (*source) ATS() posting.ATS { return posting.ICIMS }

type row struct {
	id   string
	loc  string // canonical https://{host}/jobs/{id}/{slug}/job
	slug string
}

func (s *source) List(ctx context.Context, b sources.Board) ([]posting.Posting, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if err := srcutil.CheckTenant(b, posting.ICIMS); err != nil {
		return nil, err
	}
	if len(b.SearchTerms()) > 0 || len(b.Filters) > 0 || b.Region != "" || b.MaxPostings != 0 ||
		b.URL != "" || b.LinkPattern != "" || b.Host != "" {
		return nil, fmt.Errorf("icims %q: searches, filters, region, max_postings, url, link_pattern and host do not apply", b.Token)
	}
	host := b.Token + hostSuffix
	pace := &srcutil.Pacer{Every: paceEvery, Budget: paceBudget, Sleep: s.wait}
	pol, err := sitemaputil.CheckRobots(ctx, s.d, pace, host, "/sitemap.xml", "/jobs/")
	if err != nil {
		return nil, fmt.Errorf("icims %q: %w", b.Token, err)
	}
	locs, err := sitemaputil.FetchSitemap(ctx, s.d, pace, host, sitemaputil.FetchOptions{
		SitemapPath: "/sitemap.xml",
		AllowIndex:  true,
		MaxEntries:  maxEntries,
		MaxSitemaps: maxSitemaps,
		Policy:      pol,
		ShapeErr:    ErrShape,
		NotFoundMsg: "the portal has no sitemap",
	})
	if err != nil {
		return nil, fmt.Errorf("icims %q: %w", b.Token, err)
	}
	rows, err := filterJobLocs(locs, host)
	if err != nil {
		return nil, fmt.Errorf("icims %q: %w", b.Token, err)
	}
	if err := srcutil.CheckCount(len(rows)); err != nil {
		return nil, fmt.Errorf("icims %q: %w", b.Token, err)
	}
	st := Stats{Listed: len(rows)}
	if s.opt != nil && s.opt.Report != nil {
		defer func() { s.opt.Report(b, st) }()
	}
	out, err := s.details(ctx, pace, b, host, rows, &st)
	if err != nil {
		return nil, fmt.Errorf("icims %q: %w", b.Token, err)
	}
	return out, nil
}

func filterJobLocs(locs []string, host string) ([]row, error) {
	var rows []row
	seen := map[string]bool{}
	for _, loc := range locs {
		r, isJob, err := parseJobLoc(loc, host)
		if err != nil {
			return nil, err
		}
		if !isJob || seen[r.id] {
			continue
		}
		seen[r.id] = true
		rows = append(rows, r)
	}
	return rows, nil
}

func parseJobLoc(loc, host string) (row, bool, error) {
	if loc == "" {
		return row{}, false, nil
	}
	u, err := url.Parse(loc)
	if err != nil {
		return row{}, false, fmt.Errorf("%w: sitemap entry %q is not a URL", ErrShape, trunc(loc))
	}
	if !strings.EqualFold(u.Hostname(), host) || !strings.HasPrefix(u.Path, "/jobs/") {
		return row{}, false, nil
	}
	if u.Path == "/jobs/search" || strings.HasPrefix(u.Path, "/jobs/search/") {
		return row{}, false, nil
	}
	m := jobPath.FindStringSubmatch(u.EscapedPath())
	if m == nil {
		return row{}, false, nil
	}
	if len(loc) > maxLocLen || u.Scheme != "https" || u.User != nil || u.Port() != "" || u.Fragment != "" ||
		strings.Trim(m[2], ".") == "" {
		return row{}, false, fmt.Errorf("%w: job page %q is not https://%s/jobs/{id}/{slug}/job", ErrShape, trunc(loc), host)
	}
	canon := "https://" + host + "/jobs/" + m[1] + "/" + m[2] + "/job"
	return row{id: m[1], loc: canon, slug: m[2]}, true, nil
}

func (s *source) details(ctx context.Context, pace *srcutil.Pacer, b sources.Board, host string, rows []row, st *Stats) ([]posting.Posting, error) {
	var dopt *sitemaputil.DetailOptions
	if s.opt != nil {
		dopt = &sitemaputil.DetailOptions{
			Stored:     s.opt.Stored,
			Unusable:   s.opt.Unusable,
			DropListed: s.opt.DropListed,
		}
	}
	out, ds, err := sitemaputil.RunDetails(ctx, sitemaputil.DetailRunConfig[row]{
		Board:      b,
		Rows:       rows,
		MaxDetails: MaxDetails,
		Now:        s.now,
		Opt:        dopt,
		ID:         func(r row) string { return r.id },
		Key:        func(r row) (posting.Key, error) { return posting.ICIMSKey(b.Token, r.id) },
		ListedPosting: func(r row) posting.Posting {
			return posting.Posting{
				ATS:     posting.ICIMS,
				Company: boardCompany(b, ""),
				Title:   slugText(r.slug),
			}
		},
		Fetch: func(ctx context.Context, r row, key posting.Key, seen time.Time) (*posting.Posting, error) {
			p, err := s.detail(ctx, pace, b, host, r, key, seen)
			return &p, err
		},
		Gone: errDetailGone,
		GoneErr: func(gone, fetch int) error {
			return fmt.Errorf("%d of %d job pages are gone (HTTP 404/410, or sent to search/home); the portal is not answering", gone, fetch)
		},
		FetchErr: func(r row, err error) error { return fmt.Errorf("job %s: %w", r.id, err) },
		TooManyErr: func(total, limit int) error {
			return fmt.Errorf("%w: the portal lists %d jobs and each costs a detail request, over the %d limit",
				srcutil.ErrTooManyPostings, total, limit)
		},
	})
	st.Deferred, st.Prefiltered = ds.Deferred, ds.Prefiltered
	st.Gone, st.Reused, st.Fetched, st.Refreshed, st.Unanswered = ds.Gone, ds.Reused, ds.Fetched, ds.Refreshed, ds.Unanswered
	if err != nil {
		return nil, err
	}
	return out, nil
}

func (s *source) detail(ctx context.Context, pace *srcutil.Pacer, b sources.Board, host string, r row, key posting.Key, seen time.Time) (posting.Posting, error) {
	detailURL := r.loc + "?in_iframe=1"
	body, _, err := sitemaputil.FetchDetail(ctx, s.d, pace, detailURL, host, "/jobs/search")
	if err != nil {
		return posting.Posting{}, err
	}
	jp, ok := sitemaputil.ExtractJSONLD(string(body))
	if !ok {
		if berr := sitemaputil.CheckBotWall(string(body)); berr != nil {
			return posting.Posting{}, berr
		}
		return posting.Posting{}, fmt.Errorf("%w: the page has no JobPosting for job %s", ErrShape, r.id)
	}
	return jp.ToPosting(posting.ICIMS, b, key, r.loc, r.id, seen, ErrShape)
}

func boardCompany(b sources.Board, pageName string) string {
	return sitemaputil.BoardCompany(b, pageName)
}

func slugText(seg string) string { return sitemaputil.SlugText(seg) }

func trunc(s string) string { return sitemaputil.Trunc(s) }
