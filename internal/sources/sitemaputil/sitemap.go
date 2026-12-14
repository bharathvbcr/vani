package sitemaputil

import (
	"bytes"
	"context"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"net/url"
	"strings"
	"time"

	"github.com/bharathvbcr/Vani/internal/egress"
	"github.com/bharathvbcr/Vani/internal/sources/page"
	"github.com/bharathvbcr/Vani/internal/sources/srcutil"
)

const (
	// MaxDetails is the default detail request cap per board per run.
	MaxDetails = 150
	// PaceEvery is the default minimum interval between requests on one board.
	PaceEvery = 2 * time.Second
	// PaceBudget bounds total pacing wait time for one board run.
	PaceBudget = 10 * time.Minute

	// MaxSitemapBody bounds one sitemap XML response body (16 MiB).
	MaxSitemapBody = 16 << 20
	// MaxDetailBody bounds one job detail HTML response body (2 MiB).
	MaxDetailBody = 2 << 20
	// MaxEntries bounds total <url> entries read from a sitemap (protocol cap).
	MaxEntries = 50000
	// MaxSitemaps bounds child sitemaps followed from a 1-level <sitemapindex>.
	MaxSitemaps = 20
	// MaxLocLen bounds one sitemap <loc> string (protocol cap).
	MaxLocLen = 2048
	// MaxPlaces bounds the number of places joined into a posting location.
	MaxPlaces = 50
)

// IsGzip reports whether raw starts with the gzip magic header.
func IsGzip(raw []byte) bool {
	return len(raw) >= 2 && raw[0] == 0x1f && raw[1] == 0x8b
}

// CheckTrailingXML verifies that only whitespace, comments, or processing
// instructions follow a sitemap's closing root element.
func CheckTrailingXML(dec *xml.Decoder) error {
	for {
		tok, err := dec.Token()
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return fmt.Errorf("malformed trailing XML: %w", err)
		}
		switch t := tok.(type) {
		case xml.Comment, xml.ProcInst:
		case xml.CharData:
			if len(bytes.TrimSpace(t)) > 0 {
				return errors.New("unexpected text after the closing sitemap element")
			}
		default:
			return errors.New("unexpected content after the closing sitemap element")
		}
	}
}

// ParseOptions configures ParseSitemapXML.
type ParseOptions struct {
	AllowIndex  bool
	MaxEntries  int
	MaxSitemaps int
	ShapeErr    error
}

func (o ParseOptions) shapeErr() error {
	if o.ShapeErr != nil {
		return o.ShapeErr
	}
	return ErrShape
}

func (o ParseOptions) maxEntries() int {
	if o.MaxEntries > 0 {
		return o.MaxEntries
	}
	return MaxEntries
}

func (o ParseOptions) maxSitemaps() int {
	if o.MaxSitemaps > 0 {
		return o.MaxSitemaps
	}
	return MaxSitemaps
}

// ParseSitemapXML parses a <urlset> or <sitemapindex> XML document.
// For <urlset>, it returns trimmed <loc> strings (up to MaxEntries).
// For <sitemapindex> (when AllowIndex is true), it returns deduplicated
// same-host https child sitemap URLs (up to MaxSitemaps).
func ParseSitemapXML(raw []byte, host string, opts ParseOptions) (locs []string, childSitemaps []string, err error) {
	shapeErr := opts.shapeErr()
	if IsGzip(raw) {
		return nil, nil, fmt.Errorf("%w: the sitemap is gzip-compressed, which this source does not read", shapeErr)
	}
	dec := xml.NewDecoder(bytes.NewReader(raw))
	var root xml.StartElement
	for {
		tok, err := dec.Token()
		if errors.Is(err, io.EOF) {
			return nil, nil, fmt.Errorf("%w: empty sitemap", shapeErr)
		}
		if err != nil {
			return nil, nil, fmt.Errorf("%w: sitemap: %v", shapeErr, err)
		}
		if se, ok := tok.(xml.StartElement); ok {
			root = se
			break
		}
	}
	switch root.Name.Local {
	case "urlset":
		urls, err := decodeURLSet(dec, opts.maxEntries(), shapeErr)
		return urls, nil, err
	case "sitemapindex":
		if !opts.AllowIndex {
			return nil, nil, fmt.Errorf("%w: the sitemap is a sitemap index, which this source does not follow", shapeErr)
		}
		children, err := decodeSitemapIndex(dec, host, opts.maxSitemaps(), shapeErr)
		return nil, children, err
	default:
		if opts.AllowIndex {
			return nil, nil, fmt.Errorf("%w: sitemap root is <%s>, want <urlset> or <sitemapindex>", shapeErr, root.Name.Local)
		}
		return nil, nil, fmt.Errorf("%w: the sitemap's root element is <%s>, not <urlset>", shapeErr, root.Name.Local)
	}
}

func decodeURLSet(dec *xml.Decoder, maxEntries int, shapeErr error) ([]string, error) {
	var (
		locs    []string
		entries int
		closed  bool
	)
	for !closed {
		tok, err := dec.Token()
		if err != nil {
			return nil, fmt.Errorf("%w: sitemap: %v", shapeErr, err)
		}
		switch t := tok.(type) {
		case xml.StartElement:
			if t.Name.Local != "url" {
				if err := dec.Skip(); err != nil {
					return nil, fmt.Errorf("%w: sitemap: %v", shapeErr, err)
				}
				continue
			}
			var e struct {
				Loc string `xml:"loc"`
			}
			if err := dec.DecodeElement(&e, &t); err != nil {
				return nil, fmt.Errorf("%w: sitemap: %v", shapeErr, err)
			}
			entries++
			if entries > maxEntries {
				return nil, fmt.Errorf("%w: the sitemap has more than %d entries", shapeErr, maxEntries)
			}
			locs = append(locs, strings.TrimSpace(e.Loc))
		case xml.EndElement:
			closed = true
		}
	}
	if err := CheckTrailingXML(dec); err != nil {
		return nil, fmt.Errorf("%w: sitemap: %v", shapeErr, err)
	}
	return locs, nil
}

func decodeSitemapIndex(dec *xml.Decoder, host string, maxSitemaps int, shapeErr error) ([]string, error) {
	var (
		out     []string
		seen    = map[string]bool{}
		entries int
		closed  bool
	)
	for !closed {
		tok, err := dec.Token()
		if err != nil {
			return nil, fmt.Errorf("%w: sitemap: %v", shapeErr, err)
		}
		switch t := tok.(type) {
		case xml.StartElement:
			if t.Name.Local != "sitemap" {
				if err := dec.Skip(); err != nil {
					return nil, fmt.Errorf("%w: sitemap: %v", shapeErr, err)
				}
				continue
			}
			var e struct {
				Loc string `xml:"loc"`
			}
			if err := dec.DecodeElement(&e, &t); err != nil {
				return nil, fmt.Errorf("%w: sitemap: %v", shapeErr, err)
			}
			entries++
			if entries > maxSitemaps {
				return nil, fmt.Errorf("%w: sitemapindex lists more than %d child sitemaps", shapeErr, maxSitemaps)
			}
			loc := strings.TrimSpace(e.Loc)
			u, perr := url.Parse(loc)
			if perr != nil || u.Scheme != "https" || u.User != nil || u.Port() != "" ||
				!strings.EqualFold(u.Hostname(), host) || len(loc) > MaxLocLen {
				return nil, fmt.Errorf("%w: child sitemap %q is not an https URL on %s", shapeErr, Trunc(loc), host)
			}
			canon := "https://" + host + u.EscapedPath()
			if u.RawQuery != "" {
				canon += "?" + u.RawQuery
			}
			if !seen[canon] {
				seen[canon] = true
				out = append(out, canon)
			}
		case xml.EndElement:
			closed = true
		}
	}
	if err := CheckTrailingXML(dec); err != nil {
		return nil, fmt.Errorf("%w: sitemap: %v", shapeErr, err)
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("%w: empty sitemapindex", shapeErr)
	}
	return out, nil
}

// FetchOptions configures FetchSitemap.
type FetchOptions struct {
	// SitemapPath is the path on host (default "/sitemap.xml").
	SitemapPath string
	// AllowIndex enables 1-level <sitemapindex> expansion.
	AllowIndex  bool
	MaxEntries  int
	MaxSitemaps int
	// Policy, when non-nil, is checked before fetching each child sitemap.
	Policy      *page.RobotsPolicy
	ShapeErr    error
	NotFoundMsg string
}

// FetchSitemap fetches https://{host}{SitemapPath} through d (paced by pace)
// and returns all <loc> entries from the <urlset> or 1-level <sitemapindex>.
// Nested <sitemapindex> files are rejected.
func FetchSitemap(ctx context.Context, d egress.Doer, pace *srcutil.Pacer, host string, opts FetchOptions) ([]string, error) {
	path := opts.SitemapPath
	if path == "" {
		path = "/sitemap.xml"
	}
	parseOpts := ParseOptions{
		AllowIndex:  opts.AllowIndex,
		MaxEntries:  opts.MaxEntries,
		MaxSitemaps: opts.MaxSitemaps,
		ShapeErr:    opts.ShapeErr,
	}
	shapeErr := parseOpts.shapeErr()
	maxEntries := parseOpts.maxEntries()

	if pace != nil {
		if err := pace.Wait(ctx); err != nil {
			return nil, err
		}
	}
	raw, err := srcutil.GetBodyLimit(ctx, d, "https://"+host+path, "application/xml, text/xml", MaxSitemapBody)
	if err != nil {
		if errors.Is(err, srcutil.ErrBoardNotFound) && opts.NotFoundMsg != "" {
			return nil, fmt.Errorf("%w (%s)", err, opts.NotFoundMsg)
		}
		return nil, err
	}
	locs, children, err := ParseSitemapXML(raw, host, parseOpts)
	if err != nil {
		return nil, err
	}
	if len(children) == 0 {
		return locs, nil
	}
	var all []string
	for _, sm := range children {
		if opts.Policy != nil {
			if u, perr := url.Parse(sm); perr == nil {
				p := u.EscapedPath()
				if p == "" {
					p = "/"
				}
				if !opts.Policy.Allows(p) {
					return nil, fmt.Errorf("robots.txt of %s disallows %s", host, p)
				}
			}
		}
		if pace != nil {
			if err := pace.Wait(ctx); err != nil {
				return nil, err
			}
		}
		childRaw, err := srcutil.GetBodyLimit(ctx, d, sm, "application/xml, text/xml", MaxSitemapBody)
		if err != nil {
			return nil, err
		}
		childLocs, _, err := ParseSitemapXML(childRaw, host, ParseOptions{
			AllowIndex: false, // 1-level depth limit
			MaxEntries: maxEntries - len(all),
			ShapeErr:   shapeErr,
		})
		if err != nil {
			if strings.Contains(err.Error(), "sitemap index") {
				return nil, fmt.Errorf("%w: nested sitemapindex is not supported", shapeErr)
			}
			return nil, err
		}
		all = append(all, childLocs...)
		if len(all) > maxEntries {
			return nil, fmt.Errorf("%w: sitemap exceeds %d entries", shapeErr, maxEntries)
		}
	}
	return all, nil
}
