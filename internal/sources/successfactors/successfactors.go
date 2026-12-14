// Package successfactors lists postings from an SAP SuccessFactors Career Site
// Builder (CSB) career site (e.g. seagatecareers.com) through unauthenticated
// GETs:
//
//	GET https://{host}/robots.txt
//	GET https://{host}/sitemap.xml
//	GET https://{host}/job/{slug}/{id}/
//
// The board token is the owner's slug for the company ("seagate") and Host is
// the site's own host ("seagatecareers.com"). Every outbound request goes
// through egress.Doer and stays on Host.
//
// robots.txt is checked for Vani/0.1 (+personal job-listing reader) before any
// sitemap or detail request. Unreadable robots.txt, disallowed /sitemap.xml or
// /job/, or Crawl-delay > 10s fails the board closed. Disallowed search
// endpoints such as /services/ are never requested.
//
// Detail pages are parsed from schema.org JobPosting JSON-LD when present, and
// fall back to SuccessFactors CSB labelled HTML fields (title, posting date,
// requisition id, description, and optional location/department) when JSON-LD is
// absent (as on Seagate). Same-host redirects to another job URL (such as
// /job/{city-title}/{id}/ -> /job/{...}/{req}-en_US/) are followed normally;
// HTTP 404, HTTP 410, and home/search-page redirects count as gone within
// srcutil.MaxGone. Bot-challenge responses fail the board closed.
package successfactors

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
	"github.com/bharathvbcr/Vani/internal/sources/htmltext"
	"github.com/bharathvbcr/Vani/internal/sources/sitemaputil"
	"github.com/bharathvbcr/Vani/internal/sources/srcutil"
)

// ErrBoardNotFound is returned when the site has no sitemap.
var ErrBoardNotFound = srcutil.ErrBoardNotFound

// ErrShape is returned when a sitemap or detail page does not match the
// expected SuccessFactors CSB structure.
var ErrShape = errors.New("successfactors: unexpected response")

// ErrBotChallenge is returned when the host answers with a bot challenge.
var ErrBotChallenge = sitemaputil.ErrBotChallenge

const (
	// MaxDetails bounds detail requests per board per run.
	MaxDetails = sitemaputil.MaxDetails
	paceEvery  = sitemaputil.PaceEvery
	paceBudget = sitemaputil.PaceBudget

	maxEntries  = sitemaputil.MaxEntries
	maxSitemaps = sitemaputil.MaxSitemaps
	maxLocLen   = sitemaputil.MaxLocLen
)

// jobPath matches SuccessFactors CSB job URLs:
// /job/{slug}/{id}/ or /{locale}/job/{slug}/{id}/ (with optional trailing slash).
var jobPath = regexp.MustCompile(`^/(?:([a-z]{2}(?:[-_][A-Za-z]{2})?)/)?job/([A-Za-z0-9%._~()!'*+,:@-]{1,1000})/([A-Za-z0-9_-]{1,64})/?$`)

// Stats counts what one List did.
type Stats = srcutil.DetailStats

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

// New returns the SAP SuccessFactors CSB source, sending requests through d.
func New(d egress.Doer) sources.Source {
	return &source{d: d, now: time.Now, wait: srcutil.Sleep}
}

// NewWith returns the SAP SuccessFactors CSB source with bounded detail reuse.
func NewWith(d egress.Doer, o Options) (sources.Source, error) {
	if o.Stored == nil {
		return nil, errors.New("successfactors: the bounded detail step needs the stored postings (Options.Stored)")
	}
	wait := o.Wait
	if wait == nil {
		wait = srcutil.Sleep
	}
	return &source{d: d, now: time.Now, wait: wait, opt: &o}, nil
}

func (*source) ATS() posting.ATS { return posting.SuccessFactors }

type row struct {
	id   string
	loc  string
	path string
	slug string
}

func (s *source) List(ctx context.Context, b sources.Board) ([]posting.Posting, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if err := srcutil.CheckBoard(b, posting.SuccessFactors); err != nil {
		return nil, err
	}
	if !sitemaputil.ValidToken(b.Token) {
		return nil, fmt.Errorf("successfactors %q: token must be a lower-case slug of letters, digits and '-', e.g. seagate", b.Token)
	}
	host := strings.ToLower(strings.TrimSpace(b.Host))
	if !sitemaputil.ValidHost(host) {
		return nil, fmt.Errorf("successfactors %q: host %q must be the site's lower-case host name, e.g. seagatecareers.com", b.Token, b.Host)
	}
	if len(b.SearchTerms()) > 0 || len(b.Filters) > 0 || b.Region != "" || b.MaxPostings != 0 ||
		b.URL != "" || b.LinkPattern != "" || b.NextPattern != "" || b.ScrollSteps != 0 ||
		b.WaitSelector != "" || b.Extract != nil {
		return nil, fmt.Errorf("successfactors %q: searches, filters, region, max_postings, url, link_pattern and page options do not apply", b.Token)
	}
	pace := &srcutil.Pacer{Every: paceEvery, Budget: paceBudget, Sleep: s.wait}
	pol, err := sitemaputil.CheckRobots(ctx, s.d, pace, host, "/sitemap.xml", "/job/")
	if err != nil {
		return nil, fmt.Errorf("successfactors %q: %w", b.Token, err)
	}
	locs, err := sitemaputil.FetchSitemap(ctx, s.d, pace, host, sitemaputil.FetchOptions{
		SitemapPath: "/sitemap.xml",
		AllowIndex:  true,
		MaxEntries:  maxEntries,
		MaxSitemaps: maxSitemaps,
		Policy:      pol,
		ShapeErr:    ErrShape,
		NotFoundMsg: "the site has no sitemap",
	})
	if err != nil {
		return nil, fmt.Errorf("successfactors %q: %w", b.Token, err)
	}
	rows, err := filterJobLocs(locs, host)
	if err != nil {
		return nil, fmt.Errorf("successfactors %q: %w", b.Token, err)
	}
	for _, r := range rows {
		if !pol.Allows(r.path) {
			return nil, fmt.Errorf("successfactors %q: robots.txt of %s disallows %s", b.Token, host, r.path)
		}
	}
	if err := srcutil.CheckCount(len(rows)); err != nil {
		return nil, fmt.Errorf("successfactors %q: %w", b.Token, err)
	}
	st := Stats{Listed: len(rows)}
	if s.opt != nil && s.opt.Report != nil {
		defer func() { s.opt.Report(b, st) }()
	}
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
		Key:        func(r row) (posting.Key, error) { return posting.SuccessFactorsKey(b.Token, r.id) },
		ListedPosting: func(r row) posting.Posting {
			return posting.Posting{
				ATS:     posting.SuccessFactors,
				Company: sitemaputil.BoardCompany(b, ""),
				Title:   sitemaputil.SlugText(r.slug),
			}
		},
		Fetch: func(ctx context.Context, r row, key posting.Key, seen time.Time) (*posting.Posting, error) {
			p, err := s.detail(ctx, pace, b, host, r, key, seen)
			return &p, err
		},
		Gone: sitemaputil.ErrDetailGone,
		GoneErr: func(gone, fetch int) error {
			return fmt.Errorf("%d of %d job pages are gone (HTTP 404/410, or sent to the home page); the site is not answering", gone, fetch)
		},
		FetchErr: func(r row, err error) error { return fmt.Errorf("job %s: %w", r.id, err) },
	})
	st = ds
	if err != nil {
		return nil, fmt.Errorf("successfactors %q: %w", b.Token, err)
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
		return row{}, false, fmt.Errorf("%w: sitemap entry %q is not a URL", ErrShape, sitemaputil.Trunc(loc))
	}
	if !strings.EqualFold(u.Hostname(), host) {
		return row{}, false, nil
	}
	ep := u.EscapedPath()
	m := jobPath.FindStringSubmatch(ep)
	if m == nil {
		return row{}, false, nil
	}
	slug, id := m[2], m[3]
	if !hasDigit(id) || strings.Trim(slug, ".") == "" {
		return row{}, false, nil
	}
	if len(loc) > maxLocLen || u.Scheme != "https" || u.User != nil || u.Port() != "" || u.Fragment != "" {
		return row{}, false, fmt.Errorf("%w: job page %q is not a valid https URL on %s", ErrShape, sitemaputil.Trunc(loc), host)
	}
	canon := "https://" + host + ep
	return row{id: id, loc: canon, path: ep, slug: slug}, true, nil
}

func hasDigit(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] >= '0' && s[i] <= '9' {
			return true
		}
	}
	return false
}

func (s *source) detail(ctx context.Context, pace *srcutil.Pacer, b sources.Board, host string, r row, key posting.Key, seen time.Time) (posting.Posting, error) {
	body, _, err := sitemaputil.FetchDetail(ctx, s.d, pace, r.loc, host, "/search")
	if err != nil {
		return posting.Posting{}, err
	}
	doc := string(body)
	if jp, ok := sitemaputil.ExtractJSONLD(doc); ok {
		return jp.ToPosting(posting.SuccessFactors, b, key, r.loc, r.id, seen, ErrShape)
	}
	return parseLabelledHTML(doc, b, r, key, seen)
}

func parseLabelledHTML(doc string, b sources.Board, r row, key posting.Key, seen time.Time) (posting.Posting, error) {
	f := sitemaputil.ExtractHTMLFields(doc, nil)
	if f.Title == "" {
		if berr := sitemaputil.CheckBotWall(doc); berr != nil {
			return posting.Posting{}, berr
		}
		return posting.Posting{}, fmt.Errorf("%w: the page has no JobPosting or job title for job %s", ErrShape, r.id)
	}
	desc := f.Description
	if desc == "" {
		if berr := sitemaputil.CheckBotWall(doc); berr != nil {
			return posting.Posting{}, berr
		}
		desc = htmltext.MainText(doc, srcutil.MaxDescription)
	}
	if desc == "" {
		return posting.Posting{}, fmt.Errorf("%w: the page has no job description for job %s", ErrShape, r.id)
	}
	if err := srcutil.CheckURL("url", r.loc); err != nil {
		return posting.Posting{}, err
	}
	postedAt, _ := sitemaputil.ParseFlexibleDate(f.DatePosted)
	return posting.Posting{
		Key:         key,
		ATS:         posting.SuccessFactors,
		Company:     sitemaputil.BoardCompany(b, f.Company),
		Title:       f.Title,
		Location:    f.Location,
		Department:  f.Department,
		URL:         r.loc,
		PostedAt:    postedAt,
		Description: desc,
		SeenAt:      seen,
	}, nil
}
