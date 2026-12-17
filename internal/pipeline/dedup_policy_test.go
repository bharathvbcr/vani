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
	"github.com/bharathvbcr/Vani/internal/sources"
)

// Cross-stage survivor handoff: an unworked Digested job-board copy allows an
// arriving employer ATS posting (matched by URL or requisition ID) to stay Live
// in Reconcile, waits in AnnotateNearDuplicates without creating two active
// Digested entries, folds cleanly once the employer posting reaches Digested,
// and never oscillates on consecutive runs.
func TestCrossStageUnworkedDigestedHandoffZeroOscillation(t *testing.T) {
	dcBoard := sources.Board{ATS: posting.Dice, Token: "dice", Company: "Dice"}
	jd := words("handoff", 100)
	const sharedURL = "https://boards.greenhouse.io/acme/jobs/5012345"

	for _, tc := range []struct {
		name string
		url  string
	}{
		{"shared_url", sharedURL},
		{"shared_requisition", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			l := openLedger(t)
			jbKey, err := posting.DiceKey("dice", "d1")
			if err != nil {
				t.Fatal(err)
			}
			empKey, err := posting.GreenhouseKey("acme", "5012345")
			if err != nil {
				t.Fatal(err)
			}
			jbURL := tc.url
			empURL := tc.url
			if jbURL == "" {
				jbURL = roleLink("www.dice.com", "d1", "Staff Engineer", "Remote")
				empURL = roleLink("boards.greenhouse.io", "5012345", "Staff Engineer", "Remote")
			}
			jbPost := posting.Posting{
				Key: jbKey, ATS: posting.Dice, Company: "Acme",
				Title: "Staff Engineer", Location: "Remote", URL: jbURL, Description: jd,
			}
			empPost := posting.Posting{
				Key: empKey, ATS: posting.Greenhouse, Company: "Acme",
				Title: "Staff Engineer", Location: "Remote", URL: empURL, Description: jd,
			}

			// Run 1: job-board copy arrives and is digested.
			reconcileOne(t, l, dcBoard, t0, jbPost)
			if err := l.Append(ctx, ledger.Event{V: ledger.SchemaVersion, At: t0.Add(time.Minute), Key: jbKey, Status: posting.Digested, Reason: "digested"}); err != nil {
				t.Fatal(err)
			}

			// Run 2: authoritative employer posting arrives -> stays Live (not folded under unworked jb).
			t2 := t0.Add(time.Hour)
			s2 := reconcileOne(t, l, board, t2, empPost)
			if s2.New != 1 || s2.Duplicate != 0 {
				t.Fatalf("run 2 reconcile summary = %+v, want New=1 Duplicate=0", s2)
			}
			wantLive(t, l, empKey)
			wantStatus(t, l, jbKey, posting.Digested)

			// NearDup sees Live employer and unworked Digested job-board copy: jb waits, never two Digested entries.
			nd2 := annotate(t, l, t2.Add(time.Minute), NearDupOptions{})
			if nd2.WrongWayRepaired != 0 || nd2.DigestedBoardWaiting != 1 || nd2.Duplicates != 0 {
				t.Fatalf("run 2 neardup = %+v, want Waiting=1 Duplicates=0", nd2)
			}
			wantLive(t, l, empKey)
			wantStatus(t, l, jbKey, posting.Digested)

			// Employer posting advances to Digested.
			t3 := t2.Add(time.Hour)
			if err := l.Append(ctx, ledger.Event{V: ledger.SchemaVersion, At: t3, Key: empKey, Status: posting.Digested, Reason: "digested"}); err != nil {
				t.Fatal(err)
			}

			// Run 3: Reconcile + AnnotateNearDuplicates completes handoff (jb folds onto emp).
			reconcileOne(t, l, dcBoard, t3.Add(time.Minute), jbPost)
			reconcileOne(t, l, board, t3.Add(time.Minute), empPost)
			nd3 := annotate(t, l, t3.Add(2*time.Minute), NearDupOptions{})
			if nd3.WrongWayRepaired != 0 || nd3.Duplicates != 1 || nd3.DigestedBoardDuplicates != 1 {
				t.Fatalf("run 3 neardup = %+v, want DigestedBoardDuplicates=1", nd3)
			}
			wantStatus(t, l, empKey, posting.Digested)
			wantDuplicate(t, l, jbKey, empKey)

			// Run 4 & 5: consecutive pipeline runs are completely stable (zero oscillation, zero writes).
			for run := 4; run <= 5; run++ {
				now := t3.Add(time.Duration(run) * time.Hour)
				sr1 := reconcileOne(t, l, dcBoard, now, jbPost)
				sr2 := reconcileOne(t, l, board, now, empPost)
				nd := annotate(t, l, now.Add(time.Minute), NearDupOptions{})
				if sr1.Revived != 0 || sr2.Revived != 0 || nd.WrongWayRepaired != 0 || nd.Written != 0 {
					t.Fatalf("run %d oscillated: sr1=%+v sr2=%+v nd=%+v", run, sr1, sr2, nd)
				}
				wantStatus(t, l, empKey, posting.Digested)
				wantDuplicate(t, l, jbKey, empKey)
			}
		})
	}
}

// Cross-stage protection: Protected or non-carryover WorkedOn job-board
// survivors (including fail-closed unreadable-store callbacks) stay active and
// keep arriving employer postings folded across Reconcile, repairWrongWayFolds,
// and AnnotateNearDuplicates with zero oscillation.
func TestCrossStageProtectedAndWorkedOnJobBoardStayImmutable(t *testing.T) {
	dcBoard := sources.Board{ATS: posting.Dice, Token: "dice", Company: "Dice"}
	jd := words("protected", 100)
	const sharedURL = "https://boards.greenhouse.io/acme/jobs/6012345"

	for _, tc := range []struct {
		name      string
		jbStatus  posting.Status
		configure func(jb posting.Key, rc *Reconciler) NearDupOptions
	}{
		{
			name:     "protected_live_job_board",
			jbStatus: posting.Live,
			configure: func(jb posting.Key, rc *Reconciler) NearDupOptions {
				p := func(k posting.Key) bool { return k == jb }
				rc.Protect(p)
				return NearDupOptions{Protected: p}
			},
		},
		{
			name:     "protected_digested_job_board",
			jbStatus: posting.Digested,
			configure: func(jb posting.Key, rc *Reconciler) NearDupOptions {
				p := func(k posting.Key) bool { return k == jb }
				rc.Protect(p)
				return NearDupOptions{Protected: p}
			},
		},
		{
			name:     "worked_on_digested_job_board_no_carryover",
			jbStatus: posting.Digested,
			configure: func(jb posting.Key, rc *Reconciler) NearDupOptions {
				w := func(copyKey, _ posting.Key) bool { return copyKey == jb }
				rc.WorkedOn(w)
				return NearDupOptions{WorkedOn: w}
			},
		},
		{
			name:     "fail_closed_unreadable_worked_on_store",
			jbStatus: posting.Digested,
			configure: func(_ posting.Key, rc *Reconciler) NearDupOptions {
				// Simulates an unreadable owner-work store returning true for every posting.
				w := func(_, _ posting.Key) bool { return true }
				rc.WorkedOn(w)
				return NearDupOptions{WorkedOn: w}
			},
		},
		{
			name:     "fail_closed_unreadable_marks_store",
			jbStatus: posting.Live,
			configure: func(_ posting.Key, rc *Reconciler) NearDupOptions {
				p := func(_ posting.Key) bool { return true }
				rc.Protect(p)
				return NearDupOptions{Protected: p}
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			l := openLedger(t)
			jbKey, _ := posting.DiceKey("dice", "d1")
			empKey, _ := posting.GreenhouseKey("acme", "6012345")
			jbPost := posting.Posting{
				Key: jbKey, ATS: posting.Dice, Company: "Acme",
				Title: "Staff Engineer", Location: "Remote", URL: sharedURL, Description: jd,
			}
			empPost := posting.Posting{
				Key: empKey, ATS: posting.Greenhouse, Company: "Acme",
				Title: "Staff Engineer", Location: "Remote", URL: sharedURL, Description: jd,
			}

			reconcileOne(t, l, dcBoard, t0, jbPost)
			if tc.jbStatus == posting.Digested {
				if err := l.Append(ctx, ledger.Event{V: ledger.SchemaVersion, At: t0.Add(time.Minute), Key: jbKey, Status: posting.Digested}); err != nil {
					t.Fatal(err)
				}
			}

			// Run 1: employer arrives -> folded under protected/worked-on jb.
			rc := NewReconciler(l)
			ndOpt := tc.configure(jbKey, rc)
			t1Run := t0.Add(time.Hour)
			s1, err := rc.Reconcile(ctx, board, []posting.Posting{empPost}, t1Run)
			if err != nil {
				t.Fatal(err)
			}
			if s1.New != 0 || s1.Duplicate != 1 {
				t.Fatalf("reconcile summary = %+v, want New=0 Duplicate=1", s1)
			}
			wantStatus(t, l, jbKey, tc.jbStatus)
			wantDuplicate(t, l, empKey, jbKey)

			// Consecutive runs of AnnotateNearDuplicates (including repairWrongWayFolds)
			// and Reconcile must keep emp folded and write zero events.
			for run := 1; run <= 3; run++ {
				now := t1Run.Add(time.Duration(run) * time.Hour)
				nd := annotate(t, l, now, ndOpt)
				if nd.WrongWayRepaired != 0 || nd.Duplicates != 0 || nd.Written != 0 {
					t.Fatalf("run %d neardup oscillated: %+v", run, nd)
				}
				rc2 := NewReconciler(l)
				tc.configure(jbKey, rc2)
				sr, err := rc2.Reconcile(ctx, board, []posting.Posting{empPost}, now.Add(time.Minute))
				if err != nil {
					t.Fatal(err)
				}
				if sr.Revived != 0 {
					t.Fatalf("run %d reconcile revived folded employer: %+v", run, sr)
				}
				wantStatus(t, l, jbKey, tc.jbStatus)
				wantDuplicate(t, l, empKey, jbKey)
			}
		})
	}
}

// Cross-stage carryover eligibility: a Digested job-board copy whose only
// owner work is carryover-eligible (WorkedOn=true, CanCarryOver=true) lets an
// arriving employer ATS posting (matched by URL or cross-ATS requisition ID)
// stay Live in Reconcile, resolves shared-URL claims to the unique open
// employer claimant, keeps the Digested job-board copy open until the employer
// reaches Digested, and hands off via CarryOver in AnnotateNearDuplicates
// (failing closed if CarryOver returns false).
func TestCrossStageCarryOverEligibleDigestedHandoff(t *testing.T) {
	dcBoard := sources.Board{ATS: posting.Dice, Token: "dice", Company: "Dice"}
	jd := words("carryover", 100)
	const sharedURL = "https://boards.greenhouse.io/acme/jobs/7012345"

	for _, tc := range []struct {
		name      string
		url       string
		carryOK   bool
		protectJB bool
	}{
		{"shared_url_carryover_succeeds", sharedURL, true, false},
		{"shared_requisition_carryover_succeeds", "", true, false},
		{"shared_url_carryover_fails_closed", sharedURL, false, false},
		{"protected_overrides_can_carry_over", sharedURL, true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			l := openLedger(t)
			jbKey, err := posting.DiceKey("dice", "d1")
			if err != nil {
				t.Fatal(err)
			}
			empKey, err := posting.GreenhouseKey("acme", "7012345")
			if err != nil {
				t.Fatal(err)
			}
			jbURL := tc.url
			empURL := tc.url
			if jbURL == "" {
				jbURL = roleLink("www.dice.com", "d1", "Staff Engineer", "Remote")
				empURL = roleLink("boards.greenhouse.io", "7012345", "Staff Engineer", "Remote")
			}
			jbPost := posting.Posting{
				Key: jbKey, ATS: posting.Dice, Company: "Acme",
				Title: "Staff Engineer", Location: "Remote", URL: jbURL, Description: jd,
			}
			empPost := posting.Posting{
				Key: empKey, ATS: posting.Greenhouse, Company: "Acme",
				Title: "Staff Engineer", Location: "Remote", URL: empURL, Description: jd,
			}

			reconcileOne(t, l, dcBoard, t0, jbPost)
			if err := l.Append(ctx, ledger.Event{V: ledger.SchemaVersion, At: t0.Add(time.Minute), Key: jbKey, Status: posting.Digested, Reason: "digested"}); err != nil {
				t.Fatal(err)
			}

			var protectFn func(posting.Key) bool
			if tc.protectJB {
				protectFn = func(k posting.Key) bool { return k == jbKey }
			}
			workedFn := func(copyKey, _ posting.Key) bool { return copyKey == jbKey }
			canCarryFn := func(copyKey, _ posting.Key) bool { return copyKey == jbKey }
			carryCalls := 0
			carryFn := func(copyKey, _ posting.Key) bool {
				carryCalls++
				return copyKey == jbKey && tc.carryOK
			}

			rc := NewReconciler(l)
			rc.Protect(protectFn)
			rc.WorkedOn(workedFn)
			rc.CanCarryOver(canCarryFn)

			t2 := t0.Add(time.Hour)
			s2, err := rc.Reconcile(ctx, board, []posting.Posting{empPost}, t2)
			if err != nil {
				t.Fatal(err)
			}
			if tc.protectJB {
				if s2.New != 0 || s2.Duplicate != 1 {
					t.Fatalf("protected reconcile = %+v, want New=0 Duplicate=1", s2)
				}
				wantDuplicate(t, l, empKey, jbKey)
				wantStatus(t, l, jbKey, posting.Digested)
				return
			}
			if s2.New != 1 || s2.Duplicate != 0 {
				t.Fatalf("run 2 reconcile = %+v, want New=1 Duplicate=0", s2)
			}
			wantLive(t, l, empKey)
			wantStatus(t, l, jbKey, posting.Digested)

			// When both jbKey (carryover-only Digested) and empKey (Live) share
			// the URL, urlClaim resolves to the unique open employer claimant.
			if tc.url != "" {
				idx := buildIndex(l)
				third := posting.Posting{
					Key: posting.Key("pg:www-indeed-com-scrape:99"), ATS: posting.Page,
					Company: "Acme", Title: "Staff Engineer", Location: "Remote", URL: sharedURL,
				}
				policy := survivorPolicy{Protected: protectFn, WorkedOn: workedFn, CanCarryOver: canCarryFn}
				claim, ok := urlClaim(third, newBoardIndexView(idx), policy)
				if !ok || claim != empKey {
					t.Fatalf("urlClaim = (%q, %v), want (%q, true)", claim, ok, empKey)
				}
			}

			// NearDup while empKey is still Live: jbKey waits, CarryOver not invoked yet.
			ndOpt := NearDupOptions{
				Protected:    protectFn,
				WorkedOn:     workedFn,
				CanCarryOver: canCarryFn,
				CarryOver:    carryFn,
			}
			nd2 := annotate(t, l, t2.Add(time.Minute), ndOpt)
			if nd2.DigestedBoardWaiting != 1 || nd2.Duplicates != 0 || carryCalls != 0 {
				t.Fatalf("run 2 neardup = %+v carryCalls=%d, want Waiting=1 Duplicates=0 carryCalls=0", nd2, carryCalls)
			}

			// Employer reaches Digested.
			t3 := t2.Add(time.Hour)
			if err := l.Append(ctx, ledger.Event{V: ledger.SchemaVersion, At: t3, Key: empKey, Status: posting.Digested, Reason: "digested"}); err != nil {
				t.Fatal(err)
			}

			nd3 := annotate(t, l, t3.Add(time.Minute), ndOpt)
			if carryCalls != 1 {
				t.Fatalf("carryCalls = %d, want 1", carryCalls)
			}
			if tc.carryOK {
				if nd3.DigestedBoardCarriedOver != 1 || nd3.DigestedBoardDuplicates != 1 || nd3.DigestedBoardKept != 0 {
					t.Fatalf("run 3 neardup = %+v, want CarriedOver=1 Duplicates=1 Kept=0", nd3)
				}
				wantStatus(t, l, empKey, posting.Digested)
				wantDuplicate(t, l, jbKey, empKey)
			} else {
				if nd3.DigestedBoardCarriedOver != 0 || nd3.DigestedBoardDuplicates != 0 || nd3.DigestedBoardKept != 1 {
					t.Fatalf("run 3 neardup = %+v, want CarriedOver=0 Duplicates=0 Kept=1", nd3)
				}
				wantStatus(t, l, empKey, posting.Digested)
				wantStatus(t, l, jbKey, posting.Digested)
			}
		})
	}
}

// Unified directional place matching:
//   - Never folds a multi-city subject onto a single-city survivor on cross-board pairs.
//   - Allows directional canonical-country remote scope subsets while rejecting
//     broader-onto-narrower, disjoint, partially overlapping, and unequal
//     regional remote scopes across every non-equal fit path.
//   - Fails closed on cross-country, unknown-country, empty/malformed inputs.
func TestDirectionalPlaceFitAndRemoteScopeEnforcement(t *testing.T) {
	t.Run("remote_scope_directional_country_subsets_accepted_across_all_fit_paths", func(t *testing.T) {
		for _, tc := range []struct {
			name     string
			subject  string
			survivor string
			want     placeFit
		}{
			{"placeCountry_single_country_subset", "Remote - US", "Remote (US, Canada)", placeCountry},
			{"placeCountry_multi_country_subset", "Remote (US, Canada)", "Remote (US, Canada, UK)", placeCountry},
			{"placeRemoteFlag_same_city_subset_scope", "Austin, TX; Remote - US", "Austin, TX; Remote (US, Canada)", placeRemoteFlag},
			{"placeSubset_with_subset_remote_scopes", "Austin, TX; Remote - US", "Austin, TX; Toronto, ON; Remote (US, Canada)", placeSubset},
			{"placeState_with_subset_remote_scopes", "Washington, USA; Remote - US", "Bellevue, WA; Remote (US, Canada)", placeState},
			{"placeArea_with_subset_remote_scopes", "Mountain View, California (HQ); Remote - US", "Mountain View, CA; Remote (US, Canada)", placeArea},
		} {
			t.Run(tc.name, func(t *testing.T) {
				sub := parsePlace(posting.Posting{Location: tc.subject})
				surv := parsePlace(posting.Posting{Location: tc.survivor})
				if got := directionalPlaceFit(sub, surv, false); got != tc.want {
					t.Fatalf("directionalPlaceFit(onto) = %d, want %d", got, tc.want)
				}
				if got := directionalPlaceFit(sub, surv, true); got != tc.want {
					t.Fatalf("directionalPlaceFit(crossBoard) = %d, want %d", got, tc.want)
				}
			})
		}
	})

	t.Run("remote_scope_conflicts_rejected_across_all_partial_fit_paths", func(t *testing.T) {
		for _, tc := range []struct {
			name     string
			subject  string
			survivor string
		}{
			{"placeCountry_broader_onto_narrower", "Remote (US, Canada)", "Remote - US"},
			{"placeCountry_partial_overlap", "Remote (US, UK)", "Remote (US, Canada)"},
			{"placeCountry_disjoint", "Remote - US", "Remote - Canada"},
			{"placeCountry_subset_onto_mixed_regional", "Remote - US", "Remote (US, Europe)"},
			{"placeCountry_subset_onto_global", "Remote - US", "Remote (Anywhere)"},
			{"placeCountry_unequal_regional", "Remote - Europe", "Remote - APAC"},
			{"placeCountry_scope_vs_city_with_different_scope", "Remote (US, Canada)", "Austin, TX; Remote - US"},
			{"placeSubset_with_broader_remote_scopes", "Austin, TX; Remote (US, Canada)", "Austin, TX; Toronto, ON; Remote - US"},
			{"placeRemoteFlag_with_conflicting_remote_scopes", "Austin, TX; Remote - US", "Austin, TX; Remote - Canada"},
			{"placeState_with_broader_remote_scopes", "Washington, USA; Remote (US, Canada)", "Bellevue, WA; Remote - US"},
			{"placeArea_with_broader_remote_scopes", "Mountain View, California (HQ); Remote (US, Canada)", "Mountain View, CA; Remote - US"},
			{"placeArea_reverse_fallback_guard_broader_remote_scope", "Mountain View, California (HQ); Remote (US, Canada)", "Mountain View, CA; Toronto, ON; Remote - US"},
		} {
			t.Run(tc.name, func(t *testing.T) {
				sub := parsePlace(posting.Posting{Location: tc.subject})
				surv := parsePlace(posting.Posting{Location: tc.survivor})
				if got := directionalPlaceFit(sub, surv, false); got != placeConflict {
					t.Fatalf("directionalPlaceFit(onto) = %d, want placeConflict", got)
				}
				if got := directionalPlaceFit(sub, surv, true); got != placeConflict {
					t.Fatalf("directionalPlaceFit(crossBoard) = %d, want placeConflict", got)
				}
			})
		}
	})

	t.Run("cross_board_never_folds_multi_city_subject_onto_single_city_survivor", func(t *testing.T) {
		jd := words("multicity", 100)
		l := openLedger(t)
		single := ndPut(t, l, boardKey(t, "dc", "1"), "Acme", "Staff Engineer", "Austin, TX", jd, t0, posting.Digested)
		multi := ndPut(t, l, boardKey(t, "hm", "1"), "Acme", "Staff Engineer", "Austin, TX; Seattle, WA", jd, t1, posting.Digested)

		rep := annotate(t, l, t1.Add(time.Minute), NearDupOptions{})
		if rep.Duplicates != 0 || rep.Siblings != 1 {
			t.Fatalf("report %+v, want Duplicates=0 Siblings=1", rep)
		}
		wantStatus(t, l, single, posting.Digested)
		wantStatus(t, l, multi, posting.Digested)
		if got := rec(t, l, multi).Annotations[AnnDupSiblingOf]; got != string(single) {
			t.Fatalf("sibling_of = %q, want %q", got, single)
		}
	})

	t.Run("cross_board_folds_single_city_subject_onto_multi_city_survivor", func(t *testing.T) {
		jd := words("multicityok", 100)
		l := openLedger(t)
		multi := ndPut(t, l, boardKey(t, "dc", "1"), "Acme", "Staff Engineer", "Austin, TX; Seattle, WA", jd, t0, posting.Digested)
		single := ndPut(t, l, boardKey(t, "hm", "1"), "Acme", "Staff Engineer", "Austin, TX", jd, t1, posting.Digested)

		rep := annotate(t, l, t1.Add(time.Minute), NearDupOptions{})
		if rep.Duplicates != 1 {
			t.Fatalf("report %+v, want Duplicates=1", rep)
		}
		wantDuplicate(t, l, single, multi)
	})

	t.Run("cross_board_multi_city_onto_state_only_survivor", func(t *testing.T) {
		multiState := parsePlace(posting.Posting{Location: "Seattle, WA; Austin, TX"})
		sameState := parsePlace(posting.Posting{Location: "Seattle, WA; Bellevue, WA"})
		surv := parsePlace(posting.Posting{Location: "Washington, USA"})
		if got := directionalPlaceFit(multiState, surv, true); got != placeConflict {
			t.Fatalf("directionalPlaceFit(multi-state cities onto state-only) = %d, want placeConflict", got)
		}
		if got := directionalPlaceFit(sameState, surv, true); got != placeState {
			t.Fatalf("directionalPlaceFit(same-state cities onto state-only) = %d, want placeState", got)
		}
	})

	t.Run("adversarial_cross_country_unknown_and_malformed_fail_closed", func(t *testing.T) {
		for _, tc := range []struct {
			name, sub, surv string
		}{
			{"cross_country", "Austin, TX", "Toronto, ON"},
			{"unknown_region_vs_us_city", "Remote - EMEA", "Austin, TX"},
			{"malformed_utf8", "Aus\xfftin, \xfeTX", "Austin, TX"},
			{"multi_city_different_countries", "Austin, TX; London, UK", "Austin, TX"},
		} {
			t.Run(tc.name, func(t *testing.T) {
				s := parsePlace(posting.Posting{Location: tc.sub})
				e := parsePlace(posting.Posting{Location: tc.surv})
				if got := directionalPlaceFit(s, e, true); got != placeConflict {
					t.Fatalf("directionalPlaceFit(%q, %q) = %d, want placeConflict", tc.sub, tc.surv, got)
				}
			})
		}
	})
}

// Shared bounded candidate collector retains normRole and crossBoard matches
// above >NearDupMaxCandidates unboosted decoys.
func TestSharedCandidateCollectorRetainsNormRoleAndCrossBoardUnderCap(t *testing.T) {
	jd := words("capboost", 100)

	t.Run("normRole_survives_over_cap_loose_title_decoys", func(t *testing.T) {
		l := openLedger(t)
		// >50 earlier employer postings with high loose-title overlap (Jaccard 1.0
		// against "Sr Software Engineer Platform" when brackets are stripped) that
		// have different roles, so they would fill all 50 slots ahead of a score=0
		// normRoleIndex match without the normRole priority boost.
		for i := range NearDupMaxCandidates + 15 {
			ndPut(t, l, boardKey(t, "gh", fmt.Sprintf("decoy-%d", i)), "BigCorp",
				fmt.Sprintf("Sr Software Engineer Platform (%d)", i), "Seattle, WA",
				words(fmt.Sprintf("decoy%dx", i), 100), t0.Add(time.Duration(i)*time.Second), posting.Digested)
		}
		// True employer twin matches via normRole ("senior software engineer platform"),
		// not exact roleTitle or high looseTitleWords overlap ("URGENT: Sr. Software Engineer - Platform").
		twin := ndPut(t, l, boardKey(t, "gh", "twin"), "BigCorp",
			"Senior Software Engineer Platform", "Austin, TX", jd,
			t0.Add(time.Hour), posting.Digested)
		copyK := ndPut(t, l, boardKey(t, "dc", "1"), "BigCorp",
			"URGENT: Sr Software Engineer Platform", "Austin, TX", jd,
			t1.Add(time.Hour), posting.Digested)

		rep := annotate(t, l, t1.Add(2*time.Hour), NearDupOptions{})
		if rep.Duplicates != 1 || rep.TitleWidened != 1 || rep.CandidatesCapped != 1 {
			t.Fatalf("report %+v, want Duplicates=1 TitleWidened=1 CandidatesCapped=1", rep)
		}
		wantDuplicate(t, l, copyK, twin)
	})

	t.Run("crossBoard_compatible_place_survives_over_cap_conflicting_decoys", func(t *testing.T) {
		l := openLedger(t)
		// >50 earlier Dice postings at a conflicting city (Seattle, WA).
		for i := range NearDupMaxCandidates + 15 {
			ndPut(t, l, boardKey(t, "dc", fmt.Sprintf("sea-%d", i)), "BigCorp",
				"Backend Engineer", "Seattle, WA",
				words(fmt.Sprintf("sea%dx", i), 100), t0.Add(time.Duration(i)*time.Second), posting.Digested)
		}
		// True cross-board twin on Dice has a compatible (non-equal) place ("Austin, TX; Dallas, TX").
		twin := ndPut(t, l, boardKey(t, "dc", "twin"), "BigCorp",
			"Backend Engineer", "Austin, TX; Dallas, TX", jd,
			t0.Add(time.Hour), posting.Digested)
		// Subject on Himalayas names "Austin, TX" (placeSubset onto twin, crossBoard).
		copyK := ndPut(t, l, boardKey(t, "hm", "1"), "BigCorp",
			"Backend Engineer", "Austin, TX", jd,
			t1.Add(time.Hour), posting.Digested)

		rep := annotate(t, l, t1.Add(2*time.Hour), NearDupOptions{})
		if rep.Duplicates != 1 || rep.PlaceWidened != 1 || rep.CandidatesCapped == 0 {
			t.Fatalf("report %+v, want Duplicates=1 PlaceWidened=1 CandidatesCapped>0", rep)
		}
		wantDuplicate(t, l, copyK, twin)
	})
}

// Shared bounded candidate collector aborts cleanly on stop() / deadline /
// context cancellation in both titleMatchesBounded and relatedMatchesBounded.
func TestCandidateCollectorRespectsStopAndDeadline(t *testing.T) {
	t.Run("titleMatchesBounded_aborts_on_stop", func(t *testing.T) {
		mk := func(k posting.Key, title, loc string) *dupRec {
			p := posting.Posting{Key: k, Company: "Acme", Title: title, Location: loc}
			pl := parsePlace(p)
			return &dupRec{
				rec: ledger.Record{Key: k, Posting: p}, company: looseCompany("Acme"),
				title: textsimTokenSet(title), role: roleTitle(title), normRole: normRoleTitle(title),
				loc: pl.loose, pl: pl, tier: tierOf(k),
			}
		}
		var recs []*dupRec
		index := map[titleToken][]int{}
		roleIndex := map[roleKey][]int{}
		normRoleIndex := map[roleKey][]int{}
		for i := range NearDupMaxCandidates + 20 {
			r := mk(boardKey(t, "gh", fmt.Sprint(i)), "Backend Engineer", "Austin, TX")
			recs = append(recs, r)
			for h := range r.title {
				index[titleToken{r.company, h}] = append(index[titleToken{r.company, h}], i)
			}
			roleIndex[roleKey{r.company, r.role}] = append(roleIndex[roleKey{r.company, r.role}], i)
		}
		subj := mk(boardKey(t, "dc", "x"), "Backend Engineer", "Austin, TX")
		recs = append(recs, subj)

		calls := 0
		stopAfter3 := func() bool {
			calls++
			return calls > 3
		}
		got, _, ok := titleMatchesBounded(subj, len(recs)-1, recs, index, roleIndex, normRoleIndex, stopAfter3)
		if ok || got != nil {
			t.Fatalf("expected abort on stop(): got=%v ok=%v", got, ok)
		}
	})

	t.Run("relatedMatchesBounded_aborts_on_stop", func(t *testing.T) {
		mk := func(k posting.Key, co, title, loc string) *dupRec {
			p := posting.Posting{Key: k, Company: co, Title: title, Location: loc}
			pl := parsePlace(p)
			return &dupRec{
				rec: ledger.Record{Key: k, Posting: p}, company: looseCompany(co),
				role: roleTitle(title), loc: pl.loose, pl: pl, tier: tierOf(k),
			}
		}
		var recs []*dupRec
		for i := range NearDupMaxCandidates + 20 {
			recs = append(recs, mk(boardKey(t, "gh", fmt.Sprint(i)), "Acme", "Backend Engineer", "Austin, TX"))
		}
		subj := mk(boardKey(t, "dc", "x"), "Acme Systems", "Backend Engineer", "Austin, TX")
		recs = append(recs, subj)
		ix := buildRelIndex(recs)

		calls := 0
		stopAfter3 := func() bool {
			calls++
			return calls > 3
		}
		got, _, _, ok := relatedMatchesBounded(subj, len(recs)-1, recs, ix, stopAfter3)
		if ok || got != nil {
			t.Fatalf("expected abort on stop(): got=%v ok=%v", got, ok)
		}
	})

	t.Run("cancelled_context_and_expired_deadline", func(t *testing.T) {
		jd := words("timeout", 100)
		l := openLedger(t)
		ndPut(t, l, boardKey(t, "gh", "1"), "Acme", "Backend Engineer", "Austin, TX", jd, t0, posting.Digested)
		ndPut(t, l, boardKey(t, "dc", "1"), "Acme Systems", "Backend Engineer", "Austin, TX", jd, t1, posting.Digested)

		cctx, cancel := context.WithCancel(ctx)
		cancel()
		rep, err := AnnotateNearDuplicates(cctx, l, t1.Add(time.Minute), NearDupOptions{})
		if !errors.Is(err, context.Canceled) || rep.Written != 0 {
			t.Fatalf("cancelled: rep=%+v err=%v", rep, err)
		}

		// Expired deadline cuts digested board subjects cleanly with Partial=true and zero writes.
		rep2, err := AnnotateNearDuplicates(ctx, l, t1.Add(time.Minute), NearDupOptions{Deadline: -time.Second})
		if err != nil || !rep2.Partial || rep2.Written != 0 {
			t.Fatalf("expired deadline: rep=%+v err=%v", rep2, err)
		}
	})
}

func textsimTokenSet(title string) map[uint64]struct{} {
	ws := looseTitleWords(title)
	if len(ws) == 0 {
		return nil
	}
	// Reuse dupRec's exact token-set builder via a temporary parse.
	return parsePlaceTokenSet(ws)
}

func parsePlaceTokenSet(ws []string) map[uint64]struct{} {
	out := make(map[uint64]struct{}, len(ws))
	for _, w := range ws {
		var h uint64 = agencyFNVOffset
		for i := range len(w) {
			h = (h ^ uint64(w[i])) * agencyFNVPrime
		}
		out[h] = struct{}{}
	}
	return out
}

// Exact-identity handoff in AnnotateNearDuplicates completes deferred folds
// for unworked Digested job-board copies even when descriptions are short
// (< NearDupMinWords) or completely different and titles differ, with zero
// oscillation on consecutive runs.
func TestExactIdentityHandoffShortDescAndDifferentTitle(t *testing.T) {
	dcBoard := sources.Board{ATS: posting.Dice, Token: "dice", Company: "Dice"}
	shortBoardDesc := words("boardsummary", 25) // < NearDupMinWords (30)
	empDesc := words("employerdescription", 100)
	const sharedURL = "https://boards.greenhouse.io/acme/jobs/7012345"

	t.Run("exact_url_25_word_summary_different_title", func(t *testing.T) {
		l := openLedger(t)
		jbKey, err := posting.DiceKey("dice", "d-short-1")
		if err != nil {
			t.Fatal(err)
		}
		empKey, err := posting.GreenhouseKey("acme", "7012345")
		if err != nil {
			t.Fatal(err)
		}
		jbPost := posting.Posting{
			Key: jbKey, ATS: posting.Dice, Company: "Acme",
			Title: "Senior Backend Developer", Location: "Austin, TX",
			URL: "https://www.dice.com/job-detail/d-short-1", ApplyURL: sharedURL,
			Description: shortBoardDesc,
		}
		empPost := posting.Posting{
			Key: empKey, ATS: posting.Greenhouse, Company: "Acme",
			Title: "Staff Distributed Systems Engineer", Location: "Austin, TX",
			URL: sharedURL, Description: empDesc,
		}

		// Run 1: job-board copy is digested.
		reconcileOne(t, l, dcBoard, t0, jbPost)
		if err := l.Append(ctx, ledger.Event{V: ledger.SchemaVersion, At: t0.Add(time.Minute), Key: jbKey, Status: posting.Digested, Reason: "digested"}); err != nil {
			t.Fatal(err)
		}

		// Run 2: employer arrives -> stays Live; NearDup marks board copy as waiting.
		t2 := t0.Add(time.Hour)
		s2 := reconcileOne(t, l, board, t2, empPost)
		if s2.New != 1 || s2.Duplicate != 0 {
			t.Fatalf("run 2 reconcile = %+v, want New=1 Duplicate=0", s2)
		}
		nd2 := annotate(t, l, t2.Add(time.Minute), NearDupOptions{})
		if nd2.DigestedBoardWaiting != 1 || nd2.Duplicates != 0 {
			t.Fatalf("run 2 neardup = %+v, want DigestedBoardWaiting=1 Duplicates=0", nd2)
		}
		wantLive(t, l, empKey)
		wantStatus(t, l, jbKey, posting.Digested)

		// Employer reaches Digested.
		t3 := t2.Add(time.Hour)
		if err := l.Append(ctx, ledger.Event{V: ledger.SchemaVersion, At: t3, Key: empKey, Status: posting.Digested, Reason: "digested"}); err != nil {
			t.Fatal(err)
		}

		// Run 3: exact-identity handoff folds board copy onto employer posting.
		reconcileOne(t, l, dcBoard, t3.Add(time.Minute), jbPost)
		reconcileOne(t, l, board, t3.Add(time.Minute), empPost)
		nd3 := annotate(t, l, t3.Add(2*time.Minute), NearDupOptions{})
		if nd3.Duplicates != 1 || nd3.DigestedBoardDuplicates != 1 {
			t.Fatalf("run 3 neardup = %+v, want Duplicates=1 DigestedBoardDuplicates=1", nd3)
		}
		wantStatus(t, l, empKey, posting.Digested)
		wantDuplicate(t, l, jbKey, empKey)
		dupRec := rec(t, l, jbKey)
		if got := dupRec.Annotations[AnnDupMethod]; got != DupMethodExactIdentity {
			t.Fatalf("dup.method = %q, want %q", got, DupMethodExactIdentity)
		}
		if got := dupRec.Annotations[DuplicateFromKey]; got != string(posting.Digested) {
			t.Fatalf("duplicate_from = %q, want %q", got, posting.Digested)
		}

		// Two consecutive full pipeline runs after handoff write zero events and trigger zero revives/repairs.
		for run := 4; run <= 5; run++ {
			now := t3.Add(time.Duration(run) * time.Hour)
			sr1 := reconcileOne(t, l, dcBoard, now, jbPost)
			sr2 := reconcileOne(t, l, board, now, empPost)
			nd := annotate(t, l, now.Add(time.Minute), NearDupOptions{})
			if sr1.Revived != 0 || sr2.Revived != 0 || nd.WrongWayRepaired != 0 || nd.Written != 0 {
				t.Fatalf("run %d oscillated: sr1=%+v sr2=%+v nd=%+v", run, sr1, sr2, nd)
			}
		}
	})

	t.Run("shared_requisition_different_desc_and_compatible_location", func(t *testing.T) {
		wdBoard := sources.Board{ATS: posting.Workday, Token: "acme/careers", Host: "acme.wd1.myworkdayjobs.com", Company: "Acme"}
		l := openLedger(t)
		jbKey, err := posting.DiceKey("dice", "d-req-1")
		if err != nil {
			t.Fatal(err)
		}
		empKey, err := posting.WorkdayKey("acme", "careers", "JR-98765")
		if err != nil {
			t.Fatal(err)
		}
		jbPost := posting.Posting{
			Key: jbKey, ATS: posting.Dice, Company: "Acme Corp",
			Title: "Backend Developer", Location: "Austin, TX",
			URL:         "https://www.dice.com/job-detail/d-req-1?req_id=JR-98765",
			Description: shortBoardDesc,
		}
		empPost := posting.Posting{
			Key: empKey, ATS: posting.Workday, Company: "Acme",
			Title: "Staff Platform Engineer", Location: "Austin, TX; Seattle, WA",
			URL:         "https://acme.wd1.myworkdayjobs.com/careers/job/Austin-TX/Staff-Platform-Engineer_JR-98765",
			Description: empDesc,
		}

		reconcileOne(t, l, dcBoard, t0, jbPost)
		if err := l.Append(ctx, ledger.Event{V: ledger.SchemaVersion, At: t0.Add(time.Minute), Key: jbKey, Status: posting.Digested, Reason: "digested"}); err != nil {
			t.Fatal(err)
		}

		t2 := t0.Add(time.Hour)
		reconcileOne(t, l, wdBoard, t2, empPost)
		nd2 := annotate(t, l, t2.Add(time.Minute), NearDupOptions{})
		if nd2.DigestedBoardWaiting != 1 || nd2.Duplicates != 0 {
			t.Fatalf("run 2 neardup = %+v, want DigestedBoardWaiting=1 Duplicates=0", nd2)
		}

		t3 := t2.Add(time.Hour)
		if err := l.Append(ctx, ledger.Event{V: ledger.SchemaVersion, At: t3, Key: empKey, Status: posting.Digested, Reason: "digested"}); err != nil {
			t.Fatal(err)
		}
		nd3 := annotate(t, l, t3.Add(time.Minute), NearDupOptions{})
		if nd3.Duplicates != 1 || nd3.DigestedBoardDuplicates != 1 {
			t.Fatalf("run 3 neardup = %+v, want Duplicates=1 DigestedBoardDuplicates=1", nd3)
		}
		wantDuplicate(t, l, jbKey, empKey)
		dupRec := rec(t, l, jbKey)
		if got := dupRec.Annotations[AnnDupMethod]; got != DupMethodExactIdentity {
			t.Fatalf("dup.method = %q, want %q", got, DupMethodExactIdentity)
		}
		if got := dupRec.Annotations[DuplicateFromKey]; got != string(posting.Digested) {
			t.Fatalf("duplicate_from = %q, want %q", got, posting.Digested)
		}

		// Two consecutive full pipeline runs after handoff write zero events.
		for run := 4; run <= 5; run++ {
			now := t3.Add(time.Duration(run) * time.Hour)
			sr1 := reconcileOne(t, l, dcBoard, now, jbPost)
			sr2 := reconcileOne(t, l, wdBoard, now, empPost)
			nd := annotate(t, l, now.Add(time.Minute), NearDupOptions{})
			if sr1.Revived != 0 || sr2.Revived != 0 || nd.WrongWayRepaired != 0 || nd.Written != 0 {
				t.Fatalf("run %d oscillated: sr1=%+v sr2=%+v nd=%+v", run, sr1, sr2, nd)
			}
		}
	})
}

// During the waiting window (one open employer posting + one unworked Digested
// job-board copy sharing a link), urlClaim resolves the link to the unique open
// employer posting so a third job-board copy folds onto it during Reconcile.
// Ambiguous links (two employers, or a Protected/WorkedOn board copy) do not fold.
func TestURLClaimDisambiguatesWaitingWindow(t *testing.T) {
	dcBoard := sources.Board{ATS: posting.Dice, Token: "dice", Company: "Dice"}
	hmBoard := sources.Board{ATS: posting.Himalayas, Token: "himalayas", Company: "Himalayas"}
	const sharedURL = "https://boards.greenhouse.io/acme/jobs/8012345"

	t.Run("third_board_copy_folds_onto_live_employer_during_waiting_window", func(t *testing.T) {
		l := openLedger(t)
		jb1Key, _ := posting.DiceKey("dice", "d1")
		empKey, _ := posting.GreenhouseKey("acme", "8012345")
		jb2Key, _ := posting.HimalayasKey("himalayas", "acme", "h1")

		jb1 := posting.Posting{
			Key: jb1Key, ATS: posting.Dice, Company: "Acme",
			Title: "Backend Engineer", Location: "Remote",
			URL: "https://www.dice.com/job-detail/d1", ApplyURL: sharedURL,
			Description: words("shortjb1", 25),
		}
		emp := posting.Posting{
			Key: empKey, ATS: posting.Greenhouse, Company: "Acme",
			Title: "Staff Platform Engineer", Location: "Remote",
			URL: sharedURL, Description: words("empdesc", 100),
		}
		jb2 := posting.Posting{
			Key: jb2Key, ATS: posting.Himalayas, Company: "Acme",
			Title: "Systems Engineer", Location: "Remote",
			URL: "https://himalayas.app/jobs/h1", ApplyURL: sharedURL,
			Description: words("shortjb2", 25),
		}

		// jb1 digested, then emp arrives Live.
		reconcileOne(t, l, dcBoard, t0, jb1)
		if err := l.Append(ctx, ledger.Event{V: ledger.SchemaVersion, At: t0.Add(time.Minute), Key: jb1Key, Status: posting.Digested, Reason: "digested"}); err != nil {
			t.Fatal(err)
		}
		t2 := t0.Add(time.Hour)
		sEmp := reconcileOne(t, l, board, t2, emp)
		if sEmp.New != 1 || sEmp.Duplicate != 0 {
			t.Fatalf("employer reconcile = %+v, want New=1 Duplicate=0", sEmp)
		}
		nd := annotate(t, l, t2.Add(time.Minute), NearDupOptions{})
		if nd.DigestedBoardWaiting != 1 || nd.Duplicates != 0 {
			t.Fatalf("waiting neardup = %+v, want DigestedBoardWaiting=1 Duplicates=0", nd)
		}

		// Third job-board copy arrives during waiting window -> folds immediately onto empKey.
		sJB2 := reconcileOne(t, l, hmBoard, t2.Add(2*time.Minute), jb2)
		if sJB2.New != 0 || sJB2.Duplicate != 1 {
			t.Fatalf("third board copy reconcile = %+v, want New=0 Duplicate=1", sJB2)
		}
		wantDuplicate(t, l, jb2Key, empKey)
		wantLive(t, l, empKey)
		wantStatus(t, l, jb1Key, posting.Digested)
	})

	t.Run("worked_on_digested_board_keeps_shared_link_ambiguous", func(t *testing.T) {
		l := openLedger(t)
		jb1Key, _ := posting.DiceKey("dice", "d1")
		empKey, _ := posting.GreenhouseKey("acme", "8012345")
		jb2Key, _ := posting.HimalayasKey("himalayas", "acme", "h1")

		jb1 := posting.Posting{
			Key: jb1Key, ATS: posting.Dice, Company: "Acme",
			Title: "Backend Engineer", Location: "Remote", URL: sharedURL,
		}
		emp := posting.Posting{
			Key: empKey, ATS: posting.Greenhouse, Company: "Acme",
			Title: "Backend Engineer", Location: "Remote", URL: sharedURL,
		}
		jb2 := posting.Posting{
			Key: jb2Key, ATS: posting.Himalayas, Company: "Acme",
			Title: "Backend Engineer", Location: "Remote",
			URL: "https://himalayas.app/jobs/h1", ApplyURL: sharedURL,
		}

		// Seed both jb1 (Digested) and emp (Live) open on sharedURL.
		reconcileOne(t, l, dcBoard, t0, jb1)
		if err := l.Append(ctx, ledger.Event{V: ledger.SchemaVersion, At: t0.Add(time.Minute), Key: jb1Key, Status: posting.Digested}); err != nil {
			t.Fatal(err)
		}
		if err := l.Append(ctx, ledger.Event{V: ledger.SchemaVersion, At: t0.Add(2 * time.Minute), Key: empKey, Status: posting.Live, Posting: &emp}); err != nil {
			t.Fatal(err)
		}

		// With jb1 WorkedOn, urlClaim must not bypass jb1 to fold jb2 onto emp.
		rc := NewReconciler(l)
		rc.WorkedOn(func(copyKey, _ posting.Key) bool { return copyKey == jb1Key })
		s, err := rc.Reconcile(ctx, hmBoard, []posting.Posting{jb2}, t0.Add(time.Hour))
		if err != nil {
			t.Fatal(err)
		}
		if s.New != 1 || s.Duplicate != 0 {
			t.Fatalf("worked-on ambiguous reconcile = %+v, want New=1 Duplicate=0", s)
		}
		wantLive(t, l, jb2Key)
	})
}

// Wrong-way fold repair reopens a same-URL employer duplicate whose board
// survivor has a short summary and different title; once the employer reaches
// Digested, AnnotateNearDuplicates completes the handoff via exact-identity.
func TestWrongWayFoldRepairCompletesExactIdentityHandoff(t *testing.T) {
	dcBoard := sources.Board{ATS: posting.Dice, Token: "dice", Company: "Dice"}
	const sharedURL = "https://boards.greenhouse.io/acme/jobs/9012345"

	l := openLedger(t)
	jbKey, _ := posting.DiceKey("dice", "d-ww-1")
	empKey, _ := posting.GreenhouseKey("acme", "9012345")

	jbPost := posting.Posting{
		Key: jbKey, ATS: posting.Dice, Company: "Acme",
		Title: "Cloud Developer", Location: "Seattle, WA",
		URL: "https://www.dice.com/job-detail/d-ww-1", ApplyURL: sharedURL,
		Description: words("shortww", 25),
	}
	empPost := posting.Posting{
		Key: empKey, ATS: posting.Greenhouse, Company: "Acme",
		Title: "Principal Infrastructure Engineer", Location: "Seattle, WA",
		URL: sharedURL, Description: words("empww", 100),
	}

	// Seed legacy wrong-way fold: unworked Digested jb, employer Duplicate of jb via same url.
	reconcileOne(t, l, dcBoard, t0, jbPost)
	if err := l.Append(ctx, ledger.Event{V: ledger.SchemaVersion, At: t0.Add(time.Minute), Key: jbKey, Status: posting.Digested, Reason: "digested"}); err != nil {
		t.Fatal(err)
	}
	if err := l.Append(ctx, ledger.Event{
		V: ledger.SchemaVersion, At: t0.Add(2 * time.Minute), Key: empKey, Status: posting.Live, Posting: &empPost,
	}); err != nil {
		t.Fatal(err)
	}
	if err := l.Append(ctx, ledger.Event{
		V: ledger.SchemaVersion, At: t0.Add(3 * time.Minute), Key: empKey, Status: posting.Duplicate,
		Annotations: map[string]string{DuplicateOfKey: string(jbKey)},
		Reason:      "duplicate of " + string(jbKey) + " (same url)",
	}); err != nil {
		t.Fatal(err)
	}

	// Run 1: repairWrongWayFolds reopens emp as Live; jb waits for emp to reach Digested.
	t1Run := t0.Add(time.Hour)
	nd1 := annotate(t, l, t1Run, NearDupOptions{})
	if nd1.WrongWayRepaired != 1 || nd1.DigestedBoardWaiting != 1 || nd1.Duplicates != 0 {
		t.Fatalf("run 1 neardup = %+v, want WrongWayRepaired=1 DigestedBoardWaiting=1 Duplicates=0", nd1)
	}
	wantLive(t, l, empKey)
	wantStatus(t, l, jbKey, posting.Digested)

	// Employer reaches Digested.
	t2Run := t1Run.Add(time.Hour)
	if err := l.Append(ctx, ledger.Event{V: ledger.SchemaVersion, At: t2Run, Key: empKey, Status: posting.Digested, Reason: "digested"}); err != nil {
		t.Fatal(err)
	}

	// Run 2: jb folds onto emp via exact-identity.
	nd2 := annotate(t, l, t2Run.Add(time.Minute), NearDupOptions{})
	if nd2.WrongWayRepaired != 0 || nd2.Duplicates != 1 || nd2.DigestedBoardDuplicates != 1 {
		t.Fatalf("run 2 neardup = %+v, want Duplicates=1 DigestedBoardDuplicates=1", nd2)
	}
	wantStatus(t, l, empKey, posting.Digested)
	wantDuplicate(t, l, jbKey, empKey)
	dupRec := rec(t, l, jbKey)
	if got := dupRec.Annotations[AnnDupMethod]; got != DupMethodExactIdentity {
		t.Fatalf("dup.method = %q, want %q", got, DupMethodExactIdentity)
	}

	// Two consecutive full pipeline runs write zero events and trigger zero revives/repairs.
	for run := 3; run <= 4; run++ {
		now := t2Run.Add(time.Duration(run) * time.Hour)
		sr1 := reconcileOne(t, l, dcBoard, now, jbPost)
		sr2 := reconcileOne(t, l, board, now, empPost)
		nd := annotate(t, l, now.Add(time.Minute), NearDupOptions{})
		if sr1.Revived != 0 || sr2.Revived != 0 || nd.WrongWayRepaired != 0 || nd.Written != 0 {
			t.Fatalf("run %d oscillated: sr1=%+v sr2=%+v nd=%+v", run, sr1, sr2, nd)
		}
	}
}

// Guardrails for exact-identity handoff:
//   - Protected and non-carryover WorkedOn copies stay kept; CarryOver=true folds.
//   - Cross-country pairs, conflicting-requisition pairs, ambiguous multi-employer
//     links, and unrelated companies sharing a requisition ID never fold.
//   - decideLeaf treats records with exact-identity candidates as non-leaves.
func TestExactIdentityHandoffGuardrailsAndDecideLeaf(t *testing.T) {
	shortDesc := words("guardrail", 25)
	empDesc := words("empguardrail", 100)
	putPost := func(t *testing.T, l ledger.Ledger, p posting.Posting, at time.Time, st posting.Status) {
		t.Helper()
		if err := l.Append(ctx, ledger.Event{V: ledger.SchemaVersion, At: at, Key: p.Key, Status: posting.Live, Posting: &p}); err != nil {
			t.Fatal(err)
		}
		if st != posting.Live {
			if err := l.Append(ctx, ledger.Event{V: ledger.SchemaVersion, At: at.Add(time.Second), Key: p.Key, Status: st, Reason: "test"}); err != nil {
				t.Fatal(err)
			}
		}
	}

	t.Run("protected_and_worked_on_carryover_policy", func(t *testing.T) {
		const u = "https://boards.greenhouse.io/acme/jobs/5551111"
		for _, tc := range []struct {
			name        string
			opt         func(jb posting.Key) NearDupOptions
			wantDup     int
			wantKept    int
			wantCarried int
		}{
			{
				name: "protected_stays_open",
				opt: func(jb posting.Key) NearDupOptions {
					return NearDupOptions{Protected: func(k posting.Key) bool { return k == jb }}
				},
				wantKept: 1,
			},
			{
				name: "worked_on_without_carryover_stays_open",
				opt: func(jb posting.Key) NearDupOptions {
					return NearDupOptions{WorkedOn: func(c, _ posting.Key) bool { return c == jb }}
				},
				wantKept: 1,
			},
			{
				name: "worked_on_with_failing_carryover_stays_open",
				opt: func(jb posting.Key) NearDupOptions {
					return NearDupOptions{
						WorkedOn:  func(c, _ posting.Key) bool { return c == jb },
						CarryOver: func(_, _ posting.Key) bool { return false },
					}
				},
				wantKept: 1,
			},
			{
				name: "worked_on_with_succeeding_carryover_folds",
				opt: func(jb posting.Key) NearDupOptions {
					return NearDupOptions{
						WorkedOn:  func(c, _ posting.Key) bool { return c == jb },
						CarryOver: func(_, _ posting.Key) bool { return true },
					}
				},
				wantDup:     1,
				wantCarried: 1,
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				l := openLedger(t)
				jbKey, _ := posting.DiceKey("dice", "d1")
				empKey, _ := posting.GreenhouseKey("acme", "5551111")
				putPost(t, l, posting.Posting{
					Key: jbKey, ATS: posting.Dice, Company: "Acme", Title: "Dev", Location: "Austin, TX",
					URL: "https://www.dice.com/job-detail/d1", ApplyURL: u, Description: shortDesc,
				}, t0, posting.Digested)
				putPost(t, l, posting.Posting{
					Key: empKey, ATS: posting.Greenhouse, Company: "Acme", Title: "Staff Engineer", Location: "Austin, TX",
					URL: u, Description: empDesc,
				}, t1, posting.Digested)

				nd := annotate(t, l, t1.Add(time.Minute), tc.opt(jbKey))
				if nd.Duplicates != tc.wantDup || nd.DigestedBoardKept != tc.wantKept || nd.DigestedBoardCarriedOver != tc.wantCarried {
					t.Fatalf("neardup = %+v, want Duplicates=%d Kept=%d CarriedOver=%d", nd, tc.wantDup, tc.wantKept, tc.wantCarried)
				}
				if tc.wantDup == 1 {
					wantDuplicate(t, l, jbKey, empKey)
				} else {
					wantStatus(t, l, jbKey, posting.Digested)
				}
			})
		}
	})

	t.Run("cross_country_exact_url_blocked", func(t *testing.T) {
		l := openLedger(t)
		const u = "https://boards.greenhouse.io/acme/jobs/5552222"
		jbKey, _ := posting.DiceKey("dice", "d-cc")
		empKey, _ := posting.GreenhouseKey("acme", "5552222")
		putPost(t, l, posting.Posting{
			Key: jbKey, ATS: posting.Dice, Company: "Acme", Title: "Engineer", Location: "Austin, TX",
			ApplyURL: u, Description: shortDesc,
		}, t0, posting.Digested)
		putPost(t, l, posting.Posting{
			Key: empKey, ATS: posting.Greenhouse, Company: "Acme", Title: "Engineer", Location: "Toronto, ON",
			URL: u, Description: empDesc,
		}, t1, posting.Digested)

		nd := annotate(t, l, t1.Add(time.Minute), NearDupOptions{})
		if nd.Duplicates != 0 {
			t.Fatalf("cross-country exact URL folded: %+v", nd)
		}
		wantStatus(t, l, jbKey, posting.Digested)
		wantStatus(t, l, empKey, posting.Digested)
	})

	t.Run("conflicting_requisitions_on_exact_url_blocked", func(t *testing.T) {
		l := openLedger(t)
		const u = "https://boards.greenhouse.io/acme/jobs/5553333"
		jbKey, _ := posting.DiceKey("dice", "d-cr")
		empKey, _ := posting.GreenhouseKey("acme", "5553333")
		putPost(t, l, posting.Posting{
			Key: jbKey, ATS: posting.Dice, Company: "Acme", Title: "Engineer", Location: "Austin, TX",
			URL: "https://www.dice.com/job-detail/d-cr?req_id=JR-1001", ApplyURL: u, Description: shortDesc,
		}, t0, posting.Digested)
		putPost(t, l, posting.Posting{
			Key: empKey, ATS: posting.Greenhouse, Company: "Acme", Title: "Engineer", Location: "Austin, TX",
			URL: u, ApplyURL: "https://acme.com/apply?req_id=JR-2002", Description: empDesc,
		}, t1, posting.Digested)

		nd := annotate(t, l, t1.Add(time.Minute), NearDupOptions{})
		if nd.Duplicates != 0 {
			t.Fatalf("conflicting requisitions folded: %+v", nd)
		}
		wantStatus(t, l, jbKey, posting.Digested)
		wantStatus(t, l, empKey, posting.Digested)
	})

	t.Run("ambiguous_two_employers_on_same_url_blocked", func(t *testing.T) {
		l := openLedger(t)
		const u = "https://boards.greenhouse.io/acme/jobs/5554444"
		jbKey, _ := posting.DiceKey("dice", "d-amb")
		emp1Key, _ := posting.GreenhouseKey("acme", "5554444")
		emp2Key, _ := posting.LeverKey("acme", "5554444")
		putPost(t, l, posting.Posting{
			Key: jbKey, ATS: posting.Dice, Company: "Acme", Title: "Engineer", Location: "Austin, TX",
			ApplyURL: u, Description: shortDesc,
		}, t0, posting.Digested)
		putPost(t, l, posting.Posting{
			Key: emp1Key, ATS: posting.Greenhouse, Company: "Acme", Title: "Role A", Location: "Austin, TX",
			URL: u, Description: empDesc,
		}, t1, posting.Digested)
		putPost(t, l, posting.Posting{
			Key: emp2Key, ATS: posting.Lever, Company: "Acme", Title: "Role B", Location: "Austin, TX",
			URL: u, Description: words("otheremp", 100),
		}, t1.Add(time.Second), posting.Digested)

		nd := annotate(t, l, t1.Add(time.Minute), NearDupOptions{})
		if nd.Duplicates != 0 {
			t.Fatalf("ambiguous multi-employer link folded: %+v", nd)
		}
		wantStatus(t, l, jbKey, posting.Digested)
	})

	t.Run("shared_requisition_cross_country_and_unrelated_company_blocked", func(t *testing.T) {
		l := openLedger(t)
		jbKey, _ := posting.DiceKey("dice", "d-req-cc")
		empCrossCountry, _ := posting.WorkdayKey("acme", "careers", "JR-77777")
		empOtherCo, _ := posting.WorkdayKey("globex", "careers", "JR-77777")
		putPost(t, l, posting.Posting{
			Key: jbKey, ATS: posting.Dice, Company: "Acme", Title: "Engineer", Location: "Austin, TX",
			URL: "https://www.dice.com/job-detail/d-req-cc?req_id=JR-77777", Description: shortDesc,
		}, t0, posting.Digested)
		putPost(t, l, posting.Posting{
			Key: empCrossCountry, ATS: posting.Workday, Company: "Acme", Title: "Engineer", Location: "Toronto, ON",
			URL: "https://acme.wd1.myworkdayjobs.com/careers/job/Toronto/Engineer_JR-77777", Description: empDesc,
		}, t1, posting.Digested)
		putPost(t, l, posting.Posting{
			Key: empOtherCo, ATS: posting.Workday, Company: "Globex", Title: "Engineer", Location: "Austin, TX",
			URL: "https://globex.wd1.myworkdayjobs.com/careers/job/Austin/Engineer_JR-77777", Description: words("globexdesc", 100),
		}, t1.Add(time.Second), posting.Digested)

		nd := annotate(t, l, t1.Add(time.Minute), NearDupOptions{})
		if nd.Duplicates != 0 {
			t.Fatalf("cross-country or unrelated-company req folded: %+v", nd)
		}
		wantStatus(t, l, jbKey, posting.Digested)
	})

	// A requisition id alone is issued per employer: two employers whose names
	// only relate (here, by their first word or subset) can each have JR-77777.
	// A non-exact related company match requires both descriptions to meet
	// NearDupMinWords and corroborate with lexical overlap; a 25-word stub stays
	// open, while the exact same employer name folds without reading descriptions.
	t.Run("shared_requisition_related_company_needs_title_agreement", func(t *testing.T) {
		for _, tc := range []struct {
			name, boardCo, boardTitle, empCo, empTitle string
			wantDup                                    int
		}{
			{name: "first_word_only_different_title", boardCo: "Acme Health", boardTitle: "Data Engineer", empCo: "Acme Energy", empTitle: "Field Service Technician", wantDup: 0},
			{name: "first_word_only_same_title_short_stub", boardCo: "Acme Health", boardTitle: "Data Engineer", empCo: "Acme Health Partners", empTitle: "Data Engineer", wantDup: 0},
			{name: "same_company_different_title", boardCo: "Acme Corp", boardTitle: "Backend Developer", empCo: "Acme", empTitle: "Staff Platform Engineer", wantDup: 1},
		} {
			t.Run(tc.name, func(t *testing.T) {
				l := openLedger(t)
				jbKey, _ := posting.DiceKey("dice", "d-req-rel")
				empKey, _ := posting.WorkdayKey("acmeco", "careers", "JR-77777")
				putPost(t, l, posting.Posting{
					Key: jbKey, ATS: posting.Dice, Company: tc.boardCo, Title: tc.boardTitle, Location: "Austin, TX",
					URL: "https://www.dice.com/job-detail/d-req-rel?req_id=JR-77777", Description: shortDesc,
				}, t0, posting.Digested)
				putPost(t, l, posting.Posting{
					Key: empKey, ATS: posting.Workday, Company: tc.empCo, Title: tc.empTitle, Location: "Austin, TX",
					URL: "https://acmeco.wd1.myworkdayjobs.com/careers/job/Austin/Role_JR-77777", Description: empDesc,
				}, t1, posting.Digested)

				nd := annotate(t, l, t1.Add(time.Minute), NearDupOptions{})
				if nd.Duplicates != tc.wantDup {
					t.Fatalf("neardup = %+v, want Duplicates=%d", nd, tc.wantDup)
				}
				if tc.wantDup == 1 {
					wantDuplicate(t, l, jbKey, empKey)
					if got := rec(t, l, jbKey).Annotations[AnnDupMethod]; got != DupMethodExactIdentity {
						t.Fatalf("dup.method = %q, want %q", got, DupMethodExactIdentity)
					}
				} else {
					wantStatus(t, l, jbKey, posting.Digested)
				}
			})
		}
	})

	t.Run("shared_requisition_related_company_text_corroboration", func(t *testing.T) {
		// 80 shared words + 20 distinct words on one side gives Jaccard ~0.78:
		// >= NearDupRelatedReqMinOverlap (0.60) and < NearDupDuplicate (0.90),
		// isolating the requisition corroboration path from plain lexical related.
		shared80 := words("corroborated", 80)
		boardOverlap := shared80 + " " + words("boardextra", 20)
		empOverlap := shared80

		t.Run("unrelated_first_word_employers_zero_overlap_kept_open", func(t *testing.T) {
			l := openLedger(t)
			jbKey, _ := posting.DiceKey("dice", "d-amex-aa")
			empKey, _ := posting.WorkdayKey("aa", "careers", "R-10001")
			putPost(t, l, posting.Posting{
				Key: jbKey, ATS: posting.Dice, Company: "American Express", Title: "Senior Software Engineer", Location: "Austin, TX",
				URL: "https://www.dice.com/job-detail/d-amex-aa?req_id=R-10001", Description: words("amexrole", 80),
			}, t0, posting.Live)
			putPost(t, l, posting.Posting{
				Key: empKey, ATS: posting.Workday, Company: "American Airlines", Title: "Senior Software Engineer", Location: "Austin, TX",
				URL: "https://aa.wd1.myworkdayjobs.com/careers/job/Austin/SWE_R-10001", Description: words("airlinesrole", 80),
			}, t1, posting.Live)

			nd := annotate(t, l, t1.Add(time.Minute), NearDupOptions{})
			if nd.Duplicates != 0 {
				t.Fatalf("unrelated first-word employers folded: %+v", nd)
			}
			wantLive(t, l, jbKey)
			wantLive(t, l, empKey)
		})

		t.Run("non_generic_subset_company_unrelated_descriptions_kept_open", func(t *testing.T) {
			l := openLedger(t)
			jbKey, _ := posting.DiceKey("dice", "d-apex")
			empKey, _ := posting.WorkdayKey("apexbio", "careers", "R-10001")
			putPost(t, l, posting.Posting{
				Key: jbKey, ATS: posting.Dice, Company: "Apex", Title: "Data Engineer", Location: "Austin, TX",
				URL: "https://www.dice.com/job-detail/d-apex?req_id=R-10001", Description: words("apexlogistics", 80),
			}, t0, posting.Live)
			putPost(t, l, posting.Posting{
				Key: empKey, ATS: posting.Workday, Company: "Apex Bio", Title: "Data Engineer", Location: "Austin, TX",
				URL: "https://apexbio.wd1.myworkdayjobs.com/careers/job/Austin/DE_R-10001", Description: words("apexbiotech", 80),
			}, t1, posting.Live)

			nd := annotate(t, l, t1.Add(time.Minute), NearDupOptions{})
			if nd.Duplicates != 0 {
				t.Fatalf("subset company with unrelated descriptions folded: %+v", nd)
			}
			wantLive(t, l, jbKey)
			wantLive(t, l, empKey)
		})

		t.Run("related_company_overlapping_descriptions_folds_as_board_fit", func(t *testing.T) {
			l := openLedger(t)
			jbKey, _ := posting.DiceKey("dice", "d-acme-overlap")
			empKey, _ := posting.WorkdayKey("acme", "careers", "R-20002")
			putPost(t, l, posting.Posting{
				Key: jbKey, ATS: posting.Dice, Company: "Acme Health", Title: "Data Engineer", Location: "Austin, TX",
				URL: "https://www.dice.com/job-detail/d-acme-overlap?req_id=R-20002", Description: boardOverlap,
			}, t0, posting.Digested)
			putPost(t, l, posting.Posting{
				Key: empKey, ATS: posting.Workday, Company: "Acme Health Partners", Title: "Data Engineer", Location: "Austin, TX",
				URL: "https://acme.wd1.myworkdayjobs.com/careers/job/Austin/DE_R-20002", Description: empOverlap,
			}, t1, posting.Digested)

			nd := annotate(t, l, t1.Add(time.Minute), NearDupOptions{})
			if nd.Duplicates != 1 || nd.CompanyWidened != 1 {
				t.Fatalf("neardup = %+v, want Duplicates=1 CompanyWidened=1", nd)
			}
			wantDuplicate(t, l, jbKey, empKey)
			got := rec(t, l, jbKey)
			if got.Annotations[AnnDupMethod] != DupMethodBoardFit {
				t.Fatalf("dup.method = %q, want %q", got.Annotations[AnnDupMethod], DupMethodBoardFit)
			}
			if !strings.Contains(got.Annotations[AnnDupWidened], "company") {
				t.Fatalf("dup.widened = %q, want to contain %q", got.Annotations[AnnDupWidened], "company")
			}
		})

		t.Run("related_company_wrapped_containment_folds_as_board_fit", func(t *testing.T) {
			l := openLedger(t)
			jbKey, _ := posting.DiceKey("dice", "d-acme-wrap")
			empKey, _ := posting.WorkdayKey("acme", "careers", "R-20003")
			// Board wraps the employer's 110-word description after a 130-word
			// preamble so window Jaccard < 0.60, while guarded containment >= 0.60.
			empFull := words("acmeempbody", 110)
			boardWrap := words("boardpreamble", 130) + " " + words("acmeempbody", 90)
			putPost(t, l, posting.Posting{
				Key: jbKey, ATS: posting.Dice, Company: "Acme Health", Title: "Data Engineer", Location: "Austin, TX",
				URL: "https://www.dice.com/job-detail/d-acme-wrap?req_id=R-20003", Description: boardWrap,
			}, t0, posting.Digested)
			putPost(t, l, posting.Posting{
				Key: empKey, ATS: posting.Workday, Company: "Acme Health Partners", Title: "Data Engineer", Location: "Austin, TX",
				URL: "https://acme.wd1.myworkdayjobs.com/careers/job/Austin/DE_R-20003", Description: empFull,
			}, t1, posting.Digested)

			nd := annotate(t, l, t1.Add(time.Minute), NearDupOptions{})
			if nd.Duplicates != 1 || nd.CompanyWidened != 1 || nd.TextWidened != 1 {
				t.Fatalf("neardup = %+v, want Duplicates=1 CompanyWidened=1 TextWidened=1", nd)
			}
			wantDuplicate(t, l, jbKey, empKey)
			got := rec(t, l, jbKey)
			if got.Annotations[AnnDupMethod] != DupMethodBoardFit {
				t.Fatalf("dup.method = %q, want %q", got.Annotations[AnnDupMethod], DupMethodBoardFit)
			}
			if got.Annotations[AnnDupWidened] != "company,text" {
				t.Fatalf("dup.widened = %q, want %q", got.Annotations[AnnDupWidened], "company,text")
			}
			if got.Annotations[AnnDupContainment] == "" {
				t.Fatalf("expected AnnDupContainment to be set on text-widened fold")
			}
		})

		t.Run("related_company_conflicting_modes_rejected", func(t *testing.T) {
			l := openLedger(t)
			jbKey, _ := posting.DiceKey("dice", "d-acme-mode")
			empKey, _ := posting.WorkdayKey("acme", "careers", "R-20004")
			putPost(t, l, posting.Posting{
				Key: jbKey, ATS: posting.Dice, Company: "Acme Health", Title: "Data Engineer (Remote)", Location: "Austin, TX",
				URL: "https://www.dice.com/job-detail/d-acme-mode?req_id=R-20004", Description: boardOverlap,
			}, t0, posting.Digested)
			putPost(t, l, posting.Posting{
				Key: empKey, ATS: posting.Workday, Company: "Acme Health Partners", Title: "Data Engineer (Onsite)", Location: "Austin, TX",
				URL: "https://acme.wd1.myworkdayjobs.com/careers/job/Austin/DE_R-20004", Description: empOverlap,
			}, t1, posting.Digested)

			nd := annotate(t, l, t1.Add(time.Minute), NearDupOptions{})
			if nd.Duplicates != 0 {
				t.Fatalf("conflicting work modes folded: %+v", nd)
			}
			wantStatus(t, l, jbKey, posting.Digested)
		})

		t.Run("generic_employer_word_only_rejected_even_with_overlap", func(t *testing.T) {
			for _, tc := range []struct {
				name, boardCo, empCo string
			}{
				{name: "american_first_word", boardCo: "American Express", empCo: "American Airlines"},
				{name: "global_tech_subset", boardCo: "Global Tech", empCo: "Global Tech Partners"},
			} {
				t.Run(tc.name, func(t *testing.T) {
					l := openLedger(t)
					jbKey, _ := posting.DiceKey("dice", "d-gen-"+tc.name)
					empKey, _ := posting.WorkdayKey("gen", "careers", "R-20005")
					putPost(t, l, posting.Posting{
						Key: jbKey, ATS: posting.Dice, Company: tc.boardCo, Title: "Data Engineer", Location: "Austin, TX",
						URL: "https://www.dice.com/job-detail/d-gen?req_id=R-20005", Description: boardOverlap,
					}, t0, posting.Digested)
					putPost(t, l, posting.Posting{
						Key: empKey, ATS: posting.Workday, Company: tc.empCo, Title: "Data Engineer", Location: "Austin, TX",
						URL: "https://gen.wd1.myworkdayjobs.com/careers/job/Austin/DE_R-20005", Description: empOverlap,
					}, t1, posting.Digested)

					nd := annotate(t, l, t1.Add(time.Minute), NearDupOptions{})
					if nd.Duplicates != 0 {
						t.Fatalf("generic-word-only company match folded: %+v", nd)
					}
					wantStatus(t, l, jbKey, posting.Digested)
				})
			}
		})

		t.Run("related_max_names_blocks_related_req_but_keeps_exact_company", func(t *testing.T) {
			l := openLedger(t)
			// 3 distinct employer names (> NearDupRelatedMaxNames = 2) share R-30001.
			emp1, _ := posting.WorkdayKey("acme1", "careers", "R-30001")
			emp2, _ := posting.WorkdayKey("acme2", "careers", "R-30001")
			emp3, _ := posting.WorkdayKey("acme3", "careers", "R-30001")
			jbRel, _ := posting.DiceKey("dice", "d-max-rel")
			jbExact, _ := posting.DiceKey("dice", "d-max-exact")

			putPost(t, l, posting.Posting{
				Key: emp1, ATS: posting.Workday, Company: "Acme Alpha", Title: "Data Engineer", Location: "Austin, TX",
				URL: "https://acme1.wd1.myworkdayjobs.com/careers/job/Austin/DE_R-30001", Description: empOverlap,
			}, t0, posting.Digested)
			putPost(t, l, posting.Posting{
				Key: emp2, ATS: posting.Workday, Company: "Acme Beta", Title: "Data Engineer", Location: "Austin, TX",
				URL: "https://acme2.wd1.myworkdayjobs.com/careers/job/Austin/DE_R-30001", Description: words("betadesc", 80),
			}, t0.Add(time.Second), posting.Digested)
			putPost(t, l, posting.Posting{
				Key: emp3, ATS: posting.Workday, Company: "Acme Gamma", Title: "Data Engineer", Location: "Austin, TX",
				URL: "https://acme3.wd1.myworkdayjobs.com/careers/job/Austin/DE_R-30001", Description: words("gammadesc", 80),
			}, t0.Add(2*time.Second), posting.Digested)
			// Related company board copy: must NOT fold because R-30001 has > NearDupRelatedMaxNames employers.
			putPost(t, l, posting.Posting{
				Key: jbRel, ATS: posting.Dice, Company: "Acme Alpha Partners", Title: "Data Engineer", Location: "Austin, TX",
				URL: "https://www.dice.com/job-detail/d-max-rel?req_id=R-30001", Description: boardOverlap,
			}, t1, posting.Digested)
			// Exact company board copy with short stub: MUST still fold via exact-identity.
			putPost(t, l, posting.Posting{
				Key: jbExact, ATS: posting.Dice, Company: "Acme Alpha", Title: "Data Engineer", Location: "Austin, TX",
				URL: "https://www.dice.com/job-detail/d-max-exact?req_id=R-30001", Description: shortDesc,
			}, t1.Add(time.Second), posting.Digested)

			nd := annotate(t, l, t1.Add(time.Minute), NearDupOptions{})
			if nd.Duplicates != 1 {
				t.Fatalf("neardup = %+v, want Duplicates=1 (exact only)", nd)
			}
			wantStatus(t, l, jbRel, posting.Digested)
			wantDuplicate(t, l, jbExact, emp1)
			if got := rec(t, l, jbExact).Annotations[AnnDupMethod]; got != DupMethodExactIdentity {
				t.Fatalf("exact company dup.method = %q, want %q", got, DupMethodExactIdentity)
			}
		})

		// leafLedger writes the employer (titled empTitle, a different role
		// from the copies' "Data Engineer", so the agency index and the
		// related lookup do not hold the copies back on their own) and two
		// related-company copies; the employer carries requisition empReq.
		leafLedger := func(t *testing.T, empReq string) (*ledger.File, posting.Key, posting.Key) {
			t.Helper()
			l := openLedger(t)
			empKey, _ := posting.WorkdayKey("acme", "careers", empReq)
			jb1Key, _ := posting.DiceKey("dice", "d-rel-leaf-1")
			jb2Key, _ := posting.HimalayasKey("himalayas", "acme", "h-rel-leaf-2")
			putPost(t, l, posting.Posting{
				Key: empKey, ATS: posting.Workday, Company: "Acme Health Partners",
				Title: "Data Engineer (Platform)", Location: "Austin, TX",
				URL: "https://acme.wd1.myworkdayjobs.com/careers/job/Austin/DE_" + empReq, Description: empOverlap,
			}, t0, posting.Live)
			putPost(t, l, posting.Posting{
				Key: jb1Key, ATS: posting.Dice, Company: "Acme Health",
				Title: "Data Engineer", Location: "Austin, TX",
				URL: "https://www.dice.com/job-detail/d-rel-leaf-1?req_id=R-40001", Description: boardOverlap,
			}, t0.Add(time.Minute), posting.Live)
			putPost(t, l, posting.Posting{
				Key: jb2Key, ATS: posting.Himalayas, Company: "Acme Health",
				Title: "Data Engineer", Location: "Austin, TX",
				Description: boardOverlap,
			}, t0.Add(2*time.Minute), posting.Live)
			return l, jb1Key, jb2Key
		}

		t.Run("decideLeaf_consistent_with_related_req_corroboration_control", func(t *testing.T) {
			// Control: without the shared requisition nothing else holds jb1
			// back, so decideLeaf accepts it as a leaf and the expired
			// deadline still decides jb2 (onto jb1).
			l, jb1Key, jb2Key := leafLedger(t, "R-49999")
			rep, err := AnnotateNearDuplicates(ctx, l, t0.Add(time.Hour), NearDupOptions{Deadline: -time.Second})
			if err != nil {
				t.Fatal(err)
			}
			if rep.Written == 0 {
				t.Fatalf("control: want jb1 accepted as a leaf and jb2 decided: rep=%+v", rep)
			}
			wantDuplicate(t, l, jb2Key, jb1Key)
		})

		t.Run("decideLeaf_consistent_with_related_req_corroboration", func(t *testing.T) {
			// When jb1 shares a req ID with a related employer with overlapping
			// descriptions (< NearDupDuplicate so only exactIdentityCandidates
			// admits it), decideLeaf(jb1) must return false under an expired
			// deadline. The employer's distinct role isolates that check.
			l, jb1Key, jb2Key := leafLedger(t, "R-40001")
			if ra, rb := roleTitle("Data Engineer (Platform)"), roleTitle("Data Engineer"); ra == rb {
				t.Fatalf("setup: employer role %q must differ from the copies' %q", ra, rb)
			}

			rep, err := AnnotateNearDuplicates(ctx, l, t0.Add(time.Hour), NearDupOptions{Deadline: -time.Second})
			if err != nil {
				t.Fatal(err)
			}
			if !rep.Partial || rep.Written != 0 {
				t.Fatalf("expired deadline should leave jb2 undecided when jb1 has corroborated related-company req candidate: rep=%+v", rep)
			}
			wantLive(t, l, jb1Key)
			wantLive(t, l, jb2Key)
		})
	})

	t.Run("decideLeaf_treats_exact_identity_candidate_as_non_leaf", func(t *testing.T) {
		l := openLedger(t)
		const u = "https://boards.greenhouse.io/acme/jobs/5556666"
		empKey, _ := posting.GreenhouseKey("acme", "5556666")
		jb1Key, _ := posting.DiceKey("dice", "d-leaf-1")
		jb2Key, _ := posting.HimalayasKey("himalayas", "acme", "h-leaf-2")

		// emp and jb1 share ONLY exact URL (different title, 25-word desc -> no lexical/related/agency candidates).
		// jb2 (newest) shares title & 100-word desc with jb1, so under an expired deadline
		// deciding jb2 checks decideLeaf(jb1). Because jb1 has an exact-identity employer
		// candidate (emp), decideLeaf(jb1) must return false instead of treating jb1 as a survivor.
		sharedBoardDesc := words("boardchain", 100)
		putPost(t, l, posting.Posting{
			Key: empKey, ATS: posting.Greenhouse, Company: "Acme",
			Title: "Principal Systems Architect", Location: "Austin, TX",
			URL: u, Description: shortDesc,
		}, t0, posting.Live)
		putPost(t, l, posting.Posting{
			Key: jb1Key, ATS: posting.Dice, Company: "Acme",
			Title: "Backend Developer", Location: "Austin, TX",
			URL: "https://www.dice.com/job-detail/d-leaf-1", ApplyURL: u,
			Description: sharedBoardDesc,
		}, t0.Add(time.Minute), posting.Live)
		putPost(t, l, posting.Posting{
			Key: jb2Key, ATS: posting.Himalayas, Company: "Acme",
			Title: "Backend Developer", Location: "Austin, TX",
			Description: sharedBoardDesc,
		}, t0.Add(2*time.Minute), posting.Live)

		rep, err := AnnotateNearDuplicates(ctx, l, t0.Add(time.Hour), NearDupOptions{Deadline: -time.Second})
		if err != nil {
			t.Fatal(err)
		}
		if !rep.Partial || rep.Written != 0 {
			t.Fatalf("expired deadline should leave jb2 undecided when jb1 has exact-identity candidate: rep=%+v", rep)
		}
		wantLive(t, l, jb1Key)
		wantLive(t, l, jb2Key)
	})
}

func TestRelatedCompanyNotGeneric(t *testing.T) {
	for _, tc := range []struct {
		a, b string
		want bool
	}{
		{"American Airlines", "American Express", false},
		{"American", "American Airlines", false},
		{"Global Tech", "Global Tech Partners", false},
		{"Global Tech", "Global Technology", false},
		{"American", "AmericanAirlines", false},
		{"Acme Health", "Acme Health Partners", true},
		{"Apex", "Apex Bio", true},
		{"Snap", "Snapchat", true},
		{"PaloAlto Networks", "Palo Alto Networks", true},
		{"Acme", "Acme", false},
		{"Acme", "Globex", false},
	} {
		a, b := looseCompany(tc.a), looseCompany(tc.b)
		if got := relatedCompanyNotGeneric(a, b); got != tc.want {
			t.Errorf("relatedCompanyNotGeneric(%q, %q) = %v, want %v", tc.a, tc.b, got, tc.want)
		}
		if got := relatedCompanyNotGeneric(b, a); got != tc.want {
			t.Errorf("relatedCompanyNotGeneric(%q, %q) = %v, want %v (symmetric)", tc.b, tc.a, got, tc.want)
		}
	}
}

func TestExactIdentityCandidatesHonorsStopDuringDescriptionRead(t *testing.T) {
	empKey, _ := posting.WorkdayKey("acme", "careers", "R-50001")
	jbKey, _ := posting.DiceKey("dice", "d-stop")
	emp := &dupRec{
		rec: ledger.Record{Key: empKey, Status: posting.Live, Posting: posting.Posting{
			Key: empKey, ATS: posting.Workday, Company: "Acme Health Partners",
			Title: "Data Engineer", Location: "Austin, TX", Description: words("stoptest", 80),
		}},
		company: looseCompany("Acme Health Partners"),
		role:    roleTitle("Data Engineer"),
		tier:    tierEmployer,
		reqs:    []string{"r50001"},
	}
	jb := &dupRec{
		rec: ledger.Record{Key: jbKey, Status: posting.Live, Posting: posting.Posting{
			Key: jbKey, ATS: posting.Dice, Company: "Acme Health",
			Title: "Data Engineer", Location: "Austin, TX", Description: words("stoptest", 80),
		}},
		company: looseCompany("Acme Health"),
		role:    roleTitle("Data Engineer"),
		tier:    tierJobBoard,
		reqs:    []string{"r50001"},
	}
	d := &nearDup{
		recs:     []*dupRec{emp, jb},
		reqIndex: map[string][]int{"r50001": {0, 1}},
	}
	calls := 0
	stop := func() bool {
		calls++
		// Let the outer req loop pass (call 1), then trigger right before reading descriptions (call 2).
		return calls >= 2
	}
	cands, ok := d.exactIdentityCandidates(1, stop)
	if ok || len(cands) != 0 {
		t.Fatalf("expected stop() to abort exactIdentityCandidates before description read: cands=%v ok=%v", cands, ok)
	}
	if jb.read || emp.read {
		t.Fatalf("descriptions were read after stop() triggered: jb.read=%v emp.read=%v", jb.read, emp.read)
	}
}
