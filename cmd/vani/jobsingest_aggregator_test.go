package main

import (
	"strings"
	"testing"
)

// A page on a job site Vani does not search on its own never becomes a saved board: LinkedIn and
// the like need a signed-in browser, and Naukri's and Glassdoor's terms forbid automated reading
// (extension/src/jobsites.ts names the same sites).
func TestIsAggregator(t *testing.T) {
	for _, host := range []string{
		"www.linkedin.com", "linkedin.com", "www.linkedin.cn",
		"www.glassdoor.com", "www.glassdoor.co.in", "www.glassdoor.co.uk", "www.glassdoor.com.au", "www.glassdoor.nl",
		"www.naukri.com", "naukri.com",
		"www.indeed.com", "www.indeed.co.uk", "in.indeed.com", "www.indeed.de",
		"www.monster.co.uk", "www.ziprecruiter.co.uk", "www.dice.co.uk", "www.simplyhired.ca",
		"himalayas.app", "www.himalayas.app",
		"remoteok.com", "www.remoteok.com",
		"adzuna.com", "www.adzuna.co.uk", "www.adzuna.com.mx",
	} {
		if !isAggregator(host) {
			t.Errorf("%s: not an aggregator", host)
		}
	}
	for _, host := range []string{
		"", "notnaukri.com", "naukri.com.evil.io", "naukrigulf.com", "myglassdoor.com",
		"my-dice.com", "indeed.co.uk.evil.test", "boards.greenhouse.io", "jobs.lever.co",
		"nothimalayas.app", "himalayas.app.evil.test", "notremoteok.com", "remoteok.com.evil.test",
		"notadzuna.com", "adzuna.com.mx.evil.test", "adzuna.mx",
	} {
		if isAggregator(host) {
			t.Errorf("%s: an aggregator", host)
		}
	}
}

func TestAggregatorReasonRegionalHosts(t *testing.T) {
	for host, want := range map[string]string{
		"www.dice.co.uk":         "vani watchlist add --ats dc",
		"www.ziprecruiter.co.uk": "vani watchlist add --ats zr",
		"www.indeed.co.uk":       "skills/indeed-to-vani",
		"himalayas.app":          "vani watchlist add --ats hm --token himalayas",
		"remoteok.com":           "vani watchlist add --ats ro --token remoteok",
		"www.adzuna.com":         "vani watchlist add --ats ad --token us",
		"www.adzuna.com.mx":      "vani watchlist add --ats ad --token mx",
	} {
		if got := aggregatorReason(host); !strings.Contains(got, want) {
			t.Errorf("aggregatorReason(%s) = %q, want substring %q", host, got, want)
		}
	}
}

func TestDeriveBoardRejectsMultiEmployerBoardsWithGuidance(t *testing.T) {
	for _, tc := range []struct {
		url  string
		want string
	}{
		{"https://himalayas.app/jobs/software-engineer", "vani watchlist add --ats hm --token himalayas"},
		{"https://remoteok.com/remote-dev-jobs", "vani watchlist add --ats ro --token remoteok"},
		{"https://www.adzuna.com/search?q=engineer", "vani watchlist add --ats ad --token us"},
		{"https://www.adzuna.com.mx/details/123", "vani watchlist add --ats ad --token mx"},
	} {
		b, res := deriveBoard(tc.url, nil, "Board", nil)
		if b.ATS != "" {
			t.Errorf("deriveBoard(%q) returned board %+v, want empty board", tc.url, b)
		}
		if res.Status != searchUnsupported {
			t.Errorf("deriveBoard(%q).Status = %q, want %q", tc.url, res.Status, searchUnsupported)
		}
		if !strings.Contains(res.Reason, tc.want) {
			t.Errorf("deriveBoard(%q).Reason = %q, want substring %q", tc.url, res.Reason, tc.want)
		}
	}
}
