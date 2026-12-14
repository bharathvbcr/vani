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
	const rival = "gh:acme:1"
	wantMatch := CarryOverMatch{Widened: true, PlaceWidened: true, Score: 0.95}
	var gotMatch CarryOverMatch
	calls := 0
	pol := survivorPolicy{
		WorkedOn: func(posting.Key, posting.Key) bool { return true },
		CarryOver: func(_ posting.Key, _ posting.Key, m CarryOverMatch) bool {
			calls++
			gotMatch = m
			return true
		},
	}

	// Non-aggregator SourceHost classifies lookalike scrape slug as tierEmployer: never invokes CarryOver.
	demote, carried := pol.canDemote("pg:my-dice-com-scrape:1", posting.Digested, "my-dice.com", rival, wantMatch)
	if demote || carried || calls != 0 {
		t.Fatalf("canDemote(my-dice.com) = (%v, %v) calls=%d, want (false, false) calls=0", demote, carried, calls)
	}

	// Aggregator SourceHost classifies non-scrape pg: key as tierJobBoard: invokes CarryOver and forwards match.
	demote, carried = pol.canDemote("pg:my-search:1", posting.Digested, "dice.com", rival, wantMatch)
	if !demote || !carried || calls != 1 || gotMatch != wantMatch {
		t.Fatalf("canDemote(dice.com) = (%v, %v) calls=%d match=%+v, want (true, true) calls=1 match=%+v", demote, carried, calls, gotMatch, wantMatch)
	}
}
