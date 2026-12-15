package joburl

import (
	"net/url"
	"strings"
)

// LinkedInPosting folds a normalised LinkedIn posting URL to one canonical key
// per posting across split-pane and standalone routes: any linkedin.com or
// *.linkedin.com URL carrying a /jobs/view/[slug-]<id> path or a numeric
// currentJobId (5 to 20 digits) becomes scheme://www.linkedin.com[:port]/jobs/view/<id>.
// ok is false for any other URL or a LinkedIn page that names no valid numeric
// posting ID, which keeps its literal normalised form.
//
// Like WorkdayPosting, it is a second comparison for `vani jobs find`, not part
// of Normalize: Normalize's output stays route-literal. postingKey in
// extension/src/applied.ts (and ResumePageKey.postingKey in
// macos/Sources/VaniApplyKit/ResumePageKey.swift) is the same fold for the
// per-job resume and cover-letter key.
func LinkedInPosting(norm string) (string, bool) {
	rest, query, _ := strings.Cut(norm, "?")
	scheme, afterScheme, ok := strings.Cut(rest, "://")
	if !ok || (scheme != "http" && scheme != "https") {
		return "", false
	}
	host, p, _ := strings.Cut(afterScheme, "/")
	name, err := url.Parse(scheme + "://" + host)
	if err != nil {
		return "", false
	}
	hostname := strings.ToLower(name.Hostname())
	if !isLinkedInHost(hostname) {
		return "", false
	}
	var id string
	var segs []string
	for _, s := range strings.Split(p, "/") {
		if s != "" {
			segs = append(segs, s)
		}
	}
	if len(segs) >= 3 && strings.EqualFold(segs[0], "jobs") && strings.EqualFold(segs[1], "view") {
		id = extractLinkedInViewID(segs[2])
	}
	if id == "" && query != "" {
		if q, err := url.ParseQuery(query); err == nil {
			if cur := q.Get("currentJobId"); isLinkedInJobID(cur) {
				id = cur
			}
		}
	}
	if id == "" {
		return "", false
	}
	outHost := "www.linkedin.com"
	if port := name.Port(); port != "" {
		outHost += ":" + port
	}
	return scheme + "://" + outHost + "/jobs/view/" + id, true
}

func isLinkedInHost(host string) bool {
	if host == "linkedin.com" {
		return true
	}
	return len(host) > len(".linkedin.com") && !strings.HasPrefix(host, ".") && strings.HasSuffix(host, ".linkedin.com")
}

func extractLinkedInViewID(seg string) string {
	cand := seg
	if i := strings.LastIndexByte(seg, '-'); i >= 0 {
		cand = seg[i+1:]
	}
	if isLinkedInJobID(cand) {
		return cand
	}
	return ""
}

func isLinkedInJobID(s string) bool {
	if len(s) < 5 || len(s) > 20 {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}
