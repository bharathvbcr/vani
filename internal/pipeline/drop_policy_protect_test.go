package pipeline

import (
	"testing"
	"time"

	"github.com/bharathvbcr/Vani/internal/ledger"
	"github.com/bharathvbcr/Vani/internal/posting"
)

func TestDropPolicyWithProtectCopyAndTitleFallback(t *testing.T) {
	base := DropPolicy{
		Rules:     titleRules,
		ReadTitle: readsOn(map[string]TitleReading{"Staff": {Slot: "seniority", Value: "staff_plus"}}),
		Exclude:   excludeTitle("Intern"),
	}
	markedKey := posting.Key("gh:acme:1")
	unmarkedKey := posting.Key("gh:acme:2")
	protected := base.WithProtect(func(k posting.Key) bool { return k == markedKey })

	// WithProtect returns a copy and leaves the base policy unprotected.
	if a, _, ok := base.EvaluatePosting(posting.Posting{Key: markedKey, Title: "Software Engineer Intern"}); !ok || a.Backend != ExcludeBackend {
		t.Fatalf("base policy mutated: (%v, %v), want ExcludeBackend drop", a, ok)
	}

	// Protected non-empty key skips exclusion when no title rule matches.
	if a, why, ok := protected.EvaluatePosting(posting.Posting{Key: markedKey, Title: "Software Engineer Intern"}); ok {
		t.Fatalf("protected posting excluded: (%v, %q, %v)", a, why, ok)
	}

	// Protected non-empty key still runs EvaluateTitle after skipping exclusion.
	if a, _, ok := protected.EvaluatePosting(posting.Posting{Key: markedKey, Title: "Staff Intern"}); !ok || a.Backend != TitleBackend {
		t.Fatalf("protected posting title fallback: (%v, %v), want TitleBackend drop", a, ok)
	}

	// Unmarked key still drops by exclusion first.
	if a, _, ok := protected.EvaluatePosting(posting.Posting{Key: unmarkedKey, Title: "Staff Intern"}); !ok || a.Backend != ExcludeBackend {
		t.Fatalf("unmarked posting: (%v, %v), want ExcludeBackend drop", a, ok)
	}

	// PrefilterDropper mirrors EvaluatePosting on Live records (including when
	// Record.Key is set and Posting.Key is omitted) and ignores non-Live records.
	dropper := protected.PrefilterDropper()
	if dropper == nil {
		t.Fatal("PrefilterDropper returned nil")
	}
	if dropper(ledger.Record{Key: markedKey, Status: posting.Live, Posting: posting.Posting{Title: "Software Engineer Intern"}}) {
		t.Error("PrefilterDropper dropped protected Live posting by exclusion")
	}
	if !dropper(ledger.Record{Key: markedKey, Status: posting.Live, Posting: posting.Posting{Title: "Staff Intern"}}) {
		t.Error("PrefilterDropper did not drop protected Live posting matching EvaluateTitle")
	}
	if !dropper(ledger.Record{Key: unmarkedKey, Status: posting.Live, Posting: posting.Posting{Title: "Software Engineer Intern"}}) {
		t.Error("PrefilterDropper did not drop unmarked Live posting")
	}
	if dropper(ledger.Record{Key: unmarkedKey, Status: posting.Explained, Posting: posting.Posting{Title: "Software Engineer Intern"}}) {
		t.Error("PrefilterDropper dropped non-Live posting")
	}
}

// Adversarial: fail-open Protect returning true for every key must never
// suppress exclusions on empty keys (synthetic title-only checks).
func TestDropPolicyProtectIgnoresEmptyKey(t *testing.T) {
	failOpen := func(posting.Key) bool { return true }
	p := DropPolicy{Exclude: excludeTitle("Intern")}.WithProtect(failOpen)

	if a, _, ok := p.EvaluatePosting(posting.Posting{Title: "Software Engineer Intern"}); !ok || a.Backend != ExcludeBackend {
		t.Fatalf("empty key bypassed exclusion: (%v, %v)", a, ok)
	}
	td := p.TitleDrops()
	if td == nil || !td("Software Engineer Intern") {
		t.Fatal("TitleDrops bypassed exclusion under fail-open Protect")
	}
}

// Adversarial: ListedDrops and ListedDropsRecorded must strip Protect so new
// board listings never bypass exclusions even if called on a protected policy.
func TestDropPolicyListedDropsIgnoresProtect(t *testing.T) {
	failOpen := func(posting.Key) bool { return true }
	p := DropPolicy{Exclude: excludeTitle("Intern")}.WithProtect(failOpen)
	post := posting.Posting{Key: "gh:acme:1", Title: "Software Engineer Intern"}

	if ld := p.ListedDrops(); ld == nil || !ld(post) {
		t.Fatal("ListedDrops bypassed exclusion under fail-open Protect")
	}
	var recorded []string
	ldr := p.ListedDropsRecorded(func(_ posting.Posting, rule string) { recorded = append(recorded, rule) })
	if ldr == nil || !ldr(post) || len(recorded) != 1 || recorded[0] != "exclude_title" {
		t.Fatalf("ListedDropsRecorded bypassed exclusion or missed record: %v", recorded)
	}
}

func TestRunnerAdvanceSparesProtectedLivePostings(t *testing.T) {
	r, ft, l, keys := excludeRunner(t, "Software Engineer Intern", "Data Intern", "Staff Intern")
	r.Policy.Rules = titleRules
	r.Policy.ReadTitle = readsOn(map[string]TitleReading{"Staff": {Slot: "seniority", Value: "staff_plus"}})
	r.Policy = r.Policy.WithProtect(func(k posting.Key) bool { return k == keys[0] || k == keys[2] })

	// Protected Live posting without a title drop skips exclusion and reaches triage backends.
	if err := r.Advance(ctx, keys[0]); err != nil {
		t.Fatal(err)
	}
	if got := rec(t, l, keys[0]); got.Status != posting.Explained || Excluded(got) || ft.calls != 1 {
		t.Fatalf("protected live posting: status %s, excluded %v, calls %d", got.Status, Excluded(got), ft.calls)
	}

	// Unmarked Live posting still drops with AnnExcluded without asking backends.
	if err := r.Advance(ctx, keys[1]); err != nil {
		t.Fatal(err)
	}
	if got := rec(t, l, keys[1]); !Excluded(got) || ft.calls != 1 {
		t.Fatalf("unmarked live posting: status %s, excluded %v, calls %d", got.Status, Excluded(got), ft.calls)
	}

	// Protected Live posting matching EvaluateTitle still drops by title (not AnnExcluded).
	if err := r.Advance(ctx, keys[2]); err != nil {
		t.Fatal(err)
	}
	if got := rec(t, l, keys[2]); got.Status != posting.Dropped || Excluded(got) || got.Annotations["triage.backend"] != TitleBackend || ft.calls != 1 {
		t.Fatalf("protected title-drop posting: status %s, ann %v, calls %d", got.Status, got.Annotations, ft.calls)
	}

	// Fail-open Protect (unreadable marks) spares all remaining Live postings.
	r2, ft2, l2, keys2 := excludeRunner(t, "Software Engineer Intern", "Data Intern")
	r2.Policy = r2.Policy.WithProtect(func(posting.Key) bool { return true })
	for _, k := range keys2 {
		if err := r2.Advance(ctx, k); err != nil {
			t.Fatal(err)
		}
		if got := rec(t, l2, k); got.Status != posting.Explained || Excluded(got) {
			t.Fatalf("fail-open %s: status %s, excluded %v", k, got.Status, Excluded(got))
		}
	}
	if ft2.calls != 2 {
		t.Fatalf("fail-open backend calls = %d, want 2", ft2.calls)
	}
}

func TestExclusionChangesHonorsPolicyProtectAndKeepsReopenIndependent(t *testing.T) {
	kLiveA := posting.Key("gh:acme:1")
	kLiveB := posting.Key("gh:acme:2")
	kLiveC := posting.Key("gh:acme:3")
	kAlreadyExcluded := posting.Key("gh:acme:4")
	kUnread := posting.Key("gh:acme:5")

	recs := []ledger.Record{
		{Key: kLiveA, Status: posting.Live, Posting: posting.Posting{Key: kLiveA, Title: "Software Intern"}},
		{Key: kLiveB, Status: posting.Live, Posting: posting.Posting{Key: kLiveB, Title: "Data Intern"}},
		{Key: kLiveC, Status: posting.Live, Posting: posting.Posting{Key: kLiveC, Title: "ML Intern"}},
		{Key: kAlreadyExcluded, Status: posting.Dropped, Annotations: map[string]string{AnnExcluded: `excluded: title matches "Intern"`},
			Posting: posting.Posting{Key: kAlreadyExcluded, Title: "Product Intern"}},
		{Key: kUnread, Status: posting.Live, Posting: posting.Posting{Key: kUnread, Title: "Software Engineer", Location: "???"}},
	}

	base := DropPolicy{
		Exclude:           excludeTitle("Intern"),
		ExcludeUnreadable: func(p posting.Posting) bool { return p.Location == "???" },
	}

	// Policy Protect alone (nil protect arg) spares kLiveA and kUnread.
	pOnly := base.WithProtect(func(k posting.Key) bool { return k == kLiveA || k == kUnread })
	ch := ExclusionChanges(recs, pOnly, nil)
	if len(ch.Drop) != 2 || ch.Drop[0].Key != kLiveB || ch.Drop[1].Key != kLiveC {
		t.Fatalf("p.Protect alone Drop = %v, want [%s %s]", ch.Drop, kLiveB, kLiveC)
	}
	if len(ch.Unread) != 0 {
		t.Fatalf("p.Protect alone Unread = %v, want empty", ch.Unread)
	}
	if len(ch.Reopen) != 0 {
		t.Fatalf("p.Protect alone Reopen = %v, want empty", ch.Reopen)
	}

	// Combining p.Protect (kLiveA) and explicit protect arg (kLiveB) spares both.
	ch = ExclusionChanges(recs, pOnly, func(k posting.Key) bool { return k == kLiveB })
	if len(ch.Drop) != 1 || ch.Drop[0].Key != kLiveC {
		t.Fatalf("combined Drop = %v, want [%s]", ch.Drop, kLiveC)
	}

	// Fail-open p.Protect (unreadable marks) drops nothing AND does NOT reopen
	// already-excluded records whose exclusion still matches.
	failOpen := base.WithProtect(func(posting.Key) bool { return true })
	ch = ExclusionChanges(recs, failOpen, nil)
	if len(ch.Drop) != 0 || len(ch.Reopen) != 0 || len(ch.Unread) != 0 {
		t.Fatalf("fail-open ExclusionChanges = %+v, want all empty", ch)
	}

	// ApplyExclusions with fail-open p.Protect and a pending reopen still unqueues
	// an excluded record whose exclusion matches again.
	l := openLedger(t)
	post := ghPost(t, "99", "jd")
	post.Title = "Software Intern"
	if _, err := Reconcile(ctx, l, board, []posting.Posting{post}, t0); err != nil {
		t.Fatal(err)
	}
	if _, err := ApplyExclusions(ctx, l, t0.Add(time.Hour), base, nil, nil, nil); err != nil {
		t.Fatal(err)
	}
	pending := NewPendingReopens()
	pending.Items[post.Key] = PendingReopen{Class: reopenClassExclusion, At: t0.Add(2 * time.Hour), Reason: reasonExclusionDrop}
	allWatched := func(posting.Key) bool { return true }
	sc := ReopenScope{Watched: allWatched, Defer: allWatched, Pending: pending}
	ch, err := ApplyExclusions(ctx, l, t0.Add(3*time.Hour), failOpen, nil, nil, &sc)
	if err != nil {
		t.Fatal(err)
	}
	if len(ch.Reopen) != 0 || ch.Unqueued != 1 || len(pending.Items) != 0 {
		t.Fatalf("fail-open ApplyExclusions letBack: ch=%+v pending=%v", ch, pending.Items)
	}
}

// RetriagePolicyDrops and RetriageTitleDrops must not reopen excluded postings
// even if passed a DropPolicy with Protect set.
func TestRetriageDropsIgnorePolicyProtect(t *testing.T) {
	r, _, l, k := titleRunner(t, "Staff Software Intern", titleRules)
	if err := r.Advance(ctx, k); err != nil || rec(t, l, k).Status != posting.Dropped {
		t.Fatal("setup: expected title drop")
	}

	// Title rule is loosened, but an exclusion now matches "Intern". Even with a
	// fail-open Protect on the policy, retriage must keep the posting dropped.
	p := DropPolicy{Exclude: excludeTitle("Intern")}.WithProtect(func(posting.Key) bool { return true })
	sc := ReopenScope{Watched: func(posting.Key) bool { return true }}

	got, err := RetriagePolicyDrops(ctx, l, t0.Add(time.Hour), p, sc, false)
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Title)+len(got.Model)+len(got.Fresh)+len(got.Refresh)+len(got.Deferred) != 0 || rec(t, l, k).Status != posting.Dropped {
		t.Fatalf("RetriagePolicyDrops reopened excluded posting under Protect: %+v, status %s", got, rec(t, l, k).Status)
	}

	keys, err := RetriageTitleDrops(ctx, l, t0.Add(2*time.Hour), p, sc, false)
	if err != nil {
		t.Fatal(err)
	}
	if len(keys) != 0 || rec(t, l, k).Status != posting.Dropped {
		t.Fatalf("RetriageTitleDrops reopened excluded posting under Protect: %v, status %s", keys, rec(t, l, k).Status)
	}
}
