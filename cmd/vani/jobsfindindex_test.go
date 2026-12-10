package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/bharathvbcr/Vani/internal/joburl"
	"github.com/bharathvbcr/Vani/internal/jobview"
	"github.com/bharathvbcr/Vani/internal/ledger"
	"github.com/bharathvbcr/Vani/internal/marks"
	"github.com/bharathvbcr/Vani/internal/posting"
)

type scanHit struct {
	r  ledger.Record
	on string
}

// scanPageURL is the linear scan matchPageURL replaced, kept as the index's
// reference oracle: it matches the normalised page URL against every record's url and
// apply_url, then, only if none matches, against the posting an application
// sub-page belongs to. A posting that is a duplicate of another only counts
// when nothing else claims the page, and more than one claimant means no
// answer: marking the wrong job is worse than not offering.
func scanPageURL(snap ledger.Snapshot, m map[posting.Key]marks.Entry, page string) jobFindJSON {
	out := jobFindJSON{URL: page, Torn: snap.Torn}
	pageBase, pageIsSub := joburl.ApplyBase(page)
	if !pageIsSub {
		pageBase = page
	}
	pageFold, pageIsWorkday := joburl.WorkdayPosting(page)
	var exact, sub, fold []scanHit
	for _, r := range snap.Records {
		if on := scanExactLink(r.Posting, page); on != "" {
			exact = append(exact, scanHit{r, on})
		} else if scanBaseLink(r.Posting, pageBase, pageIsSub) {
			sub = append(sub, scanHit{r, matchedBase})
		} else if pageIsWorkday && scanWorkdayLink(r.Posting, pageFold) {
			fold = append(fold, scanHit{r, matchedPosting})
		}
	}
	hits := exact
	if len(hits) == 0 {
		hits = sub
	}
	if len(hits) == 0 {
		hits = fold
	}
	out.Matches = len(hits)
	var firm, dup []scanHit
	for _, h := range hits {
		if h.r.Status == posting.Duplicate {
			dup = append(dup, h)
		} else {
			firm = append(firm, h)
		}
	}
	cands := firm
	if len(cands) == 0 {
		cands = dup
	}
	switch {
	case len(cands) == 0:
	case len(cands) > 1:
		out.Ambiguous = true
	default:
		r := cands[0].r
		j := jobview.ToJob(r, m[r.Key])
		out.Job = newJobRef(j, cands[0].on)
	}
	return out
}

// exactLink says which of the posting's links is the page, or "". A link that
// cannot be normalised matches nothing.
func scanExactLink(p posting.Posting, page string) string {
	if n, err := joburl.Normalize(p.URL); err == nil && n == page {
		return matchedURL
	}
	if n, err := joburl.Normalize(p.ApplyURL); err == nil && n == page {
		return matchedApplyURL
	}
	return ""
}

// workdayLink reports whether one of the posting's links is the same Workday
// posting as the page once both are folded across routes (locale, location
// encoding, /job vs /details, apply tail; joburl.WorkdayPosting).
func scanWorkdayLink(p posting.Posting, pageFold string) bool {
	for _, link := range []string{p.URL, p.ApplyURL} {
		n, err := joburl.Normalize(link)
		if err != nil {
			continue
		}
		if f, ok := joburl.WorkdayPosting(n); ok && f == pageFold {
			return true
		}
	}
	return false
}

// baseLink reports whether one of the posting's links and the page are the
// same posting once application sub-pages are cut back to it. At least one of
// the two must have had a sub-page segment, or exactLink would have matched.
func scanBaseLink(p posting.Posting, pageBase string, pageIsSub bool) bool {
	for _, link := range []string{p.URL, p.ApplyURL} {
		n, err := joburl.Normalize(link)
		if err != nil {
			continue
		}
		b, isSub := joburl.ApplyBase(n)
		if !isSub {
			b = n
		}
		if (isSub || pageIsSub) && b == pageBase {
			return true
		}
	}
	return false
}

// indexOracleRecords is a ledger that stresses the index: every fixture
// case, plus links shared across postings on each tier and in both fields,
// a posting whose url and apply_url are one link, unusable links, and
// Workday links that fold together.
func indexOracleRecords() []ledger.Record {
	var recs []ledger.Record
	add := func(k, co, url, apply string, st posting.Status) {
		recs = append(recs, ledger.Record{Key: posting.Key(k), Status: st,
			Posting: posting.Posting{Key: posting.Key(k), Company: co, URL: url, ApplyURL: apply}})
	}
	for _, c := range findFixtureCases {
		st := c.status
		if st == "" {
			st = posting.Digested
		}
		add(c.key, c.company, c.url, c.apply, st)
	}
	add("gh:x:same", "X", "https://x.example/jobs/1", "https://x.example/jobs/1", posting.Digested)
	add("gh:x:applyfirst", "X", "not a url", "https://x.example/jobs/2", posting.Digested)
	add("gh:x:urlwins", "X", "https://x.example/jobs/3", "https://x.example/jobs/2", posting.Digested)
	add("gh:x:subboth", "X", "https://x.example/jobs/4/apply", "https://x.example/jobs/4/application", posting.Digested)
	add("gh:x:subplain", "X", "https://x.example/jobs/5", "https://x.example/jobs/5/apply", posting.Digested)
	add("gh:y:subplain", "Y", "https://x.example/jobs/5/application", "", posting.Duplicate)
	add("wd:x:6", "X", "https://x.wd1.myworkdayjobs.com/careers/job/A/R_6", "https://x.wd1.myworkdayjobs.com/en-US/careers/details/R_6/apply", posting.Digested)
	add("wd:y:6", "Y", "", "https://x.wd1.myworkdayjobs.com/fr-FR/careers/job/B/R_6", posting.Duplicate)
	add("gh:x:bad", "X", "javascript:alert(1)", strings.Repeat("h", joburl.MaxBytes+1), posting.Digested)
	add("gh:x:empty", "X", "", "", posting.Digested)
	sortRecs(recs)
	return recs
}

// The index answers every page exactly as the linear scan it replaced, on
// every tier, both fields, shared and unshared links, and pages no posting
// claims.
func TestLinkIndexMatchesTheScan(t *testing.T) {
	recs := indexOracleRecords()
	snap := ledger.Snapshot{Records: recs, Torn: true}
	m := map[posting.Key]marks.Entry{"gh:x:urlwins": {Mark: marks.Applied}}
	pages := append([]string(nil), findFixturePages...)
	for _, r := range recs {
		for _, l := range []string{r.Posting.URL, r.Posting.ApplyURL} {
			pages = append(pages, l, l+"/apply", l+"/application", l+"/apply/applyManually", l+"?gh_jid=1")
		}
	}
	pages = append(pages, "https://x.example/jobs/4", "https://x.example/jobs/5/apply", "https://x.wd1.myworkdayjobs.com/de-DE/careers/details/R_6",
		"https://x.wd1.myworkdayjobs.com/careers/details/R_7", "https://x.example/", "https://x.example/jobs")
	ix := newLinkIndex(recs)
	tiers := map[string]int{}
	checked := 0
	for _, raw := range pages {
		page, err := joburl.Normalize(raw)
		if err != nil {
			continue
		}
		checked++
		want := scanPageURL(snap, m, page)
		got := ix.matchPage(recs, snap.Torn, m, page)
		a, _ := json.Marshal(want)
		b, _ := json.Marshal(got)
		if !bytes.Equal(a, b) {
			t.Errorf("%s:\nscan:  %s\nindex: %s", page, a, b)
		}
		if c, _ := json.Marshal(matchPageURL(snap, m, page)); !bytes.Equal(c, b) {
			t.Errorf("%s: matchPageURL %s, index %s", page, c, b)
		}
		switch {
		case got.Ambiguous:
			tiers["ambiguous"]++
		case got.Job != nil:
			tiers[got.Job.MatchedOn]++
		default:
			tiers["none"]++
		}
	}
	for _, k := range []string{matchedURL, matchedApplyURL, matchedBase, matchedPosting, "ambiguous", "none"} {
		if tiers[k] == 0 {
			t.Errorf("no page answered %q, so the comparison does not cover it (%v)", k, tiers)
		}
	}
	if checked < 100 {
		t.Fatalf("only %d pages compared", checked)
	}
}

// The index is built from links and company names alone: descriptions and
// annotations added to the same records change no answer, so one
// generation's index serves every find of it.
func TestLinkIndexIgnoresTextMarksAndAnnotations(t *testing.T) {
	recs := indexOracleRecords()
	bare := newLinkIndex(recs)
	for i := range recs {
		recs[i].Posting.Description = "text " + string(recs[i].Key)
		recs[i].Annotations = map[string]string{"x": "y"}
	}
	full := newLinkIndex(recs)
	for _, p := range findFixturePages {
		page, err := joburl.Normalize(p)
		if err != nil {
			t.Fatal(err)
		}
		if a, b := fmt.Sprint(bare.hits(page)), fmt.Sprint(full.hits(page)); a != b {
			t.Errorf("%s: %s vs %s", page, a, b)
		}
	}
}

// jobsfindindex (joburl.ParseCanonical) and reconcile_identity
// (joburl.CanonicalKey) share one canonicalisation helper and produce identical
// canonical keys for Workday, Lever, Ashby, Greenhouse, and short-ID posting URLs.
func TestLinkIndexAndIdentityShareCanonicalKeys(t *testing.T) {
	cases := []struct {
		name string
		raw  string
		want string
	}{
		{"workday tenant", "http://acme.wd5.myworkdayjobs.com/en-US/careers/details/Engineer_JR1/apply/applyManually?utm_source=x", "https://acme.wd5.myworkdayjobs.com/careers/job/Engineer_JR1"},
		{"workday shared", "https://wd5.myworkdaysite.com/fr-FR/recruiting/acme/careers/job/Austin/Engineer_JR1", "https://wd5.myworkdaysite.com/recruiting/acme/careers/job/Engineer_JR1"},
		{"lever short id apply", "http://jobs.lever.co/acme/a1/apply?ref=dice", "https://jobs.lever.co/acme/a1"},
		{"ashby application", "https://jobs.ashbyhq.com/acme/uuid-2/application", "https://jobs.ashbyhq.com/acme/uuid-2"},
		{"greenhouse embed short id", "https://boards.greenhouse.io/embed/job_app?for=acme&token=42", "https://boards.greenhouse.io/acme/jobs/42"},
		{"greenhouse job-boards host", "http://job-boards.greenhouse.io/acme/jobs/4012345/?utm_source=li", "https://boards.greenhouse.io/acme/jobs/4012345"},
		{"query id param", "http://acme.example/careers/open/apply?gh_jid=77&utm_source=x", "https://acme.example/careers/open?gh_jid=77"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			parsed, err := joburl.ParseCanonical(tc.raw)
			if err != nil {
				t.Fatalf("ParseCanonical(%q): %v", tc.raw, err)
			}
			key, ok := joburl.CanonicalKey(tc.raw)
			if !ok || key != tc.want || parsed.Key != key {
				t.Fatalf("ParseCanonical.Key=%q CanonicalKey=(%q,%v), want %q", parsed.Key, key, ok, tc.want)
			}
			fromNorm := joburl.CanonicalFromNormalized(parsed.Norm)
			if fromNorm.Key != key {
				t.Fatalf("CanonicalFromNormalized.Key=%q, want %q", fromNorm.Key, key)
			}
		})
	}
}
