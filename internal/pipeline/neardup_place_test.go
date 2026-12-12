package pipeline

import (
	"strings"
	"testing"

	"github.com/bharathvbcr/Vani/internal/posting"
)

func TestBoardPlaceFit(t *testing.T) {
	long := strings.Repeat("Austin, TX; ", 50000)
	for _, tc := range []struct {
		name            string
		board, employer string
		boardRemote     bool
		employerRemote  bool
		want            placeFit
	}{
		{"same text", "Austin, TX", "Austin, TX", false, false, placeEqual},
		{"USA spelled out", "Santa Ana, California, USA", "Santa Ana, California, United States", false, false, placeEqual},
		{"both empty", "", "", false, false, placeEqual},
		{"board empty", "", "Denver, CO", false, false, placeUnnamed},
		{"employer empty", "Denver, CO", "", false, false, placeUnnamed},
		{"board remote only", "Remote", "Denver, CO", false, false, placeUnnamed},
		{"board country only", "United States", "Denver, CO", true, false, placeCountry},
		{"board remote with a country scope", "Remote - US", "San Francisco, CA", false, false, placeCountry},
		{"employer country only", "Austin, TX", "United States", false, false, placeCountry},
		{"country against a city of it", "United States", "Denver, CO", false, false, placeCountry},
		{"two countries against a remote scope naming both", "Canada; United States", "Remote (US & Canada)", false, false, placeCountry},
		{"empty against a remote scope", "", "Remote - US", false, false, placeUnnamed},
		{"country against remote in it", "United States", "Remote - United States", false, false, placeCountry},
		{"a country against a city of another", "Germany", "Austin, TX", false, false, placeConflict},
		{"remote scopes in two countries", "Remote - Canada", "Remote - US", false, false, placeConflict},
		{"regional remote Europe against US city", "Remote - Europe", "Austin, TX", false, false, placeConflict},
		{"US city against regional remote Europe", "Austin, TX", "Remote - Europe", false, false, placeConflict},
		{"regional remote EMEA against remote US", "Remote - EMEA", "Remote - US", false, false, placeConflict},
		{"regional remote APAC against remote Canada", "Remote - APAC", "Remote - Canada", false, false, placeConflict},
		{"regional remote LATAM against US city", "Remote - LATAM", "Austin, TX", false, false, placeConflict},
		{"different regional remote scopes", "Remote - Europe", "Remote - APAC", false, false, placeConflict},
		{"regional remote APAC against non-remote Europe", "Remote - APAC", "Europe", false, false, placeConflict},
		{"identical regional remote scopes", "Remote - Europe", "Remote - Europe", false, false, placeEqual},
		{"synonymous regional remote scopes", "Remote - EU", "Remote - Europe", false, false, placeEqual},
		{"mixed country and regional remote scope against country remote", "Remote (US, Europe)", "Remote - US", false, false, placeConflict},
		{"global remote scope against US city", "Remote (Anywhere)", "Austin, TX", false, false, placeConflict},
		{"synonymous global remote scopes", "Remote (Anywhere)", "Remote - Worldwide", false, false, placeEqual},
		{"a country against a city abroad", "United States", "Bangalore, India", false, false, placeConflict},
		{"the other way round", "Bangalore, India", "United States", false, false, placeConflict},
		{"a region against a country", "Europe", "United States", false, false, placeConflict},
		{"a town no table knows against a country", "Accra", "United States", false, false, placeConflict},
		{"a city of one country among several", "Toronto, ON", "Toronto, ON; Austin, TX", false, false, placeSubset},
		{"one city of a multi-city posting", "Austin, Texas, USA", "Austin, TX; Milpitas, CA", false, false, placeSubset},
		{"same places, only the remote flag differs", "Austin, TX", "Austin, TX", true, false, placeRemoteFlag},
		{"same city with conflicting country remote scopes", "Portland; Remote - US", "Portland; Remote - Canada", false, false, placeConflict},
		{"same city with conflicting region remote scopes", "Portland; Remote - Europe", "Portland; Remote - APAC", false, false, placeConflict},
		{"reordered multi-country remote scopes", "Remote (US, Canada)", "Remote (Canada, US)", false, false, placeEqual},
		{"same city with reordered multi-country remote scopes", "Portland; Remote (US, Canada)", "Portland; Remote (Canada, US)", false, false, placeEqual},
		{"same city, board remote-scoped vs onsite employer", "Austin, TX; Remote - US", "Austin, TX", false, false, placeRemoteFlag},
		{"same city, onsite board vs remote-scoped employer", "Austin, TX", "Austin, TX; Remote - US", false, false, placeRemoteFlag},
		// Directional remote-scope containment across all placeFitOf branches.
		{"subset city with conflicting remote scopes", "Toronto, ON; Remote - Canada", "Toronto, ON; Austin, TX; Remote - US", false, false, placeConflict},
		{"area fit with conflicting regional remote scopes", "Portland; Remote - Europe", "Portland (HQ); Remote - APAC", false, false, placeConflict},
		{"state fit with broader board remote scope", "Washington, USA; Remote (US, Canada)", "Seattle, WA; Remote - US", false, false, placeConflict},
		{"broader remote scope onto narrower remote scope", "Remote (US, Canada)", "Remote - US", false, false, placeConflict},
		{"narrower remote scope onto broader remote scope", "Remote - US", "Remote (US, Canada)", false, false, placeCountry},
		{"same city, narrower remote scope onto broader remote scope", "Portland, OR; Remote - US", "Portland, OR; Remote (US, Canada)", false, false, placeRemoteFlag},
		{"same city, broader remote scope onto narrower remote scope", "Portland, OR; Remote (US, Canada)", "Portland, OR; Remote - US", false, false, placeConflict},
		// Normalized state-code places: distinct NY cities conflict with New York, NY in both directions.
		{"New York vs Buffalo New York (NY)", "New York, NY", "Buffalo, New York (NY)", false, false, placeConflict},
		{"Buffalo New York (NY) vs New York", "Buffalo, New York (NY)", "New York, NY", false, false, placeConflict},
		{"New York vs Albany New York NY", "New York, NY", "Albany, New York, NY", false, false, placeConflict},
		{"Albany New York NY vs New York", "Albany, New York, NY", "New York, NY", false, false, placeConflict},
		{"New York vs Albany NY (New York) (HQ)", "New York, NY", "Albany, NY (New York) (HQ)", false, false, placeConflict},
		{"Albany NY (New York) (HQ) vs New York", "Albany, NY (New York) (HQ)", "New York, NY", false, false, placeConflict},
		{"New York vs Rochester New York (NY) (HQ)", "New York, NY", "Rochester, New York (NY) (HQ)", false, false, placeConflict},
		{"Rochester New York (NY) (HQ) vs New York", "Rochester, New York (NY) (HQ)", "New York, NY", false, false, placeConflict},
		// Reversed and hyphenated New York forms still match New York, NY.
		{"New York vs United States - NY New York", "New York, NY", "United States - NY New York", false, false, placeEqual},
		{"New York vs US-NY-New York", "New York, NY", "US-NY-New York", false, false, placeEqual},
		{"different city", "Seattle, WA", "Austin, TX", false, false, placeConflict},
		{"board names a city the employer does not", "Austin, TX; Seattle, WA", "Austin, TX", false, false, placeConflict},
		// Stage 7: one place written two ways, which the parse does not
		// equate, fits by the area written in the other side's text (these
		// two were conflicts before).
		{"parser gap: reversed order", "United States, Washington, Redmond", "Redmond, Washington, USA", false, false, placeArea},
		{"parser gap: HQ tag", "Mountain View, California (HQ)", "Mountain View, CA", false, false, placeArea},
		{"a region that is not a country", "Ontario", "Toronto, ON, Canada", false, false, placeConflict},
		{"only punctuation", "!!! ;;; ---", "Austin, TX", false, false, placeUnnamed},
		{"non-UTF-8", "Aus\xfftin, \xc3TX", "Austin, TX", false, false, placeConflict},
		{"very long", long, "Austin, TX", false, false, placeEqual},
		{"very long against another city", long, "Seattle, WA", false, false, placeConflict},
	} {
		t.Run(tc.name, func(t *testing.T) {
			b := posting.Posting{Location: tc.board, Remote: tc.boardRemote}
			e := posting.Posting{Location: tc.employer, Remote: tc.employerRemote}
			if got := boardPlaceFit(b, e); got != tc.want {
				t.Fatalf("boardPlaceFit(%.40q, %.40q) = %d, want %d", tc.board, tc.employer, got, tc.want)
			}
		})
	}
}

// The widened place test folds a job board's copy whose places do not
// conflict with the employer's, and says so on the event (shingle-board); a
// copy at an equal place stays a plain shingle fold, and places that conflict
// (a parse gap included) stay siblings.

func TestNearDupJobBoardCopyFoldsWhenPlacesDoNotConflict(t *testing.T) {
	jd := words("duty", 100)
	for _, tc := range []struct {
		name, copyLoc, ownLoc string
		wantDup               bool
		wantMethod            string
	}{
		{"equal place", "Santa Ana, California, USA", "Santa Ana, California, United States", true, DupMethodShingle},
		{"country only", "United States", "Denver, CO", true, DupMethodShingleBoard},
		{"remote only", "Remote", "Denver, CO", true, DupMethodShingleBoard},
		{"another country", "Germany", "Austin, TX", false, ""},
		{"remote in another country", "Remote - Canada", "Remote - US", false, ""},
		{"same city with conflicting country remote scopes", "Portland; Remote - US", "Portland; Remote - Canada", false, ""},
		{"same city with conflicting region remote scopes", "Portland; Remote - Europe", "Portland; Remote - APAC", false, ""},
		{"reordered multi-country remote scopes", "Remote (US, Canada)", "Remote (Canada, US)", true, DupMethodShingle},
		{"same city with reordered multi-country remote scopes", "Portland; Remote (US, Canada)", "Portland; Remote (Canada, US)", true, DupMethodShingle},
		{"same city, board remote-scoped vs onsite employer", "Austin, TX; Remote - US", "Austin, TX", true, DupMethodShingleBoard},
		{"regional remote Europe against US city", "Remote - Europe", "Austin, TX", false, ""},
		{"US city against regional remote Europe", "Austin, TX", "Remote - Europe", false, ""},
		{"regional remote EMEA against remote US", "Remote - EMEA", "Remote - US", false, ""},
		{"regional remote APAC against remote Canada", "Remote - APAC", "Remote - Canada", false, ""},
		{"regional remote LATAM against US city", "Remote - LATAM", "Austin, TX", false, ""},
		{"different regional remote scopes", "Remote - Europe", "Remote - APAC", false, ""},
		{"regional remote APAC against non-remote Europe", "Remote - APAC", "Europe", false, ""},
		{"identical regional remote scopes", "Remote - Europe", "Remote - Europe", true, DupMethodShingle},
		{"synonymous regional remote scopes", "Remote - EU", "Remote - Europe", true, DupMethodShingle},
		{"mixed country and regional remote scope against country remote", "Remote (US, Europe)", "Remote - US", false, ""},
		{"global remote scope against US city", "Remote (Anywhere)", "Austin, TX", false, ""},
		{"synonymous global remote scopes", "Remote (Anywhere)", "Remote - Worldwide", true, DupMethodShingle},
		{"reordered regional remote scopes", "Remote (Europe, APAC)", "Remote (APAC, Europe)", true, DupMethodShingle},
		{"one city of several", "Austin, Texas, USA", "Austin, TX; Milpitas, CA", true, DupMethodShingleBoard},
		{"different city", "Seattle, WA", "Austin, TX", false, ""},
		{"parser gap (an area-text fit since stage 7)", "United States, Washington, Redmond", "Redmond, Washington, USA", true, DupMethodShingleBoard},
	} {
		t.Run(tc.name, func(t *testing.T) {
			l := openLedger(t)
			own := ndPut(t, l, boardKey(t, "gh", "1"), "Acme", "Engineer", tc.ownLoc, jd, t0, posting.Digested)
			copyK := ndPut(t, l, boardKey(t, "dc", "1"), "Acme", "Engineer", tc.copyLoc, jd, t1, posting.Live)
			rep := annotate(t, l, t1, NearDupOptions{})
			if !tc.wantDup {
				if rep.Duplicates != 0 || rep.Siblings != 1 {
					t.Fatalf("report %+v", rep)
				}
				wantLive(t, l, copyK)
				if got := rec(t, l, copyK).Annotations[AnnDupSiblingOf]; got != string(own) {
					t.Fatalf("sibling_of %q", got)
				}
				return
			}
			wantDuplicate(t, l, copyK, own)
			if got := rec(t, l, copyK).Annotations[AnnDupMethod]; got != tc.wantMethod {
				t.Fatalf("method %q, want %q", got, tc.wantMethod)
			}
			if widened := tc.wantMethod == DupMethodShingleBoard; rep.PlaceWidened != map[bool]int{true: 1}[widened] {
				t.Fatalf("report %+v", rep)
			}
		})
	}
}

// The widened place test applies to a job board's copy of an employer's
// posting and to same-company pairs across two different job boards. Two
// employer postings or two postings from the same job board keep equality, and
// an employer posting always ranks before a job board's copy.
func TestNearDupWidenedPlaceTestIsOnlyBoardOntoEmployerOrCrossBoard(t *testing.T) {
	jd := words("duty", 100)
	for _, tc := range []struct{ name, earlierKind, laterKind string }{
		{"employer onto employer", "gh", "gh"},
		{"same job board onto itself", "dc", "dc"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			l := openLedger(t)
			first := ndPut(t, l, boardKey(t, tc.earlierKind, "1"), "Acme", "Engineer", "Denver, CO", jd, t0, posting.Live)
			second := ndPut(t, l, boardKey(t, tc.laterKind, "2"), "Acme", "Engineer", "United States", jd, t1, posting.Live)
			rep := annotate(t, l, t1, NearDupOptions{})
			if rep.Duplicates != 0 || rep.Siblings != 1 {
				t.Fatalf("report %+v", rep)
			}
			wantLive(t, l, first, second)
		})
	}
	t.Run("employer later than the copy", func(t *testing.T) {
		l := openLedger(t)
		copyK := ndPut(t, l, boardKey(t, "dc", "1"), "Acme", "Engineer", "United States", jd, t0, posting.Live)
		own := ndPut(t, l, boardKey(t, "gh", "1"), "Acme", "Engineer", "Denver, CO", jd, t1, posting.Live)
		annotate(t, l, t1, NearDupOptions{})
		wantDuplicate(t, l, copyK, own) // the copy, ranked after, is the one judged
		wantLive(t, l, own)
		wantNoDupAnnotations(t, l, own)
	})
}

// Same-company cross-board pairs on already-digested postings keep arrival
// order and fold only directionally non-conflicting later copies, while
// conflicting or more-specific later copies stay siblings (never blindly
// folding a city onto a state-only survivor).
func TestNearDupCrossBoardPlaceFit(t *testing.T) {
	jd := words("duty", 100)
	for _, tc := range []struct {
		name              string
		earlierKind, locA string
		laterKind, locB   string
		wantDup           bool
		wantMethod        string
	}{
		{"city then country", "dc", "Denver, CO", "hm", "United States", true, DupMethodShingleBoard},
		{"country then city", "hm", "Remote - US", "dc", "Denver, CO", true, DupMethodShingleBoard},
		{"city then state", "dc", "Seattle, WA", "hm", "Washington, USA", true, DupMethodShingleBoard},
		{"state then city digested stays sibling", "hm", "Washington, USA", "dc", "Seattle, WA", false, ""},
		{"area written another way", "hm", "United States, Washington, Redmond", "dc", "Redmond, Washington, USA", true, DupMethodShingleBoard},
		{"different cities same state", "hm", "Seattle, WA", "dc", "Bellevue, WA", false, ""},
		{"different states", "hm", "Washington, USA", "dc", "Oregon, USA", false, ""},
		{"same city name different states", "hm", "Springfield, IL", "dc", "Springfield, MO", false, ""},
		{"different countries", "hm", "Germany", "dc", "Austin, TX", false, ""},
		{"remote in different countries", "hm", "Remote - Canada", "dc", "Remote - US", false, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			l := openLedger(t)
			first := ndPut(t, l, boardKey(t, tc.earlierKind, "1"), "Acme", "Engineer", tc.locA, jd, t0, posting.Digested)
			second := ndPut(t, l, boardKey(t, tc.laterKind, "1"), "Acme", "Engineer", tc.locB, jd, t1, posting.Digested)
			rep := annotate(t, l, t1, NearDupOptions{})
			if !tc.wantDup {
				if rep.Duplicates != 0 || rep.Siblings != 1 {
					t.Fatalf("report %+v", rep)
				}
				wantStatus(t, l, second, posting.Digested)
				if got := rec(t, l, second).Annotations[AnnDupSiblingOf]; got != string(first) {
					t.Fatalf("sibling_of %q, want %q", got, first)
				}
				return
			}
			wantDuplicate(t, l, second, first)
			if got := rec(t, l, second).Annotations[AnnDupMethod]; got != tc.wantMethod {
				t.Fatalf("method %q, want %q", got, tc.wantMethod)
			}
		})
	}
}

// Untriaged cross-board postings use coverage-aware ranking so a broader
// multi-city, city-specific, or broader-remote-scope posting survives over an
// earlier narrower or state-only copy, while already-digested job-board
// postings are never demoted by a later arriving untriaged copy.
func TestNearDupCrossBoardCoverageRanking(t *testing.T) {
	jd := words("duty", 100)

	t.Run("later multi-city survives over earlier single-city", func(t *testing.T) {
		l := openLedger(t)
		narrow := ndPut(t, l, boardKey(t, "dc", "1"), "Acme", "Engineer", "Seattle, WA", jd, t0, posting.Live)
		broad := ndPut(t, l, boardKey(t, "hm", "1"), "Acme", "Engineer", "Seattle, WA; Austin, TX; New York, NY", jd, t1, posting.Live)
		rep := annotate(t, l, t1, NearDupOptions{})
		if rep.Duplicates != 1 || rep.PlaceWidened != 1 || rep.PlaceFitWidened != 0 {
			t.Fatalf("report %+v", rep)
		}
		wantLive(t, l, broad)
		wantNoDupAnnotations(t, l, broad)
		wantDuplicate(t, l, narrow, broad)
		if got := rec(t, l, narrow).Annotations[AnnDupMethod]; got != DupMethodShingleBoard {
			t.Fatalf("method %q, want %q", got, DupMethodShingleBoard)
		}
	})

	t.Run("later city survives over earlier state-only", func(t *testing.T) {
		l := openLedger(t)
		stateOnly := ndPut(t, l, boardKey(t, "hm", "1"), "Acme", "Engineer", "Washington, USA", jd, t0, posting.Live)
		city := ndPut(t, l, boardKey(t, "dc", "1"), "Acme", "Engineer", "Seattle, WA", jd, t1, posting.Live)
		rep := annotate(t, l, t1, NearDupOptions{})
		if rep.Duplicates != 1 || rep.PlaceWidened != 1 {
			t.Fatalf("report %+v", rep)
		}
		wantLive(t, l, city)
		wantNoDupAnnotations(t, l, city)
		wantDuplicate(t, l, stateOnly, city)
	})

	t.Run("later broader remote scope survives over earlier narrower remote scope", func(t *testing.T) {
		l := openLedger(t)
		narrow := ndPut(t, l, boardKey(t, "dc", "1"), "Acme", "Engineer", "Remote - US", jd, t0, posting.Live)
		broad := ndPut(t, l, boardKey(t, "hm", "1"), "Acme", "Engineer", "Remote (US, Canada)", jd, t1, posting.Live)
		rep := annotate(t, l, t1, NearDupOptions{})
		if rep.Duplicates != 1 {
			t.Fatalf("report %+v", rep)
		}
		wantLive(t, l, broad)
		wantDuplicate(t, l, narrow, broad)
	})

	t.Run("already-digested job-board posting is not demoted by later broader untriaged copy", func(t *testing.T) {
		l := openLedger(t)
		digested := ndPut(t, l, boardKey(t, "dc", "1"), "Acme", "Engineer", "Seattle, WA", jd, t0, posting.Digested)
		broad := ndPut(t, l, boardKey(t, "hm", "1"), "Acme", "Engineer", "Seattle, WA; Austin, TX; New York, NY", jd, t1, posting.Live)
		rep := annotate(t, l, t1, NearDupOptions{})
		if rep.Duplicates != 0 || rep.Siblings != 1 || rep.DigestedBoardWaiting != 0 {
			t.Fatalf("report %+v", rep)
		}
		wantStatus(t, l, digested, posting.Digested)
		wantNoDupAnnotations(t, l, digested)
		wantLive(t, l, broad)
		if got := rec(t, l, broad).Annotations[AnnDupSiblingOf]; got != string(digested) {
			t.Fatalf("sibling_of %q, want %q", got, digested)
		}
	})
}
