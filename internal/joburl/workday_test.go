package joburl

import (
	"strings"
	"testing"
)

// The same fold as postingKey in extension/src/applied.ts (its own cases are in
// extension/test/applied.test.ts); Normalize itself stays literal.
func TestWorkdayPostingFoldsRoutes(t *testing.T) {
	const host = "https://acme.wd5.myworkdayjobs.com"
	const want = host + "/careers/job/Engineer_JR1"
	for _, in := range []string{
		host + "/careers/job/Austin/Engineer_JR1",
		host + "/en-US/careers/job/Austin/Engineer_JR1",
		host + "/careers/job/Austin-TX/Engineer_JR1",
		host + "/careers/job/Engineer_JR1",
		host + "/fr-FR/careers/details/Engineer_JR1",
		host + "/careers/details/Engineer_JR1/apply",
		host + "/en-US/careers/job/Austin/Engineer_JR1/APPLY/applyManually",
		host + "/careers/job/Austin/Engineer_JR1?jid=7",
	} {
		if got, ok := WorkdayPosting(in); !ok || got != want {
			t.Errorf("WorkdayPosting(%q) = %q, %v; want %q", in, got, ok, want)
		}
	}
	if got, ok := WorkdayPosting("http://acme.wd5.myworkdayjobs.com:8080/en-US/careers/job/A/B"); !ok || got != "http://acme.wd5.myworkdayjobs.com:8080/careers/job/B" {
		t.Errorf("scheme and port are kept: %q %v", got, ok)
	}
}

func TestWorkdayPostingLeavesEverythingElseAlone(t *testing.T) {
	const host = "https://acme.wd5.myworkdayjobs.com"
	for _, in := range []string{
		"",
		"not a url",
		host,
		host + "/careers",
		host + "/en-US/careers",
		host + "/careers/login",
		host + "/en-US/Jobs",
		host + "/careers/job",
		host + "/careers/job/apply",
		host + "/careers/details/apply/applyManually",
		host + "/careers/jobs/Austin/Engineer_JR1", // not /job or /details
		host + "/en-us/careers/job/Austin/Eng",     // a locale is xx-XX
		host + "/xx-XX",                            // locale only
		"https://jobs.lever.co/careers/job/Austin/Engineer_JR1",
		"https://myworkdayjobs.com/careers/job/Austin/Engineer_JR1", // no tenant host
		"https://acme.wd5.myworkdayjobs.com.evil.example/careers/job/Austin/Engineer_JR1",
		"https://evil-myworkdayjobs.com/careers/job/Austin/Engineer_JR1",
		"https://acme.wd5.myworkdaysite.com/recruiting/acme/careers/job/Austin/Engineer_JR1",
	} {
		if got, ok := WorkdayPosting(in); ok {
			t.Errorf("WorkdayPosting(%q) = %q; want no fold", in, got)
		}
	}
	// A very deep path is cut to its last segment, not a panic.
	if _, ok := WorkdayPosting(host + "/careers/job/" + strings.Repeat("a/", 5000) + "x"); !ok {
		t.Error("a deep path still folds to its last segment")
	}
}

func TestWorkdayIdentityRequiresSlugIDAndPreservesQuery(t *testing.T) {
	const host = "https://acme.wd5.myworkdayjobs.com"
	const want = host + "/careers/job/Senior-Software-Engineer_JR123"
	for _, in := range []string{
		host + "/careers/job/Austin-TX/Senior-Software-Engineer_JR123",
		host + "/en-US/careers/job/Seattle-WA/Senior-Software-Engineer_JR123",
		host + "/fr-FR/careers/details/Senior-Software-Engineer_JR123",
		host + "/careers/details/Senior-Software-Engineer_JR123/apply",
		host + "/en-US/careers/job/Austin-TX/Senior-Software-Engineer_JR123/APPLY/applyManually",
	} {
		if got, ok := WorkdayIdentity(in); !ok || got != want {
			t.Errorf("WorkdayIdentity(%q) = %q, %v; want %q, true", in, got, ok, want)
		}
	}

	// Structured short uppercase requisition suffix after '_' with >= 2 digits.
	if got, ok := WorkdayIdentity(host + "/en-US/careers/job/Austin-TX/Engineer_JR-12/apply"); !ok || got != host+"/careers/job/Engineer_JR-12" {
		t.Errorf("short req suffix: got %q, %v", got, ok)
	}
	if got, ok := WorkdayIdentity(host + "/en-US/careers/job/Austin-TX/Engineer_JR12"); !ok || got != host+"/careers/job/Engineer_JR12" {
		t.Errorf("short req suffix without hyphen: got %q, %v", got, ok)
	}

	// Shared wd{N}.myworkdaysite.com host folds when slug carries an ID.
	const sharedHost = "https://wd1.myworkdaysite.com"
	const sharedWant = sharedHost + "/recruiting/snapchat/snap/job/Machine-Learning-Engineer_R0047006-1"
	if got, ok := WorkdayIdentity(sharedHost + "/en-US/recruiting/snapchat/snap/details/Paris-France/Machine-Learning-Engineer_R0047006-1/apply"); !ok || got != sharedWant {
		t.Errorf("shared host WorkdayIdentity = %q, %v; want %q, true", got, ok, sharedWant)
	}

	// Job-naming query parameters are preserved so distinct query IDs never collapse.
	q1, ok1 := WorkdayIdentity(host + "/en-US/careers/job/Austin-TX/Senior-Software-Engineer_JR123?jid=7")
	q2, ok2 := WorkdayIdentity(host + "/careers/details/Senior-Software-Engineer_JR123?jid=7")
	q3, ok3 := WorkdayIdentity(host + "/careers/details/Senior-Software-Engineer_JR123?jid=8")
	if !ok1 || !ok2 || !ok3 || q1 != want+"?jid=7" || q1 != q2 || q1 == q3 || q3 != want+"?jid=8" {
		t.Errorf("query preservation failed: q1=(%q,%v) q2=(%q,%v) q3=(%q,%v)", q1, ok1, q2, ok2, q3, ok3)
	}

	// ID-less slugs and ambiguous low-digit title words must be rejected.
	for _, in := range []string{
		host + "/en-US/careers/job/Austin-TX/Senior-Software-Engineer",
		host + "/en-US/careers/job/Seattle-WA/Senior-Software-Engineer",
		host + "/careers/job/Austin-TX/Senior-Software-Engineer?jid=7",
		host + "/careers/job/Austin-TX/Software-Engineer-2",
		host + "/careers/job/Austin-TX/Web3-Engineer",
		host + "/careers/job/Austin-TX/Level-2-Engineer",
		host + "/careers/job/Austin-TX/Engineer_v2",
		host + "/careers/job/Austin-TX/Engineer_JR1",
		sharedHost + "/en-US/recruiting/snapchat/snap/job/Paris-France/Machine-Learning-Engineer/apply",
		host + "/careers/login",
		"https://boards.greenhouse.io/acme/jobs/4012345",
	} {
		if got, ok := WorkdayIdentity(in); ok {
			t.Errorf("WorkdayIdentity(%q) = %q, true; want false", in, got)
		}
	}
}
