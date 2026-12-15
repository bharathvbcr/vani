package pipeline

import (
	"context"
	"testing"
	"time"

	"github.com/bharathvbcr/Vani/internal/ledger"
	"github.com/bharathvbcr/Vani/internal/posting"
)

// tierOf is a test-only helper for fixtures without SourceHost metadata.
func tierOf(k posting.Key) int8 {
	return tierOfPosting(k, "")
}

func TestTierOfPostingUsesSourceHost(t *testing.T) {
	// my-dice.com has a scrape token ending in "-dice-com", but real SourceHost
	// keeps it in tierEmployer.
	if got := tierOfPosting("pg:my-dice-com-scrape:abc", "my-dice.com"); got != tierEmployer {
		t.Fatalf("tierOfPosting(my-dice.com) = %d, want tierEmployer (%d)", got, tierEmployer)
	}
	// Regional aggregator ccTLD ranks in tierJobBoard.
	if got := tierOfPosting("pg:www-indeed-co-uk-scrape:abc", "www.indeed.co.uk"); got != tierJobBoard {
		t.Fatalf("tierOfPosting(www.indeed.co.uk) = %d, want tierJobBoard (%d)", got, tierJobBoard)
	}
	for _, tc := range []struct {
		key  posting.Key
		host string
	}{
		{"pg:himalayas-app-scrape:abc", "himalayas.app"},
		{"pg:remoteok-com-scrape:abc", "www.remoteok.com"},
		{"pg:www-adzuna-com-mx-scrape:abc", "www.adzuna.com.mx"},
	} {
		if got := tierOfPosting(tc.key, tc.host); got != tierJobBoard {
			t.Fatalf("tierOfPosting(%q, %q) = %d, want tierJobBoard (%d)", tc.key, tc.host, got, tierJobBoard)
		}
	}
	// Spoofed suffix stays tierEmployer.
	if got := tierOfPosting("pg:indeed-co-uk-evil-test-scrape:abc", "indeed.co.uk.evil.test"); got != tierEmployer {
		t.Fatalf("tierOfPosting(indeed.co.uk.evil.test) = %d, want tierEmployer (%d)", got, tierEmployer)
	}
	// Legacy record without SourceHost falls back to key-based matching.
	if got := tierOfPosting("pg:www-indeed-co-uk-scrape:abc", ""); got != tierJobBoard {
		t.Fatalf("legacy tierOfPosting(www-indeed-co-uk-scrape, '') = %d, want tierJobBoard (%d)", got, tierJobBoard)
	}
}

// TestSurvivorPolicyIdentityTierUsesSourceHost guards the merge of the
// SourceHost tier (src-boards lane, #310) into survivorPolicy (pipe-dedup-loc
// lane, #320): the exact-identity tier of an existing record is read from its
// SourceHost, so a scraped employer page on my-dice.com is never ranked or
// demoted as a Dice job-board copy.
func TestSurvivorPolicyIdentityTierUsesSourceHost(t *testing.T) {
	const k = "pg:my-dice-com-scrape:abc"
	const rival = "gh:acme:1"
	if got := (survivorPolicy{}).identityTier(k, posting.Live, "my-dice.com", rival); got != tierEmployer {
		t.Fatalf("identityTier(my-dice.com) = %d, want tierEmployer (%d)", got, tierEmployer)
	}
	if got := (survivorPolicy{}).identityTier(k, posting.Live, "", rival); got != tierJobBoard {
		t.Fatalf("legacy identityTier(no SourceHost) = %d, want tierJobBoard (%d)", got, tierJobBoard)
	}
	if got := (survivorPolicy{}).identityTier("pg:www-indeed-co-uk-scrape:abc", posting.Live, "www.indeed.co.uk", rival); got != tierJobBoard {
		t.Fatalf("identityTier(www.indeed.co.uk) = %d, want tierJobBoard (%d)", got, tierJobBoard)
	}
	protect := survivorPolicy{Protected: func(posting.Key) bool { return true }}
	if protect.jobBoardRetainsSurvivor(k, posting.Live, "my-dice.com", rival) {
		t.Fatal("an employer page on my-dice.com was treated as a protected job-board survivor")
	}
	if !protect.jobBoardRetainsSurvivor("pg:www-indeed-co-uk-scrape:abc", posting.Live, "www.indeed.co.uk", rival) {
		t.Fatal("a protected Indeed copy lost its survivor status")
	}
}

// TestSurvivorPolicyCanDemoteUsesSourceHost verifies that survivorPolicy.canDemote
// classifies the copy with tierOfPosting(copyRec.Key, copyRec.Posting.SourceHost)
// rather than key-only tierOf:
//   - a Digested worked-on scraped job-board copy whose key slug does not name
//     an aggregator, but whose SourceHost is an aggregator, carries over and
//     demotes onto an employer survivor;
//   - a Digested worked-on employer page whose key slug ends in "-dice-com",
//     but whose SourceHost is "my-dice.com", is classified as tierEmployer and
//     never invokes job-board CarryOver.
func TestSurvivorPolicyCanDemoteUsesSourceHost(t *testing.T) {
	const survivor = posting.Key("gh:acme:1")

	t.Run("unit: aggregator SourceHost carries over despite non-aggregator slug", func(t *testing.T) {
		carried := false
		pol := survivorPolicy{
			WorkedOn: func(copyKey, surv posting.Key) bool { return copyKey == "pg:custom-board:1" && surv == survivor },
			CarryOver: func(copyKey, surv posting.Key) bool {
				carried = true
				return copyKey == "pg:custom-board:1" && surv == survivor
			},
		}
		copyRec := ledger.Record{
			Key:    "pg:custom-board:1",
			Status: posting.Digested,
			Posting: posting.Posting{
				Key:        "pg:custom-board:1",
				ATS:        posting.Page,
				SourceHost: "www.indeed.co.uk",
			},
		}
		demote, carriedOver := pol.canDemote(copyRec, survivor)
		if !demote || !carriedOver || !carried {
			t.Fatalf("canDemote = (%v, %v), carried=%v; want (true, true), carried=true", demote, carriedOver, carried)
		}
	})

	t.Run("unit: employer SourceHost blocks job-board carryover despite -dice-com slug", func(t *testing.T) {
		carried := false
		pol := survivorPolicy{
			WorkedOn: func(copyKey, _ posting.Key) bool { return copyKey == "pg:my-dice-com-scrape:abc" },
			CarryOver: func(_, _ posting.Key) bool {
				carried = true
				return true
			},
		}
		copyRec := ledger.Record{
			Key:    "pg:my-dice-com-scrape:abc",
			Status: posting.Digested,
			Posting: posting.Posting{
				Key:        "pg:my-dice-com-scrape:abc",
				ATS:        posting.Page,
				SourceHost: "my-dice.com",
			},
		}
		demote, carriedOver := pol.canDemote(copyRec, survivor)
		if demote || carriedOver || carried {
			t.Fatalf("canDemote = (%v, %v), carried=%v; want (false, false), carried=false", demote, carriedOver, carried)
		}
	})

	t.Run("unit: legacy record without SourceHost falls back to its key (from #400)", func(t *testing.T) {
		pol := survivorPolicy{
			WorkedOn:  func(posting.Key, posting.Key) bool { return true },
			CarryOver: func(posting.Key, posting.Key) bool { return true },
		}
		copyRec := ledger.Record{Key: "pg:www-indeed-co-uk-scrape:abc", Status: posting.Digested,
			Posting: posting.Posting{Key: "pg:www-indeed-co-uk-scrape:abc", ATS: posting.Page}}
		if demote, carried := pol.canDemote(copyRec, survivor); !demote || !carried {
			t.Fatalf("legacy canDemote = (%v, %v), want (true, true)", demote, carried)
		}
	})

	t.Run("end-to-end: AnnotateNearDuplicates carries over worked-on SourceHost job-board copy", func(t *testing.T) {
		ctx := context.Background()
		t0 := time.Date(2026, 4, 1, 9, 0, 0, 0, time.UTC)
		l := openLedger(t)
		desc := words("build distributed storage services and pipelines", 80)

		jbKey := posting.Key("pg:custom-board:1")
		if err := l.Append(ctx, ledger.Event{
			V: ledger.SchemaVersion, At: t0, Key: jbKey, Status: posting.Live, Reason: "new",
			Posting: &posting.Posting{
				Key: jbKey, ATS: posting.Page, Company: "Acme", Title: "Staff Engineer",
				Location: "Remote", SourceHost: "www.indeed.co.uk", Description: desc,
			},
		}); err != nil {
			t.Fatal(err)
		}
		if err := l.Append(ctx, ledger.Event{V: ledger.SchemaVersion, At: t0.Add(time.Minute), Key: jbKey, Status: posting.Digested, Reason: "digested"}); err != nil {
			t.Fatal(err)
		}

		if err := l.Append(ctx, ledger.Event{
			V: ledger.SchemaVersion, At: t0.Add(time.Hour), Key: survivor, Status: posting.Live, Reason: "new",
			Posting: &posting.Posting{
				Key: survivor, ATS: posting.Greenhouse, Company: "Acme", Title: "Staff Engineer",
				Location: "Remote", Description: desc,
			},
		}); err != nil {
			t.Fatal(err)
		}
		if err := l.Append(ctx, ledger.Event{V: ledger.SchemaVersion, At: t0.Add(time.Hour + time.Minute), Key: survivor, Status: posting.Digested, Reason: "digested"}); err != nil {
			t.Fatal(err)
		}

		carried := false
		rep, err := AnnotateNearDuplicates(ctx, l, t0.Add(2*time.Hour), NearDupOptions{
			WorkedOn: func(copyKey, surv posting.Key) bool { return copyKey == jbKey && surv == survivor },
			CarryOver: func(copyKey, surv posting.Key) bool {
				carried = true
				return copyKey == jbKey && surv == survivor
			},
		})
		if err != nil {
			t.Fatal(err)
		}
		if !carried || rep.Duplicates != 1 {
			t.Fatalf("carried=%v, report=%+v; want carried=true Duplicates=1", carried, rep)
		}
		wantDuplicate(t, l, jbKey, survivor)
		wantStatus(t, l, survivor, posting.Digested)
	})
}

// A digested, worked-on posting scraped from an employer host whose key slug
// looks like an aggregator (my-dice.com) stays protected end to end instead of
// being carried over as a job-board copy (ported from #483).
func TestNearDupLookalikeEmployerHostIsNotCarriedOver(t *testing.T) {
	const lookalikeKey = posting.Key("pg:my-dice-com-scrape:abc")
	const survivor = posting.Key("gh:acme:1")
	l := openLedger(t)
	jd := words("duty", 120)
	ndPut(t, l, survivor, "Acme", "Software Engineer", "Austin, TX", jd, t0, posting.Digested)
	p := posting.Posting{Key: lookalikeKey, ATS: lookalikeKey.ATS(), Company: "Acme", Title: "Software Engineer",
		Location: "Austin, TX", Description: jd, SourceHost: "my-dice.com"}
	ctx := context.Background()
	if err := l.Append(ctx, ledger.Event{V: ledger.SchemaVersion, At: t1, Key: lookalikeKey, Status: posting.Live, Posting: &p}); err != nil {
		t.Fatal(err)
	}
	if err := l.Append(ctx, ledger.Event{V: ledger.SchemaVersion, At: t1, Key: lookalikeKey, Status: posting.Digested, Reason: "test"}); err != nil {
		t.Fatal(err)
	}
	carried := 0
	rep := annotate(t, l, t1, NearDupOptions{
		WorkedOn:  func(copyK, _ posting.Key) bool { return copyK == lookalikeKey },
		CarryOver: func(posting.Key, posting.Key) bool { carried++; return true },
	})
	if rep.Duplicates != 0 || rep.DigestedEmployerKept != 1 || rep.DigestedBoardCarriedOver != 0 || carried != 0 {
		t.Fatalf("report %+v, carried=%d; want Duplicates=0 DigestedEmployerKept=1 DigestedBoardCarriedOver=0 carried=0", rep, carried)
	}
	wantStatus(t, l, lookalikeKey, posting.Digested)
}
