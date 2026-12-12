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
// Gone means missing from the ledger or Dead. A Dropped survivor is not gone:
// an engine rule rejected that job on its triage annotations, and its duplicate
// carries the same role and text, so reviving it would only triage and drop it
// again. The exception is a duplicate that remembers a status it was demoted
// from (DuplicateFromKey: a digested job-board posting the owner was already
// shown): its survivor's drop would hide a posting the owner has seen, so a
// Dropped survivor is gone for it too, and it comes back to what it was; the
// exclusions then judge it on its own fields. A survivor that is itself a
// Duplicate is not followed (a chain is revived link by link, as each link is
// listed).

// dupAnnPrefix prefixes the near-duplicate annotations (dup.method, dup.score,
// dup.candidate_of, ...), which describe the survivor the duplicate was matched to.
const dupAnnPrefix = "dup."

// DuplicateFromKey holds the status a posting had when the near-duplicate
// stage demoted it from a status other than Live (a digested job-board
// posting), so that a revive with unchanged text restores it, as DiedFromKey
// does for a posting absence killed: a digested posting is not triaged or
// digested twice. A record without it is revived Live.
const DuplicateFromKey = "duplicate_from"

// survivorGone reports whether the record a duplicate points at no longer
// stands in for it. shown says the duplicate remembers a status it was
// demoted from (rememberedStatus): a Dropped survivor is gone for it.
func survivorGone(l ledger.Ledger, k posting.Key, shown bool) bool {
	r, ok := l.Get(k)
	return !ok || r.Status == posting.Dead || shown && r.Status == posting.Dropped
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

// reviveDuplicate takes the listed duplicate rec back when its survivor is
// gone, and reports whether it did. p is the listing's current version. The
// record goes Live with its duplicate annotations cleared, so the pipeline
// triages it, or back to the status DuplicateFromKey remembers when its text
// is unchanged or the edit is kept (reviveEvent); if another live record is
// provably the same job (twinOf, ranked at the record's own first sighting) it
// instead becomes that record's duplicate in the same event, unless the user
// marked it (protected). A record that comes back open, Live or restored to
// the status it remembers, then does what a newly written one does
// (markTwins): it stands for the role again, so the open records it outranks
// become its duplicates in this run. marked counts those.
func reviveDuplicate(ctx context.Context, l ledger.Ledger, rec ledger.Record, p posting.Posting, hash string, now time.Time, idx *ledgerIndex, twinned map[posting.Key]bool, protected func(posting.Key) bool) (revived bool, marked int, err error) {
	of := posting.Key(rec.Annotations[DuplicateOfKey])
	_, shown := rememberedStatus(rec)
	if of == "" || !survivorGone(l, of, shown) {
		return false, 0, nil
	}
	var twin posting.Key
	var why string
	if protected == nil || !protected(rec.Key) {
		if k, w, ok := twinOf(p, rec.FirstSeen, idx, protected); ok && k != of {
			if r, found := l.Get(k); found && !closed(r.Status) {
				twin, why = k, w
			}
		}
	}
	if err := l.Append(ctx, reviveEvent(rec, p, hash, now, twin, why)); err != nil {
		return false, 0, err
	}
	if twin != "" {
		return true, 0, nil
	}
	marked, err = markTwins(ctx, l, p, rec.FirstSeen, now, idx, twinned, protected)
	return true, marked, err
}

// reviveEvent is the event that takes rec back from its gone survivor: Live,
// or a duplicate of twin when one is given. It carries the listed posting and
// clears every duplicate annotation the record holds. A record that remembers
// a status it was demoted from (rememberedStatus) goes back to that status
// instead of Live when its text is unchanged, or changed by an edit
// keepAcrossEdit keeps (as reconcile's keptEvent keeps an ordinary record's
// status); an edit that is not kept, or no usable memory, is Live. The memory
// is cleared on a revive and kept on a retarget to twin while the text stands
// (unchanged or kept): it is still a duplicate, of a record that stands for
// the same text.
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
	if fs, ok := rememberedStatus(rec); ok && stands {
		st = fs
	}
	if _, remembers := rec.Annotations[DuplicateFromKey]; remembers && (twin == "" || !stands) {
		ann[DuplicateFromKey] = ""
	}
	e := ledger.Event{V: ledger.SchemaVersion, At: now, Key: rec.Key, Status: st, Posting: &p, Annotations: ann}
	gone := rec.Annotations[DuplicateOfKey]
	e.Reason = "survivor " + gone + " gone: revived"
	if st != posting.Live {
		e.Reason += " as " + string(st)
	}
	if twin != "" {
		e.Status = posting.Duplicate
		ann[DuplicateOfKey] = string(twin)
		e.Reason = "survivor " + gone + " gone: duplicate of " + string(twin)
		if why != "" {
			e.Reason += " (" + why + ")"
		}
	}
	return e
}
