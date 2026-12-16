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
	"context"
	"errors"
	"fmt"
	"html"
	"mime"
	"net/http"
	"net/netip"
	"net/url"
	"regexp"
	"slices"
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
	"github.com/bharathvbcr/Vani/internal/sources/srcutil"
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
	maxRedirects      = 5
	maxCompanyRunes   = 120
	defaultEightfoldQ = "engineer"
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
	hostRE       = regexp.MustCompile(`^([a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?\.)+[a-z][a-z0-9-]{0,61}[a-z0-9]$`)
	tagRE        = regexp.MustCompile(`(?is)<(link|meta|iframe|title|base)\b([^>]{0,1000})>`)
	titleRE      = regexp.MustCompile(`(?is)<title\b[^>]{0,256}>([^<]{0,512})</title>`)
	attrRE       = regexp.MustCompile(`(?is)([a-zA-Z0-9_:-]+)\s*=\s*(?:"([^"]*)"|'([^']*)'|([^\s"'=<>` + "`" + `]+))`)
	linkHeaderRE = regexp.MustCompile(`<([^>\s]{1,1000})>([^,]*)`)
	// resolveSleep waits for a host's Crawl-delay; tests may replace it.
	resolveSleep = srcutil.Sleep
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

	ctx = page.EnsureRobotsCache(ctx)
	resp, err := fetchURL(ctx, d, u, timeout, maxBody)
	if err != nil {
		return Result{}, err
	}

	finalURL := u
	finalURLStr := cleanURL
	if resp.finalURL != nil {
		finalURL = resp.finalURL
		finalURLStr = resp.finalURL.String()
	}
	siteHost := host
	if resp.siteHost != "" {
		siteHost = resp.siteHost
	}

	var notes []string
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
			cand.Domain = siteHost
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

	// Check 1: Final URL after HTTP redirects (e.g. Workable /j/{code} -> /{account}/j/{code},
	// or a vanity career page redirecting to an ATS board). Only a URL on the
	// vendor's own host counts here; a path-shape guess on another host is left
	// to the page inspection below and to site.Discover.
	if fb, ok := site.MatchAuthoritativeBoard(finalURL, siteHost); ok {
		addCandidate(fb, "redirect", finalURLStr)
	}

	if !resp.shortCircuited {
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
	}

	// Check 3.5: Bounded active ATS fingerprint probe for custom domains and
	// incomplete vendor-hosted Eightfold/Avature URLs (e.g. missing ?domain=
	// or a JobDetail page). Reuses resp.body when already fetched.
	if len(order) == 0 && (!known || b.ATS == posting.Eightfold || b.ATS == posting.Avature) {
		probeTimeout := min(timeout, ProbeTimeout)
		probeMaxBody := min(maxBody, ProbeMaxBodyBytes)
		pres, perr := ProbeCustomDomain(ctx, d, finalURL, ProbeOptions{
			Timeout:         probeTimeout,
			MaxBodyBytes:    probeMaxBody,
			PageBody:        resp.body,
			PageContentType: resp.header.Get("Content-Type"),
		})
		if perr != nil {
			if ctx.Err() != nil {
				return Result{}, ctx.Err()
			}
			notes = append(notes, fmt.Sprintf("active ATS probe skipped: %v", perr))
		} else if pres.Matched {
			addCandidate(pres.Board, pres.Source, pres.SampleURL)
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
		sres, err := site.Discover(ctx, d, siteHost, site.Options{RequestTimeout: timeout})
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
	status         int
	header         http.Header
	body           []byte
	finalURL       *url.URL
	siteHost       string
	shortCircuited bool
}

func fetchURL(ctx context.Context, d egress.Doer, initial *url.URL, timeout time.Duration, maxBytes int64) (fetchedResponse, error) {
	hdr := http.Header{"User-Agent": {page.UserAgent}}
	const accept = "text/html,application/xhtml+xml;q=0.9,*/*;q=0.1"
	okStatus := func(code int) bool {
		return code >= 200 && code < 400
	}

	current := initial
	siteHost := strings.ToLower(initial.Hostname())
	redirectedFrom := ""

	for hops := 0; ; hops++ {
		if err := ctx.Err(); err != nil {
			return fetchedResponse{}, err
		}
		// Every hop is checked against its own host's robots.txt before it is
		// requested. That host was just asked for robots.txt (or was earlier in
		// the run), so its Crawl-delay, capped at page.MaxInterval, comes first.
		delay, err := checkRobotsForURL(ctx, d, current, timeout)
		if err != nil {
			// A robots.txt redirect the doer refused already comes back as
			// *page.OffHostRedirectError (site.OffHostRedirectError is the same
			// type); a refused robots.txt on a host an earlier hop redirected
			// to is typed here.
			if redirectedFrom != "" && !strings.EqualFold(current.Hostname(), redirectedFrom) && errors.Is(err, egress.ErrNotAllowed) {
				return fetchedResponse{}, &site.OffHostRedirectError{
					Domain: redirectedFrom,
					Target: current,
					Err:    err,
				}
			}
			return fetchedResponse{}, err
		}
		if delay > 0 {
			if err := resolveSleep(ctx, delay); err != nil {
				return fetchedResponse{}, err
			}
		}

		rctx, cancel := context.WithTimeout(ctx, timeout)
		x, err := srcutil.GetExchange(rctx, d, current.String(), hdr, accept, maxBytes, okStatus)
		rctxErr := rctx.Err()
		cancel()
		if err != nil {
			if ctx.Err() != nil {
				return fetchedResponse{}, ctx.Err()
			}
			if errors.Is(err, srcutil.ErrBodyTooLarge) {
				return fetchedResponse{}, fmt.Errorf("%w (%d bytes limit)", ErrBodyTooLarge, maxBytes)
			}
			if errors.Is(err, srcutil.ErrRateLimited) {
				return fetchedResponse{}, err
			}
			if errors.Is(rctxErr, context.DeadlineExceeded) {
				return fetchedResponse{}, fmt.Errorf("resolve: %s timed out after %s: %w", current.String(), timeout, context.DeadlineExceeded)
			}
			wrapped := fmt.Errorf("resolve: get %s: %w", current.String(), err)
			if redirectedFrom != "" && !strings.EqualFold(current.Hostname(), redirectedFrom) && errors.Is(err, egress.ErrNotAllowed) {
				return fetchedResponse{}, &site.OffHostRedirectError{
					Domain: redirectedFrom,
					Target: current,
					Err:    wrapped,
				}
			}
			return fetchedResponse{}, wrapped
		}

		if x.Status >= 300 && x.Status < 400 {
			if hops >= maxRedirects {
				return fetchedResponse{}, fmt.Errorf("resolve: %s: %w (more than %d)", current.String(), egress.ErrTooManyRedirects, maxRedirects)
			}
			loc := strings.TrimSpace(x.Header.Get("Location"))
			if loc == "" {
				return fetchedResponse{}, fmt.Errorf("resolve: %s returned HTTP %d without Location header", current.String(), x.Status)
			}
			parsedLoc, err := url.Parse(loc)
			if err != nil {
				return fetchedResponse{}, fmt.Errorf("%w: invalid redirect Location: %v", ErrInvalidURL, err)
			}
			resolved := current.ResolveReference(parsedLoc)
			nextURL, _, err := validateURL(resolved.String())
			if err != nil {
				return fetchedResponse{}, err
			}
			currentHost := strings.ToLower(current.Hostname())
			nextHost := strings.ToLower(nextURL.Hostname())
			// Cross-host redirects to a known ATS board URL are matched
			// deterministically from Location without contacting the ATS host.
			// A path-shape guess on a non-ATS host is followed and inspected.
			if !strings.EqualFold(nextHost, currentHost) {
				if _, ok := site.MatchAuthoritativeBoard(nextURL, currentHost); ok {
					return fetchedResponse{
						status:         x.Status,
						header:         x.Header,
						finalURL:       nextURL,
						siteHost:       siteHost,
						shortCircuited: true,
					}, nil
				}
				redirectedFrom = currentHost
			}
			if _, isATS, _ := sources.BoardFromURL(nextURL); !isATS {
				siteHost = nextHost
			}
			current = nextURL
			continue
		}

		finalURL := current
		if x.FinalURL != nil {
			validatedFinal, _, err := validateURL(x.FinalURL.String())
			if err != nil {
				return fetchedResponse{}, err
			}
			if validatedFinal.String() != current.String() {
				if _, err := checkRobotsForURL(ctx, d, validatedFinal, timeout); err != nil {
					return fetchedResponse{}, err
				}
				finalURL = validatedFinal
				if _, isATS, _ := sources.BoardFromURL(validatedFinal); !isATS {
					siteHost = strings.ToLower(validatedFinal.Hostname())
				}
			}
		}

		return fetchedResponse{
			status:   x.Status,
			header:   x.Header,
			body:     x.Body,
			finalURL: finalURL,
			siteHost: siteHost,
		}, nil
	}
}

// checkRobotsForURL reads the robots.txt of u's host (through the run's
// RobotsCache and HostThrottle) and refuses a path it disallows. It returns
// the host's Crawl-delay, at most page.MaxInterval: a longer one is
// ErrCrawlDelayTooLong, an unreadable file ErrRobotsUnavailable.
func checkRobotsForURL(ctx context.Context, d egress.Doer, u *url.URL, timeout time.Duration) (time.Duration, error) {
	host := strings.ToLower(u.Hostname())
	reqPath := requestPath(u)
	rctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	pol, err := page.ReadRobotsPolicy(rctx, d, host)
	if err != nil {
		if ctx.Err() != nil {
			return 0, ctx.Err()
		}
		if errors.Is(err, page.ErrCrawlDelayTooLong) {
			return 0, fmt.Errorf("%w: %w", ErrCrawlDelayTooLong, err)
		}
		if errors.Is(err, srcutil.ErrRateLimited) {
			return 0, err
		}
		return 0, fmt.Errorf("%w: %w", ErrRobotsUnavailable, err)
	}
	if !pol.Allows(reqPath) {
		return 0, fmt.Errorf("%w: %s disallows %s", ErrRobotsDisallowed, host, reqPath)
	}
	return pol.CrawlDelay(), nil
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
