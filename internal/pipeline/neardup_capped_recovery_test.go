package pipeline

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/bharathvbcr/Vani/internal/ledger"
	"github.com/bharathvbcr/Vani/internal/posting"
	"github.com/bharathvbcr/Vani/internal/textsim"
)

// High-volume employers with more than NearDupMaxCandidates (50) openings for
// the same role and city drop posting #55 past the candidate cap on both
// same-company (capped) and related-company (relCapped) lookups. Text-first
// rare-shingle recovery through agencyIndex folds the job-board copy onto
// gh:megacorp:55 while preserving standard same-company and widenCompany
// semantics.
func TestNearDupCappedCompanyRecovery(t *testing.T) {
	const total = NearDupMaxCandidates + 5 // 55 postings

	seedEmployers := func(t *testing.T, l ledger.Ledger, targetJD string) posting.Key {
		t.Helper()
		var target posting.Key
		for i := 1; i <= total; i++ {
			jd := words(fmt.Sprintf("megacorp%dw", i), 150)
			if i == total {
				jd = targetJD
			}
			k, err := posting.GreenhouseKey("megacorp", fmt.Sprint(i))
			if err != nil {
				t.Fatal(err)
			}
			ndPut(t, l, k, "MegaCorp", "Software Engineer", "Seattle, WA", jd, t0.Add(time.Duration(i)*time.Second), posting.Digested)
			if i == total {
				target = k
			}
		}
		return target
	}

	t.Run("same-company capped verbatim copy folds without widenCompany", func(t *testing.T) {
		jd := words("megacorptarget", 150)
		l := openLedger(t)
		target := seedEmployers(t, l, jd)
		copyK, err := posting.DiceKey("dice", "5500")
		if err != nil {
			t.Fatal(err)
		}
		ndPut(t, l, copyK, "MegaCorp", "Software Engineer", "Seattle, WA", jd, t1, posting.Digested)

		rep := annotate(t, l, t1, NearDupOptions{})
		if rep.CandidatesCapped < 1 || rep.Duplicates != 1 || rep.CompanyWidened != 0 || rep.AgencyFolds != 0 {
			t.Fatalf("report %+v, want capped>=1, 1 same-company duplicate, no company/agency widen", rep)
		}
		wantDuplicate(t, l, copyK, target)
		if got := rec(t, l, copyK).Annotations[AnnDupMethod]; got != DupMethodShingle {
			t.Fatalf("dup.method = %q, want %q", got, DupMethodShingle)
		}
		if got := rec(t, l, copyK).Annotations[AnnDupWidened]; got != "" {
			t.Fatalf("dup.widened = %q, want empty", got)
		}
		rerunWritesNothing(t, l, NearDupOptions{})
	})

	t.Run("same-company capped widened-place copy folds as DupMethodShingleBoard", func(t *testing.T) {
		jd := words("megacorpplace", 150)
		l := openLedger(t)
		target := seedEmployers(t, l, jd)
		copyK, err := posting.DiceKey("dice", "5501")
		if err != nil {
			t.Fatal(err)
		}
		ndPut(t, l, copyK, "MegaCorp", "Software Engineer", "Washington, USA", jd, t1, posting.Digested)

		rep := annotate(t, l, t1, NearDupOptions{})
		if rep.CandidatesCapped < 1 || rep.Duplicates != 1 || rep.CompanyWidened != 0 || rep.PlaceWidened != 1 || rep.AgencyFolds != 0 {
			t.Fatalf("report %+v, want capped>=1, 1 place-widened same-company duplicate", rep)
		}
		wantDuplicate(t, l, copyK, target)
		if got := rec(t, l, copyK).Annotations[AnnDupMethod]; got != DupMethodShingleBoard {
			t.Fatalf("dup.method = %q, want %q", got, DupMethodShingleBoard)
		}
		rerunWritesNothing(t, l, NearDupOptions{})
	})

	t.Run("same-company capped wrapped past 4 KiB recovers on full-text retry as DupMethodBoardFit", func(t *testing.T) {
		jd := words("megacorpwrap", 220)
		wrapper := words("dicewrapperintro", 350)
		if len(wrapper) <= textsim.DefaultMaxBytes {
			t.Fatalf("wrapper len %d must exceed DefaultMaxBytes %d", len(wrapper), textsim.DefaultMaxBytes)
		}
		l := openLedger(t)
		target := seedEmployers(t, l, jd)
		copyK, err := posting.DiceKey("dice", "5502")
		if err != nil {
			t.Fatal(err)
		}
		ndPut(t, l, copyK, "MegaCorp", "Software Engineer", "Seattle, WA", wrapper+jd, t1, posting.Digested)

		rep := annotate(t, l, t1, NearDupOptions{})
		if rep.CandidatesCapped < 1 || rep.Duplicates != 1 || rep.CompanyWidened != 0 || rep.TextWidened != 1 || rep.AgencyFolds != 0 {
			t.Fatalf("report %+v, want capped>=1, 1 text-widened same-company duplicate", rep)
		}
		wantWidened(t, l, copyK, target, "text")
		if got := rec(t, l, copyK).Annotations[AnnDupMethod]; got != DupMethodBoardFit {
			t.Fatalf("dup.method = %q, want %q", got, DupMethodBoardFit)
		}
		rerunWritesNothing(t, l, NearDupOptions{})
	})

	t.Run("same-company capped non-opening excerpt folds via excerptContainment", func(t *testing.T) {
		intro := words("megacorpintro", 220)
		body := words("megacorpbody", 140)
		tail := words("megacorptail", 540)
		l := openLedger(t)
		target := seedEmployers(t, l, intro+body+tail)
		copyK, err := posting.DiceKey("dice", "5503")
		if err != nil {
			t.Fatal(err)
		}
		ndPut(t, l, copyK, "MegaCorp", "Software Engineer", "Seattle, WA", body, t1, posting.Digested)

		rep := annotate(t, l, t1, NearDupOptions{})
		if rep.CandidatesCapped < 1 || rep.Duplicates != 1 || rep.CompanyWidened != 0 || rep.ExcerptFolds != 1 || rep.AgencyFolds != 0 {
			t.Fatalf("report %+v, want capped>=1, 1 excerpt fold without widenCompany", rep)
		}
		wantWidened(t, l, copyK, target, "text")
		if got := rec(t, l, copyK).Annotations[AnnDupMethod]; got != DupMethodBoardFit {
			t.Fatalf("dup.method = %q, want %q", got, DupMethodBoardFit)
		}
		rerunWritesNothing(t, l, NearDupOptions{})
	})

	t.Run("same-company capped two-sided exact body folds via twoSidedExactBodyContainment", func(t *testing.T) {
		intro := words("companyintro", 60)
		body := words("corebody", 260)
		footer := words("boardfooter", 45)
		l := openLedger(t)
		target := seedEmployers(t, l, intro+body)
		copyK, err := posting.DiceKey("dice", "5504")
		if err != nil {
			t.Fatal(err)
		}
		ndPut(t, l, copyK, "MegaCorp", "Software Engineer", "Seattle, WA", body+footer, t1, posting.Digested)

		rep := annotate(t, l, t1, NearDupOptions{})
		if rep.CandidatesCapped < 1 || rep.Duplicates != 1 || rep.CompanyWidened != 0 || rep.TwoSidedBodyFolds != 1 || rep.AgencyFolds != 0 {
			t.Fatalf("report %+v, want capped>=1, 1 two-sided body fold without widenCompany", rep)
		}
		wantWidened(t, l, copyK, target, "text")
		if got := rec(t, l, copyK).Annotations[AnnDupMethod]; got != DupMethodBoardFit {
			t.Fatalf("dup.method = %q, want %q", got, DupMethodBoardFit)
		}
		rerunWritesNothing(t, l, NearDupOptions{})
	})

	t.Run("related-company relCapped verbatim copy folds with widenCompany", func(t *testing.T) {
		jd := words("megacorpreltarget", 150)
		l := openLedger(t)
		target := seedEmployers(t, l, jd)
		copyK, err := posting.DiceKey("dice", "5505")
		if err != nil {
			t.Fatal(err)
		}
		ndPut(t, l, copyK, "MegaCorp Systems", "Software Engineer", "Seattle, WA", jd, t1, posting.Digested)

		rep := annotate(t, l, t1, NearDupOptions{})
		if rep.RelatedCapped != 1 || rep.RelatedSkipped != 0 || rep.Duplicates != 1 || rep.CompanyWidened != 1 || rep.AgencyFolds != 0 {
			t.Fatalf("report %+v, want RelatedCapped=1, RelatedSkipped=0, 1 company-widened duplicate", rep)
		}
		wantWidened(t, l, copyK, target, "company")
		if got := rec(t, l, copyK).Annotations[AnnDupMethod]; got != DupMethodBoardFit {
			t.Fatalf("dup.method = %q, want %q", got, DupMethodBoardFit)
		}
		rerunWritesNothing(t, l, NearDupOptions{})
	})

	t.Run("related-company relCapped wrapped past 4 KiB recovers on full-text retry", func(t *testing.T) {
		jd := words("megacorprelwrap", 220)
		wrapper := words("dicewrapperrel", 350)
		if len(wrapper) <= textsim.DefaultMaxBytes {
			t.Fatalf("wrapper len %d must exceed DefaultMaxBytes %d", len(wrapper), textsim.DefaultMaxBytes)
		}
		l := openLedger(t)
		target := seedEmployers(t, l, jd)
		copyK, err := posting.DiceKey("dice", "5506")
		if err != nil {
			t.Fatal(err)
		}
		ndPut(t, l, copyK, "MegaCorp Systems", "Software Engineer", "Seattle, WA", wrapper+jd, t1, posting.Digested)

		rep := annotate(t, l, t1, NearDupOptions{})
		if rep.RelatedCapped != 1 || rep.RelatedSkipped != 0 || rep.Duplicates != 1 || rep.CompanyWidened != 1 || rep.TextWidened != 1 || rep.AgencyFolds != 0 {
			t.Fatalf("report %+v, want RelatedCapped=1, 1 company+text widened duplicate", rep)
		}
		wantWidened(t, l, copyK, target, "company,text")
		rerunWritesNothing(t, l, NearDupOptions{})
	})
}

// sameCompanyAgencyMatches keeps only employer postings with b.company == a.company,
// excluding unrelated/related employers, already-scored skip candidates,
// conflicting work modes, and placeConflict pairs before applying
// nearDupAgencyMaxCandidates, and honors stop().
func TestSameCompanyAgencyMatchesFiltersBeforeCapAndHonorsStop(t *testing.T) {
	mk := func(k posting.Key, co, title, loc, desc string) *dupRec {
		return &dupRec{
			rec:     ledger.Record{Key: k, Posting: posting.Posting{Company: co, Title: title, Location: loc, Description: desc}},
			company: looseCompany(co),
			role:    roleTitle(title),
			tier:    tierOf(k),
		}
	}
	var recs []*dupRec
	var board strings.Builder
	const distractors = nearDupAgencyMaxCandidates + 4
	for i := range distractors {
		d := words(fmt.Sprintf("sameunrel%dw", i), 380)
		co := fmt.Sprintf("OtherCo%d", i)
		if i%2 == 0 {
			co = fmt.Sprintf("MegaCorp Unit%d", i) // related, not same
		}
		recs = append(recs, mk(boardKey(t, "gh", fmt.Sprintf("u%d", i)), co, "Software Engineer (Remote)", "Seattle, WA", d))
		board.WriteString(d)
	}
	modeConflictDesc := words("samemodeconflict", 380)
	recs = append(recs, mk(boardKey(t, "gh", "onsite"), "MegaCorp", "Software Engineer (Onsite)", "Seattle, WA", modeConflictDesc))
	board.WriteString(modeConflictDesc)

	placeConflictDesc := words("sameplaceconflict", 380)
	recs = append(recs, mk(boardKey(t, "gh", "austin"), "MegaCorp", "Software Engineer (Remote)", "Austin, TX", placeConflictDesc))
	board.WriteString(placeConflictDesc)

	skippedDesc := words("sameskipped", 380)
	recs = append(recs, mk(boardKey(t, "gh", "skipped"), "MegaCorp", "Software Engineer (Remote)", "Seattle, WA", skippedDesc))
	skippedJ := len(recs) - 1
	board.WriteString(skippedDesc)

	targetDesc := words("sametarget", 380)
	recs = append(recs, mk(boardKey(t, "gh", "target"), "MegaCorp", "Software Engineer (Remote)", "Seattle, WA", targetDesc))
	targetJ := len(recs) - 1
	board.WriteString(targetDesc)

	recs = append(recs, mk(boardKey(t, "dc", "1"), "MegaCorp", "Software Engineer (Remote)", "Seattle, WA", board.String()))
	bi := len(recs) - 1
	recs[bi].subj = subjDigestedBoard
	a := recs[bi]

	ix := newAgencyIndex(recs)
	if !ix.ensureRole(a.role, recs, nil) {
		t.Fatal("ensureRole stopped unexpectedly")
	}

	got, ok := sameCompanyAgencyMatches(a, bi, recs, ix, NearDupFullTextMaxBytes, map[int]bool{skippedJ: true}, nil)
	if !ok {
		t.Fatal("sameCompanyAgencyMatches stopped unexpectedly")
	}
	var js []int
	for _, m := range got {
		js = append(js, m.j)
	}
	if !slices.Equal(js, []int{targetJ}) {
		t.Fatalf("sameCompanyAgencyMatches = %v, want [%d]", js, targetJ)
	}

	// Unrelated agencyMatches continues to exclude both same-company and
	// related-company employer postings.
	unrel, ok := agencyMatches(a, bi, recs, ix, NearDupFullTextMaxBytes, nil, nil, nil)
	if !ok {
		t.Fatal("agencyMatches stopped unexpectedly")
	}
	for _, m := range unrel {
		b := recs[m.j]
		if b.company == a.company || relatedCompany(a.company, b.company) {
			t.Fatalf("agencyMatches returned same/related company %q (j=%d)", b.company, m.j)
		}
	}

	// Expired stop callback aborts cleanly.
	if got, ok := sameCompanyAgencyMatches(a, bi, recs, ix, NearDupFullTextMaxBytes, nil, func() bool { return true }); ok || got != nil {
		t.Fatalf("sameCompanyAgencyMatches with expired stop = %v, ok %v; want nil, false", got, ok)
	}
	// Stop callback firing during shingle probing or candidate filtering aborts cleanly.
	calls := 0
	if got, ok := sameCompanyAgencyMatches(a, bi, recs, ix, NearDupFullTextMaxBytes, nil, func() bool {
		calls++
		return calls >= 2
	}); ok || got != nil {
		t.Fatalf("sameCompanyAgencyMatches with mid-scan stop = %v, ok %v; want nil, false", got, ok)
	}
}

// Expired stop callbacks abort both capped and relCapped recovery paths in
// decide() cleanly and set d.cut = true (rep.Partial = true).
func TestNearDupCappedRecoveryAbortsOnExpiredStop(t *testing.T) {
	const total = NearDupMaxCandidates + 5
	for _, tc := range []struct {
		name    string
		company string
	}{
		{"same-company capped", "MegaCorp"},
		{"related-company relCapped", "MegaCorp Systems"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			jd := words("megacorpstop", 150)
			l := openLedger(t)
			for i := 1; i <= total; i++ {
				desc := words(fmt.Sprintf("stopdecoy%dw", i), 150)
				if i == total {
					desc = jd
				}
				k, err := posting.GreenhouseKey("megacorp", fmt.Sprint(i))
				if err != nil {
					t.Fatal(err)
				}
				ndPut(t, l, k, "MegaCorp", "Software Engineer", "Seattle, WA", desc, t0.Add(time.Duration(i)*time.Second), posting.Digested)
			}
			// Put a newer Live posting after the Dice copy so the Dice copy is
			// NOT the newest posting (so its stop() checks d.expired()).
			copyK, err := posting.DiceKey("dice", "5500")
			if err != nil {
				t.Fatal(err)
			}
			ndPut(t, l, copyK, tc.company, "Software Engineer", "Seattle, WA", jd, t1, posting.Digested)
			ndPut(t, l, boardKey(t, "gh", "newest"), "UnrelatedCo", "Designer", "Austin, TX", words("newestuniq", 100), t1.Add(time.Minute), posting.Live)

			// Advance the clock past the deadline as soon as the stage starts
			// comparing, so decide() sees expired() == true and sets d.cut = true.
			now := t1
			clockCalls := 0
			rep := annotate(t, l, t1, NearDupOptions{
				Deadline: time.Millisecond,
				clock: func() time.Time {
					clockCalls++
					if clockCalls > 1 {
						return now.Add(time.Second)
					}
					return now
				},
			})
			if !rep.Partial {
				t.Fatalf("report %+v, want Partial=true when stop expires", rep)
			}
			wantStatus(t, l, copyK, posting.Digested)
		})
	}
}
