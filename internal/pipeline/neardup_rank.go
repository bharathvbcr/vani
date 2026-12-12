package pipeline

import (
	"cmp"
	"slices"

	"github.com/bharathvbcr/Vani/internal/posting"
)

// The near-duplicate stage's rank. A job board that lists many employers
// (posting.SourceOf names it: Dice, Himalayas, Remote OK, ZipRecruiter,
// Adzuna, an Indeed batch) repeats postings the employers list on their own
// boards. The employer's copy is the one to keep, whichever arrived first, so
// every employer posting ranks before every job-board posting, and within a
// tier the earlier first seen ranks first (the key breaks a tie). A posting is
// only ever compared with postings ranked before it, so a job board's copy
// never demotes or annotates an employer's posting.

const (
	tierEmployer int8 = 0 // an employer's own board (an ATS, a careers page, a feed)
	tierJobBoard int8 = 1 // a job board that lists many employers
)

// tierOf is k's tier.
func tierOf(k posting.Key) int8 {
	if posting.SourceOf(k).Name != "" {
		return tierJobBoard
	}
	return tierEmployer
}

// subjKind is what the stage may do to an indexed (open) posting.
type subjKind int8

const (
	// notSubject is only ever a survivor: never demoted or annotated here.
	notSubject subjKind = iota
	// subjOpen is a posting not yet digested (not terminal).
	subjOpen
	// subjDigestedBoard is a digested job-board posting: shown already, but a
	// copy of an employer's posting that arrived later (or was digested before
	// its twin arrived) is folded so the stock already shown is cleaned.
	subjDigestedBoard
	// subjDigestedEmployer is a digested employer posting: shown already, judged
	// last and fold-only under strict rules so duplicate employer reposts fold
	// without annotating non-duplicates or starving open or job-board subjects.
	subjDigestedEmployer
)

// subjectOf is the subject kind of an open posting with status st and tier.
func subjectOf(st posting.Status, tier int8) subjKind {
	switch {
	case !st.Terminal():
		return subjOpen
	case st == posting.Digested && tier == tierJobBoard:
		return subjDigestedBoard
	case st == posting.Digested && tier == tierEmployer:
		return subjDigestedEmployer
	}
	return notSubject
}

// placeCoverage summarizes a posting's location specificity and breadth for
// ranking untriaged job-board postings (subjOpen in tierJobBoard). Broader or
// more specific non-conflicting copies rank ahead of narrower, state-only, or
// country-only copies so the richer listing survives without losing cities.
type placeCoverage struct {
	specificPlaces int // distinct non-country-only places (cities or US states)
	cities         int // distinct places with a non-empty city/area
	countries      int // distinct canonical countries
	remoteScopes   int // distinct normalized remote scope tokens
}

func placeCoverageOf(pl *placeParse) placeCoverage {
	if pl == nil {
		return placeCoverage{}
	}
	var c placeCoverage
	for _, p := range pl.loc.Places {
		if countryOnly(p) {
			continue
		}
		c.specificPlaces++
		if p.Area != "" {
			c.cities++
		}
	}
	c.countries = len(pl.side.countries)
	c.remoteScopes = len(remoteScopeTokens(pl.loc.RemoteScope))
	return c
}

// comparePlaceCoverage orders higher coverage first (descending).
func comparePlaceCoverage(a, b placeCoverage) int {
	return cmp.Or(
		cmp.Compare(b.specificPlaces, a.specificPlaces),
		cmp.Compare(b.cities, a.cities),
		cmp.Compare(b.countries, a.countries),
		cmp.Compare(b.remoteScopes, a.remoteScopes),
	)
}

func rankPlace(d *dupRec) *placeParse {
	if d.pl != nil {
		return d.pl
	}
	return d.place()
}

// nearDupRank orders postings by tier (employer before job board), then for
// job-board postings keeps already-digested postings ahead of untriaged ones
// and ranks untriaged postings by place coverage descending, breaking ties by
// (first seen, key). Because every key is a pure per-record tuple, the order
// is a strict weak ordering.
func nearDupRank(a, b *dupRec) int {
	if c := cmp.Compare(a.tier, b.tier); c != 0 {
		return c
	}
	if a.tier == tierJobBoard {
		aOpen, bOpen := 0, 0
		if a.subj == subjOpen {
			aOpen = 1
		}
		if b.subj == subjOpen {
			bOpen = 1
		}
		if c := cmp.Compare(aOpen, bOpen); c != 0 {
			return c
		}
		if a.subj == subjOpen {
			if c := comparePlaceCoverage(placeCoverageOf(rankPlace(a)), placeCoverageOf(rankPlace(b))); c != 0 {
				return c
			}
		}
	}
	return cmp.Or(a.rec.FirstSeen.Compare(b.rec.FirstSeen), cmp.Compare(a.rec.Key, b.rec.Key))
}

// decideOrder is the subjects of recs (sorted by nearDupRank), in the order
// the decide phase takes them: the open postings newest first seen first (the
// first of them is the newest posting, which the deadline does not cut; see
// decide), then the digested job-board postings newest first, then the digested
// employer postings newest first. The open postings come first because they are
// what the run is about to triage and digest; the digested job-board postings
// follow, and digested employer postings run last so a deadline cut never
// starves open or job-board subjects (and is reported as Partial like any
// other).
func decideOrder(recs []*dupRec) []int {
	var open, board, employer []int
	for i, r := range recs {
		switch r.subj {
		case subjOpen:
			open = append(open, i)
		case subjDigestedBoard:
			board = append(board, i)
		case subjDigestedEmployer:
			employer = append(employer, i)
		}
	}
	newestFirst := func(x, y int) int {
		a, b := recs[x], recs[y]
		// The rank breaks what first seen and key leave tied (a key repeated in a
		// damaged ledger): within a tier this is the reverse rank order.
		return cmp.Or(b.rec.FirstSeen.Compare(a.rec.FirstSeen), cmp.Compare(b.rec.Key, a.rec.Key), cmp.Compare(y, x))
	}
	slices.SortFunc(open, newestFirst)
	slices.SortFunc(board, newestFirst)
	slices.SortFunc(employer, newestFirst)
	return slices.Concat(open, board, employer)
}
