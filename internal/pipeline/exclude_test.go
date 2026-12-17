package pipeline

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/bharathvbcr/Vani/internal/ledger"
	"github.com/bharathvbcr/Vani/internal/posting"
	"github.com/bharathvbcr/decide"
)

// excludeTitle is a stand-in for config.Exclude.Match: titles containing
// "Intern" are excluded.
func excludeTitle(word string) func(posting.Posting) (string, bool) {
	return func(p posting.Posting) (string, bool) {
		if strings.Contains(p.Title, word) {
			return fmt.Sprintf("title matches %q", word), true
		}
		return "", false
	}
}

func excludeRunner(t *testing.T, titles ...string) (*Runner, *fakeTriager, *ledger.File, []posting.Key) {
	t.Helper()
	l := openLedger(t)
	var ps []posting.Posting
	for i, title := range titles {
		p := ghPost(t, fmt.Sprint(i+1), "jd text "+title)
		p.Title = title
		ps = append(ps, p)
	}
	if _, err := Reconcile(ctx, l, board, ps, t0); err != nil {
		t.Fatal(err)
	}
	keys := make([]posting.Key, len(ps))
	for i, p := range ps {
		keys[i] = p.Key
	}
	ft := &fakeTriager{ans: decide.Answer{Backend: "d1-ultra", Slots: map[string]decide.SlotReading{"role_fit": jev("strong_fit", 0.95)}}}
	r := &Runner{Ledger: l, Triager: ft, Scorer: fakeScorer{}, Explainer: fakeExplainer{text: "good fit"},
		Policy: DropPolicy{OpenRouter: "d1-ultra", Exclude: excludeTitle("Intern")}, Badger: fakeBadger{"Acme": "LCA 3"}, Now: func() time.Time { return t0 }}
	return r, ft, l, keys
}

// An excluded posting is dropped at triage with no backend asked, and the
// reason is recorded; others go through the backends as before.
func TestAdvanceDropsExcludedWithoutABackend(t *testing.T) {
	r, ft, l, keys := excludeRunner(t, "Software Engineer Intern", "Software Engineer")
	if err := r.Advance(ctx, keys[0]); err != nil {
		t.Fatal(err)
	}
	got := rec(t, l, keys[0])
	if got.Status != posting.Dropped || ft.calls != 0 {
		t.Fatalf("status %s, %d backend call(s)", got.Status, ft.calls)
	}
	if got.Annotations[AnnExcluded] != `excluded: title matches "Intern"` || got.Annotations["triage.backend"] != ExcludeBackend ||
		got.Annotations[ledger.AnnLCA] == "" || !Excluded(got) {
		t.Errorf("annotations %v", got.Annotations)
	}
	if err := r.Advance(ctx, keys[1]); err != nil {
		t.Fatal(err)
	}
	if got := rec(t, l, keys[1]); got.Status != posting.Explained || ft.calls != 1 || got.Annotations[AnnExcluded] != "" {
		t.Fatalf("kept posting: %s, %d call(s), %v", got.Status, ft.calls, got.Annotations)
	}
}

// Exclusions win over title readings: the reason is the exclusion's.
func TestEvaluatePostingExclusionFirst(t *testing.T) {
	p := DropPolicy{Rules: titleRules, ReadTitle: readsOn(map[string]TitleReading{"Staff": {Slot: "seniority", Value: "staff_plus"}}),
		Exclude: excludeTitle("Intern")}
	if a, why, ok := p.EvaluatePosting(posting.Posting{Title: "Staff Intern"}); !ok || a.Backend != ExcludeBackend || !strings.HasPrefix(why, "excluded: ") {
		t.Errorf("(%v, %q, %v)", a, why, ok)
	}
	if a, _, ok := p.EvaluatePosting(posting.Posting{Title: "Staff Engineer", Description: "Lead architecture."}); !ok || a.Backend != TitleBackend {
		t.Errorf("title reading: (%v, %v)", a, ok)
	}
	if _, _, ok := p.EvaluatePosting(posting.Posting{Title: "Engineer"}); ok {
		t.Error("dropped a posting nothing matches")
	}
	if (DropPolicy{}).Prefilters() || !(DropPolicy{Exclude: excludeTitle("x")}).Prefilters() {
		t.Error("Prefilters")
	}
}

// The run's pass drops kept postings an exclusion now matches (never a
// marked one, never a dead or duplicate one), reopens the ones it no longer
// matches, and a second pass changes nothing.
func TestApplyExclusionsDropsAndReopens(t *testing.T) {
	r, ft, l, keys := excludeRunner(t, "Engineer Intern", "Data Intern", "Engineer", "Marked Intern", "Gone Intern")
	// Everything is advanced before the owner adds the exclusion.
	r.Policy.Exclude = nil
	for _, k := range keys {
		if err := r.Advance(ctx, k); err != nil {
			t.Fatal(err)
		}
	}
	if err := l.Append(ctx, ledger.Event{V: ledger.SchemaVersion, At: t0, Key: keys[4], Status: posting.Dead, Reason: "gone"}); err != nil {
		t.Fatal(err)
	}
	if err := r.MarkDigested(ctx, keys[1:2]); err != nil {
		t.Fatal(err)
	}
	calls := ft.calls
	marked := func(k posting.Key) bool { return k == keys[3] }
	p := DropPolicy{Exclude: excludeTitle("Intern")}

	ch, err := ApplyExclusions(ctx, l, t0.Add(time.Hour), p, marked, nil, nil)
	if err != nil || len(ch.Drop) != 2 || len(ch.Reopen) != 0 {
		t.Fatalf("first pass: %+v (%v)", ch, err)
	}
	for _, k := range keys[:2] {
		got := rec(t, l, k)
		if !Excluded(got) || got.Annotations["triage.role_fit"] != "strong_fit" {
			t.Errorf("%s: %s %v (the model's reading is kept as evidence)", k, got.Status, got.Annotations)
		}
	}
	if rec(t, l, keys[2]).Status != posting.Explained || rec(t, l, keys[3]).Status != posting.Explained || rec(t, l, keys[4]).Status != posting.Dead {
		t.Error("the pass touched a posting it must not")
	}
	if ft.calls != calls {
		t.Error("the pass asked a backend")
	}

	ch, err = ApplyExclusions(ctx, l, t0.Add(2*time.Hour), p, marked, nil, nil)
	if err != nil || len(ch.Drop)+len(ch.Reopen) != 0 {
		t.Fatalf("second pass not a no-op: %+v (%v)", ch, err)
	}

	// The owner narrows the exclusion: "Data Intern" no longer matches and
	// returns to live with its triage forgotten and its badge kept.
	p.Exclude = excludeTitle("Engineer Intern")
	ch, err = ApplyExclusions(ctx, l, t0.Add(3*time.Hour), p, marked, nil, nil)
	if err != nil || len(ch.Reopen) != 1 || ch.Reopen[0].Key != keys[1] || len(ch.Drop) != 0 {
		t.Fatalf("narrowed: %+v (%v)", ch, err)
	}
	got := rec(t, l, keys[1])
	if got.Status != posting.Live || got.Annotations[AnnExcluded] != "" || got.Annotations["triage.role_fit"] != "" ||
		got.Annotations[ledger.AnnRank] != "" || got.Annotations[ledger.AnnLCA] == "" {
		t.Errorf("reopened: %s %v", got.Status, got.Annotations)
	}

	// With no exclusions at all, every excluded posting comes back.
	ch, err = ApplyExclusions(ctx, l, t0.Add(4*time.Hour), DropPolicy{}, marked, nil, nil)
	if err != nil || len(ch.Reopen) != 1 || ch.Reopen[0].Key != keys[0] {
		t.Fatalf("cleared: %+v (%v)", ch, err)
	}
}

// A posting dropped by a title reading or a model is not an exclusion's to
// reopen.
func TestApplyExclusionsLeavesOtherDrops(t *testing.T) {
	r, _, l, k := titleRunner(t, "Staff Software Engineer", titleRules)
	if err := r.Advance(ctx, k); err != nil || rec(t, l, k).Status != posting.Dropped {
		t.Fatal("setup")
	}
	ch, err := ApplyExclusions(ctx, l, t0.Add(time.Hour), DropPolicy{}, nil, nil, nil)
	if err != nil || len(ch.Reopen)+len(ch.Drop) != 0 || rec(t, l, k).Status != posting.Dropped {
		t.Fatalf("%+v (%v)", ch, err)
	}
}

// More postings than one batch carries are all dropped, in several writes.
func TestApplyExclusionsBatches(t *testing.T) {
	titles := make([]string, exclusionBatch+7)
	for i := range titles {
		titles[i] = fmt.Sprintf("Intern %d", i)
	}
	_, _, l, keys := excludeRunner(t, titles...)
	ch, err := ApplyExclusions(ctx, l, t0.Add(time.Hour), DropPolicy{Exclude: excludeTitle("Intern")}, nil, nil, nil)
	if err != nil || len(ch.Drop) != len(titles) {
		t.Fatalf("%d dropped (%v)", len(ch.Drop), err)
	}
	for _, k := range keys {
		if !Excluded(rec(t, l, k)) {
			t.Fatalf("%s not dropped", k)
		}
	}
}

func TestApplyExclusionsStopsOnCancel(t *testing.T) {
	_, _, l, keys := excludeRunner(t, "Intern")
	c, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := ApplyExclusions(c, l, t0, DropPolicy{Exclude: excludeTitle("Intern")}, nil, nil, nil); !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v", err)
	}
	if rec(t, l, keys[0]).Status != posting.Live {
		t.Error("a cancelled pass wrote")
	}
}

// A posting reopened by hand (retriage) that an exclusion still matches has
// its stale reason cleared only when triage keeps it; triage drops it again.
func TestAdvanceClearsAStaleExclusion(t *testing.T) {
	r, _, l, keys := excludeRunner(t, "Engineer")
	if err := l.Append(ctx, ledger.Event{V: ledger.SchemaVersion, At: t0, Key: keys[0], Status: posting.Live,
		Annotations: map[string]string{AnnExcluded: "excluded: old"}}); err != nil {
		t.Fatal(err)
	}
	if err := r.Advance(ctx, keys[0]); err != nil {
		t.Fatal(err)
	}
	if got := rec(t, l, keys[0]); got.Status != posting.Explained || got.Annotations[AnnExcluded] != "" {
		t.Fatalf("%s %v", got.Status, got.Annotations)
	}
}

func TestEvaluatePostingProtected(t *testing.T) {
	p := DropPolicy{
		Rules:     titleRules,
		ReadTitle: readsOn(map[string]TitleReading{"Staff": {Slot: "seniority", Value: "staff_plus"}}),
		Exclude:   excludeTitle("Intern"),
	}
	const key = posting.Key("gh:acme:1")
	const other = posting.Key("gh:acme:2")
	protectOne := func(k posting.Key) bool { return k == key }
	protectAll := func(posting.Key) bool { return true }
	staffDesc := "Requires 10+ years of engineering experience."

	// Nil protect matches EvaluatePosting: exclusion wins over title reading.
	if a, why, ok := p.EvaluatePostingProtected(key, posting.Posting{Title: "Staff Intern"}, nil); !ok || a.Backend != ExcludeBackend || !strings.HasPrefix(why, "excluded: ") {
		t.Errorf("nil protect: (%v, %q, %v)", a, why, ok)
	}
	// Non-matching protect still drops by exclusion and by title rule.
	if a, _, ok := p.EvaluatePostingProtected(other, posting.Posting{Title: "Engineer Intern"}, protectOne); !ok || a.Backend != ExcludeBackend {
		t.Errorf("unprotected exclusion: (%v, %v)", a, ok)
	}
	if a, _, ok := p.EvaluatePostingProtected(other, posting.Posting{Title: "Staff Engineer", Description: staffDesc}, protectOne); !ok || a.Backend != TitleBackend {
		t.Errorf("unprotected title: (%v, %v)", a, ok)
	}
	// Protected key bypasses exclusion, title rule, and combined matches.
	if a, why, ok := p.EvaluatePostingProtected(key, posting.Posting{Title: "Engineer Intern"}, protectOne); ok {
		t.Errorf("protected exclusion-only dropped: (%v, %q, %v)", a, why, ok)
	}
	if a, why, ok := p.EvaluatePostingProtected(key, posting.Posting{Title: "Staff Engineer", Description: staffDesc}, protectOne); ok {
		t.Errorf("protected title-only dropped: (%v, %q, %v)", a, why, ok)
	}
	if a, why, ok := p.EvaluatePostingProtected(key, posting.Posting{Title: "Staff Intern", Description: staffDesc}, protectOne); ok {
		t.Errorf("protected exclusion+title dropped: (%v, %q, %v)", a, why, ok)
	}
	// Fail-open protect (all keys true) never drops any key on exclusions or title rules.
	if _, _, ok := p.EvaluatePostingProtected(other, posting.Posting{Title: "Engineer Intern"}, protectAll); ok {
		t.Error("fail-open protect dropped exclusion-only posting")
	}
	if _, _, ok := p.EvaluatePostingProtected(other, posting.Posting{Title: "Staff Intern", Description: staffDesc}, protectAll); ok {
		t.Error("fail-open protect dropped exclusion+title posting")
	}
	if _, _, ok := p.EvaluatePostingProtected(other, posting.Posting{Title: "Staff Engineer", Description: staffDesc}, protectAll); ok {
		t.Error("fail-open protect dropped title-only posting")
	}
}

func TestEvaluatePostingWithProtection(t *testing.T) {
	p := DropPolicy{
		Rules:     titleRules,
		ReadTitle: readsOn(map[string]TitleReading{"Staff": {Slot: "seniority", Value: "staff_plus"}}),
		Exclude:   excludeTitle("Intern"),
	}
	staffDesc := "Requires 10+ years of engineering experience."

	// Unprotected exclusion drop.
	out := p.EvaluatePostingWithProtection(posting.Posting{Title: "Engineer Intern"}, ProtectionNone)
	if !out.Dropped || out.Bypassed || out.Answer.Backend != ExcludeBackend || !strings.HasPrefix(out.Reason, "excluded: ") {
		t.Fatalf("unprotected exclude = %+v", out)
	}
	// Unprotected title drop.
	out = p.EvaluatePostingWithProtection(posting.Posting{Title: "Staff Engineer", Description: staffDesc}, ProtectionNone)
	if !out.Dropped || out.Bypassed || out.Answer.Backend != TitleBackend || out.Reason == "" {
		t.Fatalf("unprotected title = %+v", out)
	}
	// Marked exclusion bypass.
	out = p.EvaluatePostingWithProtection(posting.Posting{Title: "Engineer Intern"}, ProtectionMarked)
	if out.Dropped || !out.Bypassed || out.Protection != ProtectionMarked || out.BypassedBackend != ExcludeBackend || !strings.HasPrefix(out.BypassedReason, "excluded: ") {
		t.Fatalf("marked exclude bypass = %+v", out)
	}
	// Marked title bypass.
	out = p.EvaluatePostingWithProtection(posting.Posting{Title: "Staff Engineer", Description: staffDesc}, ProtectionMarked)
	if out.Dropped || !out.Bypassed || out.Protection != ProtectionMarked || out.BypassedBackend != TitleBackend || out.BypassedReason == "" {
		t.Fatalf("marked title bypass = %+v", out)
	}
	// Fail-open title bypass.
	out = p.EvaluatePostingWithProtection(posting.Posting{Title: "Staff Engineer", Description: staffDesc}, ProtectionFailOpen)
	if out.Dropped || !out.Bypassed || out.Protection != ProtectionFailOpen || out.BypassedBackend != TitleBackend || out.BypassedReason == "" {
		t.Fatalf("fail-open title bypass = %+v", out)
	}
	// Protected posting matching no rule reports neither dropped nor bypassed.
	out = p.EvaluatePostingWithProtection(posting.Posting{Title: "Software Engineer", Description: staffDesc}, ProtectionMarked)
	if out.Dropped || out.Bypassed || out.Protection != ProtectionMarked {
		t.Fatalf("marked clean posting = %+v", out)
	}
}

func TestAdvanceRespectsProtect(t *testing.T) {
	t.Run("marked posting bypasses both exclusions and title rules with bypass annotations", func(t *testing.T) {
		r, ft, l, keys := excludeRunner(t, "Engineer Intern", "Marked Engineer Intern", "Marked Staff Engineer")
		r.Policy.Rules = titleRules
		r.Policy.ReadTitle = readsOn(map[string]TitleReading{"Staff": {Slot: "seniority", Value: "staff_plus"}})
		r.Funnel.FailOpen = &FailOpen{}
		r.ProtectMode = func(k posting.Key) ProtectionMode {
			if k == keys[1] || k == keys[2] {
				return ProtectionMarked
			}
			return ProtectionNone
		}

		for _, k := range keys {
			if err := r.Advance(ctx, k); err != nil {
				t.Fatalf("advance %s: %v", k, err)
			}
		}
		// Unmarked excluded posting drops with AnnExcluded without backend calls.
		unmarked := rec(t, l, keys[0])
		if unmarked.Status != posting.Dropped || !Excluded(unmarked) || unmarked.Annotations["triage.backend"] != ExcludeBackend {
			t.Errorf("unmarked excluded: status=%s ann=%v", unmarked.Status, unmarked.Annotations)
		}
		// Marked exclusion-only posting advances through triage backends with exclude bypass annotations.
		marked := rec(t, l, keys[1])
		if marked.Status != posting.Explained || Excluded(marked) || marked.Annotations[AnnExcluded] != "" {
			t.Errorf("marked exclusion-only: status=%s ann=%v", marked.Status, marked.Annotations)
		}
		if marked.Annotations[AnnPrefilterBypassed] != string(ProtectionMarked) ||
			marked.Annotations[AnnPrefilterBypassedBackend] != ExcludeBackend ||
			!strings.HasPrefix(marked.Annotations[AnnPrefilterBypassedReason], "excluded: ") {
			t.Errorf("marked exclusion bypass annotations missing: %v", marked.Annotations)
		}
		// Marked title-matching posting also advances through triage backends with title bypass annotations.
		markedTitle := rec(t, l, keys[2])
		if markedTitle.Status != posting.Explained || Excluded(markedTitle) || markedTitle.Annotations[AnnExcluded] != "" {
			t.Errorf("marked title: status=%s ann=%v", markedTitle.Status, markedTitle.Annotations)
		}
		if markedTitle.Annotations[AnnPrefilterBypassed] != string(ProtectionMarked) ||
			markedTitle.Annotations[AnnPrefilterBypassedBackend] != TitleBackend ||
			markedTitle.Annotations[AnnPrefilterBypassedReason] == "" {
			t.Errorf("marked title bypass annotations missing: %v", markedTitle.Annotations)
		}
		if ft.calls != 2 {
			t.Errorf("backend calls = %d, want 2 (both marked postings)", ft.calls)
		}
		if fo := r.Funnel.FailOpen.Counts(); fo.MarksUnreadableExclude != 0 || fo.MarksUnreadableTitle != 0 {
			t.Errorf("marked bypass must not increment fail-open counters: %+v", fo)
		}
	})

	t.Run("fail-open protect drops zero postings and records fail-open bypass counters", func(t *testing.T) {
		r, ft, l, keys := excludeRunner(t, "Engineer Intern", "Staff Intern", "Staff Engineer")
		r.Policy.Rules = titleRules
		r.Policy.ReadTitle = readsOn(map[string]TitleReading{"Staff": {Slot: "seniority", Value: "staff_plus"}})
		r.Funnel.FailOpen = &FailOpen{}
		r.ProtectMode = func(posting.Key) ProtectionMode { return ProtectionFailOpen }

		for _, k := range keys {
			if err := r.Advance(ctx, k); err != nil {
				t.Fatalf("advance %s: %v", k, err)
			}
		}
		for _, k := range keys {
			got := rec(t, l, k)
			if got.Status != posting.Explained || Excluded(got) || got.Annotations[AnnExcluded] != "" {
				t.Errorf("%s: status=%s ann=%v, want Explained without AnnExcluded", k, got.Status, got.Annotations)
			}
			if got.Annotations[AnnPrefilterBypassed] != string(ProtectionFailOpen) {
				t.Errorf("%s: bypass mode = %q, want fail_open", k, got.Annotations[AnnPrefilterBypassed])
			}
		}
		if got := rec(t, l, keys[0]); got.Annotations[AnnPrefilterBypassedBackend] != ExcludeBackend {
			t.Errorf("keys[0] bypass backend = %q, want %q", got.Annotations[AnnPrefilterBypassedBackend], ExcludeBackend)
		}
		if got := rec(t, l, keys[2]); got.Annotations[AnnPrefilterBypassedBackend] != TitleBackend {
			t.Errorf("keys[2] bypass backend = %q, want %q", got.Annotations[AnnPrefilterBypassedBackend], TitleBackend)
		}
		if ft.calls != 3 {
			t.Errorf("backend calls = %d, want 3", ft.calls)
		}
		fo := r.Funnel.FailOpen.Counts()
		if fo.MarksUnreadableExclude != 2 || fo.MarksUnreadableTitle != 1 {
			t.Errorf("fail-open counts = %+v, want MarksUnreadableExclude=2 MarksUnreadableTitle=1", fo)
		}
	})
}

func TestAdvanceShortDescriptionRespectsProtect(t *testing.T) {
	l := openLedger(t)
	mgrRules := []DropRule{{Slot: "seniority", Values: []string{"manager"}, MinOpenRouterProb: 0.9}}
	keys := []posting.Key{"gh:acme:1", "gh:acme:2", "gh:acme:3"}
	titles := []string{"Engineering Manager", "Engineering Manager", "Engineering Manager"}
	for i, k := range keys {
		p := posting.Posting{Key: k, ATS: posting.Greenhouse, Company: "Acme", Title: titles[i], Description: ""}
		if err := l.Append(ctx, ledger.Event{V: ledger.SchemaVersion, At: t0, Key: k, Status: posting.Live, Posting: &p}); err != nil {
			t.Fatal(err)
		}
	}
	ft := &fakeTriager{ans: decide.Answer{Backend: "d1-ultra", Slots: map[string]decide.SlotReading{"role_fit": jev("strong_fit", 0.95)}}}
	fo := &FailOpen{}
	r := &Runner{
		Ledger:      l,
		Triager:     ft,
		SkipScoring: true,
		SkipExplain: true,
		Now:         func() time.Time { return t0 },
		Policy: DropPolicy{
			Rules:     mgrRules,
			ReadTitle: readsOn(map[string]TitleReading{"Manager": {Slot: "seniority", Value: "manager"}}),
		},
		Funnel: Funnel{FailOpen: fo},
		ProtectMode: func(k posting.Key) ProtectionMode {
			switch k {
			case keys[1]:
				return ProtectionMarked
			case keys[2]:
				return ProtectionFailOpen
			default:
				return ProtectionNone
			}
		},
	}

	for _, k := range keys {
		if err := r.Advance(ctx, k); err != nil {
			t.Fatalf("advance %s: %v", k, err)
		}
	}
	// Unprotected short-description title match drops without calling backends.
	if got := rec(t, l, keys[0]); got.Status != posting.Dropped || got.Annotations["triage.backend"] != TitleBackend {
		t.Errorf("unprotected short-desc title: status=%s ann=%v", got.Status, got.Annotations)
	}
	// Marked short-description title match is kept (Unsure -> Explained with SkipScoring/SkipExplain) with bypass annotations.
	marked := rec(t, l, keys[1])
	if marked.Status == posting.Dropped ||
		marked.Annotations[AnnTriageSkipped] != CauseEmptyDescription ||
		marked.Annotations[AnnPrefilterBypassed] != string(ProtectionMarked) ||
		marked.Annotations[AnnPrefilterBypassedBackend] != TitleBackend {
		t.Errorf("marked short-desc title: status=%s ann=%v", marked.Status, marked.Annotations)
	}
	// Fail-open short-description title match is kept with fail_open bypass annotations and FailOpen counter.
	failOpen := rec(t, l, keys[2])
	if failOpen.Status == posting.Dropped ||
		failOpen.Annotations[AnnTriageSkipped] != CauseEmptyDescription ||
		failOpen.Annotations[AnnPrefilterBypassed] != string(ProtectionFailOpen) ||
		failOpen.Annotations[AnnPrefilterBypassedBackend] != TitleBackend {
		t.Errorf("fail-open short-desc title: status=%s ann=%v", failOpen.Status, failOpen.Annotations)
	}
	if ft.calls != 0 {
		t.Errorf("short description must not call triager backends, got %d", ft.calls)
	}
	gotFO := fo.Counts()
	if gotFO.EmptyDescription != 2 || gotFO.MarksUnreadableTitle != 1 {
		t.Errorf("fail-open counts = %+v, want EmptyDescription=2 MarksUnreadableTitle=1", gotFO)
	}
}
