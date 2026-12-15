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
