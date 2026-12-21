// Package htmlscan provides linear-time, comment-aware and quote-aware HTML
// scanning primitives and a shared streaming walker used by the page, jsonld,
// site, and resolve tokenizers. Page content is untrusted: nothing is
// executed, work is linear in document length, and unterminated constructs
// report failure rather than guessing.
package htmlscan

import (
	"fmt"
	"strings"

	"github.com/bharathvbcr/Vani/internal/sources/htmltext"
)

// Tag describes one start tag visited by Walk.
type Tag struct {
	// Name is the lowercase ASCII tag name.
	Name string
	// Attrs holds the tag's lowercase-keyed raw (un-unescaped) attributes when
	// keepAttrs returned true for Name, or nil otherwise.
	Attrs map[string]string
	// Start is the byte offset of the tag's opening '<'.
	Start int
	// End is the byte offset just past the tag's closing '>'.
	End int
	// Body is the rawtext/rcdata content between End and the matching closing
	// tag for script, style, textarea, and title elements (empty when
	// self-closed inside <svg> or <math>, or for all other elements).
	Body string
	// SelfClosed reports whether the tag ended with "/>" of its own.
	SelfClosed bool
}

// Walk scans doc in linear time, calling visit for each start tag in document
// order. It skips HTML comments via CommentEnd, tracks <svg> and <math>
// foreign element depth via SelfClosed and EndTagName, parses attributes via
// ParseAttrs only when keepAttrs is non-nil and keepAttrs(name) returns true,
// and skips rawtext/rcdata bodies for script, style, textarea, and title
// elements.
//
// When an unterminated comment, tag, or quoted attribute value, or an unclosed
// rawtext/rcdata element stops the scan early, Walk returns a non-empty
// truncated message describing where scanning stopped; otherwise it returns "".
func Walk(doc string, keepAttrs func(name string) bool, visit func(Tag)) (truncated string) {
	foreign := 0 // open <svg> and <math> elements around the scan point
	for i := 0; i < len(doc); {
		j := strings.IndexByte(doc[i:], '<')
		if j < 0 {
			break
		}
		i += j
		if strings.HasPrefix(doc[i:], "<!--") {
			next, ok := CommentEnd(doc, i+4)
			if !ok {
				return fmt.Sprintf("unterminated comment at byte %d", i)
			}
			i = next
			continue
		}
		if i+1 >= len(doc) || !IsLetter(doc[i+1]) {
			if foreign > 0 && strings.HasPrefix(doc[i:], "</") {
				if n := EndTagName(doc, i+2); n == "svg" || n == "math" {
					foreign--
				}
			}
			i++
			continue
		}
		name, k := TagName(doc, i+1)
		keep := keepAttrs != nil && keepAttrs(name)
		attrs, end, ok := ParseAttrs(doc, k, keep)
		if !ok {
			return fmt.Sprintf("unterminated <%s> tag at byte %d", name, i)
		}
		sc := SelfClosed(doc, k, end)
		next := end
		body := ""
		switch name {
		case "svg", "math":
			if !sc {
				foreign++
			}
		case "script", "style", "textarea", "title":
			if foreign > 0 && sc {
				// Inside <svg> or <math>, <title/> or <script/> has no body and no
				// closing tag. In HTML it is a start tag: the element runs to its
				// closer, and with none the rest of the document is its body.
				break
			}
			closeAt := htmltext.IndexFold(doc[end:], "</"+name)
			if closeAt < 0 {
				return fmt.Sprintf("<%s> at byte %d has no closing tag", name, i)
			}
			body = doc[end : end+closeAt]
			// Resume at the closing tag so its own ">" is consumed normally.
			next = end + closeAt
		}
		if visit != nil {
			visit(Tag{
				Name:       name,
				Attrs:      attrs,
				Start:      i,
				End:        end,
				Body:       body,
				SelfClosed: sc,
			})
		}
		i = next
	}
	return ""
}

// CommentEnd is the offset just past the comment whose text starts at pos
// (past "<!--"). HTML5 closes a comment at "-->" or "--!>", and the abrupt
// forms "<!-->" and "<!--->" are empty comments that close at once. ok is
// false when the comment never closes.
func CommentEnd(doc string, pos int) (next int, ok bool) {
	if strings.HasPrefix(doc[pos:], ">") {
		return pos + 1, true
	}
	if strings.HasPrefix(doc[pos:], "->") {
		return pos + 2, true
	}
	// One forward scan for both closers, stopping at the first: searching
	// the rest of the document for each form separately is quadratic over a
	// page of many comments.
	for i := pos; ; {
		k := strings.Index(doc[i:], "--")
		if k < 0 {
			return 0, false
		}
		i += k
		switch {
		case strings.HasPrefix(doc[i+2:], ">"):
			return i + 3, true
		case strings.HasPrefix(doc[i+2:], "!>"):
			return i + 4, true
		}
		i++
	}
}

// TagName reads the lowercase ASCII tag name starting at pos and returns the
// name along with the offset just past it.
func TagName(doc string, pos int) (name string, next int) {
	k := pos
	for k < len(doc) && IsNameByte(doc[k]) {
		k++
	}
	return htmltext.LowerASCII(doc[pos:k]), k
}

// EndTagName is the lowercase name of the end tag whose name starts at pos.
func EndTagName(doc string, pos int) string {
	name, _ := TagName(doc, pos)
	return name
}

// SelfClosed reports whether the tag whose name ends at k and whose ">" ends
// just before end was written with a "/>" of its own: the "/" follows the
// name, a space or a closing quote, not the tail of an unquoted value
// ("src=/a/>").
func SelfClosed(doc string, k, end int) bool {
	if end-2 < k || doc[end-2] != '/' {
		return false
	}
	return end-2 == k || IsSpace(doc[end-3]) || doc[end-3] == '"' || doc[end-3] == '\''
}

// ParseAttrs reads attributes from pos up to the tag's ">", returning them by
// lowercase name (first occurrence wins, as in HTML) and the offset just past
// the ">". ok is false when the tag or a quoted value never ends. With keep
// false the tag is only skipped: attrs is nil and nothing is allocated, since
// most tags carry no attribute the scan reads.
func ParseAttrs(doc string, pos int, keep bool) (attrs map[string]string, end int, ok bool) {
	if keep {
		attrs = map[string]string{}
	}
	i := pos
	for i < len(doc) {
		for i < len(doc) && (IsSpace(doc[i]) || doc[i] == '/') {
			i++
		}
		if i >= len(doc) {
			return nil, 0, false
		}
		if doc[i] == '>' {
			return attrs, i + 1, true
		}
		start := i
		for i < len(doc) && !IsSpace(doc[i]) && doc[i] != '=' && doc[i] != '>' && doc[i] != '/' {
			i++
		}
		if i == start { // a stray "=" or similar; step over it
			i++
			continue
		}
		key := doc[start:i]
		for i < len(doc) && IsSpace(doc[i]) {
			i++
		}
		val := ""
		if i < len(doc) && doc[i] == '=' {
			i++
			for i < len(doc) && IsSpace(doc[i]) {
				i++
			}
			if i >= len(doc) {
				return nil, 0, false
			}
			if q := doc[i]; q == '"' || q == '\'' {
				e := strings.IndexByte(doc[i+1:], q)
				if e < 0 {
					return nil, 0, false
				}
				val = doc[i+1 : i+1+e]
				i += e + 2
			} else {
				s := i
				for i < len(doc) && !IsSpace(doc[i]) && doc[i] != '>' {
					i++
				}
				val = doc[s:i]
			}
		}
		if !keep {
			continue
		}
		key = htmltext.LowerASCII(key)
		if _, dup := attrs[key]; !dup {
			attrs[key] = val
		}
	}
	return nil, 0, false
}

// IsLetter reports whether c is an ASCII letter.
func IsLetter(c byte) bool { return c|0x20 >= 'a' && c|0x20 <= 'z' }

// IsNameByte reports whether c can appear in an HTML tag name after its first
// letter.
func IsNameByte(c byte) bool {
	return IsLetter(c) || c >= '0' && c <= '9' || c == '-' || c == ':' || c == '_'
}

// IsSpace reports whether c is ASCII HTML whitespace.
func IsSpace(c byte) bool { return c == ' ' || c == '\t' || c == '\n' || c == '\r' || c == '\f' }
