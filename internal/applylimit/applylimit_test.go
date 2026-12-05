package applylimit

import (
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

// The wordings below are the shapes employers use, as found in postings;
// company names are left out.
func TestFindReadsStatedLimits(t *testing.T) {
	cases := []struct {
		name, text string
		want       []Limit
	}{
		{"cap and same-role cooldown, the owner's example",
			"Please note our application guidelines: Candidates may submit up to 3 total applications within a 90 day period across all open roles. " +
				"If you previously applied for this specific position, please wait 180 days before re-applying to give yourself time to gain new skills or experience.",
			[]Limit{{Kind: Cap, Scope: Company, Max: 3, WindowDays: 90}, {Kind: Cooldown, Scope: Role, WindowDays: 180, From: FromApplication}}},
		{"months", "Application limit: candidates may submit a maximum of 3 applications within a 6-month period.",
			[]Limit{{Kind: Cap, Scope: Company, Max: 3, WindowDays: 180}}},
		{"rolling days and a role cooldown",
			"These limits apply to all roles: candidates may submit up to 5 applications during any rolling 30-day period. Candidates may not reapply to the same role while an application is active or within 90 days of receiving a rejection.",
			[]Limit{{Kind: Cap, Scope: Company, Max: 5, WindowDays: 30}, {Kind: Cooldown, Scope: Role, WindowDays: 90, From: FromRejection}}},
		{"twelve months is a year, advisory", "To get the best candidate experience, please consider applying for a maximum of 3 roles within 12 months.",
			[]Limit{{Kind: Cap, Scope: Company, Max: 3, WindowDays: 365, Advisory: true}}},
		{"no window", "Candidates can apply to a maximum of two positions and will be considered in the order they apply.",
			[]Limit{{Kind: Cap, Scope: Company, Max: 2}}},
		{"active only", "Application guidelines: candidates may submit up to 9 active applications within a 60-day period.",
			[]Limit{{Kind: Cap, Scope: Company, Max: 9, WindowDays: 60, ActiveOnly: true}}},
		{"calendar year in words", "Applicants may submit up to three applications per calendar year across all open roles.",
			[]Limit{{Kind: Cap, Scope: Company, Max: 3, WindowDays: 365}}},
		{"word and digit", "Candidates are limited to three (3) applications within a 30-day period.",
			[]Limit{{Kind: Cap, Scope: Company, Max: 3, WindowDays: 30}}},
		{"in any N days", "Application limit: candidates may submit no more than 3 applications in any 90 days.",
			[]Limit{{Kind: Cap, Scope: Company, Max: 3, WindowDays: 90}}},
		{"once every six months", "You are welcome to reapply, but please avoid applying more than once every six months; you may apply to a specific team.",
			[]Limit{{Kind: Cap, Scope: Company, Max: 1, WindowDays: 180, Advisory: true}}},
		{"cool off", "We welcome you to re-apply after the 8-month cool off period.",
			[]Limit{{Kind: Cooldown, Scope: Company, WindowDays: 240, From: FromApplication}}},
		{"additional roles after", "You may apply to additional roles 90 days after your last application.",
			[]Limit{{Kind: Cooldown, Scope: Company, WindowDays: 90, From: FromApplication}}},
		{"a line break inside the sentence", "Candidates may submit up to 3 applications\nwithin a 90-day period.",
			[]Limit{{Kind: Cap, Scope: Company, Max: 3, WindowDays: 90}}},
		{"per role", "Candidates may submit up to 2 applications per role within a 12-month period.",
			[]Limit{{Kind: Cap, Scope: Role, Max: 2, WindowDays: 365}}},
		{"at a time", "Candidates may have no more than 3 applications at any one time.",
			[]Limit{{Kind: Cap, Scope: Company, Max: 3, ActiveOnly: true}}},
		{"bare count with a window", "Candidates may apply to two roles in any 6-month period.",
			[]Limit{{Kind: Cap, Scope: Company, Max: 2, WindowDays: 180}}},
		{"rejection starts the wait", "Candidates may not reapply to the same role within 90 days of receiving a rejection.",
			[]Limit{{Kind: Cooldown, Scope: Role, WindowDays: 90, From: FromRejection}}},
		{"the condition in the sentence before", "If you have completed an online assessment or interviewed with us in the past 8 months, you are not yet eligible to reapply. We welcome you to re-apply after the 8-month cool off period.",
			[]Limit{{Kind: Cooldown, Scope: Company, WindowDays: 240, From: FromInterview}}},
		{"singular noun", "Candidates may submit a maximum of one application per 30 days.",
			[]Limit{{Kind: Cap, Scope: Company, Max: 1, WindowDays: 30}}},
		{"a cap's reset is not a second limit", "Candidates are limited to 6 applications within a 90-day period, and applications beyond that limit will be automatically rejected. You may apply to additional roles 90 days after your last application.",
			[]Limit{{Kind: Cap, Scope: Company, Max: 6, WindowDays: 90}}},
		{"an unsuccessful outcome in the sentence before", "If you were unsuccessful in a previous application, thank you for your interest. Please wait 6 months before reapplying.",
			[]Limit{{Kind: Cooldown, Scope: Company, WindowDays: 180, From: FromRejection}}},
		{"a waiting period, no 'apply' in the sentence", "Some coding experience (Python)\nPLEASE NOTE: Our policy requires a 90-day waiting period before reconsidering candidates for the same role.\nAbout Us:",
			[]Limit{{Kind: Cooldown, Scope: Role, WindowDays: 90, From: FromApplication}}},
		{"a requirements line before the wait is no condition", "Experience running user interviews and assessments with customers.\nPLEASE NOTE: Our policy requires a 90-day waiting period before reconsidering candidates for the same role.",
			[]Limit{{Kind: Cooldown, Scope: Role, WindowDays: 90, From: FromApplication}}},
		{"a count wrapped onto the next line", "Candidates may submit up to\n3 applications within a 90-day period across all open roles.",
			[]Limit{{Kind: Cap, Scope: Company, Max: 3, WindowDays: 90}}},
		{"a heading line stays apart", "$185,200 - $277,800 USD\nApplication Guidelines\nCandidates may submit up to 9 active applications within a 60-day period.",
			[]Limit{{Kind: Cap, Scope: Company, Max: 9, WindowDays: 60, ActiveOnly: true}}},
		{"reapplications accepted after", "Reapplications to the same role are accepted 90 days after a previous application has been reviewed.",
			[]Limit{{Kind: Cooldown, Scope: Role, WindowDays: 90, From: FromApplication}}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := Find(c.text)
			if len(got) != len(c.want) {
				t.Fatalf("Find = %+v, want %+v", got, c.want)
			}
			for i := range got {
				if !got[i].Same(c.want[i]) {
					t.Errorf("limit %d = %+v, want %+v", i, got[i], c.want[i])
				}
				if folded := strings.Join(strings.Fields(strings.ToLower(c.text)), " "); got[i].Quote == "" || !strings.Contains(folded, strings.ToLower(strings.TrimSuffix(got[i].Quote, "…"))) {
					t.Errorf("quote %q is not from the text", got[i].Quote)
				}
			}
		})
	}
}

// Sentences that look like limits and are not: none may be read as one.
func TestFindQuotesTheRuleNotTheHeading(t *testing.T) {
	got := Find("Strong communication skills\nApplication Guidelines\nCandidates may submit up to 9 active applications within a 60-day period.")
	if len(got) != 1 || got[0].Quote != "Candidates may submit up to 9 active applications within a 60-day period." {
		t.Fatalf("Find = %+v", got)
	}
}

func TestFindIgnoresLookalikes(t *testing.T) {
	for _, s := range []string{
		"",
		"Travel for partner and customer activities up to 50%. For positions in this location, we offer a base pay of $150,000.",
		"Each engineer may be responsible for up to three applications at any given time.",
		"Ability to maintain ownership of up to three applications.",
		"Build and scale applications within the platform ecosystem.",
		"You may write research papers and submit patent applications.",
		"You'll take a weekend roughly once every six to eight weeks.",
		"Once every four weeks, you'll travel to a remote test site.",
		"Reimbursement of up to $500 once every three years for home-office expenses.",
		"If you were not selected, you may reapply when the next recruitment season begins.",
		"Please note that you are not yet eligible to reapply.",
		"Applicants are able to apply to multiple positions, but we encourage you to apply to your top choice.",
		"Candidates may submit up to 500 applications within a 30-day period.",                     // past maxCap
		"You will apply to 3 roles' worth of experience.",                                          // bare count, no window
		"Please submit 2 writing samples within 7 days of the interview.",                          // not applications
		"Engineers apply to 3 projects per quarter.",                                               // no applicant subject
		"Each candidate may submit 2 applications.",                                                // bare count, no window
		"Candidates should have up to 5 years of experience within a 12-month ramp.",               // no application noun
		"The successful candidate must be able to work from our office approximately once a week.", // not about applying
		"Candidates become eligible for benefits after a 90-day waiting period.",                   // a wait, not for reapplying
		"New hires and candidates who join have a 90-day waiting period for health coverage.",
		"Candidates may submit up to 3 applications within a 9999-day period.", // past maxWindowDays
	} {
		if got := Find(s); len(got) != 0 {
			t.Errorf("Find(%q) = %+v, want none", s, got)
		}
	}
}

func TestFindRepeatsAreOneLimit(t *testing.T) {
	s := strings.Repeat("Candidates may submit up to 3 applications within a 90-day period. ", 50)
	if got := Find(s); len(got) != 1 {
		t.Fatalf("Find = %d limits, want 1", len(got))
	}
}

func TestFindBoundsItsOutput(t *testing.T) {
	var b strings.Builder
	for i := 1; i <= 30; i++ {
		b.WriteString("Candidates may submit up to ")
		b.WriteString(strings.Repeat("1", 1))
		b.WriteString(string(rune('0' + i%10)))
		b.WriteString(" applications within a 90-day period. ")
	}
	if got := Find(b.String()); len(got) > MaxLimits {
		t.Fatalf("Find = %d limits, want at most %d", len(got), MaxLimits)
	}
	long := "Application limit: candidates may submit up to 3 applications within a 90-day period, " + strings.Repeat("and more words ", 100)
	got := Find(long)
	if len(got) != 1 || utf8.RuneCountInString(got[0].Quote) > QuoteRunes || !strings.HasSuffix(got[0].Quote, "…") {
		t.Fatalf("long sentence: %+v", got)
	}
	if strings.HasPrefix(got[0].Quote, "Application limit:") {
		t.Errorf("quote keeps the label: %q", got[0].Quote)
	}
}

// A description past MaxTextBytes is read by its head and tail: a limit in
// the closing paragraph is still found, and nothing panics on a cut rune.
func TestFindOversizedText(t *testing.T) {
	filler := strings.Repeat("é", MaxTextBytes) // two bytes a rune: every cut point is tested
	tail := " Candidates may submit up to 3 applications within a 90-day period."
	got := Find(filler + tail)
	if len(got) != 1 || got[0].Max != 3 {
		t.Fatalf("Find = %+v", got)
	}
	if got := Find(string([]byte{0xff, 0xfe}) + tail); len(got) != 1 {
		t.Fatalf("invalid UTF-8 before the rule: %+v", got)
	}
	for _, l := range got {
		if !utf8.ValidString(l.Quote) {
			t.Errorf("quote is not UTF-8: %q", l.Quote)
		}
	}
}

func day(n int) time.Duration { return time.Duration(n) * 24 * time.Hour }

func applied(now time.Time, ago ...int) []Application {
	var out []Application
	for _, d := range ago {
		out = append(out, Application{At: now.Add(-day(d))})
	}
	return out
}

func TestAgainstCap(t *testing.T) {
	now := time.Date(2026, 12, 2, 12, 0, 0, 0, time.UTC)
	l := Limit{Kind: Cap, Max: 3, WindowDays: 90}
	cases := []struct {
		name    string
		ago     []int
		used    int
		left    int
		freesIn int // days from now; -1: zero FreesAt
	}{
		{"none", nil, 0, 3, -1},
		{"room", []int{10, 100}, 1, 2, -1},
		{"full", []int{5, 40, 80}, 3, 0, 10},
		{"over", []int{1, 5, 40, 80}, 4, 0, 50},
		{"edge of the window counts", []int{90, 1, 2}, 3, 0, 0},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			b := Against(l, applied(now, c.ago...), now)
			if b.Used != c.used || b.Left == nil || *b.Left != c.left {
				t.Fatalf("used %d left %v, want %d %d", b.Used, b.Left, c.used, c.left)
			}
			if c.freesIn < 0 {
				if !b.FreesAt.IsZero() || b.Full() {
					t.Fatalf("frees at %v, full %v", b.FreesAt, b.Full())
				}
				return
			}
			if want := now.Add(day(c.freesIn)); !b.FreesAt.Equal(want) || !b.Full() {
				t.Fatalf("frees at %v, want %v (full %v)", b.FreesAt, want, b.Full())
			}
		})
	}
}

// A cap with no window counts open applications only: two old rejections do
// not close the employer for good.
func TestAgainstNoWindowCountsOpenApplications(t *testing.T) {
	now := time.Date(2026, 12, 2, 0, 0, 0, 0, time.UTC)
	l := Limit{Kind: Cap, Max: 2}
	apps := []Application{{At: now.Add(-day(900)), Closed: true}, {At: now.Add(-day(400)), Closed: true}, {At: now.Add(day(3))}}
	b := Against(l, apps, now)
	if b.Used != 1 || *b.Left != 1 || b.Full() || !strings.Contains(b.Counts, "open") {
		t.Fatalf("no window: %+v", b)
	}
	apps = append(apps, Application{At: now.Add(-day(2))})
	if b := Against(l, apps, now); !b.Full() || !b.FreesAt.IsZero() {
		t.Fatalf("two open: %+v", b)
	}
}

func TestAgainstActiveOnlySkipsClosed(t *testing.T) {
	now := time.Date(2026, 12, 2, 0, 0, 0, 0, time.UTC)
	l := Limit{Kind: Cap, Max: 2, WindowDays: 60, ActiveOnly: true}
	apps := []Application{{At: now.Add(-day(5)), Closed: true}, {At: now.Add(-day(6))}}
	if b := Against(l, apps, now); b.Used != 1 || b.Full() {
		t.Fatalf("active only: %+v", b)
	}
}

func TestAgainstCooldown(t *testing.T) {
	now := time.Date(2026, 12, 2, 0, 0, 0, 0, time.UTC)
	l := Limit{Kind: Cooldown, Scope: Role, WindowDays: 180}
	if b := Against(l, applied(now, 200), now); b.Full() || b.Used != 0 || b.Left != nil {
		t.Fatalf("aged out: %+v", b)
	}
	b := Against(l, applied(now, 170, 20), now)
	if !b.Full() || !b.FreesAt.Equal(now.Add(day(160))) || b.Left != nil {
		t.Fatalf("cooldown: %+v", b)
	}
}

// A wait from a rejection runs from the later of the application and the
// rejection; one from an interview counts only applications that got that far.
func TestAgainstCooldownFrom(t *testing.T) {
	now := time.Date(2026, 12, 2, 0, 0, 0, 0, time.UTC)
	rej := Limit{Kind: Cooldown, WindowDays: 90, From: FromRejection}
	apps := []Application{{At: now.Add(-day(120)), Closed: true, Rejected: now.Add(-day(30))}}
	if b := Against(rej, apps, now); !b.Full() || !b.FreesAt.Equal(now.Add(day(60))) {
		t.Fatalf("from rejection: %+v", b)
	}
	if b := Against(rej, applied(now, 120), now); b.Full() {
		t.Fatalf("no rejection recorded, application aged out: %+v", b)
	}
	iv := Limit{Kind: Cooldown, WindowDays: 240, From: FromInterview}
	apps = []Application{{At: now.Add(-day(10))}, {At: now.Add(-day(300)), Advanced: now.Add(-day(200))}}
	b := Against(iv, apps, now)
	if !b.Full() || b.Used != 1 || !b.FreesAt.Equal(now.Add(day(40))) {
		t.Fatalf("from interview: %+v", b)
	}
	if b := Against(iv, applied(now, 1), now); b.Full() {
		t.Fatalf("never interviewed: %+v", b)
	}
}
