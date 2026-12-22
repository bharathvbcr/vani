package pipeline

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/bharathvbcr/Vani/internal/ledger"
	"github.com/bharathvbcr/Vani/internal/posting"
	"github.com/bharathvbcr/decide"
)

// ReasonShadowBackfilled is the reason of the event RecordShadows writes.
const ReasonShadowBackfilled = "shadow_backfilled"

// ReasonShadowSampled is the reason of the event RecordAsyncShadow writes.
const ReasonShadowSampled = "shadow_sampled"

// ShadowPending reports whether slot of a triaged record is still waiting for a
// reading from the shadow tier named backend: it holds no shadow reading, holds
// an outage reading of that tier ("unavailable": the tier was asked while it
// could not answer, as when the daily cap ran out mid-triage), or — when model
// is non-empty — holds a reading of that tier recorded under a different or
// missing triage.<slot>.shadow_model. A reading of another shadow backend is
// never pending.
func ShadowPending(ann map[string]string, slot, backend, model string) bool {
	pre := ledger.AnnTriagePrefix + slot
	reading := strings.TrimSpace(ann[pre+ledger.AnnTriageSuffixShadowReading])
	if reading == "" {
		return true
	}
	if strings.TrimSpace(ann[pre+ledger.AnnTriageSuffixShadowBackend]) != backend {
		return false
	}
	if reading == string(decide.Unavailable) {
		return true
	}
	if wantModel := strings.TrimSpace(model); wantModel != "" {
		return strings.TrimSpace(ann[pre+ledger.AnnTriageSuffixShadowModel]) != wantModel
	}
	return false
}

// clearStaleShadowKeys writes empty values into dst for any existing shadow
// annotation keys on pre so ledger event replay forgets stale keys (such as
// .disagree or .shadow) when a shadow reading is replaced.
func clearStaleShadowKeys(dst, existing map[string]string, pre string) {
	for _, suf := range []string{
		ledger.AnnTriageSuffixShadow,
		ledger.AnnTriageSuffixShadowReading,
		ledger.AnnTriageSuffixShadowBackend,
		ledger.AnnTriageSuffixShadowModel,
		ledger.AnnTriageSuffixShadowMode,
		ledger.AnnTriageSuffixDisagree,
	} {
		k := pre + suf
		if _, ok := existing[k]; ok {
			dst[k] = ""
		}
	}
}

// RecordShadows records the escalation tier's readings of slots of an already
// triaged posting, beside the primary's, with exactly the annotations a triage
// writes for them (shadowAnnotations). It is the backfill's one write path.
//
// asked maps each slot to the value of the primary's reading the escalation was
// asked about; shadows holds the tier's readings by slot. It writes one event that
// keeps the record's status (Rule 7: a reading only annotates, nothing here drops
// or reopens a posting), so the record's primary reading, p and status are never
// touched, and returns how many slots it recorded.
//
// A slot is skipped, not recorded, when
//   - its reading is an outage (Unavailable, NotAsked): it was not read, and a
//     later run asks again. Recording it would make a budget refusal permanent.
//   - the record's primary reading is no longer the asked one (the posting was
//     triaged again meanwhile) or is no longer an answer.
//   - the record already holds a reading for it from a shadow, or one of the tier
//     named backend other than an outage (ShadowPending), so a repeated run
//     writes nothing.
//
// Only a record that is Triaged, Unsure, Scored, Explained or Digested is written:
// a closed posting's last event day is what the digest footer counts. A record
// that is gone or in another status is an error. The write is bounded by ctx.
//
// read is the posting the tier was asked about (its key is the record's). The
// event binds the readings to its raw text under the shadow's own keys
// (triage.shadow_desc_sha256 and the title and location beside it), never the
// primary's: the tier may have read a later version than the primary triage.
func (r *Runner) RecordShadows(ctx context.Context, read posting.Posting, backend string, asked map[string]string, shadows map[string]decide.SlotReading) (int, error) {
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	key := read.Key
	rec, ok := r.Ledger.Get(key)
	if !ok {
		return 0, fmt.Errorf("pipeline: unknown key %q", key)
	}
	switch rec.Status {
	case posting.Triaged, posting.Unsure, posting.Scored, posting.Explained, posting.Digested:
	default:
		return 0, fmt.Errorf("pipeline: %s is %s; a shadow reading is recorded on a kept posting only", key, rec.Status)
	}
	slots := make([]string, 0, len(asked))
	for s := range asked {
		slots = append(slots, s)
	}
	slices.Sort(slots)
	ann := map[string]string{}
	n := 0
	for _, slot := range slots {
		sh, ok := shadows[slot]
		if !ok || outageReading(sh.Reading) {
			continue
		}
		pre := ledger.AnnTriagePrefix + slot
		if !ShadowPending(rec.Annotations, slot, backend, slotModel(sh)) {
			continue
		}
		if rec.Annotations[pre+ledger.AnnTriageSuffixReading] != string(decide.Answered) || rec.Annotations[pre] != asked[slot] {
			continue
		}
		clearStaleShadowKeys(ann, rec.Annotations, pre)
		maps.Copy(ann, shadowAnnotations(slot, true, asked[slot], sh))
		n++
	}
	if n == 0 {
		return 0, nil
	}
	bindText(ann, read, ledger.AnnTriageShadowDescSHA256, ledger.AnnTriageShadowTitleSHA256, ledger.AnnTriageShadowLocationSHA256)
	if err := r.emit(ctx, key, rec.Status, ReasonShadowBackfilled, ann); err != nil {
		return 0, err
	}
	return n, nil
}

// RecordAsyncShadow records an asynchronous uniform shadow sample's readings
// onto an already-triaged posting (including Dropped postings) without altering
// the posting's status or primary annotations. Unlike RecordShadows (escalation
// backfill), Unavailable readings are recorded so eval coverage counts stay
// honest. Closed, Live, or Duplicate records are skipped safely.
func (r *Runner) RecordAsyncShadow(ctx context.Context, read posting.Posting, backend string, primary decide.Answer, shadows map[string]decide.SlotReading) (int, error) {
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	if r == nil || r.Ledger == nil {
		return 0, nil
	}
	key := read.Key
	rec, ok := r.Ledger.Get(key)
	if !ok {
		return 0, fmt.Errorf("pipeline: unknown key %q", key)
	}
	switch rec.Status {
	case posting.Triaged, posting.Unsure, posting.Scored, posting.Explained, posting.Digested, posting.Dropped:
	default:
		return 0, nil
	}
	slots := make([]string, 0, len(shadows))
	for s := range shadows {
		slots = append(slots, s)
	}
	slices.Sort(slots)
	ann := map[string]string{}
	n := 0
	for _, slot := range slots {
		sh := shadows[slot]
		if sh.Reading == decide.NotAsked {
			continue
		}
		pre := ledger.AnnTriagePrefix + slot
		if !ShadowPending(rec.Annotations, slot, backend, "") {
			continue
		}
		pr, hasPrimary := primary.Slots[slot]
		if !hasPrimary {
			continue
		}
		primaryAnswered := pr.Reading == decide.Answered
		if primaryAnswered {
			if rec.Annotations[pre+ledger.AnnTriageSuffixReading] != string(decide.Answered) || rec.Annotations[pre] != pr.Value {
				continue
			}
		} else {
			if rec.Annotations[pre+ledger.AnnTriageSuffixReading] != string(pr.Reading) {
				continue
			}
		}
		maps.Copy(ann, shadowAnnotations(slot, primaryAnswered, pr.Value, sh))
		n++
	}
	if n == 0 {
		return 0, nil
	}
	bindText(ann, read, ledger.AnnTriageShadowDescSHA256, ledger.AnnTriageShadowTitleSHA256, ledger.AnnTriageShadowLocationSHA256)
	if err := r.emit(ctx, key, rec.Status, ReasonShadowSampled, ann); err != nil {
		return 0, err
	}
	return n, nil
}
