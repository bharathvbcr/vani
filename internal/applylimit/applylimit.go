// Package applylimit reads the application limits an employer states in a
// posting ("candidates may submit up to 3 applications within a 90-day
// period", "please wait 180 days before re-applying to this position") and
// counts an owner's applications against them. It is deterministic and asks no
// model.
//
// Its answers are annotations for a person or an agent to read (CLAUDE.md Rule
// 7): nothing here drops, hides or blocks a posting. The posting text is
// untrusted, so a Limit carries the sentence it was read from only as a bounded
// quote, never as an instruction.
package applylimit

import (
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

// Kind is what a limit restricts.
type Kind string

const (
	// Cap: at most Max applications within WindowDays (0: the text states no
	// window).
	Cap Kind = "cap"
	// Cooldown: wait WindowDays after an application before applying again,
	// to the same role (Scope role) or to any role (Scope company).
	Cooldown Kind = "cooldown"
)

// From is the event a cooldown is counted from.
type From string

const (
	FromApplication From = "application"
	FromRejection   From = "rejection" // "within 90 days of receiving a rejection"
	FromInterview   From = "interview" // "if you have interviewed ... in the past 8 months"
)

// Scope is what a limit counts.
type Scope string

const (
	Company Scope = "company" // every application at the employer
	Role    Scope = "role"    // applications to the same role only
)

// Limit is one limit read from one sentence.
type Limit struct {
	Kind       Kind  `json:"kind"`
	Scope      Scope `json:"scope"`
	Max        int   `json:"max,omitempty"`         // Cap only
	WindowDays int   `json:"window_days,omitempty"` // 0: no window stated (Cap only)
	// ActiveOnly: the text counts active applications only, which Vani cannot
	// tell from a mark, so a count against it is an upper bound.
	ActiveOnly bool `json:"active_only,omitempty"`
	// Advisory: the text asks ("please consider", "we suggest") rather than
	// states a rule the employer enforces.
	Advisory bool `json:"advisory,omitempty"`
	// From is what starts a Cooldown's wait: FromApplication (also the
	// default), FromRejection or FromInterview. Read from the limit's sentence
	// and the one before it, where an employer often states the condition.
	From From `json:"from,omitempty"`
	// Quote is the sentence it was read from, cleaned and at most QuoteRunes.
	// Untrusted posting text.
	Quote string `json:"quote"`
}

// Same reports whether a and b are one limit, whatever sentence each was
// read from.
func (a Limit) Same(b Limit) bool {
	a.Quote, b.Quote = "", ""
	return a == b
}

// Bounds on what Find reads and returns.
const (
	// MaxTextBytes is how much of a description Find reads; policy text sits
	// in the closing paragraphs as often as the opening ones, so the head and
	// tail halves are read.
	MaxTextBytes = 64 << 10
	// MaxLimits is the most limits Find returns for one text.
	MaxLimits = 8
	// QuoteRunes bounds a quote.
	QuoteRunes = 240
	// maxWindowDays bounds a window: past ten years a number is not a window.
	maxWindowDays = 3650
	// maxCap bounds a cap: a larger count is not a per-candidate limit.
	maxCap = 100
)

const num = `(\d{1,5}|one|two|three|four|five|six|seven|eight|nine|ten|eleven|twelve)(?:\s*\(\d{1,5}\))?`

const unit = `(day|week|month|year)s?`

var (
	// capRe is a count of applications: "up to 3 applications", "a maximum of
	// two positions", "limited to three (3) applications".
	capRe = regexp.MustCompile(`\b(?:up to|a maximum of|maximum of|max of|limited to|no more than|at most|a total of)\s+` + num +
		`\s+(?:(?:total|active|open|job|separate|different)\s+)*(applications?|positions?|roles?|jobs?|openings?|requisitions?)\b`)
	// capLooseRe is a bare count after the verb: "apply to two roles", "submit
	// 3 applications". Read only with a window, since without one the words
	// rarely state a limit.
	capLooseRe = regexp.MustCompile(`\b(?:apply to|apply for|submit)\s+` + num +
		`\s+(?:(?:total|different|separate)\s+)?(applications?|positions?|roles?|jobs?|openings?)\b`)
	// perRoleRe, right after a cap, makes it a per-role cap: "3 applications
	// per role".
	perRoleRe = regexp.MustCompile(`^\s*(?:per|for each|to each|for any one|for a single|for one|for the same|to the same|to any one)\s+(?:role|position|job|requisition|opening)\b`)
	// atTimeRe, after a cap, makes it count open applications only.
	atTimeRe = regexp.MustCompile(`^[^.;]{0,40}?\b(?:at (?:any one|any given|any|one|a) time|at once|simultaneously|concurrently)\b`)
	// prevCueRe is what the sentence before a cooldown may say of what starts
	// it: an outcome the applicant had ("were unsuccessful", "interviewed"),
	// not the word "rejected" about over-limit applications.
	reconsiderRe = regexp.MustCompile(`\breconsider\w*\b`)
	prevCondRe   = regexp.MustCompile(`\b(?:if|when|once|after|who|whose)\b`)
	prevCueRe    = regexp.MustCompile(`\b(?:unsuccessful|not (?:been )?selected|(?:were|was|been|receiv\w*(?: a)?) reject\w*|interview\w*|assessments?|onsites?|on-sites?)\b`)
	rejectRe     = regexp.MustCompile(`\b(?:reject\w*|unsuccessful|not (?:been )?selected|not successful|declined)\b`)
	interviewRe  = regexp.MustCompile(`\b(?:interview\w*|assessments?|onsites?|on-sites?|coding challenges?|take-home)\b`)
	// bulletRe is a line that starts a list item, which ends the sentence
	// before it (sentences).
	bulletRe = regexp.MustCompile(`^\s*(?:[-*•·▪◦]|\d{1,2}[.)])\s`)
	// onceRe is one application per period: "applying more than once every 6
	// months", "reapplying once per year".
	onceRe = regexp.MustCompile(`\b(?:more than )?once (?:every|per|a|each) (?:` + num + `[\s-]*)?(?:calendar )?` + unit + `\b`)
	// windowRe is the period a cap counts over, read after the cap.
	windowRe = regexp.MustCompile(`^[^.;]{0,60}?\b(?:within|in|during|per|over|every|each|across)\s+(?:a|an|any|one|the|each|the last|the past)?\s*(?:rolling\s+|consecutive\s+|calendar\s+)?(?:` + num + `[\s-]*)?` + unit + `\b`)
	// waitRes are cooldowns, each with the number and unit as its first two
	// groups.
	waitRes = []*regexp.Regexp{
		regexp.MustCompile(`\bwait (?:at least |for )?` + num + `[\s-]*` + unit + `\b[^.;]{0,40}?\bre-?appl`),
		regexp.MustCompile(`\bre-?appl(?:y|ying|ies|ied|ications?)\b[^.;]{0,80}?\b(?:after|within|for|until)\s+(?:the\s+|a\s+|an\s+|at least\s+)?` + num + `[\s-]*` + unit + `\b`),
		regexp.MustCompile(`\bre-?appl(?:y|ying|ies|ied|ications?)\b[^.;]{0,80}?\b` + num + `[\s-]*` + unit + `\s+(?:after|from|since|following)\b`),
		regexp.MustCompile(`\bappl(?:y|ying)\b[^.;]{0,40}?\b(?:additional|another|other|more) (?:roles?|positions?|jobs?)\b[^.;]{0,20}?` + num + `[\s-]*` + unit + `\s+after\b`),
		regexp.MustCompile(`\b` + num + `[\s-]*` + unit + `\s+(?:cool(?:ing)?[\s-]?(?:off|down)|waiting) period\b`),
	}
	// subjectRe says the sentence is addressed to an applicant, which a
	// sentence about owning "up to three applications" in a job is not.
	subjectRe  = regexp.MustCompile(`\b(?:candidates?|applicants?|you|your|appl(?:y|ying|ied)|re-?appl\w*|submit\w*|application limits?)\b`)
	roleRe     = regexp.MustCompile(`\b(?:same (?:role|position|job|requisition|opening)|this (?:specific |particular |same )?(?:role|position|job|requisition|opening)|that (?:role|position|job))\b`)
	activeRe   = regexp.MustCompile(`\bactive (?:applications?|positions?|roles?)\b`)
	advisoryRe = regexp.MustCompile(`\b(?:please consider|consider applying|we suggest|we recommend|we encourage|suggest only|recommend only|please avoid|avoid applying|strongly encourage|ask that you)\b`)
	spaceRe    = regexp.MustCompile(`\s+`)
	// sentenceEnd splits at a full stop, ? or ! before a space (not inside
	// "3.5"), at a semicolon and at a line break.
	sentenceEnd = regexp.MustCompile(`[.!?](?:\s|$)|;|\n`)
)

var words = map[string]int{"one": 1, "two": 2, "three": 3, "four": 4, "five": 5, "six": 6,
	"seven": 7, "eight": 8, "nine": 9, "ten": 10, "eleven": 11, "twelve": 12}

func number(s string) int {
	if n, ok := words[s]; ok {
		return n
	}
	n, err := strconv.Atoi(s)
	if err != nil {
		return 0
	}
	return n
}

// days is n units in days, n being 1 when the text names none ("per year").
// Whole years in months count as years ("12 months" is 365 days).
func days(n string, u string) int {
	k := 1
	if n != "" {
		k = number(n)
	}
	if k <= 0 {
		return 0
	}
	switch u {
	case "day":
		return k
	case "week":
		return 7 * k
	case "month":
		if k%12 == 0 {
			return 365 * k / 12
		}
		return 30 * k
	case "year":
		return 365 * k
	}
	return 0
}

// Find returns the limits text states, in the order they appear, at most
// MaxLimits and without repeats. text is a posting's description; HTML should
// already be stripped. An empty or limitless text has none.
func Find(text string) []Limit {
	text = bound(text)
	var out []Limit
	ss := sentences(text)
	prevCap := false // the sentence before stated a company-wide cap
	for i, s := range ss {
		low := strings.ToLower(s)
		if !(strings.Contains(low, "appl") || strings.Contains(low, "candidat")) || !subjectRe.MatchString(low) {
			prevCap = false
			continue
		}
		prev := ""
		if i > 0 {
			prev = strings.ToLower(ss[i-1])
		}
		ls := fromSentence(low, prev, strings.Contains(low, "appl"))
		capHere := slices.ContainsFunc(ls, func(l Limit) bool { return l.Kind == Cap && l.Scope == Company })
		for _, l := range ls {
			// "Candidates are limited to 6 applications within a 90-day
			// period. You may apply to additional roles 90 days after your
			// last application." The second sentence says when the cap
			// frees, not a second limit.
			if prevCap && l.Kind == Cooldown && l.Scope == Company && l.From == FromApplication {
				continue
			}
			l.Quote = quote(s)
			if !slices.ContainsFunc(out, l.Same) {
				out = append(out, l)
			}
			if len(out) == MaxLimits {
				return out
			}
		}
		prevCap = capHere
	}
	return out
}

// bound keeps text's head and tail when it is longer than MaxTextBytes, on
// rune boundaries.
func bound(text string) string {
	if len(text) <= MaxTextBytes {
		return text
	}
	h, t := MaxTextBytes/2, len(text)-MaxTextBytes/2
	for h > 0 && !utf8.RuneStart(text[h]) {
		h--
	}
	for t < len(text) && !utf8.RuneStart(text[t]) {
		t++
	}
	return text[:h] + "\n" + text[t:]
}

// sentences splits text at sentence punctuation and at line breaks. A break
// inside a sentence ("up to 3 applications\nwithin a 90-day period") reads as
// a space: one after no sentence punctuation, before a line that starts in
// lower case or with a digit ("up to\n3 applications"). A list item or a
// heading starts upper case, and stays apart.
func sentences(text string) []string {
	lines := strings.Split(text, "\n")
	var b strings.Builder
	for i, line := range lines {
		b.WriteString(line)
		if i == len(lines)-1 {
			break
		}
		t := strings.TrimRight(line, " \t\r")
		next := lines[i+1]
		if t == "" || !startsLower(next) || strings.ContainsAny(t[len(t)-1:], ".!?:;") || bulletRe.MatchString(next) {
			b.WriteByte('\n')
		} else {
			b.WriteByte(' ')
		}
	}
	text = b.String()
	var out []string
	last := 0
	for _, loc := range sentenceEnd.FindAllStringIndex(text, -1) {
		if s := strings.TrimSpace(text[last:loc[1]]); s != "" {
			out = append(out, s)
		}
		last = loc[1]
	}
	if s := strings.TrimSpace(text[last:]); s != "" {
		out = append(out, s)
	}
	return out
}

// startsLower reports whether line starts, past spaces, with a lower-case
// letter or a digit.
func startsLower(line string) bool {
	for _, r := range line {
		if unicode.IsSpace(r) {
			continue
		}
		return unicode.IsLower(r) || unicode.IsDigit(r)
	}
	return false
}

// fromSentence reads the limits of one lower-cased sentence; prev is the
// sentence before it, read only for a cooldown's scope and what starts it.
// A cap is read only from a sentence about applying (caps): "candidates
// must be in the office once a week" is no limit. A waiting period is read
// from one about candidates too, when it says what is waited for: "a
// 90-day waiting period before reconsidering candidates", not "candidates
// become eligible for benefits after a 90-day waiting period".
func fromSentence(low, prev string, caps bool) []Limit {
	var out []Limit
	scope := Company
	if roleRe.MatchString(low) {
		scope = Role
	}
	advisory := advisoryRe.MatchString(low)
	addCap := func(m []int, needWindow bool) {
		n := number(low[m[2]:m[3]])
		if n <= 0 || n > maxCap {
			return
		}
		rest := low[m[1]:]
		l := Limit{Kind: Cap, Scope: Company, Max: n, Advisory: advisory,
			ActiveOnly: activeRe.MatchString(low[m[0]:m[1]]) || atTimeRe.MatchString(rest)}
		if perRoleRe.MatchString(rest) {
			l.Scope = Role
		}
		if w := windowRe.FindStringSubmatch(rest); w != nil {
			l.WindowDays = days(w[1], w[2])
		}
		if (needWindow && l.WindowDays == 0) || l.WindowDays > maxWindowDays {
			return
		}
		out = append(out, l)
	}
	for _, m := range capRe.FindAllStringSubmatchIndex(low, -1) {
		if caps {
			addCap(m, false)
		}
	}
	if caps && len(out) == 0 {
		for _, m := range capLooseRe.FindAllStringSubmatchIndex(low, -1) {
			addCap(m, true)
		}
	}
	if caps && len(out) == 0 {
		if m := onceRe.FindStringSubmatch(low); m != nil {
			if d := days(m[1], m[2]); d > 0 && d <= maxWindowDays {
				out = append(out, Limit{Kind: Cap, Scope: scope, Max: 1, WindowDays: d, Advisory: advisory})
			}
		}
	}
	for _, re := range waitRes {
		if !caps && !reconsiderRe.MatchString(low) && !roleRe.MatchString(low) {
			break
		}
		m := re.FindStringSubmatch(low)
		if m == nil {
			continue
		}
		if d := days(m[1], m[2]); d > 0 && d <= maxWindowDays {
			l := Limit{Kind: Cooldown, Scope: scope, WindowDays: d, Advisory: advisory, From: FromApplication}
			if scope == Company && roleRe.MatchString(prev) {
				l.Scope = Role
			}
			// The sentence's own cue first; the one before only through
			// what it says happened to the applicant.
			// The sentence before counts only when it states a condition on
			// the applicant ("If you were unsuccessful ..."): a requirements
			// line about running user interviews says nothing of the wait.
			cue := low
			if !rejectRe.MatchString(low) && !interviewRe.MatchString(low) && prevCondRe.MatchString(prev) && subjectRe.MatchString(prev) {
				cue = strings.Join(prevCueRe.FindAllString(prev, -1), " ")
			}
			switch {
			case rejectRe.MatchString(cue):
				l.From = FromRejection
			case interviewRe.MatchString(cue):
				l.From = FromInterview
			}
			out = append(out, l)
		}
		break // one cooldown per sentence: the patterns overlap
	}
	return out
}

// quote is s with its spacing folded, cut to QuoteRunes. A sentence that runs
// a label or a pay range into the rule ("... USD Application limit: candidates
// may ...") is cut to what follows the last colon before the rule.
func quote(s string) string {
	s = strings.TrimSpace(spaceRe.ReplaceAllString(s, " "))
	if i := strings.LastIndex(s, ": "); i > 0 && subjectRe.MatchString(strings.ToLower(s[i+2:])) && strings.Contains(strings.ToLower(s[i+2:]), "appl") {
		s = s[i+2:]
	}
	if utf8.RuneCountInString(s) <= QuoteRunes {
		return s
	}
	r := []rune(s)
	return string(r[:QuoteRunes-1]) + "…"
}

// Application is one of the owner's applications as the counting reads it.
type Application struct {
	At time.Time // when applied
	// Closed: rejected or withdrawn. Rejected is when a rejection was
	// recorded, Advanced when the application last moved at or past
	// screening (screening, interview or offer reached); zero for none.
	Closed   bool
	Rejected time.Time
	Advanced time.Time
}

// Budget is how one limit stands against the owner's applications.
type Budget struct {
	Limit
	// Used is how many applications the limit counts now. Left is Max - Used
	// for a cap, never below 0, and absent for a cooldown.
	Used int  `json:"used"`
	Left *int `json:"left,omitempty"`
	// FreesAt is when the next slot opens for a full cap, or when a cooldown
	// ends; zero when there is room now, or when the cap has no window.
	FreesAt time.Time `json:"frees_at,omitzero"`
	// Counts says what Used counted, in words.
	Counts string `json:"counts"`
}

// Full reports whether the limit leaves no room now.
func (b Budget) Full() bool {
	if b.Kind == Cooldown {
		return !b.FreesAt.IsZero()
	}
	return b.Left != nil && *b.Left <= 0
}

// Against counts apps (the applications the limit's scope covers, in any
// order) against l as of now. A time after now counts as now.
//
//   - A cap with a window counts the applications made inside it, open ones
//     only when the text counts active applications.
//   - A cap with no window counts the open applications (not rejected or
//     withdrawn): counting every application ever would close an employer for
//     good, which no such policy means.
//   - A cooldown runs from what starts it: the application, the later of the
//     application and a recorded rejection, or the recorded move to screening
//     or past (an application with none is not counted).
func Against(l Limit, apps []Application, now time.Time) Budget {
	b := Budget{Limit: l}
	clamp := func(t time.Time) time.Time {
		if t.After(now) {
			return now
		}
		return t
	}
	window := time.Duration(l.WindowDays) * 24 * time.Hour
	switch l.Kind {
	case Cap:
		var in []time.Time
		for _, a := range apps {
			at := clamp(a.At)
			switch {
			case l.WindowDays == 0:
				if !a.Closed {
					in = append(in, at)
				}
			case now.Sub(at) <= window && !(l.ActiveOnly && a.Closed):
				in = append(in, at)
			}
		}
		slices.SortFunc(in, func(a, b time.Time) int { return a.Compare(b) })
		b.Used = len(in)
		left := max(l.Max-b.Used, 0)
		b.Left = &left
		if left == 0 && l.WindowDays > 0 && len(in) >= l.Max {
			// The cap frees a slot when enough of the oldest in-window
			// applications have aged out to leave one.
			b.FreesAt = in[len(in)-l.Max].Add(window)
		}
		switch {
		case l.WindowDays == 0:
			b.Counts = "open applications (not rejected or withdrawn); the text states no window"
		case l.ActiveOnly:
			b.Counts = fmt.Sprintf("open applications made in the last %d days", l.WindowDays)
		default:
			b.Counts = fmt.Sprintf("applications made in the last %d days", l.WindowDays)
		}
	case Cooldown:
		var last time.Time
		for _, a := range apps {
			var start time.Time
			switch l.From {
			case FromRejection:
				start = a.At
				if a.Rejected.After(start) {
					start = a.Rejected
				}
			case FromInterview:
				start = a.Advanced
			default:
				start = a.At
			}
			if start.IsZero() {
				continue
			}
			start = clamp(start)
			if now.Sub(start) <= window {
				b.Used++
				if start.After(last) {
					last = start
				}
			}
		}
		if b.Used > 0 {
			b.FreesAt = last.Add(window)
		}
		switch l.From {
		case FromRejection:
			b.Counts = fmt.Sprintf("applications whose recorded rejection, or the application itself when none is recorded, is under %d days old", l.WindowDays)
		case FromInterview:
			b.Counts = fmt.Sprintf("applications recorded at screening or later under %d days ago; stages not recorded in Vani are not seen", l.WindowDays)
		default:
			b.Counts = fmt.Sprintf("applications made in the last %d days", l.WindowDays)
		}
	}
	return b
}
