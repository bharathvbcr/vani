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

func bruteURLClaim(p posting.Posting, existing []ledger.Record) (ledger.Record, bool) {
	var found ledger.Record
	has := false
	pCountries := postingCountries(p)
	for _, u := range urlKeys(p) {
		var open []ledger.Record
		for _, r := range existing {
			if r.Key == p.Key || !canClaimURL(r.Key, r.Posting.SourceHost) || closed(r.Status) {
				continue
			}
			if conflictingCountries(pCountries, postingCountries(r.Posting)) {
				continue
			}
			if slices.Contains(urlKeys(r.Posting), u) {
				open = append(open, r)
			}
		}
		var claim ledger.Record
		hasClaim := false
		switch len(open) {
		case 0:
			continue
		case 1:
			claim, hasClaim = open[0], true
		default:
			bestIdx := -1
			bestRank := exactURLRankOther + 1
			bestCount := 0
			for i, r := range open {
				rk := effectiveExactURLRank(r.Key, r.Status, r.Posting.SourceHost, p.Key, survivorPolicy{})
				switch {
				case rk < bestRank:
					bestIdx, bestRank, bestCount = i, rk, 1
				case rk == bestRank:
					bestCount++
				}
			}
			if bestCount != 1 || bestIdx < 0 {
				continue
			}
			best := open[bestIdx]
			if exactURLRankOf(best.Key, best.Posting.SourceHost) >= exactURLRankOther {
				continue
			}
			ok := true
			for i, other := range open {
				if i == bestIdx {
					continue
				}
				if tierOfPosting(other.Key, other.Posting.SourceHost) == tierJobBoard && other.Status != posting.Digested {
					ok = false
					break
				}
			}
			if !ok {
				continue
			}
			claim, hasClaim = best, true
		}
		if !hasClaim {
			continue
		}
		if has && found.Key != claim.Key {
			return ledger.Record{}, false
		}
		found, has = claim, true
	}
	if !has {
		return ledger.Record{}, false
	}
	_, pBoard := boardOfPosting(p.Key, p.SourceHost)
	_, foundBoard := boardOfPosting(found.Key, found.Posting.SourceHost)
	if conflictingClassifiedRequisitions(classifyRequisitions(p.Key, p), pBoard, classifyRequisitions(found.Key, found.Posting), foundBoard) {
		return ledger.Record{}, false
	}
	return found, true
}

func bruteTwinOf(p posting.Posting, now time.Time, existing []ledger.Record) (posting.Key, string, bool) {
	// Rule 1: a link claimed by a unique exact-URL claimant under the shared
	// three-level rank (ATS employer > careers-page employer > job board / Other).
	if found, ok := bruteURLClaim(p, existing); ok {
		if exactURLRankOf(p.Key, p.SourceHost) >= effectiveExactURLRank(found.Key, found.Status, found.Posting.SourceHost, p.Key, survivorPolicy{}) {
			return found.Key, "same url", true
		}
	}
	// A conflict between two links is no answer from rule 1 at all.
	fk, hasTuple := tupleOf(p)
	if !hasTuple {
		return "", "", false
	}
	if weakKey(p.Key) {
		// Rule 3: the first open ATS-keyed record, in key order, with p's tuple (or
		// a Duplicate whose resolved root is open). If it is a Duplicate, follow
		// duplicate_of to its non-Duplicate root.
		byKey := map[posting.Key]ledger.Record{}
		for _, r := range existing {
			byKey[r.Key] = r
		}
		for _, r := range existing {
			if t, ok := tupleOf(r.Posting); ok && !weakKey(r.Key) && t == fk && r.Status != posting.Dead && r.Status != posting.Dropped && bruteShares(p, r.Posting, r.Key) {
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
					if !exists || closed(rootRec.Status) {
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
// requisition id, by plain scans of both lists. Disjoint non-empty requisition
// ids prevent a shared link match.
func bruteShares(p, other posting.Posting, otherKey posting.Key) bool {
	pReqs := classifyRequisitions(p.Key, p)
	otherReqs := classifyRequisitions(otherKey, other)
	_, pBoard := boardOfPosting(p.Key, p.SourceHost)
	_, otherBoard := boardOfPosting(otherKey, other.SourceHost)
	if conflictingClassifiedRequisitions(pReqs, pBoard, otherReqs, otherBoard) {
		return false
	}
	for _, a := range urlKeys(p) {
		if slices.Contains(urlKeys(other), a) {
			return true
		}
	}
	for _, a := range pReqs.all {
		if slices.Contains(otherReqs.all, a) {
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

func oracleMarkURLTwins(ctx context.Context, l ledger.Ledger, p posting.Posting, now time.Time, existing []ledger.Record) (int, error) {
	if !canDemoteURLTwins(p.Key, p.SourceHost) {
		return 0, nil
	}
	pRank := exactURLRankOf(p.Key, p.SourceHost)
	var cands []posting.Key
	added := map[posting.Key]bool{}
	pReqs := classifyRequisitions(p.Key, p)
	_, pBoard := boardOfPosting(p.Key, p.SourceHost)
	pCountries := postingCountries(p)
	for _, u := range urlKeys(p) {
		var urlCands []posting.Key
		blocked := false
		for _, r := range existing {
			if r.Key == p.Key || closed(r.Status) {
				continue
			}
			if !slices.Contains(urlKeys(r.Posting), u) {
				continue
			}
			if conflictingCountries(pCountries, postingCountries(r.Posting)) {
				continue
			}
			if canClaimURL(r.Key, r.Posting.SourceHost) && effectiveExactURLRank(r.Key, r.Status, r.Posting.SourceHost, p.Key, survivorPolicy{}) <= pRank {
				blocked = true
				break
			}
			_, rBoard := boardOfPosting(r.Key, r.Posting.SourceHost)
			if conflictingClassifiedRequisitions(pReqs, pBoard, classifyRequisitions(r.Key, r.Posting), rBoard) || conflictingCountries(pCountries, postingCountries(r.Posting)) {
				continue
			}
			urlCands = append(urlCands, r.Key)
		}
		if blocked {
			continue
		}
		for _, k := range urlCands {
			if !added[k] {
				added[k] = true
				cands = append(cands, k)
			}
		}
	}
	n := 0
	var demoted []posting.Key
	for _, k := range cands {
		r, ok := l.Get(k)
		if !ok || r.Status.Terminal() {
			continue
		}
		e := ledger.Event{
			V: ledger.SchemaVersion, At: now, Key: k, Status: posting.Duplicate,
			Annotations: map[string]string{DuplicateOfKey: string(p.Key)},
			Reason:      "duplicate of " + string(p.Key) + " (same url)",
		}
		if err := l.Append(ctx, e); err != nil {
			return n, err
		}
		demoted = append(demoted, k)
		n++
	}
	seen := map[posting.Key]bool{}
	for _, k := range demoted {
		if err := oracleReparent(ctx, l, existing, k, p.Key, now, seen); err != nil {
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

func oracleMarkCrossTwins(ctx context.Context, l ledger.Ledger, p posting.Posting, rank, now time.Time, existing []ledger.Record) (int, error) {
	fk, ok := tupleOf(p)
	if !ok || weakKey(p.Key) {
		return 0, nil
	}
	if s, found := bruteSurvivor(p, rank, fk, existing); !found || s != p.Key {
		return 0, nil
	}
	n := 0
	var demoted []posting.Key
	for _, c := range bruteCrossCandidates(p, fk, existing) {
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
		if err := oracleReparent(ctx, l, existing, k, p.Key, now, seen); err != nil {
			return n, err
		}
	}
	return n, nil
}
