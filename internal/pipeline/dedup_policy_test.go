package pipeline

import (
	"context"
	"errors"
	"fmt"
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

// Unified directional place matching:
//   - Never folds a multi-city subject onto a single-city survivor on cross-board pairs.
//   - Rejects conflicting remoteScopeKey values across every non-equal fit path.
//   - Fails closed on cross-country, unknown-country, empty/malformed inputs.
func TestDirectionalPlaceFitAndRemoteScopeEnforcement(t *testing.T) {
	t.Run("remote_scope_conflicts_rejected_across_all_partial_fit_paths", func(t *testing.T) {
		for _, tc := range []struct {
			name     string
			subject  string
			survivor string
		}{
			{"placeCountry_two_scopes", "Remote - US", "Remote (US, Canada)"},
			{"placeCountry_scope_vs_city_with_different_scope", "Remote (US, Canada)", "Austin, TX; Remote - US"},
			{"placeSubset_with_conflicting_remote_scopes", "Austin, TX; Remote - US", "Austin, TX; Toronto, ON; Remote (US, Canada)"},
			{"placeRemoteFlag_with_conflicting_remote_scopes", "Austin, TX; Remote - US", "Austin, TX; Remote - Canada"},
			{"placeState_with_conflicting_remote_scopes", "Washington, USA; Remote - US", "Bellevue, WA; Remote (US, Canada)"},
			{"placeArea_with_conflicting_remote_scopes", "Mountain View, California (HQ); Remote - US", "Mountain View, CA; Remote (US, Canada)"},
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
