package pipeline

import (
	"slices"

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
	// placeEqual: equal under looseLocation, the test every pair passes.
	placeEqual
	// placeUnnamed: one side names nothing at all: empty, a bare "Remote", a
	// work mode, or other text internal/location reads as no place and no
	// country.
	placeUnnamed
	// placeCountry: one side names only countries (a country, or remote
	// scoped to one), and the other names a place in one of them.
	placeCountry
	// placeSubset: every place the job board names is one of the employer's
	// (the board lists one city of a multi-city posting).
	placeSubset
	// placeRemoteFlag: the same places, and only the remote flag differs.
	placeRemoteFlag
)

// boardPlaceFit is the place test for a job board's copy (board) of an
// employer's posting (employer), which "does not conflict" passes rather than
// "equal": a job board often names less than the employer (a country, remote,
// one city of several) or marks remote what the employer does not. It never
// crosses a country:
//
//   - a side that names nothing at all fits anything;
//   - when either side names a country, both must name countries, share at
//     least one, and name no place whose country cannot be told; a side that
//     names only countries then fits;
//   - otherwise every place the job board names must be one of the
//     employer's (or the places are the same and only the remote flag
//     differs).
//
// Anything else is a conflict. It reads internal/location's parse of each side
// and is bounded as that parse is.
func boardPlaceFit(board, employer posting.Posting) placeFit {
	if looseLocation(board) == looseLocation(employer) {
		return placeEqual
	}
	lb, le := location.Parse(board.Location, board.Remote), location.Parse(employer.Location, employer.Remote)
	sb, se := readPlaceSide(lb), readPlaceSide(le)
	if sb.nothing() || se.nothing() {
		return placeUnnamed
	}
	if len(sb.countries) > 0 || len(se.countries) > 0 {
		if sb.unknownCountry || se.unknownCountry || !sharesCountry(sb.countries, se.countries) {
			return placeConflict
		}
		if !sb.specific || !se.specific {
			return placeCountry
		}
	}
	kb, ke := placeKeys(lb), placeKeys(le)
	if slices.Equal(kb, ke) {
		// looseLocation differs only by its remote mark.
		return placeRemoteFlag
	}
	for _, k := range kb {
		if _, found := slices.BinarySearch(ke, k); !found {
			return placeConflict
		}
	}
	return placeSubset
}

// placeSide is what one side's parsed location names, for boardPlaceFit.
type placeSide struct {
	places int
	// countries are the canonical countries it names (location.Countries:
	// a US state is the US, a city of the country tables its country, a
	// remote scope that names a country).
	countries []string
	// unknownCountry: some place names no country that can be told (an
	// unknown town, a region such as "Europe", an ambiguous name).
	unknownCountry bool
	// specific: some place names more than a country (a city or a state).
	specific bool
}

// nothing reports whether the side names no place and no country.
func (s placeSide) nothing() bool { return s.places == 0 && len(s.countries) == 0 }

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
