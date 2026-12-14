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
	"bytes"
	"context"
	"encoding/json"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"
	"unicode"

	"github.com/bharathvbcr/Vani/internal/egress"
	"github.com/bharathvbcr/Vani/internal/posting"
	"github.com/bharathvbcr/Vani/internal/sources"
	"github.com/bharathvbcr/Vani/internal/sources/htmltext"
	"github.com/bharathvbcr/Vani/internal/sources/jsonld"
	"github.com/bharathvbcr/Vani/internal/sources/page"
	"github.com/bharathvbcr/Vani/internal/sources/srcutil"
)

// ErrBoardNotFound is returned when the portal has no sitemap.
var ErrBoardNotFound = srcutil.ErrBoardNotFound

// ErrShape is a response whose layout is not the one this source knows.
var ErrShape = errors.New("icims: unexpected response")

const (
	hostSuffix = ".icims.com"

	// MaxDetails bounds detail requests per board per run.
	MaxDetails = 150
	paceEvery  = 2 * time.Second
	paceBudget = 10 * time.Minute

	maxSitemapBody = 16 << 20
	maxDetailBody  = 2 << 20
	maxEntries     = 50000
	maxSitemaps    = 20
	maxLocLen      = 2048
	maxPlaces      = 50
)

var (
	// jobPath matches /jobs/{id}/{slug}/job (slug may be percent-encoded UTF-8).
	jobPath = regexp.MustCompile(`^/jobs/([0-9]{1,20})/([A-Za-z0-9%._~()!'*+,-]{1,1000})/job/?$`)
	// jobIDPath is a path that names a job id, whether or not it is jobPath.
	jobIDPath = regexp.MustCompile(`^/jobs/[0-9]+(/|$)`)

	errDetailGone = errors.New("detail is gone (HTTP 404/410, or sent to search/home page)")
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
	Bad         int `json:"bad,omitempty"`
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
	if err := pace.Wait(ctx); err != nil {
		return nil, err
	}
	paths := []string{"/sitemap.xml", "/jobs/"}
	allowed, err := page.RobotsAllowsPaths(ctx, s.d, host, paths...)
	if err != nil {
		return nil, fmt.Errorf("icims %q: %w", b.Token, err)
	}
	for i, p := range paths {
		if !allowed[i] {
			return nil, fmt.Errorf("icims %q: robots.txt of %s disallows %s", b.Token, host, p)
		}
	}
	rows, err := s.fetchSitemap(ctx, pace, host)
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

func (s *source) fetchSitemap(ctx context.Context, pace *srcutil.Pacer, host string) ([]row, error) {
	if err := pace.Wait(ctx); err != nil {
		return nil, err
	}
	raw, err := srcutil.GetBodyLimit(ctx, s.d, "https://"+host+"/sitemap.xml", "application/xml, text/xml", maxSitemapBody)
	if err != nil {
		if errors.Is(err, ErrBoardNotFound) {
			return nil, fmt.Errorf("%w (the portal has no sitemap)", err)
		}
		return nil, err
	}
	rows, childSitemaps, err := parseSitemap(raw, host)
	if err != nil {
		return nil, err
	}
	if len(childSitemaps) == 0 {
		if len(rows) == 0 {
			return nil, fmt.Errorf("%w: the sitemap lists no job page on %s", ErrShape, host)
		}
		return rows, nil
	}
	if len(childSitemaps) > maxSitemaps {
		return nil, fmt.Errorf("%w: sitemapindex lists %d child sitemaps, over the %d limit", ErrShape, len(childSitemaps), maxSitemaps)
	}
	seen := map[string]bool{}
	var all []row
	for _, sm := range childSitemaps {
		if err := pace.Wait(ctx); err != nil {
			return nil, err
		}
		childRaw, err := srcutil.GetBodyLimit(ctx, s.d, sm, "application/xml, text/xml", maxSitemapBody)
		if err != nil {
			return nil, err
		}
		childRows, nested, err := parseSitemap(childRaw, host)
		if err != nil {
			return nil, err
		}
		if len(nested) > 0 {
			return nil, fmt.Errorf("%w: nested sitemapindex is not supported", ErrShape)
		}
		for _, r := range childRows {
			if !seen[r.id] {
				seen[r.id] = true
				all = append(all, r)
			}
		}
	}
	if len(all) == 0 {
		return nil, fmt.Errorf("%w: the sitemap lists no job page on %s", ErrShape, host)
	}
	return all, nil
}

func parseSitemap(raw []byte, host string) ([]row, []string, error) {
	dec := xml.NewDecoder(bytes.NewReader(raw))
	var root string
	for {
		tok, err := dec.Token()
		if err == io.EOF {
			return nil, nil, fmt.Errorf("%w: empty sitemap", ErrShape)
		}
		if err != nil {
			return nil, nil, fmt.Errorf("%w: %v", ErrShape, err)
		}
		if se, ok := tok.(xml.StartElement); ok {
			root = se.Name.Local
			break
		}
	}
	switch root {
	case "urlset":
		rows, err := parseURLSet(raw, host)
		return rows, nil, err
	case "sitemapindex":
		children, err := parseSitemapIndex(raw, host)
		return nil, children, err
	default:
		return nil, nil, fmt.Errorf("%w: sitemap root is <%s>, want <urlset> or <sitemapindex>", ErrShape, root)
	}
}

func parseSitemapIndex(raw []byte, host string) ([]string, error) {
	var idx struct {
		Sitemaps []struct {
			Loc string `xml:"loc"`
		} `xml:"sitemap"`
	}
	if err := xml.Unmarshal(raw, &idx); err != nil {
		return nil, fmt.Errorf("%w: %v", ErrShape, err)
	}
	if len(idx.Sitemaps) == 0 {
		return nil, fmt.Errorf("%w: empty sitemapindex", ErrShape)
	}
	if len(idx.Sitemaps) > maxSitemaps {
		return nil, fmt.Errorf("%w: sitemapindex has %d sitemaps, over %d", ErrShape, len(idx.Sitemaps), maxSitemaps)
	}
	var out []string
	seen := map[string]bool{}
	for _, sm := range idx.Sitemaps {
		loc := strings.TrimSpace(sm.Loc)
		u, err := url.Parse(loc)
		if err != nil || u.Scheme != "https" || u.User != nil || u.Port() != "" || !strings.EqualFold(u.Hostname(), host) || len(loc) > maxLocLen {
			return nil, fmt.Errorf("%w: child sitemap %q is not an https URL on %s", ErrShape, trunc(loc), host)
		}
		canon := "https://" + host + u.EscapedPath()
		if u.RawQuery != "" {
			canon += "?" + u.RawQuery
		}
		if !seen[canon] {
			seen[canon] = true
			out = append(out, canon)
		}
	}
	return out, nil
}

func parseURLSet(raw []byte, host string) ([]row, error) {
	dec := xml.NewDecoder(bytes.NewReader(raw))
	var rows []row
	seen := map[string]bool{}
	entries := 0
	for {
		tok, err := dec.Token()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, fmt.Errorf("%w: %v", ErrShape, err)
		}
		se, ok := tok.(xml.StartElement)
		if !ok || se.Name.Local != "url" {
			continue
		}
		entries++
		if entries > maxEntries {
			return nil, fmt.Errorf("%w: sitemap exceeds %d entries", ErrShape, maxEntries)
		}
		var entry struct {
			Loc string `xml:"loc"`
		}
		if err := dec.DecodeElement(&entry, &se); err != nil {
			return nil, fmt.Errorf("%w: %v", ErrShape, err)
		}
		r, isJob, err := parseJobLoc(strings.TrimSpace(entry.Loc), host)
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
	if m == nil && !jobIDPath.MatchString(u.EscapedPath()) {
		// A portal page under /jobs/ (login, intro, a candidate page) is not a
		// job page. A /jobs/{digits}/... path that is not one is the job URL
		// form drifting, which must not quietly drop the job.
		return row{}, false, nil
	}
	if m == nil || len(loc) > maxLocLen || u.Scheme != "https" || u.User != nil || u.Port() != "" || u.Fragment != "" ||
		strings.Trim(m[2], ".") == "" {
		return row{}, false, fmt.Errorf("%w: job page %q is not https://%s/jobs/{id}/{slug}/job", ErrShape, trunc(loc), host)
	}
	canon := "https://" + host + "/jobs/" + m[1] + "/" + m[2] + "/job"
	return row{id: m[1], loc: canon, slug: m[2]}, true, nil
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
		key, err := posting.ICIMSKey(b.Token, r.id)
		if err != nil {
			return nil, err
		}
		keys[i] = key
		_, ok := stored[key]
		plan[i] = srcutil.DetailRow{ID: r.id, Stored: ok, Unusable: ok && s.opt != nil && srcutil.Marked(s.opt.Unusable, key)}
		if !ok && s.opt != nil && s.opt.DropListed != nil {
			plan[i].Drop = s.opt.DropListed(posting.Posting{
				ATS:     posting.ICIMS,
				Company: boardCompany(b, ""),
				Title:   slugText(r.slug),
			})
		}
	}
	pl := srcutil.PlanDetails(plan, srcutil.Day(seen), MaxDetails)
	if s.opt == nil && pl.Deferred > 0 {
		return nil, fmt.Errorf("%w: the portal lists %d jobs and each costs a detail request, over the %d limit",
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
			return fmt.Errorf("%d of %d job pages are gone (HTTP 404/410, or sent to search/home); the portal is not answering", gone, fetch)
		},
		FetchErr: func(i int, err error) error { return fmt.Errorf("job %s: %w", rows[i].id, err) },
	}.Run(ctx)
	st.Gone, st.Reused, st.Fetched, st.Refreshed, st.Unanswered, st.Bad = res.Gone, res.Reused, res.Fetched, res.Refreshed, res.Unanswered, res.Bad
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
	detailURL := r.loc + "?in_iframe=1"
	body, err := srcutil.GetBodyLimit(ctx, tr, detailURL, "text/html,application/xhtml+xml", maxDetailBody)
	if err != nil {
		if isGoneStatus(err) {
			return posting.Posting{}, errDetailGone
		}
		return posting.Posting{}, err
	}
	if sentToSearchOrHome(tr.Final(), host) {
		return posting.Posting{}, errDetailGone
	}
	if final := tr.Final(); final != nil && !sameAddress(final, host, r.id) {
		err := fmt.Errorf("%w: the page for job %s came from %s%s, not its own address", ErrShape, r.id, final.Hostname(), final.EscapedPath())
		if sameAddress(final, host, "") {
			// Sent to another job of this portal (a merged or reposted
			// requisition): this row's fault, skipped within the bound.
			return posting.Posting{}, srcutil.MarkBadRow(err)
		}
		return posting.Posting{}, err
	}
	jp, ok := findJobPosting(string(body))
	if !ok {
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

func sentToSearchOrHome(final *url.URL, host string) bool {
	if final == nil || !strings.EqualFold(final.Hostname(), host) {
		return false
	}
	p := final.EscapedPath()
	return p == "" || p == "/" || p == "/jobs/search" || strings.HasPrefix(p, "/jobs/search/")
}

// sameAddress reports whether final is job id's page on host; an empty id
// matches any job page on host.
func sameAddress(final *url.URL, host, id string) bool {
	if final == nil || !strings.EqualFold(final.Hostname(), host) || final.Scheme != "https" || final.Port() != "" {
		return false
	}
	m := jobPath.FindStringSubmatch(final.EscapedPath())
	return m != nil && (id == "" || m[1] == id)
}

type jobPosting struct {
	Type                 jsonld.StringList `json:"@type"`
	Title                string            `json:"title"`
	Description          string            `json:"description"`
	DatePosted           string            `json:"datePosted"`
	EmploymentType       jsonld.StringList `json:"employmentType"`
	JobLocationType      string            `json:"jobLocationType"`
	OccupationalCategory string            `json:"occupationalCategory"`
	HiringOrganization   struct {
		Name string `json:"name"`
	} `json:"hiringOrganization"`
	JobLocation jsonld.PlaceList `json:"jobLocation"`
	BaseSalary  json.RawMessage  `json:"baseSalary"`
}

func findJobPosting(doc string) (jobPosting, bool) {
	for _, block := range jsonld.Blocks(doc) {
		var jp jobPosting
		if err := jsonld.Decode(block, &jp); err != nil {
			continue
		}
		if jsonld.IsJobPosting(jp.Type) {
			return jp, true
		}
	}
	return jobPosting{}, false
}

func (jp jobPosting) toPosting(b sources.Board, r row, key posting.Key, seen time.Time) (posting.Posting, error) {
	title := line(jp.Title)
	if title == "" {
		return posting.Posting{}, srcutil.MarkBadRow(fmt.Errorf("%w: job %s has an empty title", ErrShape, r.id))
	}
	if err := srcutil.CheckURL("url", r.loc); err != nil {
		return posting.Posting{}, srcutil.MarkBadRow(err)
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
	dept := line(jp.OccupationalCategory)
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
		ATS:         posting.ICIMS,
		Company:     boardCompany(b, jp.HiringOrganization.Name),
		Title:       title,
		Location:    loc,
		Remote:      remote,
		Department:  dept,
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

func slugText(seg string) string {
	if dec, err := url.PathUnescape(seg); err == nil {
		seg = dec
	}
	words := strings.FieldsFunc(seg, func(r rune) bool { return r == '-' || r == '_' || unicode.IsSpace(r) })
	for i, w := range words {
		rs := []rune(w)
		rs[0] = unicode.ToUpper(rs[0])
		words[i] = string(rs)
	}
	return line(strings.Join(words, " "))
}

func trunc(s string) string {
	if len(s) > 120 {
		return s[:120] + "..."
	}
	return s
}
