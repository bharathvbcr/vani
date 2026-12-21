package pipeline

import (
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/bharathvbcr/Vani/internal/ledger"
	"github.com/bharathvbcr/Vani/internal/posting"
	"github.com/bharathvbcr/decide"
)

func TestUnruledFailedAndRefusedFlagUnsure(t *testing.T) {
	// With RequiredSlots empty (zero value), Abstained on an unruled slot stays
	// Triaged, while Failed or Refused on any unruled slot must return Unsure
	// with semanticUnsure=true.
	base := DropPolicy{
		Rules:      []DropRule{{Slot: "remote", Values: []string{"onsite"}, MinOpenRouterProb: 0.9}},
		OpenRouter: "d1-ultra",
	}

	t.Run("abstained unruled stays triaged when RequiredSlots empty", func(t *testing.T) {
		ans := decide.Answer{Backend: "d1-ultra", Slots: map[string]decide.SlotReading{
			"remote":   jev("remote", 0.99),
			"role_fit": {Reading: decide.Abstained},
		}}
		st, _, semantic := base.evaluate(ans, "")
		if st != posting.Triaged || semantic {
			t.Fatalf("got (%s, semantic=%v), want (triaged, semantic=false)", st, semantic)
		}
	})

	for _, rd := range []decide.Reading{decide.Failed, decide.Refused} {
		t.Run("unruled "+string(rd)+" returns unsure", func(t *testing.T) {
			ans := decide.Answer{Backend: "d1-ultra", Slots: map[string]decide.SlotReading{
				"remote":   jev("remote", 0.99),
				"role_fit": {Reading: rd},
			}}
			st, reason, semantic := base.evaluate(ans, "")
			if st != posting.Unsure || !semantic {
				t.Fatalf("got (%s, reason=%q, semantic=%v), want (unsure, semantic=true)", st, reason, semantic)
			}
			if !strings.Contains(reason, `"role_fit"`) {
				t.Fatalf("reason %q does not name slot role_fit", reason)
			}
		})
	}
}

func TestDropPolicyRequiredSlots(t *testing.T) {
	p := DropPolicy{
		Rules:         []DropRule{{Slot: "remote", Values: []string{"onsite"}, MinOpenRouterProb: 0.9}},
		RequiredSlots: []string{"role_fit", "category", "domain_fit"},
		OpenRouter:    "d1-ultra",
	}

	allGood := func() map[string]decide.SlotReading {
		return map[string]decide.SlotReading{
			"remote":     jev("remote", 0.99),
			"role_fit":   {Reading: decide.Answered, Value: "strong_fit"},
			"category":   {Reading: decide.Answered, Value: "backend"},
			"domain_fit": {Reading: decide.Answered, Value: "strong_fit"},
		}
	}

	t.Run("all required slots answered returns triaged", func(t *testing.T) {
		st, _, semantic := p.evaluate(decide.Answer{Backend: "d1-ultra", Slots: allGood()}, "")
		if st != posting.Triaged || semantic {
			t.Fatalf("got (%s, semantic=%v), want (triaged, semantic=false)", st, semantic)
		}
	})

	t.Run("missing required slot returns semantic unsure", func(t *testing.T) {
		slots := allGood()
		delete(slots, "role_fit")
		st, reason, semantic := p.evaluate(decide.Answer{Backend: "d1-ultra", Slots: slots}, "")
		if st != posting.Unsure || !semantic || !strings.Contains(reason, `"role_fit"`) {
			t.Fatalf("got (%s, %q, semantic=%v), want (unsure, mentioning role_fit, semantic=true)", st, reason, semantic)
		}
	})

	for _, rd := range []decide.Reading{decide.Abstained, decide.Failed, decide.Refused} {
		t.Run("required slot "+string(rd)+" returns semantic unsure", func(t *testing.T) {
			slots := allGood()
			slots["role_fit"] = decide.SlotReading{Reading: rd}
			st, reason, semantic := p.evaluate(decide.Answer{Backend: "d1-ultra", Slots: slots}, "")
			if st != posting.Unsure || !semantic || !strings.Contains(reason, `"role_fit"`) {
				t.Fatalf("got (%s, %q, semantic=%v), want (unsure, mentioning role_fit, semantic=true)", st, reason, semantic)
			}
		})
	}

	for _, rd := range []decide.Reading{decide.Unavailable, decide.NotAsked} {
		t.Run("required slot non-structural "+string(rd)+" returns outage unsure", func(t *testing.T) {
			slots := allGood()
			slots["role_fit"] = decide.SlotReading{Reading: rd}
			st, reason, semantic := p.evaluate(decide.Answer{Backend: "d1-ultra", Slots: slots}, "")
			if st != posting.Unsure || semantic || !strings.Contains(reason, `"role_fit"`) {
				t.Fatalf("got (%s, %q, semantic=%v), want (unsure, mentioning role_fit, semantic=false)", st, reason, semantic)
			}
		})
	}

	t.Run("structural NotAsked on required slot does not trigger unsure", func(t *testing.T) {
		for _, reason := range []decide.NotAskedReason{
			decide.ReasonNoBackend, decide.ReasonNotServed, decide.ReasonNoRoute,
			decide.ReasonTaskNotTrained, decide.ReasonSlotFiltered,
		} {
			slots := allGood()
			slots["domain_fit"] = decide.SlotReading{
				Reading:        decide.NotAsked,
				NotAskedReason: reason,
				Detail:         string(reason),
			}
			st, msg, semantic := p.evaluate(decide.Answer{Backend: "d1-ultra", Slots: slots}, "")
			if st != posting.Triaged || semantic {
				t.Fatalf("reason=%s: got (%s, %q, semantic=%v), want (triaged, semantic=false)", reason, st, msg, semantic)
			}
		}
	})

	t.Run("confident drop still wins over failed or abstained required slot", func(t *testing.T) {
		slots := allGood()
		slots["remote"] = jev("onsite", 0.99)
		slots["role_fit"] = decide.SlotReading{Reading: decide.Failed}
		st, _, semantic := p.evaluate(decide.Answer{Backend: "d1-ultra", Slots: slots}, "")
		if st != posting.Dropped || semantic {
			t.Fatalf("got (%s, semantic=%v), want (dropped, semantic=false)", st, semantic)
		}
	})
}

func TestReadCacheRejectsFailedAndIncompleteRequiredSlots(t *testing.T) {
	samePosts := func(t *testing.T, l ledger.Ledger, prefix string) (posting.Posting, posting.Posting) {
		t.Helper()
		p1 := ghPost(t, prefix+"1", "identical job description for cache test")
		p2 := ghPost(t, prefix+"2", "identical job description for cache test")
		p1.Title, p2.Title = "Software Engineer", "Software Engineer"
		for _, p := range []posting.Posting{p1, p2} {
			if err := l.Append(ctx, ledger.Event{V: ledger.SchemaVersion, At: t0, Key: p.Key, Status: posting.Live, Posting: &p}); err != nil {
				t.Fatal(err)
			}
		}
		return p1, p2
	}

	t.Run("in-memory cache rejects failed unruled slot", func(t *testing.T) {
		l := openLedger(t)
		p1, p2 := samePosts(t, l, "fail-")
		ft := &fakeTriager{ans: decide.Answer{Backend: "d1-ultra", Slots: map[string]decide.SlotReading{
			"remote":   jev("remote", 0.99),
			"role_fit": {Reading: decide.Failed, Detail: "invalid option"},
		}}}
		r := &Runner{
			Ledger: l, Triager: ft, Policy: policy,
			SkipScoring: true, SkipExplain: true,
			Funnel: Funnel{Cache: NewReadCache(), ModelID: "m1"},
			Now:    func() time.Time { return t0.Add(time.Minute) },
		}
		if err := r.Advance(ctx, p1.Key); err != nil {
			t.Fatal(err)
		}
		if err := r.Advance(ctx, p2.Key); err != nil {
			t.Fatal(err)
		}
		if ft.calls != 2 {
			t.Fatalf("triager calls = %d, want 2 (failed unruled slot must not be cached)", ft.calls)
		}
		if got := rec(t, l, p1.Key); got.Annotations[ledger.AnnTriageUnsure] == "" {
			t.Fatalf("p1 missing triage.unsure annotation: %v", got.Annotations)
		}
		if got := rec(t, l, p2.Key); got.Annotations[AnnTriageInheritedFrom] != "" {
			t.Fatalf("p2 unexpectedly inherited failed reading from %q", got.Annotations[AnnTriageInheritedFrom])
		}
	})

	t.Run("in-memory cache rejects abstained required slot", func(t *testing.T) {
		l := openLedger(t)
		p1, p2 := samePosts(t, l, "req-")
		reqPolicy := DropPolicy{
			Rules:         policy.Rules,
			RequiredSlots: []string{"role_fit"},
			OpenRouter:    policy.OpenRouter,
		}
		ft := &fakeTriager{ans: decide.Answer{Backend: "d1-ultra", Slots: map[string]decide.SlotReading{
			"remote":   jev("remote", 0.99),
			"role_fit": {Reading: decide.Abstained},
		}}}
		r := &Runner{
			Ledger: l, Triager: ft, Policy: reqPolicy,
			SkipScoring: true, SkipExplain: true,
			Funnel: Funnel{Cache: NewReadCache(), ModelID: "m1"},
			Now:    func() time.Time { return t0.Add(time.Minute) },
		}
		if err := r.Advance(ctx, p1.Key); err != nil {
			t.Fatal(err)
		}
		if err := r.Advance(ctx, p2.Key); err != nil {
			t.Fatal(err)
		}
		if ft.calls != 2 {
			t.Fatalf("triager calls = %d, want 2 (abstained required slot must not be cached)", ft.calls)
		}
		if got := rec(t, l, p1.Key); got.Annotations[ledger.AnnTriageUnsure] == "" {
			t.Fatalf("p1 missing triage.unsure annotation: %v", got.Annotations)
		}
		if got := rec(t, l, p2.Key); got.Annotations[AnnTriageInheritedFrom] != "" {
			t.Fatalf("p2 unexpectedly inherited incomplete reading from %q", got.Annotations[AnnTriageInheritedFrom])
		}
	})

	t.Run("in-memory cache rejects dropped answer with failed unruled slot", func(t *testing.T) {
		l := openLedger(t)
		p1, p2 := samePosts(t, l, "dropfail-")
		ft := &fakeTriager{ans: decide.Answer{Backend: "d1-ultra", Slots: map[string]decide.SlotReading{
			"remote":   jev("onsite", 0.99),
			"role_fit": {Reading: decide.Failed},
		}}}
		r := &Runner{
			Ledger: l, Triager: ft, Policy: policy,
			SkipScoring: true, SkipExplain: true,
			Funnel: Funnel{Cache: NewReadCache(), ModelID: "m1"},
			Now:    func() time.Time { return t0.Add(time.Minute) },
		}
		if err := r.Advance(ctx, p1.Key); err != nil {
			t.Fatal(err)
		}
		if err := r.Advance(ctx, p2.Key); err != nil {
			t.Fatal(err)
		}
		if ft.calls != 2 {
			t.Fatalf("triager calls = %d, want 2 (dropped answer with failed slot must not be cached)", ft.calls)
		}
	})

	t.Run("ledger-seeded ReadCache rejects pre-existing failed slot record", func(t *testing.T) {
		l := openLedger(t)
		p1 := ghPost(t, "seed1", "identical job description for seeded failed test")
		p2 := ghPost(t, "seed2", "identical job description for seeded failed test")
		p1.Title, p2.Title = "Software Engineer", "Software Engineer"
		// Simulate a historical record triaged before the fix: status Triaged,
		// no triage.unsure, but role_fit.reading == "failed".
		if err := l.Append(ctx, ledger.Event{
			V: ledger.SchemaVersion, At: t0, Key: p1.Key, Status: posting.Triaged, Posting: &p1,
			Annotations: map[string]string{
				"triage.backend":          "d1-ultra",
				AnnTriageModel:            "m1",
				"triage.remote":           "remote",
				"triage.remote.reading":   "answered",
				"triage.role_fit.reading": "failed",
			},
		}); err != nil {
			t.Fatal(err)
		}
		if err := l.Append(ctx, ledger.Event{
			V: ledger.SchemaVersion, At: t0, Key: p2.Key, Status: posting.Live, Posting: &p2,
		}); err != nil {
			t.Fatal(err)
		}

		// inheritable itself must reject the historical failed record.
		if inheritable(rec(t, l, p1.Key), "m1") {
			t.Fatal("inheritable returned true for record with failed primary slot")
		}

		ft := &fakeTriager{ans: decide.Answer{Backend: "d1-ultra", Slots: map[string]decide.SlotReading{
			"remote":   jev("remote", 0.99),
			"role_fit": {Reading: decide.Answered, Value: "strong_fit"},
		}}}
		r := &Runner{
			Ledger: l, Triager: ft, Policy: policy,
			SkipScoring: true, SkipExplain: true,
			Funnel: Funnel{Cache: NewReadCache(), ModelID: "m1"},
			Now:    func() time.Time { return t0.Add(time.Minute) },
		}
		if err := r.Advance(ctx, p2.Key); err != nil {
			t.Fatal(err)
		}
		if ft.calls != 1 {
			t.Fatalf("triager calls = %d, want 1 (must not inherit historical failed record)", ft.calls)
		}
		if got := rec(t, l, p2.Key); got.Annotations[AnnTriageInheritedFrom] != "" {
			t.Fatalf("p2 unexpectedly inherited from %q", got.Annotations[AnnTriageInheritedFrom])
		}
	})

	t.Run("structural NotAsked on required slot is still cached", func(t *testing.T) {
		l := openLedger(t)
		p1, p2 := samePosts(t, l, "struct-")
		reqPolicy := DropPolicy{
			Rules:         policy.Rules,
			RequiredSlots: []string{"role_fit", "domain_fit"},
			OpenRouter:    policy.OpenRouter,
		}
		ft := &fakeTriager{ans: decide.Answer{Backend: "d1-ultra", Slots: map[string]decide.SlotReading{
			"remote":     jev("remote", 0.99),
			"role_fit":   {Reading: decide.Answered, Value: "strong_fit"},
			"domain_fit": {Reading: decide.NotAsked, NotAskedReason: decide.ReasonNotServed, Detail: "not_served"},
		}}}
		r := &Runner{
			Ledger: l, Triager: ft, Policy: reqPolicy,
			SkipScoring: true, SkipExplain: true,
			Funnel: Funnel{Cache: NewReadCache(), ModelID: "m1"},
			Now:    func() time.Time { return t0.Add(time.Minute) },
		}
		if err := r.Advance(ctx, p1.Key); err != nil {
			t.Fatal(err)
		}
		if err := r.Advance(ctx, p2.Key); err != nil {
			t.Fatal(err)
		}
		if ft.calls != 1 {
			t.Fatalf("triager calls = %d, want 1 (structural NotAsked on required slot should be cacheable)", ft.calls)
		}
		if got := rec(t, l, p2.Key); got.Annotations[AnnTriageInheritedFrom] != string(p1.Key) {
			t.Fatalf("p2 inherited_from = %q, want %q", got.Annotations[AnnTriageInheritedFrom], p1.Key)
		}
	})
}

func TestHasFailedSlotAndRetriageFailed(t *testing.T) {
	t.Run("HasFailedSlot predicate", func(t *testing.T) {
		cases := []struct {
			name string
			ann  map[string]string
			want bool
		}{
			{"primary failed slot", map[string]string{"triage.role_fit.reading": "failed", "triage.remote.reading": "answered"}, true},
			{"dotted slot failed", map[string]string{"triage.team.role_fit.reading": "failed"}, true},
			{"clean answered", map[string]string{"triage.role_fit.reading": "answered", "triage.remote.reading": "answered"}, false},
			{"abstained only", map[string]string{"triage.role_fit.reading": "abstained"}, false},
			{"refused only", map[string]string{"triage.role_fit.reading": "refused"}, false},
			{"unavailable only", map[string]string{"triage.role_fit.reading": "unavailable"}, false},
			{"structural not_asked only", map[string]string{"triage.domain_fit.reading": "not_asked", "triage.domain_fit.reason": "not_served"}, false},
			{"shadow failed ignored", map[string]string{"triage.role_fit.reading": "answered", "triage.role_fit.shadow_reading": "failed"}, false},
			{"empty annotations", nil, false},
		}
		for _, c := range cases {
			if got := HasFailedSlot(ledger.Record{Annotations: c.ann}); got != c.want {
				t.Errorf("%s: HasFailedSlot = %v, want %v", c.name, got, c.want)
			}
		}
	})

	t.Run("RetriageFailed dry-run, live reopen, includeDigested, and status bounds", func(t *testing.T) {
		l := openLedger(t)
		add := func(id string, st posting.Status, ann map[string]string) posting.Key {
			p := ghPost(t, id, "jd "+id)
			if err := l.Append(ctx, ledger.Event{V: ledger.SchemaVersion, At: t0, Key: p.Key, Status: st, Posting: &p, Annotations: ann}); err != nil {
				t.Fatal(err)
			}
			return p.Key
		}

		kTriaged := add("1", posting.Triaged, map[string]string{
			"triage.remote.reading":   "answered",
			"triage.role_fit.reading": "failed",
			ledger.AnnLCA:             "H1B-high",
			DescHashKey:               "hash-1",
		})
		kScored := add("2", posting.Scored, map[string]string{
			"triage.remote.reading":   "answered",
			"triage.role_fit.reading": "failed",
			ledger.AnnRank:            "0.75",
			ledger.AnnCoverage:        "0.80",
			ledger.AnnCategory:        "backend",
			ledger.AnnEmployer:        "tier1",
			DescHashKey:               "hash-2",
		})
		kExplained := add("3", posting.Explained, map[string]string{
			"triage.remote.reading":   "answered",
			"triage.role_fit.reading": "failed",
			ledger.AnnExplanation:     "stale note",
		})
		kUnsure := add("4", posting.Unsure, map[string]string{
			"triage.role_fit.reading": "failed",
			ledger.AnnTriageUnsure:    `slot "role_fit" failed`,
		})
		kDigested := add("5", posting.Digested, map[string]string{
			"triage.role_fit.reading": "failed",
			ledger.AnnExplanation:     "digested note",
		})
		// Non-reopenable statuses and non-matching records.
		kDropped := add("6", posting.Dropped, map[string]string{"triage.role_fit.reading": "failed"})
		kDead := add("7", posting.Dead, map[string]string{"triage.role_fit.reading": "failed"})
		kDup := add("8", posting.Duplicate, map[string]string{"triage.role_fit.reading": "failed"})
		kClean := add("9", posting.Explained, map[string]string{
			"triage.role_fit.reading":   "answered",
			"triage.domain_fit.reading": "not_asked",
			"triage.domain_fit.reason":  "not_served",
		})

		wantUndigested := []posting.Key{kTriaged, kScored, kExplained, kUnsure}

		// Dry run reports matching keys without mutating the ledger.
		dryKeys, err := RetriageFailed(ctx, l, t0.Add(time.Minute), false, true)
		if err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(dryKeys, wantUndigested) {
			t.Fatalf("dry-run keys = %v, want %v", dryKeys, wantUndigested)
		}
		for _, k := range wantUndigested {
			if rec(t, l, k).Status == posting.Live {
				t.Fatalf("dry-run mutated %s to Live", k)
			}
		}

		// Live run without includeDigested reopens only undigested retriageable records.
		liveKeys, err := RetriageFailed(ctx, l, t0.Add(2*time.Minute), false, false)
		if err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(liveKeys, wantUndigested) {
			t.Fatalf("live keys = %v, want %v", liveKeys, wantUndigested)
		}

		// Verify stale triage, scoring, category, and explanation annotations are
		// cleared while badges and description hashes are preserved.
		r1 := rec(t, l, kTriaged)
		if r1.Status != posting.Live || r1.Annotations["triage.role_fit.reading"] != "" || r1.Annotations[ledger.AnnLCA] != "H1B-high" || r1.Annotations[DescHashKey] != "hash-1" {
			t.Fatalf("kTriaged after reopen = %+v", r1)
		}
		r2 := rec(t, l, kScored)
		if r2.Status != posting.Live || r2.Annotations[ledger.AnnRank] != "" || r2.Annotations[ledger.AnnCoverage] != "" || r2.Annotations[ledger.AnnCategory] != "" || r2.Annotations[ledger.AnnEmployer] != "tier1" || r2.Annotations[DescHashKey] != "hash-2" {
			t.Fatalf("kScored after reopen = %+v", r2)
		}
		r3 := rec(t, l, kExplained)
		if r3.Status != posting.Live || r3.Annotations[ledger.AnnExplanation] != "" {
			t.Fatalf("kExplained after reopen = %+v", r3)
		}
		r4 := rec(t, l, kUnsure)
		if r4.Status != posting.Live || r4.Annotations[ledger.AnnTriageUnsure] != "" {
			t.Fatalf("kUnsure after reopen = %+v", r4)
		}

		// Digested, Dropped, Dead, Duplicate, and clean structural records stay untouched.
		if rec(t, l, kDigested).Status != posting.Digested {
			t.Fatalf("kDigested reopened without includeDigested")
		}
		for _, tc := range []struct {
			k  posting.Key
			st posting.Status
		}{
			{kDropped, posting.Dropped},
			{kDead, posting.Dead},
			{kDup, posting.Duplicate},
			{kClean, posting.Explained},
		} {
			if got := rec(t, l, tc.k).Status; got != tc.st {
				t.Fatalf("%s status = %s, want %s", tc.k, got, tc.st)
			}
		}

		// Live run with includeDigested reopens kDigested only (previous ones are already Live).
		digestedKeys, err := RetriageFailed(ctx, l, t0.Add(3*time.Minute), true, false)
		if err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(digestedKeys, []posting.Key{kDigested}) {
			t.Fatalf("includeDigested keys = %v, want [%s]", digestedKeys, kDigested)
		}
		if got := rec(t, l, kDigested); got.Status != posting.Live || got.Annotations[ledger.AnnExplanation] != "" {
			t.Fatalf("kDigested after includeDigested reopen = %+v", got)
		}
	})
}
