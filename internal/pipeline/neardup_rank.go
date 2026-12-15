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

// boardOfPosting returns the tier and canonical job-board name for a posting
// with key k and optional sourceHost (Posting.SourceHost). Both values are
// derived from a single posting.SourceOfPosting call so tier and board
// identity never diverge.
func boardOfPosting(k posting.Key, sourceHost string) (int8, string) {
	if name := posting.SourceOfPosting(k, sourceHost).Name; name != "" {
		return tierJobBoard, name
	}
	return tierEmployer, ""
}

// tierOfPosting is the tier of a posting with key k and optional sourceHost
// (Posting.SourceHost). When sourceHost is set on a Page posting, it checks
// IsAggregatorHost via posting.SourceOfPosting instead of the flattened scrape
// slug; legacy records with empty sourceHost fall back to posting.SourceOf(k).
func tierOfPosting(k posting.Key, sourceHost string) int8 {
	tier, _ := boardOfPosting(k, sourceHost)
	return tier
}

// isCrossBoard reports whether a and b are postings from two distinct job
// boards. Both records must be tierJobBoard with non-empty resolved board names
// that differ.
func isCrossBoard(a, b *dupRec) bool {
	if a.tier != tierJobBoard || b.tier != tierJobBoard {
		return false
	}
	ba, bb := a.boardName(), b.boardName()
	return ba != "" && bb != "" && ba != bb
}

// subjKind is what the stage may do to an indexed (open) posting.
type subjKind int8

const (
	// notSubject is only ever a survivor: never demoted or annotated here.
	notSubject subjKind = iota
	// subjOpen is a posting not yet browsable (Discovered or Live).
	subjOpen
	// subjDigestedBoard is a browsable job-board posting (Triaged, Unsure,
	// Scored, Explained, or Digested): shown already, so it waits for a Digested
	// survivor, enforces owner-work protections, and records duplicate_from when
	// folded.
	subjDigestedBoard
	// subjDigestedEmployer is a browsable employer posting (Triaged, Unsure,
	// Scored, Explained, or Digested): shown already, judged last and fold-only
	// under strict rules so duplicate employer reposts fold without annotating
	// non-duplicates or starving open or job-board subjects.
	subjDigestedEmployer
)

// subjectOf is the subject kind of an open posting with status st and tier.
func subjectOf(st posting.Status, tier int8) subjKind {
	switch {
	case st.Browsable() && tier == tierJobBoard:
		return subjDigestedBoard
	case st.Browsable() && tier == tierEmployer:
		return subjDigestedEmployer
	case !st.Terminal():
		return subjOpen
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
