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
	} {
		if !isAggregator(host) {
			t.Errorf("%s: not an aggregator", host)
		}
	}
	for _, host := range []string{
		"", "notnaukri.com", "naukri.com.evil.io", "naukrigulf.com", "myglassdoor.com",
		"my-dice.com", "indeed.co.uk.evil.test", "boards.greenhouse.io", "jobs.lever.co",
	} {
		if isAggregator(host) {
			t.Errorf("%s: an aggregator", host)
		}
	}
}

func TestAggregatorReasonRegionalHosts(t *testing.T) {
	if got := aggregatorReason("www.dice.co.uk"); !strings.Contains(got, "vani watchlist add --ats dc") {
		t.Errorf("aggregatorReason(www.dice.co.uk) = %q, want Dice guidance", got)
	}
	if got := aggregatorReason("www.ziprecruiter.co.uk"); !strings.Contains(got, "vani watchlist add --ats zr") {
		t.Errorf("aggregatorReason(www.ziprecruiter.co.uk) = %q, want ZipRecruiter guidance", got)
	}
	if got := aggregatorReason("www.indeed.co.uk"); !strings.Contains(got, "skills/indeed-to-vani") {
		t.Errorf("aggregatorReason(www.indeed.co.uk) = %q, want Indeed skill guidance", got)
	}
}
