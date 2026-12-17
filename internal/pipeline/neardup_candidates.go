package pipeline

import (
	"cmp"
	"slices"
)

// Priority weights for bounded candidate collection under NearDupMaxCandidates.
// Role tiers dominate place tiers so exactRole > normRole > unboosted loose/cut
// title, and within each role tier exact location > compatible onto/crossBoard
// place > other.
const (
	candPriExactRole   = 6
	candPriNormRole    = 3
	candPriExactLoc    = 2
	candPriCompatPlace = 1

	// nearDupOverflowRerankCap bounds how many boundary-tier candidates a
	// single candidateCollector.finish() call fingerprints so mega-employers
	// with thousands of tied roles cannot exhaust NearDupDeadline.
	nearDupOverflowRerankCap = 512
)

type rankedCandidate struct {
	m         dupMatch
	priority  int
	fpOverlap int
	exact     bool
}

// fingerprintOverlap counts shared hashes between two sorted fingerprint slices.
func fingerprintOverlap(a, b []uint64) int {
	n := 0
	for i, j := 0, 0; i < len(a) && j < len(b); {
		switch {
		case a[i] < b[j]:
			i++
		case a[i] > b[j]:
			j++
		default:
			n++
			i++
			j++
		}
	}
	return n
}

// candidateCollector bounds and ranks near-duplicate candidates for both
// same-company (titleMatches) and related-company (relatedMatches) lookups
// under a shared priority model and stop() deadline/cancellation guard.
type candidateCollector struct {
	subject     *dupRec
	recs        []*dupRec
	limit       int
	stop        func() bool
	requireFit  bool // skip candidates whose place conflicts with subject
	trackRescue bool // record exactRescue for cap-rescued exact-role candidates

	seen    map[int]int
	items   []rankedCandidate
	aborted bool
}

func newCandidateCollector(subject *dupRec, recs []*dupRec, limit int, stop func() bool, requireFit, trackRescue bool) *candidateCollector {
	col := makeCandidateCollector(subject, recs, limit, stop, requireFit, trackRescue, nil)
	return &col
}

// makeCandidateCollector initializes a candidateCollector reusing seen when
// non-nil (clearing any prior entries) so callers can avoid per-call map
// allocations.
func makeCandidateCollector(subject *dupRec, recs []*dupRec, limit int, stop func() bool, requireFit, trackRescue bool, seen map[int]int) candidateCollector {
	if seen == nil {
		seen = map[int]int{}
	} else if len(seen) > 0 {
		clear(seen)
	}
	return candidateCollector{
		subject:     subject,
		recs:        recs,
		limit:       limit,
		stop:        stop,
		requireFit:  requireFit,
		trackRescue: trackRescue,
		seen:        seen,
	}
}

// candidatePriority computes the unified priority tier for pairing subject a
// against candidate survivor b. When requireFit is true, a non-equal place that
// conflicts under directionalPlaceFit returns ok=false so the caller skips it.
func candidatePriority(a, b *dupRec, requireFit bool) (priority int, exactRole bool, ok bool) {
	exactRole = a.role != "" && a.role == b.role
	onto := a.tier == tierJobBoard && b.tier == tierEmployer
	crossBoard := isCrossBoard(a, b)
	normRole := onto && !exactRole && a.normRole != "" && a.normRole == b.normRole

	placePri := 0
	switch {
	case a.loc == b.loc:
		placePri = candPriExactLoc
	case (onto || crossBoard) && directionalPlaceFit(a.place(), b.place(), crossBoard) != placeConflict:
		placePri = candPriCompatPlace
	case requireFit:
		return 0, false, false
	}

	rolePri := 0
	switch {
	case exactRole:
		rolePri = candPriExactRole
	case normRole:
		rolePri = candPriNormRole
	}
	return rolePri + placePri, exactRole, true
}

// add records candidate m if it is not aborted by stop() and passes place
// filtering when requireFit is set. Duplicate indices keep the higher score and
// preserve exactRescue. Returns false when stop() aborted collection.
func (c *candidateCollector) add(m dupMatch) bool {
	if c.aborted {
		return false
	}
	if c.stop != nil && c.stop() {
		c.aborted = true
		return false
	}
	if idx, exists := c.seen[m.j]; exists {
		prev := &c.items[idx]
		if m.score > prev.m.score {
			prev.m.score = m.score
		}
		if m.exactRescue {
			prev.m.exactRescue = true
		}
		return true
	}
	pri, exact, ok := candidatePriority(c.subject, c.recs[m.j], c.requireFit)
	if !ok {
		return true
	}
	c.seen[m.j] = len(c.items)
	c.items = append(c.items, rankedCandidate{m: m, priority: pri, exact: exact})
	return true
}

// finish finalizes the collected candidates, truncating to c.limit by unified
// priority, score descending, and rank index ascending. ok is false if stop()
// aborted collection.
func (c *candidateCollector) finish() (out []dupMatch, capped bool, ok bool) {
	if c.aborted || (c.stop != nil && c.stop()) {
		c.aborted = true
		return nil, false, false
	}
	if len(c.items) == 0 {
		return nil, false, true
	}
	if len(c.items) <= c.limit {
		if c.trackRescue {
			slices.SortFunc(c.items, func(x, y rankedCandidate) int {
				return cmp.Or(cmp.Compare(y.m.score, x.m.score), cmp.Compare(x.m.j, y.m.j))
			})
		} else {
			slices.SortFunc(c.items, func(x, y rankedCandidate) int {
				return cmp.Or(cmp.Compare(y.priority, x.priority), cmp.Compare(y.m.score, x.m.score), cmp.Compare(x.m.j, y.m.j))
			})
		}
		out = make([]dupMatch, len(c.items))
		for idx, rc := range c.items {
			out[idx] = rc.m
		}
		return out, false, true
	}

	if c.trackRescue {
		// Record which candidates would have survived the legacy
		// (score desc, j asc) cap so ExactRoleRescued counts cap rescues.
		legacy := slices.Clone(c.items)
		slices.SortFunc(legacy, func(x, y rankedCandidate) int {
			return cmp.Or(cmp.Compare(y.m.score, x.m.score), cmp.Compare(x.m.j, y.m.j))
		})
		legacyTop := make(map[int]bool, c.limit)
		for _, rc := range legacy[:c.limit] {
			legacyTop[rc.m.j] = true
		}
		for idx := range c.items {
			if c.items[idx].exact && !legacyTop[c.items[idx].m.j] {
				c.items[idx].m.exactRescue = true
			}
		}
	}

	slices.SortFunc(c.items, func(x, y rankedCandidate) int {
		return cmp.Or(cmp.Compare(y.priority, x.priority), cmp.Compare(y.m.score, x.m.score), cmp.Compare(x.m.j, y.m.j))
	})

	// When a single (priority, score) tier straddles the truncation boundary
	// c.limit-1 .. c.limit, break ties within that boundary group by cached
	// bottom-K description shingle overlap against c.subject so true twins
	// are not discarded behind earlier same-title postings.
	if c.limit > 0 && c.subject != nil {
		bPri := c.items[c.limit-1].priority
		bScore := c.items[c.limit-1].m.score
		if c.items[c.limit].priority == bPri && c.items[c.limit].m.score == bScore {
			lo := c.limit - 1
			for lo > 0 && c.items[lo-1].priority == bPri && c.items[lo-1].m.score == bScore {
				lo--
			}
			hi := c.limit + 1
			for hi < len(c.items) && c.items[hi].priority == bPri && c.items[hi].m.score == bScore {
				hi++
			}
			if c.stop != nil && c.stop() {
				c.aborted = true
				return nil, false, false
			}
			if subjFP := c.subject.bottomKFP(); len(subjFP) > 0 {
				end := min(hi, lo+max(nearDupOverflowRerankCap, c.limit))
				for idx := lo; idx < end; idx++ {
					if c.stop != nil && c.stop() {
						c.aborted = true
						return nil, false, false
					}
					c.items[idx].fpOverlap = fingerprintOverlap(subjFP, c.recs[c.items[idx].m.j].bottomKFP())
				}
				slices.SortFunc(c.items[lo:hi], func(x, y rankedCandidate) int {
					return cmp.Or(cmp.Compare(y.fpOverlap, x.fpOverlap), cmp.Compare(x.m.j, y.m.j))
				})
			}
		}
	}

	out = make([]dupMatch, c.limit)
	for idx := range c.limit {
		out[idx] = c.items[idx].m
	}
	return out, true, true
}
