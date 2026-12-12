// Package resolve turns an opaque ATS shortlink (such as a Workable
// /j/{shortcode} URL) or a company vanity career URL into validated native
// sources.Board entries.
//
// Resolution always tries deterministic URL parsing (sources.BoardFromURL) first
// with zero network requests. Only when the caller explicitly opts in with
// Options.Active does Resolve fetch the URL through egress.Doer while enforcing
// robots.txt (fail-closed, Crawl-delay <= 10s), strict timeout and body-size
// bounds, and https-only rules. It inspects HTTP redirects, Link headers, HTML
// <head> canonical/og:url metadata, and <iframe> src attributes—never following
// links from untrusted job description text—and falls back to site.Discover for
// vanity career domains.
package resolve

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"html"
	"io"
	"mime"
	"net/http"
	"net/netip"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/bharathvbcr/Vani/internal/config"
	"github.com/bharathvbcr/Vani/internal/egress"
	"github.com/bharathvbcr/Vani/internal/posting"
	"github.com/bharathvbcr/Vani/internal/sources"
	"github.com/bharathvbcr/Vani/internal/sources/page"
	"github.com/bharathvbcr/Vani/internal/sources/site"
)

// Exported bounds on active URL resolution.
const (
	MaxBodyBytes         int64 = 2 << 20
	MaxRobotsBytes       int64 = 512 << 10
	RequestTimeout             = 15 * time.Second
	MaxCrawlDelaySeconds       = 10.0
	MaxURLLen                  = 2048
	MaxCandidates              = 50
)

const (
	robotsProductAgent = "vani"
	maxCompanyRunes    = 120
	defaultEightfoldQ  = "engineer"
)

// Sentinel errors returned by Resolve.
var (
	ErrInvalidURL        = errors.New("resolve: invalid https URL")
	ErrRobotsDisallowed  = errors.New("resolve: path disallowed by robots.txt")
	ErrRobotsUnavailable = errors.New("resolve: robots.txt could not be read")
	ErrCrawlDelayTooLong = errors.New("resolve: robots.txt Crawl-delay exceeds 10s")
	ErrBodyTooLarge      = errors.New("resolve: response body exceeds size limit")
)

var (
	hostRE        = regexp.MustCompile(`^([a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?\.)+[a-z][a-z0-9-]{0,61}[a-z0-9]$`)
	robotsDelayRE = regexp.MustCompile(`^(?:[0-9]+(?:\.[0-9]*)?|\.[0-9]+)$`)
	tagRE         = regexp.MustCompile(`(?is)<(link|meta|iframe|title|base)\b([^>]{0,1000})>`)
	titleRE       = regexp.MustCompile(`(?is)<title\b[^>]{0,256}>([^<]{0,512})</title>`)
	attrRE        = regexp.MustCompile(`(?is)([a-zA-Z0-9_:-]+)\s*=\s*(?:"([^"]*)"|'([^']*)'|([^\s"'=<>` + "`" + `]+))`)
	linkHeaderRE  = regexp.MustCompile(`<([^>\s]{1,1000})>([^,]*)`)
)

// Options tunes Resolve. Zero fields use the package's exported bounds;
// positive fields above those bounds are capped at them.
type Options struct {
	// Active opts in to network-backed resolution when deterministic URL
	// parsing does not name a board. When false, Resolve never touches Doer.
	Active         bool
	RequestTimeout time.Duration
	MaxBodyBytes   int64
}

// Candidate is one validated board resolved from a URL.
type Candidate struct {
	Board     sources.Board
	Source    string // "url", "redirect", "canonical", "og:url", "iframe", "site"
	SampleURL string
}

// Result reports what Resolve found for a URL.
type Result struct {
	URL       string
	FinalURL  string
	Method    string // "deterministic", "active", "site"
	Company   string
	Boards    []Candidate
	Ambiguous bool
	Notes     []string
}

// Resolve attempts to map rawURL to one or more validated native sources.Board
// entries. Deterministic URL parsing always runs first; active HTTP resolution
// runs only when opts.Active is true.
func Resolve(ctx context.Context, d egress.Doer, rawURL string, opts Options) (Result, error) {
	if ctx == nil {
		return Result{}, errors.New("resolve: nil context")
	}
	if err := ctx.Err(); err != nil {
		return Result{}, err
	}
	if opts.RequestTimeout < 0 || opts.MaxBodyBytes < 0 {
		return Result{}, errors.New("resolve: options must not be negative")
	}
	timeout := opts.RequestTimeout
	if timeout == 0 || timeout > RequestTimeout {
		timeout = RequestTimeout
	}
	maxBody := opts.MaxBodyBytes
	if maxBody == 0 || maxBody > MaxBodyBytes {
		maxBody = MaxBodyBytes
	}

	u, cleanURL, err := validateURL(rawURL)
	if err != nil {
		return Result{}, err
	}
	host := strings.ToLower(u.Hostname())

	// Step 1: Deterministic URL parsing (zero network requests).
	b, known, detErr := sources.BoardFromURL(u)
	if known && detErr == nil {
		if b.Company == "" {
			b.Company = b.Token
		}
		if b.ATS == posting.Eightfold && b.Search == "" {
			b.Search = defaultEightfoldQ
		}
		return Result{
			URL:      cleanURL,
			FinalURL: cleanURL,
			Method:   "deterministic",
			Boards:   []Candidate{{Board: b, Source: "url", SampleURL: cleanURL}},
			Notes:    []string{},
		}, nil
	}

	if !opts.Active {
		res := Result{
			URL:       cleanURL,
			FinalURL:  cleanURL,
			Method:    "deterministic",
			Boards:    []Candidate{},
			Ambiguous: true,
			Notes:     []string{},
		}
		if detErr != nil {
			res.Notes = append(res.Notes, detErr.Error())
		}
		return res, nil
	}

	// Step 2: Active resolution (opt-in, bounded, robots-compliant).
	if d == nil {
		return Result{}, errors.New("resolve: no egress doer configured")
	}

	policy, robotsNotes, err := fetchRobots(ctx, d, host, timeout)
	if err != nil {
		return Result{}, err
	}
	reqPath := requestPath(u)
	if !policy.allowed(reqPath) {
		return Result{}, fmt.Errorf("%w: %s disallows %s", ErrRobotsDisallowed, host, reqPath)
	}

	resp, err := fetchURL(ctx, d, cleanURL, timeout, maxBody)
	if err != nil {
		return Result{}, err
	}

	finalURL := u
	finalURLStr := cleanURL
	if resp.finalURL != nil {
		finalURL = resp.finalURL
		finalURLStr = resp.finalURL.String()
	}

	var notes []string
	notes = append(notes, robotsNotes...)
	byKey := map[string]Candidate{}
	var order []string
	company := ""

	addCandidate := func(cand sources.Board, source, sample string) {
		if cand.ATS == posting.Eightfold && cand.Search == "" {
			cand.Search = defaultEightfoldQ
		}
		if strings.TrimSpace(cand.Company) == "" {
			if company != "" {
				cand.Company = company
			} else {
				cand.Company = cand.Token
			}
		}
		if !known {
			cand.Domain = host
		}
		if err := config.ValidBoard(cand); err != nil {
			notes = append(notes, fmt.Sprintf("skipped invalid candidate %s/%s: %v", cand.ATS, cand.Token, err))
			return
		}
		key := string(cand.ATS) + ":" + strings.ToLower(cand.Token)
		if _, exists := byKey[key]; exists {
			return
		}
		if len(order) >= MaxCandidates {
			return
		}
		byKey[key] = Candidate{Board: cand, Source: source, SampleURL: sample}
		order = append(order, key)
	}

	// Check 1: Final URL after HTTP redirects (e.g. Workable /j/{code} -> /{account}/j/{code}).
	if fb, fknown, ferr := sources.BoardFromURL(finalURL); fknown && ferr == nil {
		addCandidate(fb, "redirect", finalURLStr)
	}

	// Check 2: HTTP Link rel="canonical" header.
	for _, canonical := range extractLinkHeaderCanonicals(resp.header, finalURL) {
		if cb, cknown, cerr := sources.BoardFromURL(canonical); cknown && cerr == nil {
			addCandidate(cb, "canonical", canonical.String())
		}
	}

	// Check 3: HTML <head> canonical/og:url metadata and <iframe> src attributes.
	// Never inspect or follow links from untrusted job description body text.
	if isHTMLContentType(resp.header.Get("Content-Type")) {
		meta := scanPageMetadata(resp.body, finalURL)
		if meta.company != "" {
			company = meta.company
			for k, c := range byKey {
				if c.Board.Company == c.Board.Token {
					c.Board.Company = company
					byKey[k] = c
				}
			}
		}
		for _, item := range meta.urls {
			if mb, mknown, merr := sources.BoardFromURL(item.parsed); mknown && merr == nil {
				addCandidate(mb, item.source, item.parsed.String())
			}
		}
	}

	if len(order) > 0 {
		boards := make([]Candidate, 0, len(order))
		for _, k := range order {
			boards = append(boards, byKey[k])
		}
		return Result{
			URL:      cleanURL,
			FinalURL: finalURLStr,
			Method:   "active",
			Company:  company,
			Boards:   boards,
			Notes:    nonNil(notes),
		}, nil
	}

	// Check 4: For vanity career URLs (non-ATS hosts), delegate to site.Discover.
	if !known {
		sres, err := site.Discover(ctx, d, host, site.Options{RequestTimeout: timeout})
		if err != nil {
			return Result{}, err
		}
		notes = append(notes, sres.Notes...)
		if company == "" {
			company = sres.Company
		}
		boards := make([]Candidate, 0, len(sres.Candidates))
		for _, sc := range sres.Candidates {
			sample := cleanURL
			if len(sc.SampleURLs) > 0 {
				sample = sc.SampleURLs[0]
			}
			boards = append(boards, Candidate{
				Board:     sc.Board,
				Source:    "site:" + sc.Source,
				SampleURL: sample,
			})
		}
		return Result{
			URL:      cleanURL,
			FinalURL: finalURLStr,
			Method:   "site",
			Company:  company,
			Boards:   boards,
			Notes:    nonNil(notes),
		}, nil
	}

	return Result{
		URL:       cleanURL,
		FinalURL:  finalURLStr,
		Method:    "active",
		Company:   company,
		Boards:    []Candidate{},
		Ambiguous: true,
		Notes:     nonNil(notes),
	}, nil
}

func validateURL(raw string) (*url.URL, string, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil, "", fmt.Errorf("%w: empty URL", ErrInvalidURL)
	}
	if len(raw) > MaxURLLen {
		return nil, "", fmt.Errorf("%w: exceeds %d bytes", ErrInvalidURL, MaxURLLen)
	}
	if !utf8.ValidString(raw) || strings.ContainsFunc(raw, unicode.IsControl) {
		return nil, "", fmt.Errorf("%w: contains invalid UTF-8 or control characters", ErrInvalidURL)
	}
	u, err := url.Parse(raw)
	if err != nil {
		return nil, "", fmt.Errorf("%w: %v", ErrInvalidURL, err)
	}
	if !strings.EqualFold(u.Scheme, "https") || u.Opaque != "" {
		return nil, "", fmt.Errorf("%w: only https URLs are allowed", ErrInvalidURL)
	}
	if u.User != nil {
		return nil, "", fmt.Errorf("%w: userinfo is not allowed", ErrInvalidURL)
	}
	if u.Port() != "" {
		return nil, "", fmt.Errorf("%w: explicit port is not allowed", ErrInvalidURL)
	}
	host := strings.ToLower(u.Hostname())
	if host == "" || len(host) > 253 {
		return nil, "", fmt.Errorf("%w: missing or oversized host", ErrInvalidURL)
	}
	if _, err := netip.ParseAddr(host); err == nil {
		return nil, "", fmt.Errorf("%w: IP literals are not allowed", ErrInvalidURL)
	}
	if !hostRE.MatchString(host) {
		return nil, "", fmt.Errorf("%w: host %q must be a bare hostname with at least two labels", ErrInvalidURL, host)
	}
	u.Scheme = "https"
	u.Host = host
	u.Fragment = ""
	u.RawFragment = ""
	return u, u.String(), nil
}

type fetchedResponse struct {
	status   int
	header   http.Header
	body     []byte
	finalURL *url.URL
}

func fetchURL(ctx context.Context, d egress.Doer, rawURL string, timeout time.Duration, maxBytes int64) (fetchedResponse, error) {
	rctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	req, err := http.NewRequestWithContext(rctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return fetchedResponse{}, fmt.Errorf("resolve: build request: %w", err)
	}
	req.Header.Set("User-Agent", page.UserAgent)
	req.Header.Set("Accept", "text/html,application/xhtml+xml;q=0.9,*/*;q=0.1")

	resp, err := d.Do(rctx, req)
	if err != nil {
		if ctx.Err() != nil {
			return fetchedResponse{}, ctx.Err()
		}
		if errors.Is(rctx.Err(), context.DeadlineExceeded) {
			return fetchedResponse{}, fmt.Errorf("resolve: %s timed out after %s: %w", rawURL, timeout, context.DeadlineExceeded)
		}
		return fetchedResponse{}, fmt.Errorf("resolve: get %s: %w", rawURL, err)
	}
	if resp == nil || resp.Body == nil {
		return fetchedResponse{}, fmt.Errorf("resolve: get %s: empty response", rawURL)
	}
	defer resp.Body.Close()

	var finalURL *url.URL
	if resp.Request != nil && resp.Request.URL != nil {
		finalURL = resp.Request.URL
		if !strings.EqualFold(finalURL.Scheme, "https") {
			return fetchedResponse{}, fmt.Errorf("%w: redirected to non-https scheme %q", ErrInvalidURL, finalURL.Scheme)
		}
	}

	body, err := io.ReadAll(io.LimitReader(resp.Body, maxBytes+1))
	if err != nil {
		if ctx.Err() != nil {
			return fetchedResponse{}, ctx.Err()
		}
		if errors.Is(rctx.Err(), context.DeadlineExceeded) {
			return fetchedResponse{}, fmt.Errorf("resolve: reading %s timed out after %s: %w", rawURL, timeout, context.DeadlineExceeded)
		}
		return fetchedResponse{}, fmt.Errorf("resolve: read %s: %w", rawURL, err)
	}
	if int64(len(body)) > maxBytes {
		return fetchedResponse{}, fmt.Errorf("%w (%d bytes limit)", ErrBodyTooLarge, maxBytes)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fetchedResponse{}, fmt.Errorf("resolve: %s returned HTTP %d", rawURL, resp.StatusCode)
	}

	return fetchedResponse{
		status:   resp.StatusCode,
		header:   resp.Header,
		body:     body,
		finalURL: finalURL,
	}, nil
}

// --- robots.txt (fail-closed, Crawl-delay <= 10s) ---

type robotsRule struct {
	allow bool
	raw   string
	re    *regexp.Regexp
}

type robotsPolicy struct {
	fetched bool
	rules   []robotsRule
}

func fetchRobots(ctx context.Context, d egress.Doer, host string, timeout time.Duration) (robotsPolicy, []string, error) {
	robotsURL := (&url.URL{Scheme: "https", Host: host, Path: "/robots.txt"}).String()
	rctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	req, err := http.NewRequestWithContext(rctx, http.MethodGet, robotsURL, nil)
	if err != nil {
		return robotsPolicy{}, nil, fmt.Errorf("%w: %v", ErrRobotsUnavailable, err)
	}
	req.Header.Set("User-Agent", page.UserAgent)
	req.Header.Set("Accept", "text/plain; charset=utf-8, */*;q=0.1")

	resp, err := d.Do(rctx, req)
	if err != nil {
		if ctx.Err() != nil {
			return robotsPolicy{}, nil, ctx.Err()
		}
		return robotsPolicy{}, nil, fmt.Errorf("%w: %v", ErrRobotsUnavailable, err)
	}
	if resp == nil || resp.Body == nil {
		return robotsPolicy{}, nil, fmt.Errorf("%w: empty response", ErrRobotsUnavailable)
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(io.LimitReader(resp.Body, MaxRobotsBytes+1))
	if err != nil {
		if ctx.Err() != nil {
			return robotsPolicy{}, nil, ctx.Err()
		}
		return robotsPolicy{}, nil, fmt.Errorf("%w: %v", ErrRobotsUnavailable, err)
	}
	if int64(len(body)) > MaxRobotsBytes {
		return robotsPolicy{}, nil, fmt.Errorf("%w: exceeds %d bytes", ErrRobotsUnavailable, MaxRobotsBytes)
	}

	switch {
	case resp.StatusCode >= 200 && resp.StatusCode < 300:
		pol, err := parseRobots(body)
		if err != nil {
			return robotsPolicy{}, nil, err
		}
		pol.fetched = true
		return pol, nil, nil
	case resp.StatusCode >= 400 && resp.StatusCode < 500 && resp.StatusCode != http.StatusTooManyRequests:
		return robotsPolicy{fetched: false}, []string{fmt.Sprintf("robots.txt for %s returned HTTP %d (treating as absent)", host, resp.StatusCode)}, nil
	default:
		return robotsPolicy{}, nil, fmt.Errorf("%w: HTTP %d", ErrRobotsUnavailable, resp.StatusCode)
	}
}

func parseRobots(body []byte) (robotsPolicy, error) {
	body = bytes.TrimPrefix(body, []byte("\xef\xbb\xbf"))
	type rawRule struct{ key, val string }
	var named, star []rawRule
	var sawNamed, inAgents, curNamed, curStar bool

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
			case productToken(val) == robotsProductAgent:
				curNamed, sawNamed = true, true
			case val == "*":
				curStar = true
			}
		case "allow", "disallow", "crawl-delay":
			inAgents = false
			r := rawRule{key: key, val: val}
			if curNamed {
				named = append(named, r)
			}
			if curStar {
				star = append(star, r)
			}
		}
	}

	applicable := star
	if sawNamed {
		applicable = named
	}
	rules := make([]robotsRule, 0, len(applicable))
	for _, r := range applicable {
		if r.key == "crawl-delay" {
			if !robotsDelayRE.MatchString(r.val) {
				return robotsPolicy{}, fmt.Errorf("%w: malformed Crawl-delay", ErrRobotsUnavailable)
			}
			secs, err := strconv.ParseFloat(r.val, 64)
			if err != nil {
				return robotsPolicy{}, fmt.Errorf("%w: malformed Crawl-delay", ErrRobotsUnavailable)
			}
			if secs > MaxCrawlDelaySeconds {
				return robotsPolicy{}, fmt.Errorf("%w (%gs > %gs)", ErrCrawlDelayTooLong, secs, MaxCrawlDelaySeconds)
			}
			continue
		}
		if r.val == "" {
			continue
		}
		re, err := compileRobotsPattern(r.val)
		if err != nil {
			continue
		}
		rules = append(rules, robotsRule{allow: r.key == "allow", raw: r.val, re: re})
	}
	return robotsPolicy{rules: rules}, nil
}

func (p robotsPolicy) allowed(rawPath string) bool {
	if !p.fetched || len(p.rules) == 0 {
		return true
	}
	if rawPath == "" {
		rawPath = "/"
	}
	best := -1
	allowed := true
	for _, r := range p.rules {
		if !r.re.MatchString(rawPath) {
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

func productToken(val string) string {
	end := strings.IndexFunc(val, func(r rune) bool {
		return !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r == '_' || r == '-')
	})
	if end >= 0 {
		val = val[:end]
	}
	return strings.ToLower(val)
}

func compileRobotsPattern(pat string) (*regexp.Regexp, error) {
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

func requestPath(u *url.URL) string {
	p := u.EscapedPath()
	if p == "" {
		p = "/"
	}
	if u.RawQuery != "" {
		p += "?" + u.RawQuery
	}
	return p
}

// --- Metadata and iframe extraction (never job description text) ---

type metaURL struct {
	parsed *url.URL
	source string
}

type pageMetadata struct {
	company string
	urls    []metaURL
}

func extractLinkHeaderCanonicals(hdr http.Header, base *url.URL) []*url.URL {
	var out []*url.URL
	for _, raw := range hdr.Values("Link") {
		for _, m := range linkHeaderRE.FindAllStringSubmatch(raw, 16) {
			params := strings.ToLower(m[2])
			if !strings.Contains(params, `rel="canonical"`) && !strings.Contains(params, "rel=canonical") {
				continue
			}
			if u := resolveCandidateURL(m[1], base); u != nil {
				out = append(out, u)
			}
		}
	}
	return out
}

func scanPageMetadata(body []byte, pageURL *url.URL) pageMetadata {
	var out pageMetadata
	text := string(body)
	base := pageURL
	var ogSiteName, title string

	if tm := titleRE.FindStringSubmatch(text); tm != nil {
		title = cleanName(html.UnescapeString(tm[1]))
	}

	seen := map[string]bool{}
	addURL := func(raw, source string) {
		u := resolveCandidateURL(raw, base)
		if u == nil {
			return
		}
		k := u.String()
		if seen[k] {
			return
		}
		seen[k] = true
		out.urls = append(out.urls, metaURL{parsed: u, source: source})
	}

	for _, m := range tagRE.FindAllStringSubmatch(text, 512) {
		tag := strings.ToLower(m[1])
		attrs := parseAttrs(m[2])
		switch tag {
		case "base":
			if href := attrs["href"]; href != "" {
				if bu := resolveCandidateURL(href, pageURL); bu != nil {
					base = bu
				}
			}
		case "link":
			rel := strings.ToLower(attrs["rel"])
			if slices.Contains(strings.Fields(rel), "canonical") {
				addURL(attrs["href"], "canonical")
			}
		case "meta":
			prop := strings.ToLower(attrs["property"])
			name := strings.ToLower(attrs["name"])
			content := attrs["content"]
			switch {
			case prop == "og:url" || name == "og:url":
				addURL(content, "og:url")
			case prop == "og:site_name" || name == "og:site_name":
				if ogSiteName == "" {
					ogSiteName = cleanName(content)
				}
			}
		case "iframe":
			addURL(attrs["src"], "iframe")
		}
	}

	if ogSiteName != "" {
		out.company = ogSiteName
	} else {
		out.company = title
	}
	return out
}

func parseAttrs(raw string) map[string]string {
	out := map[string]string{}
	for _, m := range attrRE.FindAllStringSubmatch(raw, 32) {
		k := strings.ToLower(m[1])
		v := m[2]
		if v == "" {
			v = m[3]
		}
		if v == "" {
			v = m[4]
		}
		out[k] = strings.TrimSpace(html.UnescapeString(v))
	}
	return out
}

func resolveCandidateURL(raw string, base *url.URL) *url.URL {
	raw = strings.TrimSpace(raw)
	if raw == "" || len(raw) > MaxURLLen || strings.ContainsFunc(raw, unicode.IsControl) {
		return nil
	}
	u, err := url.Parse(raw)
	if err != nil {
		return nil
	}
	if base != nil {
		u = base.ResolveReference(u)
	}
	if !strings.EqualFold(u.Scheme, "https") || u.Opaque != "" || u.User != nil || u.Port() != "" || u.Hostname() == "" {
		return nil
	}
	u.Scheme = "https"
	u.Host = strings.ToLower(u.Hostname())
	u.Fragment = ""
	u.RawFragment = ""
	return u
}

func isHTMLContentType(ct string) bool {
	if strings.TrimSpace(ct) == "" {
		return true
	}
	mt, _, err := mime.ParseMediaType(ct)
	if err != nil {
		return false
	}
	return mt == "text/html" || mt == "application/xhtml+xml"
}

func cleanName(s string) string {
	s = strings.Join(strings.FieldsFunc(s, unicode.IsSpace), " ")
	s = strings.Map(func(r rune) rune {
		if r == ' ' || unicode.IsPrint(r) {
			return r
		}
		return -1
	}, s)
	s = strings.TrimSpace(s)
	if utf8.RuneCountInString(s) > maxCompanyRunes {
		s = string([]rune(s)[:maxCompanyRunes])
	}
	return strings.TrimSpace(s)
}

func nonNil(ss []string) []string {
	if len(ss) == 0 {
		return []string{}
	}
	return slices.Clone(ss)
}
