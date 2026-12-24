package main

import (
	"bytes"
	"encoding/json/jsontext"
	"errors"
	"io"
	"path/filepath"
	"slices"
	"strings"
)

// What the demo app shows ends up in a video anyone can watch, and the default
// root and the account's home have the owner's name in them. Every reply the app
// gets goes through a scrubber, which writes the root as shownRoot and the home
// as "~". The app does the same with the paths it holds itself
// (DemoMode.shown, macos/Sources/VaniApplyKit/DemoMode.swift).

const shownRoot = "~/Vani Demo"

// openedPaths are the members whose value is a file or folder the app opens. A
// value that is nothing but a path in the root stays there, or the app could not
// open it; the app shortens it where it shows it.
var openedPaths = []string{"state_dir", "log", "path", "pdf_path", "html_path"}

type scrubber struct{ pairs []scrubPair }

type scrubPair struct{ path, as string }

func newScrubber(l layout) scrubber {
	var s scrubber
	// macOS names one directory two ways: /tmp and /var are links into /private.
	add := func(path, as string) {
		names := []string{path}
		if real, err := filepath.EvalSymlinks(path); err == nil {
			names = append(names, real)
		}
		for _, n := range slices.Clone(names) {
			if short, ok := strings.CutPrefix(n, "/private/"); ok {
				names = append(names, "/"+short)
			}
		}
		for _, n := range names {
			if filepath.IsAbs(n) && len(n) > 1 && !slices.ContainsFunc(s.pairs, func(p scrubPair) bool { return p.path == n }) {
				s.pairs = append(s.pairs, scrubPair{n, as})
			}
		}
	}
	if l.root != "" {
		add(l.root, shownRoot)
	}
	if home, err := accountHome(); err == nil {
		add(home, "~")
	}
	// The longest first: a root inside the home is not to become a path in "~".
	slices.SortStableFunc(s.pairs, func(a, b scrubPair) int { return len(b.path) - len(a.path) })
	return s
}

// text is in with every path of the root or home shortened.
func (s scrubber) text(in string) string {
	for _, p := range s.pairs {
		if !strings.Contains(in, p.path) {
			continue
		}
		var b strings.Builder
		rest := in
		for {
			i := strings.Index(rest, p.path)
			if i < 0 {
				break
			}
			end := i + len(p.path)
			b.WriteString(rest[:i])
			if longerName(rest[end:]) {
				b.WriteString(p.path) // /Users/annabel is not in /Users/anna
			} else {
				b.WriteString(p.as)
			}
			rest = rest[end:]
		}
		b.WriteString(rest)
		in = b.String()
	}
	return in
}

// longerName reports whether rest goes on with the same file name, so the path
// before it was only the start of another one.
func longerName(rest string) bool {
	word := func(c byte) bool {
		return c == '_' || c == '-' || c >= 0x80 || '0' <= c && c <= '9' || 'a' <= c && c <= 'z' || 'A' <= c && c <= 'Z'
	}
	if rest == "" {
		return false
	}
	return word(rest[0]) || rest[0] == '.' && len(rest) > 1 && word(rest[1])
}

// reply is one JSON reply, or text, with its paths shortened. JSON is changed
// inside its strings only and every other byte stays as it was. Member names stay
// too: none of vani's is a path.
func (s scrubber) reply(raw []byte) []byte {
	if !slices.ContainsFunc(s.pairs, func(p scrubPair) bool { return bytes.Contains(raw, []byte(p.path)) }) {
		return raw
	}
	if out, ok := s.json(raw); ok {
		return out
	}
	return []byte(s.text(string(raw)))
}

func (s scrubber) json(raw []byte) (_ []byte, ok bool) {
	if t := bytes.TrimSpace(raw); len(t) == 0 || !bytes.ContainsRune([]byte(`{["`), rune(t[0])) {
		return nil, false
	}
	dec := jsontext.NewDecoder(bytes.NewReader(raw), jsontext.AllowDuplicateNames(true), jsontext.AllowInvalidUTF8(true))
	var out []byte
	var names []string // the member each open object or array is the value of
	name, done := "", 0
	for {
		if dec.PeekKind() != '"' {
			tok, err := dec.ReadToken()
			if errors.Is(err, io.EOF) {
				return append(out, raw[done:]...), true
			}
			if err != nil {
				return nil, false
			}
			switch tok.Kind() {
			case '{', '[':
				names = append(names, name)
			case '}', ']':
				name, names = names[len(names)-1], names[:len(names)-1]
			}
			continue
		}
		val, err := dec.ReadValue()
		if err != nil {
			return nil, false
		}
		end := int(dec.InputOffset())
		start := end - len(val)
		str, err := jsontext.AppendUnquote(nil, val)
		if err != nil {
			return nil, false
		}
		if kind, n := dec.StackIndex(dec.StackDepth()); kind == '{' && n%2 == 1 {
			name = string(str)
			continue
		}
		short := s.text(string(str))
		if short == string(str) || s.opened(name, string(str)) {
			continue
		}
		quoted, err := jsontext.AppendQuote(nil, short)
		if err != nil {
			return nil, false
		}
		out = append(append(out, raw[done:start]...), quoted...)
		done = end
	}
}

// opened reports whether value is a path in the root that the app opens.
func (s scrubber) opened(name, value string) bool {
	return slices.Contains(openedPaths, name) && !strings.ContainsAny(value, "\n\r") && slices.ContainsFunc(s.pairs, func(p scrubPair) bool {
		return p.as == shownRoot && (value == p.path || strings.HasPrefix(value, p.path+"/"))
	})
}

// writer scrubs what is written to w. A scripted command writes one whole reply
// at a time.
func (s scrubber) writer(w io.Writer) io.Writer { return scrubWriter{s, w} }

type scrubWriter struct {
	s scrubber
	w io.Writer
}

func (w scrubWriter) Write(p []byte) (int, error) {
	if _, err := w.w.Write(w.s.reply(p)); err != nil {
		return 0, err
	}
	return len(p), nil
}
