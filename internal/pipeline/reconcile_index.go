package pipeline

import (
	"cmp"
	"context"
	"slices"
	"strings"
	"time"

	"github.com/bharathvbcr/Vani/internal/ledger"
	"github.com/bharathvbcr/Vani/internal/posting"
)

// recInfo is what reconcile needs from a record: no posting text.
type recInfo struct {
	status posting.Status
	tuple  posting.Key // FallbackKey(company, title, location); "" when it has none
	weak   bool
	// firstSeen ranks records of one tuple (twinOf's cross-ATS survivor).
	firstSeen time.Time
	// urls are the identity links the record is indexed under (urlKeys). They
	// are kept here, not recomputed from the record, so remove deletes exactly
	// what add inserted.
	urls []string
	// last is the record's last event time (clockEvidence).
	last time.Time
	// reqs are the record's classified requisition ids (classifyRequisitions):
	// what a record under another ATS must share or not conflict with to be
	// the same job.
	reqs classifiedRequisitions
	// board is the canonical job-board name (boardOfPosting); "" for employer
	// records.
	board string
	// dupOf is the survivor key when status is Duplicate, else "".
	dupOf posting.Key
	// sourceHost is Posting.SourceHost for scraped Page postings.
	sourceHost string
	// countries are the canonical countries named by the posting's location
	// (postingCountries).
	countries []string
}

// deferredSlice records the pre-refresh sorted-slice state for a key whose
// lookup maps have already been updated live during a board listing, so
// ledgerIndex.refresh can still apply one O(N + M log M) pass to keys and
// events between boards without losing the pre-board timestamp.
type deferredSlice struct {
	isNew   bool      // true when the key was absent from keys before this board
	oldLast time.Time // pre-board LastEvent present in events (zero when none)
}

// ledgerIndex indexes the ledger for reconcile: every key in order, sorted
// event timestamps for clockEvidence, and lookup maps for deduplication and
// reparenting. It is built from one l.All() and kept current across boards:
// lookup maps (info, ats, weak, byURL, dupChildren) update immediately after
// each successful write via touching, while the sorted keys and events slices
// update in one batched O(N + M log M) refresh between boards.
type ledgerIndex struct {
	keys []posting.Key // sorted, as l.All() returns them
	info map[posting.Key]recInfo
	ats  map[posting.Key][]posting.Key // tuple -> ATS-keyed records, any status, sorted
	weak map[posting.Key][]posting.Key // tuple -> weakly keyed records not yet terminal, sorted
	// byURL: identity link (identityURL) -> records of any status carrying it, sorted.
	byURL map[string][]posting.Key
	// dupChildren: survivor key -> Duplicate records whose duplicate_of names it, sorted.
	dupChildren map[posting.Key][]posting.Key
	// pending holds keys whose lookup maps were updated live since the last
	// refresh and whose keys/events slice changes are deferred until refresh.
	pending map[posting.Key]deferredSlice
	// touched holds keys marked for refresh without a prior live map update.
	touched map[posting.Key]bool
	// events is every record's last event time (zero ones left out), sorted:
	// the history a clock is judged against (clockEvidence). Kept current like
	// the rest, so the index equals a fresh scan; this run's own writes are
	// stamped now and never read as ahead of it.
	events []time.Time
}

func infoOf(r ledger.Record) recInfo {
	_, board := boardOfPosting(r.Key, r.Posting.SourceHost)
	in := recInfo{status: r.Status, weak: weakKey(r.Key), firstSeen: r.FirstSeen, urls: urlKeys(r.Posting), last: r.LastEvent, reqs: classifyRequisitions(r.Key, r.Posting), board: board, sourceHost: r.Posting.SourceHost, countries: postingCountries(r.Posting)}
	if r.Status == posting.Duplicate {
		in.dupOf = posting.Key(r.Annotations[DuplicateOfKey])
	}
	if r.Posting.Company != "" && r.Posting.Title != "" {
		if fk, err := posting.FallbackKey(r.Posting.Company, r.Posting.Title, r.Posting.Location); err == nil {
			in.tuple = fk
		}
	}
	return in
}

func buildIndex(l ledger.Ledger) *ledgerIndex {
	all := l.All()
	x := &ledgerIndex{
		keys: make([]posting.Key, 0, len(all)), info: make(map[posting.Key]recInfo, len(all)),
		ats: map[posting.Key][]posting.Key{}, weak: map[posting.Key][]posting.Key{}, byURL: map[string][]posting.Key{},
		dupChildren: map[posting.Key][]posting.Key{}, pending: map[posting.Key]deferredSlice{}, touched: map[posting.Key]bool{},
	}
	for _, r := range all { // sorted by key, so each tuple list is built sorted
		x.keys = append(x.keys, r.Key)
		x.add(r.Key, infoOf(r))
		if !r.LastEvent.IsZero() {
			x.events = append(x.events, r.LastEvent)
		}
	}
	slices.SortFunc(x.events, time.Time.Compare)
	return x
}

func (x *ledgerIndex) add(k posting.Key, in recInfo) {
	x.info[k] = in
	for _, u := range in.urls {
		x.byURL[u] = insertSorted(x.byURL[u], k)
	}
	if in.dupOf != "" {
		x.dupChildren[in.dupOf] = insertSorted(x.dupChildren[in.dupOf], k)
	}
	if in.tuple == "" {
		return
	}
	switch {
	case !in.weak:
		x.ats[in.tuple] = insertSorted(x.ats[in.tuple], k)
	case !in.status.Terminal():
		x.weak[in.tuple] = insertSorted(x.weak[in.tuple], k)
	}
}

func (x *ledgerIndex) remove(k posting.Key) {
	in, ok := x.info[k]
	if !ok {
		return
	}
	for _, u := range in.urls {
		dropKey(x.byURL, u, k)
	}
	if in.dupOf != "" {
		dropKey(x.dupChildren, in.dupOf, k)
	}
	if in.tuple == "" {
		return
	}
	dropKey(x.ats, in.tuple, k)
	dropKey(x.weak, in.tuple, k)
}

// dropKey removes k from m[id], deleting the entry when it empties.
func dropKey[K comparable](m map[K][]posting.Key, id K, k posting.Key) {
	ks := m[id]
	if i, found := slices.BinarySearch(ks, k); found {
		ks = slices.Delete(ks, i, i+1)
		if len(ks) == 0 {
			delete(m, id)
		} else {
			m[id] = ks
		}
	}
}

// applyKey updates the lookup maps (info, byURL, ats, weak, dupChildren) for k
// from the ledger's folded record while deferring the sorted-slice updates for
// keys and events to refresh. On the first live update to k since the last
// refresh, it records whether k is new or what LastEvent timestamp currently
// sits in x.events so repeated intra-board writes to k never lose the pre-board
// slice state.
func (x *ledgerIndex) applyKey(l ledger.Ledger, k posting.Key) {
	r, ok := l.Get(k)
	if !ok {
		return // the write failed and the ledger never had it
	}
	old, had := x.info[k]
	if _, queued := x.pending[k]; !queued {
		if had {
			x.pending[k] = deferredSlice{oldLast: old.last}
		} else {
			x.pending[k] = deferredSlice{isNew: true}
		}
	}
	if had {
		x.remove(k)
	}
	x.add(k, infoOf(r))
}

// refresh flushes deferred sorted-slice updates (and any keys marked in
// touched without a prior live update) so the index again equals a fresh scan
// of the ledger. The keys and event times it adds and drops are applied to the
// sorted slices in one merge each, not one slices.Insert/Delete per key: a
// board that touches M of N records costs O(N + M log M) here, not O(M·N).
func (x *ledgerIndex) refresh(l ledger.Ledger) {
	for k := range x.touched {
		x.applyKey(l, k)
	}
	clear(x.touched)
	if len(x.pending) == 0 {
		return
	}
	var newKeys []posting.Key
	var dropEvents, addEvents []time.Time
	for k, d := range x.pending {
		if d.isNew {
			newKeys = append(newKeys, k)
		} else if !d.oldLast.IsZero() {
			dropEvents = append(dropEvents, d.oldLast)
		}
		if in, ok := x.info[k]; ok && !in.last.IsZero() {
			addEvents = append(addEvents, in.last)
		}
	}
	clear(x.pending)
	x.events = dropSorted(x.events, dropEvents, time.Time.Compare)
	x.events = mergeSorted(x.events, addEvents, time.Time.Compare)
	x.keys = mergeSorted(x.keys, newKeys, cmp.Compare[posting.Key])
}

// mergeSorted adds the elements of add (any order; sorted in place) to the
// sorted s, keeping it sorted; equal elements are all kept, each added one
// before the equal ones already there, as a binary-search insert puts it. It
// finds each position by binary search and shifts the runs between them with
// copy, so a few adds cost about one slices.Insert and many cost one pass.
func mergeSorted[T any](s, add []T, compare func(a, b T) int) []T {
	if len(add) == 0 {
		return s
	}
	slices.SortFunc(add, compare)
	i := len(s)
	s = slices.Grow(s, len(add))[:len(s)+len(add)]
	for j := len(add) - 1; j >= 0; j-- {
		pos, _ := slices.BinarySearchFunc(s[:i], add[j], compare)
		copy(s[pos+j+1:i+j+1], s[pos:i])
		s[pos+j] = add[j]
		i = pos
	}
	return s
}

// dropSorted removes from the sorted s one element equal to each element of
// drop (any order; sorted in place). An element of drop with no equal left in
// s is ignored, as a missing one is by a binary-search delete. Like
// mergeSorted it moves the kept runs with copy.
func dropSorted[T any](s, drop []T, compare func(a, b T) int) []T {
	if len(drop) == 0 {
		return s
	}
	slices.SortFunc(drop, compare)
	w, r := 0, 0
	for _, d := range drop {
		off, found := slices.BinarySearchFunc(s[r:], d, compare)
		if !found {
			continue
		}
		pos := r + off
		w += copy(s[w:], s[r:pos])
		r = pos + 1
	}
	w += copy(s[w:], s[r:])
	clear(s[w:])
	return s[:w]
}

// dupRoot follows duplicate_of hops from k while each target is Duplicate in
// the index, returning the non-Duplicate root key. ok is false on a cycle or
// a Duplicate with an empty duplicate_of.
func (x *ledgerIndex) dupRoot(k posting.Key) (posting.Key, bool) {
	visited := map[posting.Key]bool{}
	cur := k
	for cur != "" {
		if visited[cur] {
			return "", false
		}
		visited[cur] = true
		in, ok := x.info[cur]
		if !ok || in.status != posting.Duplicate {
			return cur, true
		}
		cur = in.dupOf
	}
	return "", false
}

// board returns the records under prefix with their status, in key order.
func (x *ledgerIndex) board(prefix string) []posting.Key {
	i, _ := slices.BinarySearch(x.keys, posting.Key(prefix))
	j := i
	for j < len(x.keys) && strings.HasPrefix(string(x.keys[j]), prefix) {
		j++
	}
	return x.keys[i:j]
}

func insertSorted(ks []posting.Key, k posting.Key) []posting.Key {
	i, found := slices.BinarySearch(ks, k)
	if found {
		return ks
	}
	return slices.Insert(ks, i, k)
}

// touching updates ledgerIndex lookup maps immediately after every successful
// write while queuing deferred sorted-slice updates for the next board refresh.
type touching struct {
	ledger.Ledger
	idx *ledgerIndex
}

func (t touching) Append(ctx context.Context, e ledger.Event) error {
	if err := t.Ledger.Append(ctx, e); err != nil {
		return err
	}
	t.idx.applyKey(t.Ledger, e.Key)
	return nil
}

// AppendBatch updates the index maps for every event in evs once the underlying
// batch succeeds, matching sequential Append calls. Embedding's promoted
// AppendBatch would skip the update and leave the index stale.
func (t touching) AppendBatch(ctx context.Context, evs []ledger.Event) error {
	if err := t.Ledger.AppendBatch(ctx, evs); err != nil {
		return err
	}
	for _, e := range evs {
		t.idx.applyKey(t.Ledger, e.Key)
	}
	return nil
}

// Reconciler reconciles the boards of one run against one ledger, indexing
// the ledger once rather than once per board. It must be the only writer to
// the ledger between its calls, as runOnce's board loop is (the adapters only
// read it); anything else that writes would leave the index stale.
type Reconciler struct {
	l   ledger.Ledger
	idx *ledgerIndex
	// protected, when set, names records Reconcile must never demote to
	// Duplicate after the fact (the ones the user marked).
	protected func(posting.Key) bool
	// workedOn, when set, reports whether a Digested job-board record has
	// owner work (resume, letter, eval label, manual triage reading) that keeps
	// it an immutable survivor against an arriving employer posting.
	workedOn func(copy, survivor posting.Key) bool
	// canCarryOver, when set, is a read-only check reporting whether a
	// WorkedOn Digested job-board record holds only carryover-eligible work so
	// an arriving employer posting can stay Live for handoff in
	// AnnotateNearDuplicates.
	canCarryOver func(copy, survivor posting.Key) bool
	// carryOver, when set, transfers carryover-eligible owner work from a
	// revived Digested job-board duplicate onto an open Digested employer twin
	// before direct retargeting (reviveDuplicate).
	carryOver func(copy, survivor posting.Key) bool
	// reanchor, when set, is called after a board's ledger group commits and
	// fsyncs for each posting whose stored fields updated while its triage stood
	// (keepAcrossEdit, rendered, refreshFields, re-dated, and triage-preserving
	// reappeared). It receives the posting key with its prior and updated
	// posting structs.
	reanchor func(key posting.Key, old, cur posting.Posting)
	// live tunes the mass-absence rule (liveness.go); zero is the defaults.
	live Liveness
	// reopen, when set, applies pending reopens as full listings show their
	// postings again.
	reopen *SightingReopen
	// dropped, when set, tracks dropped-posting absence across clean full
	// board listings in a bounded sidecar index without writing ledger events.
	dropped *DroppedLiveness
}

// ReopenOnSighting has Reconcile apply the pending reopens in s when a full
// listing shows their postings again, and clear the ones a full listing left
// out for PendingReopenExpiry. A partial listing applies and clears nothing.
// The caller saves s.Pending when s.Changed().
func (r *Reconciler) ReopenOnSighting(s *SightingReopen) { r.reopen = s }

// TrackDroppedLiveness has Reconcile record dropped-posting absence during
// clean full board listings and clear re-sighted dropped keys in d. A partial
// listing updates nothing. The caller saves d when d.Changed().
func (r *Reconciler) TrackDroppedLiveness(d *DroppedLiveness) { r.dropped = d }

// Protect sets the records Reconcile never demotes to Duplicate once they
// exist: markWeakTwins, markURLTwins and markCrossTwins skip them, and
// protected job-board records retain survivor status. A new posting is never
// protected, having no mark yet.
func (r *Reconciler) Protect(f func(posting.Key) bool) { r.protected = f }

// WorkedOn sets the owner-work check Reconcile consults for Digested job-board
// records so worked-on copies retain survivor status fail-closed while unworked
// Digested job-board copies allow arriving employer postings to stay Live for
// handoff in AnnotateNearDuplicates.
func (r *Reconciler) WorkedOn(f func(copy, survivor posting.Key) bool) { r.workedOn = f }

// CanCarryOver sets the read-only carryover eligibility check Reconcile
// consults for WorkedOn Digested job-board records: when it returns true,
// arriving employer postings stay Live so AnnotateNearDuplicates can carry the
// work over once the employer posting reaches Digested.
func (r *Reconciler) CanCarryOver(f func(copy, survivor posting.Key) bool) { r.canCarryOver = f }

// CarryOver sets the carryover transfer callback Reconcile invokes when
// reviving a WorkedOn Digested job-board duplicate directly onto an open
// Digested employer twin (reviveDuplicate). When unset or returning false,
// revival keeps the copy open as Digested fail-closed.
func (r *Reconciler) CarryOver(f func(copy, survivor posting.Key) bool) { r.carryOver = f }

// Reanchor sets the callback Reconcile invokes after a board's ledger group
// commits and fsyncs without error, for each posting whose stored fields
// updated while its ledger triage stood.
func (r *Reconciler) Reanchor(f func(key posting.Key, old, cur posting.Posting)) { r.reanchor = f }

func (r *Reconciler) survivorPolicy() survivorPolicy {
	return survivorPolicy{
		Protected:    r.protected,
		WorkedOn:     r.workedOn,
		CanCarryOver: r.canCarryOver,
		CarryOver:    r.carryOver,
	}
}

// NewReconciler returns a Reconciler over l; it reads the ledger at its first
// Reconcile.
func NewReconciler(l ledger.Ledger) *Reconciler { return &Reconciler{l: l} }

func (r *Reconciler) index() *ledgerIndex {
	if r.idx == nil {
		r.idx = buildIndex(r.l)
	} else {
		r.idx.refresh(r.l)
	}
	return r.idx
}
