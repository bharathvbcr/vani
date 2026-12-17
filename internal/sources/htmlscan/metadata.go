package htmlscan

import (
	"errors"
	"fmt"
	"io"
	"strings"

	"golang.org/x/net/html"

	"github.com/bharathvbcr/Vani/internal/sources/htmltext"
)

// Default bounds enforced by ExtractMetadata when MetadataOptions fields are
// zero or negative.
const (
	DefaultMaxBytes           int64 = 2 << 20
	DefaultMaxTokens                = 200_000
	DefaultMaxAnchors               = 10_000
	DefaultMaxAnchorRawBytes        = 2000
	DefaultMaxAnchorTextBytes       = 200
	DefaultMaxTitleBytes            = 300
	DefaultMaxOGSiteNameBytes       = 200
	DefaultMaxURLsPerKind           = 5_000
)

// MetadataOptions configures ExtractMetadata. Zero or negative numeric fields
// fall back to their package defaults.
type MetadataOptions struct {
	// CollectAnchors controls whether <a href> elements and their bounded text
	// are extracted. Active URL resolution leaves this false so job-body links
	// are never exposed to board matching.
	CollectAnchors bool

	MaxBytes           int64
	MaxTokens          int
	MaxAnchors         int
	MaxAnchorRawBytes  int
	MaxAnchorTextBytes int
	MaxTitleBytes      int
	MaxOGSiteNameBytes int
	MaxURLsPerKind     int
}

// AnchorLink is one <a href> link and its normalized, bounded text.
type AnchorLink struct {
	Href string
	Text string
}

// LinkElement is one <link href> element with its rel and type attributes.
type LinkElement struct {
	Href string
	Rel  string
	Type string
}

// PageMetadata holds the metadata and embed URLs extracted from an HTML
// document by ExtractMetadata.
type PageMetadata struct {
	BaseHref   string
	HasBase    bool
	Title      string
	OGSiteName string
	OGURLs     []string
	Links      []LinkElement
	Iframes    []string
	Scripts    []string
	Anchors    []AnchorLink
	Truncated  string
}

type cappedReader struct {
	r      io.Reader
	rem    int64
	capped bool
}

func (c *cappedReader) Read(p []byte) (int, error) {
	if c.rem <= 0 {
		var extra [1]byte
		n, err := c.r.Read(extra[:])
		if n > 0 {
			c.capped = true
			return 0, io.EOF
		}
		if err == nil {
			return 0, nil
		}
		return 0, err
	}
	if int64(len(p)) > c.rem {
		p = p[:c.rem]
	}
	n, err := c.r.Read(p)
	c.rem -= int64(n)
	return n, err
}

// ExtractMetadata streams an HTML document through golang.org/x/net/html's
// WHATWG HTML5 tokenizer with explicit byte, token, and collection caps.
// Attribute values and text nodes are already HTML-unescaped by the tokenizer.
func ExtractMetadata(r io.Reader, opts MetadataOptions) PageMetadata {
	var out PageMetadata
	if r == nil {
		return out
	}

	maxBytes := opts.MaxBytes
	if maxBytes <= 0 {
		maxBytes = DefaultMaxBytes
	}
	maxTokens := opts.MaxTokens
	if maxTokens <= 0 {
		maxTokens = DefaultMaxTokens
	}
	maxAnchors := opts.MaxAnchors
	if maxAnchors <= 0 {
		maxAnchors = DefaultMaxAnchors
	}
	maxAnchorRawBytes := opts.MaxAnchorRawBytes
	if maxAnchorRawBytes <= 0 {
		maxAnchorRawBytes = DefaultMaxAnchorRawBytes
	}
	maxAnchorTextBytes := opts.MaxAnchorTextBytes
	if maxAnchorTextBytes <= 0 {
		maxAnchorTextBytes = DefaultMaxAnchorTextBytes
	}
	maxTitleBytes := opts.MaxTitleBytes
	if maxTitleBytes <= 0 {
		maxTitleBytes = DefaultMaxTitleBytes
	}
	maxOGSiteNameBytes := opts.MaxOGSiteNameBytes
	if maxOGSiteNameBytes <= 0 {
		maxOGSiteNameBytes = DefaultMaxOGSiteNameBytes
	}
	maxURLsPerKind := opts.MaxURLsPerKind
	if maxURLsPerKind <= 0 {
		maxURLsPerKind = DefaultMaxURLsPerKind
	}

	cr := &cappedReader{r: r, rem: maxBytes}
	z := html.NewTokenizer(cr)

	var (
		tokens       int
		foreignDepth int
		inTitle      bool
		titleBuf     strings.Builder
		titleBudget  = 4*maxTitleBytes + 64
		activeAnchor = -1
		anchorBuf    strings.Builder
		inRawSkip    bool
	)

	flushAnchor := func() {
		if activeAnchor < 0 {
			return
		}
		out.Anchors[activeAnchor].Text = htmltext.Plain(anchorBuf.String(), maxAnchorTextBytes)
		activeAnchor = -1
		anchorBuf.Reset()
	}

	for {
		tt := z.Next()
		tokens++
		if tokens > maxTokens {
			out.Truncated = fmt.Sprintf("exceeded %d token limit", maxTokens)
			break
		}

		switch tt {
		case html.ErrorToken:
			err := z.Err()
			if err != nil && !errors.Is(err, io.EOF) {
				out.Truncated = err.Error()
			} else if cr.capped {
				out.Truncated = fmt.Sprintf("exceeded %d byte limit", maxBytes)
			}
			goto done

		case html.StartTagToken, html.SelfClosingTagToken:
			nameBytes, hasAttr := z.TagName()
			isStart := tt == html.StartTagToken
			if foreignDepth > 0 && !isStart {
				z.NextIsNotRawText()
			}
			switch string(nameBytes) {
			case "svg", "math":
				if isStart {
					foreignDepth++
				}
			case "base":
				if !out.HasBase && hasAttr {
					if href, ok := firstAttr(z, "href"); ok {
						out.BaseHref = href
						out.HasBase = true
					}
				}
			case "a":
				if opts.CollectAnchors {
					flushAnchor()
					if hasAttr && len(out.Anchors) < maxAnchors {
						if href, ok := firstAttr(z, "href"); ok {
							out.Anchors = append(out.Anchors, AnchorLink{Href: href})
							if isStart {
								activeAnchor = len(out.Anchors) - 1
								anchorBuf.Reset()
							}
						}
					}
				}
			case "iframe":
				if hasAttr && len(out.Iframes) < maxURLsPerKind {
					if src, ok := firstAttr(z, "src"); ok {
						out.Iframes = append(out.Iframes, src)
					}
				}
			case "script":
				if hasAttr && len(out.Scripts) < maxURLsPerKind {
					if src, ok := firstAttr(z, "src"); ok {
						out.Scripts = append(out.Scripts, src)
					}
				}
				if isStart {
					inRawSkip = true
				}
			case "style":
				if isStart {
					inRawSkip = true
				}
			case "link":
				if hasAttr && len(out.Links) < maxURLsPerKind {
					href, rel, typ, hasHref := readLinkAttrs(z)
					if hasHref {
						out.Links = append(out.Links, LinkElement{
							Href: href,
							Rel:  rel,
							Type: typ,
						})
					}
				}
			case "meta":
				if hasAttr {
					prop, metaName, content := readMetaAttrs(z)
					prop = strings.TrimSpace(prop)
					metaName = strings.TrimSpace(metaName)
					switch {
					case strings.EqualFold(prop, "og:site_name") || strings.EqualFold(metaName, "og:site_name"):
						if out.OGSiteName == "" {
							out.OGSiteName = htmltext.Plain(content, maxOGSiteNameBytes)
						}
					case strings.EqualFold(prop, "og:url") || strings.EqualFold(metaName, "og:url"):
						if len(out.OGURLs) < maxURLsPerKind {
							out.OGURLs = append(out.OGURLs, content)
						}
					}
				}
			case "title":
				if isStart && foreignDepth == 0 && out.Title == "" && !inTitle {
					inTitle = true
					titleBuf.Reset()
				}
			default:
				if activeAnchor >= 0 && !inRawSkip && isAnchorBreakTag(string(nameBytes)) {
					if anchorBuf.Len() > 0 && anchorBuf.Len() < maxAnchorRawBytes {
						anchorBuf.WriteByte(' ')
					}
				}
			}

		case html.EndTagToken:
			nameBytes, _ := z.TagName()
			switch string(nameBytes) {
			case "svg", "math":
				if foreignDepth > 0 {
					foreignDepth--
				}
			case "a":
				if opts.CollectAnchors {
					flushAnchor()
				}
			case "title":
				if inTitle {
					out.Title = htmltext.Plain(titleBuf.String(), maxTitleBytes)
					inTitle = false
					titleBuf.Reset()
				}
			case "script", "style":
				inRawSkip = false
			default:
				if activeAnchor >= 0 && !inRawSkip && isAnchorBreakTag(string(nameBytes)) {
					if anchorBuf.Len() > 0 && anchorBuf.Len() < maxAnchorRawBytes {
						anchorBuf.WriteByte(' ')
					}
				}
			}

		case html.TextToken:
			if inTitle {
				if rem := titleBudget - titleBuf.Len(); rem > 0 {
					txt := z.Text()
					if len(txt) > rem {
						txt = txt[:rem]
					}
					titleBuf.Write(txt)
				}
			}
			if activeAnchor >= 0 && !inRawSkip {
				if rem := maxAnchorRawBytes - anchorBuf.Len(); rem > 0 {
					txt := z.Text()
					if len(txt) > rem {
						txt = txt[:rem]
					}
					anchorBuf.Write(txt)
				}
			}
		}
	}

done:
	if inTitle && out.Title == "" {
		out.Title = htmltext.Plain(titleBuf.String(), maxTitleBytes)
	}
	flushAnchor()
	return out
}

func firstAttr(z *html.Tokenizer, target string) (string, bool) {
	for {
		k, v, more := z.TagAttr()
		if string(k) == target {
			return string(v), true
		}
		if !more {
			return "", false
		}
	}
}

func readLinkAttrs(z *html.Tokenizer) (href, rel, typ string, hasHref bool) {
	var hasRel, hasTyp bool
	for {
		k, v, more := z.TagAttr()
		switch string(k) {
		case "href":
			if !hasHref {
				href = string(v)
				hasHref = true
			}
		case "rel":
			if !hasRel {
				rel = string(v)
				hasRel = true
			}
		case "type":
			if !hasTyp {
				typ = string(v)
				hasTyp = true
			}
		}
		if !more {
			return href, rel, typ, hasHref
		}
	}
}

func readMetaAttrs(z *html.Tokenizer) (prop, name, content string) {
	var hasProp, hasName, hasContent bool
	for {
		k, v, more := z.TagAttr()
		switch string(k) {
		case "property":
			if !hasProp {
				prop = string(v)
				hasProp = true
			}
		case "name":
			if !hasName {
				name = string(v)
				hasName = true
			}
		case "content":
			if !hasContent {
				content = string(v)
				hasContent = true
			}
		}
		if !more {
			return prop, name, content
		}
	}
}

func isAnchorBreakTag(name string) bool {
	switch name {
	case "br", "p", "div", "li", "td", "th", "tr", "h1", "h2", "h3", "h4", "h5", "h6", "section", "article", "header", "footer":
		return true
	default:
		return false
	}
}
