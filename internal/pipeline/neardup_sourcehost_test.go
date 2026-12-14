package pipeline

import (
	"context"
	"fmt"
	"strings"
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
	const surv posting.Key = "gh:acme:1"
	alwaysWorked := func(posting.Key, posting.Key) bool { return true }

	t.Run("scraped aggregator with non-scrape slug and SourceHost invokes CarryOver", func(t *testing.T) {
		called := false
		p := survivorPolicy{
			WorkedOn: alwaysWorked,
			CarryOver: func(copy, s posting.Key) bool {
				called = true
				return copy == "pg:my-search:1" && s == surv
			},
		}
		demote, carried := p.canDemote("pg:my-search:1", posting.Digested, "dice.com", surv)
		if !called || !demote || !carried {
			t.Fatalf("canDemote(pg:my-search:1, dice.com) = (%v, %v), called=%v; want (true, true), called=true", demote, carried, called)
		}
	})

	t.Run("employer host with aggregator-like slug never invokes CarryOver", func(t *testing.T) {
		called := false
		p := survivorPolicy{
			WorkedOn: alwaysWorked,
			CarryOver: func(posting.Key, posting.Key) bool {
				called = true
				return true
			},
		}
		demote, carried := p.canDemote("pg:my-dice-com-scrape:1", posting.Digested, "my-dice.com", surv)
		if called || demote || carried {
			t.Fatalf("canDemote(pg:my-dice-com-scrape:1, my-dice.com) = (%v, %v), called=%v; want (false, false), called=false", demote, carried, called)
		}
	})

	t.Run("legacy scraped aggregator without SourceHost falls back to key", func(t *testing.T) {
		called := false
		p := survivorPolicy{
			WorkedOn: alwaysWorked,
			CarryOver: func(posting.Key, posting.Key) bool {
				called = true
				return true
			},
		}
		demote, carried := p.canDemote("pg:www-indeed-com-scrape:1", posting.Digested, "", surv)
		if !called || !demote || !carried {
			t.Fatalf("canDemote(legacy indeed, '') = (%v, %v), called=%v; want (true, true), called=true", demote, carried, called)
		}
	})

	t.Run("AnnotateNearDuplicates propagates SourceHost into canDemote", func(t *testing.T) {
		t0 := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
		t1 := t0.Add(time.Hour)
		var jd strings.Builder
		for i := range 100 {
			fmt.Fprintf(&jd, "duty%d ", i)
		}
		desc := jd.String()

		// Scraped aggregator copy with SourceHost="dice.com" carries over and folds.
		l1 := openLedger(t)
		survP := posting.Posting{Key: surv, ATS: posting.Greenhouse, Company: "Acme", Title: "Senior ML Engineer", Location: "Remote", Description: desc}
		aggP := posting.Posting{Key: "pg:my-search:1", ATS: posting.Page, SourceHost: "dice.com", Company: "Acme", Title: "Senior ML Engineer", Location: "Remote", Description: desc}
		for _, ev := range []ledger.Event{
			{V: ledger.SchemaVersion, At: t0, Key: survP.Key, Status: posting.Digested, Posting: &survP},
			{V: ledger.SchemaVersion, At: t1, Key: aggP.Key, Status: posting.Digested, Posting: &aggP},
		} {
			if err := l1.Append(context.Background(), ev); err != nil {
				t.Fatal(err)
			}
		}
		carryCalled := false
		rep, err := AnnotateNearDuplicates(context.Background(), l1, t1.Add(time.Minute), NearDupOptions{
			WorkedOn: alwaysWorked,
			CarryOver: func(copy, s posting.Key) bool {
				carryCalled = true
				return copy == aggP.Key && s == survP.Key
			},
		})
		if err != nil {
			t.Fatal(err)
		}
		if !carryCalled || rep.DigestedBoardCarriedOver != 1 || rep.DigestedBoardKept != 0 || rep.DigestedBoardDuplicates != 1 {
			t.Fatalf("carryCalled=%v report=%+v, want called=true carriedOver=1 kept=0 boardDups=1", carryCalled, rep)
		}
		gotAgg, ok := l1.Get(aggP.Key)
		if !ok || gotAgg.Status != posting.Duplicate || gotAgg.Annotations[DuplicateOfKey] != string(survP.Key) {
			t.Fatalf("agg record = %+v, want Duplicate of %s", gotAgg, survP.Key)
		}

		// Employer lookalike host with SourceHost="my-dice.com" never invokes CarryOver.
		l2 := openLedger(t)
		lookalikeP := posting.Posting{Key: "pg:my-dice-com-scrape:1", ATS: posting.Page, SourceHost: "my-dice.com", Company: "Acme", Title: "Senior ML Engineer", Location: "Remote", Description: desc}
		for _, ev := range []ledger.Event{
			{V: ledger.SchemaVersion, At: t0, Key: survP.Key, Status: posting.Digested, Posting: &survP},
			{V: ledger.SchemaVersion, At: t1, Key: lookalikeP.Key, Status: posting.Digested, Posting: &lookalikeP},
		} {
			if err := l2.Append(context.Background(), ev); err != nil {
				t.Fatal(err)
			}
		}
		lookalikeCalled := false
		rep2, err := AnnotateNearDuplicates(context.Background(), l2, t1.Add(time.Minute), NearDupOptions{
			WorkedOn: alwaysWorked,
			CarryOver: func(posting.Key, posting.Key) bool {
				lookalikeCalled = true
				return true
			},
		})
		if err != nil {
			t.Fatal(err)
		}
		if lookalikeCalled || rep2.DigestedBoardCarriedOver != 0 || rep2.DigestedEmployerKept != 1 {
			t.Fatalf("lookalikeCalled=%v report=%+v, want called=false carriedOver=0 employerKept=1", lookalikeCalled, rep2)
		}
		gotLook, ok := l2.Get(lookalikeP.Key)
		if !ok || gotLook.Status != posting.Digested {
			t.Fatalf("lookalike status = %v, want Digested", gotLook.Status)
		}
	})
}
