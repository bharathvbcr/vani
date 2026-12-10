package pipeline

import (
	"strings"
	"testing"
	"time"

	"github.com/bharathvbcr/Vani/internal/expyears"
	"github.com/bharathvbcr/Vani/internal/ledger"
	"github.com/bharathvbcr/Vani/internal/posting"
	"github.com/bharathvbcr/decide"
)

func TestClassifyListedAndRecorded(t *testing.T) {
	reader := readsOn(map[string]TitleReading{
		"Staff":   {Slot: "seniority", Value: "staff_plus"},
		"Manager": {Slot: "seniority", Value: "manager"},
		"Sales":   {Slot: "role_fit", Value: "mismatch_domain"},
	})
	pol := DropPolicy{
		Rules:     titleRules,
		ReadTitle: reader,
		Exclude:   excludeTitle("Intern"),
	}

	var recorded []string
	classify := pol.ListedVerdictRecorded(func(p posting.Posting, rule string) {
		recorded = append(recorded, p.Title+":"+rule)
	})
	if classify == nil {
		t.Fatal("expected non-nil classifier")
	}

	cases := []struct {
		name string
		post posting.Posting
		want ListedVerdict
	}{
		{"regular", posting.Posting{Title: "Software Engineer"}, ListedKeep},
		{"staff_only_no_desc", posting.Posting{Title: "Member of Technical Staff"}, ListedDeferForDescription},
		{"staff_and_exclusion", posting.Posting{Title: "Staff Intern"}, ListedDrop},
		{"staff_and_non_staff_rule", posting.Posting{Title: "Staff Sales Lead"}, ListedDrop},
		{"manager_non_staff", posting.Posting{Title: "Engineering Manager"}, ListedDrop},
		{"staff_with_below_years_desc", posting.Posting{Title: "Staff Engineer", Description: "4+ years of experience"}, ListedKeep},
		{"staff_with_staff_years_desc", posting.Posting{Title: "Staff Engineer", Description: "10+ years of experience"}, ListedDrop},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := classify(tc.post); got != tc.want {
				t.Fatalf("got %v, want %v", got, tc.want)
			}
		})
	}
	// Only ListedDrop cases are recorded; ListedDeferForDescription must not be recorded.
	wantRecorded := []string{
		"Staff Intern:exclude_title",
		"Staff Sales Lead:read_role_fit",
		"Engineering Manager:read_seniority",
		"Staff Engineer:read_seniority",
	}
	if len(recorded) != len(wantRecorded) {
		t.Fatalf("recorded = %v, want %v", recorded, wantRecorded)
	}
	for i := range wantRecorded {
		if recorded[i] != wantRecorded[i] {
			t.Errorf("recorded[%d] = %q, want %q", i, recorded[i], wantRecorded[i])
		}
	}

	// Policy without a staff_plus drop rule returns ListedKeep for Staff titles.
	keepStaff := DropPolicy{
		Rules:     []DropRule{{Slot: "seniority", Values: []string{"manager"}}},
		ReadTitle: reader,
	}
	if v, _ := keepStaff.ClassifyListed(posting.Posting{Title: "Staff Engineer"}); v != ListedKeep {
		t.Fatalf("without staff_plus drop rule: got %v, want ListedKeep", v)
	}
	// Empty policy returns nil classifiers.
	if (DropPolicy{}).ListedVerdict() != nil || (DropPolicy{}).ListedVerdictRecorded(func(posting.Posting, string) {}) != nil {
		t.Fatal("empty policy must return nil classifier")
	}
}

func TestRunnerReadStaffShortDescriptionFailsOpenUnsure(t *testing.T) {
	for _, desc := range []string{"", "   \t\n ", "Apply now."} {
		t.Run("desc="+desc, func(t *testing.T) {
			l := openLedger(t)
			p := ghPost(t, "1", desc)
			p.Title = "Member of Technical Staff"
			if _, err := Reconcile(ctx, l, board, []posting.Posting{p}, t0); err != nil {
				t.Fatal(err)
			}
			ft := &fakeTriager{ans: staffAns(0.99)}
			fo := &FailOpen{}
			r := &Runner{
				Ledger: l, Triager: ft, Scorer: fakeScorer{}, Explainer: fakeExplainer{text: "ok"},
				Policy: DropPolicy{
					Rules:      titleRules,
					OpenRouter: "d1-ultra",
					ReadTitle:  readsOn(map[string]TitleReading{"Staff": {Slot: "seniority", Value: "staff_plus"}}),
				},
				Funnel: Funnel{FailOpen: fo, MinDescriptionRunes: 40},
				Now:    func() time.Time { return t0.Add(time.Minute) },
			}
			if err := r.Advance(ctx, p.Key); err != nil {
				t.Fatal(err)
			}
			if ft.calls != 0 {
				t.Fatalf("triager called %d times on short description", ft.calls)
			}
			got := rec(t, l, p.Key)
			if got.Status == posting.Dropped {
				t.Fatalf("staff title with short description %q was dropped", desc)
			}
			if got.Annotations[AnnTriageSkipped] != CauseEmptyDescription {
				t.Fatalf("annotations = %v, want %s=%s", got.Annotations, AnnTriageSkipped, CauseEmptyDescription)
			}
			if fo.Counts().EmptyDescription != 1 {
				t.Fatalf("fail-open counts = %+v", fo.Counts())
			}
		})
	}
}

func TestEvaluateForDescriptionAndRunnerModelGuardPreservesRule7(t *testing.T) {
	pol := DropPolicy{
		OpenRouter: "d1-ultra",
		Rules: []DropRule{
			{Slot: "seniority", Values: []string{"staff_plus"}, MinOpenRouterProb: 0.9},
			{Slot: "role_fit", Values: []string{"mismatch_domain"}, MinOpenRouterProb: 0.9},
		},
		ReadTitle: readsOn(map[string]TitleReading{"Staff": {Slot: "seniority", Value: "staff_plus"}}),
	}

	ans := decide.Answer{
		Backend: "d1-ultra",
		Slots: map[string]decide.SlotReading{
			"seniority": jev("staff_plus", 0.97),
			"role_fit":  jev("strong_fit", 0.95),
		},
	}

	// Below staff years: kept as Triaged, original answer unchanged.
	if st, _ := pol.EvaluateForDescription(ans, "We seek 4+ years of backend Go experience."); st != posting.Triaged {
		t.Fatalf("4+ years: status = %s, want Triaged", st)
	}
	if ans.Slots["seniority"].Value != "staff_plus" {
		t.Fatalf("EvaluateForDescription mutated answer: %+v", ans.Slots["seniority"])
	}
	// Staff years or unstated years: dropped.
	if st, _ := pol.EvaluateForDescription(ans, "You bring 8+ years of distributed systems experience."); st != posting.Dropped {
		t.Fatalf("8+ years: status = %s, want Dropped", st)
	}
	if st, _ := pol.EvaluateForDescription(ans, "Build our core platform."); st != posting.Dropped {
		t.Fatalf("no years: status = %s, want Dropped", st)
	}
	// Adversarial: malformed year figures (0 years, 100 years, "5 years ago") do not rescue staff_plus.
	for _, bad := range []string{"0 years experience", "100 years of history", "Founded 5 years ago", "abc years"} {
		if st, _ := pol.EvaluateForDescription(ans, bad); st != posting.Dropped {
			t.Fatalf("adversarial %q: status = %s, want Dropped", bad, st)
		}
	}
	// Adversarial: oversized description past expyears.MaxScanBytes still scans prefix cleanly.
	oversized := "Require 4+ years of Go experience. " + strings.Repeat("x", expyears.MaxScanBytes+1024)
	if st, _ := pol.EvaluateForDescription(ans, oversized); st != posting.Triaged {
		t.Fatalf("oversized with 4+ years in prefix: status = %s, want Triaged", st)
	}

	// DropCandidatesForDescription stays in sync with EvaluateForDescription.
	if got := pol.DropCandidatesForDescription(ans, "4+ years of experience"); len(got) != 0 {
		t.Fatalf("DropCandidatesForDescription(4+ years) = %v, want empty", got)
	}
	if got := pol.DropCandidatesForDescription(ans, "10+ years of experience"); len(got) != 1 || got[0] != "seniority" {
		t.Fatalf("DropCandidatesForDescription(10+ years) = %v, want [seniority]", got)
	}

	// End-to-end Runner.Advance: mis-titled staff role asking for 4 years survives both
	// EvaluateTitle and calibrated staff_plus model answer, while keeping triage.seniority=staff_plus.
	l := openLedger(t)
	p := ghPost(t, "1", "We are hiring an engineer with 4+ years of experience building distributed systems.")
	p.Title = "Member of Data Staff"
	if _, err := Reconcile(ctx, l, board, []posting.Posting{p}, t0); err != nil {
		t.Fatal(err)
	}
	ft := &fakeTriager{ans: ans}
	r := &Runner{
		Ledger: l, Triager: ft, Scorer: fakeScorer{}, Explainer: fakeExplainer{text: "good fit"},
		Policy: pol,
		Funnel: Funnel{MinDescriptionRunes: 20},
		Now:    func() time.Time { return t0.Add(time.Minute) },
	}
	if err := r.Advance(ctx, p.Key); err != nil {
		t.Fatal(err)
	}
	if ft.calls != 1 {
		t.Fatalf("triager calls = %d, want 1", ft.calls)
	}
	got := rec(t, l, p.Key)
	if got.Status != posting.Explained {
		t.Fatalf("status = %s, want Explained", got.Status)
	}
	if got.Annotations["triage.seniority"] != "staff_plus" {
		t.Fatalf("Rule 7 violated: triage.seniority = %q, want staff_plus", got.Annotations["triage.seniority"])
	}
}

func TestRetriagePolicyDropsHydratesEvictedBodyForStaffModelDrop(t *testing.T) {
	f := openLedger(t)
	// Posting 1: model-dropped as staff_plus, but description asks for 4+ years.
	p1 := ghPost(t, "1", "We look for 4+ years of production engineering experience.")
	p1.Title = "Member of Technical Staff"
	// Posting 2: model-dropped as staff_plus, description asks for 10+ years.
	p2 := ghPost(t, "2", "You have 10+ years of staff engineering experience.")
	p2.Title = "Staff Engineer"
	// Posting 3: model-dropped as staff_plus, body unreadable.
	p3 := ghPost(t, "3", "We look for 4+ years of production engineering experience.")
	p3.Title = "Member of Data Staff"

	if _, err := Reconcile(ctx, f, board, []posting.Posting{p1, p2, p3}, t0); err != nil {
		t.Fatal(err)
	}
	ann := triageAnnotations(staffAns(0.95))
	ann[AnnTriageModel] = reviewModelID
	for _, p := range []posting.Posting{p1, p2, p3} {
		if err := f.Append(ctx, ledger.Event{
			V: ledger.SchemaVersion, At: t0.Add(time.Minute), Key: p.Key,
			Status: posting.Dropped, Annotations: ann, Reason: "old model drop",
		}); err != nil {
			t.Fatal(err)
		}
	}
	u := unreadableBody{File: f, bad: p3.Key}
	got, err := RetriagePolicyDrops(ctx, u, t0.Add(time.Hour), pol(staffRules), reviewScope(), false)
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Model) != 1 || got.Model[0] != p1.Key {
		t.Fatalf("reopened model = %v, want [%s] (full=%+v)", got.Model, p1.Key, got)
	}
	r1 := rec(t, f, p1.Key)
	if r1.Status != posting.Triaged {
		t.Fatalf("p1 status = %s, want Triaged", r1.Status)
	}
	if r1.Annotations["triage.seniority"] != "staff_plus" {
		t.Fatalf("p1 Rule 7 annotation lost: %v", r1.Annotations)
	}
	if rec(t, f, p2.Key).Status != posting.Dropped {
		t.Fatalf("p2 (10+ years) must stay Dropped")
	}
	if rec(t, f, p3.Key).Status != posting.Dropped {
		t.Fatalf("p3 (unreadable body) must stay Dropped")
	}
}
