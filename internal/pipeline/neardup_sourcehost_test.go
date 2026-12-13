package pipeline

import (
	"context"
	"testing"
	"time"

	"github.com/bharathvbcr/Vani/internal/ledger"
	"github.com/bharathvbcr/Vani/internal/posting"
)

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

func TestSurvivorPolicyCanDemoteUsesSourceHost(t *testing.T) {
	const lookalike = "pg:my-dice-com-scrape:abc"
	const aggregator = "pg:www-indeed-co-uk-scrape:abc"
	const survivor = "gh:acme:1"

	carryCalls := 0
	pol := survivorPolicy{
		WorkedOn:  func(copy, surv posting.Key) bool { return true },
		CarryOver: func(copy, surv posting.Key) bool { carryCalls++; return true },
	}

	// Worked-on digested employer posting on an aggregator-lookalike host must
	// stay fail-closed and never invoke job-board CarryOver.
	if demote, carried := pol.canDemote(lookalike, posting.Digested, "my-dice.com", survivor); demote || carried || carryCalls != 0 {
		t.Fatalf("canDemote(my-dice.com) = (%v, %v), carryCalls=%d; want (false, false), 0", demote, carried, carryCalls)
	}

	// Real job-board copy on a regional aggregator host carries over when
	// CarryOver succeeds.
	if demote, carried := pol.canDemote(aggregator, posting.Digested, "www.indeed.co.uk", survivor); !demote || !carried || carryCalls != 1 {
		t.Fatalf("canDemote(www.indeed.co.uk) = (%v, %v), carryCalls=%d; want (true, true), 1", demote, carried, carryCalls)
	}

	// Missing or failing CarryOver keeps the copy fail-closed.
	noCarry := survivorPolicy{WorkedOn: func(posting.Key, posting.Key) bool { return true }}
	if demote, carried := noCarry.canDemote(aggregator, posting.Digested, "www.indeed.co.uk", survivor); demote || carried {
		t.Fatalf("canDemote(nil CarryOver) = (%v, %v), want (false, false)", demote, carried)
	}
	failCarry := survivorPolicy{
		WorkedOn:  func(posting.Key, posting.Key) bool { return true },
		CarryOver: func(posting.Key, posting.Key) bool { return false },
	}
	if demote, carried := failCarry.canDemote(aggregator, posting.Digested, "www.indeed.co.uk", survivor); demote || carried {
		t.Fatalf("canDemote(failing CarryOver) = (%v, %v), want (false, false)", demote, carried)
	}
}

func TestNearDupCanDemoteRespectsSourceHostOnLookalikeEmployer(t *testing.T) {
	ctx := context.Background()
	l := openLedger(t)
	jd := words("duty", 120)
	t0 := time.Date(2026, 6, 1, 10, 0, 0, 0, time.UTC)
	t1 := t0.Add(time.Hour)

	empKey, err := posting.GreenhouseKey("acme", "1")
	if err != nil {
		t.Fatal(err)
	}
	ndPut(t, l, empKey, "Acme", "Senior Software Engineer", "Austin, TX", jd, t0, posting.Digested)

	// Second employer posting scraped from a Dice-lookalike host with real
	// SourceHost "my-dice.com" and owner work.
	copyK := posting.Key("pg:my-dice-com-scrape:abc")
	p := posting.Posting{
		Key:         copyK,
		ATS:         posting.Page,
		SourceHost:  "my-dice.com",
		Company:     "Acme",
		Title:       "Senior Software Engineer",
		Location:    "Austin, TX",
		Description: jd,
	}
	if err := l.Append(ctx, ledger.Event{V: ledger.SchemaVersion, At: t1, Key: copyK, Status: posting.Live, Posting: &p}); err != nil {
		t.Fatal(err)
	}
	if err := l.Append(ctx, ledger.Event{V: ledger.SchemaVersion, At: t1, Key: copyK, Status: posting.Digested, Reason: "test"}); err != nil {
		t.Fatal(err)
	}

	carryCalls := 0
	opt := NearDupOptions{
		WorkedOn:  func(copy, surv posting.Key) bool { return copy == copyK },
		CarryOver: func(copy, surv posting.Key) bool { carryCalls++; return true },
	}
	rep := annotate(t, l, t1, opt)
	if rep.Duplicates != 0 || rep.DigestedEmployerKept != 1 || carryCalls != 0 {
		t.Fatalf("report=%+v carryCalls=%d, want Duplicates=0 DigestedEmployerKept=1 carryCalls=0", rep, carryCalls)
	}
	wantStatus(t, l, copyK, posting.Digested)
	rerunWritesNothing(t, l, opt)
}
