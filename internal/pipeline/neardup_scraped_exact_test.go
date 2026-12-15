package pipeline

import (
	"context"
	"testing"
	"time"

	"github.com/bharathvbcr/Vani/internal/ledger"
	"github.com/bharathvbcr/Vani/internal/posting"
)

// TestExactIdentityFoldsScrapedCopyOntoEmployerPage: a browser-scraped
// aggregator copy (pg:*-scrape:*, job-board tier) and an employer careers page
// (pg:<site>:*, employer tier) share the Page ATS code but not a source. A
// shared requisition id is identity across them, as it is for a Dice copy of a
// Workday posting; comparing Key.ATS() skipped every such pair.
func TestExactIdentityFoldsScrapedCopyOntoEmployerPage(t *testing.T) {
	ctx := context.Background()
	t0 := time.Date(2026, 11, 2, 9, 0, 0, 0, time.UTC)
	l := openLedger(t)
	empKey := posting.Key("pg:careers-acme-com:eng-42")
	jbKey := posting.Key("pg:www-linkedin-com-scrape:9000001")
	emp := posting.Posting{
		Key: empKey, ATS: posting.Page, Company: "Acme", Title: "Platform Engineer",
		Location: "Austin, TX", URL: "https://careers.acme.com/jobs/eng-42?req_id=R-4242",
		Description: words("employerbody", 100),
	}
	jb := posting.Posting{
		Key: jbKey, ATS: posting.Page, SourceHost: "www.linkedin.com", Company: "Acme",
		Title: "Platform Engineer", Location: "Austin, TX",
		URL:         "https://www.linkedin.com/jobs/view/9000001?req_id=R-4242",
		Description: words("boardsummary", 12),
	}
	if tierOfPosting(jbKey, jb.SourceHost) != tierJobBoard || tierOfPosting(empKey, "") != tierEmployer {
		t.Fatal("fixture tiers are wrong")
	}
	for i, p := range []posting.Posting{emp, jb} {
		p := p
		at := t0.Add(time.Duration(i) * time.Minute)
		if err := l.Append(ctx, ledger.Event{V: ledger.SchemaVersion, At: at, SeenAt: at, Key: p.Key, Status: posting.Live, Posting: &p}); err != nil {
			t.Fatal(err)
		}
	}
	annotate(t, l, t0.Add(time.Hour), NearDupOptions{})
	wantDuplicate(t, l, jbKey, empKey)
	if got := rec(t, l, jbKey).Annotations[AnnDupMethod]; got != DupMethodExactIdentity {
		t.Fatalf("dup.method = %q, want %q", got, DupMethodExactIdentity)
	}

	// Two employer pages of one site stay out of the rule: neither is a job
	// board, so exactIdentityCandidates never takes either as its subject.
	if got := rec(t, l, empKey).Status; got != posting.Live {
		t.Fatalf("employer page status = %s, want live", got)
	}
}

// TestExactIdentityKeepsConflictingWorkModesApart: a shared requisition id
// does not make an explicit Onsite posting and an explicit Remote one the same
// job (conflictingModes; "a different job on every path"). The scraped copy
// and the employer page of TestExactIdentityFoldsScrapedCopyOntoEmployerPage,
// with the titles' work modes made to conflict, stay apart.
func TestExactIdentityKeepsConflictingWorkModesApart(t *testing.T) {
	ctx := context.Background()
	t0 := time.Date(2026, 11, 2, 9, 0, 0, 0, time.UTC)
	l := openLedger(t)
	empKey := posting.Key("pg:careers-acme-com:eng-42")
	jbKey := posting.Key("pg:www-linkedin-com-scrape:9000001")
	emp := posting.Posting{
		Key: empKey, ATS: posting.Page, Company: "Acme", Title: "Platform Engineer - Onsite",
		Location: "Austin, TX", URL: "https://careers.acme.com/jobs/eng-42?req_id=R-4242",
		Description: words("employerbody", 100),
	}
	jb := posting.Posting{
		Key: jbKey, ATS: posting.Page, SourceHost: "www.linkedin.com", Company: "Acme",
		Title: "Platform Engineer - Remote", Location: "Austin, TX",
		URL:         "https://www.linkedin.com/jobs/view/9000001?req_id=R-4242",
		Description: words("boardsummary", 12),
	}
	if !workModesConflict(titleWorkModes(emp.Title), titleWorkModes(jb.Title)) {
		t.Fatal("fixture work modes do not conflict")
	}
	for i, p := range []posting.Posting{emp, jb} {
		p := p
		at := t0.Add(time.Duration(i) * time.Minute)
		if err := l.Append(ctx, ledger.Event{V: ledger.SchemaVersion, At: at, SeenAt: at, Key: p.Key, Status: posting.Live, Posting: &p}); err != nil {
			t.Fatal(err)
		}
	}
	annotate(t, l, t0.Add(time.Hour), NearDupOptions{})
	for _, k := range []posting.Key{jbKey, empKey} {
		if got := rec(t, l, k).Status; got != posting.Live {
			t.Fatalf("%s status = %s, want live: Onsite and Remote are different jobs", k, got)
		}
	}
}

// exactPair appends an employer page and a scraped job-board copy, both Live
// in Austin, TX, under the keys of TestExactIdentityFoldsScrapedCopyOntoEmployerPage,
// and runs the stage once.
func exactPair(t *testing.T, empTitle, empURL, jbTitle, jbURL string) (l ledger.Ledger, empKey, jbKey posting.Key) {
	t.Helper()
	ctx := context.Background()
	t0 := time.Date(2026, 11, 2, 9, 0, 0, 0, time.UTC)
	l = openLedger(t)
	empKey = posting.Key("pg:careers-acme-com:eng-42")
	jbKey = posting.Key("pg:www-linkedin-com-scrape:9000001")
	emp := posting.Posting{Key: empKey, ATS: posting.Page, Company: "Acme", Title: empTitle,
		Location: "Austin, TX", URL: empURL, Description: words("employerbody", 100)}
	jb := posting.Posting{Key: jbKey, ATS: posting.Page, SourceHost: "www.linkedin.com", Company: "Acme",
		Title: jbTitle, Location: "Austin, TX", URL: jbURL, Description: words("boardsummary", 12)}
	for i, p := range []posting.Posting{emp, jb} {
		p := p
		at := t0.Add(time.Duration(i) * time.Minute)
		if err := l.Append(ctx, ledger.Event{V: ledger.SchemaVersion, At: at, SeenAt: at, Key: p.Key, Status: posting.Live, Posting: &p}); err != nil {
			t.Fatal(err)
		}
	}
	annotate(t, l, t0.Add(time.Hour), NearDupOptions{})
	return l, empKey, jbKey
}

// TestExactIdentityReadsCommaWorkModes: "Platform Engineer, Onsite" states its
// work mode as plainly as "Platform Engineer - Onsite", so a shared requisition
// id does not fold it onto a Remote copy; the same mode on both sides still
// folds (PR #608 review).
func TestExactIdentityReadsCommaWorkModes(t *testing.T) {
	for _, tc := range []struct {
		title string
		want  uint8
	}{
		{"Platform Engineer, Onsite", workModeOnsite},
		{"Platform Engineer, On-site", workModeOnsite},
		{"Platform Engineer , Remote ", workModeRemote},
		{"Platform Engineer, Hybrid", workModeHybrid},
		{"Platform Engineer, Remote Sensing", 0},
		{"Remote Sensing Engineer, Austin", 0},
		{"Platform Engineer", 0},
		{"", 0},
	} {
		if got := titleWorkModes(tc.title); got != tc.want {
			t.Errorf("titleWorkModes(%q) = %b, want %b", tc.title, got, tc.want)
		}
	}
	const empURL = "https://careers.acme.com/jobs/eng-42?req_id=R-4242"
	const jbURL = "https://www.linkedin.com/jobs/view/9000001?req_id=R-4242"
	l, empKey, jbKey := exactPair(t, "Platform Engineer, Onsite", empURL, "Platform Engineer - Remote", jbURL)
	for _, k := range []posting.Key{jbKey, empKey} {
		if got := rec(t, l, k).Status; got != posting.Live {
			t.Fatalf("%s status = %s, want live: Onsite and Remote are different jobs", k, got)
		}
	}
	l, empKey, jbKey = exactPair(t, "Platform Engineer, Remote", empURL, "Platform Engineer - Remote", jbURL)
	wantDuplicate(t, l, jbKey, empKey)
}

// TestExactIdentityLinkIDNeedsTitleAgreement: a job_id in two links can be
// each source's own number for a different job. Shared only through links, it
// folds a same-company pair when the titles agree too (reqTitleAgrees); an id
// the employer's key itself carries (a Workday requisition) needs no more
// (dedup_policy_test, same_company_different_title) (PR #608 review).
func TestExactIdentityLinkIDNeedsTitleAgreement(t *testing.T) {
	const empURL = "https://careers.acme.com/jobs/eng-42?job_id=12345"
	const jbURL = "https://www.linkedin.com/jobs/view/9000001?job_id=12345"
	l, empKey, jbKey := exactPair(t, "Platform Engineer", empURL, "Payroll Accountant", jbURL)
	for _, k := range []posting.Key{jbKey, empKey} {
		if got := rec(t, l, k).Status; got != posting.Live {
			t.Fatalf("%s status = %s, want live: a link's job_id alone is not one job", k, got)
		}
	}
	l, empKey, jbKey = exactPair(t, "Platform Engineer", empURL, "Platform Engineer", jbURL)
	wantDuplicate(t, l, jbKey, empKey)
	if got := rec(t, l, jbKey).Annotations[AnnDupMethod]; got != DupMethodExactIdentity {
		t.Fatalf("dup.method = %q, want %q", got, DupMethodExactIdentity)
	}
}

// TestExactIdentityFoldsLegacyCrossBoardScrapedStubs verifies that
// AnnotateNearDuplicates resolves already-ingested < 30-word scraped
// aggregator stubs from distinct boards sharing an identity URL or requisition
// ID, while preserving same-board, cross-country, and work-mode guardrails.
func TestExactIdentityFoldsLegacyCrossBoardScrapedStubs(t *testing.T) {
	ctx := context.Background()
	t0 := time.Date(2026, 11, 2, 9, 0, 0, 0, time.UTC)

	appendBoth := func(t *testing.T, a, b posting.Posting) ledger.Ledger {
		t.Helper()
		l := openLedger(t)
		for i, p := range []posting.Posting{a, b} {
			p := p
			at := t0.Add(time.Duration(i) * time.Minute)
			if err := l.Append(ctx, ledger.Event{
				V: ledger.SchemaVersion, At: at, SeenAt: at, Key: p.Key, Status: posting.Live, Posting: &p,
			}); err != nil {
				t.Fatal(err)
			}
		}
		annotate(t, l, t0.Add(time.Hour), NearDupOptions{})
		return l
	}

	t.Run("shared apply URL folds second short cross-board stub", func(t *testing.T) {
		const sharedApply = "https://boards.greenhouse.io/acme/jobs/8123456"
		li := posting.Posting{
			Key: "pg:www-linkedin-com-scrape:1001", ATS: posting.Page, SourceHost: "www.linkedin.com",
			Company: "Acme", Title: "Platform Engineer", Location: "Austin, TX",
			URL: "https://www.linkedin.com/jobs/view/1001", ApplyURL: sharedApply, Description: words("shortstub", 12),
		}
		ind := posting.Posting{
			Key: "pg:www-indeed-com-scrape:2002", ATS: posting.Page, SourceHost: "www.indeed.com",
			Company: "Acme", Title: "Platform Engineer", Location: "United States",
			URL: "https://www.indeed.com/viewjob?jk=2002", ApplyURL: sharedApply, Description: words("otherstub", 12),
		}
		l := appendBoth(t, li, ind)
		wantDuplicate(t, l, ind.Key, li.Key)
		if got := rec(t, l, ind.Key).Annotations[AnnDupMethod]; got != DupMethodExactIdentity {
			t.Fatalf("dup.method = %q, want %q", got, DupMethodExactIdentity)
		}
	})

	t.Run("shared requisition ID folds second short cross-board stub", func(t *testing.T) {
		li := posting.Posting{
			Key: "pg:www-linkedin-com-scrape:1001", ATS: posting.Page, SourceHost: "www.linkedin.com",
			Company: "Acme", Title: "Platform Engineer", Location: "Austin, TX",
			URL: "https://www.linkedin.com/jobs/view/1001?req_id=R-5555", Description: words("shortstub", 12),
		}
		ind := posting.Posting{
			Key: "pg:www-indeed-com-scrape:2002", ATS: posting.Page, SourceHost: "www.indeed.com",
			Company: "Acme", Title: "Platform Engineer", Location: "United States",
			URL: "https://www.indeed.com/viewjob?jk=2002&req_id=R-5555", Description: words("otherstub", 12),
		}
		l := appendBoth(t, li, ind)
		wantDuplicate(t, l, ind.Key, li.Key)
		if got := rec(t, l, ind.Key).Annotations[AnnDupMethod]; got != DupMethodExactIdentity {
			t.Fatalf("dup.method = %q, want %q", got, DupMethodExactIdentity)
		}
	})

	t.Run("same-board, cross-country, conflicting-mode, and disagreeing-title stubs stay Live", func(t *testing.T) {
		const sharedApply = "https://boards.greenhouse.io/acme/jobs/8123456"
		cases := []struct {
			name string
			a, b posting.Posting
		}{
			{
				name: "same board",
				a: posting.Posting{
					Key: "pg:www-linkedin-com-scrape:1001", ATS: posting.Page, SourceHost: "www.linkedin.com",
					Company: "Acme", Title: "Platform Engineer", Location: "Austin, TX",
					URL: "https://www.linkedin.com/jobs/view/1001", ApplyURL: sharedApply, Description: words("shortstub", 12),
				},
				b: posting.Posting{
					Key: "pg:www-linkedin-com-scrape:1002", ATS: posting.Page, SourceHost: "www.linkedin.com",
					Company: "Acme", Title: "Platform Engineer", Location: "Austin, TX",
					URL: "https://www.linkedin.com/jobs/view/1002", ApplyURL: sharedApply, Description: words("otherstub", 12),
				},
			},
			{
				name: "cross-country on shared URL",
				a: posting.Posting{
					Key: "pg:www-linkedin-com-scrape:1001", ATS: posting.Page, SourceHost: "www.linkedin.com",
					Company: "Acme", Title: "Platform Engineer", Location: "Austin, TX",
					URL: "https://www.linkedin.com/jobs/view/1001", ApplyURL: sharedApply, Description: words("shortstub", 12),
				},
				b: posting.Posting{
					Key: "pg:www-indeed-com-scrape:2002", ATS: posting.Page, SourceHost: "www.indeed.com",
					Company: "Acme", Title: "Platform Engineer", Location: "London, UK",
					URL: "https://www.indeed.com/viewjob?jk=2002", ApplyURL: sharedApply, Description: words("otherstub", 12),
				},
			},
			{
				name: "conflicting work modes on shared URL",
				a: posting.Posting{
					Key: "pg:www-linkedin-com-scrape:1001", ATS: posting.Page, SourceHost: "www.linkedin.com",
					Company: "Acme", Title: "Platform Engineer - Onsite", Location: "Austin, TX",
					URL: "https://www.linkedin.com/jobs/view/1001", ApplyURL: sharedApply, Description: words("shortstub", 12),
				},
				b: posting.Posting{
					Key: "pg:www-indeed-com-scrape:2002", ATS: posting.Page, SourceHost: "www.indeed.com",
					Company: "Acme", Title: "Platform Engineer - Remote", Location: "Austin, TX",
					URL: "https://www.indeed.com/viewjob?jk=2002", ApplyURL: sharedApply, Description: words("otherstub", 12),
				},
			},
			{
				name: "link req_id with disagreeing titles",
				a: posting.Posting{
					Key: "pg:www-linkedin-com-scrape:1001", ATS: posting.Page, SourceHost: "www.linkedin.com",
					Company: "Acme", Title: "Platform Engineer", Location: "Austin, TX",
					URL: "https://www.linkedin.com/jobs/view/1001?job_id=55555", Description: words("shortstub", 12),
				},
				b: posting.Posting{
					Key: "pg:www-indeed-com-scrape:2002", ATS: posting.Page, SourceHost: "www.indeed.com",
					Company: "Acme", Title: "Payroll Accountant", Location: "Austin, TX",
					URL: "https://www.indeed.com/viewjob?jk=2002&job_id=55555", Description: words("otherstub", 12),
				},
			},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				l := appendBoth(t, tc.a, tc.b)
				for _, k := range []posting.Key{tc.a.Key, tc.b.Key} {
					if got := rec(t, l, k).Status; got != posting.Live {
						t.Fatalf("%s status = %s, want live", k, got)
					}
				}
			})
		}
	})
}
