package pipeline

import (
	"cmp"
	"context"
	"time"

	"github.com/bharathvbcr/Vani/internal/joburl"
	"github.com/bharathvbcr/Vani/internal/ledger"
	"github.com/bharathvbcr/Vani/internal/posting"
)

// Exact identity across sources. Reconcile keys a posting by its own ATS, so
// the same job reached through two routes (a company page that links to its
// Greenhouse posting, or one role listed on both Greenhouse and Lever) lands
// as two records. These rules fold the cases where the two records are
// provably one job, by the posting's own link or by an identical
// company|title|location tuple. Anything less than that stays two records:
// the same company and title in two cities is two requisitions.

// identityURL delegates to joburl.Identity so host-specific route folding and
// posting-ID verification stay in one contract.
func identityURL(raw string) (string, bool) {
	return joburl.Identity(raw)
}

// urlKeys are the identity links of a posting (its URL and its ApplyURL), each
// once, in a fixed order; nil when it has none.
func urlKeys(p posting.Posting) []string {
	var out []string
	for _, raw := range []string{p.URL, p.ApplyURL} {
		if u, ok := identityURL(raw); ok && (len(out) == 0 || out[0] != u) {
			out = append(out, u)
		}
	}
	return out
}

// identityTier is the exact-identity survivor tier of an existing record:
// tierJobBoard for a non-terminal, unprotected job-board record (which an
// employer-tier ATS posting beats), and tierEmployer for an employer record or
// a settled/protected job-board record (which exact-identity never demotes or
// flips).
func identityTier(k posting.Key, status posting.Status, protected func(posting.Key) bool) int8 {
	if tierOf(k) == tierJobBoard && !status.Terminal() && (protected == nil || !protected(k)) {
		return tierJobBoard
	}
	return tierEmployer
}

// twinOf says which existing record the new posting p repeats, and why. now is
// the time p will be first seen, which ranks it against records written in
// the same run. Rules, first match wins:
//
//  1. p shares an identity link (identityURL) with exactly one live ATS-keyed
//     record: a link two or more records claim identifies none of them. An
//     employer-tier ATS posting beats a non-terminal, unprotected job-board
//     record; markURLTwins demotes that job-board record when p is written
//     live.
//  2. p is ATS-keyed and its company|title|location tuple equals that of a
//     live record under a different ATS (the same ATS lists distinct
//     requisitions as distinct ids, so it is not a twin) and the two share a
//     requisition id (reconcile_requisition.go): the same tuple alone is not
//     proof, so without a shared id they stay two records (near-duplicate
//     detection may still fold them on their text). The survivor is the
//     employer tier (and settled/protected job-board records) before
//     non-terminal, unprotected job-board records, then earliest first seen,
//     ties by key; p is the twin only when it is not it. Records already folded
//     by an earlier build stay folded: nothing here unfolds a Duplicate, and
//     one comes back only when its survivor is gone (reviveDuplicate), judged
//     by these rules.
//  3. p is weakly keyed (fallback or careers page) and a live ATS record has
//     its tuple and shares a link or requisition id with it (the tuple alone is
//     not proof, as in rule 2).
//
// ok is false when p repeats nothing. It decides p alone; markURLTwins and
// markCrossTwins are its mirror for the record that arrives second but ranks
// first.
func twinOf(p posting.Posting, now time.Time, idx *ledgerIndex, protected func(posting.Key) bool) (orig posting.Key, reason string, ok bool) {
	if k, found := urlTwin(p, idx, protected); found {
		return k, "same url", true
	}
	if weakKey(p.Key) {
		if fk, err := posting.FallbackKey(p.Company, p.Title, p.Location); err == nil {
			if k, found := idx.atsTwinSharing(p, fk); found {
				return k, "", true
			}
		}
		return "", "", false
	}
	if survivor, found := crossSurvivor(p, now, idx, protected); found && survivor != p.Key {
		return survivor, "same role on another ats", true
	}
	return "", "", false
}

// urlClaim finds the unique live ATS-keyed record claiming p's identity links.
// Two of p's links naming different records name none.
func urlClaim(p posting.Posting, idx *ledgerIndex) (posting.Key, bool) {
	var found posting.Key
	for _, u := range urlKeys(p) {
		var claim posting.Key
		n := 0
		for _, k := range idx.byURL[u] {
			if k == p.Key || weakKey(k) || closed(idx.info[k].status) {
				continue
			}
			claim, n = k, n+1
		}
		switch {
		case n != 1:
			continue // nobody claims it, or several do
		case found == "":
			found = claim
		case found != claim:
			return "", false
		}
	}
	return found, found != ""
}

// urlTwin is rule 1. Two of p's links naming different records name none.
// An employer-tier ATS posting beats a non-terminal, unprotected job-board
// record (markURLTwins demotes the job-board record when p is written live).
func urlTwin(p posting.Posting, idx *ledgerIndex, protected func(posting.Key) bool) (posting.Key, bool) {
	found, ok := urlClaim(p, idx)
	if !ok {
		return "", false
	}
	if !weakKey(p.Key) && tierOf(p.Key) < identityTier(found, idx.info[found].status, protected) {
		return "", false
	}
	return found, true
}

// demoteAndReparent demotes each non-terminal, unprotected key in targets to a
// Duplicate of survivor and reparents any existing Duplicate descendants of
// each target directly onto survivor in the same appendBatched transaction.
func demoteAndReparent(ctx context.Context, l ledger.Ledger, idx *ledgerIndex, targets []posting.Key, survivor posting.Key, reason string, now time.Time, protected func(posting.Key) bool) (int, error) {
	if len(targets) == 0 {
		return 0, nil
	}
	var evs, reparents []ledger.Event
	seen := map[posting.Key]bool{}
	for _, k := range targets {
		r, ok := l.Get(k)
		if !ok || r.Status.Terminal() || protected != nil && protected(k) {
			continue
		}
		evs = append(evs, ledger.Event{
			V:           ledger.SchemaVersion,
			At:          now,
			Key:         k,
			Status:      posting.Duplicate,
			Annotations: map[string]string{DuplicateOfKey: string(survivor)},
			Reason:      "duplicate of " + string(survivor) + " (" + reason + ")",
		})
		reparents = append(reparents, reparentEvents(l, idx, k, survivor, now, seen)...)
	}
	demoted := len(evs)
	if demoted == 0 {
		return 0, nil
	}
	evs = append(evs, reparents...)
	n, err := appendBatched(ctx, l, evs)
	return min(n, demoted), err
}

// markURLTwins is rule 1 from the other side: an employer-tier ATS posting p
// written live beats a non-terminal, unprotected job-board record that shares
// its identity link, demoting that job-board record to p's duplicate.
func markURLTwins(ctx context.Context, l ledger.Ledger, p posting.Posting, now time.Time, idx *ledgerIndex, protected func(posting.Key) bool) (int, error) {
	if weakKey(p.Key) || tierOfPosting(p) != tierEmployer {
		return 0, nil
	}
	claim, ok := urlClaim(p, idx)
	if !ok || tierOfPosting(p) >= identityTier(claim, idx.info[claim].status, protected) {
		return 0, nil
	}
	return demoteAndReparent(ctx, l, idx, []posting.Key{claim}, p.Key, "same url", now, protected)
}

// crossCandidates are the live records under a different ATS with p's tuple
// that also share a requisition id with p (requisitionIDs). The tuple alone is
// not proof: a company reuses a title across requisitions, and one role opened
// twice is two jobs. A posting with no requisition id has no candidate.
func crossCandidates(p posting.Posting, idx *ledgerIndex) []posting.Key {
	fk, err := posting.FallbackKey(p.Company, p.Title, p.Location)
	if err != nil {
		return nil
	}
	reqs := requisitionIDs(p.Key, p)
	if len(reqs) == 0 {
		return nil
	}
	var out []posting.Key
	for _, k := range idx.ats[fk] {
		if k != p.Key && k.ATS() != p.Key.ATS() && !closed(idx.info[k].status) && sharesRequisition(reqs, idx.info[k].reqs) {
			out = append(out, k)
		}
	}
	return out
}

// crossSurvivor is rule 2's survivor among p and its candidates: employer tier
// (and settled/protected job-board records) before non-terminal, unprotected
// job-board records, then earliest first seen, ties by key. ok is false when p
// has no candidate.
func crossSurvivor(p posting.Posting, now time.Time, idx *ledgerIndex, protected func(posting.Key) bool) (posting.Key, bool) {
	cands := crossCandidates(p, idx)
	if len(cands) == 0 {
		return "", false
	}
	best, bestTier, bestAt := p.Key, tierOf(p.Key), now
	for _, k := range cands {
		in := idx.info[k]
		tier := identityTier(k, in.status, protected)
		if cmp.Or(cmp.Compare(tier, bestTier), in.firstSeen.Compare(bestAt), cmp.Compare(k, best)) < 0 {
			best, bestTier, bestAt = k, tier, in.firstSeen
		}
	}
	return best, true
}

// markCrossTwins is rule 2 from the other side: p was written live and ranks
// before the same role under another ATS, which arrived first, so those
// records become p's duplicates, whatever order the boards ran in. A record
// that is terminal now or that protected names is left alone. rank is when p
// was first seen, which orders it against the candidates: now for a record
// written this run, its own first sighting for a revived one.
func markCrossTwins(ctx context.Context, l ledger.Ledger, p posting.Posting, rank, now time.Time, idx *ledgerIndex, protected func(posting.Key) bool) (int, error) {
	if weakKey(p.Key) {
		return 0, nil
	}
	if survivor, ok := crossSurvivor(p, rank, idx, protected); !ok || survivor != p.Key {
		return 0, nil
	}
	return demoteAndReparent(ctx, l, idx, crossCandidates(p, idx), p.Key, "same role on another ats", now, protected)
}
