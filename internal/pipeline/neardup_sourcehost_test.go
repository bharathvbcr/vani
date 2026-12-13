package pipeline

import (
	"testing"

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
	const survivor = posting.Key("gh:acme:1")

	t.Run("sourcehost_job_board_allows_carryover", func(t *testing.T) {
		carryCalled := false
		pol := survivorPolicy{
			WorkedOn:  func(posting.Key, posting.Key) bool { return true },
			CarryOver: func(posting.Key, posting.Key) bool { carryCalled = true; return true },
		}
		// Non-aggregator slug classified as job board only via SourceHost.
		demote, carried := pol.canDemote("pg:custom-board-scrape:abc", posting.Digested, "www.indeed.co.uk", survivor)
		if !demote || !carried || !carryCalled {
			t.Fatalf("canDemote(custom-board, www.indeed.co.uk) = (%v, %v) carryCalled=%v, want (true, true) carryCalled=true", demote, carried, carryCalled)
		}
	})

	t.Run("employer_with_aggregator_like_slug_denies_carryover", func(t *testing.T) {
		carryCalled := false
		pol := survivorPolicy{
			WorkedOn:  func(posting.Key, posting.Key) bool { return true },
			CarryOver: func(posting.Key, posting.Key) bool { carryCalled = true; return true },
		}
		// Slug looks like Dice, but SourceHost keeps it in tierEmployer.
		demote, carried := pol.canDemote("pg:my-dice-com-scrape:abc", posting.Digested, "my-dice.com", survivor)
		if demote || carried || carryCalled {
			t.Fatalf("canDemote(my-dice-com-scrape, my-dice.com) = (%v, %v) carryCalled=%v, want (false, false) carryCalled=false", demote, carried, carryCalled)
		}
	})

	t.Run("legacy_empty_sourcehost_falls_back_to_key", func(t *testing.T) {
		pol := survivorPolicy{
			WorkedOn:  func(posting.Key, posting.Key) bool { return true },
			CarryOver: func(posting.Key, posting.Key) bool { return true },
		}
		demote, carried := pol.canDemote("pg:www-indeed-co-uk-scrape:abc", posting.Digested, "", survivor)
		if !demote || !carried {
			t.Fatalf("legacy canDemote(www-indeed-co-uk-scrape, '') = (%v, %v), want (true, true)", demote, carried)
		}
	})
}
