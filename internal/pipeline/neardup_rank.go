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
	// notSubject is only ever a survivor: an employer's digested posting,
	// already shown, is never demoted or annotated here.
	notSubject subjKind = iota
	// subjOpen is a posting not yet digested (not terminal).
	subjOpen
	// subjDigestedBoard is a digested job-board posting: shown already, but a
	// copy of an employer's posting that arrived later (or was digested before
	// its twin arrived) is folded so the stock already shown is cleaned.
	subjDigestedBoard
)

// subjectOf is the subject kind of an open posting with status st and tier.
func subjectOf(st posting.Status, tier int8) subjKind {
	switch {
	case st == posting.Held:
		return notSubject
	case !st.Terminal():
		return subjOpen
	case st == posting.Digested && tier == tierJobBoard:
		return subjDigestedBoard
	}
	return notSubject
}

// nearDupRank orders postings by (tier, first seen, key).
func nearDupRank(a, b *dupRec) int {
	return cmp.Or(cmp.Compare(a.tier, b.tier), a.rec.FirstSeen.Compare(b.rec.FirstSeen), cmp.Compare(a.rec.Key, b.rec.Key))
}

// decideOrder is the subjects of recs (sorted by nearDupRank), in the order
// the decide phase takes them: the open postings newest first seen first (the
// first of them is the newest posting, which the deadline does not cut; see
// decide), then the digested job-board postings, newest first. The open
// postings come first because they are what the run is about to triage and
// digest; the digested ones keep the rest of the deadline, and a cut among
// them is reported as Partial like any other.
func decideOrder(recs []*dupRec) []int {
	var open, digested []int
	for i, r := range recs {
		switch r.subj {
		case subjOpen:
			open = append(open, i)
		case subjDigestedBoard:
			digested = append(digested, i)
		}
	}
	newestFirst := func(x, y int) int {
		a, b := recs[x], recs[y]
		// The rank breaks what first seen and key leave tied (a key repeated in a
		// damaged ledger): within a tier this is the reverse rank order.
		return cmp.Or(b.rec.FirstSeen.Compare(a.rec.FirstSeen), cmp.Compare(b.rec.Key, a.rec.Key), cmp.Compare(y, x))
	}
	slices.SortFunc(open, newestFirst)
	slices.SortFunc(digested, newestFirst)
	return append(open, digested...)
}
