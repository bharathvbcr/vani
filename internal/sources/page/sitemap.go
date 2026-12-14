package page

import (
	"bytes"
	"context"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"unicode"

	"github.com/bharathvbcr/Vani/internal/egress"
	"github.com/bharathvbcr/Vani/internal/posting"
	"github.com/bharathvbcr/Vani/internal/sources/srcutil"
)

const (
	// MaxDetails is the default per-run browser detail load cap for
	// sitemap-seeded page boards. At MaxInterval (10 s), 50 rendered pages
	// leave comfortable headroom inside BoardTimeout (15 min).
	MaxDetails = 50

	maxSitemapBody    = 16 << 20
	maxSitemapEntries = 50000
	maxChildSitemaps  = 20
	maxSitemapLocLen  = 2048
)

var (
	// ErrRobotsDisallowed means the host's robots.txt forbids Vani from
	// fetching the sitemap or one of the discovered job detail paths.
	ErrRobotsDisallowed = errors.New("page: robots.txt disallows path")

	// ErrSitemapShape means the XML sitemap is empty, malformed, oversized,
	// or leaves the board's host.
	ErrSitemapShape = errors.New("page: unexpected sitemap")
)

// checkSitemapRobots fetches https://host/robots.txt once through d, enforces
// Crawl-delay <= MaxInterval, and verifies sitemapURL's path is permitted for
// Vani. It returns the raw robots.txt body and whether one was found so job
// detail paths can be verified against the same policy before launching
// Lightpanda.
func checkSitemapRobots(ctx context.Context, d egress.Doer, host, sitemapURL string) (body []byte, found bool, err error) {
	body, found, err = readRobots(ctx, d, host, robotsTimeout, "whether it permits this sitemap and its postings is unknown")
	if err != nil || !found {
		return body, found, err
	}
	secs, err := parseCrawlDelay(body, robotsAgent)
	if err != nil {
		return nil, false, fmt.Errorf("page: robots.txt for %s: %w", host, err)
	}
	if secs > MaxInterval.Seconds() {
		return nil, false, fmt.Errorf("%w: %s asks %gs, the cap is %s; its pages are not fetched", ErrCrawlDelayTooLong, host, secs, MaxInterval)
	}
	if err := checkRobotsPath(body, found, host, sitemapURL); err != nil {
		return nil, false, err
	}
	return body, found, nil
}

func checkRobotsPath(body []byte, found bool, host, rawURL string) error {
	if !found {
		return nil
	}
	p := urlPathForRobots(rawURL)
	if !parseAllowed(body, robotsAgent, p) {
		return fmt.Errorf("%w: %s on %s", ErrRobotsDisallowed, p, host)
	}
	return nil
}

func urlPathForRobots(rawURL string) string {
	u, err := url.Parse(rawURL)
	if err != nil || u.EscapedPath() == "" {
		return "/"
	}
	return u.EscapedPath()
}

// fetchSitemapTargets reads sitemapURL (and any child sitemaps in a 1-level
// <sitemapindex>) through d, filters matching same-host URLs by pattern, and
// checks every discovered posting path against robots.txt before returning.
func fetchSitemapTargets(
	ctx context.Context,
	d egress.Doer,
	listURL, sitemapURL string,
	pattern *regexp.Regexp,
	robotsBody []byte,
	robotsFound bool,
) ([]target, error) {
	host, err := targetHost(listURL)
	if err != nil {
		return nil, err
	}
	raw, err := getSitemapXML(ctx, d, sitemapURL)
	if err != nil {
		return nil, err
	}
	locs, childSitemaps, err := parseSitemapXML(raw, listURL)
	if err != nil {
		return nil, err
	}
	if len(childSitemaps) > 0 {
		if len(childSitemaps) > maxChildSitemaps {
			return nil, fmt.Errorf("%w: sitemapindex lists %d child sitemaps, over the %d limit", ErrSitemapShape, len(childSitemaps), maxChildSitemaps)
		}
		for _, child := range childSitemaps {
			if err := ctx.Err(); err != nil {
				return nil, err
			}
			if err := checkRobotsPath(robotsBody, robotsFound, host, child); err != nil {
				return nil, err
			}
			childRaw, err := getSitemapXML(ctx, d, child)
			if err != nil {
				return nil, err
			}
			childLocs, nested, err := parseSitemapXML(childRaw, listURL)
			if err != nil {
				return nil, err
			}
			if len(nested) > 0 {
				return nil, fmt.Errorf("%w: nested sitemapindex is not supported", ErrSitemapShape)
			}
			locs = append(locs, childLocs...)
			if len(locs) > maxSitemapEntries {
				return nil, fmt.Errorf("%w: sitemap exceeds %d entries", ErrSitemapShape, maxSitemapEntries)
			}
		}
	}

	seen := make(map[string]bool, len(locs))
	out := make([]target, 0, len(locs))
	for _, loc := range locs {
		u, err := url.Parse(strings.TrimSpace(loc))
		if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Hostname() == "" {
			continue
		}
		upgradeHTTP(u)
		canon, err := posting.CanonicalURL(u.String())
		if err != nil {
			continue
		}
		if !sameHostPort(listURL, canon) || !pattern.MatchString(canon) || seen[canon] {
			continue
		}
		if _, err := fetchableURL("posting link", canon); err != nil {
			return nil, err
		}
		seen[canon] = true
		out = append(out, target{canon: canon})
	}
	if len(out) == 0 {
		return nil, errors.New("page: no link in sitemap matched link_pattern; refusing to report an empty board")
	}
	if err := srcutil.CheckCount(len(out)); err != nil {
		return nil, err
	}
	for _, t := range out {
		if err := checkRobotsPath(robotsBody, robotsFound, host, t.canon); err != nil {
			return nil, err
		}
	}
	return out, nil
}

func getSitemapXML(ctx context.Context, d egress.Doer, rawURL string) ([]byte, error) {
	hdr := http.Header{
		"User-Agent": {UserAgent},
		"Accept":     {"application/xml, text/xml"},
	}
	x, err := srcutil.GetExchange(ctx, d, rawURL, hdr, "", maxSitemapBody, func(code int) bool {
		return code >= 200 && code < 300
	})
	if err != nil {
		return nil, fmt.Errorf("page: fetching sitemap %s: %w", rawURL, err)
	}
	return x.Body, nil
}

func parseSitemapXML(raw []byte, listURL string) (locs []string, children []string, err error) {
	dec := xml.NewDecoder(bytes.NewReader(raw))
	var root string
	for {
		tok, err := dec.Token()
		if err == io.EOF {
			return nil, nil, fmt.Errorf("%w: empty sitemap", ErrSitemapShape)
		}
		if err != nil {
			return nil, nil, fmt.Errorf("%w: %v", ErrSitemapShape, err)
		}
		if se, ok := tok.(xml.StartElement); ok {
			root = se.Name.Local
			break
		}
	}
	switch root {
	case "urlset":
		locs, err = parseSitemapURLSet(raw)
		return locs, nil, err
	case "sitemapindex":
		children, err = parseSitemapIndexXML(raw, listURL)
		return nil, children, err
	default:
		return nil, nil, fmt.Errorf("%w: sitemap root is <%s>, want <urlset> or <sitemapindex>", ErrSitemapShape, root)
	}
}

func parseSitemapIndexXML(raw []byte, listURL string) ([]string, error) {
	var idx struct {
		Sitemaps []struct {
			Loc string `xml:"loc"`
		} `xml:"sitemap"`
	}
	if err := xml.Unmarshal(raw, &idx); err != nil {
		return nil, fmt.Errorf("%w: %v", ErrSitemapShape, err)
	}
	if len(idx.Sitemaps) == 0 {
		return nil, fmt.Errorf("%w: empty sitemapindex", ErrSitemapShape)
	}
	if len(idx.Sitemaps) > maxChildSitemaps {
		return nil, fmt.Errorf("%w: sitemapindex has %d sitemaps, over %d", ErrSitemapShape, len(idx.Sitemaps), maxChildSitemaps)
	}
	seen := make(map[string]bool, len(idx.Sitemaps))
	out := make([]string, 0, len(idx.Sitemaps))
	for _, sm := range idx.Sitemaps {
		loc := strings.TrimSpace(sm.Loc)
		if len(loc) > maxSitemapLocLen {
			return nil, fmt.Errorf("%w: child sitemap URL exceeds %d bytes", ErrSitemapShape, maxSitemapLocLen)
		}
		u, err := url.Parse(loc)
		if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.User != nil || u.Hostname() == "" {
			return nil, fmt.Errorf("%w: child sitemap %q is not an https URL", ErrSitemapShape, loc)
		}
		upgradeHTTP(u)
		canon, err := fetchableURL("child sitemap", u.String())
		if err != nil {
			return nil, fmt.Errorf("%w: %v", ErrSitemapShape, err)
		}
		if !sameHostPort(listURL, canon) {
			return nil, fmt.Errorf("%w: child sitemap %q leaves board host", ErrSitemapShape, canon)
		}
		if !seen[canon] {
			seen[canon] = true
			out = append(out, canon)
		}
	}
	return out, nil
}

func parseSitemapURLSet(raw []byte) ([]string, error) {
	dec := xml.NewDecoder(bytes.NewReader(raw))
	var locs []string
	entries := 0
	for {
		tok, err := dec.Token()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, fmt.Errorf("%w: %v", ErrSitemapShape, err)
		}
		se, ok := tok.(xml.StartElement)
		if !ok || se.Name.Local != "url" {
			continue
		}
		entries++
		if entries > maxSitemapEntries {
			return nil, fmt.Errorf("%w: sitemap exceeds %d entries", ErrSitemapShape, maxSitemapEntries)
		}
		var entry struct {
			Loc string `xml:"loc"`
		}
		if err := dec.DecodeElement(&entry, &se); err != nil {
			return nil, fmt.Errorf("%w: %v", ErrSitemapShape, err)
		}
		loc := strings.TrimSpace(entry.Loc)
		if loc == "" || len(loc) > maxSitemapLocLen {
			continue
		}
		locs = append(locs, loc)
	}
	return locs, nil
}

// slugTitleFromURL extracts a human-readable title hint from a posting URL
// slug (for example, "/job/Senior-Staff-Engineer/12345/" -> "Senior Staff Engineer")
// for listing-time prefiltering. Returns "" when no non-numeric slug segment exists.
func slugTitleFromURL(rawURL string) string {
	u, err := url.Parse(rawURL)
	if err != nil {
		return ""
	}
	segs := strings.Split(strings.Trim(u.Path, "/"), "/")
	for i := len(segs) - 1; i >= 0; i-- {
		seg := strings.TrimSpace(segs[i])
		if seg == "" || strings.EqualFold(seg, "job") || strings.EqualFold(seg, "jobs") || strings.EqualFold(seg, "apply") {
			continue
		}
		if unesc, err := url.PathUnescape(seg); err == nil {
			seg = unesc
		}
		// Skip pure numeric or short code segments (e.g. "12345", "12345-en_US").
		letters := 0
		for _, r := range seg {
			if unicode.IsLetter(r) {
				letters++
			}
		}
		if letters < 4 || !strings.ContainsAny(seg, "-_ ") {
			continue
		}
		cleaned := strings.NewReplacer("-", " ", "_", " ").Replace(seg)
		return strings.Join(strings.Fields(cleaned), " ")
	}
	return ""
}
