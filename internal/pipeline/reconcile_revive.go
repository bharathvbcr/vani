package pipeline

import (
	"context"
	"strings"
	"time"

	"github.com/bharathvbcr/Vani/internal/ledger"
	"github.com/bharathvbcr/Vani/internal/posting"
)

// A Duplicate is hidden because its duplicate_of survivor stands in for it. If
// the survivor is later gone while the board still lists the duplicate, nothing
// stands in for it and the job would vanish from every view. This rule brings
// such a duplicate back. It is keyed on the duplicate_of annotation (Rule 7:
// an engine rule on an annotation), runs only for a record the board lists
// this run, and decides on the survivor's state as the ledger holds it now.
//
// Gone means missing from the ledger, Dead, a Duplicate with no duplicate_of
// target, or a cycle. A Dropped survivor is not gone: an engine rule rejected
// that job on its triage annotations, and its duplicate carries the same role
// and text, so reviving it would only triage and drop it again. The exception
// is a duplicate that remembers a status it was demoted from
// (DuplicateFromKey: a digested job-board posting the owner was already shown):
// its survivor's drop would hide a posting the owner has seen, so a Dropped
// survivor is gone for it too, and it comes back to what it was; the exclusions
// then judge it on its own fields. A survivor that is itself a Duplicate is
// followed across duplicate_of links until a non-Duplicate root, a missing
// record, a dangling Duplicate, or a cycle is reached.

// dupAnnPrefix prefixes the near-duplicate annotations (dup.method, dup.score,
// dup.candidate_of, ...), which describe the survivor the duplicate was matched to.
const dupAnnPrefix = "dup."

// DuplicateFromKey holds the status a posting had when the near-duplicate
// stage demoted it from a status other than Live (a digested job-board
// posting), so that a revive with unchanged text restores it, as DiedFromKey
// does for a posting absence killed: a digested posting is not triaged or
// digested twice. A record without it is revived Live.
const DuplicateFromKey = "duplicate_from"

// survivorGone reports whether the survivor chain starting at of (from record
// start) no longer stands in for it, and when gone returns the set of keys in
// that dead chain (including start). A chain is followed across Duplicate links
// until it reaches a non-Duplicate record, a missing record, a Duplicate with
// no duplicate_of target, or a cycle. shown says the duplicate remembers a
// status it was demoted from (rememberedStatus): a Dropped root is gone for it.
func survivorGone(l ledger.Ledger, start, of posting.Key, shown bool) (gone bool, chain map[posting.Key]bool) {
	if of == "" || of == start {
		return true, map[posting.Key]bool{start: true}
	}
	r, ok := l.Get(of)
	if !ok || r.Status == posting.Dead || shown && r.Status == posting.Dropped {
		return true, map[posting.Key]bool{start: true, of: true}
	}
	if r.Status != posting.Duplicate {
		return false, nil
	}
	chain = map[posting.Key]bool{start: true, of: true}
	cur := posting.Key(r.Annotations[DuplicateOfKey])
	for {
		if cur == "" || chain[cur] {
			return true, chain
		}
		chain[cur] = true
		r, ok := l.Get(cur)
		if !ok || r.Status == posting.Dead || shown && r.Status == posting.Dropped {
			return true, chain
		}
		if r.Status != posting.Duplicate {
			return false, nil
		}
		cur = posting.Key(r.Annotations[DuplicateOfKey])
	}
}

// rememberedStatus is the status rec was demoted from (DuplicateFromKey) when
// it is one a revive may restore: a valid status that is not closed. ok is
// false for a record that remembers none.
func rememberedStatus(rec ledger.Record) (posting.Status, bool) {
	from, has := rec.Annotations[DuplicateFromKey]
	if fs := posting.Status(from); has && fs.Valid() && !closed(fs) {
		return fs, true
	}
	return "", false
}

// reparentEvent updates a Duplicate record to point directly at root instead of
// via. Omitted annotations (including duplicate_from and existing dup.* audit
// annotations) are preserved by ledger folding.
func reparentEvent(now time.Time, child, root, via posting.Key) ledger.Event {
	return ledger.Event{
		V:           ledger.SchemaVersion,
		At:          now,
		Key:         child,
		Status:      posting.Duplicate,
		Annotations: map[string]string{DuplicateOfKey: string(root)},
		Reason:      "reparented duplicate of " + string(root) + " (via " + string(via) + ")",
	}
}

// recordDupChildren adds every Duplicate event's (duplicate_of -> key) edge to
// localDupChildren so reparentEvents sees duplicate links written earlier in
// the same listing without mutating ledgerIndex mid-board.
func recordDupChildren(localDupChildren map[posting.Key][]posting.Key, evs []ledger.Event) {
	if localDupChildren == nil {
		return
	}
	for _, ev := range evs {
		if ev.Status != posting.Duplicate {
			continue
		}
		if of := posting.Key(ev.Annotations[DuplicateOfKey]); of != "" {
			localDupChildren[of] = append(localDupChildren[of], ev.Key)
		}
	}
}

// reparentEvents returns reparenting events for every existing Duplicate
// descendant of demoted (transitively via idx.dupChildren and board-local
// duplicate links written earlier in the same listing) so each points directly
// at root. seen prevents duplicate events and guards against cycles.
func reparentEvents(l ledger.Ledger, idx *ledgerIndex, localDupChildren map[posting.Key][]posting.Key, demoted, root posting.Key, now time.Time, seen map[posting.Key]bool) []ledger.Event {
	var hasIdx, hasLocal bool
	if idx != nil {
		hasIdx = len(idx.dupChildren[demoted]) > 0
	}
	if localDupChildren != nil {
		hasLocal = len(localDupChildren[demoted]) > 0
	}
	if !hasIdx && !hasLocal {
		return nil
	}
	if seen == nil {
		seen = map[posting.Key]bool{}
	}
	seen[demoted] = true
	seen[root] = true
	var evs []ledger.Event
	queue := []posting.Key{demoted}
	for len(queue) > 0 {
		parent := queue[0]
		queue = queue[1:]
		visit := func(children []posting.Key) {
			for _, child := range children {
				if seen[child] {
					continue
				}
				r, ok := l.Get(child)
				if !ok || r.Status != posting.Duplicate || posting.Key(r.Annotations[DuplicateOfKey]) != parent {
					continue
				}
				seen[child] = true
				evs = append(evs, reparentEvent(now, child, root, parent))
				queue = append(queue, child)
			}
		}
		if idx != nil {
			visit(idx.dupChildren[parent])
		}
		if localDupChildren != nil {
			visit(localDupChildren[parent])
		}
	}
	return evs
}

// reviveDuplicate takes the listed duplicate rec back when its survivor is
// gone, and reports whether it did. p is the listing's current version. The
// record goes Live with its duplicate annotations cleared, so the pipeline
// triages it, or back to the status DuplicateFromKey remembers when its text
// is unchanged or the edit is kept (reviveEvent); if another live record is
// provably the same job (twinOf, ranked at the record's own first sighting, or
// an earlier live-bound same-board posting sharing its identityURL) it instead
// becomes that record's duplicate in the same event, unless the user marked it
// (protected) or rec carries a remembered status and the twin is not yet
// Digested (so triage cannot later drop the twin and hide a shown copy).
// A record that comes back open, Live or restored to the status it remembers,
// then does what a newly written one does (markTwins): it stands for the role
// again, so the open records it outranks become its duplicates in this run.
// marked counts those.
func reviveDuplicate(ctx context.Context, l ledger.Ledger, rec ledger.Record, p posting.Posting, hash string, now time.Time, full bool, idx *ledgerIndex, twinned map[posting.Key]bool, batchURL map[string]batchURLClaim, localDupChildren map[posting.Key][]posting.Key, policy survivorPolicy) (revived bool, marked int, err error) {
	of := posting.Key(rec.Annotations[DuplicateOfKey])
	_, shown := rememberedStatus(rec)
	gone, chain := survivorGone(l, rec.Key, of, shown)
	if !gone {
		return false, 0, nil
	}
	var twin posting.Key
	var why string
	if !policy.isProtected(rec.Key) {
		k, w, ok := twinOf(p, rec.FirstSeen, idx, policy)
		if !ok {
			if bk, found := batchURLTwin(p, batchURL); found {
				k, w, ok = bk, "same url", true
			}
		}
		if ok && k != of && !chain[k] {
			if r, found := l.Get(k); found && !closed(r.Status) && (!shown || r.Status == posting.Digested) {
				twin, why = k, w
			}
		}
	}
	ev := reviveEvent(rec, p, hash, now, twin, why)
	clearLegacyScrapeSeenAt(&ev, rec)
	if twin != "" {
		if reparents := reparentEvents(l, idx, localDupChildren, rec.Key, twin, now, nil); len(reparents) > 0 {
			evs := make([]ledger.Event, 0, 1+len(reparents))
			evs = append(evs, ev)
			evs = append(evs, reparents...)
			n, err := appendBatched(ctx, l, evs)
			recordDupChildren(localDupChildren, evs[:n])
			if err != nil {
				return false, 0, err
			}
			return true, 0, nil
		}
	}
	if err := l.Append(ctx, ev); err != nil {
		return false, 0, err
	}
	if twin != "" {
		recordDupChildren(localDupChildren, []ledger.Event{ev})
		return true, 0, nil
	}
	recordBatchURL(batchURL, p)
	marked, err = markTwins(ctx, l, p, rec.FirstSeen, now, idx, twinned, localDupChildren, policy)
	return true, marked, err
}

// reviveEvent is the event that takes rec back from its gone survivor: Live,
// or a duplicate of twin when one is given. It carries the listed posting and
// clears every duplicate annotation the record holds. A record that remembers
// a status it was demoted from (rememberedStatus) goes back to that status
// instead of Live when its text is unchanged, or changed by an edit
// keepAcrossEdit keeps (as reconcile's keptEvent keeps an ordinary record's
// status); an edit that is not kept, or no usable memory, is Live. The memory
// is cleared on a revive (or when invalid) and kept on a retarget to twin
// while the text stands (unchanged or kept): it is still a duplicate, of a
// record that stands for the same text. On a retarget with an unkept text
// edit, a usable memory is downgraded to Live instead of cleared, so if the
// replacement twin is later dropped the copy still revives as Live for triage
// to judge the new text.
func reviveEvent(rec ledger.Record, p posting.Posting, hash string, now time.Time, twin posting.Key, why string) ledger.Event {
	ann := map[string]string{DescHashKey: hash, DuplicateOfKey: ""}
	_, changed, _ := textChange(rec, hash, p)
	stands := !changed // the text the record was triaged and shown on still holds
	if changed {
		if score, keep := keepAcrossEdit(rec, p); keep {
			stands = true
			for k, v := range keptAnnotations(rec, score) {
				ann[k] = v
			}
		} else {
			for k, v := range staleAnnotations(rec.Annotations) {
				ann[k] = v
			}
		}
	}
	for k := range rec.Annotations {
		if strings.HasPrefix(k, dupAnnPrefix) {
			ann[k] = ""
		}
	}
	st := posting.Live
	fs, validMemory := rememberedStatus(rec)
	if validMemory && stands {
		st = fs
	}
	if _, remembers := rec.Annotations[DuplicateFromKey]; remembers {
		switch {
		case twin == "" || !validMemory:
			ann[DuplicateFromKey] = ""
		case !stands:
			ann[DuplicateFromKey] = string(posting.Live)
		}
	}
	e := ledger.Event{V: ledger.SchemaVersion, At: now, SeenAt: now, Key: rec.Key, Status: st, Posting: &p, Annotations: ann}
	gone := rec.Annotations[DuplicateOfKey]
	if gone != "" {
		e.Reason = "survivor " + gone + " gone: revived"
	} else {
		e.Reason = "survivor gone: revived"
	}
	if st != posting.Live {
		e.Reason += " as " + string(st)
	}
	if twin != "" {
		e.Status = posting.Duplicate
		ann[DuplicateOfKey] = string(twin)
		if gone != "" {
			e.Reason = "survivor " + gone + " gone: duplicate of " + string(twin)
		} else {
			e.Reason = "survivor gone: duplicate of " + string(twin)
		}
		if why != "" {
			e.Reason += " (" + why + ")"
		}
	}
	return e
}
