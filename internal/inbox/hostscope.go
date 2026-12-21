package inbox

import (
	"net"
	"net/url"
	"strings"
)

// RecognizedATSDomains lists hosted ATS domains permitted as cross-origin job
// URL targets from a company's listing page. Kept aligned with
// extension/src/jobsites.ts and macos/Sources/VaniApplyKit/JobIngest.swift.
var RecognizedATSDomains = []string{
	"myworkdayjobs.com", "workday.com", "myworkday.com", "myworkdaysite.com",
	"greenhouse.io",
	"lever.co",
	"ashbyhq.com",
	"smartrecruiters.com",
	"taleo.net", "oraclecloud.com",
	"icims.com",
	"bamboohr.com",
	"rippling-ats.com", "rippling.com",
	"successfactors.com", "successfactors.eu", "sapsf.com", "sapsf.eu",
}

var twoPartCCSLDs = map[string]bool{
	"co": true, "com": true, "org": true, "net": true, "edu": true,
	"gov": true, "ac": true, "mil": true, "ne": true, "or": true,
	"gob": true, "gv": true, "go": true,
}

func normalizeHost(host string) string {
	h := strings.ToLower(strings.TrimSpace(host))
	h = strings.TrimRight(h, ".")
	if strings.HasPrefix(h, "[") && strings.HasSuffix(h, "]") {
		h = h[1 : len(h)-1]
	}
	return h
}

func matchesDomain(host, domain string) bool {
	return host == domain || strings.HasSuffix(host, "."+domain)
}

func registrableDomain(host string) string {
	h := normalizeHost(host)
	if h == "" || strings.Contains(h, ":") || net.ParseIP(h) != nil {
		return ""
	}
	labels := strings.Split(h, ".")
	if len(labels) < 2 {
		return ""
	}
	for _, l := range labels {
		if l == "" {
			return ""
		}
	}
	tld := labels[len(labels)-1]
	sld := labels[len(labels)-2]
	if len(tld) == 2 && twoPartCCSLDs[sld] {
		if len(labels) < 3 {
			return ""
		}
		return strings.Join(labels[len(labels)-3:], ".")
	}
	return strings.Join(labels[len(labels)-2:], ".")
}

// IsRecognizedATSHost reports whether host is a recognized hosted ATS domain
// (or a subdomain thereof).
func IsRecognizedATSHost(host string) bool {
	h := normalizeHost(host)
	if h == "" {
		return false
	}
	for _, d := range RecognizedATSDomains {
		if matchesDomain(h, d) {
			return true
		}
	}
	return false
}

// IsSameSiteHost reports whether two hostnames are identical or share the same
// registrable domain (same-site).
func IsSameSiteHost(a, b string) bool {
	ha, hb := normalizeHost(a), normalizeHost(b)
	if ha == "" || hb == "" {
		return false
	}
	if ha == hb {
		return true
	}
	ra, rb := registrableDomain(ha), registrableDomain(hb)
	return ra != "" && ra == rb
}

// AllowedJobHost reports whether a scraped job URL's host is allowed for a
// listing page's host: either same-site with pageHost or a recognized ATS host.
func AllowedJobHost(jobHost, pageHost string) bool {
	return IsSameSiteHost(jobHost, pageHost) || IsRecognizedATSHost(jobHost)
}

// AllowedJobURL reports whether jobURL and pageURL parse as http(s) URLs and
// jobURL's host is allowed for pageURL.
func AllowedJobURL(jobURL, pageURL string) bool {
	ju, err := url.Parse(strings.TrimSpace(jobURL))
	if err != nil || (ju.Scheme != "http" && ju.Scheme != "https") || ju.Hostname() == "" {
		return false
	}
	pu, err := url.Parse(strings.TrimSpace(pageURL))
	if err != nil || (pu.Scheme != "http" && pu.Scheme != "https") || pu.Hostname() == "" {
		return false
	}
	return AllowedJobHost(ju.Hostname(), pu.Hostname())
}
