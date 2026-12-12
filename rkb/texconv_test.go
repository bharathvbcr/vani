package main

import (
	"strings"
	"testing"
)

func TestSanitizeTeXURL(t *testing.T) {
	cases := []struct {
		name   string
		in     string
		want   string
		wantOK bool
	}{
		{
			name:   "plain https",
			in:     "https://example.com/project",
			want:   "https://example.com/project",
			wantOK: true,
		},
		{
			name:   "plain http",
			in:     "http://example.com/docs",
			want:   "http://example.com/docs",
			wantOK: true,
		},
		{
			name:   "percent encoding fragment and query",
			in:     "https://example.com/a%20b?x=1&y=2#section",
			want:   `https://example.com/a\%20b?x=1&y=2\#section`,
			wantOK: true,
		},
		{
			name:   "brace and backslash injection percent-encoded",
			in:     `https://example.com/}\def\rkbLinkCanary{INJECTED}{`,
			want:   `https://example.com/\%7D\%5Cdef\%5CrkbLinkCanary\%7BINJECTED\%7D\%7B`,
			wantOK: true,
		},
		{
			name:   "newline control char rejected",
			in:     "https://example.com/foo\n\\def\\bad{1}",
			wantOK: false,
		},
		{
			name:   "carriage return rejected",
			in:     "https://example.com/foo\r\\def\\bad{1}",
			wantOK: false,
		},
		{
			name:   "nul byte rejected",
			in:     "https://example.com/foo\x00bar",
			wantOK: false,
		},
		{
			name:   "space rejected",
			in:     "https://example.com/foo bar",
			wantOK: false,
		},
		{
			name:   "non-http scheme rejected",
			in:     "javascript:alert(1)",
			wantOK: false,
		},
		{
			name:   "file scheme rejected",
			in:     "file:///etc/passwd",
			wantOK: false,
		},
		{
			name:   "missing host rejected",
			in:     "https://",
			wantOK: false,
		},
		{
			name:   "malformed escape rejected",
			in:     "https://example.com/100%",
			wantOK: false,
		},
		{
			name:   "malformed port rejected",
			in:     "http://[::1]:badport/",
			wantOK: false,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, ok := sanitizeTeXURL(tc.in)
			if ok != tc.wantOK {
				t.Fatalf("sanitizeTeXURL(%q) ok=%v, want %v (got=%q)", tc.in, ok, tc.wantOK, got)
			}
			if ok && got != tc.want {
				t.Fatalf("sanitizeTeXURL(%q) = %q, want %q", tc.in, got, tc.want)
			}
		})
	}
}

func TestMDToTeXLinkSanitization(t *testing.T) {
	t.Run("valid link with query fragment and percent", func(t *testing.T) {
		in := "See [**docs**](https://example.com/a%20b?x=1&y=2#top) for info."
		got := mdToTeX(in, true)
		want := `See \href{https://example.com/a\%20b?x=1&y=2\#top}{\textbf{docs}} for info.`
		if got != want {
			t.Fatalf("mdToTeX(%q)\n got: %s\nwant: %s", in, got, want)
		}
	})

	t.Run("brace and backslash injection neutralized", func(t *testing.T) {
		in := `See [site](https://example.com/}\def\rkbLinkCanary{INJECTED}{) for details.`
		got := mdToTeX(in, true)
		if strings.Contains(got, `\href{https://example.com/}\def\rkbLinkCanary`) {
			t.Fatalf("raw href injection leaked into output: %s", got)
		}
		if strings.Contains(got, `\def`) {
			t.Fatalf("raw \\def directive leaked into output: %s", got)
		}
		want := `See \href{https://example.com/\%7D\%5Cdef\%5CrkbLinkCanary\%7BINJECTED\%7D\%7B}{site} for details.`
		if got != want {
			t.Fatalf("mdToTeX(%q)\n got: %s\nwant: %s", in, got, want)
		}
	})

	t.Run("control char URL falls back to escPlain", func(t *testing.T) {
		in := "See [site](https://example.com/\n\\def\\rkbLinkCanary{INJECTED}) here."
		got := mdToTeX(in, true)
		if strings.Contains(got, `\href{`) {
			t.Fatalf("control-char URL must fall back to plain text, got: %s", got)
		}
		if strings.Contains(got, `\def`) {
			t.Fatalf("raw \\def directive leaked into fallback output: %s", got)
		}
		if !strings.Contains(got, `\textbackslash{}def`) {
			t.Fatalf("expected escPlain fallback escaping backslash, got: %s", got)
		}
	})

	t.Run("malformed URL falls back to escPlain", func(t *testing.T) {
		in := `See [bad](https://example.com/100%\def\bad{1}) here.`
		got := mdToTeX(in, true)
		if strings.Contains(got, `\href{`) {
			t.Fatalf("malformed URL must fall back to plain text, got: %s", got)
		}
		if strings.Contains(got, `\def`) {
			t.Fatalf("raw \\def directive leaked into fallback output: %s", got)
		}
	})
}
