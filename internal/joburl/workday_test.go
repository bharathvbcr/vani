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
		host + "/careers/job/JR-1001-US/Senior-Engineer-2026":                               host + "/careers/job/JR-1001-US/Senior-Engineer-2026",
		host + "/careers/job/JR-1001-UK/Senior-Engineer-2026":                               host + "/careers/job/JR-1001-UK/Senior-Engineer-2026",
		host + "/en-US/careers/job/Austin-TX/REQ-42-EMEA/Senior-Software-Engineer/apply":    host + "/careers/job/REQ-42-EMEA/Senior-Software-Engineer",
		host + "/careers/job/JR_1001_EU1/Senior-Software-Engineer":                          host + "/careers/job/JR_1001_EU1/Senior-Software-Engineer",
		host + "/careers/job/JR-100100/Senior-Software-Engineer":                            host + "/careers/job/JR-100100/Senior-Software-Engineer",
		host + "/careers/job/IT-123456/Senior-Software-Engineer":                            host + "/careers/job/IT-123456/Senior-Software-Engineer",
		host + "/en-US/careers/job/IN-560001/Senior-Engineer_JR-1001":                       host + "/careers/job/Senior-Engineer_JR-1001",
		host + "/zh-CN/careers/job/CN-100000/Senior-Engineer_JR-1001":                       host + "/careers/job/Senior-Engineer_JR-1001",
		host + "/en-SG/careers/job/SG-018956/Senior-Engineer_JR-1001":                       host + "/careers/job/Senior-Engineer_JR-1001",
		host + "/ru-RU/careers/job/RU-101000/Senior-Engineer_JR-1001":                       host + "/careers/job/Senior-Engineer_JR-1001",
	} {
		if got, ok := WorkdayPosting(in); !ok || got != want {
			t.Errorf("WorkdayPosting(%q) = %q, %v; want %q", in, got, ok, want)
		}
	}
}

// Two routes of one posting may spell a segment with escapes (JR%2D1001) or
// without (JR-1001): both are one segment. Escapes of reserved characters stay
// escaped, upper-cased, and malformed escapes stay as they are.
func TestCanonicalSegment(t *testing.T) {
	for in, want := range map[string]string{
		"":              "",
		"JR-1001":       "JR-1001",
		"JR%2D1001":     "JR-1001",
		"JR%2d1001":     "JR-1001",
		"%31%32%33":     "123",
		"%7e%5F%2E":     "~_.",
		"Role%2fA":      "Role%2FA",
		"AUSTIN%2c-TX":  "AUSTIN%2C-TX",
		"100%25":        "100%25",
		"%2541":         "%2541",
		"bad%":          "bad%",
		"bad%4":         "bad%4",
		"bad%G1":        "bad%G1",
		"%C3%A9t%C3%A9": "%C3%A9t%C3%A9",
	} {
		if got := canonicalSegment(in); got != want {
			t.Errorf("canonicalSegment(%q) = %q, want %q", in, got, want)
		}
	}
	// One posting's routes fold to one key whichever spelling each used.
	a, _ := WorkdayPosting("https://acme.wd5.myworkdayjobs.com/careers/job/JR-1001/Senior-Software-Engineer")
	b, _ := WorkdayPosting("https://acme.wd5.myworkdayjobs.com/en-US/careers/job/JR%2D1001/Senior-Software-Engineer/apply")
	if a != b || !strings.Contains(a, "/JR-1001/") {
		t.Errorf("routes of one posting fold apart: %q vs %q", a, b)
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
