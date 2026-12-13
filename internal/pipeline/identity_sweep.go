package pipeline

import (
	"cmp"
	"context"
	"slices"
	"time"

	"github.com/bharathvbcr/Vani/internal/ledger"
	"github.com/bharathvbcr/Vani/internal/posting"
)

// ExactIdentitySweepReport counts what ConvergeExactIdentities wrote to the ledger.
type ExactIdentitySweepReport struct {
	// Demoted is the number of open non-survivor records marked Duplicate.
	Demoted int
	// Reparented is the number of existing Duplicate descendants updated to
	// point directly at the final survivor.
	Reparented int
	// Written is the total number of ledger events appended (Demoted + Reparented
	// when no partial batch failure occurred).
	Written int
}

// ConvergeExactIdentities scans all open records in led, groups exact-identity
// twins (by shared identityURL, cross-ATS tuple + requisition ID, and weak-key
// tuple + shared URL/requisition ID), picks one canonical survivor per group
// under survivorPolicy, and demotes unprotected non-survivors to Duplicate of
// that survivor while reparenting their Duplicate children in the same batch.
//
// Protected records, worked-on Digested job-board records, and unworked
// Digested job-board records (which wait for AnnotateNearDuplicates handoff)
// are never demoted. A Digested record is never demoted onto a non-Digested
// survivor.
//
// When no open exact-identity conflicts exist, it writes zero ledger events
// and allocates minimally.
func ConvergeExactIdentities(
	ctx context.Context,
	led ledger.Ledger,
	now time.Time,
	protected func(posting.Key) bool,
	workedOn func(copy, survivor posting.Key) bool,
) (ExactIdentitySweepReport, error) {
	if err := ctx.Err(); err != nil {
		return ExactIdentitySweepReport{}, err
	}
	all := led.All()
	if len(all) < 2 {
		return ExactIdentitySweepReport{}, nil
	}
	return convergeExactIdentities(ctx, led, all, now, survivorPolicy{Protected: protected, WorkedOn: workedOn})
}

type sweepOpen struct {
	allIdx int
	weak   bool
	urls   []string
	tuple  posting.Key
	reqs   []string
}

func convergeExactIdentities(
	ctx context.Context,
	led ledger.Ledger,
	all []ledger.Record,
	now time.Time,
	policy survivorPolicy,
) (ExactIdentitySweepReport, error) {
	// Index open records by identity URL and company|title|location tuple.
	// Open records inherit all's sorted-by-Key order.
	open := make([]sweepOpen, 0, len(all))
	byURL := make(map[string][]int)
	byTuple := make(map[posting.Key][]int)
	hasCandidate := false

	for i := range all {
		r := &all[i]
		if closed(r.Status) {
			continue
		}
		oi := len(open)
		urls := urlKeys(r.Posting)
		var tuple posting.Key
		if r.Posting.Company != "" && r.Posting.Title != "" {
			if fk, err := posting.FallbackKey(r.Posting.Company, r.Posting.Title, r.Posting.Location); err == nil {
				tuple = fk
			}
		}
		reqs := requisitionIDs(r.Key, r.Posting)
		open = append(open, sweepOpen{
			allIdx: i,
			weak:   weakKey(r.Key),
			urls:   urls,
			tuple:  tuple,
			reqs:   reqs,
		})
		for _, u := range urls {
			byURL[u] = append(byURL[u], oi)
			if len(byURL[u]) >= 2 {
				hasCandidate = true
			}
		}
		if tuple != "" {
			byTuple[tuple] = append(byTuple[tuple], oi)
			if len(byTuple[tuple]) >= 2 {
				hasCandidate = true
			}
		}
	}
	if !hasCandidate {
		return ExactIdentitySweepReport{}, nil
	}

	// Build connected components of exact-identity twins via union-find.
	// Allocate parent slice lazily only when the first valid edge is found.
	var parent []int
	initUF := func() {
		if parent != nil {
			return
		}
		parent = make([]int, len(open))
		for i := range parent {
			parent[i] = i
		}
	}
	var find func(int) int
	find = func(x int) int {
		for parent[x] != x {
			parent[x] = parent[parent[x]]
			x = parent[x]
		}
		return x
	}
	union := func(a, b int) {
		initUF()
		ra, rb := find(a), find(b)
		if ra == rb {
			return
		}
		if ra < rb {
			parent[rb] = ra
		} else {
			parent[ra] = rb
		}
	}

	// Rule 1: shared identity URL.
	// Determine which URLs are unambiguous: at least one ATS-keyed open record
	// and no two ATS-keyed open records on the same ATS (matching urlClaim's
	// ambiguity guard so two distinct postings on one board sharing a URL never
	// collapse or drag in a third posting).
	validURL := make(map[string]bool)
	for u, members := range byURL {
		if len(members) < 2 {
			continue
		}
		atsCount := 0
		ambiguous := false
		var seenATS map[posting.ATS]bool
		for _, oi := range members {
			if open[oi].weak {
				continue
			}
			atsCount++
			a := all[open[oi].allIdx].Key.ATS()
			if seenATS == nil {
				seenATS = map[posting.ATS]bool{a: true}
			} else if seenATS[a] {
				ambiguous = true
				break
			} else {
				seenATS[a] = true
			}
		}
		if atsCount > 0 && !ambiguous {
			validURL[u] = true
		}
	}

	// Exclude any record whose two identity URLs (URL and ApplyURL) name
	// disjoint sets of other ATS-keyed records (matching urlClaim's conflict guard).
	var urlConflict map[int]bool
	for oi := range open {
		if len(open[oi].urls) < 2 {
			continue
		}
		u0, u1 := open[oi].urls[0], open[oi].urls[1]
		if !validURL[u0] || !validURL[u1] {
			continue
		}
		if disjointOtherATS(oi, byURL[u0], byURL[u1], open) {
			if urlConflict == nil {
				urlConflict = map[int]bool{}
			}
			urlConflict[oi] = true
		}
	}

	// Apply Rule 1 edges in deterministic order.
	for oi := range open {
		if urlConflict[oi] {
			continue
		}
		for _, u := range open[oi].urls {
			if !validURL[u] {
				continue
			}
			members := byURL[u]
			first := -1
			for _, m := range members {
				if urlConflict[m] {
					continue
				}
				if first < 0 {
					first = m
				} else {
					union(first, m)
				}
			}
		}
	}

	// Rule 2 (cross-ATS tuple + requisition ID) and Rule 3 (weak-key tuple +
	// shared identity URL or requisition ID).
	for _, members := range byTuple {
		if len(members) < 2 {
			continue
		}
		for i := 0; i < len(members); i++ {
			a := members[i]
			oa := &open[a]
			ra := &all[oa.allIdx]
			for j := i + 1; j < len(members); j++ {
				b := members[j]
				ob := &open[b]
				rb := &all[ob.allIdx]
				switch {
				case !oa.weak && !ob.weak:
					if ra.Key.ATS() != rb.Key.ATS() && len(oa.reqs) > 0 && len(ob.reqs) > 0 && sharesRequisition(oa.reqs, ob.reqs) {
						union(a, b)
					}
				case oa.weak != ob.weak:
					if sharesOpenIdentity(oa, ob) {
						union(a, b)
					}
				}
			}
		}
	}

	if parent == nil {
		return ExactIdentitySweepReport{}, nil
	}

	// Collect components of size >= 2 in deterministic key order.
	compIdx := make(map[int]int)
	var comps [][]int
	for oi := range open {
		root := find(oi)
		idx, ok := compIdx[root]
		if !ok {
			idx = len(comps)
			compIdx[root] = idx
			comps = append(comps, []int{oi})
		} else {
			comps[idx] = append(comps[idx], oi)
		}
	}

	// Plan demotions per component.
	type plannedDemotion struct {
		recIdx  int
		survIdx int
		reason  string
	}
	var planned []plannedDemotion
	for _, comp := range comps {
		if len(comp) < 2 {
			continue
		}
		// Select canonical survivor: identityTier, ATS-before-weak, earliest FirstSeen, Key.
		survOI := comp[0]
		for _, candOI := range comp[1:] {
			if sweepRanksBefore(all[open[candOI].allIdx], all[open[survOI].allIdx], open[candOI].weak, open[survOI].weak, policy) {
				survOI = candOI
			}
		}
		survRec := all[open[survOI].allIdx]
		for _, memOI := range comp {
			if memOI == survOI {
				continue
			}
			memRec := all[open[memOI].allIdx]
			if !canSweepDemote(memRec, survRec, policy) {
				continue
			}
			planned = append(planned, plannedDemotion{
				recIdx:  memOI,
				survIdx: survOI,
				reason:  sweepMatchReason(&open[memOI], &open[survOI], memRec.Key, survRec.Key),
			})
		}
	}
	if len(planned) == 0 {
		return ExactIdentitySweepReport{}, nil
	}
	if err := ctx.Err(); err != nil {
		return ExactIdentitySweepReport{}, err
	}

	// Build dupChildren only now that we know we have demotions to write.
	dupIdx := buildDupChildrenIndex(all)
	demoteEvs := make([]ledger.Event, 0, len(planned))
	var reparentEvs []ledger.Event
	reparentSeen := make(map[posting.Key]bool)

	for _, d := range planned {
		rec := all[open[d.recIdx].allIdx]
		surv := all[open[d.survIdx].allIdx]
		ann := map[string]string{DuplicateOfKey: string(surv.Key)}
		if rec.Status == posting.Digested {
			ann[DuplicateFromKey] = string(rec.Status)
		}
		reason := "exact-identity sweep: duplicate of " + string(surv.Key)
		if d.reason != "" {
			reason += " (" + d.reason + ")"
		}
		demoteEvs = append(demoteEvs, ledger.Event{
			V:           ledger.SchemaVersion,
			At:          now,
			Key:         rec.Key,
			Status:      posting.Duplicate,
			Annotations: ann,
			Reason:      reason,
		})
		reparentEvs = append(reparentEvs, reparentEvents(led, dupIdx, rec.Key, surv.Key, now, reparentSeen)...)
	}

	demotedCount := len(demoteEvs)
	evs := make([]ledger.Event, 0, demotedCount+len(reparentEvs))
	evs = append(evs, demoteEvs...)
	evs = append(evs, reparentEvs...)

	var rep ExactIdentitySweepReport
	var fnErr error
	err := ledger.InGroup(ctx, led, func(g ledger.Ledger) error {
		n, err := appendBatched(ctx, g, evs)
		rep.Written = n
		rep.Demoted = min(n, demotedCount)
		rep.Reparented = max(0, n-demotedCount)
		fnErr = err
		return err
	})
	if err != nil && err != fnErr {
		return ExactIdentitySweepReport{}, err
	}
	return rep, err
}

// disjointOtherATS reports whether the other ATS-keyed members of a and b
// (excluding self) are both non-empty and share no element.
func disjointOtherATS(self int, a, b []int, open []sweepOpen) bool {
	hasA, hasB := false, false
	for _, x := range a {
		if x == self || open[x].weak {
			continue
		}
		hasA = true
		for _, y := range b {
			if y == self || open[y].weak {
				continue
			}
			hasB = true
			if x == y {
				return false
			}
		}
	}
	if !hasA {
		return false
	}
	if !hasB {
		for _, y := range b {
			if y != self && !open[y].weak {
				hasB = true
				break
			}
		}
	}
	return hasA && hasB
}

func sharesOpenIdentity(a, b *sweepOpen) bool {
	for _, u := range a.urls {
		if slices.Contains(b.urls, u) {
			return true
		}
	}
	return len(a.reqs) > 0 && len(b.reqs) > 0 && sharesRequisition(a.reqs, b.reqs)
}

func weakRank(weak bool) int8 {
	if weak {
		return 1
	}
	return 0
}

// sweepRanksBefore reports whether cand outranks best as the canonical survivor:
// survivorPolicy.identityTier first, then ATS-keyed before weakly keyed, then
// earliest FirstSeen, then deterministic key tie-break.
func sweepRanksBefore(cand, best ledger.Record, candWeak, bestWeak bool, policy survivorPolicy) bool {
	candTier := policy.identityTier(cand.Key, cand.Status, cand.Posting.SourceHost, best.Key)
	bestTier := policy.identityTier(best.Key, best.Status, best.Posting.SourceHost, cand.Key)
	return cmp.Or(
		cmp.Compare(candTier, bestTier),
		cmp.Compare(weakRank(candWeak), weakRank(bestWeak)),
		cand.FirstSeen.Compare(best.FirstSeen),
		cmp.Compare(cand.Key, best.Key),
	) < 0
}

// canSweepDemote reports whether rec may be demoted to Duplicate of surv by the
// exact-identity convergence sweep.
func canSweepDemote(rec, surv ledger.Record, policy survivorPolicy) bool {
	if rec.Key == surv.Key || closed(rec.Status) {
		return false
	}
	if policy.isProtected(rec.Key) {
		return false
	}
	if policy.jobBoardRetainsSurvivor(rec.Key, rec.Status, rec.Posting.SourceHost, surv.Key) {
		return false
	}
	// Unworked Digested job-board records are left untouched for
	// AnnotateNearDuplicates handoff.
	if rec.Status == posting.Digested && tierOfPosting(rec.Key, rec.Posting.SourceHost) == tierJobBoard {
		return false
	}
	// Never demote a Digested record onto a non-Digested survivor: triage could
	// later drop that survivor and hide a posting the user already saw.
	if rec.Status == posting.Digested && surv.Status != posting.Digested {
		return false
	}
	// Fail closed on owner work for Digested employer records as well.
	if rec.Status == posting.Digested && policy.WorkedOn != nil && policy.WorkedOn(rec.Key, surv.Key) {
		return false
	}
	return true
}

func sweepMatchReason(rec, surv *sweepOpen, recKey, survKey posting.Key) string {
	for _, u := range rec.urls {
		if slices.Contains(surv.urls, u) {
			return "same url"
		}
	}
	if rec.tuple != "" && rec.tuple == surv.tuple && len(rec.reqs) > 0 && len(surv.reqs) > 0 && sharesRequisition(rec.reqs, surv.reqs) {
		if !rec.weak && !surv.weak && recKey.ATS() != survKey.ATS() {
			return "same role on another ats"
		}
		return "same requisition"
	}
	return "exact identity"
}

func buildDupChildrenIndex(all []ledger.Record) *ledgerIndex {
	dupChildren := make(map[posting.Key][]posting.Key)
	for i := range all {
		r := &all[i]
		if r.Status != posting.Duplicate {
			continue
		}
		if of := posting.Key(r.Annotations[DuplicateOfKey]); of != "" {
			dupChildren[of] = append(dupChildren[of], r.Key)
		}
	}
	return &ledgerIndex{dupChildren: dupChildren}
}
