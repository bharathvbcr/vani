package resolve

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
	"unicode/utf8"

	"github.com/bharathvbcr/Vani/internal/egress"
	"github.com/bharathvbcr/Vani/internal/posting"
	"github.com/bharathvbcr/Vani/internal/sources"
	"github.com/bharathvbcr/Vani/internal/sources/page"
	"github.com/bharathvbcr/Vani/internal/sources/srcutil"
)

// Exported bounds on active custom-domain ATS fingerprint probing.
const (
	// ProbeTimeout bounds an entire custom-domain probe. Kept strictly under
	// workdayCheckTimeout (10s) so saveSearch replies well before the Swift
	// host's 30s ingest timeout.
	ProbeTimeout = 8 * time.Second
	// ProbeMaxBodyBytes caps any single HTML or JSON response read during probing.
	ProbeMaxBodyBytes int64 = 1 << 20
	// ProbeMaxSitemapBytes caps /sitemap.xml reads during TalentBrew probing.
	ProbeMaxSitemapBytes int64 = 2 << 20

	maxProbeSitemapURLs = 5000
)

// ProbeOptions configures ProbeCustomDomain. Zero fields use the package's
// exported defaults; positive fields above those defaults are capped.
type ProbeOptions struct {
	Timeout         time.Duration
	MaxBodyBytes    int64
	PageBody        []byte
	PageContentType string
	// JobURLs are optional job link URLs already observed on the page (for
	// example by the browser extension during saveSearch). They are inspected
	// structurally only and never fetched.
	JobURLs []string
}

// ProbeResult reports the native board detected by ProbeCustomDomain, if any.
type ProbeResult struct {
	Board     sources.Board
	Matched   bool
	Source    string // "probe:jibe", "probe:talentbrew", "probe:avature", "probe:eightfold"
	SampleURL string
}

var (
	probeJibeClientRE = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,62}$`)
	probeTBJobPathRE  = regexp.MustCompile(`^/job/([A-Za-z0-9%._~-]{1,1000})/([A-Za-z0-9%._~-]{1,1000})/([0-9]{1,10})/([0-9]{1,20})/?$`)

	// Avature HTML signals: listing result articles, detail sidebar field labels,
	// paging parameters, or detail links.
	probeAvatureArticleRE = regexp.MustCompile(`(?is)<article\b[^>]*\bclass\s*=\s*["'][^"']*\barticle--result\b[^"']*["']`)
	probeAvatureAttrURLRE = regexp.MustCompile(`(?is)\b(?:href|action)\s*=\s*["']([^"'<>]{1,1000})["']`)

	// Eightfold HTML/script domain metadata signals (never arbitrary body links).
	probeEFDomainJSONRE = regexp.MustCompile(`(?i)"domain"\s*:\s*"([a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?(?:\.[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?)+)"`)
	probeEFDomainQRE    = regexp.MustCompile(`(?i)(?:[?&]|data-)domain=["']?([a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?(?:\.[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?)+)`)
)

// ProbeCustomDomain runs bounded, robots-compliant ATS fingerprint probes
// against rawURL's host through d to identify custom-domain Jibe, TalentBrew,
// Avature, and Eightfold portals.
//
// Every HTTP request is gated by page.RobotsAllows (fail-closed on unreadable
// robots.txt or Crawl-delay > 10s), bounded by ProbeTimeout and strict body
// limits, and never follows links from untrusted job description body text.
func ProbeCustomDomain(ctx context.Context, d egress.Doer, rawURL *url.URL, opts ProbeOptions) (ProbeResult, error) {
	if ctx == nil {
		return ProbeResult{}, errors.New("resolve: nil context")
	}
	if err := ctx.Err(); err != nil {
		return ProbeResult{}, err
	}
	if d == nil {
		return ProbeResult{}, errors.New("resolve: no egress doer configured")
	}
	if rawURL == nil {
		return ProbeResult{}, fmt.Errorf("%w: nil URL", ErrInvalidURL)
	}
	u, cleanURL, err := validateURL(rawURL.String())
	if err != nil {
		return ProbeResult{}, err
	}
	if opts.Timeout < 0 || opts.MaxBodyBytes < 0 {
		return ProbeResult{}, errors.New("resolve: probe options must not be negative")
	}
	timeout := opts.Timeout
	if timeout == 0 || timeout > ProbeTimeout {
		timeout = ProbeTimeout
	}
	maxBody := opts.MaxBodyBytes
	if maxBody == 0 || maxBody > ProbeMaxBodyBytes {
		maxBody = ProbeMaxBodyBytes
	}

	pctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	pctx = srcutil.WithRetryBudget(page.EnsureRobotsCache(pctx), min(timeout/4, 2*time.Second))

	host := strings.ToLower(u.Hostname())

	// Pre-check robots.txt once via page.RobotsAllows (fail-closed on unreadable
	// robots.txt or excessive Crawl-delay). Subsequent page.RobotsAllows calls
	// for other paths on host reuse the cached policy.
	if _, err := probeRobotsAllows(pctx, d, host, "/"); err != nil {
		return ProbeResult{}, err
	}

	// 1. Structural TalentBrew check on URL / caller-observed job URLs (no extra HTTP fetch).
	if tbOK, err := probeTalentBrewURLs(pctx, d, host, u, opts.JobURLs); err != nil {
		return ProbeResult{}, err
	} else if tbOK {
		return ProbeResult{
			Board:     sources.Board{ATS: posting.TalentBrew, Token: probeHostSlug(host), Host: host},
			Matched:   true,
			Source:    "probe:talentbrew",
			SampleURL: cleanURL,
		}, nil
	}

	// 2. Inspect page HTML (reusing caller's PageBody when provided, otherwise fetching
	// rawURL if robots.txt allows it) for Avature and Eightfold signals.
	body := opts.PageBody
	contentType := opts.PageContentType
	if len(body) == 0 {
		reqPath := u.EscapedPath()
		if reqPath == "" {
			reqPath = "/"
		}
		allowed, err := probeRobotsAllows(pctx, d, host, reqPath)
		if err != nil {
			return ProbeResult{}, err
		}
		if allowed {
			if fetched, ct, ok := probeGet(pctx, d, cleanURL, "text/html,application/xhtml+xml;q=0.9,*/*;q=0.1", maxBody); ok {
				body = fetched
				contentType = ct
			}
		}
	}

	if len(body) > 0 && isHTMLContentType(contentType) {
		if res, ok, err := probeAvatureHTML(pctx, d, host, u, body); err != nil {
			return ProbeResult{}, err
		} else if ok {
			return res, nil
		}
		if res, ok, err := probeEightfoldHTML(pctx, d, host, u, body); err != nil {
			return ProbeResult{}, err
		} else if ok {
			return res, nil
		}
	}

	// 3. Jibe: GET /api/jobs?limit=1 to read client_code.
	if res, ok, err := probeJibeAPI(pctx, d, host, u, maxBody); err != nil {
		return ProbeResult{}, err
	} else if ok {
		return res, nil
	}

	// 4. Eightfold: probe permitted PCSX or v2 API endpoints when HTML metadata was absent.
	if res, ok, err := probeEightfoldAPI(pctx, d, host, u, maxBody); err != nil {
		return ProbeResult{}, err
	} else if ok {
		return res, nil
	}

	// 5. TalentBrew: GET /sitemap.xml when /sitemap.xml and /job/ are allowed.
	if res, ok, err := probeTalentBrewSitemap(pctx, d, host, min(ProbeMaxSitemapBytes, max(maxBody, ProbeMaxSitemapBytes))); err != nil {
		return ProbeResult{}, err
	} else if ok {
		return res, nil
	}

	return ProbeResult{}, pctx.Err()
}

func probeRobotsAllows(ctx context.Context, d egress.Doer, host, path string) (bool, error) {
	allowed, err := page.RobotsAllows(ctx, d, host, path)
	if err != nil {
		if ctx.Err() != nil {
			return false, ctx.Err()
		}
		if errors.Is(err, page.ErrCrawlDelayTooLong) {
			return false, fmt.Errorf("%w: %w", ErrCrawlDelayTooLong, err)
		}
		if errors.Is(err, srcutil.ErrRateLimited) {
			return false, err
		}
		return false, fmt.Errorf("%w: %w", ErrRobotsUnavailable, err)
	}
	return allowed, nil
}

func probeGet(ctx context.Context, d egress.Doer, rawURL, accept string, maxBytes int64) ([]byte, string, bool) {
	if ctx.Err() != nil {
		return nil, "", false
	}
	hdr := http.Header{"User-Agent": {page.UserAgent}}
	x, err := srcutil.GetExchange(ctx, d, rawURL, hdr, accept, maxBytes, func(code int) bool {
		return code == http.StatusOK
	})
	if err != nil {
		return nil, "", false
	}
	return x.Body, x.Header.Get("Content-Type"), true
}

// --- Jibe probe ---

type jibeProbeResponse struct {
	TotalCount *int `json:"totalCount"`
	Jobs       []struct {
		Data *struct {
			ClientCode string `json:"client_code"`
		} `json:"data"`
	} `json:"jobs"`
}

func probeJibeAPI(ctx context.Context, d egress.Doer, host string, u *url.URL, maxBytes int64) (ProbeResult, bool, error) {
	allowed, err := probeRobotsAllows(ctx, d, host, "/api/jobs")
	if err != nil || !allowed {
		return ProbeResult{}, false, err
	}
	endpoint := "https://" + host + "/api/jobs?limit=1"
	body, _, ok := probeGet(ctx, d, endpoint, "application/json", maxBytes)
	if !ok {
		return ProbeResult{}, false, nil
	}
	var resp jibeProbeResponse
	if err := json.Unmarshal(body, &resp); err != nil {
		return ProbeResult{}, false, nil
	}
	if resp.TotalCount == nil || len(resp.Jobs) == 0 || resp.Jobs[0].Data == nil {
		return ProbeResult{}, false, nil
	}
	client := strings.ToLower(strings.TrimSpace(resp.Jobs[0].Data.ClientCode))
	if !probeJibeClientRE.MatchString(client) {
		return ProbeResult{}, false, nil
	}
	search := cleanProbeSearch(u.Query().Get("keywords"))
	if search == "" {
		search = cleanProbeSearch(u.Query().Get("q"))
	}
	return ProbeResult{
		Board: sources.Board{
			ATS:    posting.Jibe,
			Token:  client,
			Host:   host,
			Search: search,
		},
		Matched:   true,
		Source:    "probe:jibe",
		SampleURL: endpoint,
	}, true, nil
}

// --- TalentBrew probe ---

func probeTalentBrewURLs(ctx context.Context, d egress.Doer, host string, u *url.URL, jobURLs []string) (bool, error) {
	companyID := ""
	matched := 0
	checkURL := func(cand *url.URL) bool {
		if cand == nil || !strings.EqualFold(cand.Hostname(), host) {
			return true
		}
		m := probeTBJobPathRE.FindStringSubmatch(cand.EscapedPath())
		if m == nil || strings.Trim(m[1], ".") == "" || strings.Trim(m[2], ".") == "" {
			return true
		}
		if companyID == "" {
			companyID = m[3]
		} else if companyID != m[3] {
			return false
		}
		matched++
		return true
	}
	if !checkURL(u) {
		return false, nil
	}
	for _, raw := range jobURLs {
		parsed, err := url.Parse(strings.TrimSpace(raw))
		if err != nil {
			continue
		}
		if !checkURL(parsed) {
			return false, nil
		}
	}
	if matched == 0 {
		return false, nil
	}
	ok, err := probeTalentBrewRobots(ctx, d, host)
	if err != nil || !ok {
		return false, err
	}
	return true, nil
}

func probeTalentBrewRobots(ctx context.Context, d egress.Doer, host string) (bool, error) {
	for _, p := range []string{"/sitemap.xml", "/job/"} {
		allowed, err := probeRobotsAllows(ctx, d, host, p)
		if err != nil {
			return false, err
		}
		if !allowed {
			return false, nil
		}
	}
	return true, nil
}

func probeTalentBrewSitemap(ctx context.Context, d egress.Doer, host string, maxBytes int64) (ProbeResult, bool, error) {
	allowed, err := probeTalentBrewRobots(ctx, d, host)
	if err != nil || !allowed {
		return ProbeResult{}, false, err
	}
	sitemapURL := "https://" + host + "/sitemap.xml"
	raw, _, ok := probeGet(ctx, d, sitemapURL, "application/xml, text/xml", maxBytes)
	if !ok || len(raw) == 0 {
		return ProbeResult{}, false, nil
	}
	// Reject gzipped sitemaps (matches talentbrew.parseSitemap).
	if len(raw) >= 2 && raw[0] == 0x1f && raw[1] == 0x8b {
		return ProbeResult{}, false, nil
	}
	if !sitemapHasTalentBrewJobs(raw, host) {
		return ProbeResult{}, false, nil
	}
	return ProbeResult{
		Board: sources.Board{
			ATS:   posting.TalentBrew,
			Token: probeHostSlug(host),
			Host:  host,
		},
		Matched:   true,
		Source:    "probe:talentbrew",
		SampleURL: sitemapURL,
	}, true, nil
}

func sitemapHasTalentBrewJobs(raw []byte, host string) bool {
	dec := xml.NewDecoder(bytes.NewReader(raw))
	var root xml.StartElement
	for {
		tok, err := dec.Token()
		if err != nil {
			return false
		}
		if se, ok := tok.(xml.StartElement); ok {
			root = se
			break
		}
	}
	if root.Name.Local != "urlset" {
		return false
	}
	companyID := ""
	matched := 0
	scanned := 0
	for scanned < maxProbeSitemapURLs {
		tok, err := dec.Token()
		if err != nil {
			if errors.Is(err, io.EOF) {
				break
			}
			return false
		}
		se, ok := tok.(xml.StartElement)
		if !ok || se.Name.Local != "loc" {
			continue
		}
		scanned++
		var loc string
		if err := dec.DecodeElement(&loc, &se); err != nil {
			return false
		}
		u, err := url.Parse(strings.TrimSpace(loc))
		if err != nil || !strings.EqualFold(u.Scheme, "https") || !strings.EqualFold(u.Hostname(), host) {
			continue
		}
		m := probeTBJobPathRE.FindStringSubmatch(u.EscapedPath())
		if m == nil || strings.Trim(m[1], ".") == "" || strings.Trim(m[2], ".") == "" {
			continue
		}
		if companyID == "" {
			companyID = m[3]
		} else if companyID != m[3] {
			return false
		}
		matched++
	}
	return matched > 0
}

// --- Avature probe ---

func probeAvatureHTML(ctx context.Context, d egress.Doer, host string, u *url.URL, body []byte) (ProbeResult, bool, error) {
	text := string(body)
	lower := strings.ToLower(text)
	hasResultArticle := probeAvatureArticleRE.MatchString(text)
	hasDetailField := strings.Contains(lower, "article__content__view__field__label")
	hasPaging := strings.Contains(lower, "jobrecordsperpage") || strings.Contains(lower, "joboffset")
	hasJobDetail := strings.Contains(lower, "/jobdetail/")
	if !hasResultArticle && !hasDetailField && !hasPaging && !hasJobDetail {
		return ProbeResult{}, false, nil
	}

	var listPage sources.AvatureListPage
	found := false

	// Prefer the page's own URL if it is already an Avature listing URL.
	cleanTarget := "https://" + host + u.EscapedPath()
	if lp, err := sources.ParseAvatureListURL(cleanTarget, host); err == nil {
		pageName := strings.TrimPrefix(lp.Path, "/"+lp.Portal+"/")
		if hasResultArticle || strings.EqualFold(pageName, "SearchJobs") || strings.EqualFold(pageName, "OpenRoles") {
			listPage = lp
			found = true
		}
	}

	// Otherwise look for a same-host /{portal}/(SearchJobs|OpenRoles) URL in
	// href/action attributes on the portal page (never following external links).
	if !found {
		for _, m := range probeAvatureAttrURLRE.FindAllStringSubmatch(text, 256) {
			cand := resolveCandidateURL(m[1], u)
			if cand == nil || !strings.EqualFold(cand.Hostname(), host) {
				continue
			}
			target := "https://" + host + cand.EscapedPath()
			lp, err := sources.ParseAvatureListURL(target, host)
			if err != nil {
				continue
			}
			pageName := strings.TrimPrefix(lp.Path, "/"+lp.Portal+"/")
			if strings.EqualFold(pageName, "SearchJobs") || strings.EqualFold(pageName, "OpenRoles") {
				listPage = lp
				found = true
				break
			}
		}
	}

	if !found {
		return ProbeResult{}, false, nil
	}

	for _, p := range []string{listPage.Path + "/", "/" + listPage.Portal + "/JobDetail/"} {
		allowed, err := probeRobotsAllows(ctx, d, host, p)
		if err != nil {
			return ProbeResult{}, false, err
		}
		if !allowed {
			return ProbeResult{}, false, nil
		}
	}

	tok := probeHostSlug(host)
	if label, ok := strings.CutSuffix(host, ".avature.net"); ok && sources.TenantLabelProblem(label) == "" {
		tok = label
	}
	listURL := "https://" + host + listPage.Path
	return ProbeResult{
		Board: sources.Board{
			ATS:   posting.Avature,
			Token: tok,
			Host:  host,
			URL:   listURL,
		},
		Matched:   true,
		Source:    "probe:avature",
		SampleURL: listURL,
	}, true, nil
}

// --- Eightfold probe ---

func probeEightfoldRobots(ctx context.Context, d egress.Doer, host string) (pcsxOK, v2OK bool, err error) {
	pcsxSearch, err := probeRobotsAllows(ctx, d, host, "/api/pcsx/search")
	if err != nil {
		return false, false, err
	}
	pcsxDetail, err := probeRobotsAllows(ctx, d, host, "/api/pcsx/position_details")
	if err != nil {
		return false, false, err
	}
	v2Search, err := probeRobotsAllows(ctx, d, host, "/api/apply/v2/jobs")
	if err != nil {
		return false, false, err
	}
	v2Detail, err := probeRobotsAllows(ctx, d, host, "/api/apply/v2/jobs/")
	if err != nil {
		return false, false, err
	}
	return pcsxSearch && pcsxDetail, v2Search && v2Detail, nil
}

func validEightfoldDomain(dom string) bool {
	dom = strings.ToLower(strings.TrimSpace(dom))
	if dom == "" || len(dom) > 253 || !hostRE.MatchString(dom) {
		return false
	}
	if dom == "eightfold.ai" || strings.HasSuffix(dom, ".eightfold.ai") {
		return false
	}
	return true
}

func probeEightfoldHTML(ctx context.Context, d egress.Doer, host string, u *url.URL, body []byte) (ProbeResult, bool, error) {
	text := string(body)
	lower := strings.ToLower(text)
	hasEFSignal := strings.Contains(lower, "eightfold") ||
		strings.Contains(lower, "/api/pcsx/") ||
		strings.Contains(lower, "/api/apply/v2/jobs") ||
		strings.Contains(lower, "efconfig") ||
		strings.HasSuffix(host, ".eightfold.ai")
	if !hasEFSignal {
		return ProbeResult{}, false, nil
	}

	dom := ""
	q := u.Query()
	for _, key := range []string{"domain", "microsite"} {
		if cand := strings.ToLower(strings.TrimSpace(q.Get(key))); validEightfoldDomain(cand) {
			dom = cand
			break
		}
	}
	if dom == "" {
		for _, m := range probeEFDomainJSONRE.FindAllStringSubmatch(text, 16) {
			if cand := strings.ToLower(m[1]); validEightfoldDomain(cand) {
				dom = cand
				break
			}
		}
	}
	if dom == "" {
		for _, m := range probeEFDomainQRE.FindAllStringSubmatch(text, 16) {
			if cand := strings.ToLower(m[1]); validEightfoldDomain(cand) {
				dom = cand
				break
			}
		}
	}
	if dom == "" {
		return ProbeResult{}, false, nil
	}

	pcsxOK, v2OK, err := probeEightfoldRobots(ctx, d, host)
	if err != nil {
		return ProbeResult{}, false, err
	}
	if !pcsxOK && !v2OK {
		return ProbeResult{}, false, nil
	}

	search := cleanProbeSearch(q.Get("query"))
	if search == "" {
		search = cleanProbeSearch(q.Get("q"))
	}
	return ProbeResult{
		Board: sources.Board{
			ATS:    posting.Eightfold,
			Token:  dom,
			Host:   host,
			Search: search,
		},
		Matched:   true,
		Source:    "probe:eightfold",
		SampleURL: u.String(),
	}, true, nil
}

type efPCSXProbeResp struct {
	Status *int `json:"status"`
	Data   *struct {
		Count     *int              `json:"count"`
		Positions []json.RawMessage `json:"positions"`
	} `json:"data"`
}

type efV2ProbeResp struct {
	Count     *int              `json:"count"`
	Positions []json.RawMessage `json:"positions"`
}

func probeEightfoldAPI(ctx context.Context, d egress.Doer, host string, u *url.URL, maxBytes int64) (ProbeResult, bool, error) {
	pcsxOK, v2OK, err := probeEightfoldRobots(ctx, d, host)
	if err != nil || (!pcsxOK && !v2OK) {
		return ProbeResult{}, false, err
	}

	q := u.Query()
	dom := ""
	for _, key := range []string{"domain", "microsite"} {
		if cand := strings.ToLower(strings.TrimSpace(q.Get(key))); validEightfoldDomain(cand) {
			dom = cand
			break
		}
	}
	if dom == "" {
		if reg := sources.RegistrableDomain(host); validEightfoldDomain(reg) {
			dom = reg
		}
	}
	if dom == "" {
		return ProbeResult{}, false, nil
	}

	search := cleanProbeSearch(q.Get("query"))
	if search == "" {
		search = cleanProbeSearch(q.Get("q"))
	}
	probeQ := search
	if probeQ == "" {
		probeQ = defaultEightfoldQ
	}
	params := url.Values{
		"domain": {dom},
		"query":  {probeQ},
		"start":  {"0"},
		"num":    {"1"},
	}

	if pcsxOK {
		endpoint := "https://" + host + "/api/pcsx/search?" + params.Encode()
		if body, _, ok := probeGet(ctx, d, endpoint, "application/json", maxBytes); ok {
			var resp efPCSXProbeResp
			if json.Unmarshal(body, &resp) == nil && resp.Status != nil && *resp.Status == http.StatusOK && resp.Data != nil && resp.Data.Count != nil {
				return ProbeResult{
					Board: sources.Board{
						ATS:    posting.Eightfold,
						Token:  dom,
						Host:   host,
						Search: search,
					},
					Matched:   true,
					Source:    "probe:eightfold",
					SampleURL: endpoint,
				}, true, nil
			}
		}
	}

	if v2OK {
		endpoint := "https://" + host + "/api/apply/v2/jobs?" + params.Encode()
		if body, _, ok := probeGet(ctx, d, endpoint, "application/json", maxBytes); ok {
			var resp efV2ProbeResp
			if json.Unmarshal(body, &resp) == nil && resp.Count != nil && resp.Positions != nil {
				return ProbeResult{
					Board: sources.Board{
						ATS:    posting.Eightfold,
						Token:  dom,
						Host:   host,
						Search: search,
					},
					Matched:   true,
					Source:    "probe:eightfold",
					SampleURL: endpoint,
				}, true, nil
			}
		}
	}

	return ProbeResult{}, false, nil
}

func probeHostSlug(host string) string {
	var b strings.Builder
	prevDash := false
	for _, r := range strings.ToLower(strings.TrimSpace(host)) {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') {
			b.WriteRune(r)
			prevDash = false
		} else if !prevDash && b.Len() > 0 {
			b.WriteByte('-')
			prevDash = true
		}
	}
	s := strings.Trim(b.String(), "-")
	if len(s) > 63 {
		s = strings.TrimRight(s[:63], "-")
	}
	return s
}

func cleanProbeSearch(s string) string {
	s = strings.TrimSpace(s)
	if s == "" || len(s) > sources.MaxSearchLen || !utf8.ValidString(s) || strings.ContainsFunc(s, unicode.IsControl) {
		return ""
	}
	return s
}
