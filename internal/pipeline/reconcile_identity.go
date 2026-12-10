package pipeline

import (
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

// identityURL reduces a posting link to the canonical posting key shared with
// `vani jobs find` and cross-board clustering (joburl.CanonicalKey): normalised
// URL, ApplyBase and WorkdayPosting folded, http read as https, and validated
// to name a specific posting rather than a careers homepage.
func identityURL(raw string) (string, bool) {
	return joburl.CanonicalKey(raw)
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

// twinOf says which existing record the new posting p repeats, and why. now is
// the time p will be first seen, which ranks it against records written in
// the same run. Rules, first match wins:
//
//  1. p shares an identity link (identityURL) with exactly one live ATS-keyed
//     record: a link two or more records claim identifies none of them.
//  2. p is ATS-keyed and its company|title|location tuple equals that of a
//     live record under a different ATS (the same ATS lists distinct
//     requisitions as distinct ids, so it is not a twin) and the two share a
//     requisition id (reconcile_requisition.go): the same tuple alone is not
//     proof, so without a shared id they stay two records (near-duplicate
//     detection may still fold them on their text). The survivor is the
//     earliest first seen, ties by key; p is the twin only when it is not it.
//     Records already folded by an earlier build stay folded: nothing here
//     unfolds a Duplicate, and one comes back only when its survivor is gone
//     (reviveDuplicate), judged by these rules.
//  3. p is weakly keyed (fallback or careers page) and a live ATS record has
//     its tuple and shares a link or requisition id with it (the tuple alone is
//     not proof, as in rule 2).
//
// ok is false when p repeats nothing. It decides p alone; markCrossTwins is
// its mirror for the record that arrives second but ranks first.
func twinOf(p posting.Posting, now time.Time, idx *ledgerIndex) (orig posting.Key, reason string, ok bool) {
	if k, found := urlTwin(p, idx); found {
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
	if survivor, found := crossSurvivor(p, now, idx); found && survivor != p.Key {
		return survivor, "same role on another ats", true
	}
	return "", "", false
}

// urlTwin is rule 1. Two of p's links naming different records name none.
func urlTwin(p posting.Posting, idx *ledgerIndex) (posting.Key, bool) {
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

// crossSurvivor is rule 2's survivor among p and its candidates: the earliest
// first seen, ties by key. ok is false when p has no candidate.
func crossSurvivor(p posting.Posting, now time.Time, idx *ledgerIndex) (posting.Key, bool) {
	cands := crossCandidates(p, idx)
	if len(cands) == 0 {
		return "", false
	}
	best, bestAt := p.Key, now
	for _, k := range cands {
		at := idx.info[k].firstSeen
		if at.Before(bestAt) || at.Equal(bestAt) && k < best {
			best, bestAt = k, at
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
	if survivor, ok := crossSurvivor(p, rank, idx); !ok || survivor != p.Key {
		return 0, nil
	}
	var evs []ledger.Event
	for _, k := range crossCandidates(p, idx) {
		r, ok := l.Get(k)
		if !ok || r.Status.Terminal() || protected != nil && protected(k) {
			continue
		}
		evs = append(evs, ledger.Event{V: ledger.SchemaVersion, At: now, Key: k, Status: posting.Duplicate,
			Annotations: map[string]string{DuplicateOfKey: string(p.Key)}, Reason: "duplicate of " + string(p.Key) + " (same role on another ats)"})
	}
	return appendBatched(ctx, l, evs)
}
