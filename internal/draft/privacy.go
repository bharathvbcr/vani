package draft

import (
	"strings"
	"unicode/utf8"

	"github.com/bharathvbcr/Vani/internal/decide/fieldtriage"
)

const (
	contactReadWindow = fieldtriage.MaxLabelRunes
	contactReadStep   = contactReadWindow / 2
)

// windowedContactShape applies fieldtriage.ContactShape across overlapping
// windows of s up to MaxPostingRunes. Invalid UTF-8 or text longer than
// MaxPostingRunes fails closed (returns true).
func windowedContactShape(s string) bool {
	if !utf8.ValidString(s) {
		return true
	}
	r := []rune(s)
	if len(r) <= contactReadWindow {
		return fieldtriage.ContactShape(s)
	}
	if len(r) > MaxPostingRunes {
		return true
	}
	for start := 0; ; start += contactReadStep {
		end := min(start+contactReadWindow, len(r))
		if fieldtriage.ContactShape(string(r[start:end])) {
			return true
		}
		if end == len(r) {
			return false
		}
	}
}

// leaksPostingLine reports whether a posting line (or company/title) holds an
// email/phone shape or an owner identifying word. Ordinary company URLs are
// allowed (ContactShape excludes urlShapeRE).
func leaksPostingLine(line string, hasIdent func(string) bool) bool {
	if windowedContactShape(line) {
		return true
	}
	return hasIdent != nil && hasIdent(line)
}

// leaksPersonalText reports whether a question label or choice option holds a
// contact shape (email, URL, phone) or an owner identifying word, or is
// unreadable (invalid UTF-8 or over fieldtriage.MaxLabelRunes).
func leaksPersonalText(s string, hasIdent func(string) bool) bool {
	if fieldtriage.PersonalShape(s) {
		return true
	}
	return hasIdent != nil && hasIdent(s)
}

var postingLineEnds = strings.NewReplacer("\r\n", "\n", "\r", "\n")

// scrubPostingLines drops any line matching windowedContactShape or owner
// identifying words before untrusted posting text enters a prompt.
func scrubPostingLines(desc string, hasIdent func(string) bool) string {
	if desc == "" {
		return ""
	}
	lines := strings.Split(postingLineEnds.Replace(desc), "\n")
	kept := make([]string, 0, len(lines))
	for _, line := range lines {
		if leaksPostingLine(line, hasIdent) {
			continue
		}
		kept = append(kept, line)
	}
	return strings.Join(kept, "\n")
}

// scrubJob scrubs company, title, and description lines of untrusted posting text.
func scrubJob(job Job, hasIdent func(string) bool) Job {
	if job.Company != "" && leaksPostingLine(job.Company, hasIdent) {
		job.Company = ""
	}
	if job.Title != "" && leaksPostingLine(job.Title, hasIdent) {
		job.Title = ""
	}
	job.Description = scrubPostingLines(job.Description, hasIdent)
	return job
}

var personalWordSeps = strings.NewReplacer("_", " ", "-", " ", ".", " ")

// hasPersonalWord checks whether text contains a personalRE word without being
// masked by a Consent+essayPromptRE exception.
func hasPersonalWord(text string) bool {
	if !utf8.ValidString(text) || utf8.RuneCountInString(text) > fieldtriage.MaxLabelRunes {
		return true
	}
	for _, word := range strings.Fields(personalWordSeps.Replace(text)) {
		if fieldtriage.Sensitive(word) == fieldtriage.Consent {
			continue
		}
		if fieldtriage.Personal(word) {
			return true
		}
	}
	return false
}
