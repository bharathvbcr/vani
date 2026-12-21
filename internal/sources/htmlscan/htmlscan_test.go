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

func TestWalkLinearOverManyComments(t *testing.T) {
	unit := "<!--a--!>"
	doc := strings.Repeat(unit, (1<<20)/len(unit)) + `<script src="https://boards.greenhouse.io/embed/job_board/js?for=acme"></script>`
	start := time.Now()
	var gotSrc string
	truncated := Walk(doc, func(name string) bool { return name == "script" }, func(tag Tag) {
		if tag.Name == "script" {
			gotSrc = tag.Attrs["src"]
		}
	})
	if took := time.Since(start); took > 2*time.Second {
		t.Fatalf("Walk over 1 MiB comments took %v; want linear time", took)
	}
	if truncated != "" {
		t.Fatalf("Walk truncated = %q, want empty", truncated)
	}
	if gotSrc != "https://boards.greenhouse.io/embed/job_board/js?for=acme" {
		t.Fatalf("script src = %q, want greenhouse embed URL", gotSrc)
	}
}

func TestWalkQuotedAngleBracketsAndKeepAttrs(t *testing.T) {
	doc := `<div data-expr="a>b"></div><iframe title="1>0" data-s='2>1' src="https://boards.greenhouse.io/acme"></iframe>`
	var visited []Tag
	truncated := Walk(doc, func(name string) bool { return name == "iframe" }, func(tag Tag) {
		visited = append(visited, tag)
	})
	if truncated != "" {
		t.Fatalf("Walk truncated = %q, want empty", truncated)
	}
	if len(visited) != 2 {
		t.Fatalf("visited %d tags, want 2: %+v", len(visited), visited)
	}
	if visited[0].Name != "div" || visited[0].Attrs != nil {
		t.Errorf("div tag = %+v, want nil Attrs when keepAttrs returns false", visited[0])
	}
	if visited[1].Name != "iframe" || visited[1].Attrs["src"] != "https://boards.greenhouse.io/acme" {
		t.Errorf("iframe tag = %+v, want src preserved across quoted '>'", visited[1])
	}
}

func TestWalkForeignSVGAndMathSelfClosing(t *testing.T) {
	doc := `<svg><svg><title/><script src="https://example.com/a.js"/></svg><title>nested</title></svg><math><title/></math><a href="/jobs">Jobs</a>`
	var names []string
	var href string
	truncated := Walk(doc, func(name string) bool { return name == "a" || name == "script" }, func(tag Tag) {
		names = append(names, tag.Name)
		if tag.Name == "a" {
			href = tag.Attrs["href"]
		}
	})
	if truncated != "" {
		t.Fatalf("Walk truncated = %q, want empty", truncated)
	}
	if href != "/jobs" {
		t.Fatalf("href = %q, want /jobs (names=%v)", href, names)
	}

	// Outside <svg>/<math>, <title/> is not self-closing in HTML and must report unclosed.
	if trunc := Walk(`<title/><a href="/jobs">Jobs</a>`, nil, nil); !strings.Contains(trunc, "<title>") {
		t.Fatalf("HTML-mode <title/> truncated = %q, want unclosed <title>", trunc)
	}
}

func TestWalkRawtextSkipping(t *testing.T) {
	doc := `<head><title>Acme &amp; Co</title><style>.a > b { content: "<iframe src=https://evil.example>"; }</style></head>` +
		`<body><textarea><script src="https://evil.example/a.js"></script></textarea>` +
		`<script src="https://jobs.ashbyhq.com/acme/embed">const x = "<link rel=canonical href=https://evil.example>";</script>` +
		`<iframe src="https://boards.greenhouse.io/acme"></iframe></body>`
	var seen []string
	var titleBody, scriptSrc, iframeSrc string
	truncated := Walk(doc, func(name string) bool { return name == "script" || name == "iframe" || name == "link" }, func(tag Tag) {
		seen = append(seen, tag.Name)
		switch tag.Name {
		case "title":
			titleBody = tag.Body
		case "script":
			scriptSrc = tag.Attrs["src"]
		case "iframe":
			iframeSrc = tag.Attrs["src"]
		case "link":
			t.Errorf("unexpected <link> visited inside rawtext: %+v", tag)
		}
	})
	if truncated != "" {
		t.Fatalf("Walk truncated = %q, want empty", truncated)
	}
	if titleBody != "Acme &amp; Co" {
		t.Errorf("titleBody = %q, want %q", titleBody, "Acme &amp; Co")
	}
	if scriptSrc != "https://jobs.ashbyhq.com/acme/embed" {
		t.Errorf("scriptSrc = %q, want ashby embed URL", scriptSrc)
	}
	if iframeSrc != "https://boards.greenhouse.io/acme" {
		t.Errorf("iframeSrc = %q, want greenhouse iframe URL", iframeSrc)
	}
	if len(seen) != 7 {
		t.Errorf("seen tags = %v, want 7 (head, title, style, body, textarea, script, iframe)", seen)
	}
}

func TestWalkTruncated(t *testing.T) {
	cases := []struct {
		name string
		doc  string
		want string
	}{
		{"unterminated comment", `<div><!-- never closes`, "unterminated comment"},
		{"unterminated tag", `<script src="https://example.com/a.js"`, "unterminated <script> tag"},
		{"unterminated double quote", `<iframe src="https://example.com`, "unterminated <iframe> tag"},
		{"unterminated single quote", `<iframe src='https://example.com`, "unterminated <iframe> tag"},
		{"unclosed script", `<script src="https://example.com/a.js">var x = 1;`, "<script> at byte 0 has no closing tag"},
		{"unclosed style", `<style>body {}`, "<style> at byte 0 has no closing tag"},
		{"unclosed textarea", `<textarea>hello`, "<textarea> at byte 0 has no closing tag"},
		{"unclosed title", `<title>Acme`, "<title> at byte 0 has no closing tag"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := Walk(tc.doc, func(string) bool { return true }, nil)
			if !strings.Contains(got, tc.want) {
				t.Errorf("Walk(%q) truncated = %q, want substring %q", tc.doc, got, tc.want)
			}
		})
	}
}
