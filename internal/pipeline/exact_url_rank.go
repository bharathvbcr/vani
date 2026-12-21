package pipeline

import (
	"slices"

	"github.com/bharathvbcr/Vani/internal/posting"
)

// exactURLRank orders exact-URL identity precedence across Reconcile and
// AnnotateNearDuplicates. Lower values have higher precedence:
//   - exactURLRankATSEmployer: structured employer ATS (!weakKey && tierEmployer)
//   - exactURLRankPageEmployer: employer careers page (posting.Page && tierEmployer)
//   - exactURLRankOther: job-board postings (including aggregator pg: scrapes)
//     and fallback posting.Other records.
type exactURLRank int8

const (
	exactURLRankATSEmployer exactURLRank = iota
	exactURLRankPageEmployer
	exactURLRankOther
)

// exactURLRankForTier returns the three-level exact-URL identity rank of a
// posting with key k and precomputed tier (from tierOfPosting).
func exactURLRankForTier(k posting.Key, tier int8) exactURLRank {
	if tier != tierEmployer {
		return exactURLRankOther
	}
	if !weakKey(k) {
		return exactURLRankATSEmployer
	}
	if k.ATS() == posting.Page {
		return exactURLRankPageEmployer
	}
	return exactURLRankOther
}

// exactURLRankOf returns the three-level exact-URL identity rank of a posting
// with key k and optional sourceHost, delegating employer vs job-board
// classification to tierOfPosting.
func exactURLRankOf(k posting.Key, sourceHost string) exactURLRank {
	return exactURLRankForTier(k, tierOfPosting(k, sourceHost))
}

// canClaimURL reports whether an open record with key k and sourceHost is
// eligible to claim a URL in exact-URL reconciliation: ATS-keyed records
// (!weakKey) and employer careers pages (exactURLRankPageEmployer). Aggregator
// pg: scrapes and posting.Other records are never URL claimants.
func canClaimURL(k posting.Key, sourceHost string) bool {
	return !weakKey(k) || exactURLRankOf(k, sourceHost) == exactURLRankPageEmployer
}

// canDemoteURLTwins reports whether a newly live posting with key k and
// sourceHost may demote lower-ranked exact-URL twins via markURLTwins:
// ATS employers and careers-page employers.
func canDemoteURLTwins(k posting.Key, sourceHost string) bool {
	return exactURLRankOf(k, sourceHost) < exactURLRankOther
}

// effectiveExactURLRank returns the exact-URL rank of an existing open record k
// when evaluated against rival under policy. A job-board record that retains
// immutable survivor status (Protected or non-carryover WorkedOn) is promoted
// to exactURLRankATSEmployer so neither ATS employers nor careers-page
// employers outrank or demote it.
func effectiveExactURLRank(k posting.Key, status posting.Status, sourceHost string, rival posting.Key, policy survivorPolicy) exactURLRank {
	if policy.jobBoardRetainsSurvivor(k, status, sourceHost, rival) {
		return exactURLRankATSEmployer
	}
	return exactURLRankOf(k, sourceHost)
}

// exactURLCandidate describes a posting participating in exact-URL claimant
// resolution.
type exactURLCandidate struct {
	key        posting.Key
	status     posting.Status
	sourceHost string
	reqs       []string
	countries  []string
	// ref is an optional caller-defined handle (e.g. index into nearDup.recs).
	ref int
}

// exactURLResolveOptions configures stage-specific aspects of
// resolveExactURLClaimant while preserving one shared rank and ambiguity model.
type exactURLResolveOptions struct {
	// strictlyHigherEmployerOnly, when true (AnnotateNearDuplicates), requires
	// the resolved claimant to be an employer record (exactURLRankOf <
	// exactURLRankOther) that strictly outranks the subject, and ignores
	// unprotected lower-ranked job-board records on the same URL regardless of
	// their status. When false (Reconcile), any eligible open claimant can win
	// a singleton URL, and on multi-claimant URLs non-winning job-board records
	// must be unworked Digested records waiting for handoff.
	strictlyHigherEmployerOnly bool
}

// resolveExactURLClaimant finds the unique open exact-URL claimant across
// subject's identity urls using the shared three-level exactURLRank,
// conflictingCountries, conflictingRequisitions, and survivorPolicy rules.
//
// forEachAtURL invokes yield for each indexed candidate sharing URL u; if
// stop != nil && stop() returns true, resolution aborts and returns ok=false.
// Otherwise ok is true and found reports whether a unique non-conflicting
// claimant was resolved.
func resolveExactURLClaimant(
	subject exactURLCandidate,
	urls []string,
	forEachAtURL func(u string, yield func(exactURLCandidate) bool),
	policy survivorPolicy,
	opt exactURLResolveOptions,
	stop func() bool,
) (claimant exactURLCandidate, found bool, ok bool) {
	subjectRank := exactURLRankOf(subject.key, subject.sourceHost)
	var resolved exactURLCandidate
	hasResolved := false

	for _, u := range urls {
		if stop != nil && stop() {
			return exactURLCandidate{}, false, false
		}
		var open []exactURLCandidate
		var openRanks []exactURLRank
		seenKey := map[posting.Key]bool{}

		forEachAtURL(u, func(c exactURLCandidate) bool {
			if c.key == subject.key || closed(c.status) || !canClaimURL(c.key, c.sourceHost) {
				return true
			}
			// A record in another country is another job at the link: it is
			// neither subject's claimant nor a rival that makes the link
			// ambiguous.
			if conflictingCountries(subject.countries, c.countries) {
				return true
			}
			if seenKey[c.key] {
				return true
			}
			seenKey[c.key] = true
			open = append(open, c)
			openRanks = append(openRanks, effectiveExactURLRank(c.key, c.status, c.sourceHost, subject.key, policy))
			return true
		})

		var urlClaim exactURLCandidate
		hasURLClaim := false

		switch len(open) {
		case 0:
			continue
		case 1:
			c := open[0]
			r := openRanks[0]
			if opt.strictlyHigherEmployerOnly {
				if exactURLRankOf(c.key, c.sourceHost) < exactURLRankOther && r < subjectRank {
					urlClaim, hasURLClaim = c, true
				}
			} else {
				urlClaim, hasURLClaim = c, true
			}
		default:
			bestIdx := -1
			bestRank := exactURLRankOther + 1
			bestCount := 0
			for i, r := range openRanks {
				switch {
				case r < bestRank:
					bestIdx, bestRank, bestCount = i, r, 1
				case r == bestRank:
					bestCount++
				}
			}
			if bestCount != 1 || bestIdx < 0 {
				continue // tied at top rank: link is ambiguous
			}
			best := open[bestIdx]
			if exactURLRankOf(best.key, best.sourceHost) >= exactURLRankOther {
				continue // only an employer claimant resolves a multi-claimant link
			}
			if opt.strictlyHigherEmployerOnly && bestRank >= subjectRank {
				continue
			}
			unambiguous := true
			if !opt.strictlyHigherEmployerOnly {
				for i, other := range open {
					if i == bestIdx {
						continue
					}
					if tierOfPosting(other.key, other.sourceHost) == tierJobBoard &&
						(other.status != posting.Digested ||
							policy.jobBoardRetainsSurvivor(other.key, other.status, other.sourceHost, best.key)) {
						unambiguous = false
						break
					}
				}
			}
			if !unambiguous {
				continue
			}
			urlClaim, hasURLClaim = best, true
		}

		if !hasURLClaim {
			continue
		}
		if !hasResolved {
			resolved, hasResolved = urlClaim, true
		} else if resolved.key != urlClaim.key {
			return exactURLCandidate{}, false, true
		}
	}

	if !hasResolved {
		return exactURLCandidate{}, false, true
	}
	// Exact-URL matching intentionally checks the full requisitionIDs union
	// rather than provenance-filtered lexical requisitions: on a shared
	// normalized URL, any disjoint job-naming parameter names a distinct listing.
	if conflictingRequisitions(subject.reqs, resolved.reqs) {
		return exactURLCandidate{}, false, true
	}
	return resolved, true, true
}

// sharesSuperiorExactURL reports whether a strictly outranks b under
// exactURLRank and the two share a normalized identity URL without conflicting
// countries or requisitions. Used in AnnotateNearDuplicates to ensure an ATS
// employer never folds onto an earlier-seen careers-page employer sharing the
// same exact URL.
func sharesSuperiorExactURL(a, b *dupRec) bool {
	if exactURLRankForTier(a.rec.Key, a.tier) >= exactURLRankForTier(b.rec.Key, b.tier) {
		return false
	}
	if len(a.urls) == 0 || len(b.urls) == 0 {
		return false
	}
	shared := false
	for _, u := range a.urls {
		if slices.Contains(b.urls, u) {
			shared = true
			break
		}
	}
	if !shared {
		return false
	}
	if conflictingCountries(a.place().side.countries, b.place().side.countries) {
		return false
	}
	return !conflictingRequisitions(a.reqs, b.reqs)
}
