package pipeline

import (
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/bharathvbcr/Vani/internal/expyears"
	"github.com/bharathvbcr/Vani/internal/ledger"
	"github.com/bharathvbcr/Vani/internal/posting"
	"github.com/bharathvbcr/decide"
)

func staffGuardPolicy() DropPolicy {
	return DropPolicy{
		OpenRouter: "d1-ultra",
		Rules:      titleRules,
		Exclude:    excludeTitle("Intern"),
		ReadTitle: readsOn(map[string]TitleReading{
			"Staff":   {Slot: "seniority", Value: "staff_plus"},
			"Manager": {Slot: "seniority", Value: "manager"},
			"Sales":   {Slot: "role_fit", Value: "mismatch_domain"},
		}),
	}
}

func TestListedDropsStaffGuard(t *testing.T) {
	p := staffGuardPolicy()
	plain := p.ListedDrops()
	var recorded []string
	recDrop := p.ListedDropsRecorded(func(post posting.Posting, rule string) {
		recorded = append(recorded, post.Title+"="+rule)
	})

	cases := []struct {
		name string
		post posting.Posting
		want bool
	}{
		{"staff only empty desc abstains", posting.Posting{Title: "Member of Data Staff"}, false},
		{"staff only whitespace desc abstains", posting.Posting{Title: "Staff Software Engineer", Description: " \t\n "}, false},
		{"excluded title drops", posting.Posting{Title: "Staff Software Engineer Intern"}, true},
		{"manager title drops", posting.Posting{Title: "Engineering Manager"}, true},
		{"sales title drops", posting.Posting{Title: "Sales Lead"}, true},
		{"duplicate staff plus sales drops on sales", posting.Posting{Title: "Staff Sales Lead"}, true},
		{"duplicate staff plus manager drops on manager", posting.Posting{Title: "Staff Engineering Manager"}, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := plain(tc.post); got != tc.want {
				t.Errorf("ListedDrops(%q) = %v, want %v", tc.post.Title, got, tc.want)
			}
			if got := recDrop(tc.post); got != tc.want {
				t.Errorf("ListedDropsRecorded(%q) = %v, want %v", tc.post.Title, got, tc.want)
			}
		})
	}
	for _, entry := range recorded {
		if strings.Contains(entry, "staff_plus") {
			t.Errorf("staff_plus was recorded as a listing-time drop: %v", recorded)
		}
	}
}

func TestEvaluateTitleStaffAdversarial(t *testing.T) {
	p := staffGuardPolicy()
	oversizedPrefix := strings.Repeat("a", expyears.MaxScanBytes+128)

	cases := []struct {
		name      string
		title     string
		desc      string
		wantDrop  bool
		wantSub   string
		noStaffSl bool
	}{
		{"empty desc abstains on staff", "Staff Software Engineer", "", false, "", false},
		{"whitespace desc abstains on staff", "Staff Software Engineer", " \t\r\n ", false, "", false},
		{"below staff years abstains", "Member of Data Staff", "Requires 4+ years of experience.", false, "", false},
		{"7 years drops", "Staff Software Engineer", "Requires 7+ years of experience.", true, `title matched "Staff"`, false},
		{"no year figure drops", "Staff Software Engineer", "Build distributed backend services.", true, `title matched "Staff"`, false},
		{"non-requirement date ignored", "Staff Software Engineer", "Founded 10 years ago. Over the past 3 years we grew.", true, `title matched "Staff"`, false},
		{"malformed year counts ignored", "Staff Software Engineer", "0 years required, 99 years of company heritage.", true, `title matched "Staff"`, false},
		{"below staff inside MaxScanBytes abstains", "Member of Technical Staff", "3+ years of experience. " + oversizedPrefix, false, "", false},
		{"below staff past MaxScanBytes ignored", "Staff Software Engineer", oversizedPrefix + " 3+ years of experience.", true, `title matched "Staff"`, false},
		{"duplicate staff and non-staff with empty desc drops non-staff", "Staff Sales Lead", "", true, `title matched "Sales"`, true},
		{"duplicate staff and manager with whitespace desc drops manager", "Staff Engineering Manager", "   \n", true, `title matched "Manager"`, true},
		{"duplicate staff and sales with 3 years drops sales", "Staff Sales Lead", "3+ years of experience", true, `title matched "Sales"`, true},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			a, reason, dropped := p.EvaluateTitle(tc.title, tc.desc)
			if dropped != tc.wantDrop {
				t.Fatalf("dropped = %v (reason %q), want %v", dropped, reason, tc.wantDrop)
			}
			if tc.wantSub != "" && !strings.Contains(reason, tc.wantSub) {
				t.Fatalf("reason = %q, want substring %q", reason, tc.wantSub)
			}
			if tc.noStaffSl && a.Slots["seniority"].Value == expyears.ValueStaff {
				t.Fatalf("abstained staff_plus reading leaked into answer slots: %+v", a.Slots)
			}
		})
	}
}

func TestRunnerReadShortDescriptionStaffGuard(t *testing.T) {
	newRunner := func(t *testing.T, title, desc string) (*Runner, *fakeTriager, *ledger.File, posting.Key) {
		t.Helper()
		l := openLedger(t)
		p := ghPost(t, "1", desc)
		p.Title = title
		if _, err := Reconcile(ctx, l, board, []posting.Posting{p}, t0); err != nil {
			t.Fatal(err)
		}
		ft := &fakeTriager{ans: decide.Answer{Backend: "d1-ultra", Slots: map[string]decide.SlotReading{
			"seniority": jev("mid", 0.95), "role_fit": jev("strong_fit", 0.95),
		}}}
		r := &Runner{
			Ledger:    l,
			Triager:   ft,
			Scorer:    fakeScorer{},
			Explainer: fakeExplainer{text: "ok"},
			Policy:    staffGuardPolicy(),
			Now:       func() time.Time { return t0.Add(time.Minute) },
			Funnel:    Funnel{MinDescriptionRunes: 40, FailOpen: &FailOpen{}},
		}
		return r, ft, l, p.Key
	}

	for _, tc := range []struct {
		name string
		desc string
	}{
		{"empty description", ""},
		{"whitespace description", "   \n\t  "},
		{"below MinDescriptionRunes", "Short stub description."},
	} {
		t.Run("staff fails open on "+tc.name, func(t *testing.T) {
			r, ft, l, k := newRunner(t, "Staff Software Engineer", tc.desc)
			res, err := r.read(ctx, k, rec(t, l, k))
			if err != nil {
				t.Fatal(err)
			}
			if ft.calls != 0 {
				t.Fatalf("read called triager %d times, want 0", ft.calls)
			}
			if res.status != posting.Unsure {
				t.Fatalf("read status = %s, want %s", res.status, posting.Unsure)
			}
			if res.ann[AnnTriageSkipped] != CauseEmptyDescription {
				t.Fatalf("read AnnTriageSkipped = %q, want %q", res.ann[AnnTriageSkipped], CauseEmptyDescription)
			}
			if err := r.Advance(ctx, k); err != nil {
				t.Fatal(err)
			}
			if ft.calls != 0 {
				t.Fatalf("Advance called triager %d times, want 0", ft.calls)
			}
			got := rec(t, l, k)
			if got.Status == posting.Dropped {
				t.Fatalf("Advance dropped staff posting with thin description: %+v", got)
			}
			if got.Annotations[AnnTriageSkipped] != CauseEmptyDescription {
				t.Fatalf("Advance AnnTriageSkipped = %q, want %q", got.Annotations[AnnTriageSkipped], CauseEmptyDescription)
			}
		})
	}

	// Non-staff title drops and exclusions still drop before descriptionTooShort.
	for _, tc := range []struct {
		name        string
		title       string
		wantBackend string
	}{
		{"exclusion with thin desc drops", "Staff Software Engineer Intern", ExcludeBackend},
		{"manager title with thin desc drops", "Engineering Manager", TitleBackend},
		{"sales title with thin desc drops", "Sales Lead", TitleBackend},
		{"staff plus sales with thin desc drops on sales", "Staff Sales Lead", TitleBackend},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r, ft, l, k := newRunner(t, tc.title, "Short stub.")
			if err := r.Advance(ctx, k); err != nil {
				t.Fatal(err)
			}
			if ft.calls != 0 {
				t.Fatalf("triager called %d times, want 0", ft.calls)
			}
			got := rec(t, l, k)
			if got.Status != posting.Dropped {
				t.Fatalf("status = %s, want %s", got.Status, posting.Dropped)
			}
			if got.Annotations["triage.backend"] != tc.wantBackend {
				t.Fatalf("triage.backend = %q, want %q", got.Annotations["triage.backend"], tc.wantBackend)
			}
		})
	}
}

func TestRunnerReadModelStaffGuardFreshAndCached(t *testing.T) {
	descUnder7 := "Build distributed data pipelines and backend APIs. Requires 4+ years of software engineering experience."
	descOver7 := "Lead platform architecture across teams. Requires 10+ years of software engineering experience."
	staffModelAns := staffAns(0.96)

	t.Run("fresh model staff_plus kept when below 7 years and annotation preserved", func(t *testing.T) {
		l := openLedger(t)
		p := ghPost(t, "1", descUnder7)
		p.Title = "Member of Data Staff"
		if _, err := Reconcile(ctx, l, board, []posting.Posting{p}, t0); err != nil {
			t.Fatal(err)
		}
		ft := &fakeTriager{ans: staffModelAns}
		r := &Runner{
			Ledger:    l,
			Triager:   ft,
			Scorer:    fakeScorer{},
			Explainer: fakeExplainer{text: "good fit"},
			Policy:    staffGuardPolicy(),
			Now:       func() time.Time { return t0.Add(time.Minute) },
			Funnel:    Funnel{ModelID: reviewModelID},
		}
		if err := r.Advance(ctx, p.Key); err != nil {
			t.Fatal(err)
		}
		if ft.calls != 1 {
			t.Fatalf("triager calls = %d, want 1", ft.calls)
		}
		got := rec(t, l, p.Key)
		if got.Status != posting.Explained {
			t.Fatalf("status = %s, want %s", got.Status, posting.Explained)
		}
		// Rule 7: stored annotation remains staff_plus.
		if got.Annotations["triage.seniority"] != expyears.ValueStaff {
			t.Fatalf("triage.seniority = %q, want %q", got.Annotations["triage.seniority"], expyears.ValueStaff)
		}
	})

	t.Run("fresh model staff_plus dropped when 7+ years", func(t *testing.T) {
		l := openLedger(t)
		p := ghPost(t, "1", descOver7)
		p.Title = "Software Engineer"
		if _, err := Reconcile(ctx, l, board, []posting.Posting{p}, t0); err != nil {
			t.Fatal(err)
		}
		ft := &fakeTriager{ans: staffModelAns}
		r := &Runner{
			Ledger:    l,
			Triager:   ft,
			Scorer:    fakeScorer{},
			Explainer: fakeExplainer{text: "good fit"},
			Policy:    pol(staffRules),
			Now:       func() time.Time { return t0.Add(time.Minute) },
		}
		if err := r.Advance(ctx, p.Key); err != nil {
			t.Fatal(err)
		}
		if got := rec(t, l, p.Key); got.Status != posting.Dropped {
			t.Fatalf("status = %s, want %s", got.Status, posting.Dropped)
		}
	})

	t.Run("cached model staff_plus kept when below 7 years and annotation preserved", func(t *testing.T) {
		l := openLedger(t)
		p1 := ghPost(t, "1", descUnder7)
		p1.Title = "Member of Data Staff"
		p2 := ghPost(t, "2", descUnder7)
		p2.Title = "Member of Data Staff"
		if _, err := Reconcile(ctx, l, board, []posting.Posting{p1, p2}, t0); err != nil {
			t.Fatal(err)
		}
		ft := &fakeTriager{ans: staffModelAns}
		cache := NewReadCache()
		r := &Runner{
			Ledger:    l,
			Triager:   ft,
			Scorer:    fakeScorer{},
			Explainer: fakeExplainer{text: "good fit"},
			Policy:    staffGuardPolicy(),
			Now:       func() time.Time { return t0.Add(time.Minute) },
			Funnel:    Funnel{ModelID: reviewModelID, Cache: cache},
		}
		if err := r.Advance(ctx, p1.Key); err != nil {
			t.Fatal(err)
		}
		if err := r.Advance(ctx, p2.Key); err != nil {
			t.Fatal(err)
		}
		if ft.calls != 1 {
			t.Fatalf("triager calls = %d, want 1 (second should inherit cache)", ft.calls)
		}
		got := rec(t, l, p2.Key)
		if got.Status != posting.Explained {
			t.Fatalf("p2 status = %s, want %s", got.Status, posting.Explained)
		}
		if got.Annotations["triage.seniority"] != expyears.ValueStaff {
			t.Fatalf("p2 triage.seniority = %q, want %q", got.Annotations["triage.seniority"], expyears.ValueStaff)
		}
		if got.Annotations[AnnTriageInheritedFrom] != string(p1.Key) {
			t.Fatalf("p2 inherited_from = %q, want %q", got.Annotations[AnnTriageInheritedFrom], p1.Key)
		}
	})
}

func TestDropCandidatesStaffGuardMatchesEvaluateForDescription(t *testing.T) {
	p := DropPolicy{
		OpenRouter: "d1-ultra",
		Rules: []DropRule{
			{Slot: "role_fit", Values: []string{"mismatch_domain"}, MinOpenRouterProb: 0.9},
			{Slot: "seniority", Values: []string{"staff_plus", "manager"}, MinOpenRouterProb: 0.9},
		},
	}
	ans := decide.Answer{
		Backend: "d1-ultra",
		Slots: map[string]decide.SlotReading{
			"seniority": jev("staff_plus", 0.96),
			"role_fit":  jev("strong_fit", 0.95),
		},
	}
	for _, tc := range []struct {
		name string
		desc string
		want []string
	}{
		{"below 7 years omits seniority", "Requires 4+ years of experience.", nil},
		{"5 years senior omits seniority", "Requires 5+ years of experience.", nil},
		{"7 years keeps seniority", "Requires 7+ years of experience.", []string{"seniority"}},
		{"no year figure keeps seniority", "Build distributed systems.", []string{"seniority"}},
		{"empty desc keeps seniority", "", []string{"seniority"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := p.DropCandidates(ans, tc.desc)
			if !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("DropCandidates = %v, want %v", got, tc.want)
			}
			st, _ := p.EvaluateForDescription(ans, tc.desc)
			if (len(got) > 0) != (st == posting.Dropped) {
				t.Fatalf("DropCandidates = %v but EvaluateForDescription = %s", got, st)
			}
		})
	}
}

func TestRetriagePolicyDropsModelStaffEvictedBody(t *testing.T) {
	recordModelDrop := func(t *testing.T, l ledger.Ledger, id, desc string, ans decide.Answer) posting.Key {
		t.Helper()
		p := ghPost(t, id, desc)
		p.Title = "Member of Technical Staff"
		if _, err := Reconcile(ctx, l, board, []posting.Posting{p}, t0); err != nil {
			t.Fatal(err)
		}
		ann := triageAnnotations(ans)
		ann[AnnTriageModel] = reviewModelID
		if err := l.Append(ctx, ledger.Event{
			V:           ledger.SchemaVersion,
			At:          t0.Add(time.Minute),
			Key:         p.Key,
			Status:      posting.Dropped,
			Annotations: ann,
			Reason:      `slot "seniority" = "staff_plus": d1-ultra p=0.950 >= 0.900`,
		}); err != nil {
			t.Fatal(err)
		}
		return p.Key
	}

	t.Run("reopens below 7 years and keeps 7+ years dropped", func(t *testing.T) {
		l := openLedger(t)
		kUnder := recordModelDrop(t, l, "under", "Requires 4+ years of engineering experience.", staffAns(0.95))
		kOver := recordModelDrop(t, l, "over", "Requires 10+ years of engineering experience.", staffAns(0.95))

		// Confirm both bodies are evicted in l.All().
		for _, r := range l.All() {
			if !r.BodyEvicted {
				t.Fatalf("setup: %s body not evicted in All()", r.Key)
			}
		}

		policy := pol(staffRules)
		got, err := RetriagePolicyDrops(ctx, l, t0.Add(time.Hour), policy, reviewScope(), false)
		if err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(got.Model, []posting.Key{kUnder}) {
			t.Fatalf("reopened model = %v, want [%s]", got.Model, kUnder)
		}
		if rec(t, l, kUnder).Status != posting.Triaged {
			t.Fatalf("kUnder status = %s, want %s", rec(t, l, kUnder).Status, posting.Triaged)
		}
		if rec(t, l, kUnder).Annotations["triage.seniority"] != expyears.ValueStaff {
			t.Fatalf("kUnder triage.seniority = %q, want %q", rec(t, l, kUnder).Annotations["triage.seniority"], expyears.ValueStaff)
		}
		if rec(t, l, kOver).Status != posting.Dropped {
			t.Fatalf("kOver status = %s, want %s", rec(t, l, kOver).Status, posting.Dropped)
		}
	})

	t.Run("unreadable evicted body stays dropped", func(t *testing.T) {
		f := openLedger(t)
		kBad := recordModelDrop(t, f, "bad", "Requires 4+ years of engineering experience.", staffAns(0.95))
		u := unreadableBody{File: f, bad: kBad}

		got, err := RetriagePolicyDrops(ctx, u, t0.Add(time.Hour), pol(staffRules), reviewScope(), false)
		if err != nil {
			t.Fatal(err)
		}
		if got.Returned() != 0 || got.Unreadable != 0 {
			t.Fatalf("unreadable evicted staff drop should be dropStays, got %+v", got)
		}
		if rec(t, f, kBad).Status != posting.Dropped {
			t.Fatalf("kBad status = %s, want %s", rec(t, f, kBad).Status, posting.Dropped)
		}
	})
}

// A stored staff_plus reading that the raw rules keep but the description
// turns into a dropped level (a senior/mid-only rule, a 4-year description)
// is not selected for a reopen: planning and the reopen event must agree, so
// RetriagePolicyDrops never reports a key it leaves Dropped.
func TestRetriagePolicyDropsStaffDescriptionAwarePlanning(t *testing.T) {
	l := openLedger(t)
	p := ghPost(t, "lower", "Requires 4+ years of engineering experience.")
	p.Title = "Member of Technical Staff"
	if _, err := Reconcile(ctx, l, board, []posting.Posting{p}, t0); err != nil {
		t.Fatal(err)
	}
	ann := triageAnnotations(staffAns(0.95))
	ann[AnnTriageModel] = reviewModelID
	if err := l.Append(ctx, ledger.Event{V: ledger.SchemaVersion, At: t0.Add(time.Minute), Key: p.Key,
		Status: posting.Dropped, Annotations: ann, Reason: "model drop"}); err != nil {
		t.Fatal(err)
	}
	lower := []DropRule{
		{Slot: "seniority", Values: []string{"senior", "mid", "manager"}, MinOpenRouterProb: 0.9},
		{Slot: "role_fit", Values: []string{"mismatch_domain"}, MinOpenRouterProb: 0.9},
	}
	if st, _ := pol(lower).EvaluateForDescription(staffAns(0.95), p.Description); st != posting.Dropped {
		t.Fatalf("setup: description-aware verdict = %s, want dropped", st)
	}
	got, err := RetriagePolicyDrops(ctx, l, t0.Add(time.Hour), pol(lower), reviewScope(), false)
	if err != nil {
		t.Fatal(err)
	}
	if got.Returned() != 0 {
		t.Fatalf("returned %+v, want nothing: the description-aware rule still drops it", got)
	}
	if s := rec(t, l, p.Key).Status; s != posting.Dropped {
		t.Fatalf("status = %s, want dropped", s)
	}
}

// Plus-sign company-history boilerplate and novel About Us longevity phrases
// must not cause EvaluateTitle or EvaluateForDescription to drop eligible
// roles that ask for fewer than StaffMinYears.
func TestDropPolicyKeepsPlusSignLongevityAndAboutUsPostings(t *testing.T) {
	p := DropPolicy{
		OpenRouter: "d1-ultra",
		Rules: []DropRule{
			{Slot: "seniority", Values: []string{"staff_plus"}, MinOpenRouterProb: 0.8},
		},
		ReadTitle: func(title string) []TitleReading {
			if title == "Staff Software Engineer" {
				return []TitleReading{{Slot: "seniority", Value: "staff_plus", Matched: "Staff"}}
			}
			return nil
		},
	}

	for _, tc := range []struct {
		name, desc string
	}{
		{"flat plus in business", "20+ years in business. 5+ years of Go."},
		{"flat plus serving", "15+ years serving enterprise teams. 5+ years of Kubernetes."},
		{"About Us novel phrase", "About Us\n30+ years on the market.\n\nRequirements\n5+ years of Go."},
		{"About Us leadership plus", "About Us\n20+ years of leadership in AI.\n\nRequirements\n4+ years of software engineering."},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, reason, dropped := p.EvaluateTitle("Staff Software Engineer", tc.desc); dropped {
				t.Fatalf("EvaluateTitle dropped eligible posting (%s): %s", tc.name, reason)
			}
			if st, reason := p.EvaluateForDescription(staffAns(0.95), tc.desc); st == posting.Dropped {
				t.Fatalf("EvaluateForDescription dropped eligible posting (%s): %s", tc.name, reason)
			}
		})
	}

	// About the Role with 8+ years of leadership is still dropped as staff_plus.
	aboutRole := "About the Role\n8+ years of leadership in engineering teams."
	if _, _, dropped := p.EvaluateTitle("Staff Software Engineer", aboutRole); !dropped {
		t.Fatal("EvaluateTitle failed to drop About the Role 8+ years of leadership")
	}
	if st, _ := p.EvaluateForDescription(staffAns(0.95), aboutRole); st != posting.Dropped {
		t.Fatalf("EvaluateForDescription = %s, want dropped for About the Role 8+ years of leadership", st)
	}
}
