package pipeline

import (
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/bharathvbcr/Vani/internal/location"
	"github.com/bharathvbcr/Vani/internal/posting"
)

// placeFit is how a job board's location relates to an employer's location
// for the near-duplicate place test (boardPlaceFit).
type placeFit int8

const (
	// placeConflict: the two name different places or countries (a sibling,
	// never a duplicate). A place whose country cannot be told, against a side
	// that names a country, reads this way too, as does a gap in
	// internal/location's parse: uncertain keeps both.
	placeConflict placeFit = iota
	// placeEqual: equal under looseLocation, the test every pair passes, or two
	// place-less remote scopes that normalize to the same RemoteScope.
	placeEqual
	// placeUnnamed: one side names nothing at all: empty, a bare "Remote", a
	// work mode, or other text internal/location reads as no place, no country,
	// and no remote scope.
	placeUnnamed
	// placeCountry: one side names only countries (a country, or remote
	// scoped to one), and every country named by the subject is also named
	// by the survivor.
	placeCountry
	// placeSubset: every place the job board names is one of the employer's
	// (the board lists one city of a multi-city posting).
	placeSubset
	// placeRemoteFlag: the same places, and only the remote flag differs.
	placeRemoteFlag
	// placeState: the job board names a US state and no finer place, and the
	// employer names a place in that state ("Washington, USA" against
	// "Bellevue, Washington; Sunnyvale, California").
	placeState
	// placeArea: an area one side names is written, as whole words, in the
	// other side's location text: one place written two ways ("Redmond,
	// Washington, USA" against "United States, Washington, Redmond",
	// "Mountain View, California (HQ)").
	placeArea
)

// placeFitWidens reports whether f is one of the fits the subset test alone
// would call a conflict (placeState, placeArea): a fold that needs one says so
// (the "place" gate of AnnDupWidened).
func placeFitWidens(f placeFit) bool { return f == placeState || f == placeArea }

// boardPlaceFit is the place test for a job board's copy (board) of an
// employer's posting (employer), which "does not conflict" passes rather than
// "equal": a job board often names less than the employer (a country, remote,
// one city of several) or marks remote what the employer does not. It never
// crosses a country:
//
//   - a side that names nothing at all (no place, no country, and no remote
//     scope) fits anything;
//   - when either side names a country, both must name countries, every
//     country named by the subject must also be named by the survivor (so
//     they share at least one), and neither may name a place or remote scope
//     whose country cannot be told (regional remote scopes such as "Remote -
//     Europe", "Remote - Americas", or "Remote (Anywhere)" are
//     unknown-country scopes, not unnamed locations); a side that names only
//     countries then fits;
//   - two place-less regional remote scopes fit only when both normalize to
//     the same RemoteScope; any other place-less regional scope conflicts;
//   - otherwise every place the job board names must be one of the
//     employer's (or the places are the same and only the remote flag
//     differs);
//   - failing that, a job board that names a US state and no finer place fits
//     an employer place in that state (placeState); and, unless both sides
//     name US states and share none, an area one side names (at least
//     minAreaRunes) written as whole words in the other side's location text
//     fits (placeArea). A phrase that is the searched side's own state code,
//     state name or region counts only when it is also one of that side's
//     areas — or, for a state name, when the same place also names the state
//     by its USPS code — so a state-only mention never stands in for a city
//     ("New York, New York, USA" fits "United States - NY New York", but not
//     "Yorktown Heights, New York, United States").
//
// Anything else is a conflict. It reads internal/location's parse of each side
// and is bounded as that parse is.
func boardPlaceFit(board, employer posting.Posting) placeFit {
	return placeFitOf(parsePlace(board), parsePlace(employer))
}

// placeParse is one posting's location as boardPlaceFit reads it, parsed once
// (the stage keeps it per record: dupRec.place).
type placeParse struct {
	loose             string            // looseLocation
	loc               location.Location // internal/location's parse
	side              placeSide
	keys              []string // placeKeys
	remoteScope       string   // canonical remoteScopeKey(loc.RemoteScope)
	remoteScopeTokens []string // sorted distinct canonical remoteScopeTokens(loc.RemoteScope)
	hay               string   // the location text folded for the area-text fit, padded with spaces
	// states is each of loc.Places' US state (placeStateOf), aligned with
	// loc.Places: "" where it names none.
	states []string
	// placeCountries is each of loc.Places' distinct canonical countries
	// (placeCountriesOf), aligned with loc.Places: empty where it names none.
	placeCountries [][]string
}

func parsePlace(p posting.Posting) *placeParse {
	l := location.Parse(p.Location, p.Remote)
	keys := placeKeys(l)
	states := make([]string, len(l.Places))
	placeCountries := make([][]string, len(l.Places))
	for i, pl := range l.Places {
		states[i] = placeStateOf(pl)
		placeCountries[i] = placeCountriesOf(pl)
	}
	scopeTokens := remoteScopeTokens(l.RemoteScope)
	return &placeParse{
		loose:             looseLocationOf(l, keys, p.Location),
		loc:               l,
		side:              readPlaceSide(l),
		keys:              keys,
		remoteScope:       strings.Join(scopeTokens, ","),
		remoteScopeTokens: scopeTokens,
		hay:               " " + location.NormArea(truncateBytes(p.Location, maxPlaceTextBytes)) + " ",
		states:            states,
		placeCountries:    placeCountries,
	}
}

// placeCountriesOf returns the distinct non-empty canonical countries that
// location.PlaceOptions derives for p, in order.
func placeCountriesOf(p location.Place) []string {
	var out []string
	for _, o := range location.PlaceOptions(p) {
		if o.Country != "" && !slices.Contains(out, o.Country) {
			out = append(out, o.Country)
		}
	}
	return out
}

// placeCountriesCompatible reports whether two places' country lists can refer
// to the same country: either side names no country, or they share at least one.
func placeCountriesCompatible(a, b []string) bool {
	return len(a) == 0 || len(b) == 0 || sharesCountry(a, b)
}

// placeStateOf is the US state a place names: Place.State, or else the one
// state internal/location's options read in it. Parse leaves State empty when
// a tag follows the state ("Springfield, MO (HQ)" has Region "MO, HQ"), and
// PlaceOptions still reads MO there. Options naming more than one state, or
// none, give "".
func placeStateOf(p location.Place) string {
	if p.State != "" {
		return p.State
	}
	st := ""
	for _, o := range location.PlaceOptions(p) {
		switch {
		case o.State == "" || o.State == st:
		case st == "":
			st = o.State
		default:
			return ""
		}
	}
	return st
}

// distinctStates is the distinct non-empty states of a placeParse, in order.
func distinctStates(states []string) []string {
	var out []string
	for _, s := range states {
		if s != "" && !slices.Contains(out, s) {
			out = append(out, s)
		}
	}
	return out
}

// remoteScopesConflict reports whether b's remote scope conflicts with e's
// remote scope. Equal scopes and pairs where either side omits a remote scope
// do not conflict. Unequal non-empty scopes do not conflict only when every
// token on both sides resolves to a canonical country and every country in b's
// remote scope is also in e's (directional country subset). Regional or
// unknown-country scopes must match exactly.
func remoteScopesConflict(b, e *placeParse) bool {
	if b.remoteScope == "" || e.remoteScope == "" || b.remoteScope == e.remoteScope {
		return false
	}
	if len(b.remoteScopeTokens) == 0 || len(e.remoteScopeTokens) == 0 {
		return true
	}
	eCountries := make([]string, 0, len(e.remoteScopeTokens))
	for _, tok := range e.remoteScopeTokens {
		c, ok := location.CanonicalCountry(tok)
		if !ok {
			return true
		}
		eCountries = append(eCountries, c)
	}
	for _, tok := range b.remoteScopeTokens {
		c, ok := location.CanonicalCountry(tok)
		if !ok || !slices.Contains(eCountries, c) {
			return true
		}
	}
	return false
}

// directionalPlaceFit evaluates whether subject's location fits onto survivor's
// location for a job-board-to-employer pair (crossBoard == false) or a
// cross-board pair (crossBoard == true).
//
// It enforces directional remote scope compatibility on every non-equal fit
// path (via placeFitOf, placeFitsStateSurvivor, and the reverse fallback guard:
// equal scopes, either side empty, or subject's canonical country remote scope
// is a subset of survivor's canonical country remote scope) and never folds a
// multi-city subject onto a survivor that drops any of its cities (specifically
// never inverting placeSubset onto a single-city survivor). On cross-board
// pairs, reverse fallback is restricted to:
//   - placeState when survivor names only states (no finer city) and every
//     parsed place in subject belongs to a state named by survivor;
//   - placeArea when subject names a single place and its remote scope does not
//     conflict with survivor's.
func directionalPlaceFit(subject, survivor *placeParse, crossBoard bool) placeFit {
	fit := placeFitOf(subject, survivor)
	if fit != placeConflict || !crossBoard {
		return fit
	}
	if len(subject.loc.Places) == 0 || len(survivor.loc.Places) == 0 {
		return placeConflict
	}
	if placeFitsStateSurvivor(subject, survivor) {
		return placeState
	}
	if len(subject.keys) == 1 && len(subject.loc.Places) == 1 && addsNoCountry(subject, survivor) && !remoteScopesConflict(subject, survivor) {
		if rev := placeFitOf(survivor, subject); rev == placeState || rev == placeArea {
			return rev
		}
	}
	return placeConflict
}

// placeFitsStateSurvivor is the cross-board "state then city" fit: every
// place subj names lies in a US state that surv names as a state-only place
// (no area), and subj adds no country surv does not name, no unknown country
// and no remote scope that conflicts with surv's (equal, either side empty, or
// subj's canonical country remote scope is a subset of surv's). surv may name
// other places too; each of subj's states must still be covered by a state-only
// place.
func placeFitsStateSurvivor(subj, surv *placeParse) bool {
	if !addsNoCountry(subj, surv) || remoteScopesConflict(subj, surv) {
		return false
	}
	for _, st := range subj.states {
		if st == "" {
			return false
		}
		covered := false
		for j, p := range surv.loc.Places {
			if p.Area == "" && surv.states[j] == st {
				covered = true
				break
			}
		}
		if !covered {
			return false
		}
	}
	return true
}

// addsNoCountry reports whether subj, folded onto surv, brings no country
// surv does not name: neither side names an unknown country (a remote region
// such as Europe) and every country subj names, surv names too.
func addsNoCountry(subj, surv *placeParse) bool {
	if subj.side.unknownCountry || surv.side.unknownCountry {
		return false
	}
	for _, c := range subj.side.countries {
		if !slices.Contains(surv.side.countries, c) {
			return false
		}
	}
	return true
}

// placeFitOf is boardPlaceFit on two parsed sides.
func placeFitOf(b, e *placeParse) placeFit {
	if b.loose == e.loose {
		return placeEqual
	}
	if remoteScopesConflict(b, e) {
		return placeConflict
	}
	sb, se := b.side, e.side
	if sb.nothing() || se.nothing() {
		return placeUnnamed
	}
	if len(sb.countries) > 0 || len(se.countries) > 0 {
		if !addsNoCountry(b, e) || !sharesCountry(sb.countries, se.countries) {
			return placeConflict
		}
		if !sb.specific || !se.specific {
			return placeCountry
		}
	}
	kb, ke := b.keys, e.keys
	if len(kb) == 0 || len(ke) == 0 {
		if len(kb) == 0 && len(ke) == 0 && b.loc.RemoteScope != "" && b.loc.RemoteScope == e.loc.RemoteScope {
			return placeEqual
		}
		return placeConflict
	}
	if slices.Equal(kb, ke) {
		// looseLocation differs only by its remote mark or compatible remote scope.
		return placeRemoteFlag
	}
	for _, k := range kb {
		if _, found := slices.BinarySearch(ke, k); !found {
			return writtenAnotherWay(b, e)
		}
	}
	return placeSubset
}

// minAreaRunes is the shortest area the area-text fit looks for.
const minAreaRunes = 3

// writtenAnotherWay is boardPlaceFit's last test, for two sides whose
// countries do not conflict but whose places are not a subset: placeState,
// placeArea or placeConflict.
//
// A job board that names more than one place must account for each of them
// (one of the employer's places, a state-only place the employer has a place
// in, or an area written in the employer's text): a board that adds a city
// the employer does not name is a conflict, as in the subset test.
//
// An area found in the other side's text names the same place only in the
// same state: when the searched side parsed a place with that area, its state
// must be empty, or the searching place's when that names one ("Springfield, Illinois" against
// "Springfield, MO; Chicago, IL" is a conflict, though the employer names
// Illinois too). A shorter city name does not match inside a longer parsed
// city name ("Kansas City, MO" does not fit "North Kansas City, MO"). Where
// the searched side parsed no place with that area (a parse gap such as
// "US-WA-Bellevue" or reversed-order "United States, Washington, Redmond"),
// the place's region or unparsed hyphenated code decides.
func writtenAnotherWay(b, e *placeParse) placeFit {
	lb := b.loc
	inState := func(i int) bool {
		if b.states[i] == "" || lb.Places[i].Area != "" {
			return false
		}
		return slices.Contains(e.states, b.states[i])
	}
	sb, se := distinctStates(b.states), distinctStates(e.states)
	if len(lb.Places) > 1 {
		if len(sb) > 0 && len(se) > 0 && !sharesCountry(sb, se) {
			return placeConflict
		}
		fit := placeState
		for i, bp := range lb.Places {
			if inState(i) || slices.Contains(e.keys, placeKeys(location.Location{Places: []location.Place{bp}})[0]) {
				continue
			}
			switch found, conflict := areaWrittenIn([]location.Place{bp}, b.states[i:i+1], b.placeCountries[i:i+1], e); {
			case conflict || !found:
				return placeConflict
			default:
				fit = placeArea
			}
		}
		return fit
	}
	for i := range lb.Places {
		if inState(i) {
			return placeState
		}
	}
	if len(sb) > 0 && len(se) > 0 && !sharesCountry(sb, se) {
		return placeConflict
	}
	f1, c1 := areaWrittenIn(lb.Places, b.states, b.placeCountries, e)
	f2, c2 := areaWrittenIn(e.loc.Places, e.states, e.placeCountries, b)
	if !c1 && !c2 && (f1 || f2) {
		return placeArea
	}
	return placeConflict
}

// areaWrittenIn reports whether an area of the places from (location.NormArea, at least
// minAreaRunes; fromStates their states, placeParse.states; fromCountries their
// per-place countries, placeParse.placeCountries) is written as whole words in
// y.hay, the other side's folded location text, and accounted for by at least
// one country-compatible place in y.loc.Places. A shorter city name does not
// match inside a longer parsed city name ("Kansas City" inside "North Kansas
// City", "Salem" inside "Winston-Salem"). A phrase that is y's own state code,
// state name or region does not count unless it is also one of y's areas,
// except that a state name counts as a city when the same place also names
// the state by its USPS code (stateNamedWithCode). conflict says a phrase
// found is the area of one of y's places in another state than the state of
// the place from that searched for it (both named, by placeStateOf, so a
// state before a tag counts).
func areaWrittenIn(from []location.Place, fromStates []string, fromCountries [][]string, y *placeParse) (found, conflict bool) {
	hay := y.hay
	var areas, names []string
	// regionOf maps a part of a city's region ("quebec" of "Montreal, Quebec")
	// to the places that wrote it as their region: those places do not account
	// for an area of that name, while another place of y still may.
	var regionOf map[string][]int
	for j, p := range y.loc.Places {
		a := location.NormArea(p.Area)
		prefix := isPrefixArea(p)
		if a != "" && !prefix {
			areas = append(areas, a)
		}
		if r := location.NormArea(p.Region); r != "" {
			names = append(names, r)
			if p.Area != "" && !prefix {
				for _, part := range strings.Split(p.Region, ",") {
					if pr := location.NormArea(part); pr != "" && pr != a {
						if regionOf == nil {
							regionOf = map[string][]int{}
						}
						regionOf[pr] = append(regionOf[pr], j)
					}
				}
			}
		}
	}
	var cityStates map[string]string // a state name taken as a city: its state
	for _, s := range distinctStates(y.states) {
		code := strings.ToLower(s)
		names = append(names, code)
		if stateName := location.NormArea(location.StateName(s)); stateName != "" {
			if !stateNamedWithCode(y, s, code, stateName) {
				names = append(names, stateName)
			} else {
				if cityStates == nil {
					cityStates = map[string]string{}
				}
				cityStates[stateName] = s
			}
		}
	}
	for i, p := range from {
		if isPrefixArea(p) {
			continue
		}
		ar := location.NormArea(p.Area)
		if utf8.RuneCountInString(ar) < minAreaRunes || !strings.Contains(hay, " "+ar+" ") {
			continue
		}
		if slices.Contains(names, ar) && !slices.Contains(areas, ar) {
			continue
		}
		// A state name read as a city is that state's city: a place of the
		// same name in another state is another city.
		if s, ok := cityStates[ar]; ok && fromStates[i] != "" && fromStates[i] != s && !slices.Contains(areas, ar) {
			return false, true
		}
		matched := false
		for j, q := range y.loc.Places {
			if !placeCountriesCompatible(fromCountries[i], y.placeCountries[j]) || slices.Contains(regionOf[ar], j) {
				continue
			}
			qs, ps := y.states[j], fromStates[i]
			if qs != "" && ps != "" && qs != ps {
				if location.NormArea(q.Area) == ar {
					return false, true
				}
				continue
			}
			if placeAccountsForArea(q, qs, ar) {
				matched = true
			}
		}
		if matched {
			found = true
		}
	}
	return found, false
}

// isPrefixArea reports whether p.Area is a canonical country or a bare US state
// prefix paired with a non-empty Region (e.g. an unparsed "Canada - Toronto
// (HQ)" or "California - San Francisco (HQ)"), rather than a city name.
func isPrefixArea(p location.Place) bool {
	if p.Area == "" || p.State != "" {
		return false
	}
	if _, ok := location.CanonicalCountry(p.Area); ok {
		return true
	}
	if p.Region != "" {
		if code, ok := location.StateCode(p.Area); ok {
			// "Washington, DC (HQ)": the area is a city in the state the
			// place names, not a state prefix. A state-named area is a
			// prefix only when no other state is read in the place.
			if st := placeStateOf(p); st != "" && st != code {
				return false
			}
			return true
		}
	}
	return false
}

// placeNamesDistinctCity reports whether p already names a city in p.Area
// distinct from target (a normalized US state name or non-US region/city
// name), rather than an empty area, a country name, an unparsed hyphenated
// code, or target itself. Applies to both US and non-US places.
func placeNamesDistinctCity(p location.Place, pState, target string) bool {
	if p.Area == "" {
		return false
	}
	if _, ok := location.CanonicalCountry(p.Area); ok {
		return false
	}
	if p.State == "" && p.Region != "" && pState != "" {
		if code, ok := location.StateCode(p.Area); ok && code == pState {
			return false
		}
	}
	if p.State == "" && isHyphenCodeArea(p.Area) {
		// "US-NY-New York" names no city past its country, state code and
		// state name; "NY-Buffalo-New York" names Buffalo.
		code := strings.ToLower(pState)
		for _, tok := range strings.Split(p.Area, "-") {
			norm := location.NormArea(tok)
			if norm == "" || norm == target || norm == code || isDigits(norm) {
				continue
			}
			if _, ok := location.CanonicalCountry(tok); ok {
				continue
			}
			return true
		}
		return false
	}
	if strings.Contains(p.Area, ",") {
		for _, part := range strings.Split(p.Area, ",") {
			norm := location.NormArea(part)
			if norm == "" || norm == target {
				continue
			}
			if _, ok := location.CanonicalCountry(part); ok {
				continue
			}
			return true
		}
		return false
	}
	return location.NormArea(p.Area) != target
}

// stateNamedWithCode reports whether y writes both the USPS code and the full
// state name for state in the same place (in that place's Region, in an
// unparsed hyphenated code Area, or in y.hay when y has only one place)
// without already naming a distinct city in Area, indicating the state name
// can stand for a city of the same name (e.g. "United States - NY New York"
// or "US-NY-New York", but not "Buffalo, New York (NY)" or
// "Albany, NY (New York) (HQ)").
func stateNamedWithCode(y *placeParse, state, code, stateName string) bool {
	codeWord, nameWord := " "+code+" ", " "+stateName+" "
	for i, p := range y.loc.Places {
		if y.states[i] != state || placeNamesDistinctCity(p, state, stateName) {
			continue
		}
		if p.Region != "" {
			reg := " " + location.NormArea(p.Region) + " "
			if strings.Contains(reg, codeWord) && strings.Contains(reg, nameWord) {
				return true
			}
		}
		if p.State == "" && isHyphenCodeArea(p.Area) {
			area := " " + location.NormArea(p.Area) + " "
			if strings.Contains(area, codeWord) && strings.Contains(area, nameWord) {
				return true
			}
		}
	}
	return len(y.loc.Places) == 1 && y.states[0] == state &&
		!placeNamesDistinctCity(y.loc.Places[0], state, stateName) &&
		strings.Contains(y.hay, codeWord) && strings.Contains(y.hay, nameWord)
}

// placeAccountsForArea reports whether parsed place q (with US state qState
// from placeStateOf) legitimately accounts for normalized area ar, without
// matching ar as a proper substring inside a longer parsed city name or
// matching a state or region name when q already names a distinct city.
func placeAccountsForArea(q location.Place, qState, ar string) bool {
	if location.NormArea(q.Area) == ar {
		return true
	}
	if qState != "" && ar == location.NormArea(location.StateName(qState)) && placeNamesDistinctCity(q, qState, ar) {
		return false
	}
	if strings.Contains(q.Area, ",") {
		for _, part := range strings.Split(q.Area, ",") {
			if location.NormArea(part) == ar {
				return true
			}
		}
	}
	if q.Region != "" && !placeNamesDistinctCity(q, qState, ar) {
		for _, part := range strings.Split(q.Region, ",") {
			if location.NormArea(part) == ar {
				return true
			}
		}
	}
	if q.State == "" && isHyphenCodeArea(q.Area) && location.NormArea(hyphenCodeCity(q.Area)) == ar {
		return true
	}
	return false
}

// isCodeToken reports whether tok can be read as a country or US state code
// inside a hyphenated location code (ignoring lowercase two-letter words such
// as "in" or "or").
func isCodeToken(tok string) bool {
	return len(tok) != 2 || tok == strings.ToUpper(tok)
}

// isDigits reports whether s is a non-empty string of ASCII digits.
func isDigits(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

// hyphenCodeCity extracts the city portion from an unparsed hyphenated
// location code (such as "US-NC-Winston-Salem", "US-OH-Columbus-1",
// "CA-NS-Halifax" or "Austin-TX") by stripping trailing numeric suffixes, at
// most one leading country token with one leading subdivision of that country
// (a US state, or a foreign one such as Nova Scotia's "NS"), and a trailing
// US state token when no leading one was stripped, preserving internal city
// hyphens and state-named cities (such as "New York" in "US-NY-New York").
func hyphenCodeCity(area string) string {
	var tokens []string
	for _, tok := range strings.Split(area, "-") {
		if tok = strings.TrimSpace(tok); tok != "" {
			tokens = append(tokens, tok)
		}
	}
	for len(tokens) > 0 && isDigits(tokens[len(tokens)-1]) {
		tokens = tokens[:len(tokens)-1]
	}
	strippedState := false
	if len(tokens) > 1 && isCodeToken(tokens[0]) {
		if country, ok := location.CanonicalCountry(tokens[0]); ok {
			if len(tokens) > 2 && isCodeToken(tokens[1]) && location.CountryRegion(tokens[1], country) {
				// "CA-NS-Halifax": the country, then its own subdivision.
				// A country token that also spells a USPS code ("CA")
				// does not mean a US state was consumed.
				tokens, strippedState = tokens[2:], true
			} else {
				_, strippedState = location.StateCode(tokens[0])
				tokens = tokens[1:]
			}
		}
	}
	if !strippedState && len(tokens) > 1 && isCodeToken(tokens[0]) {
		if _, ok := location.StateCode(tokens[0]); ok {
			tokens, strippedState = tokens[1:], true
		}
	}
	if !strippedState && len(tokens) > 1 && isCodeToken(tokens[len(tokens)-1]) {
		// "Austin-TX": the state written after its city.
		if _, ok := location.StateCode(tokens[len(tokens)-1]); ok {
			tokens = tokens[:len(tokens)-1]
		}
	}
	return strings.Join(tokens, "-")
}

// isHyphenCodeArea reports whether a hyphenated area with an empty Place.State
// looks like an unparsed location code (such as "US-WA-Bellevue" or
// "USA-TX-Austin") rather than a hyphenated city name (such as "Winston-Salem"
// or "Winston-Salem, NC (HQ)", where no hyphen piece names a country or state).
func isHyphenCodeArea(area string) bool {
	if !strings.Contains(area, "-") {
		return false
	}
	for _, tok := range strings.Split(area, "-") {
		tok = strings.TrimSpace(tok)
		if tok == "" {
			continue
		}
		if len(tok) == 2 && tok != strings.ToUpper(tok) {
			continue
		}
		if _, ok := location.CanonicalCountry(tok); ok {
			return true
		}
		if _, ok := location.StateCode(tok); ok {
			return true
		}
	}
	return false
}

// maxPlaceTextBytes bounds the location text the area-text fit searches, as
// internal/location bounds what it parses (MaxInputRunes, up to 4 bytes each).
const maxPlaceTextBytes = 4 * location.MaxInputRunes

// placeSide is what one side's parsed location names, for boardPlaceFit.
type placeSide struct {
	places int
	// countries are the canonical countries it names (location.Countries:
	// a US state is the US, a city of the country tables its country, a
	// remote scope that names a country).
	countries []string
	// unknownCountry: some place or remote scope names no country that can be
	// told (an unknown town, a region such as "Europe", a regional remote
	// scope such as "Remote - Europe" or "Remote (Anywhere)", an ambiguous name).
	unknownCountry bool
	// specific: some place names more than a country (a city or a state).
	specific bool
}

// nothing reports whether the side names no place, no country, and no remote scope.
func (s placeSide) nothing() bool { return s.places == 0 && len(s.countries) == 0 && !s.unknownCountry }

func readPlaceSide(l location.Location) placeSide {
	s := placeSide{places: len(l.Places), countries: location.Countries(l)}
	for _, p := range l.Places {
		if !countryOnly(p) {
			s.specific = true
		}
		opts := location.PlaceOptions(p)
		if len(opts) == 0 {
			s.unknownCountry = true
		}
		for _, o := range opts {
			if o.Country == "" {
				s.unknownCountry = true
			}
		}
	}
	for _, tok := range strings.Split(l.RemoteScope, ",") {
		tok = strings.TrimSpace(tok)
		if tok == "" {
			continue
		}
		if _, ok := location.CanonicalCountry(tok); !ok {
			s.unknownCountry = true
		}
	}
	return s
}

// countryOnly reports whether p names a country and nothing finer: no state,
// and every part of it a country.
func countryOnly(p location.Place) bool {
	if p.State != "" {
		return false
	}
	named := false
	for _, s := range []string{p.Area, p.Region} {
		if s == "" {
			continue
		}
		if _, ok := location.CanonicalCountry(s); !ok {
			return false
		}
		named = true
	}
	return named
}

func sharesCountry(a, b []string) bool {
	for _, c := range a {
		if slices.Contains(b, c) {
			return true
		}
	}
	return false
}

// placeKeys is l's places folded as looseLocation folds them, sorted and
// distinct.
func placeKeys(l location.Location) []string {
	ks := make([]string, 0, len(l.Places))
	for _, pl := range l.Places {
		ks = append(ks, location.NormArea(pl.Area)+"|"+pl.State+"|"+location.NormArea(pl.Region))
	}
	slices.Sort(ks)
	return slices.Compact(ks)
}
