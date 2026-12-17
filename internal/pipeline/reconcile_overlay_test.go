package pipeline

import (
	"context"
	"errors"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/bharathvbcr/Vani/internal/ledger"
	"github.com/bharathvbcr/Vani/internal/posting"
	"github.com/bharathvbcr/Vani/internal/sources"
)

func diceJob(t *testing.T, id, title, loc, url, applyURL string) posting.Posting {
	t.Helper()
	k, err := posting.DiceKey("dice", id)
	if err != nil {
		t.Fatal(err)
	}
	return posting.Posting{
		Key: k, ATS: posting.Dice, Company: "Acme", Title: title, Location: loc,
		URL: url, ApplyURL: applyURL, Description: "Build distributed systems.",
	}
}

func cloneLedgerIndex(x *ledgerIndex) *ledgerIndex {
	cp := &ledgerIndex{
		keys:        slices.Clone(x.keys),
		info:        make(map[posting.Key]recInfo, len(x.info)),
		ats:         make(map[posting.Key][]posting.Key, len(x.ats)),
		weak:        make(map[posting.Key][]posting.Key, len(x.weak)),
		byURL:       make(map[string][]posting.Key, len(x.byURL)),
		dupChildren: make(map[posting.Key][]posting.Key, len(x.dupChildren)),
		events:      slices.Clone(x.events),
	}
	for k, v := range x.info {
		v.urls = slices.Clone(v.urls)
		v.reqs = slices.Clone(v.reqs)
		v.countries = slices.Clone(v.countries)
		cp.info[k] = v
	}
	for k, v := range x.ats {
		cp.ats[k] = slices.Clone(v)
	}
	for k, v := range x.weak {
		cp.weak[k] = slices.Clone(v)
	}
	for k, v := range x.byURL {
		cp.byURL[k] = slices.Clone(v)
	}
	for k, v := range x.dupChildren {
		cp.dupChildren[k] = slices.Clone(v)
	}
	return cp
}

// Acceptance criterion 1: two new postings on one board sharing a normalized
// apply URL admit the first as Live and fold the second as Duplicate of the
// first within a single listing.
func TestBoardIndexOverlaySameBoardURLFold(t *testing.T) {
	l := openLedger(t)
	diceBoard := sources.Board{ATS: posting.Dice, Token: "dice", Company: "Dice"}
	apply := "https://boards.greenhouse.io/acme/jobs/4012345"

	p1 := diceJob(t, "1", "Staff Engineer", "Remote", "https://www.dice.com/job-detail/111111", apply)
	p2 := diceJob(t, "2", "Staff Engineer", "Remote", "https://www.dice.com/job-detail/222222", "http://job-boards.greenhouse.io/acme/jobs/4012345?utm_source=dice")

	s := reconcileOne(t, l, diceBoard, t0, p1, p2)
	if s.New != 1 || s.Duplicate != 1 || s.ListedDuplicate != 1 {
		t.Fatalf("summary = %+v, want New=1 Duplicate=1 ListedDuplicate=1", s)
	}
	wantLive(t, l, p1.Key)
	wantDuplicate(t, l, p2.Key, p1.Key)
}

// Acceptance criterion 2: two folded duplicates on one board whose employer
// survivor died revive one copy and retarget the second copy onto the first
// within the same listing.
func TestBoardIndexOverlaySameBoardRevivalRetargetsSibling(t *testing.T) {
	l := openLedger(t)
	diceBoard := sources.Board{ATS: posting.Dice, Token: "dice", Company: "Dice"}
	apply := "https://boards.greenhouse.io/acme/jobs/4012345"

	emp := ghJob(t, "100", "Staff Engineer", "Remote", apply)
	d1 := diceJob(t, "1", "Staff Engineer", "Remote", "https://www.dice.com/job-detail/111111", apply)
	d2 := diceJob(t, "2", "Staff Engineer", "Remote", "https://www.dice.com/job-detail/222222", apply)

	rc := NewReconciler(l)
	if _, err := rc.Reconcile(ctx, board, []posting.Posting{emp}, t0); err != nil {
		t.Fatal(err)
	}
	if s, err := rc.Reconcile(ctx, diceBoard, []posting.Posting{d1, d2}, t0); err != nil {
		t.Fatal(err)
	} else if s.ListedDuplicate != 2 || s.New != 0 {
		t.Fatalf("initial dice fold = %+v, want ListedDuplicate=2 New=0", s)
	}
	wantDuplicate(t, l, d1.Key, emp.Key)
	wantDuplicate(t, l, d2.Key, emp.Key)

	// Employer survivor dies.
	t1 := t0.Add(24 * time.Hour)
	if err := l.Append(ctx, ledger.Event{V: ledger.SchemaVersion, At: t1, Key: emp.Key, Status: posting.Dead, Reason: "gone"}); err != nil {
		t.Fatal(err)
	}

	// Next Dice listing sees both folded siblings: d1 revives to Live and d2
	// retargets onto d1 in the same listing.
	rc2 := NewReconciler(l)
	s, err := rc2.Reconcile(ctx, diceBoard, []posting.Posting{d1, d2}, t1.Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if s.Revived != 2 || s.Duplicate != 0 {
		t.Fatalf("revival summary = %+v, want Revived=2 Duplicate=0", s)
	}
	wantLive(t, l, d1.Key)
	wantDuplicate(t, l, d2.Key, d1.Key)
}

// Acceptance criterion 3: a duplicate folded earlier in the listing is visible
// to reparentEvents through the overlay when its target is demoted or
// retargeted later in the same listing.
func TestBoardIndexOverlayReparentSeesIntraBoardChild(t *testing.T) {
	l := openLedger(t)
	empKey, err := posting.GreenhouseKey("acme", "100")
	if err != nil {
		t.Fatal(err)
	}
	apply := "https://boards.greenhouse.io/acme/jobs/4012345"
	d1 := diceJob(t, "1", "Staff Engineer", "Remote", "https://www.dice.com/job-detail/111111", apply)
	d2 := diceJob(t, "2", "Staff Engineer", "Remote", "https://www.dice.com/job-detail/222222", apply)
	d3 := diceJob(t, "3", "Staff Engineer", "Remote", "https://www.dice.com/job-detail/333333", apply)

	// Start with an empty base index and a per-board overlay wrapped in touching.
	idx := buildIndex(l)
	view := newBoardIndexView(idx)
	tl := touching{Ledger: l, touched: idx.touched, overlay: view}

	// Write d1 Live, then fold d2 onto d1, then fold d3 onto d2 — all mid-board.
	if err := tl.Append(ctx, ledger.Event{
		V: ledger.SchemaVersion, At: t0, SeenAt: t0, Key: d1.Key, Status: posting.Live, Posting: &d1,
		Annotations: map[string]string{DescHashKey: d1.DescriptionHash()}, Reason: "new",
	}); err != nil {
		t.Fatal(err)
	}
	if err := tl.Append(ctx, ledger.Event{
		V: ledger.SchemaVersion, At: t0, SeenAt: t0, Key: d2.Key, Status: posting.Duplicate, Posting: &d2,
		Annotations: map[string]string{DescHashKey: d2.DescriptionHash(), DuplicateOfKey: string(d1.Key)},
		Reason:      "duplicate of " + string(d1.Key),
	}); err != nil {
		t.Fatal(err)
	}
	if err := tl.Append(ctx, ledger.Event{
		V: ledger.SchemaVersion, At: t0, SeenAt: t0, Key: d3.Key, Status: posting.Duplicate, Posting: &d3,
		Annotations: map[string]string{DescHashKey: d3.DescriptionHash(), DuplicateOfKey: string(d2.Key)},
		Reason:      "duplicate of " + string(d2.Key),
	}); err != nil {
		t.Fatal(err)
	}

	// reparentEvents on d1 -> empKey must discover both d2 and transitive child d3
	// through the overlay even though base idx.dupChildren is empty.
	if len(idx.dupChildren) != 0 {
		t.Fatalf("base idx.dupChildren mutated: %v", idx.dupChildren)
	}
	evs := reparentEvents(tl, view, d1.Key, empKey, t0.Add(time.Minute), nil)
	if len(evs) != 2 {
		t.Fatalf("reparentEvents len = %d, want 2: %+v", len(evs), evs)
	}
	if evs[0].Key != d2.Key || evs[0].Annotations[DuplicateOfKey] != string(empKey) {
		t.Fatalf("evs[0] = %+v, want %s -> %s", evs[0], d2.Key, empKey)
	}
	if evs[1].Key != d3.Key || evs[1].Annotations[DuplicateOfKey] != string(empKey) {
		t.Fatalf("evs[1] = %+v, want %s -> %s", evs[1], d3.Key, empKey)
	}
	if err := tl.AppendBatch(ctx, evs); err != nil {
		t.Fatal(err)
	}
	// After AppendBatch updates the overlay, old parents no longer list d2/d3
	// and empKey lists both in sorted order.
	if got := view.dupChildren(d1.Key); len(got) != 0 {
		t.Fatalf("view.dupChildren(d1) = %v, want empty", got)
	}
	if got := view.dupChildren(d2.Key); len(got) != 0 {
		t.Fatalf("view.dupChildren(d2) = %v, want empty", got)
	}
	wantChildren := []posting.Key{d2.Key, d3.Key}
	if got := view.dupChildren(empKey); !slices.Equal(got, wantChildren) {
		t.Fatalf("view.dupChildren(emp) = %v, want %v", got, wantChildren)
	}
}

// Acceptance criterion 4: when a key's status, urls, tuple, or dupOf changes
// mid-board, merged bucket lookups neither return the key twice nor return it
// under its removed URL, old tuple, or old parent, and stay sorted.
func TestBoardIndexOverlayBucketShadowingAndOrder(t *testing.T) {
	l := openLedger(t)
	urlOld := "https://boards.greenhouse.io/acme/jobs/4000001"
	urlNew := "https://boards.greenhouse.io/acme/jobs/4000002"
	urlShared := "https://boards.greenhouse.io/acme/jobs/4000099"

	k1 := ghJob(t, "10", "Staff Engineer", "Remote", urlOld)
	k2 := ghJob(t, "20", "Staff Engineer", "Remote", urlOld)
	k3 := ghJob(t, "30", "Staff Engineer", "Remote", urlShared)
	weakFK, err := posting.FallbackKey("Acme", "Staff Engineer", "Remote")
	if err != nil {
		t.Fatal(err)
	}
	w1 := posting.Posting{
		Key: weakFK, ATS: posting.Other, Company: "Acme", Title: "Staff Engineer", Location: "Remote",
		URL: urlShared, Description: "Role text.",
	}

	// Seed base records: k1, k2 (Live at urlOld), k3 (Duplicate of k1 at urlShared), w1 (Live weak).
	for _, ev := range []ledger.Event{
		{V: ledger.SchemaVersion, At: t0, SeenAt: t0, Key: k1.Key, Status: posting.Live, Posting: &k1, Annotations: map[string]string{DescHashKey: k1.DescriptionHash()}},
		{V: ledger.SchemaVersion, At: t0, SeenAt: t0, Key: k2.Key, Status: posting.Live, Posting: &k2, Annotations: map[string]string{DescHashKey: k2.DescriptionHash()}},
		{V: ledger.SchemaVersion, At: t0, SeenAt: t0, Key: k3.Key, Status: posting.Duplicate, Posting: &k3, Annotations: map[string]string{DescHashKey: k3.DescriptionHash(), DuplicateOfKey: string(k1.Key)}},
		{V: ledger.SchemaVersion, At: t0, SeenAt: t0, Key: w1.Key, Status: posting.Live, Posting: &w1, Annotations: map[string]string{DescHashKey: w1.DescriptionHash()}},
	} {
		if err := l.Append(ctx, ev); err != nil {
			t.Fatal(err)
		}
	}

	idx := buildIndex(l)
	baseSnap := cloneLedgerIndex(idx)
	view := newBoardIndexView(idx)
	tl := touching{Ledger: l, touched: idx.touched, overlay: view}

	// 1. k2 changes URL from urlOld -> urlNew; k1 is updated in-place at urlOld;
	//    k0 (lexicographically before k1) is added at urlOld.
	k0 := ghJob(t, "05", "Staff Engineer", "Remote", urlOld)
	k2Moved := k2
	k2Moved.URL = urlNew
	if err := tl.Append(ctx, ledger.Event{
		V: ledger.SchemaVersion, At: t0.Add(time.Minute), SeenAt: t0.Add(time.Minute), Key: k2.Key, Status: posting.Live, Posting: &k2Moved,
		Annotations: map[string]string{DescHashKey: k2Moved.DescriptionHash()},
	}); err != nil {
		t.Fatal(err)
	}
	if err := tl.Append(ctx, ledger.Event{
		V: ledger.SchemaVersion, At: t0.Add(time.Minute), SeenAt: t0.Add(time.Minute), Key: k1.Key, Status: posting.Live, Posting: &k1,
		Annotations: map[string]string{DescHashKey: k1.DescriptionHash()},
	}); err != nil {
		t.Fatal(err)
	}
	if err := tl.Append(ctx, ledger.Event{
		V: ledger.SchemaVersion, At: t0.Add(time.Minute), SeenAt: t0.Add(time.Minute), Key: k0.Key, Status: posting.Live, Posting: &k0,
		Annotations: map[string]string{DescHashKey: k0.DescriptionHash()},
	}); err != nil {
		t.Fatal(err)
	}

	// urlOld must contain [k0, k1] sorted, with k1 once and k2 excluded.
	if got, want := view.byURL(urlOld), []posting.Key{k0.Key, k1.Key}; !slices.Equal(got, want) {
		t.Fatalf("view.byURL(urlOld) = %v, want %v", got, want)
	}
	if got, want := view.byURL(urlNew), []posting.Key{k2.Key}; !slices.Equal(got, want) {
		t.Fatalf("view.byURL(urlNew) = %v, want %v", got, want)
	}

	// 2. k3 retargets duplicate_of from k1 -> k2.
	if err := tl.Append(ctx, ledger.Event{
		V: ledger.SchemaVersion, At: t0.Add(2 * time.Minute), Key: k3.Key, Status: posting.Duplicate,
		Annotations: map[string]string{DuplicateOfKey: string(k2.Key)},
	}); err != nil {
		t.Fatal(err)
	}
	if got := view.dupChildren(k1.Key); len(got) != 0 {
		t.Fatalf("view.dupChildren(k1) = %v, want empty", got)
	}
	if got, want := view.dupChildren(k2.Key), []posting.Key{k3.Key}; !slices.Equal(got, want) {
		t.Fatalf("view.dupChildren(k2) = %v, want %v", got, want)
	}
	if root, ok := view.dupRoot(k3.Key); !ok || root != k2.Key {
		t.Fatalf("view.dupRoot(k3) = (%q, %v), want (%q, true)", root, ok, k2.Key)
	}

	// 3. Weak record w1 becomes terminal (Duplicate of k1): must leave view.weak(weakFK).
	if err := tl.Append(ctx, ledger.Event{
		V: ledger.SchemaVersion, At: t0.Add(3 * time.Minute), Key: w1.Key, Status: posting.Duplicate,
		Annotations: map[string]string{DuplicateOfKey: string(k1.Key)},
	}); err != nil {
		t.Fatal(err)
	}
	if got := view.weak(weakFK); len(got) != 0 {
		t.Fatalf("view.weak(weakFK) = %v, want empty", got)
	}
	if got, want := view.dupChildren(k1.Key), []posting.Key{w1.Key}; !slices.Equal(got, want) {
		t.Fatalf("view.dupChildren(k1) after weak fold = %v, want %v", got, want)
	}

	// 4. Base ledgerIndex remained completely untouched (except touched).
	indexEqual(t, idx, baseSnap)
}

// failingLedger wraps a ledger and fails the Nth Append call (1-indexed).
type failingLedger struct {
	ledger.Ledger
	failAt int
	calls  int
	err    error
}

func (f *failingLedger) Append(ctx context.Context, e ledger.Event) error {
	f.calls++
	if f.calls == f.failAt {
		return f.err
	}
	return f.Ledger.Append(ctx, e)
}

// Acceptance criterion 5: base ledgerIndex fields remain completely unchanged
// during reconcileIn (preserving pre-listing absence aging), and mid-board
// errors discard the overlay cleanly while idx.refresh restores full parity.
func TestBoardIndexOverlayBaseImmutableAndErrorRecovery(t *testing.T) {
	l := openLedger(t)
	diceBoard := sources.Board{ATS: posting.Dice, Token: "dice", Company: "Dice"}
	existing := diceJob(t, "existing", "Existing Role", "Remote", "https://www.dice.com/job-detail/999000", "")

	rc := NewReconciler(l)
	if _, err := rc.Reconcile(ctx, diceBoard, []posting.Posting{existing}, t0); err != nil {
		t.Fatal(err)
	}
	// Trigger refresh so rc.idx matches board-start state before the next listing.
	_ = rc.index()
	baseSnap := cloneLedgerIndex(rc.idx)

	apply := "https://boards.greenhouse.io/acme/jobs/4012345"
	p1 := diceJob(t, "1", "Staff Engineer", "Remote", "https://www.dice.com/job-detail/111111", apply)
	p2 := diceJob(t, "2", "Staff Engineer", "Remote", "https://www.dice.com/job-detail/222222", apply)

	// Reconcile omits `existing` and adds `p1`, `p2` sharing `apply`.
	t1 := t0.Add(24 * time.Hour)
	s, err := rc.Reconcile(ctx, diceBoard, []posting.Posting{p1, p2}, t1)
	if err != nil {
		t.Fatal(err)
	}
	if s.New != 1 || s.ListedDuplicate != 1 || s.Open != 1 || s.Absent != 1 || s.Missed != 1 {
		t.Fatalf("summary = %+v, want New=1 ListedDuplicate=1 Open=1 Absent=1 Missed=1", s)
	}
	// Before the next rc.index(), base rc.idx fields must be bit-for-bit unchanged.
	indexEqual(t, rc.idx, baseSnap)
	if !rc.idx.touched[p1.Key] || !rc.idx.touched[p2.Key] || !rc.idx.touched[existing.Key] {
		t.Fatalf("rc.idx.touched = %v, want %s, %s, %s", rc.idx.touched, p1.Key, p2.Key, existing.Key)
	}

	// Next rc.index() refreshes cleanly and equals a fresh buildIndex(l).
	refreshed := rc.index()
	indexEqual(t, refreshed, buildIndex(l))

	// Mid-board write failure: overlay is discarded, base idx stays intact, and
	// the subsequent idx.refresh brings idx back into exact parity with l.
	l2 := openLedger(t)
	fl := &failingLedger{Ledger: l2, failAt: 2, err: errors.New("disk full")}
	rcErr := NewReconciler(fl)
	_ = rcErr.index()
	errSnap := cloneLedgerIndex(rcErr.idx)

	_, err = rcErr.Reconcile(ctx, diceBoard, []posting.Posting{p1, p2}, t0)
	if !errors.Is(err, fl.err) {
		t.Fatalf("mid-board error = %v, want %v", err, fl.err)
	}
	// Base idx must still be untouched despite p1 succeeding and p2 failing.
	indexEqual(t, rcErr.idx, errSnap)
	// Next board refresh brings rcErr.idx into exact parity with the ledger.
	indexEqual(t, rcErr.index(), buildIndex(l2))
}

func TestBoardIndexOverlayNilSafety(t *testing.T) {
	var nilView *boardIndexView
	if _, ok := nilView.infoOf("gh:acme:1"); ok {
		t.Fatal("nil view infoOf returned ok=true")
	}
	if got := nilView.byURL("https://example.com/123"); len(got) != 0 {
		t.Fatalf("nil view byURL = %v, want empty", got)
	}
	if got := nilView.ats("x:1"); len(got) != 0 {
		t.Fatalf("nil view ats = %v, want empty", got)
	}
	if got := nilView.weak("x:1"); len(got) != 0 {
		t.Fatalf("nil view weak = %v, want empty", got)
	}
	if got := nilView.dupChildren("gh:acme:1"); len(got) != 0 {
		t.Fatalf("nil view dupChildren = %v, want empty", got)
	}
	if root, ok := nilView.dupRoot("gh:acme:1"); !ok || root != "gh:acme:1" {
		t.Fatalf("nil view dupRoot(gh:acme:1) = (%q, %v), want (gh:acme:1, true)", root, ok)
	}
	if _, ok := nilView.dupRoot(""); ok {
		t.Fatal("nil view dupRoot(\"\") returned ok=true")
	}
	// Ensure reflect is used (sanity check on empty view with nil base).
	empty := newBoardIndexView(nil)
	if !reflect.DeepEqual(empty.byURL("u"), []posting.Key(nil)) {
		t.Fatal("empty view with nil base returned non-nil slice")
	}
}
