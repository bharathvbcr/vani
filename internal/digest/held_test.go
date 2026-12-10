package digest

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/bharathvbcr/Vani/internal/ledger"
	"github.com/bharathvbcr/Vani/internal/marks"
	"github.com/bharathvbcr/Vani/internal/posting"
)

func TestDigestExcludesHeldAndExpiredAndLabelsSavedHeld(t *testing.T) {
	openExplained := aged(rec("gh:a:open", posting.Explained, "Open Explained", fit("strong_fit")), 1)
	heldExplained := aged(rec("gh:a:held-new", posting.Held, "Held New", fit("strong_fit")), 1)
	heldDigested := aged(rec("gh:a:held-top", posting.Held, "Held Top", fit("strong_fit")), 2)
	expiredPartial := aged(rec("pg:indeed:expired", posting.Dead, "Expired Partial", fit("strong_fit")), 22)
	openDigested := aged(rec("gh:a:top", posting.Digested, "Open Top", fit("strong_fit")), 5)
	savedOpen := aged(rec("gh:a:saved-open", posting.Digested, "Saved Open Role", fit("strong_fit")), 2)
	savedHeld := aged(rec("gh:a:saved-held", posting.Held, "Saved Held Role", fit("strong_fit")), 2)

	m := map[posting.Key]marks.Mark{
		savedOpen.Key: marks.Saved,
		savedHeld.Key: marks.Saved,
	}
	recs := []ledger.Record{openExplained, heldExplained, heldDigested, expiredPartial, openDigested, savedOpen, savedHeld}

	md, keys, shown := RenderShown(recs, m, day, Counts{}, Options{
		TopOpen:          10,
		ExploreBelowFold: 5,
		ExploreDropped:   5,
	})

	// Only openExplained is returned as a new digest key.
	if !slices.Equal(keys, []posting.Key{openExplained.Key}) {
		t.Fatalf("new keys = %v, want [%s]", keys, openExplained.Key)
	}
	// Top open excludes heldDigested and expiredPartial.
	if got := sectionKeys(shown, SectionTopOpen); !slices.Equal(got, []string{string(openDigested.Key)}) {
		t.Fatalf("top open = %v, want [%s]", got, openDigested.Key)
	}
	// Explore excludes held and expired dead postings.
	for _, s := range shown {
		if s.Section == SectionExplore && (s.Key == heldExplained.Key || s.Key == heldDigested.Key || s.Key == expiredPartial.Key) {
			t.Fatalf("explore included held/expired key %s", s.Key)
		}
	}
	// Saved includes both savedOpen and savedHeld, with [held] inline on savedHeld only.
	if got := sectionKeys(shown, SectionSaved); !slices.Contains(got, string(savedOpen.Key)) || !slices.Contains(got, string(savedHeld.Key)) {
		t.Fatalf("saved keys = %v, want both %s and %s", got, savedOpen.Key, savedHeld.Key)
	}
	if !strings.Contains(md, "Saved Held Role at Acme [held]:") {
		t.Fatalf("expected inline [held] label for saved held role in digest:\n%s", md)
	}
	if strings.Contains(md, "Saved Open Role at Acme [held]:") {
		t.Fatalf("open saved role should not carry [held] label:\n%s", md)
	}
}

func TestTopOpenAgeCapExcludesLongLivedRoles(t *testing.T) {
	young := aged(rec("gh:a:young", posting.Digested, "Young Strong", fit("strong_fit")), 20)
	ancient := aged(rec("gh:a:ancient", posting.Digested, "Ancient Strong", fit("strong_fit")), 45)
	recs := []ledger.Record{young, ancient}

	// Default age cap (30 days): young is included, ancient (45d) is excluded.
	_, _, shown := RenderShown(recs, nil, day, Counts{}, Options{TopOpen: 10})
	if got := sectionKeys(shown, SectionTopOpen); !slices.Equal(got, []string{string(young.Key)}) {
		t.Fatalf("default age cap top open = %v, want [%s]", got, young.Key)
	}

	// Custom age cap (60 days): both are included.
	_, _, shown = RenderShown(recs, nil, day, Counts{}, Options{TopOpen: 10, TopOpenMaxAge: 60 * 24 * time.Hour})
	if got := sectionKeys(shown, SectionTopOpen); len(got) != 2 {
		t.Fatalf("60d age cap top open = %v, want 2 roles", got)
	}
}
