package htmlscan

import (
	"strings"
	"testing"
	"time"
)

func TestCommentEnd(t *testing.T) {
	for name, tc := range map[string]struct {
		doc  string
		want int
		ok   bool
	}{
		"standard":        {"<!-- hi -->x", 11, true},
		"bang close":      {"<!-- hi --!>x", 12, true},
		"abrupt empty 1":  {"<!-->x", 5, true},
		"abrupt empty 2":  {"<!--->x", 6, true},
		"earliest closer": {"<!-- a --!> b -->", 11, true},
		"unterminated":    {"<!-- never ends", 0, false},
	} {
		t.Run(name, func(t *testing.T) {
			got, ok := CommentEnd(tc.doc, 4)
			if got != tc.want || ok != tc.ok {
				t.Fatalf("CommentEnd(%q, 4) = (%d, %v), want (%d, %v)", tc.doc, got, ok, tc.want, tc.ok)
			}
		})
	}
}

func TestParseAttrs(t *testing.T) {
	t.Run("quoted angle brackets and first-wins", func(t *testing.T) {
		doc := `<script data-expr="a>b" data-single='c>d' TYPE="application/ld+json" type="text/plain">body`
		name, k := TagName(doc, 1)
		if name != "script" {
			t.Fatalf("TagName = %q, want script", name)
		}
		attrs, end, ok := ParseAttrs(doc, k, true)
		if !ok || doc[end:] != "body" {
			t.Fatalf("ParseAttrs = (%v, %d, %v), rest=%q", attrs, end, ok, doc[end:])
		}
		if attrs["data-expr"] != "a>b" || attrs["data-single"] != "c>d" || attrs["type"] != "application/ld+json" {
			t.Fatalf("unexpected attrs: %+v", attrs)
		}
	})

	t.Run("skip mode allocates no map", func(t *testing.T) {
		doc := `<div data-expr="a>b">rest`
		_, k := TagName(doc, 1)
		attrs, end, ok := ParseAttrs(doc, k, false)
		if !ok || attrs != nil || doc[end:] != "rest" {
			t.Fatalf("ParseAttrs(keep=false) = (%v, %d, %v)", attrs, end, ok)
		}
	})

	t.Run("unterminated tag or quote fails", func(t *testing.T) {
		for _, doc := range []string{`<script`, `<script type="unterminated`, `<script type='unterminated`, `<script type=`} {
			_, k := TagName(doc, 1)
			if _, _, ok := ParseAttrs(doc, k, true); ok {
				t.Errorf("ParseAttrs(%q) = ok, want false", doc)
			}
		}
	})
}

func TestSelfClosed(t *testing.T) {
	for _, tc := range []struct {
		doc  string
		want bool
	}{
		{`<svg/>`, true},
		{`<svg />`, true},
		{`<svg a="1"/>`, true},
		{`<svg a='1'/>`, true},
		{`<svg src=/a/>`, false},
		{`<svg>`, false},
	} {
		_, k := TagName(tc.doc, 1)
		_, end, ok := ParseAttrs(tc.doc, k, false)
		if !ok {
			t.Fatalf("ParseAttrs(%q) failed", tc.doc)
		}
		if got := SelfClosed(tc.doc, k, end); got != tc.want {
			t.Errorf("SelfClosed(%q) = %v, want %v", tc.doc, got, tc.want)
		}
	}
}

// TestCommentEndLinearOverManyComments walks a 1 MiB run of short comments.
// Each call must stop at its own closer rather than search the rest of the
// document for the other closer form, or the walk is quadratic (seconds, not
// milliseconds). It also checks the closer each walk lands on.
func TestCommentEndLinearOverManyComments(t *testing.T) {
	for name, unit := range map[string]string{
		"standard closer":  "<!--a-->",
		"bang closer":      "<!--a--!>",
		"mixed, bang last": "<!--a-- --!>",
	} {
		t.Run(name, func(t *testing.T) {
			doc := strings.Repeat(unit, (1<<20)/len(unit))
			start := time.Now()
			pos, n := 0, 0
			for pos < len(doc) {
				next, ok := CommentEnd(doc, pos+4)
				if !ok || next != pos+len(unit) {
					t.Fatalf("comment %d at %d: CommentEnd = (%d, %v), want (%d, true)", n, pos, next, ok, pos+len(unit))
				}
				pos, n = next, n+1
			}
			if took := time.Since(start); took > 2*time.Second {
				t.Fatalf("walking %d comments took %v; want linear time", n, took)
			}
		})
	}
}

func TestCommentEndEarliestCloser(t *testing.T) {
	for doc, want := range map[string]int{
		"<!-- a --!> b -->": 11,
		"<!-- a --> b --!>": 10,
		"<!-- a --->":       11,
		"<!-- a --!-->":     13,
		"<!-- a -- b -->":   15,
		"<!-- a ---!>":      12,
		"<!-- a -!> b -->":  16,
	} {
		got, ok := CommentEnd(doc, 4)
		if !ok || got != want {
			t.Errorf("CommentEnd(%q, 4) = (%d, %v), want (%d, true)", doc, got, ok, want)
		}
	}
	for _, doc := range []string{"<!-- a --", "<!-- a -!>", "<!-- a --!"} {
		if got, ok := CommentEnd(doc, 4); ok {
			t.Errorf("CommentEnd(%q, 4) = (%d, true), want unterminated", doc, got)
		}
	}
}
