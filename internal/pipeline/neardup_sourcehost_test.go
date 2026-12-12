package pipeline

import "testing"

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
