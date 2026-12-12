package pipeline

import (
	"context"
	"strings"
	"time"

	"github.com/bharathvbcr/Vani/internal/ledger"
	"github.com/bharathvbcr/Vani/internal/posting"
)

// maxWrongWayChainHops bounds how many Duplicate links wrongWayJobBoardSurvivor
// follows when checking whether a closed employer posting is hidden behind an
// open job-board survivor.
const maxWrongWayChainHops = 16

// wrongWayJobBoardSurvivor reports whether a closed Duplicate employer posting
// (empKey) whose duplicate_of is `of` is hidden behind an open, undigested,
// unprotected job-board survivor.
//
// It follows duplicate_of chains only while each link is a Duplicate in
// tierJobBoard, stopping at the first open tierJobBoard record or at anything
// missing, Dead, Dropped, cyclic, or in tierEmployer (false). When it reaches
// an open job-board survivor, it returns false if that survivor is terminal
// (Digested), Protected, or WorkedOn without successful CarryOver, matching
// the survivor boundary in identityTier so settled or worked-on job-board
// copies do not end up alongside reopened employer duplicates.
func wrongWayJobBoardSurvivor(led ledger.Ledger, empKey, of posting.Key, opt NearDupOptions) bool {
	if of == "" || tierOf(of) != tierJobBoard {
		return false
	}
	var visited map[posting.Key]bool
	cur := of
	for range maxWrongWayChainHops {
		surv, ok := led.Get(cur)
		if !ok {
			return false
		}
		if !closed(surv.Status) {
			if tierOf(surv.Key) != tierJobBoard || surv.Status.Terminal() {
				return false
			}
			if opt.Protected != nil && opt.Protected(surv.Key) {
				return false
			}
			if opt.WorkedOn != nil && opt.WorkedOn(surv.Key, empKey) {
				if opt.CarryOver == nil || !opt.CarryOver(surv.Key, empKey) {
					return false
				}
			}
			return true
		}
		if surv.Status != posting.Duplicate || tierOf(surv.Key) != tierJobBoard {
			return false
		}
		next := posting.Key(surv.Annotations[DuplicateOfKey])
		if next == "" || tierOf(next) != tierJobBoard {
			return false
		}
		if visited == nil {
			visited = map[posting.Key]bool{cur: true}
		}
		if visited[next] {
			return false
		}
		visited[next] = true
		cur = next
	}
	return false
}

// wrongWayRepairEvent builds the ledger event that reopens a wrong-way folded
// employer posting. It clears duplicate_of, all dup.* annotations, and
// duplicate_from, and restores a valid remembered non-closed status (when
// present) or Live.
func wrongWayRepairEvent(rec ledger.Record, of posting.Key, now time.Time) ledger.Event {
	ann := map[string]string{DuplicateOfKey: ""}
	for k := range rec.Annotations {
		if strings.HasPrefix(k, dupAnnPrefix) {
			ann[k] = ""
		}
	}
	st := posting.Live
	if fs, ok := rememberedStatus(rec); ok {
		st = fs
	}
	if _, has := rec.Annotations[DuplicateFromKey]; has {
		ann[DuplicateFromKey] = ""
	}
	reason := "wrong-way fold onto job board " + string(of) + ": reopened"
	if st != posting.Live {
		reason += " as " + string(st)
	}
	return ledger.Event{
		V:           ledger.SchemaVersion,
		At:          now,
		Key:         rec.Key,
		Status:      st,
		Annotations: ann,
		Reason:      reason,
	}
}

// repairWrongWayFolds finds closed Duplicate employer postings whose
// duplicate_of points to an open, undigested, unprotected job-board survivor,
// appends reopen events to led, and returns the updated records keyed by
// posting.Key so the caller can index them in the same NearDupStage run.
//
// When no wrong-way fold exists, it allocates nothing and writes zero events.
func repairWrongWayFolds(ctx context.Context, led ledger.Ledger, all []ledger.Record, now time.Time, opt NearDupOptions) (map[posting.Key]ledger.Record, int, error) {
	if err := ctx.Err(); err != nil {
		return nil, 0, err
	}
	var evs []ledger.Event
	var seen map[posting.Key]bool
	for _, r := range all {
		if r.Status != posting.Duplicate || tierOf(r.Key) != tierEmployer {
			continue
		}
		if seen[r.Key] {
			continue
		}
		of := posting.Key(r.Annotations[DuplicateOfKey])
		if !wrongWayJobBoardSurvivor(led, r.Key, of, opt) {
			continue
		}
		if seen == nil {
			seen = map[posting.Key]bool{}
		}
		seen[r.Key] = true
		evs = append(evs, wrongWayRepairEvent(r, of, now))
	}
	if len(evs) == 0 {
		return nil, 0, nil
	}
	n, err := appendBatched(ctx, led, evs)
	if err != nil {
		return nil, n, err
	}
	repaired := make(map[posting.Key]ledger.Record, len(evs))
	for _, ev := range evs {
		if rec, ok := led.Get(ev.Key); ok {
			repaired[ev.Key] = rec
		}
	}
	return repaired, n, nil
}
