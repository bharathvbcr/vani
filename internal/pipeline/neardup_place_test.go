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
		{"colliding ISO foreign city against same-country city", "Halifax, Nova Scotia, CA", "Halifax, Canada", false, false, placeArea},
		{"colliding ISO foreign city against Remote - US", "Halifax, Nova Scotia, CA", "Remote - US", false, false, placeConflict},
		{"colliding ISO foreign city against California, USA", "Halifax, Nova Scotia, CA", "California, USA", false, false, placeConflict},
		{"Australian Perth WA against Perth Western Australia", "Perth, WA", "Perth, Western Australia", false, false, placeArea},
		{"Australian Perth WA against Perth Australia", "Perth, WA", "Perth, Australia", false, false, placeArea},
		{"Australian Perth WA against Remote - US", "Perth, WA", "Remote - US", false, false, placeConflict},
		{"Australian Perth WA against Seattle WA", "Perth, WA", "Seattle, WA", false, false, placeConflict},
		{"Australian Adelaide SA against Adelaide South Australia", "Adelaide, SA", "Adelaide, South Australia", false, false, placeArea},
		{"Australian Adelaide SA against Adelaide SA Australia", "Adelaide, SA", "Adelaide, SA, Australia", false, false, placeArea},
		{"Australian Adelaide SA against Riyadh SA", "Adelaide, SA", "Riyadh, SA", false, false, placeConflict},
		{"Australian Adelaide SA against Saudi Arabia", "Adelaide, SA", "Saudi Arabia", false, false, placeConflict},
		{"Canada against Amsterdam NL", "Canada", "Amsterdam, NL", false, false, placeConflict},
		{"Remote - Canada against Amsterdam NL", "Remote - Canada", "Amsterdam, NL", false, false, placeConflict},
		{"Canada against Darwin NT Australia", "Canada", "Darwin, NT, Australia", false, false, placeConflict},
		{"Amsterdam Netherlands against Amsterdam NL", "Amsterdam, Netherlands", "Amsterdam, NL", false, false, placeArea},
		{"Darwin Australia against Darwin NT Australia", "Darwin, Australia", "Darwin, NT, Australia", false, false, placeArea},
		{"St. John's NL against St. John's Canada", "St. John's, NL", "St. John's, Canada", false, false, placeArea},
		{"St. John's NL against Netherlands", "St. John's, NL", "Netherlands", false, false, placeConflict},
		{"Bratislava SK against Canada", "Bratislava, SK", "Canada", false, false, placeConflict},
		{"a region against a country", "Europe", "United States", false, false, placeConflict},
		{"a town no table knows against a country", "Accra", "United States", false, false, placeConflict},
		{"a city of one country among several", "Toronto, ON", "Toronto, ON; Austin, TX", false, false, placeSubset},
		{"one city of a multi-city posting", "Austin, Texas, USA", "Austin, TX; Milpitas, CA", false, false, placeSubset},
		{"same places, only the remote flag differs", "Austin, TX", "Austin, TX", true, false, placeRemoteFlag},
		{"same city with conflicting country remote scopes", "Portland; Remote - US", "Portland; Remote - Canada", false, false, placeConflict},
		{"same city with conflicting region remote scopes", "Portland; Remote - Europe", "Portland; Remote - APAC", false, false, placeConflict},
		{"subset cities with conflicting country remote scopes", "Toronto, ON; Remote - Canada", "Toronto, ON; Austin, TX; Remote - US", false, false, placeConflict},
		{"area fit with subset country remote scopes", "Mountain View, California (HQ); Remote - US", "Mountain View, CA; Remote (US, Canada)", false, false, placeArea},
		{"area fit with broader country remote scopes", "Mountain View, California (HQ); Remote (US, Canada)", "Mountain View, CA; Remote - US", false, false, placeConflict},
		{"area fit with conflicting region remote scopes", "Portland; Remote - Europe", "Portland (HQ); Remote - APAC", false, false, placeConflict},
		{"state fit with conflicting remote scopes", "Washington, USA; Remote (US, Canada)", "Seattle, WA; Remote - US", false, false, placeConflict},
		{"country-only remote with superset multi-country remote scope", "Remote - US", "Remote (US, Canada)", false, false, placeCountry},
		{"multi-country remote subset against broader multi-country remote scope", "Remote (US, Canada)", "Remote (US, Canada, UK)", false, false, placeCountry},
		{"broader multi-country remote scope against single-country remote scope", "Remote (US, Canada)", "Remote - US", false, false, placeConflict},
		{"partial overlap multi-country remote scopes", "Remote (US, UK)", "Remote (US, Canada)", false, false, placeConflict},
		{"single-country remote against mixed country and regional remote scope", "Remote - US", "Remote (US, Europe)", false, false, placeConflict},
		{"single-country remote against global remote scope", "Remote - US", "Remote (Anywhere)", false, false, placeConflict},
		{"same city with subset country remote scope", "Austin, TX; Remote - US", "Austin, TX; Remote (US, Canada)", false, false, placeRemoteFlag},
		{"same city with broader country remote scope", "Austin, TX; Remote (US, Canada)", "Austin, TX; Remote - US", false, false, placeConflict},
		{"subset city with subset country remote scope", "Austin, TX; Remote - US", "Austin, TX; Toronto, ON; Remote (US, Canada)", false, false, placeSubset},
		{"reordered multi-country remote scopes", "Remote (US, Canada)", "Remote (Canada, US)", false, false, placeEqual},
		{"same city with reordered multi-country remote scopes", "Portland; Remote (US, Canada)", "Portland; Remote (Canada, US)", false, false, placeEqual},
		{"same city, board remote-scoped vs onsite employer", "Austin, TX; Remote - US", "Austin, TX", false, false, placeRemoteFlag},
		{"same city, onsite board vs remote-scoped employer", "Austin, TX", "Austin, TX; Remote - US", false, false, placeRemoteFlag},
		{"multi-country remote scope against single-country city", "Remote (US, Canada)", "Austin, TX", false, false, placeConflict},
		{"multi-country remote scope against single-country country-only", "Remote (US, Canada)", "United States", false, false, placeConflict},
		{"multi-country country-only against single-country country-only", "Canada; United States", "United States", false, false, placeConflict},
		{"multi-country country-only against single-country city", "Canada; United States", "Austin, TX", false, false, placeConflict},
		{"multi-country cities against country-only survivor", "Austin, TX; Toronto, ON", "United States", false, false, placeConflict},
		{"city plus extra remote country against same city", "Austin, TX; Remote - Canada", "Austin, TX", false, false, placeConflict},
		{"single-country city against multi-country remote scope", "Austin, TX", "Remote (US, Canada)", false, false, placeCountry},
		{"single-country country-only against multi-country country-only", "United States", "Canada; United States", false, false, placeCountry},
		{"single-country city against same city plus extra remote country", "Austin, TX", "Austin, TX; Remote - Canada", false, false, placeRemoteFlag},
		{"different city", "Seattle, WA", "Austin, TX", false, false, placeConflict},
		{"board names a city the employer does not", "Austin, TX; Seattle, WA", "Austin, TX", false, false, placeConflict},
		// Reversed US country-state-city canonicalizes in location.Parse (placeEqual);
		// unparsed tags ("(HQ)") still fit via area-text (placeArea).
		{"reversed US country-state-city", "United States, Washington, Redmond", "Redmond, Washington, USA", false, false, placeEqual},
		{"parser gap: HQ tag", "Mountain View, California (HQ)", "Mountain View, CA", false, false, placeArea},
		{"cross-country namesake: Dublin CA vs Dublin Ireland + SF", "Dublin, CA", "Dublin, Ireland; San Francisco, CA", false, false, placeConflict},
		{"cross-country region: Ontario CA vs Toronto Ontario Canada + SF", "Ontario, CA", "Toronto, Ontario, Canada; San Francisco, CA", false, false, placeConflict},
		{"cross-country namesake: Paris TX vs Paris France + Austin", "Paris, TX", "Paris, France; Austin, TX", false, false, placeConflict},
		{"cross-country namesake: Cambridge MA vs Cambridge UK + Boston", "Cambridge, MA", "Cambridge, United Kingdom; Boston, MA", false, false, placeConflict},
		{"cross-country namesake: Vancouver WA vs Vancouver Canada + Seattle", "Vancouver, WA", "Vancouver, BC, Canada; Seattle, WA", false, false, placeConflict},
		{"cross-country namesake: London Ontario vs London UK + Toronto", "London, Ontario, Canada", "London, United Kingdom; Toronto, Ontario, Canada", false, false, placeConflict},
		{"multi-location with foreign namesake and local HQ match", "Dublin, CA", "Dublin, Ireland; Dublin, CA (HQ)", false, false, placeArea},
		{"non-US region: Quebec vs Montreal Quebec Canada", "Quebec, QC, Canada", "Montreal, Quebec, Canada", false, false, placeConflict},
		{"non-US region: Montreal Quebec Canada vs Quebec", "Montreal, Quebec, Canada", "Quebec, QC, Canada", false, false, placeConflict},
		{"non-US region: Sao Paulo vs Campinas Sao Paulo Brazil", "Sao Paulo, Brazil", "Campinas, Sao Paulo, Brazil", false, false, placeConflict},
		{"non-US region: Campinas Sao Paulo Brazil vs Sao Paulo", "Campinas, Sao Paulo, Brazil", "Sao Paulo, Brazil", false, false, placeConflict},
		{"non-US region: Delhi vs Gurgaon Delhi NCR India", "Delhi, India", "Gurgaon, Delhi NCR, India", false, false, placeConflict},
		{"non-US region: Gurgaon Delhi NCR India vs Delhi", "Gurgaon, Delhi NCR, India", "Delhi, India", false, false, placeConflict},
		{"non-US region: Manchester vs Bolton Greater Manchester UK", "Manchester, UK", "Bolton, Greater Manchester, UK", false, false, placeConflict},
		{"non-US region: Bolton Greater Manchester UK vs Manchester", "Bolton, Greater Manchester, UK", "Manchester, UK", false, false, placeConflict},
		{"non-US region: Cork vs Midleton County Cork Ireland", "Cork, Ireland", "Midleton, County Cork, Ireland", false, false, placeConflict},
		{"non-US region: Midleton County Cork Ireland vs Cork", "Midleton, County Cork, Ireland", "Cork, Ireland", false, false, placeConflict},
		{"non-US same city: Quebec QC vs Quebec Quebec Canada", "Quebec, QC, Canada", "Quebec, Quebec, Canada", false, false, placeArea},
		{"non-US same city: Manchester UK vs Manchester Greater Manchester UK", "Manchester, UK", "Manchester, Greater Manchester, UK", false, false, placeArea},
		{"non-US reversed country-first: Montreal vs Canada Quebec Montreal", "Montreal, Quebec, Canada", "Canada, Quebec, Montreal", false, false, placeArea},
		// A leading country or state prefix ("Canada - Toronto") parses as an
		// area naming that prefix; it is never a city an area-text fit can match.
		{"leading country prefix distinct cities: Canada Toronto vs Vancouver", "Canada - Toronto", "Canada - Vancouver", false, false, placeConflict},
		{"leading country prefix distinct cities: India Bengaluru vs Hyderabad", "India - Bengaluru", "India - Hyderabad", false, false, placeConflict},
		{"leading country prefix distinct cities: UK London vs Manchester", "United Kingdom - London", "United Kingdom - Manchester", false, false, placeConflict},
		{"leading state prefix distinct cities: California SF vs LA", "California - San Francisco", "California - Los Angeles", false, false, placeConflict},
		{"unparsed country prefix distinct cities: Canada Toronto HQ vs Vancouver HQ", "Canada - Toronto (HQ)", "Canada - Vancouver (HQ)", false, false, placeConflict},
		{"unparsed state prefix distinct cities: California SF HQ vs LA HQ", "California - San Francisco (HQ)", "California - Los Angeles (HQ)", false, false, placeConflict},
		{"unparsed state prefix same city: SF CA vs California SF HQ", "San Francisco, CA", "California - San Francisco (HQ)", false, false, placeArea},
		{"non-US multi-location: Quebec vs Montreal and Quebec", "Quebec, QC, Canada", "Montreal, Quebec, Canada; Quebec, Quebec, Canada", false, false, placeArea},
		{"non-US multi-location: Manchester vs Bolton and Manchester", "Manchester, UK", "Bolton, Greater Manchester, UK; Manchester, Greater Manchester, UK", false, false, placeArea},
		{"hyphenated US cross-state conflict: Portland ME vs US-OR-Portland (HQ)", "Portland, ME", "US-OR-Portland (HQ)", false, false, placeConflict},
		{"hyphenated US cross-state conflict: Columbus GA vs US-OH-Columbus-1", "Columbus, GA", "US-OH-Columbus-1", false, false, placeConflict},
		{"hyphenated US cross-state conflict: Springfield MO vs US-IL-Springfield (HQ)", "Springfield, MO", "US-IL-Springfield (HQ)", false, false, placeConflict},
		{"hyphenated US same-state placeState: Oregon USA vs US-OR-Portland (HQ)", "Oregon, USA", "US-OR-Portland (HQ)", false, false, placeState},
		{"hyphenated US same-state placeState: Ohio USA vs US-OH-Columbus-1", "Ohio, USA", "US-OH-Columbus-1", false, false, placeState},
		{"hyphenated US same-state placeState: North Carolina USA vs US-NC-Winston-Salem (HQ)", "North Carolina, USA", "US-NC-Winston-Salem (HQ)", false, false, placeState},
		{"hyphenated US same-state placeArea: Portland OR vs US-OR-Portland (HQ)", "Portland, OR", "US-OR-Portland (HQ)", false, false, placeArea},
		{"hyphenated US same-state placeArea: Columbus OH vs US-OH-Columbus-1", "Columbus, OH", "US-OH-Columbus-1", false, false, placeArea},
		{"hyphenated US same-state placeArea: Springfield IL vs US-IL-Springfield (HQ)", "Springfield, IL", "US-IL-Springfield (HQ)", false, false, placeArea},
		{"hyphenated US same-state placeArea: Winston-Salem NC vs US-NC-Winston-Salem (HQ)", "Winston-Salem, NC", "US-NC-Winston-Salem (HQ)", false, false, placeArea},
		{"hyphenated US same-state placeArea: Winston-Salem NC vs US-NC-Winston-Salem-1", "Winston-Salem, NC", "US-NC-Winston-Salem-1", false, false, placeArea},
		{"hyphenated US same-state placeArea: North Kansas City MO vs US-MO-North Kansas City (HQ)", "North Kansas City, MO", "US-MO-North Kansas City (HQ)", false, false, placeArea},
		{"hyphenated US same-state placeArea: North Kansas City MO vs US-MO-North Kansas City-1", "North Kansas City, MO", "US-MO-North Kansas City-1", false, false, placeArea},
		{"hyphenated US same-state placeArea: New York NY vs US-NY-New York (HQ)", "New York, NY", "US-NY-New York (HQ)", false, false, placeArea},
		{"hyphenated US same-state placeArea: New York NY vs US-NY-New York-1", "New York, NY", "US-NY-New York-1", false, false, placeArea},
		{"unparsed state prefix same city: North Kansas City MO vs Missouri North Kansas City HQ", "North Kansas City, MO", "Missouri - North Kansas City (HQ)", false, false, placeArea},
		{"unparsed state prefix same city: Winston-Salem NC vs North Carolina Winston-Salem HQ", "Winston-Salem, NC", "North Carolina - Winston-Salem (HQ)", false, false, placeArea},
		{"hyphenated US distinct city conflict: Kansas City MO vs US-MO-North Kansas City (HQ)", "Kansas City, MO", "US-MO-North Kansas City (HQ)", false, false, placeConflict},
		{"hyphenated US distinct city conflict: US-MO-North Kansas City (HQ) vs Kansas City MO", "US-MO-North Kansas City (HQ)", "Kansas City, MO", false, false, placeConflict},
		{"hyphenated US distinct city conflict: Kansas City MO vs US-MO-North Kansas City-1", "Kansas City, MO", "US-MO-North Kansas City-1", false, false, placeConflict},
		{"hyphenated US distinct city conflict: Salem NC vs US-NC-Winston-Salem (HQ)", "Salem, NC", "US-NC-Winston-Salem (HQ)", false, false, placeConflict},
		{"hyphenated US distinct city conflict: US-NC-Winston-Salem (HQ) vs Salem NC", "US-NC-Winston-Salem (HQ)", "Salem, NC", false, false, placeConflict},
		{"hyphenated US distinct city conflict: Salem NC vs US-NC-Winston-Salem-1", "Salem, NC", "US-NC-Winston-Salem-1", false, false, placeConflict},
		{"unparsed state prefix distinct city conflict: Kansas City MO vs Missouri North Kansas City HQ", "Kansas City, MO", "Missouri - North Kansas City (HQ)", false, false, placeConflict},
		{"unparsed state prefix distinct city conflict: Missouri North Kansas City HQ vs Kansas City MO", "Missouri - North Kansas City (HQ)", "Kansas City, MO", false, false, placeConflict},
		{"unparsed state prefix distinct city conflict: Salem NC vs North Carolina Winston-Salem HQ", "Salem, NC", "North Carolina - Winston-Salem (HQ)", false, false, placeConflict},
		{"a region that is not a country", "Ontario", "Toronto, ON, Canada", false, false, placeConflict},
		// PR #707 review: a trailing state code and a foreign subdivision
		// after a country code that also spells a USPS state.
		{"trailing state code same city: Austin-TX vs Austin TX", "Austin-TX", "Austin, TX", false, false, placeArea},
		{"trailing state code same city: Austin TX vs Austin-TX", "Austin, TX", "Austin-TX", false, false, placeArea},
		{"trailing state code same hyphenated city: Winston-Salem-NC vs Winston-Salem NC", "Winston-Salem-NC", "Winston-Salem, NC", false, false, placeArea},
		{"trailing state code distinct city: Winston-Salem-NC vs Salem NC", "Winston-Salem-NC", "Salem, NC", false, false, placeConflict},
		{"trailing state code distinct city: Salem-NC vs Winston-Salem NC", "Salem-NC", "Winston-Salem, NC", false, false, placeConflict},
		{"trailing state code other city: Austin-TX vs Dallas TX", "Austin-TX", "Dallas, TX", false, false, placeConflict},
		{"foreign subdivision after country code: CA-NS-Halifax vs Halifax Canada", "CA-NS-Halifax", "Halifax, Canada", false, false, placeArea},
		{"foreign subdivision after country code: Halifax Canada vs CA-NS-Halifax", "Halifax, Canada", "CA-NS-Halifax", false, false, placeArea},
		// Slash-separated cross-country locations keep both countries so they
		// neither fold onto single-country survivors nor split same-city pairs.
		{"slash cross-country against single-country survivor: SF / Toronto Canada vs Canada", "San Francisco / Toronto, Canada", "Canada", false, false, placeConflict},
		{"slash bare country against single-country survivor: Germany / Austin TX vs United States", "Germany / Austin, TX", "United States", false, false, placeConflict},
		{"slash cross-country same-city pair: SF CA vs SF / Toronto Canada", "San Francisco, CA", "San Francisco / Toronto, Canada", false, false, placeArea},
		{"slash cross-country same-city pair: London UK vs London / Berlin Germany", "London, UK", "London / Berlin, Germany", false, false, placeArea},
		{"slash bare country same-country pair: Germany vs Germany / Austin TX", "Germany", "Germany / Austin, TX", false, false, placeCountry},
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
		{"single-country remote against multi-country remote scope", "Remote - US", "Remote (US, Canada)", true, DupMethodShingleBoard},
		{"multi-country remote subset against broader multi-country remote scope", "Remote (US, Canada)", "Remote (US, Canada, UK)", true, DupMethodShingleBoard},
		{"broader multi-country remote scope against single-country remote scope", "Remote (US, Canada)", "Remote - US", false, ""},
		{"partial overlap multi-country remote scopes", "Remote (US, UK)", "Remote (US, Canada)", false, ""},
		{"single-country remote against mixed country and regional remote scope", "Remote - US", "Remote (US, Europe)", false, ""},
		{"single-country remote against global remote scope", "Remote - US", "Remote (Anywhere)", false, ""},
		{"same city with subset country remote scope", "Austin, TX; Remote - US", "Austin, TX; Remote (US, Canada)", true, DupMethodShingleBoard},
		{"subset city with subset country remote scope", "Austin, TX; Remote - US", "Austin, TX; Toronto, ON; Remote (US, Canada)", true, DupMethodShingleBoard},
		{"reordered multi-country remote scopes", "Remote (US, Canada)", "Remote (Canada, US)", true, DupMethodShingle},
		{"same city with reordered multi-country remote scopes", "Portland; Remote (US, Canada)", "Portland; Remote (Canada, US)", true, DupMethodShingle},
		{"same city, board remote-scoped vs onsite employer", "Austin, TX; Remote - US", "Austin, TX", true, DupMethodShingleBoard},
		{"multi-country remote scope against single-country city", "Remote (US, Canada)", "Austin, TX", false, ""},
		{"multi-country country-only against single-country country-only", "Canada; United States", "United States", false, ""},
		{"multi-country cities against country-only survivor", "Austin, TX; Toronto, ON", "United States", false, ""},
		{"city plus extra remote country against same city", "Austin, TX; Remote - Canada", "Austin, TX", false, ""},
		{"single-country city against multi-country remote scope", "Austin, TX", "Remote (US, Canada)", true, DupMethodShingleBoard},
		{"single-country against multi-country country-only", "United States", "Canada; United States", true, DupMethodShingleBoard},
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
		{"colliding ISO foreign city folds with same-country city", "Halifax, Nova Scotia, CA", "Halifax, Canada", true, DupMethodShingleBoard},
		{"colliding ISO foreign city does not fold onto Remote - US", "Halifax, Nova Scotia, CA", "Remote - US", false, ""},
		{"Australian Perth WA folds with Perth Western Australia", "Perth, WA", "Perth, Western Australia", true, DupMethodShingleBoard},
		{"Australian Perth WA does not fold onto Remote - US", "Perth, WA", "Remote - US", false, ""},
		{"Australian Adelaide SA folds with Adelaide South Australia", "Adelaide, SA", "Adelaide, South Australia", true, DupMethodShingleBoard},
		{"Australian Adelaide SA does not fold onto Saudi Arabia", "Adelaide, SA", "Saudi Arabia", false, ""},
		{"Canada does not fold onto Amsterdam NL", "Canada", "Amsterdam, NL", false, ""},
		{"Canada does not fold onto Darwin NT Australia", "Canada", "Darwin, NT, Australia", false, ""},
		{"Amsterdam Netherlands folds with Amsterdam NL", "Amsterdam, Netherlands", "Amsterdam, NL", true, DupMethodShingleBoard},
		{"Darwin Australia folds with Darwin NT Australia", "Darwin, Australia", "Darwin, NT, Australia", true, DupMethodShingleBoard},
		{"colliding ISO foreign city does not fold onto California, USA", "Halifax, Nova Scotia, CA", "California, USA", false, ""},
		{"reversed US country-state-city", "United States, Washington, Redmond", "Redmond, Washington, USA", true, DupMethodShingle},
		{"parser gap: HQ tag (area-text fit)", "Mountain View, California (HQ)", "Mountain View, CA", true, DupMethodShingleBoard},
		{"cross-country namesake: Dublin CA vs Dublin Ireland + SF", "Dublin, CA", "Dublin, Ireland; San Francisco, CA", false, ""},
		{"cross-country region: Ontario CA vs Toronto Ontario Canada + SF", "Ontario, CA", "Toronto, Ontario, Canada; San Francisco, CA", false, ""},
		{"cross-country namesake: Paris TX vs Paris France + Austin", "Paris, TX", "Paris, France; Austin, TX", false, ""},
		{"cross-country namesake: Cambridge MA vs Cambridge UK + Boston", "Cambridge, MA", "Cambridge, United Kingdom; Boston, MA", false, ""},
		{"cross-country namesake: Vancouver WA vs Vancouver Canada + Seattle", "Vancouver, WA", "Vancouver, BC, Canada; Seattle, WA", false, ""},
		{"multi-location with foreign namesake and local HQ match", "Dublin, CA", "Dublin, Ireland; Dublin, CA (HQ)", true, DupMethodShingleBoard},
		{"non-US region: Quebec vs Montreal Quebec Canada", "Quebec, QC, Canada", "Montreal, Quebec, Canada", false, ""},
		{"non-US region: Montreal Quebec Canada vs Quebec", "Montreal, Quebec, Canada", "Quebec, QC, Canada", false, ""},
		{"non-US region: Sao Paulo vs Campinas Sao Paulo Brazil", "Sao Paulo, Brazil", "Campinas, Sao Paulo, Brazil", false, ""},
		{"non-US region: Campinas Sao Paulo Brazil vs Sao Paulo", "Campinas, Sao Paulo, Brazil", "Sao Paulo, Brazil", false, ""},
		{"non-US region: Delhi vs Gurgaon Delhi NCR India", "Delhi, India", "Gurgaon, Delhi NCR, India", false, ""},
		{"non-US region: Gurgaon Delhi NCR India vs Delhi", "Gurgaon, Delhi NCR, India", "Delhi, India", false, ""},
		{"non-US region: Manchester vs Bolton Greater Manchester UK", "Manchester, UK", "Bolton, Greater Manchester, UK", false, ""},
		{"non-US region: Bolton Greater Manchester UK vs Manchester", "Bolton, Greater Manchester, UK", "Manchester, UK", false, ""},
		{"non-US region: Cork vs Midleton County Cork Ireland", "Cork, Ireland", "Midleton, County Cork, Ireland", false, ""},
		{"non-US region: Midleton County Cork Ireland vs Cork", "Midleton, County Cork, Ireland", "Cork, Ireland", false, ""},
		{"non-US same city: Quebec QC vs Quebec Quebec Canada", "Quebec, QC, Canada", "Quebec, Quebec, Canada", true, DupMethodShingleBoard},
		{"non-US same city: Manchester UK vs Manchester Greater Manchester UK", "Manchester, UK", "Manchester, Greater Manchester, UK", true, DupMethodShingleBoard},
		{"non-US reversed country-first: Montreal vs Canada Quebec Montreal", "Montreal, Quebec, Canada", "Canada, Quebec, Montreal", true, DupMethodShingleBoard},
		{"leading country prefix distinct cities: Canada Toronto vs Vancouver", "Canada - Toronto", "Canada - Vancouver", false, ""},
		{"leading country prefix distinct cities: India Bengaluru vs Hyderabad", "India - Bengaluru", "India - Hyderabad", false, ""},
		{"leading country prefix distinct cities: UK London vs Manchester", "United Kingdom - London", "United Kingdom - Manchester", false, ""},
		{"leading state prefix distinct cities: California SF vs LA", "California - San Francisco", "California - Los Angeles", false, ""},
		{"non-US multi-location: Quebec vs Montreal and Quebec", "Quebec, QC, Canada", "Montreal, Quebec, Canada; Quebec, Quebec, Canada", true, DupMethodShingleBoard},
		{"non-US multi-location: Manchester vs Bolton and Manchester", "Manchester, UK", "Bolton, Greater Manchester, UK; Manchester, Greater Manchester, UK", true, DupMethodShingleBoard},
		{"hyphenated US cross-state conflict: Portland ME vs US-OR-Portland (HQ)", "Portland, ME", "US-OR-Portland (HQ)", false, ""},
		{"hyphenated US cross-state conflict: Columbus GA vs US-OH-Columbus-1", "Columbus, GA", "US-OH-Columbus-1", false, ""},
		{"hyphenated US cross-state conflict: Springfield MO vs US-IL-Springfield (HQ)", "Springfield, MO", "US-IL-Springfield (HQ)", false, ""},
		{"hyphenated US same-state state fold: Oregon USA vs US-OR-Portland (HQ)", "Oregon, USA", "US-OR-Portland (HQ)", true, DupMethodShingleBoard},
		{"hyphenated US same-state area fold: Portland OR vs US-OR-Portland (HQ)", "Portland, OR", "US-OR-Portland (HQ)", true, DupMethodShingleBoard},
		{"hyphenated US same-state area fold: Columbus OH vs US-OH-Columbus-1", "Columbus, OH", "US-OH-Columbus-1", true, DupMethodShingleBoard},
		{"hyphenated US same-state area fold: Winston-Salem NC vs US-NC-Winston-Salem (HQ)", "Winston-Salem, NC", "US-NC-Winston-Salem (HQ)", true, DupMethodShingleBoard},
		{"hyphenated US same-state area fold: Winston-Salem NC vs US-NC-Winston-Salem-1", "Winston-Salem, NC", "US-NC-Winston-Salem-1", true, DupMethodShingleBoard},
		{"hyphenated US same-state area fold: North Kansas City MO vs US-MO-North Kansas City (HQ)", "North Kansas City, MO", "US-MO-North Kansas City (HQ)", true, DupMethodShingleBoard},
		{"hyphenated US same-state area fold: New York NY vs US-NY-New York (HQ)", "New York, NY", "US-NY-New York (HQ)", true, DupMethodShingleBoard},
		{"unparsed state prefix same city fold: North Kansas City MO vs Missouri North Kansas City HQ", "North Kansas City, MO", "Missouri - North Kansas City (HQ)", true, DupMethodShingleBoard},
		{"hyphenated US distinct city conflict: Kansas City MO vs US-MO-North Kansas City (HQ)", "Kansas City, MO", "US-MO-North Kansas City (HQ)", false, ""},
		{"hyphenated US distinct city conflict: Kansas City MO vs US-MO-North Kansas City-1", "Kansas City, MO", "US-MO-North Kansas City-1", false, ""},
		{"hyphenated US distinct city conflict: Salem NC vs US-NC-Winston-Salem (HQ)", "Salem, NC", "US-NC-Winston-Salem (HQ)", false, ""},
		{"hyphenated US distinct city conflict: Salem NC vs US-NC-Winston-Salem-1", "Salem, NC", "US-NC-Winston-Salem-1", false, ""},
		{"unparsed state prefix distinct city conflict: Kansas City MO vs Missouri North Kansas City HQ", "Kansas City, MO", "Missouri - North Kansas City (HQ)", false, ""},
		{"unparsed state prefix distinct city conflict: Salem NC vs North Carolina Winston-Salem HQ", "Salem, NC", "North Carolina - Winston-Salem (HQ)", false, ""},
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
	for _, tc := range []struct {
		name, earlierKind, laterKind, firstLoc, secondLoc string
	}{
		{"employer onto employer", "gh", "gh", "Denver, CO", "United States"},
		{"same job board onto itself", "dc", "dc", "Denver, CO", "United States"},
		{"employer onto employer remote scope subset", "gh", "gh", "Remote (US, Canada)", "Remote - US"},
		{"same job board onto itself remote scope subset", "dc", "dc", "Remote (US, Canada)", "Remote - US"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			l := openLedger(t)
			first := ndPut(t, l, boardKey(t, tc.earlierKind, "1"), "Acme", "Engineer", tc.firstLoc, jd, t0, posting.Live)
			second := ndPut(t, l, boardKey(t, tc.laterKind, "2"), "Acme", "Engineer", tc.secondLoc, jd, t1, posting.Live)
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

// Same-company cross-board pairs fold non-conflicting places (city vs state in
// either arrival order, city vs remote country, area written another way),
// while conflicting cities, states, and countries stay siblings.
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
		{"state then city", "hm", "Washington, USA", "dc", "Seattle, WA", true, DupMethodShingleBoard},
		{"reversed US country-state-city", "hm", "United States, Washington, Redmond", "dc", "Redmond, Washington, USA", true, DupMethodShingle},
		{"area written another way", "hm", "Mountain View, California (HQ)", "dc", "Mountain View, CA", true, DupMethodShingleBoard},
		{"different cities same state", "hm", "Seattle, WA", "dc", "Bellevue, WA", false, ""},
		{"different states", "hm", "Washington, USA", "dc", "Oregon, USA", false, ""},
		{"same city name different states", "hm", "Springfield, IL", "dc", "Springfield, MO", false, ""},
		{"different countries", "hm", "Germany", "dc", "Austin, TX", false, ""},
		{"remote in different countries", "hm", "Remote - Canada", "dc", "Remote - US", false, ""},
		{"single city then multi-city", "dc", "Seattle, WA", "hm", "Seattle, WA; Austin, TX; New York, NY", false, ""},
		{"single city then multi-country", "dc", "Austin, TX", "hm", "Austin, TX; Toronto, ON", false, ""},
		{"single city then two US cities", "dc", "Austin, TX", "hm", "Austin, TX; Seattle, WA", false, ""},
		{"single city then reversed area plus extra country", "dc", "Redmond, Washington, USA", "hm", "United States, Washington, Redmond; Toronto, ON", false, ""},
		{"multi-city then single city", "hm", "Seattle, WA; Austin, TX; New York, NY", "dc", "Seattle, WA", true, DupMethodShingleBoard},
		{"state then multi-state cities", "hm", "Washington, USA", "dc", "Seattle, WA; Austin, TX", false, ""},
		{"Texas then multi-state cities", "hm", "Texas", "dc", "Austin, TX; Seattle, WA", false, ""},
		{"state then multi-state", "hm", "Washington, USA", "dc", "Washington, USA; Oregon, USA", false, ""},
		{"state then multiple cities in same state", "hm", "Washington, USA", "dc", "Seattle, WA; Bellevue, WA", true, DupMethodShingleBoard},
		{"Texas then multiple cities in Texas", "hm", "Texas", "dc", "Austin, TX; Dallas, TX", true, DupMethodShingleBoard},
		{"multi-state survivor then single city", "hm", "Washington, USA; Texas", "dc", "Seattle, WA", true, DupMethodShingleBoard},
		{"state then city with extra remote country", "hm", "Washington, USA", "dc", "Seattle, WA; Remote - Canada", false, ""},
		{"state then city with unknown remote region", "hm", "Washington, USA", "dc", "Seattle, WA; Remote - Europe", false, ""},
		{"state with superset remote scope then city with subset remote scope", "hm", "Washington, USA; Remote (US, Canada)", "dc", "Seattle, WA; Remote - US", true, DupMethodShingleBoard},
		{"state with narrower remote scope then city with broader remote scope", "hm", "Washington, USA; Remote - US", "dc", "Seattle, WA; Remote (US, Canada)", false, ""},
		{"multi-country remote scope then single-country remote scope", "hm", "Remote (US, Canada)", "dc", "Remote - US", true, DupMethodShingleBoard},
		{"single-country remote scope then multi-country remote scope", "dc", "Remote - US", "hm", "Remote (US, Canada)", false, ""},
		{"partial overlap remote scopes cross-board", "hm", "Remote (US, Canada)", "dc", "Remote (US, UK)", false, ""},
		{"mixed country and regional remote scope then single-country remote scope", "hm", "Remote (US, Europe)", "dc", "Remote - US", false, ""},
		{"area with narrower remote scope then area with broader remote scope", "hm", "Mountain View, CA; Toronto, ON; Remote - US", "dc", "Mountain View, California (HQ); Remote (US, Canada)", false, ""},
		{"state plus city survivor then two cities", "hm", "Washington, USA; Austin, TX", "dc", "Seattle, WA; Austin, TX", false, ""},
		{"single-country city then multi-country remote scope", "dc", "Austin, TX", "hm", "Remote (US, Canada)", false, ""},
		{"single-country country-only then multi-country country-only", "dc", "United States", "hm", "Canada; United States", false, ""},
		{"single-country country-only then multi-country cities", "dc", "United States", "hm", "Austin, TX; Toronto, ON", false, ""},
		{"single-country city then city with extra remote country", "dc", "Austin, TX", "hm", "Austin, TX; Remote - Canada", false, ""},
		{"multi-country remote scope then single-country city", "hm", "Remote (US, Canada)", "dc", "Austin, TX", true, DupMethodShingleBoard},
		{"multi-country country-only then single-country", "hm", "Canada; United States", "dc", "United States", true, DupMethodShingleBoard},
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

func TestIsHyphenCodeArea(t *testing.T) {
	for _, tc := range []struct {
		area string
		want bool
	}{
		{"Winston-Salem", false},
		{"Non-Code-Place", false},
		{"Portland", false},
		{"US-OR-Portland", true},
		{"US-OH-Columbus-1", true},
		{"USA-Colorado-Fort Collins", true},
		{"wa-Boston-MA", true},
	} {
		if got := isHyphenCodeArea(tc.area); got != tc.want {
			t.Errorf("isHyphenCodeArea(%q) = %v, want %v", tc.area, got, tc.want)
		}
	}
}

func TestHyphenCodeCity(t *testing.T) {
	for _, tc := range []struct {
		area string
		want string
	}{
		{"US-OR-Portland", "Portland"},
		{"US-OH-Columbus-1", "Columbus"},
		{"US-OH-Columbus-02", "Columbus"},
		{"USA-TX-Austin", "Austin"},
		{"US-NC-Winston-Salem", "Winston-Salem"},
		{"US-NC-Winston-Salem-1", "Winston-Salem"},
		{"US-MO-North Kansas City", "North Kansas City"},
		{"US-MO-North Kansas City-1", "North Kansas City"},
		{"US-NY-New York", "New York"},
		{"US-NY-New York-1", "New York"},
		{"NY-New York-1", "New York"},
		{"CA-San Francisco", "San Francisco"},
		{"GA-Washington-Heights", "Washington-Heights"},
		{"USA-Colorado-Fort Collins", "Fort Collins"},
		// PR #707 review: a trailing state, and a foreign country prefix
		// whose code also spells a USPS state.
		{"Austin-TX", "Austin"},
		{"Austin-TX-1", "Austin"},
		{"Winston-Salem-NC", "Winston-Salem"},
		{"CA-NS-Halifax", "Halifax"},
		{"CA-ON-Toronto-2", "Toronto"},
		{"US-TX-Austin-TX", "Austin-TX"},
		{"", ""},
		{"123", ""},
	} {
		if got := hyphenCodeCity(tc.area); got != tc.want {
			t.Errorf("hyphenCodeCity(%q) = %q, want %q", tc.area, got, tc.want)
		}
	}
}
