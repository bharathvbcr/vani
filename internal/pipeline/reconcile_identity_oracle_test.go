package pipeline

// The brute-force side of the identity rules (reconcile_identity.go): every
// answer is a scan of the records as they stood when the board started, with
// none of the index's maps. oracleReconcile uses it, and the parity test holds
// Reconciler to the ledger it leaves.

import (
	"cmp"
	"context"
	"slices"
	"time"

	"github.com/bharathvbcr/Vani/internal/ledger"
	"github.com/bharathvbcr/Vani/internal/posting"
)

func tupleOf(p posting.Posting) (posting.Key, bool) {
	if p.Company == "" || p.Title == "" {
		return "", false
	}
	fk, err := posting.FallbackKey(p.Company, p.Title, p.Location)
	return fk, err == nil
}

func bruteURLCandidates(p posting.Posting, live []ledger.Record) []ledger.Record {
	urls := urlKeys(p)
	if len(urls) == 0 {
		return nil
	}
	var out []ledger.Record
	for _, r := range live {
		if r.Key == p.Key || closed(r.Status) {
			continue
		}
		rURLs := urlKeys(r.Posting)
		if slices.ContainsFunc(urls, func(u string) bool { return slices.Contains(rURLs, u) }) {
			out = append(out, r)
		}
	}
	return out
}

func bruteTwinOf(p posting.Posting, now time.Time, existing []ledger.Record) (posting.Key, string, bool) {
	// Rule 1: unambiguous highest-tier ATS survivor sharing any of p's links.
	var best ledger.Record
	var bestTier int8
	n := 0
	for _, r := range bruteURLCandidates(p, existing) {
		if weakKey(r.Key) {
			continue
		}
		tier := identityTier(r.Key, r.Status, r.Posting.SourceHost, p.Key, survivorPolicy{})
		if n == 0 || tier < bestTier {
			best, bestTier, n = r, tier, 1
		} else if tier == bestTier {
			n++
		}
	}
	if n == 1 && tierOfPosting(p.Key, p.SourceHost) >= bestTier {
		return best.Key, "same url", true
	}
	// A conflict between two links is no answer from rule 1 at all.
	fk, hasTuple := tupleOf(p)
	if !hasTuple {
		return "", "", false
	}
	if weakKey(p.Key) {
		// Rule 3: the first ATS-keyed record, in key order, with p's tuple, that is not Dead.
		// If it is a Duplicate, follow duplicate_of to its non-Duplicate root.
		byKey := map[posting.Key]ledger.Record{}
		for _, r := range existing {
			byKey[r.Key] = r
		}
		for _, r := range existing {
			if t, ok := tupleOf(r.Posting); ok && !weakKey(r.Key) && t == fk && r.Status != posting.Dead && bruteShares(p, r.Posting, r.Key) {
				if r.Status == posting.Duplicate {
					visited := map[posting.Key]bool{}
					cur := r.Key
					for cur != "" {
						if visited[cur] {
							cur = ""
							break
						}
						visited[cur] = true
						cr, exists := byKey[cur]
						if !exists || cr.Status != posting.Duplicate {
							break
						}
						cur = posting.Key(cr.Annotations[DuplicateOfKey])
					}
					if cur == "" {
						continue
					}
					rootRec, exists := byKey[cur]
					if !exists || rootRec.Status == posting.Dead {
						continue
					}
					if tierOfPosting(p.Key, p.SourceHost) < identityTier(cur, rootRec.Status, rootRec.Posting.SourceHost, p.Key, survivorPolicy{}) {
						continue
					}
					return cur, "", true
				}
				if tierOfPosting(p.Key, p.SourceHost) < identityTier(r.Key, r.Status, r.Posting.SourceHost, p.Key, survivorPolicy{}) {
					continue
				}
				return r.Key, "", true
			}
		}
		return "", "", false
	}
	// Rule 2.
	if s, ok := bruteSurvivor(p, now, fk, existing); ok && s != p.Key {
		return s, "same role on another ats", true
	}
	return "", "", false
}

// bruteShares: p and the record (other, under otherKey) share a link or a
// requisition id, by plain scans of both lists.
func bruteShares(p, other posting.Posting, otherKey posting.Key) bool {
	for _, a := range urlKeys(p) {
		if slices.Contains(urlKeys(other), a) {
			return true
		}
	}
	for _, a := range requisitionIDs(p.Key, p) {
		if slices.Contains(requisitionIDs(otherKey, other), a) {
			return true
		}
	}
	return false
}

func bruteCrossCandidates(p posting.Posting, fk posting.Key, existing []ledger.Record) []ledger.Record {
	var out []ledger.Record
	mine := requisitionIDs(p.Key, p)
	for _, r := range existing {
		t, ok := tupleOf(r.Posting)
		if ok && t == fk && !weakKey(r.Key) && r.Key != p.Key && r.Key.ATS() != p.Key.ATS() && !closed(r.Status) {
			// The tuple is not proof: a shared requisition id is. A brute scan
			// of both lists, with none of the index's binary search.
			shared := false
			for _, a := range mine {
				for _, b := range requisitionIDs(r.Key, r.Posting) {
					shared = shared || a == b
				}
			}
			if shared {
				out = append(out, r)
			}
		}
	}
	return out
}

func bruteSurvivor(p posting.Posting, now time.Time, fk posting.Key, existing []ledger.Record) (posting.Key, bool) {
	cands := bruteCrossCandidates(p, fk, existing)
	if len(cands) == 0 {
		return "", false
	}
	// Employer tier (and settled job-board records) before non-terminal
	// job-board records, then earliest first seen, ties by key.
	type ranked struct {
		tier int8
		at   time.Time
		key  posting.Key
	}
	all := []ranked{{tierOfPosting(p.Key, p.SourceHost), now, p.Key}}
	for _, r := range cands {
		all = append(all, ranked{identityTier(r.Key, r.Status, r.Posting.SourceHost, p.Key, survivorPolicy{}), r.FirstSeen, r.Key})
	}
	slices.SortFunc(all, func(a, b ranked) int {
		return cmp.Or(cmp.Compare(a.tier, b.tier), a.at.Compare(b.at), compareKeys(a.key, b.key))
	})
	return all[0].key, true
}

func oracleMarkURLTwins(ctx context.Context, l ledger.Ledger, p posting.Posting, now time.Time) (int, error) {
	pTier := tierOfPosting(p.Key, p.SourceHost)
	if weakKey(p.Key) || pTier != tierEmployer {
		return 0, nil
	}
	cands := bruteURLCandidates(p, l.All())
	for _, c := range cands {
		tier := identityTier(c.Key, c.Status, c.Posting.SourceHost, p.Key, survivorPolicy{})
		if !weakKey(c.Key) && tier <= pTier {
			return 0, nil
		}
	}
	n := 0
	var demoted []posting.Key
	for _, c := range cands {
		tier := identityTier(c.Key, c.Status, c.Posting.SourceHost, p.Key, survivorPolicy{})
		if tier <= pTier {
			continue
		}
		r, ok := l.Get(c.Key)
		if !ok || r.Status.Terminal() {
			continue
		}
		e := ledger.Event{
			V: ledger.SchemaVersion, At: now, Key: c.Key, Status: posting.Duplicate,
			Annotations: map[string]string{DuplicateOfKey: string(p.Key)},
			Reason:      "duplicate of " + string(p.Key) + " (same url)",
		}
		if err := l.Append(ctx, e); err != nil {
			return n, err
		}
		demoted = append(demoted, c.Key)
		n++
	}
	seen := map[posting.Key]bool{}
	for _, k := range demoted {
		if err := oracleReparent(ctx, l, l.All(), k, p.Key, now, seen); err != nil {
			return n, err
		}
	}
	return n, nil
}

func compareKeys(a, b posting.Key) int {
	switch {
	case a < b:
		return -1
	case a > b:
		return 1
	}
	return 0
}

func oracleMarkCrossTwins(ctx context.Context, l ledger.Ledger, p posting.Posting, rank, now time.Time) (int, error) {
	fk, ok := tupleOf(p)
	if !ok || weakKey(p.Key) {
		return 0, nil
	}
	live := l.All()
	if s, found := bruteSurvivor(p, rank, fk, live); !found || s != p.Key {
		return 0, nil
	}
	n := 0
	var demoted []posting.Key
	for _, c := range bruteCrossCandidates(p, fk, live) {
		r, ok := l.Get(c.Key)
		if !ok || r.Status.Terminal() {
			continue
		}
		e := ledger.Event{V: ledger.SchemaVersion, At: now, Key: c.Key, Status: posting.Duplicate,
			Annotations: map[string]string{DuplicateOfKey: string(p.Key)}, Reason: "duplicate of " + string(p.Key) + " (same role on another ats)"}
		if err := l.Append(ctx, e); err != nil {
			return n, err
		}
		demoted = append(demoted, c.Key)
		n++
	}
	seen := map[posting.Key]bool{}
	for _, k := range demoted {
		if err := oracleReparent(ctx, l, l.All(), k, p.Key, now, seen); err != nil {
			return n, err
		}
	}
	return n, nil
}
