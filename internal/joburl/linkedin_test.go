package joburl

import (
	"encoding/json"
	"os"
	"testing"
)

func TestLinkedInPostingFoldsRoutes(t *testing.T) {
	const want = "https://www.linkedin.com/jobs/view/4489148114"
	for _, in := range []string{
		"https://www.linkedin.com/jobs/view/4489148114",
		"https://www.linkedin.com/jobs/view/senior-software-engineer-at-acme-4489148114",
		"https://www.linkedin.com/jobs/view/4489148114/apply",
		"https://www.linkedin.com/jobs/search?currentJobId=4489148114",
		"https://www.linkedin.com/jobs/search-results?currentJobId=4489148114",
		"https://www.linkedin.com/jobs/collections/recommended?currentJobId=4489148114",
		"https://linkedin.com/jobs/view/4489148114",
		"https://m.linkedin.com/jobs/search?currentJobId=4489148114",
		"https://uk.linkedin.com/jobs/view/staff-engineer-4489148114",
		"https://www.linkedin.com/jobs/view/4489148114?currentJobId=9999999999",
		"https://www.linkedin.com/jobs/view/not-a-number?currentJobId=4489148114",
	} {
		if got, ok := LinkedInPosting(in); !ok || got != want {
			t.Errorf("LinkedInPosting(%q) = %q, %v; want %q", in, got, ok, want)
		}
	}
	if got, ok := LinkedInPosting("http://linkedin.com:8080/jobs/search?currentJobId=4489148114"); !ok || got != "http://www.linkedin.com:8080/jobs/view/4489148114" {
		t.Errorf("scheme and port are kept: %q %v", got, ok)
	}
}

func TestLinkedInPostingSharedVectors(t *testing.T) {
	raw, err := os.ReadFile("../../extension/test/vectors/joburl.json")
	if err != nil {
		t.Fatal(err)
	}
	var v struct {
		LinkedInCases []struct {
			In  string `json:"in"`
			Out string `json:"out"`
		} `json:"linkedin_cases"`
	}
	if err := json.Unmarshal(raw, &v); err != nil || len(v.LinkedInCases) < 10 {
		t.Fatalf("linkedin vectors: %d cases, %v", len(v.LinkedInCases), err)
	}
	for _, c := range v.LinkedInCases {
		norm, err := Normalize(c.In)
		if err != nil {
			t.Errorf("Normalize(%q) unexpected error: %v", c.In, err)
			continue
		}
		got := norm
		if li, ok := LinkedInPosting(norm); ok {
			got = li
		}
		if got != c.Out {
			t.Errorf("LinkedInPosting(Normalize(%q)) = %q; want %q", c.In, got, c.Out)
		}
	}
}

func TestLinkedInPostingLeavesEverythingElseAlone(t *testing.T) {
	for _, in := range []string{
		"",
		"not a url",
		"ftp://www.linkedin.com/jobs/view/4489148114",
		"https://www.linkedin.com",
		"https://www.linkedin.com/jobs/search",
		"https://www.linkedin.com/jobs/search?currentJobId=1234",
		"https://www.linkedin.com/jobs/search?currentJobId=123456789012345678901",
		"https://www.linkedin.com/jobs/search?currentJobId=abc12345",
		"https://www.linkedin.com/jobs/view/1234",
		"https://www.linkedin.com/jobs/view/123456789012345678901",
		"https://www.linkedin.com/jobs/view/senior-software-engineer",
		"https://www.linkedin.com/in/someone/jobs/view/4489148114",
		"https://evil-linkedin.com/jobs/search?currentJobId=4489148114",
		"https://linkedin.com.evil.example/jobs/view/4489148114",
		"https://.linkedin.com/jobs/view/4489148114",
	} {
		if got, ok := LinkedInPosting(in); ok {
			t.Errorf("LinkedInPosting(%q) = %q; want no fold", in, got)
		}
	}
}
