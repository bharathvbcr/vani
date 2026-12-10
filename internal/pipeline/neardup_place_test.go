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
		{"a country against a city abroad", "United States", "Bangalore, India", false, false, placeConflict},
		{"the other way round", "Bangalore, India", "United States", false, false, placeConflict},
		{"a region against a country", "Europe", "United States", false, false, placeConflict},
		{"a town no table knows against a country", "Accra", "United States", false, false, placeConflict},
		{"a city of one country among several", "Toronto, ON", "Toronto, ON; Austin, TX", false, false, placeSubset},
		{"one city of a multi-city posting", "Austin, Texas, USA", "Austin, TX; Milpitas, CA", false, false, placeSubset},
		{"same places, only the remote flag differs", "Austin, TX", "Austin, TX", true, false, placeRemoteFlag},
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

// The widened place test applies to board-onto-employer and cross-board pairs
// (different ATS sources): two employer postings, two postings from the same
// job board, and an employer posting first seen after a job board's copy all
// keep strict equality.
func TestNearDupWidenedPlaceTestIsOnlyBoardOntoEmployer(t *testing.T) {
	jd := words("duty", 100)
	for _, tc := range []struct{ name, earlierKind, laterKind string }{
		{"employer onto employer", "gh", "gh"},
		{"same job board (dc onto dc)", "dc", "dc"},
		{"same job board (hm onto hm)", "hm", "hm"},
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

// Cross-board pairs (different job boards) use placeFitOf so non-conflicting
// location formats fold with DupMethodShingleBoard (and AnnDupWidened="place"
// for state/area fits), while conflicting cities, states, or countries stay
// siblings.
func TestNearDupCrossBoardPlaceFit(t *testing.T) {
	jd := words("duty", 100)
	for _, tc := range []struct {
		name, earlierLoc, laterLoc string
		wantDup                    bool
		wantMethod, wantWidened    string
	}{
		{"country only", "Denver, CO", "United States", true, DupMethodShingleBoard, ""},
		{"remote only", "Denver, CO", "Remote", true, DupMethodShingleBoard, ""},
		{"one city of several", "Austin, TX; Milpitas, CA", "Austin, Texas, USA", true, DupMethodShingleBoard, ""},
		{"state fit", "Bellevue, Washington; Sunnyvale, California", "Washington, USA", true, DupMethodShingleBoard, "place"},
		{"area written another way", "Redmond, Washington, USA", "United States, Washington, Redmond", true, DupMethodShingleBoard, "place"},
		{"conflicting city", "Austin, TX", "Seattle, WA", false, "", ""},
		{"conflicting state same city name", "Springfield, MO (HQ)", "Springfield, Illinois, USA", false, "", ""},
		{"conflicting country", "Austin, TX", "Germany", false, "", ""},
		{"conflicting remote country", "Remote - US", "Remote - Canada", false, "", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			l := openLedger(t)
			first := ndPut(t, l, boardKey(t, "hm", "1"), "Acme", "Engineer", tc.earlierLoc, jd, t0, posting.Digested)
			second := ndPut(t, l, boardKey(t, "dc", "1"), "Acme", "Engineer", tc.laterLoc, jd, t1, posting.Digested)
			rep := annotate(t, l, t1, NearDupOptions{})
			if !tc.wantDup {
				if rep.Duplicates != 0 || rep.Siblings != 1 {
					t.Fatalf("report %+v", rep)
				}
				wantStatus(t, l, second, posting.Digested)
				if got := rec(t, l, second).Annotations[AnnDupSiblingOf]; got != string(first) {
					t.Fatalf("sibling_of %q, want %s", got, first)
				}
				return
			}
			wantDuplicate(t, l, second, first)
			r := rec(t, l, second)
			if r.Annotations[AnnDupMethod] != tc.wantMethod || r.Annotations[AnnDupWidened] != tc.wantWidened {
				t.Fatalf("method %q widened %q, want %q %q", r.Annotations[AnnDupMethod], r.Annotations[AnnDupWidened], tc.wantMethod, tc.wantWidened)
			}
			if rep.PlaceWidened != 1 {
				t.Fatalf("report %+v", rep)
			}
		})
	}
}
