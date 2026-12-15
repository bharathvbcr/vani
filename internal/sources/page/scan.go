package page

import (
	"fmt"
	"html"
	"strings"

	"github.com/bharathvbcr/Vani/internal/sources/htmlscan"
	"github.com/bharathvbcr/Vani/internal/sources/htmltext"
	"github.com/bharathvbcr/Vani/internal/sources/jsonld"
)

// link is one <a href> found in a page: the raw, unescaped href and the anchor
// text (a title fallback).
type link struct {
	href string
	text string
}

// scanned is everything one pass over a page yields.
type scanned struct {
	links []link
	// ldJSON are the bodies of <script type="application/ld+json"> blocks.
	ldJSON []string
	// title is the plain text of the first <title>.
	title string
	// bodyStart is the offset just past the <body ...> tag, or 0.
	bodyStart int
	// baseHref is the raw, unescaped href of the first <base> that has one,
	// as HTML uses it: relative links resolve against it, not the page URL.
	baseHref string
	hasBase  bool
	// truncated says why the scan stopped before the end of the document: an
	// unterminated comment, tag or quoted value, or a script, style, textarea or
	// title with no closing tag. Empty means the scan read the whole document. Every
	// other field then holds only what came before the stop, so a caller that needs
	// every link must not use them as complete.
	truncated string
}

const (
	maxLDBlocks   = jsonld.MaxBlocks
	maxAnchorText = 2000 // bytes of source scanned for one anchor's text
)

// scanHTML is a small forgiving tokenizer, not a parser. It only needs to find
// anchors, JSON-LD blocks and the title in a DOM dump, and to never mistake
// the inside of a script, style or comment for markup. Page content is
// untrusted: nothing here is executed, and an unterminated construct ends the
// scan rather than being guessed at, with scanned.truncated saying so (a scan
// that stopped early is never a complete one). Work is linear in len(doc).
func scanHTML(doc string) scanned {
	var out scanned
	foreign := 0 // open <svg> and <math> elements around the scan point
	for i := 0; i < len(doc); {
		j := strings.IndexByte(doc[i:], '<')
		if j < 0 {
			break
		}
		i += j
		if strings.HasPrefix(doc[i:], "<!--") {
			next, ok := htmlscan.CommentEnd(doc, i+4)
			if !ok {
				out.truncated = fmt.Sprintf("unterminated comment at byte %d", i)
				break
			}
			i = next
			continue
		}
		if i+1 >= len(doc) || !htmlscan.IsLetter(doc[i+1]) {
			if foreign > 0 && strings.HasPrefix(doc[i:], "</") {
				if n := htmlscan.EndTagName(doc, i+2); n == "svg" || n == "math" {
					foreign--
				}
			}
			i++
			continue
		}
		name, k := htmlscan.TagName(doc, i+1)
		attrs, end, ok := htmlscan.ParseAttrs(doc, k, name == "a" || name == "base" || name == "script")
		if !ok {
			// Unterminated tag or quote: stop rather than guess.
			out.truncated = fmt.Sprintf("unterminated <%s> tag at byte %d", name, i)
			break
		}
		switch name {
		case "svg", "math":
			if !htmlscan.SelfClosed(doc, k, end) {
				foreign++
			}
		case "body":
			if out.bodyStart == 0 {
				out.bodyStart = end
			}
		case "base":
			if href, found := attrs["href"]; found && !out.hasBase {
				out.baseHref, out.hasBase = html.UnescapeString(href), true
			}
		case "a":
			if href, found := attrs["href"]; found {
				stop := end + maxAnchorText
				if stop > len(doc) {
					stop = len(doc)
				}
				text := doc[end:stop]
				if c := htmltext.IndexFold(doc[end:stop], "</a"); c >= 0 {
					text = doc[end : end+c]
				}
				out.links = append(out.links, link{href: html.UnescapeString(href), text: htmltext.Text(text, 200)})
			}
		case "script", "style", "textarea", "title":
			if foreign > 0 && htmlscan.SelfClosed(doc, k, end) {
				// Inside <svg> or <math>, <title/> or <script/> has no body and no
				// closing tag. In HTML it is a start tag: the element runs to its
				// closer, and with none the rest of the document is its body.
				break
			}
			closeAt := htmltext.IndexFold(doc[end:], "</"+name)
			if closeAt < 0 {
				out.truncated = fmt.Sprintf("<%s> at byte %d has no closing tag", name, i)
				return out
			}
			body := doc[end : end+closeAt]
			switch {
			case name == "script" && len(out.ldJSON) < maxLDBlocks &&
				strings.EqualFold(strings.TrimSpace(attrs["type"]), "application/ld+json"):
				out.ldJSON = append(out.ldJSON, body)
			case name == "title" && out.title == "":
				out.title = htmltext.Text(body, 300)
			}
			// Resume at the closing tag so its own ">" is consumed normally.
			end += closeAt
		}
		i = end
	}
	return out
}
