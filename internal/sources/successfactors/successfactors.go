// Package successfactors lists postings from SAP SuccessFactors career sites
// across two portal modes behind one sources.Source implementation:
//
//  1. Career Site Builder (CSB) custom domains (e.g. seagatecareers.com):
//     GET https://{host}/robots.txt
//     GET https://{host}/sitemap.xml
//     GET https://{host}/job/{slug}/{id}/
//
//  2. Vendor-hosted Recruiting Management (RCM) portals (*.successfactors.com,
//     *.successfactors.eu, *.sapsf.com, *.sapsf.eu):
//     GET https://{host}/robots.txt
//     GET https://{host}/career?company={token}&career_ns=job_listing_summary&navBarLevel=JOB_SEARCH
//     GET https://{host}/career?career_ns=job_listing&company={token}&career_job_req_id={id}
//
// In both modes, Host is required and no request ever leaves Host. In CSB mode
// Token is the owner's lower-case slug (e.g. "seagate"); in RCM mode Token is
// the portal's ?company= parameter (e.g. "AcmeCorp").
//
// robots.txt is read before every listing and detail fetch via
// page.ReadRobotsPolicy (backing page.RobotsAllows). Disallowed paths such as
// /services/ are never requested. All network traffic goes through egress.Doer
// with per-host pacing (srcutil.Pacer) and response size caps matching
// internal/sources/talentbrew.
//
// Detail volume is bounded with srcutil.PlanDetails and srcutil.DetailStep:
// closed-posting 404 or home-page redirect responses are bounded by
// srcutil.MaxGone, and unexpected HTML layouts fail loudly with ErrShape.
package successfactors

import (
	"bytes"
	"context"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"net/url"
	"regexp"
	"strings"
	"time"
	"unicode"

	"github.com/bharathvbcr/Vani/internal/egress"
	"github.com/bharathvbcr/Vani/internal/posting"
	"github.com/bharathvbcr/Vani/internal/sources"
	"github.com/bharathvbcr/Vani/internal/sources/htmltext"
	"github.com/bharathvbcr/Vani/internal/sources/page"
	"github.com/bharathvbcr/Vani/internal/sources/srcutil"
)

// ErrBoardNotFound is returned when the site has no sitemap (CSB) or the
// hosted RCM portal answers 404.
var ErrBoardNotFound = srcutil.ErrBoardNotFound

const (
	// MaxDetails is the most detail requests one board spends in one run.
	MaxDetails = 150

	// paceEvery spaces a board's requests, matching talentbrew.
	paceEvery = 2 * time.Second
	// paceBudget bounds a board's waiting: MaxDetails requests and listing,
	// with room.
	paceBudget = 10 * time.Minute

	// maxSitemapBody caps the CSB sitemap response body.
	maxSitemapBody = 16 << 20
	// maxEntries is the sitemap protocol entry limit.
	maxEntries = 50000
	// maxDetailBody caps one job detail or RCM listing HTML page.
	maxDetailBody = 2 << 20

	// maxLocLen bounds one sitemap <loc> or listing href.
	maxLocLen = 2048
	// maxPlaces bounds the places joined into a location.
	maxPlaces = 50
	// maxRCMPages caps pagination fetches on a hosted RCM portal.
	maxRCMPages = 50
)

var (
	// ErrShape is a response whose layout is not one this source knows.
	ErrShape = errors.New("successfactors: unexpected response")

	// csbTokenRE is the owner's slug for a CSB custom-domain board.
	csbTokenRE = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,62}$`)
	// rcmCompanyRE is the ?company= identifier for a vendor-hosted RCM portal.
	rcmCompanyRE = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$`)
	// hostRE is a lower-case bare host name of two or more labels: no IP
	// literal, no port, no userinfo.
	hostRE = regexp.MustCompile(`^([a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?\.)+[a-z][a-z0-9-]{0,61}[a-z0-9]$`)
	// csbJobPath matches a CSB job URL path: /job/{slug}/{id}/ (trailing slash
	// optional). The id segment must contain at least one ASCII digit (checked
	// alongside the pattern) so generic non-job paths do not match.
	csbJobPath = regexp.MustCompile(`^/job/([A-Za-z0-9%._~-]{1,1000})/([A-Za-z0-9._-]{1,64})/?$`)
)

// errDetailGone is a job page answering 404, or redirecting to the site's home
// page, under a listing that named it: the job closed after listing.
var errDetailGone = errors.New("detail is gone (HTTP 404, or sent to the home page)")

// IsVendorHost reports whether host is a vendor-hosted SAP SuccessFactors RCM
// portal host (*.successfactors.com, *.successfactors.eu, *.sapsf.com, or
// *.sapsf.eu).
func IsVendorHost(host string) bool {
	return sources.SuccessFactorsVendorHost(host)
}

// ValidCSBToken reports whether token is a valid lower-case slug for a CSB
// custom-domain board.
func ValidCSBToken(token string) bool {
	return csbTokenRE.MatchString(token)
}

// ValidCompanyToken reports whether token is a valid ?company= identifier for
// a vendor-hosted RCM board.
func ValidCompanyToken(token string) bool {
	return rcmCompanyRE.MatchString(token) && !strings.Contains(token, "..")
}

// Stats counts what one List did. Every listed job is counted once, in Reused,
// Fetched, Refreshed, Prefiltered, Deferred, Gone, Unanswered or Bad.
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
	// Stored returns the postings an earlier run stored for b: every record
	// under b.KeyPrefix(), whatever its status. Required.
	Stored func(b sources.Board) []posting.Posting
	// Unusable reports a stored posting whose text must not be reused.
	Unusable func(k posting.Key) bool
	// DropListed reports whether the engine drops a posting before triage from
	// what a listed row says (no description). Nil drops nothing.
	DropListed func(p posting.Posting) bool
	// Report, when set, receives each listed board's counts, once, whether the
	// board then succeeded or failed on a detail.
	Report func(sources.Board, Stats)
	// Wait spaces a board's requests (srcutil.Pacer.Sleep); nil is srcutil.Sleep.
	Wait func(ctx context.Context, d time.Duration) error
}

type source struct {
	d    egress.Doer
	now  func() time.Time
	wait func(ctx context.Context, d time.Duration) error
	opt  *Options
}

// New returns the SAP SuccessFactors source, sending requests through d. Every
// listed job costs a detail request, and a board needing more than MaxDetails
// fails.
func New(d egress.Doer) sources.Source {
	return &source{d: d, now: time.Now, wait: srcutil.Sleep}
}

// NewWith returns the source with the bounded detail step: stored postings are
// reused (a share of them re-read each run), new jobs DropListed rejects are
// never fetched, and at most MaxDetails detail requests go out per board per
// run.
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

// row is one job listed by either a CSB sitemap or a hosted RCM listing page.
type row struct {
	id       string
	loc      string
	slug     string // CSB URL slug segment, if any
	title    string // RCM listing title, if any
	location string // RCM listing location, if any
}

func (s *source) List(ctx context.Context, b sources.Board) ([]posting.Posting, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if err := srcutil.CheckBoard(b, posting.SuccessFactors); err != nil {
		return nil, err
	}
	host := strings.ToLower(strings.TrimSpace(b.Host))
	if !hostRE.MatchString(host) {
		return nil, fmt.Errorf("successfactors %q: host %q must be the site's lower-case host name, e.g. seagatecareers.com or career4.successfactors.com", b.Token, b.Host)
	}
	isRCM := IsVendorHost(host)
	if isRCM {
		if !ValidCompanyToken(b.Token) {
			return nil, fmt.Errorf("successfactors %q: hosted RCM token must be the company parameter (letters, digits, '.', '_' and '-'), e.g. AcmeCorp", b.Token)
		}
	} else {
		if !ValidCSBToken(b.Token) {
			return nil, fmt.Errorf("successfactors %q: CSB token must be a lower-case slug of letters, digits and '-', e.g. seagate", b.Token)
		}
	}
	if len(b.SearchTerms()) > 0 || len(b.Filters) > 0 || b.Region != "" || b.MaxPostings != 0 || b.URL != "" || b.LinkPattern != "" {
		return nil, fmt.Errorf("successfactors %q: searches, filters, region, max_postings, url and link_pattern do not apply", b.Token)
	}
	pace := &srcutil.Pacer{Every: paceEvery, Budget: paceBudget, Sleep: s.wait}
	if isRCM {
		return s.listRCM(ctx, pace, b, host)
	}
	return s.listCSB(ctx, pace, b, host)
}

func (s *source) listCSB(ctx context.Context, pace *srcutil.Pacer, b sources.Board, host string) ([]posting.Posting, error) {
	policy, err := s.checkRobots(ctx, pace, host, "/sitemap.xml", "/job/")
	if err != nil {
		return nil, fmt.Errorf("successfactors %q: %w", b.Token, err)
	}
	if err := pace.Wait(ctx); err != nil {
		return nil, err
	}
	raw, err := srcutil.GetBodyLimit(ctx, s.d, "https://"+host+"/sitemap.xml", "application/xml, text/xml", maxSitemapBody)
	if err != nil {
		if errors.Is(err, ErrBoardNotFound) {
			err = fmt.Errorf("%w (the site has no sitemap)", err)
		}
		return nil, fmt.Errorf("successfactors %q: %w", b.Token, err)
	}
	rows, err := parseCSBSitemap(raw, host)
	if err != nil {
		return nil, fmt.Errorf("successfactors %q: %w", b.Token, err)
	}
	if err := srcutil.CheckCount(len(rows)); err != nil {
		return nil, fmt.Errorf("successfactors %q: %w", b.Token, err)
	}
	st := Stats{Listed: len(rows)}
	if s.opt != nil && s.opt.Report != nil {
		defer func() { s.opt.Report(b, st) }()
	}
	out, err := s.details(ctx, pace, policy, b, host, false, rows, &st)
	if err != nil {
		return nil, fmt.Errorf("successfactors %q: %w", b.Token, err)
	}
	return out, nil
}

func (s *source) listRCM(ctx context.Context, pace *srcutil.Pacer, b sources.Board, host string) ([]posting.Posting, error) {
	policy, err := s.checkRobots(ctx, pace, host, "/career")
	if err != nil {
		return nil, fmt.Errorf("successfactors %q: %w", b.Token, err)
	}
	startURL := "https://" + host + "/career?company=" + url.QueryEscape(b.Token) + "&career_ns=job_listing_summary&navBarLevel=JOB_SEARCH"
	var (
		rows    []row
		seenIDs = map[string]bool{}
		seenPG  = map[string]bool{}
		nextURL = startURL
	)
	for pageNum := 0; nextURL != "" && pageNum < maxRCMPages; pageNum++ {
		if seenPG[nextURL] {
			break
		}
		seenPG[nextURL] = true
		pu, perr := url.Parse(nextURL)
		if perr != nil || !strings.EqualFold(pu.Hostname(), host) {
			return nil, fmt.Errorf("successfactors %q: %w: listing link leaves host %s", b.Token, ErrShape, host)
		}
		reqPath := pu.EscapedPath()
		if reqPath == "" {
			reqPath = "/"
		}
		if strings.HasPrefix(strings.ToLower(reqPath), "/services/") || !policy.Allows(reqPath) {
			return nil, fmt.Errorf("successfactors %q: robots.txt of %s disallows %s", b.Token, host, reqPath)
		}
		if err := pace.Wait(ctx); err != nil {
			return nil, err
		}
		raw, err := srcutil.GetBodyLimit(ctx, s.d, nextURL, "text/html,application/xhtml+xml", maxDetailBody)
		if err != nil {
			return nil, fmt.Errorf("successfactors %q: %w", b.Token, err)
		}
		pageRows, next, err := parseRCMListing(string(raw), host, b.Token, pageNum == 0)
		if err != nil {
			return nil, fmt.Errorf("successfactors %q: %w", b.Token, err)
		}
		for _, r := range pageRows {
			if seenIDs[r.id] {
				continue
			}
			seenIDs[r.id] = true
			rows = append(rows, r)
		}
		if err := srcutil.CheckCount(len(rows)); err != nil {
			return nil, fmt.Errorf("successfactors %q: %w", b.Token, err)
		}
		nextURL = next
	}
	st := Stats{Listed: len(rows)}
	if s.opt != nil && s.opt.Report != nil {
		defer func() { s.opt.Report(b, st) }()
	}
	if len(rows) == 0 {
		return []posting.Posting{}, nil
	}
	out, err := s.details(ctx, pace, policy, b, host, true, rows, &st)
	if err != nil {
		return nil, fmt.Errorf("successfactors %q: %w", b.Token, err)
	}
	return out, nil
}

// checkRobots reads the host's robots.txt once via page.ReadRobotsPolicy
// (backing page.RobotsAllows), enforces Crawl-delay on pace, and refuses a
// board if any required path is disallowed or robots.txt cannot be read.
func (s *source) checkRobots(ctx context.Context, pace *srcutil.Pacer, host string, paths ...string) (page.RobotsPolicy, error) {
	if err := pace.Wait(ctx); err != nil {
		return page.RobotsPolicy{}, err
	}
	policy, err := page.ReadRobotsPolicy(ctx, s.d, host)
	if err != nil {
		return page.RobotsPolicy{}, err
	}
	for _, p := range paths {
		if !policy.Allows(p) {
			return page.RobotsPolicy{}, fmt.Errorf("robots.txt of %s disallows %s", host, p)
		}
	}
	pace.Every = policy.PaceInterval(paceEvery)
	return policy, nil
}

// parseCSBSitemap reads a CSB sitemap's /job/{slug}/{id}/ rows in sitemap
// order. Non-job pages and other hosts are skipped; gzip, sitemap index,
// malformed XML, >maxEntries, malformed /job/ URLs on host, duplicate ids with
// conflicting URLs, or zero jobs return ErrShape.
func parseCSBSitemap(raw []byte, host string) ([]row, error) {
	if len(raw) >= 2 && raw[0] == 0x1f && raw[1] == 0x8b {
		return nil, fmt.Errorf("%w: the sitemap is gzip-compressed, which this source does not read", ErrShape)
	}
	dec := xml.NewDecoder(bytes.NewReader(raw))
	var root xml.StartElement
	for {
		tok, err := dec.Token()
		if err != nil {
			return nil, fmt.Errorf("%w: sitemap: %v", ErrShape, err)
		}
		if se, ok := tok.(xml.StartElement); ok {
			root = se
			break
		}
	}
	switch root.Name.Local {
	case "urlset":
	case "sitemapindex":
		return nil, fmt.Errorf("%w: the sitemap is a sitemap index, which this source does not follow", ErrShape)
	default:
		return nil, fmt.Errorf("%w: the sitemap's root element is <%s>, not <urlset>", ErrShape, root.Name.Local)
	}
	var (
		rows    []row
		at      = map[string]int{}
		entries int
		closed  bool
	)
	for !closed {
		tok, err := dec.Token()
		if err != nil {
			return nil, fmt.Errorf("%w: sitemap: %v", ErrShape, err)
		}
		switch t := tok.(type) {
		case xml.StartElement:
			if t.Name.Local != "url" {
				if err := dec.Skip(); err != nil {
					return nil, fmt.Errorf("%w: sitemap: %v", ErrShape, err)
				}
				continue
			}
			var e struct {
				Loc string `xml:"loc"`
			}
			if err := dec.DecodeElement(&e, &t); err != nil {
				return nil, fmt.Errorf("%w: sitemap: %v", ErrShape, err)
			}
			if entries++; entries > maxEntries {
				return nil, fmt.Errorf("%w: the sitemap has more than %d entries", ErrShape, maxEntries)
			}
			r, isJob, err := csbJobRow(strings.TrimSpace(e.Loc), host)
			if err != nil {
				return nil, err
			}
			if !isJob {
				continue
			}
			if i, dup := at[r.id]; dup {
				if rows[i].loc != r.loc {
					return nil, fmt.Errorf("%w: job id %s is listed at two addresses, %s and %s", ErrShape, r.id, rows[i].loc, r.loc)
				}
				continue
			}
			at[r.id] = len(rows)
			rows = append(rows, r)
		case xml.EndElement:
			closed = true
		}
	}
	for {
		tok, err := dec.Token()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, fmt.Errorf("%w: sitemap: %v", ErrShape, err)
		}
		switch t := tok.(type) {
		case xml.Comment, xml.ProcInst:
		case xml.CharData:
			if len(bytes.TrimSpace(t)) > 0 {
				return nil, fmt.Errorf("%w: sitemap: text after the closing </urlset>", ErrShape)
			}
		default:
			return nil, fmt.Errorf("%w: sitemap: content after the closing </urlset>", ErrShape)
		}
	}
	if len(rows) == 0 {
		return nil, fmt.Errorf("%w: the sitemap lists no job page on %s", ErrShape, host)
	}
	return rows, nil
}

func hasASCII(s string, pred func(byte) bool) bool {
	for i := 0; i < len(s); i++ {
		if pred(s[i]) {
			return true
		}
	}
	return false
}

func isASCIIDigit(b byte) bool { return b >= '0' && b <= '9' }

// csbJobRow reads one <loc> from a CSB sitemap. Non-job pages and other hosts
// return isJob=false. A /job/ URL on host that does not match
// https://{host}/job/{slug}/{id}/ returns ErrShape.
func csbJobRow(loc, host string) (r row, isJob bool, err error) {
	u, perr := url.Parse(loc)
	if perr != nil {
		return row{}, false, fmt.Errorf("%w: sitemap entry %q is not a URL", ErrShape, trunc(loc))
	}
	if !strings.EqualFold(u.Hostname(), host) || !strings.HasPrefix(u.Path, "/job/") {
		return row{}, false, nil
	}
	m := csbJobPath.FindStringSubmatch(u.EscapedPath())
	if len(loc) > maxLocLen || u.Scheme != "https" || u.User != nil || u.Port() != "" || u.RawQuery != "" || u.Fragment != "" ||
		strings.Contains(loc, "?") || strings.Contains(loc, "#") || m == nil ||
		strings.Trim(m[1], ".") == "" || strings.Trim(m[2], ".") == "" || !hasASCII(m[2], isASCIIDigit) {
		return row{}, false, fmt.Errorf("%w: job page %q is not https://%s/job/{slug}/{id}/", ErrShape, trunc(loc), host)
	}
	return row{
		id:   m[2],
		loc:  "https://" + host + u.EscapedPath(),
		slug: m[1],
	}, true, nil
}

func trunc(s string) string {
	if len(s) > 120 {
		return s[:120] + "..."
	}
	return s
}

// slugText converts a URL path segment into display words.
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

// line sanitizes untrusted site text as one display line.
func line(s string) string { return htmltext.Plain(srcutil.Title(s), srcutil.MaxTitle) }

// boardCompany returns the company a board's postings carry.
func boardCompany(b sources.Board, pageName string) string {
	if c := strings.TrimSpace(b.Company); c != "" {
		return c
	}
	if c := line(pageName); c != "" {
		return c
	}
	return b.Token
}

func listedPosting(b sources.Board, r row) posting.Posting {
	title := line(r.title)
	if title == "" && r.slug != "" {
		title = slugText(r.slug)
	}
	return posting.Posting{
		ATS:      posting.SuccessFactors,
		Company:  boardCompany(b, ""),
		Title:    title,
		Location: line(r.location),
	}
}

func (s *source) details(ctx context.Context, pace *srcutil.Pacer, policy page.RobotsPolicy, b sources.Board, host string, isRCM bool, rows []row, st *Stats) ([]posting.Posting, error) {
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
		key, err := posting.SuccessFactorsKey(b.Token, r.id)
		if err != nil {
			return nil, err
		}
		keys[i] = key
		_, ok := stored[key]
		plan[i] = srcutil.DetailRow{ID: r.id, Stored: ok, Unusable: ok && s.opt != nil && srcutil.Marked(s.opt.Unusable, key)}
		if !ok && s.opt != nil && s.opt.DropListed != nil {
			plan[i].Drop = s.opt.DropListed(listedPosting(b, r))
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
			p, err := s.detail(ctx, pace, policy, b, host, isRCM, rows[i], keys[i], seen)
			return &p, err
		},
		Reuse: func(i int) posting.Posting {
			p := stored[keys[i]]
			p.SeenAt = seen
			return p
		},
		Gone: errDetailGone,
		GoneErr: func(gone, fetch int) error {
			return fmt.Errorf("%d of %d job pages are gone (HTTP 404, or sent to the home page); the site is not answering", gone, fetch)
		},
		FetchErr: func(i int, err error) error { return fmt.Errorf("job %s: %w", rows[i].id, err) },
	}.Run(ctx)
	st.Gone, st.Reused, st.Fetched, st.Refreshed, st.Unanswered, st.Bad = res.Gone, res.Reused, res.Fetched, res.Refreshed, res.Unanswered, res.Bad
	if err != nil {
		return nil, err
	}
	return srcutil.Postings(res.Slots), nil
}

func (s *source) detail(ctx context.Context, pace *srcutil.Pacer, policy page.RobotsPolicy, b sources.Board, host string, isRCM bool, r row, key posting.Key, seen time.Time) (posting.Posting, error) {
	du, perr := url.Parse(r.loc)
	if perr != nil || !strings.EqualFold(du.Hostname(), host) {
		return posting.Posting{}, fmt.Errorf("%w: detail URL %q leaves host %s", ErrShape, trunc(r.loc), host)
	}
	reqPath := du.EscapedPath()
	if reqPath == "" {
		reqPath = "/"
	}
	if strings.HasPrefix(strings.ToLower(reqPath), "/services/") || !policy.Allows(reqPath) {
		return posting.Posting{}, fmt.Errorf("robots.txt of %s disallows %s", host, reqPath)
	}
	if err := pace.Wait(ctx); err != nil {
		return posting.Posting{}, err
	}
	tr := srcutil.NewTracker(s.d)
	body, err := srcutil.GetBodyLimit(ctx, tr, r.loc, "text/html,application/xhtml+xml", maxDetailBody)
	if err != nil {
		if errors.Is(err, srcutil.ErrBoardNotFound) {
			return posting.Posting{}, errDetailGone
		}
		return posting.Posting{}, err
	}
	if final := tr.Final(); final != nil {
		if !strings.EqualFold(final.Hostname(), host) {
			return posting.Posting{}, fmt.Errorf("%w: detail redirected off host %s to %s", ErrShape, host, final.Hostname())
		}
		if sentHome(final, host) {
			return posting.Posting{}, errDetailGone
		}
	}
	return parseDetail(string(body), b, r, key, seen, isRCM)
}

func sentHome(final *url.URL, host string) bool {
	if final == nil || !strings.EqualFold(final.Hostname(), host) {
		return false
	}
	p := final.EscapedPath()
	return (p == "" || p == "/") && final.RawQuery == ""
}
