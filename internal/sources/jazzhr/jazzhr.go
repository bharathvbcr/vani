// Package jazzhr lists postings from a JazzHR careers site
// ({token}.applytojob.com) through unauthenticated GETs, verified live on
// 2026-12-11 (brightvisiontechnologies.applytojob.com):
//
//	GET https://{token}.applytojob.com/apply
//	GET https://{token}.applytojob.com/apply/{id}/{slug}
//
// The board token is the site's subdomain label (e.g. "brightvisiontechnologies"),
// validated by srcutil.CheckTenant so requests never leave {token}.applytojob.com.
//
// robots.txt is checked via page.RobotsAllowsPaths for /apply and /apply/ before
// any listing or detail request; unreadable robots.txt, Crawl-delay > 10s, or
// disallowed paths fail the board closed.
//
// The /apply listing page is HTML containing links to each job's detail page
// (/apply/{id}/{slug}) with the title in the anchor text. Each detail page
// carries a <script type="application/ld+json"> JobPosting block with title,
// description (HTML), datePosted, employmentType, jobLocation (single Place or
// array), jobLocationType, hiringOrganization, and optional baseSalary.
//
// A closed job answers HTTP 410 Gone (observed live on
// brightvisiontechnologies.applytojob.com), HTTP 404 Not Found, or redirects
// back to /apply or /. Those count as "gone" and are bounded by srcutil.MaxGone.
// Detail volume is bounded by srcutil.PlanDetails (MaxDetails per board per run),
// reusing stored postings and prefiltering new rows via DropListed.
package jazzhr

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"

	"github.com/bharathvbcr/Vani/internal/egress"
	"github.com/bharathvbcr/Vani/internal/posting"
	"github.com/bharathvbcr/Vani/internal/sources"
	"github.com/bharathvbcr/Vani/internal/sources/htmltext"
	"github.com/bharathvbcr/Vani/internal/sources/jsonld"
	"github.com/bharathvbcr/Vani/internal/sources/page"
	"github.com/bharathvbcr/Vani/internal/sources/srcutil"
)

// ErrBoardNotFound is returned when the site answers 404 for /apply.
var ErrBoardNotFound = srcutil.ErrBoardNotFound

// ErrShape is a page whose layout is not the one this source knows.
var ErrShape = errors.New("jazzhr: unexpected response")

const (
	hostSuffix = ".applytojob.com"

	// MaxDetails bounds detail requests per board per run.
	MaxDetails = 150
	paceEvery  = 2 * time.Second
	paceBudget = 10 * time.Minute

	maxListBody   = 8 << 20
	maxDetailBody = 2 << 20
	maxRows       = 5000
	maxPlaces     = 50
)

var (
	// anchorRE matches an <a href="...">title</a> linking to a JazzHR job page.
	anchorRE = regexp.MustCompile(`(?is)<a\s[^>]{0,400}href=["']([^"']{1,1000})["'][^>]{0,200}>(.{0,1000}?)</a>`)
	// jobPathRE matches /apply/{id}/{slug} where id is alphanumeric.
	jobPathRE = regexp.MustCompile(`^/apply/([A-Za-z0-9]{4,32})/([A-Za-z0-9%._~()!'*+,-]{1,500})/?$`)
	stripTag  = regexp.MustCompile(`<[^>]*>`)

	errDetailGone = errors.New("detail is gone (HTTP 404/410, or sent back to /apply)")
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

// New returns the JazzHR source, sending requests through d.
func New(d egress.Doer) sources.Source {
	return &source{d: d, now: time.Now, wait: srcutil.Sleep}
}

// NewWith returns the JazzHR source with bounded detail reuse.
func NewWith(d egress.Doer, o Options) (sources.Source, error) {
	if o.Stored == nil {
		return nil, errors.New("jazzhr: the bounded detail step needs the stored postings (Options.Stored)")
	}
	wait := o.Wait
	if wait == nil {
		wait = srcutil.Sleep
	}
	return &source{d: d, now: time.Now, wait: wait, opt: &o}, nil
}

func (*source) ATS() posting.ATS { return posting.JazzHR }

type row struct {
	id    string
	loc   string
	title string
}

func (s *source) List(ctx context.Context, b sources.Board) ([]posting.Posting, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if err := srcutil.CheckTenant(b, posting.JazzHR); err != nil {
		return nil, err
	}
	if len(b.SearchTerms()) > 0 || len(b.Filters) > 0 || b.Region != "" || b.MaxPostings != 0 ||
		b.URL != "" || b.LinkPattern != "" || b.Host != "" {
		return nil, fmt.Errorf("jazzhr %q: searches, filters, region, max_postings, url, link_pattern and host do not apply", b.Token)
	}
	host := b.Token + hostSuffix
	pace := &srcutil.Pacer{Every: paceEvery, Budget: paceBudget, Sleep: s.wait}
	if err := pace.Wait(ctx); err != nil {
		return nil, err
	}
	paths := []string{"/apply", "/apply/"}
	allowed, err := page.RobotsAllowsPaths(ctx, s.d, host, paths...)
	if err != nil {
		return nil, fmt.Errorf("jazzhr %q: %w", b.Token, err)
	}
	for i, p := range paths {
		if !allowed[i] {
			return nil, fmt.Errorf("jazzhr %q: robots.txt of %s disallows %s", b.Token, host, p)
		}
	}
	if err := pace.Wait(ctx); err != nil {
		return nil, err
	}
	tr := srcutil.NewTracker(s.d)
	listURL := "https://" + host + "/apply"
	body, err := srcutil.GetBodyLimit(ctx, tr, listURL, "text/html,application/xhtml+xml", maxListBody)
	if err != nil {
		return nil, fmt.Errorf("jazzhr %q: %w", b.Token, err)
	}
	if final := tr.Final(); final != nil && !strings.EqualFold(final.Hostname(), host) {
		return nil, fmt.Errorf("jazzhr %q: %w: the list redirected to %s", b.Token, srcutil.ErrBoardNotFound, final.Hostname())
	}
	rows, err := parseList(string(body), host)
	if err != nil {
		return nil, fmt.Errorf("jazzhr %q: %w", b.Token, err)
	}
	if err := srcutil.CheckCount(len(rows)); err != nil {
		return nil, fmt.Errorf("jazzhr %q: %w", b.Token, err)
	}
	st := Stats{Listed: len(rows)}
	if s.opt != nil && s.opt.Report != nil {
		defer func() { s.opt.Report(b, st) }()
	}
	out, err := s.details(ctx, pace, b, host, rows, &st)
	if err != nil {
		return nil, fmt.Errorf("jazzhr %q: %w", b.Token, err)
	}
	return out, nil
}

// parseList extracts unique job rows from the JazzHR /apply HTML page.
func parseList(doc, host string) ([]row, error) {
	if strings.TrimSpace(doc) == "" {
		return nil, fmt.Errorf("%w: empty listing page", ErrShape)
	}
	matches := anchorRE.FindAllStringSubmatch(doc, -1)
	var rows []row
	seen := map[string]bool{}
	for _, m := range matches {
		href := strings.TrimSpace(html.UnescapeString(m[1]))
		u, err := url.Parse(href)
		if err != nil {
			continue
		}
		if u.IsAbs() {
			if (u.Scheme != "https" && u.Scheme != "http") || !strings.EqualFold(u.Hostname(), host) || u.User != nil {
				continue
			}
		} else if u.Host != "" {
			continue
		}
		pm := jobPathRE.FindStringSubmatch(u.EscapedPath())
		if pm == nil || strings.Trim(pm[2], ".") == "" {
			continue
		}
		id := pm[1]
		if seen[id] {
			continue
		}
		seen[id] = true
		if len(rows) >= maxRows {
			return nil, fmt.Errorf("%w: the list has more than %d rows", ErrShape, maxRows)
		}
		title := line(stripTag.ReplaceAllString(m[2], " "))
		loc := "https://" + host + "/apply/" + id + "/" + pm[2]
		rows = append(rows, row{id: id, loc: loc, title: title})
	}
	if len(rows) == 0 && !looksLikeJazzHRBoard(doc) {
		return nil, fmt.Errorf("%w: the page does not look like a JazzHR board", ErrShape)
	}
	return rows, nil
}

// looksLikeJazzHRBoard distinguishes a legitimate JazzHR board with 0 open
// roles from an error/maintenance/parked page.
func looksLikeJazzHRBoard(doc string) bool {
	return strings.Contains(doc, "resumator") ||
		strings.Contains(doc, "jobs-list") ||
		strings.Contains(doc, "applytojob.com") ||
		strings.Contains(doc, "job-board-list")
}

func (s *source) details(ctx context.Context, pace *srcutil.Pacer, b sources.Board, host string, rows []row, st *Stats) ([]posting.Posting, error) {
	seen := s.now()
	stored := map[posting.Key]posting.Posting{}
	if s.opt != nil {
		for _, p := range s.opt.Stored(b) {
			stored[p.Key] = p
		}
	}
	keys := make([]posting.Key, len(rows))
	plan := make([]srcutil.DetailRow, len(rows))
	for i, r := range rows {
		key, err := posting.JazzHRKey(b.Token, r.id)
		if err != nil {
			return nil, err
		}
		keys[i] = key
		_, ok := stored[key]
		plan[i] = srcutil.DetailRow{ID: r.id, Stored: ok, Unusable: ok && s.opt != nil && srcutil.Marked(s.opt.Unusable, key)}
		if !ok && s.opt != nil && s.opt.DropListed != nil && r.title != "" {
			plan[i].Drop = s.opt.DropListed(posting.Posting{
				ATS:     posting.JazzHR,
				Company: boardCompany(b, ""),
				Title:   r.title,
			})
		}
	}
	pl := srcutil.PlanDetails(plan, srcutil.Day(seen), MaxDetails)
	if s.opt == nil && pl.Deferred > 0 {
		return nil, fmt.Errorf("%w: the site lists %d jobs and each costs a detail request, over the %d limit",
			srcutil.ErrTooManyPostings, pl.New+pl.Deferred, MaxDetails)
	}
	st.Deferred, st.Prefiltered = pl.Deferred, pl.Prefiltered
	res, err := srcutil.DetailStep{
		Board: b, Rows: len(rows), Plan: pl, CanDefer: s.opt != nil,
		Fetch: func(ctx context.Context, i int) (*posting.Posting, error) {
			p, err := s.detail(ctx, pace, b, host, rows[i], keys[i], seen)
			return &p, err
		},
		Reuse: func(i int) posting.Posting {
			p := stored[keys[i]]
			p.SeenAt = seen
			return p
		},
		Gone: errDetailGone,
		GoneErr: func(gone, fetch int) error {
			return fmt.Errorf("%d of %d job pages are gone (HTTP 404/410, or sent back to /apply); the site is not answering", gone, fetch)
		},
		FetchErr: func(i int, err error) error { return fmt.Errorf("job %s: %w", rows[i].id, err) },
	}.Run(ctx)
	st.Gone, st.Reused, st.Fetched, st.Refreshed, st.Unanswered = res.Gone, res.Reused, res.Fetched, res.Refreshed, res.Unanswered
	if err != nil {
		return nil, err
	}
	return srcutil.Postings(res.Slots), nil
}

func (s *source) detail(ctx context.Context, pace *srcutil.Pacer, b sources.Board, host string, r row, key posting.Key, seen time.Time) (posting.Posting, error) {
	if err := pace.Wait(ctx); err != nil {
		return posting.Posting{}, err
	}
	tr := srcutil.NewTracker(s.d)
	body, err := srcutil.GetBodyLimit(ctx, tr, r.loc, "text/html,application/xhtml+xml", maxDetailBody)
	if err != nil {
		if isGoneStatus(err) {
			return posting.Posting{}, errDetailGone
		}
		return posting.Posting{}, err
	}
	if sentBackToList(tr.Final(), host) {
		return posting.Posting{}, errDetailGone
	}
	jp, ok, err := findJobPosting(string(body))
	if !ok {
		if err != nil {
			return posting.Posting{}, srcutil.MarkBadRow(fmt.Errorf("%w: job %s: invalid JobPosting JSON-LD: %v", ErrShape, r.id, err))
		}
		return posting.Posting{}, fmt.Errorf("%w: the page has no JobPosting for job %s", ErrShape, r.id)
	}
	return jp.toPosting(b, r, key, seen)
}

func isGoneStatus(err error) bool {
	if errors.Is(err, srcutil.ErrBoardNotFound) {
		return true
	}
	var se *egress.StatusError
	return errors.As(err, &se) && se.Code == http.StatusGone
}

func sentBackToList(final *url.URL, host string) bool {
	if final == nil || !strings.EqualFold(final.Hostname(), host) {
		return false
	}
	p := strings.TrimRight(final.EscapedPath(), "/")
	return p == "" || p == "/apply"
}

type jobPosting struct {
	Type               jsonld.StringList `json:"@type"`
	Title              string            `json:"title"`
	Description        string            `json:"description"`
	DatePosted         string            `json:"datePosted"`
	EmploymentType     jsonld.StringList `json:"employmentType"`
	JobLocationType    string            `json:"jobLocationType"`
	HiringOrganization struct {
		Name string `json:"name"`
	} `json:"hiringOrganization"`
	JobLocation jsonld.PlaceList `json:"jobLocation"`
	BaseSalary  json.RawMessage  `json:"baseSalary"`
}

func findJobPosting(doc string) (jobPosting, bool, error) {
	var firstErr error
	for _, block := range jsonld.Blocks(doc) {
		cands, err := jsonld.JobPostingCandidates(block)
		if err != nil {
			if firstErr == nil {
				firstErr = err
			}
			continue
		}
		for _, raw := range cands {
			var jp jobPosting
			if err := json.Unmarshal(raw, &jp); err != nil {
				if firstErr == nil {
					firstErr = err
				}
				continue
			}
			return jp, true, nil
		}
	}
	return jobPosting{}, false, firstErr
}

func (jp jobPosting) toPosting(b sources.Board, r row, key posting.Key, seen time.Time) (posting.Posting, error) {
	title := line(jp.Title)
	if title == "" {
		title = r.title
	}
	if title == "" {
		return posting.Posting{}, fmt.Errorf("%w: job %s has an empty title", ErrShape, r.id)
	}
	if err := srcutil.CheckURL("url", r.loc); err != nil {
		return posting.Posting{}, err
	}
	postedAt, err := jsonld.ParseDate(strings.TrimSpace(jp.DatePosted))
	if err != nil {
		return posting.Posting{}, srcutil.MarkBadRow(fmt.Errorf("%w: job %s: %v", ErrShape, r.id, err))
	}
	loc := jsonld.Locations(jp.JobLocation, maxPlaces)
	remote := strings.EqualFold(strings.TrimSpace(jp.JobLocationType), "TELECOMMUTE")
	if remote && loc == "" {
		loc = "Remote"
	}
	flags := make([]string, 0, len(jp.EmploymentType)+1)
	for _, e := range jp.EmploymentType {
		flags = append(flags, srcutil.EmploymentType(e))
	}
	if remote {
		flags = append(flags, "remote")
	}
	lead, room := srcutil.Lead(jsonld.PayLine(jp.BaseSalary), srcutil.RoleLine(flags...))
	desc := lead + htmltext.Text(jp.Description, room)
	return posting.Posting{
		Key:         key,
		ATS:         posting.JazzHR,
		Company:     boardCompany(b, jp.HiringOrganization.Name),
		Title:       title,
		Location:    loc,
		Remote:      remote,
		URL:         r.loc,
		PostedAt:    postedAt,
		Description: desc,
		SeenAt:      seen,
	}, nil
}

func line(s string) string { return htmltext.Plain(srcutil.Title(s), srcutil.MaxTitle) }

func boardCompany(b sources.Board, pageName string) string {
	if c := strings.TrimSpace(b.Company); c != "" {
		return c
	}
	if c := line(pageName); c != "" {
		return c
	}
	return b.Token
}
