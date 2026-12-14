// Package sitemap lists postings from any career site that publishes a public
// XML sitemap (<urlset> or 1-level <sitemapindex>) and public HTML job detail
// pages carrying schema.org JobPosting JSON-LD or labelled HTML fields:
//
//	GET https://{host}/robots.txt
//	GET https://{host}/sitemap.xml        (or custom same-host URL)
//	GET https://{host}/{matched-job-path}
//
// The board names a lower-case slug Token, the site's Host, a Go regexp
// LinkPattern that selects job URLs from the sitemap, an optional same-host
// https sitemap URL (defaulting to https://{host}/sitemap.xml), and optional
// Extract rules for sites without JSON-LD.
//
// Every outbound request goes through egress.Doer and stays on Host.
// robots.txt is enforced for Vani/0.1 (+personal job-listing reader) before
// any sitemap, child sitemap, or detail request; unreadable robots.txt,
// disallowed paths, or Crawl-delay > 10s fails the board closed.
//
// Detail volume is bounded to MaxDetails (150) per board per run via
// srcutil.DetailStep, reusing stored postings, prefiltering via DropListed,
// treating HTTP 404/410 and home-page redirects as gone within srcutil.MaxGone,
// and failing closed on bot-challenge responses.
package sitemap

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"path"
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
// expected structure.
var ErrShape = errors.New("sitemap: unexpected response")

// ErrBotChallenge is returned when the host answers with a bot challenge.
var ErrBotChallenge = sitemaputil.ErrBotChallenge

const (
	// MaxDetails bounds detail requests per board per run.
	MaxDetails = sitemaputil.MaxDetails
	paceEvery  = sitemaputil.PaceEvery
	paceBudget = sitemaputil.PaceBudget

	maxEntries    = sitemaputil.MaxEntries
	maxSitemaps   = sitemaputil.MaxSitemaps
	maxLocLen     = sitemaputil.MaxLocLen
	maxPatternLen = 512
)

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

// New returns the generic Sitemap source, sending requests through d.
func New(d egress.Doer) sources.Source {
	return &source{d: d, now: time.Now, wait: srcutil.Sleep}
}

// NewWith returns the generic Sitemap source with bounded detail reuse.
func NewWith(d egress.Doer, o Options) (sources.Source, error) {
	if o.Stored == nil {
		return nil, errors.New("sitemap: the bounded detail step needs the stored postings (Options.Stored)")
	}
	wait := o.Wait
	if wait == nil {
		wait = srcutil.Sleep
	}
	return &source{d: d, now: time.Now, wait: wait, opt: &o}, nil
}

func (*source) ATS() posting.ATS { return posting.Sitemap }

// ParseSitemapURL validates an optional custom sitemap URL for a sitemap board
// on host and returns its request path (including query if any). Empty rawURL
// defaults to "/sitemap.xml".
func ParseSitemapURL(rawURL, host string) (string, error) {
	rawURL = strings.TrimSpace(rawURL)
	if rawURL == "" {
		return "/sitemap.xml", nil
	}
	u, err := url.Parse(rawURL)
	if err != nil || u.Scheme != "https" || u.User != nil || u.Port() != "" || u.Fragment != "" ||
		!strings.EqualFold(u.Hostname(), strings.ToLower(strings.TrimSpace(host))) || len(rawURL) > maxLocLen {
		return "", fmt.Errorf("sitemap url %q must be an https URL on host %q", sitemaputil.Trunc(rawURL), host)
	}
	p := u.EscapedPath()
	if p == "" {
		p = "/sitemap.xml"
	}
	if u.RawQuery != "" {
		p += "?" + u.RawQuery
	}
	return p, nil
}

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
	if err := srcutil.CheckBoard(b, posting.Sitemap); err != nil {
		return nil, err
	}
	if !sitemaputil.ValidToken(b.Token) {
		return nil, fmt.Errorf("sitemap %q: token must be a lower-case slug of letters, digits and '-', e.g. servicenow", b.Token)
	}
	host := strings.ToLower(strings.TrimSpace(b.Host))
	if !sitemaputil.ValidHost(host) {
		return nil, fmt.Errorf("sitemap %q: host %q must be the site's lower-case host name, e.g. careers.servicenow.com", b.Token, b.Host)
	}
	if b.LinkPattern == "" || len(b.LinkPattern) > maxPatternLen {
		return nil, fmt.Errorf("sitemap %q: link_pattern must be 1..%d bytes", b.Token, maxPatternLen)
	}
	pat, err := regexp.Compile(b.LinkPattern)
	if err != nil {
		return nil, fmt.Errorf("sitemap %q: invalid link_pattern: %v", b.Token, err)
	}
	sitemapPath, err := ParseSitemapURL(b.URL, host)
	if err != nil {
		return nil, fmt.Errorf("sitemap %q: %w", b.Token, err)
	}
	if len(b.SearchTerms()) > 0 || len(b.Filters) > 0 || b.Region != "" || b.MaxPostings != 0 ||
		b.NextPattern != "" || b.ScrollSteps != 0 || b.WaitSelector != "" {
		return nil, fmt.Errorf("sitemap %q: searches, filters, region, max_postings, next_pattern, scroll_steps and wait_selector do not apply", b.Token)
	}

	pace := &srcutil.Pacer{Every: paceEvery, Budget: paceBudget, Sleep: s.wait}
	robotsCheckPath := sitemapPath
	if q := strings.IndexByte(robotsCheckPath, '?'); q >= 0 {
		robotsCheckPath = robotsCheckPath[:q]
	}
	pol, err := sitemaputil.CheckRobots(ctx, s.d, pace, host, robotsCheckPath)
	if err != nil {
		return nil, fmt.Errorf("sitemap %q: %w", b.Token, err)
	}
	locs, err := sitemaputil.FetchSitemap(ctx, s.d, pace, host, sitemaputil.FetchOptions{
		SitemapPath: sitemapPath,
		AllowIndex:  true,
		MaxEntries:  maxEntries,
		MaxSitemaps: maxSitemaps,
		Policy:      pol,
		ShapeErr:    ErrShape,
		NotFoundMsg: "the site has no sitemap",
	})
	if err != nil {
		return nil, fmt.Errorf("sitemap %q: %w", b.Token, err)
	}
	rows, err := filterJobLocs(locs, host, pat)
	if err != nil {
		return nil, fmt.Errorf("sitemap %q: %w", b.Token, err)
	}
	for _, r := range rows {
		if !pol.Allows(r.path) {
			return nil, fmt.Errorf("sitemap %q: robots.txt of %s disallows %s", b.Token, host, r.path)
		}
	}
	if err := srcutil.CheckCount(len(rows)); err != nil {
		return nil, fmt.Errorf("sitemap %q: %w", b.Token, err)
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
		Key:        func(r row) (posting.Key, error) { return posting.SitemapKey(b.Token, r.loc) },
		ListedPosting: func(r row) posting.Posting {
			return posting.Posting{
				ATS:     posting.Sitemap,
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
		return nil, fmt.Errorf("sitemap %q: %w", b.Token, err)
	}
	return out, nil
}

func filterJobLocs(locs []string, host string, pat *regexp.Regexp) ([]row, error) {
	var rows []row
	seen := map[string]bool{}
	for _, loc := range locs {
		if loc == "" {
			continue
		}
		u, err := url.Parse(loc)
		if err != nil {
			return nil, fmt.Errorf("%w: sitemap entry %q is not a URL", ErrShape, sitemaputil.Trunc(loc))
		}
		if !strings.EqualFold(u.Hostname(), host) {
			continue
		}
		ep := u.EscapedPath()
		if ep == "" {
			ep = "/"
		}
		canon := "https://" + host + ep
		if u.RawQuery != "" {
			canon += "?" + u.RawQuery
		}
		if !pat.MatchString(ep) && !pat.MatchString(canon) {
			continue
		}
		if len(loc) > maxLocLen || u.Scheme != "https" || u.User != nil || u.Port() != "" || u.Fragment != "" {
			return nil, fmt.Errorf("%w: matched job URL %q is not a valid https URL on %s", ErrShape, sitemaputil.Trunc(loc), host)
		}
		normKey, err := posting.CanonicalURL(canon)
		if err != nil {
			return nil, fmt.Errorf("%w: matched job URL %q: %v", ErrShape, sitemaputil.Trunc(loc), err)
		}
		if seen[normKey] {
			continue
		}
		seen[normKey] = true
		slug := pathSlug(ep)
		rows = append(rows, row{id: slug, loc: canon, path: ep, slug: slug})
	}
	return rows, nil
}

// pathSlug picks the most descriptive non-numeric trailing segment of p for
// pre-detail title estimation and error messages.
func pathSlug(p string) string {
	trimmed := strings.Trim(p, "/")
	if trimmed == "" {
		return "job"
	}
	segs := strings.Split(trimmed, "/")
	for i := len(segs) - 1; i >= 0; i-- {
		s := segs[i]
		if s == "" || s == "job" || s == "jobs" {
			continue
		}
		if !allDigits(s) {
			return s
		}
	}
	return path.Base(trimmed)
}

func allDigits(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

func (s *source) detail(ctx context.Context, pace *srcutil.Pacer, b sources.Board, host string, r row, key posting.Key, seen time.Time) (posting.Posting, error) {
	body, _, err := sitemaputil.FetchDetail(ctx, s.d, pace, r.loc, host)
	if err != nil {
		return posting.Posting{}, err
	}
	doc := string(body)
	if jp, ok := sitemaputil.ExtractJSONLD(doc); ok {
		return jp.ToPosting(posting.Sitemap, b, key, r.loc, r.id, seen, ErrShape)
	}
	return parseHTMLDetail(doc, b, r, key, seen)
}

func parseHTMLDetail(doc string, b sources.Board, r row, key posting.Key, seen time.Time) (posting.Posting, error) {
	f := sitemaputil.ExtractHTMLFields(doc, b.Extract)
	if f.Title == "" {
		if berr := sitemaputil.CheckBotWall(doc); berr != nil {
			return posting.Posting{}, berr
		}
		return posting.Posting{}, fmt.Errorf("%w: the page has no JobPosting or job title for %s", ErrShape, r.loc)
	}
	desc := f.Description
	if desc == "" {
		if berr := sitemaputil.CheckBotWall(doc); berr != nil {
			return posting.Posting{}, berr
		}
		desc = htmltext.MainText(doc, srcutil.MaxDescription)
	}
	if desc == "" {
		return posting.Posting{}, fmt.Errorf("%w: the page has no job description for %s", ErrShape, r.loc)
	}
	if err := srcutil.CheckURL("url", r.loc); err != nil {
		return posting.Posting{}, err
	}
	postedAt, _ := sitemaputil.ParseFlexibleDate(f.DatePosted)
	return posting.Posting{
		Key:         key,
		ATS:         posting.Sitemap,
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
