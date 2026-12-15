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

// TestExactIdentityWorkModeBeforeTrailingReqID verifies that a requisition ID
// trailing a work-mode suffix does not hide the work mode from titleWorkModes,
// conflictingModes, or title normalization in exact-identity matching.
func TestExactIdentityWorkModeBeforeTrailingReqID(t *testing.T) {
	for _, tc := range []struct {
		title string
		want  uint8
	}{
		{"Platform Engineer - Remote - R-20431", workModeRemote},
		{"Platform Engineer – Hybrid – R-20431", workModeHybrid},
		{"Platform Engineer - On-site | R-20431", workModeOnsite},
		{"Platform Engineer - Remote, R-20431", workModeRemote},
		{"Platform Engineer - Remote R-20431", workModeRemote},
		{"Platform Engineer - Remote (R-20431)", workModeRemote},
		{"Platform Engineer - Hybrid [12345]", workModeHybrid},
		{"Platform Engineer - Onsite {REQ-20431}", workModeOnsite},
		{"Platform Engineer, Onsite - R-20431", workModeOnsite},
		{"Platform Engineer, Remote, R-20431", workModeRemote},
		{"Platform Engineer, Hybrid (R-20431)", workModeHybrid},
		{"Platform Engineer - Remote Team Lead - R-20431", 0},
		{"Research Intern - Remote (Summer 2027)", 0},
		{"Research Intern - Remote - 2027", 0},
	} {
		if got := titleWorkModes(tc.title); got != tc.want {
			t.Errorf("titleWorkModes(%q) = %b, want %b", tc.title, got, tc.want)
		}
	}

	const empURL = "https://careers.acme.com/jobs/eng-42?req_id=R-20431"
	const jbURL = "https://www.linkedin.com/jobs/view/9000001?req_id=R-20431"

	// Onsite vs Remote - R-20431 must stay apart even when sharing a requisition ID.
	l, empKey, jbKey := exactPair(t, "Platform Engineer - Onsite", empURL, "Platform Engineer - Remote - R-20431", jbURL)
	for _, k := range []posting.Key{jbKey, empKey} {
		if got := rec(t, l, k).Status; got != posting.Live {
			t.Fatalf("%s status = %s, want live: Onsite and Remote - R-20431 are different jobs", k, got)
		}
	}

	// Same conflict check when the employer's key itself carries the requisition
	// (no title-agreement fallback needed): conflictingModes must still block it.
	ctx := context.Background()
	t0 := time.Date(2026, 11, 2, 9, 0, 0, 0, time.UTC)
	lKey := openLedger(t)
	wdEmpKey := posting.Key("wd:acme:R-20431")
	wdEmp := posting.Posting{
		Key: wdEmpKey, ATS: posting.Workday, Company: "Acme", Title: "Platform Engineer - Onsite",
		Location: "Austin, TX", URL: "https://acme.wd5.myworkdayjobs.com/en-US/careers/job/R-20431",
		Description: words("employerbody", 100),
	}
	wdJB := posting.Posting{
		Key: jbKey, ATS: posting.Page, SourceHost: "www.linkedin.com", Company: "Acme",
		Title: "Platform Engineer - Remote - R-20431", Location: "Austin, TX",
		URL: jbURL, Description: words("boardsummary", 12),
	}
	for i, p := range []posting.Posting{wdEmp, wdJB} {
		p := p
		at := t0.Add(time.Duration(i) * time.Minute)
		if err := lKey.Append(ctx, ledger.Event{V: ledger.SchemaVersion, At: at, SeenAt: at, Key: p.Key, Status: posting.Live, Posting: &p}); err != nil {
			t.Fatal(err)
		}
	}
	annotate(t, lKey, t0.Add(time.Hour), NearDupOptions{})
	for _, k := range []posting.Key{jbKey, wdEmpKey} {
		if got := rec(t, lKey, k).Status; got != posting.Live {
			t.Fatalf("%s status = %s, want live: Workday key req must not fold Onsite onto Remote - R-20431", k, got)
		}
	}

	// Remote vs Remote - R-20431 shares the work mode and agrees on normalized title,
	// so exact-identity folds the scraped copy onto the employer page.
	l, empKey, jbKey = exactPair(t, "Platform Engineer - Remote", empURL, "Platform Engineer - Remote - R-20431", jbURL)
	wantDuplicate(t, l, jbKey, empKey)
	if got := rec(t, l, jbKey).Annotations[AnnDupMethod]; got != DupMethodExactIdentity {
		t.Fatalf("dup.method = %q, want %q", got, DupMethodExactIdentity)
	}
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
