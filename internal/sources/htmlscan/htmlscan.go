// Package htmlscan provides linear-time, comment-aware and quote-aware HTML
// scanning primitives shared by the page and jsonld tokenizers. Page content
// is untrusted: nothing is executed, work is linear in document length, and
// unterminated constructs report failure rather than guessing.
package htmlscan

import (
	"strings"

	"github.com/bharathvbcr/Vani/internal/sources/htmltext"
)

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
