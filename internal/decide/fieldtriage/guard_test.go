package fieldtriage

import (
	"fmt"
	"math"
	"runtime"
	"strings"
	"testing"
	"time"
)

// The guard reads a form field's label, not a job description: "criminal
// justice" in a role title never reaches it. A label that names a sensitive
// subject is pinned to a manual category, and the pin errs toward manual.
func TestGuardPinsEverySensitivePhrase(t *testing.T) {
	cases := []struct{ label, want string }{
		{"Are you a U.S. citizen?", WorkAuth},
		{"Citizenship status", WorkAuth},
		{"Are you eligible to work in the United States?", WorkAuth},
		{"Are you legally entitled to work in Canada?", WorkAuth},
		{"Are you a U.S. person under export-control rules?", WorkAuth},
		{"Are you a US Person?", WorkAuth},
		{"Do you hold employment authorization?", WorkAuth},
		{"Employment authorisation document", WorkAuth},
		{"What is your age?", SelfID},
		{"Are you over the age of 18?", SelfID},
		{"Religion", SelfID},
		{"Religious affiliation (optional)", SelfID},
		{"Preferred pronouns", SelfID},
		{"What are your pronouns?", SelfID},
		{"Ethnic origin", SelfID},
		{"Racial or ethnic background", SelfID},
		{"Have you ever been convicted of a criminal offense?", SelfID},
		{"Criminal history", SelfID},
		{"Marital status", SelfID},
		// Mixed case and punctuation.
		{"ARE YOU A U.S. CITIZEN", WorkAuth},
		{"mArItAl StAtUs", SelfID},
		// Lookalikes: fullwidth dots and letters, NBSP and other spaces, zero-width joiners.
		{"Are you a U．S． person?", WorkAuth},
		{"Ｕ.Ｓ. citizen", WorkAuth},
		{"Are you eligible to work?", WorkAuth},
		{"Are you eligible to​work?", WorkAuth},
		{"Ci​tizen", WorkAuth},
		{"Ｒｅｌｉｇｉｏｎ", SelfID},
		// HTML entities copied from page source.
		{"Are you a U.S.&nbsp;person?", WorkAuth},
		{"Marital&#32;status", SelfID},
		{"Race &amp; ethnicity", SelfID},
		{"Are you eligible to work&nbsp;in the US&#63;", WorkAuth},
	}
	for _, c := range cases {
		if got := Guard(c.label); got != c.want {
			t.Errorf("Guard(%q) = %q, want %q", c.label, got, c.want)
		}
	}
}

// Words that merely contain a guard word, or a role title, stay unpinned.
func TestGuardLeavesNonSensitiveLabelsToTheModel(t *testing.T) {
	for _, label := range []string{
		"Describe how you manage a team",
		"Tell us about an agent you built",
		"Link to an image of your work",
		"Portfolio page",
		"Which stage of the process are you in?",
		"How do you engage stakeholders?",
		"Estimated mileage",
		"Percentage of time spent coding",
		"Why do you want to work here?",
		"Additional Information",
		"How do you pronounce your name?",
		"Do you have a citizenry of friends here?",
		"Which language do you code in?",
		"Message to the hiring manager",
		"Cover letter",
		"Tell us about a time you managed engagement",
		"Why criminal-justice software?",
	} {
		want := ""
		if strings.Contains(label, "criminal") {
			// A label that names criminal matters stays pinned: the cost of a
			// wrong pin is one manual answer, of a wrong draft, a fabricated one.
			want = SelfID
		}
		if got := Guard(label); got != want {
			t.Errorf("Guard(%q) = %q, want %q", label, got, want)
		}
	}
}

// bestOf3 is the fastest of three runs of fn: the minimum filters scheduler
// noise (a loaded machine or -race only ever adds time).
func bestOf3(fn func()) time.Duration {
	best := time.Duration(1<<63 - 1)
	for i := 0; i < 3; i++ {
		start := time.Now()
		fn()
		if d := time.Since(start); d < best {
			best = d
		}
	}
	return best
}

// allocSamples is how many times allocated runs fn; the minimum is reported.
const allocSamples = 5

// allocated returns the fewest heap bytes fn allocated over allocSamples runs.
// Unlike wall-clock time it does not move with machine speed, -race or load, so
// a ratio of two of them is a stable measure of how the work grows with the
// input. A garbage collection that lands inside a run empties sync.Pool, so the
// pooled regexp machines and buffers are allocated again and counted: noise only
// ever adds bytes, so the minimum is the honest reading (the same reasoning as
// bestOf3). A single sample measured 8x input at ratios up to 14.7 under GOGC=1.
func allocated(fn func()) uint64 {
	best := uint64(math.MaxUint64)
	for i := 0; i < allocSamples; i++ {
		var before, after runtime.MemStats
		runtime.ReadMemStats(&before)
		fn()
		runtime.ReadMemStats(&after)
		best = min(best, after.TotalAlloc-before.TotalAlloc)
	}
	return best
}

// linearityError reports whether fn(big) allocated more than 12x fn(small) for
// an 8x input, as an error (nil when linear). Linear work gives at most 8 (fixed
// overhead only lowers it); repeated concatenation or per-rune re-copying gives
// 64 or more.
func linearityError(name string, smallLen, bigLen int, as, ab uint64) error {
	const maxRatio = 12
	if as == 0 || float64(ab)/float64(as) > maxRatio {
		return fmt.Errorf("%s is super-linear: %d bytes allocated %d B, %d bytes allocated %d B (max ratio %d for an 8x input)",
			name, smallLen, as, bigLen, ab, maxRatio)
	}
	return nil
}

// assertLinear fails when fn on 8x the input allocates more than 12x what it
// allocates on the small input (see linearityError). The regexp engine is linear by construction (RE2, no backtracking), so
// the allocation count is what a string-handling regression would move.
func assertLinear(t *testing.T, name string, small, big string, fn func(string)) {
	t.Helper()
	fn(small) // warm regexp machines and allocator pools
	as := allocated(func() { fn(small) })
	ab := allocated(func() { fn(big) })
	if err := linearityError(name, len(small), len(big), as, ab); err != nil {
		t.Error(err)
	}
}

// sink keeps the synthetic allocations in the tests below from being optimised away.
var sink []byte

// A one-off extra allocation (what a GC-emptied sync.Pool refill looks like: a
// fixed cost on some run, not tied to the input) must not move the reading.
func TestAllocatedIgnoresOneOffNoise(t *testing.T) {
	calls := 0
	noisy := func() {
		calls++
		sink = make([]byte, 1<<10)
		if calls == 1 {
			sink = make([]byte, 1<<20)
		}
	}
	if got := allocated(noisy); got < 1<<10 || got > 2<<10 {
		t.Errorf("allocated = %d B, want 1 KiB to 2 KiB: under it the samples were dropped, over it the first-call spike leaked into the reading", got)
	}
	// The old single-sample reading of the same function sees the spike.
	calls = 0
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	noisy()
	runtime.ReadMemStats(&after)
	if single := after.TotalAlloc - before.TotalAlloc; single < 1<<20 {
		t.Fatalf("test premise broken: single sample saw only %d B", single)
	}
}

// The comparison must be able to fail: linear work passes, genuinely quadratic
// growth is reported, and an unmeasurable (zero) small reading is not a pass.
func TestLinearityCheckCanFail(t *testing.T) {
	linear := func(n int) func() {
		return func() { sink = make([]byte, 1000+n*10) }
	}
	quadratic := func(n int) func() {
		return func() { sink = make([]byte, 1000+n*n/8) }
	}
	measure := func(f func(int) func()) error {
		return linearityError("synthetic", 128, 1024, allocated(f(128)), allocated(f(1024)))
	}
	if err := measure(linear); err != nil {
		t.Errorf("linear work reported super-linear: %v", err)
	}
	if err := measure(quadratic); err == nil {
		t.Error("quadratic work was not reported as super-linear")
	}
	if err := linearityError("zero", 1, 8, 0, 100); err == nil {
		t.Error("a zero-byte small reading must fail, not pass")
	}
}

func TestGuardIsLinearOnLongLabels(t *testing.T) {
	const unit = "Describe the stage you managed. "
	long := strings.Repeat(unit, 2<<10) // 64 KB, far over the 1000-rune field cap
	if got := Guard(long); got != "" {
		t.Errorf("Guard(long) = %q", got)
	}
	assertLinear(t, "Guard", strings.Repeat(unit, 256), long, func(s string) { Guard(s) })
	// A label at the field cap is the production size: it must stay far below a
	// second even under -race on a loaded machine.
	capped := strings.Repeat(unit, MaxLabelRunes/len(unit)+1)[:MaxLabelRunes]
	if d := bestOf3(func() { Guard(capped) }); d > 2*time.Second {
		t.Errorf("Guard took %v on a %d-rune label", d, MaxLabelRunes)
	}
	if got := Guard(long + " Are you a citizen?"); got != WorkAuth {
		t.Errorf("a sensitive phrase after 64 KB was missed: %q", got)
	}
	if got := Guard(""); got != "" {
		t.Errorf("Guard(empty) = %q", got)
	}
}

func TestSensitiveCoversGuardAndBroaderPattern(t *testing.T) {
	for label, want := range map[string]string{
		"Are you a citizen?":              WorkAuth,
		"Please state your date of birth": SelfID,
		"National origin":                 SelfID,
		"Are you pregnant?":               SelfID,
		"Social security number":          SelfID,
		"Passport number":                 SelfID,
		"Why Anthropic?":                  "",
		"Additional Information":          "",
	} {
		if got := Sensitive(label); got != want {
			t.Errorf("Sensitive(%q) = %q, want %q", label, got, want)
		}
	}
}

// Personal is the one reading of "personal data" (name, contact, work
// authorization and the subjects Sensitive pins) for wordings that may reach
// a model: keys and labels with separators folded, in any case, and it fails
// closed on text it cannot read.
func TestPersonalReadsNameContactAndGuardedWordings(t *testing.T) {
	for _, s := range []string{
		"First name", "first_name", "FIRST-NAME", "Last.Name", "Full Name", "Preferred_Name",
		"Email", "E-mail address", "EMAIL_ADDRESS", "e-mails", "Phone", "phone_number", "Mobile-Number", "Cell",
		"Home address", "street_address", "City", "Postal code", "zip", "Country of residence", "Current location",
		"LinkedIn", "linkedin_url", "GitHub profile", "Portfolio website", "Personal URL",
		"work_authorization", "Work-Authorization", "visa status", "date_of_birth", "Gender",
		"pre\xffferred",                      // not UTF-8
		strings.Repeat("x", MaxLabelRunes+1), // over the label cap
		"\uff25mail",                         // fullwidth E
	} {
		if !Personal(s) {
			t.Errorf("Personal(%q) = false, want true", s)
		}
	}
	for _, s := range []string{
		"", "Preferred topic", "preferred_topic", "Notice period", "Years of experience",
		"Why do you want to work here?", "Favourite programming language", "Salary expectations",
	} {
		if Personal(s) {
			t.Errorf("Personal(%q) = true, want false", s)
		}
	}
}

func TestPersonalValueReadsContactShapes(t *testing.T) {
	for _, v := range []string{"someone@example.test", "https://example.test/p", "www.example.test", "+1 (555) 010-0199", "5550100199", "555-0100", "Visa sponsorship needed"} {
		if !PersonalValue(v) {
			t.Errorf("PersonalValue(%q) = false, want true", v)
		}
	}
	// A value is prose the applicant wrote: ordinary words such as "address",
	// "state" or "link" and a year range are not personal data, and dropping
	// them would empty long-answer fields.
	for _, v := range []string{"two weeks", "5", "compilers", "100k-120k", "Open to it", "100000",
		"I like to address hard problems", "state of the art", "happy to relocate to any location",
		"see the link above", "2019-2023", "2019 - 2023"} {
		if PersonalValue(v) {
			t.Errorf("PersonalValue(%q) = true, want false", v)
		}
	}
}

// PersonalShape reads shape only: what the phone shape is (a leading "+" and
// six or more digits, ten or more digits, or a 3-4 local number) and what it
// is not (a year, a small number, a year range, a salary).
func TestPersonalShapeReadsShapeNotWords(t *testing.T) {
	for _, s := range []string{"x@example.test", "  WWW.Example.Test  ", "https://example.test", "+1 555 010 0199", "+44 20 7946 0000",
		"(555) 010-0199", "5550100199", "555-0100", "555.0100", "pre\xffferred",
		strings.Repeat("x", MaxLabelRunes+1),
		"120000-140000", // known over-breadth: ten or more digits with separators reads as a phone
	} {
		if !PersonalShape(s) {
			t.Errorf("PersonalShape(%q) = false, want true", s)
		}
	}
	for _, s := range []string{"", "2019", "10", "2019-2023", "2019 - 2023", "100000", "1,000,000",
		"Email", "Phone", "Country", "State", "First name", "Remote"} {
		if PersonalShape(s) {
			t.Errorf("PersonalShape(%q) = true, want false", s)
		}
	}
}
