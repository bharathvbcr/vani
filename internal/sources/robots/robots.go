// Package robots is Vani's canonical RFC 9309 robots.txt parser, bounded
// run-scoped cache, Crawl-delay enforcer, Sitemap extractor, and
// redirect-checking egress.Doer middleware.
package robots

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/bharathvbcr/Vani/internal/egress"
	"github.com/bharathvbcr/Vani/internal/sources/srcutil"
)

const (
	// UserAgent is what every careers-page and discovery request carries.
	// One identity means the robots.txt group Lightpanda obeys for
	// Allow/Disallow is the group whose Crawl-delay Paced and CheckingDoer
	// honor. Lightpanda refuses any value containing "Mozilla".
	UserAgent = "Vani/0.1 (+personal job-listing reader)"
	// ProductAgent is UserAgent's lower-cased leading product token: the
	// robots.txt group Vani obeys.
	ProductAgent = "vani"
	// MaxRobotsBytes bounds a robots.txt body: RFC 9309's 500 KiB parsing
	// minimum, rounded up. A longer file is an error rather than read in part:
	// the cut could fall before the Crawl-delay or Disallow that mattered.
	MaxRobotsBytes = 512 << 10
	// DefaultTimeout bounds one robots.txt request, connection through body.
	DefaultTimeout = 10 * time.Second
	// MaxCrawlDelaySeconds is the upper bound on robots.txt Crawl-delay
	// (docs/LEGAL.md: a Crawl-delay above 10s fails the host closed).
	MaxCrawlDelaySeconds = 10.0
	// MaxDelayText is the longest Crawl-delay value parsed, and how much of a
	// malformed one an error quotes.
	MaxDelayText = 32

	maxSitemapURLLen = 2048
)

var (
	// ErrCrawlDelayTooLong is returned when robots.txt specifies a Crawl-delay
	// above the configured cap (10s).
	ErrCrawlDelayTooLong = errors.New("robots: Crawl-delay exceeds the per-host wait cap")
	// ErrTooLarge is returned when a robots.txt body exceeds MaxRobotsBytes.
	ErrTooLarge = errors.New("robots: robots.txt exceeds the size limit")
	// ErrDisallowed is returned when robots.txt disallows a requested path.
	ErrDisallowed = errors.New("robots: path disallowed by robots.txt")
	// ErrUnavailable is returned when robots.txt could not be fetched or parsed.
	ErrUnavailable = errors.New("robots: robots.txt could not be read")
)

// delayRE is the only Crawl-delay spelling accepted: decimal seconds.
var delayRE = regexp.MustCompile(`^(?:[0-9]+(?:\.[0-9]*)?|\.[0-9]+)$`)

// RawRule is one rule line of a robots.txt group: Key is "allow", "disallow",
// or "crawl-delay" (lower-cased), Val is the trimmed text after the colon with
// comments removed.
type RawRule struct {
	Key string
	Val string
}

// Groups holds the rule lines of the robots.txt groups that name one agent,
// those that name "*", and any raw Sitemap directives outside groups.
type Groups struct {
	Named    []RawRule
	Star     []RawRule
	SawNamed bool
	Sitemaps []string
}

// Applicable returns the rules that govern the agent: those of the groups
// naming it if any group does, else those of the "*" groups, each in file
// order.
func (g Groups) Applicable() []RawRule {
	if g.SawNamed {
		return g.Named
	}
	return g.Star
}

type compiledRule struct {
	allow bool
	raw   string
	re    *regexp.Regexp
}

// Policy is a parsed robots.txt policy for one agent.
type Policy struct {
	Fetched    bool
	applicable []RawRule
	rules      []compiledRule
	sitemaps   []string
}

// ParseGroups is the single RFC 9309 §2.2.1 group reader behind Allow/Disallow,
// Crawl-delay, and Sitemap extraction. A group is one or more user-agent lines
// followed by its rules; a user-agent line after a rule starts a new group. A
// group that names both agent and "*" adds its rules to both lists. Lines that
// are not "key: value", records outside groups (Sitemap), and unknown keys are
// skipped for group state and leave the current group as it was. agent is the
// lower-cased product token.
func ParseGroups(body []byte, agent string) Groups {
	body = bytes.TrimPrefix(body, []byte("\xef\xbb\xbf"))
	agent = strings.ToLower(agent)
	var g Groups
	inAgents := false                 // the previous directive was a user-agent line
	curNamed, curStar := false, false // the current group names agent / names "*"
	for line := range bytes.SplitSeq(body, []byte("\n")) {
		if i := bytes.IndexByte(line, '#'); i >= 0 {
			line = line[:i]
		}
		k, v, ok := strings.Cut(string(line), ":")
		if !ok {
			continue
		}
		key := strings.ToLower(strings.TrimSpace(k))
		val := strings.TrimSpace(v)
		switch key {
		case "user-agent":
			if !inAgents {
				curNamed, curStar = false, false
			}
			inAgents = true
			switch {
			case ProductToken(val) == agent:
				curNamed, g.SawNamed = true, true
			case val == "*":
				curStar = true
			}
		case "sitemap":
			// RFC 9309 §2.2.3: Sitemap is outside groups and does not end or start one.
			if val != "" {
				g.Sitemaps = append(g.Sitemaps, val)
			}
		case "allow", "disallow", "crawl-delay":
			inAgents = false // a rule: the next user-agent line starts a new group
			r := RawRule{Key: key, Val: val}
			if curNamed {
				g.Named = append(g.Named, r)
			}
			if curStar {
				g.Star = append(g.Star, r)
			}
		}
	}
	return g
}

// Parse parses a robots.txt body for agent into a reusable Policy.
func Parse(body []byte, agent string) Policy {
	g := ParseGroups(body, agent)
	applicable := g.Applicable()
	rules := make([]compiledRule, 0, len(applicable))
	for _, r := range applicable {
		if r.Key == "crawl-delay" || r.Val == "" {
			continue
		}
		re, err := CompilePattern(r.Val)
		if err != nil {
			continue
		}
		rules = append(rules, compiledRule{
			allow: r.Key == "allow",
			raw:   r.Val,
			re:    re,
		})
	}
	return Policy{
		Fetched:    true,
		applicable: applicable,
		rules:      rules,
		sitemaps:   g.Sitemaps,
	}
}

// Allowed applies RFC 9309 §2.2 to the policy: the longest matching Allow or
// Disallow rule wins, Allow on a tie, and no matching rule allows.
func (p Policy) Allowed(path string) bool {
	if !p.Fetched || len(p.rules) == 0 {
		return true
	}
	if path == "" {
		path = "/"
	}
	best := -1
	allowed := true
	for _, r := range p.rules {
		if !r.re.MatchString(path) {
			continue
		}
		n := len(r.raw)
		if n > best || (n == best && r.allow) {
			best = n
			allowed = r.allow
		}
	}
	return allowed
}

// CrawlDelay returns the longest Crawl-delay in seconds across applicable
// groups, or 0 when none is set. A malformed Crawl-delay in an applicable group
// is an error, never read as zero.
func (p Policy) CrawlDelay() (float64, error) {
	if !p.Fetched {
		return 0, nil
	}
	var delay float64
	var first error
	for _, r := range p.applicable {
		if r.Key != "crawl-delay" {
			continue
		}
		secs, err := ParseDelayValue(r.Val)
		switch {
		case err == nil:
			delay = max(delay, secs)
		case first == nil:
			first = err
		}
	}
	if first != nil {
		return 0, first
	}
	return delay, nil
}

// CheckCrawlDelay validates Crawl-delay and enforces secs <= maxSecs
// (defaulting to MaxCrawlDelaySeconds when maxSecs <= 0).
func (p Policy) CheckCrawlDelay(maxSecs float64) (time.Duration, error) {
	if maxSecs <= 0 {
		maxSecs = MaxCrawlDelaySeconds
	}
	secs, err := p.CrawlDelay()
	if err != nil {
		return 0, err
	}
	if secs > maxSecs {
		return 0, fmt.Errorf("%w (%gs > %gs)", ErrCrawlDelayTooLong, secs, maxSecs)
	}
	return DelayDuration(secs), nil
}

// Sitemaps extracts deduplicated clean same-domain https Sitemap URLs from the
// policy, returning notes for any ignored directives.
func (p Policy) Sitemaps(domain string) (urls []string, notes []string) {
	domain = strings.ToLower(strings.TrimSpace(domain))
	seen := map[string]bool{}
	for _, raw := range p.sitemaps {
		if clean, valid := CleanSameDomainSitemapURL(raw, domain); valid {
			if !seen[clean] {
				seen[clean] = true
				urls = append(urls, clean)
			}
		} else if raw != "" {
			notes = append(notes, fmt.Sprintf("ignored robots.txt sitemap directive %q", truncNote(raw)))
		}
	}
	return urls, notes
}

// ParseCrawlDelay parses body for agent and returns the applicable Crawl-delay
// in seconds.
func ParseCrawlDelay(body []byte, agent string) (float64, error) {
	return Parse(body, agent).CrawlDelay()
}

// ParseAllowed reports whether body permits agent to fetch path.
func ParseAllowed(body []byte, agent, path string) bool {
	return Parse(body, agent).Allowed(path)
}

// ParseDelayValue reads one Crawl-delay value as decimal seconds.
func ParseDelayValue(val string) (float64, error) {
	if len(val) <= MaxDelayText && delayRE.MatchString(val) {
		if secs, err := strconv.ParseFloat(val, 64); err == nil {
			return secs, nil
		}
	}
	if len(val) > MaxDelayText {
		val = val[:MaxDelayText]
	}
	return 0, fmt.Errorf("its Crawl-delay %q is not a number of seconds", val)
}

// ProductToken returns the lower-cased leading product token of a user-agent
// value: "Vani/0.1 (+x)" is "vani".
func ProductToken(val string) string {
	end := strings.IndexFunc(val, func(r rune) bool {
		return !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r == '_' || r == '-')
	})
	if end >= 0 {
		val = val[:end]
	}
	return strings.ToLower(val)
}

// DelayDuration converts a Crawl-delay in seconds into a wait duration, rounded
// up to the millisecond.
func DelayDuration(secs float64) time.Duration {
	ms := int64(secs * 1000)
	if float64(ms) < secs*1000 {
		ms++
	}
	return time.Duration(ms) * time.Millisecond
}

// RequestPath returns the path (+ optional query) checked against robots.txt
// rules.
func RequestPath(u *url.URL) string {
	p := u.EscapedPath()
	if p == "" {
		p = "/"
	}
	if u.RawQuery != "" {
		p += "?" + u.RawQuery
	}
	return p
}

// CompilePattern compiles a robots.txt path pattern: a prefix match in which
// "*" matches any run of characters and a trailing "$" anchors the end.
func CompilePattern(pat string) (*regexp.Regexp, error) {
	anchored := strings.HasSuffix(pat, "$")
	pat = strings.TrimSuffix(pat, "$")
	parts := strings.Split(pat, "*")
	for i, part := range parts {
		parts[i] = regexp.QuoteMeta(part)
	}
	expr := "^" + strings.Join(parts, ".*")
	if anchored {
		expr += "$"
	}
	return regexp.Compile(expr)
}

// CleanSameDomainSitemapURL accepts only clean https://<domain>/... URLs with
// no userinfo, port, fragment, whitespace, or control characters.
func CleanSameDomainSitemapURL(raw, domain string) (string, bool) {
	raw = strings.TrimSpace(raw)
	if raw == "" || len(raw) > maxSitemapURLLen || !utf8.ValidString(raw) {
		return "", false
	}
	if strings.ContainsAny(raw, " \t\r\n#") || strings.ContainsFunc(raw, unicode.IsControl) {
		return "", false
	}
	u, err := url.Parse(raw)
	if err != nil || !strings.EqualFold(u.Scheme, "https") || u.Opaque != "" {
		return "", false
	}
	if u.User != nil || u.Port() != "" || u.Fragment != "" || u.RawFragment != "" {
		return "", false
	}
	if !strings.EqualFold(u.Hostname(), domain) {
		return "", false
	}
	if u.Path == "" || !strings.HasPrefix(u.Path, "/") || hasDotDotSegment(u.Path) {
		return "", false
	}
	u.Scheme = "https"
	u.Host = domain
	return u.String(), true
}

func hasDotDotSegment(p string) bool {
	for _, seg := range strings.Split(p, "/") {
		if seg == ".." {
			return true
		}
	}
	return false
}

func truncNote(s string) string {
	s = strings.Join(strings.FieldsFunc(s, unicode.IsSpace), " ")
	s = strings.Map(func(r rune) rune {
		if r == ' ' || unicode.IsPrint(r) {
			return r
		}
		return -1
	}, s)
	s = strings.TrimSpace(s)
	if len(s) > 120 {
		return s[:120] + "..."
	}
	return s
}

// FetchOptions configures a robots.txt fetch.
type FetchOptions struct {
	// Timeout bounds each HTTP attempt (connection through body read).
	// Zero defaults to DefaultTimeout.
	Timeout time.Duration
	// Unknown describes what the caller could not learn on a non-2xx/4xx status
	// (optional; used in error messages).
	Unknown string
	// SameHost refuses any /robots.txt response whose final URL host does not
	// match the requested host.
	SameHost bool
	// Accept optionally sets the Accept header on the robots.txt request.
	Accept string
}

// FetchResult holds the raw robots.txt fetch outcome and its parsed Policy.
type FetchResult struct {
	Body   []byte
	Found  bool
	Status int
	Policy Policy
}

// Fetch reads https://<host>/robots.txt through d (sharing a run-scoped
// RobotsCache when ctx carries one). It checks ctx's HostThrottle first via
// srcutil.AdmitHost so cached policies also honor live host blocks and in-run
// cooldowns. Found is false for a non-429 4xx (RFC 9309 §2.3.1: no robots.txt).
// HTTP 429 retries through srcutil.GetExchange, updates HostThrottle, and fails
// closed with srcutil.ErrRateLimited. A 5xx, refused/failed request, timeout,
// or body over MaxRobotsBytes fails closed.
func Fetch(ctx context.Context, d egress.Doer, host string, opts FetchOptions) (FetchResult, error) {
	body, found, status, err := ReadRaw(ctx, d, host, opts)
	if err != nil {
		return FetchResult{}, err
	}
	res := FetchResult{Body: body, Found: found, Status: status}
	if found {
		res.Policy = Parse(body, ProductAgent)
	}
	return res, nil
}

// ReadRaw fetches the raw robots.txt bytes for host (using ctx's RobotsCache if
// present) after enforcing srcutil.AdmitHost.
func ReadRaw(ctx context.Context, d egress.Doer, host string, opts FetchOptions) (body []byte, found bool, status int, err error) {
	host = strings.ToLower(strings.TrimSpace(host))
	robotsURL := (&url.URL{Scheme: "https", Host: host, Path: "/robots.txt"}).String()
	if err := srcutil.AdmitHost(ctx, host, http.MethodGet, robotsURL); err != nil {
		return nil, false, 0, fmt.Errorf("robots.txt for %s: %w", host, err)
	}
	timeout := opts.Timeout
	if timeout == 0 {
		timeout = DefaultTimeout
	}
	if cache := CacheFrom(ctx); cache != nil {
		body, found, status, err = cache.do(ctx, host, func(fetchCtx context.Context) ([]byte, bool, int, error) {
			return readRawUncached(fetchCtx, d, host, timeout, opts.Unknown, opts.SameHost, opts.Accept)
		})
		if err != nil && ctx.Err() != nil && errors.Is(err, ctx.Err()) && !strings.Contains(err.Error(), "robots.txt for ") {
			return nil, false, 0, fmt.Errorf("robots.txt for %s: %w", host, err)
		}
		return body, found, status, err
	}
	return readRawUncached(ctx, d, host, timeout, opts.Unknown, opts.SameHost, opts.Accept)
}

func readRawUncached(ctx context.Context, d egress.Doer, host string, timeout time.Duration, unknown string, sameHost bool, accept string) (body []byte, found bool, status int, err error) {
	u := (&url.URL{Scheme: "https", Host: host, Path: "/robots.txt"}).String()
	fail := func(err error) ([]byte, bool, int, error) {
		return nil, false, 0, fmt.Errorf("robots.txt for %s: %w", host, err)
	}
	if d == nil {
		return fail(errors.New("sources: no http doer configured"))
	}
	fetchCtx, cancelFetch := context.WithCancel(ctx)
	defer cancelFetch()
	next := d
	if sameHost {
		next = &sameHostCheckDoer{next: next, host: host}
	}
	td := &attemptTimeoutDoer{next: next, timeout: timeout, onTimeout: cancelFetch}
	hdr := http.Header{"User-Agent": {UserAgent}}
	x, err := srcutil.GetExchange(fetchCtx, td, u, hdr, accept, MaxRobotsBytes, func(code int) bool {
		return code >= 200 && code < 300
	})
	if err != nil {
		if errors.Is(err, srcutil.ErrBoardNotFound) {
			return nil, false, http.StatusNotFound, nil
		}
		if errors.Is(err, srcutil.ErrBodyTooLarge) {
			return fail(ErrTooLarge)
		}
		var se *egress.StatusError
		if errors.As(err, &se) {
			if se.Code >= 400 && se.Code < 500 && se.Code != http.StatusTooManyRequests {
				return nil, false, se.Code, nil
			}
			if !errors.Is(err, srcutil.ErrRateLimited) {
				if unknown != "" {
					return fail(fmt.Errorf("status %d, so %s: %w", se.Code, unknown, err))
				}
				return fail(fmt.Errorf("status %d: %w", se.Code, err))
			}
		}
		return fail(err)
	}
	return x.Body, true, x.Status, nil
}

// Allows reports whether host's robots.txt permits Vani to fetch path.
func Allows(ctx context.Context, d egress.Doer, host, path string, timeout time.Duration) (bool, error) {
	got, err := AllowsPaths(ctx, d, host, []string{path}, timeout)
	if err != nil {
		return false, err
	}
	return got[0], nil
}

// AllowsPaths checks several paths on host from a single robots.txt read.
func AllowsPaths(ctx context.Context, d egress.Doer, host string, paths []string, timeout time.Duration) ([]bool, error) {
	res, err := Fetch(ctx, d, host, FetchOptions{
		Timeout: timeout,
		Unknown: "whether it permits this path is unknown",
	})
	if err != nil {
		return nil, err
	}
	out := make([]bool, len(paths))
	for i, p := range paths {
		out[i] = !res.Found || res.Policy.Allowed(p)
	}
	return out, nil
}

// CrawlDelay fetches host's robots.txt and returns the applicable Crawl-delay
// in seconds (0 when none is set or no robots.txt exists).
func CrawlDelay(ctx context.Context, d egress.Doer, host string, timeout time.Duration) (float64, error) {
	res, err := Fetch(ctx, d, host, FetchOptions{
		Timeout: timeout,
		Unknown: "its Crawl-delay is unknown",
	})
	if err != nil || !res.Found {
		return 0, err
	}
	secs, err := res.Policy.CrawlDelay()
	if err != nil {
		return 0, fmt.Errorf("robots.txt for %s: %w", strings.ToLower(strings.TrimSpace(host)), err)
	}
	return secs, nil
}

type sameHostCheckDoer struct {
	next egress.Doer
	host string
}

func (s *sameHostCheckDoer) Do(ctx context.Context, req *http.Request) (*http.Response, error) {
	resp, err := s.next.Do(ctx, req)
	if err != nil || resp == nil {
		return resp, err
	}
	if resp.Request != nil && resp.Request.URL != nil && !strings.EqualFold(resp.Request.URL.Hostname(), s.host) {
		if resp.Body != nil {
			_ = resp.Body.Close()
		}
		return nil, fmt.Errorf("redirected off %s to %s", s.host, resp.Request.URL.Hostname())
	}
	return resp, nil
}

// attemptTimeoutDoer bounds each HTTP attempt (connection through body read)
// to timeout without cutting short retry sleeps on the parent context. When an
// attempt times out while the parent context is still active, onTimeout cancels
// the fetch context so srcutil does not sleep to retry a hung robots.txt host.
type attemptTimeoutDoer struct {
	next      egress.Doer
	timeout   time.Duration
	onTimeout context.CancelFunc
}

func (a *attemptTimeoutDoer) Do(ctx context.Context, req *http.Request) (*http.Response, error) {
	if a.timeout <= 0 {
		return a.next.Do(ctx, req)
	}
	rctx, cancel := context.WithTimeout(ctx, a.timeout)
	resp, err := a.next.Do(rctx, req.Clone(rctx))
	if err != nil {
		timedOut := ctx.Err() == nil && errors.Is(rctx.Err(), context.DeadlineExceeded)
		cancel()
		if timedOut {
			if a.onTimeout != nil {
				a.onTimeout()
			}
			return nil, fmt.Errorf("timed out after %s: %w", a.timeout, context.DeadlineExceeded)
		}
		return nil, err
	}
	if resp == nil || resp.Body == nil {
		cancel()
		return resp, nil
	}
	resp.Body = &timeoutReadCloser{
		ReadCloser: resp.Body,
		cancel:     cancel,
		parent:     ctx,
		rctx:       rctx,
		timeout:    a.timeout,
		onTimeout:  a.onTimeout,
	}
	return resp, nil
}

type timeoutReadCloser struct {
	io.ReadCloser
	cancel    context.CancelFunc
	parent    context.Context
	rctx      context.Context
	timeout   time.Duration
	onTimeout context.CancelFunc
}

func (t *timeoutReadCloser) Read(p []byte) (int, error) {
	n, err := t.ReadCloser.Read(p)
	if err != nil && t.parent.Err() == nil && errors.Is(t.rctx.Err(), context.DeadlineExceeded) {
		if t.onTimeout != nil {
			t.onTimeout()
		}
		return n, fmt.Errorf("timed out after %s: %w", t.timeout, context.DeadlineExceeded)
	}
	return n, err
}

func (t *timeoutReadCloser) Close() error {
	err := t.ReadCloser.Close()
	t.cancel()
	return err
}
