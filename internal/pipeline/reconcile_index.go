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
	// reqs are the record's requisition ids (requisitionIDs): what a record
	// under another ATS must share with it to be the same job.
	reqs []string
	// dupOf is the survivor key when status is Duplicate, else "".
	dupOf posting.Key
	// sourceHost is Posting.SourceHost for scraped Page postings.
	sourceHost string
}

// ledgerIndex is the ledger as reconcile reads it at the start of a board:
// every key in order, and the company|title|location tuples it dedupes on.
// It is built from one l.All() and then kept current from the keys each
// board wrote, so a run of B boards reads the ledger once instead of B times
// and hashes each record's tuple once instead of once per board.
type ledgerIndex struct {
	keys []posting.Key // sorted, as l.All() returns them
	info map[posting.Key]recInfo
	ats  map[posting.Key][]posting.Key // tuple -> ATS-keyed records, any status, sorted
	weak map[posting.Key][]posting.Key // tuple -> weakly keyed records not yet terminal, sorted
	// byURL: identity link (identityURL) -> records of any status carrying it, sorted.
	byURL map[string][]posting.Key
	// dupChildren: survivor key -> Duplicate records whose duplicate_of names it, sorted.
	dupChildren map[posting.Key][]posting.Key
	// touched holds the keys written since the index was last refreshed.
	touched map[posting.Key]bool
	// base records each write-through key's pre-write presence in keys and its
	// LastEvent timestamp currently represented in events, so refresh reconciles
	// the sorted slices once per board without losing the pre-write timestamp.
	base map[posting.Key]syncBase
	// events is every record's last event time (zero ones left out), sorted:
	// the history a clock is judged against (clockEvidence). Kept current like
	// the rest, so the index equals a fresh scan; this run's own writes are
	// stamped now and never read as ahead of it.
	events []time.Time
}

type syncBase struct {
	had  bool
	last time.Time
}

func infoOf(r ledger.Record) recInfo {
	in := recInfo{status: r.Status, weak: weakKey(r.Key), firstSeen: r.FirstSeen, urls: urlKeys(r.Posting), last: r.LastEvent, reqs: requisitionIDs(r.Key, r.Posting), sourceHost: r.Posting.SourceHost}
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
		dupChildren: map[posting.Key][]posting.Key{}, touched: map[posting.Key]bool{},
		base: map[posting.Key]syncBase{},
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

// apply updates the live identity maps (info, byURL, ats, weak, dupChildren)
// for a single committed key k, recording its pre-write baseline in x.base so
// refresh can later merge x.keys and x.events in one O(N + M log M) pass.
func (x *ledgerIndex) apply(l ledger.Ledger, k posting.Key) {
	r, ok := l.Get(k)
	if !ok {
		return
	}
	old, had := x.info[k]
	if _, recorded := x.base[k]; !recorded {
		x.base[k] = syncBase{had: had, last: old.last}
	}
	x.touched[k] = true
	if had {
		x.remove(k)
	}
	x.add(k, infoOf(r))
}

// refresh re-reads every key written since the last refresh, so the index
// again equals a fresh scan of the ledger. The keys and event times it adds
// and drops are applied to the sorted slices in one merge each, not one
// slices.Insert/Delete per key: a board that touches M of N records costs
// O(N + M log M) here, not O(M·N).
func (x *ledgerIndex) refresh(l ledger.Ledger) {
	if len(x.touched) == 0 {
		return
	}
	var newKeys []posting.Key
	var dropEvents, addEvents []time.Time
	for k := range x.touched {
		r, ok := l.Get(k)
		if !ok {
			continue // the write failed and the ledger never had it
		}
		if b, synced := x.base[k]; synced {
			if b.had {
				if !b.last.IsZero() {
					dropEvents = append(dropEvents, b.last)
				}
			} else {
				newKeys = append(newKeys, k)
			}
			in := x.info[k]
			if !in.last.IsZero() {
				addEvents = append(addEvents, in.last)
			}
			continue
		}
		if old, had := x.info[k]; had {
			x.remove(k)
			if !old.last.IsZero() {
				dropEvents = append(dropEvents, old.last)
			}
		} else {
			newKeys = append(newKeys, k)
		}
		in := infoOf(r)
		x.add(k, in)
		if !in.last.IsZero() {
			addEvents = append(addEvents, in.last)
		}
	}
	clear(x.touched)
	clear(x.base)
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

// atsFor is the ATS-keyed record a weak posting with this tuple repeats: the
// first in key order that is not Dead, as a scan of l.All() finds it. A dead
// record is a job its board no longer lists, so a posting found now is not its
// duplicate: it would be hidden for good.
func (x *ledgerIndex) atsFor(tuple posting.Key) (posting.Key, bool) {
	for _, k := range x.ats[tuple] {
		if x.info[k].status != posting.Dead {
			return k, true
		}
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

// touching applies every committed write to the live identity maps in idx and
// marks its key touched so refresh can update keys and events once per board.
// Failed writes leave idx unchanged.
type touching struct {
	ledger.Ledger
	idx *ledgerIndex
}

func (t touching) Append(ctx context.Context, e ledger.Event) error {
	if err := t.Ledger.Append(ctx, e); err != nil {
		return err
	}
	t.idx.apply(t.Ledger, e.Key)
	return nil
}

// AppendBatch delegates to the underlying ledger and applies every committed
// event to idx only on success, so failed batches never partially mutate idx.
func (t touching) AppendBatch(ctx context.Context, evs []ledger.Event) error {
	if err := t.Ledger.AppendBatch(ctx, evs); err != nil {
		return err
	}
	for _, e := range evs {
		t.idx.apply(t.Ledger, e.Key)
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
	// live tunes the mass-absence rule (liveness.go); zero is the defaults.
	live Liveness
	// reopen, when set, applies pending reopens as full listings show their
	// postings again.
	reopen *SightingReopen
}

// ReopenOnSighting has Reconcile apply the pending reopens in s when a full
// listing shows their postings again, and clear the ones a full listing left
// out for PendingReopenExpiry. A partial listing applies and clears nothing.
// The caller saves s.Pending when s.Changed().
func (r *Reconciler) ReopenOnSighting(s *SightingReopen) { r.reopen = s }

// Protect sets the records Reconcile never demotes to Duplicate once they
// exist: markURLTwins and markCrossTwins skip them, and protected job-board
// records retain survivor status. A new posting is never protected, having
// no mark yet.
func (r *Reconciler) Protect(f func(posting.Key) bool) { r.protected = f }

// WorkedOn sets the owner-work check Reconcile consults for Digested job-board
// records so worked-on copies retain survivor status fail-closed while unworked
// Digested job-board copies allow arriving employer postings to stay Live for
// handoff in AnnotateNearDuplicates.
func (r *Reconciler) WorkedOn(f func(copy, survivor posting.Key) bool) { r.workedOn = f }

func (r *Reconciler) survivorPolicy() survivorPolicy {
	return survivorPolicy{Protected: r.protected, WorkedOn: r.workedOn}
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
