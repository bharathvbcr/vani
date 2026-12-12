package joburl

import (
	"encoding/json"
	"os"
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
		host + "/careers/job/Austin-78701/Engineer_JR1",
		host + "/careers/job/TX-78701/Engineer_JR1",
		host + "/careers/job/78701/Engineer_JR1",
		host + "/careers/job/Engineer_JR1",
		host + "/fr-FR/careers/details/Engineer_JR1",
		host + "/careers/details/Engineer_JR1/apply",
		host + "/en-US/careers/job/Austin/Engineer_JR1/APPLY/applyManually",
	} {
		if got, ok := WorkdayPosting(in); !ok || got != want {
			t.Errorf("WorkdayPosting(%q) = %q, %v; want %q", in, got, ok, want)
		}
	}
	if got, ok := WorkdayPosting("http://acme.wd5.myworkdayjobs.com:8080/en-US/careers/job/A/B"); !ok || got != "http://acme.wd5.myworkdayjobs.com:8080/careers/job/B" {
		t.Errorf("scheme and port are kept: %q %v", got, ok)
	}
}

func TestWorkdayPostingPreservesQueryAndIntermediateIDs(t *testing.T) {
	const host = "https://acme.wd5.myworkdayjobs.com"
	for in, want := range map[string]string{
		host + "/careers/job/Austin/Engineer_JR1?jid=7":                                     host + "/careers/job/Engineer_JR1?jid=7",
		host + "/en-US/careers/job/Austin-TX/Senior-Software-Engineer?req_id=1001":          host + "/careers/job/Senior-Software-Engineer?req_id=1001",
		host + "/en-US/careers/job/Austin-TX/Senior-Software-Engineer?req_id=2002":          host + "/careers/job/Senior-Software-Engineer?req_id=2002",
		host + "/careers/details/Senior-Software-Engineer?req_id=1001":                      host + "/careers/job/Senior-Software-Engineer?req_id=1001",
		host + "/careers/job/JR-1001/Senior-Software-Engineer":                              host + "/careers/job/JR-1001/Senior-Software-Engineer",
		host + "/careers/job/JR-2002/Senior-Software-Engineer":                              host + "/careers/job/JR-2002/Senior-Software-Engineer",
		host + "/en-US/careers/job/Austin-TX/JR-1001/Senior-Software-Engineer/apply":        host + "/careers/job/JR-1001/Senior-Software-Engineer",
		host + "/careers/job/Austin-78701/REQ_42/Senior-Software-Engineer":                  host + "/careers/job/REQ_42/Senior-Software-Engineer",
		host + "/careers/job/London-EC2A-2BA/R0047006-1/Senior-Software-Engineer":           host + "/careers/job/R0047006-1/Senior-Software-Engineer",
		host + "/careers/job/123456/Senior-Software-Engineer":                               host + "/careers/job/123456/Senior-Software-Engineer",
		host + "/careers/job/942e0930-5641-4c9a-9f8e-0123456789ab/Senior-Software-Engineer": host + "/careers/job/942e0930-5641-4c9a-9f8e-0123456789ab/Senior-Software-Engineer",
	} {
		if got, ok := WorkdayPosting(in); !ok || got != want {
			t.Errorf("WorkdayPosting(%q) = %q, %v; want %q", in, got, ok, want)
		}
	}
}

func TestWorkdayPostingSharedVectors(t *testing.T) {
	raw, err := os.ReadFile("../../extension/test/vectors/joburl.json")
	if err != nil {
		t.Fatal(err)
	}
	var v struct {
		WorkdayCases []struct {
			In  string `json:"in"`
			Out string `json:"out"`
		} `json:"workday_cases"`
	}
	if err := json.Unmarshal(raw, &v); err != nil || len(v.WorkdayCases) < 10 {
		t.Fatalf("workday vectors: %d cases, %v", len(v.WorkdayCases), err)
	}
	for _, c := range v.WorkdayCases {
		norm, err := Normalize(c.In)
		if err != nil {
			t.Errorf("Normalize(%q) unexpected error: %v", c.In, err)
			continue
		}
		got := norm
		if wd, ok := WorkdayPosting(norm); ok {
			got = wd
		}
		if got != c.Out {
			t.Errorf("WorkdayPosting(Normalize(%q)) = %q; want %q", c.In, got, c.Out)
		}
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
