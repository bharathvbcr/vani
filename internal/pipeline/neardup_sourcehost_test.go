package pipeline

import (
	"context"
	"testing"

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
	const lookalikeKey = posting.Key("pg:my-dice-com-scrape:abc")
	const indeedKey = posting.Key("pg:www-indeed-co-uk-scrape:abc")
	const survivor = posting.Key("gh:acme:1")

	carryCalled := 0
	pol := survivorPolicy{
		WorkedOn: func(posting.Key, posting.Key) bool { return true },
		CarryOver: func(posting.Key, posting.Key) bool {
			carryCalled++
			return true
		},
	}

	// Lookalike employer host must NOT be carried over as a job-board copy.
	if demote, carried := pol.canDemote(lookalikeKey, posting.Digested, "my-dice.com", survivor); demote || carried || carryCalled != 0 {
		t.Fatalf("canDemote(my-dice.com) = (%v, %v), carryCalled=%d; want (false, false), 0", demote, carried, carryCalled)
	}

	// Real job-board SourceHost allows carryover.
	if demote, carried := pol.canDemote(indeedKey, posting.Digested, "www.indeed.co.uk", survivor); !demote || !carried || carryCalled != 1 {
		t.Fatalf("canDemote(www.indeed.co.uk) = (%v, %v), carryCalled=%d; want (true, true), 1", demote, carried, carryCalled)
	}

	// Legacy record without SourceHost preserves key-suffix fallback.
	if demote, carried := pol.canDemote(lookalikeKey, posting.Digested, "", survivor); !demote || !carried || carryCalled != 2 {
		t.Fatalf("legacy canDemote(empty SourceHost) = (%v, %v), carryCalled=%d; want (true, true), 2", demote, carried, carryCalled)
	}

	// Protected always stays fail-closed even for a real job-board SourceHost.
	protectPol := survivorPolicy{
		Protected: func(posting.Key) bool { return true },
		WorkedOn:  func(posting.Key, posting.Key) bool { return true },
		CarryOver: func(posting.Key, posting.Key) bool { return true },
	}
	if demote, carried := protectPol.canDemote(indeedKey, posting.Digested, "www.indeed.co.uk", survivor); demote || carried {
		t.Fatalf("protected canDemote = (%v, %v); want (false, false)", demote, carried)
	}

	// End-to-end through AnnotateNearDuplicates: a digested WorkedOn employer
	// posting on my-dice.com stays protected instead of carrying over.
	l := openLedger(t)
	jd := words("duty", 120)
	ndPut(t, l, survivor, "Acme", "Software Engineer", "Austin, TX", jd, t0, posting.Digested)
	p := posting.Posting{
		Key:         lookalikeKey,
		ATS:         lookalikeKey.ATS(),
		Company:     "Acme",
		Title:       "Software Engineer",
		Location:    "Austin, TX",
		Description: jd,
		SourceHost:  "my-dice.com",
	}
	ctx := context.Background()
	if err := l.Append(ctx, ledger.Event{V: ledger.SchemaVersion, At: t1, Key: lookalikeKey, Status: posting.Live, Posting: &p}); err != nil {
		t.Fatal(err)
	}
	if err := l.Append(ctx, ledger.Event{V: ledger.SchemaVersion, At: t1, Key: lookalikeKey, Status: posting.Digested, Reason: "test"}); err != nil {
		t.Fatal(err)
	}
	e2eCarry := 0
	rep := annotate(t, l, t1, NearDupOptions{
		WorkedOn:  func(copyK, _ posting.Key) bool { return copyK == lookalikeKey },
		CarryOver: func(posting.Key, posting.Key) bool { e2eCarry++; return true },
	})
	if rep.Duplicates != 0 || rep.DigestedEmployerKept != 1 || rep.DigestedBoardCarriedOver != 0 || e2eCarry != 0 {
		t.Fatalf("report %+v, e2eCarry=%d; want Duplicates=0 DigestedEmployerKept=1 DigestedBoardCarriedOver=0 e2eCarry=0", rep, e2eCarry)
	}
	wantStatus(t, l, lookalikeKey, posting.Digested)
}
