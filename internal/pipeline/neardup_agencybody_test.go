package pipeline

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/bharathvbcr/Vani/internal/ledger"
	"github.com/bharathvbcr/Vani/internal/posting"
	"github.com/bharathvbcr/Vani/internal/textsim"
)

// makeSizedIntro builds a deterministic multi-word intro of at least minBytes
// bytes using unique tokens so 5-word shingles are distinct.
func makeSizedIntro(prefix string, minBytes int) string {
	var sb strings.Builder
	for i := 0; sb.Len() < minBytes; i++ {
		if i > 0 {
			sb.WriteByte(' ')
		}
		fmt.Fprintf(&sb, "%s%04d", prefix, i)
	}
	return sb.String()
}

// Scenario A: distinct roles sharing a 4799-byte opening template (> 4 KiB
// window, so window Jaccard == 1.00) must stay live and never fold into
// Duplicate. Also verifies that opening-only templates under openingCutoffWords
// do not even match in agencyIndex.
func TestNearDupAgencySharedOpeningDoesNotFold(t *testing.T) {
	t.Run("4799-byte shared opening with distinct bodies keeps board posting live", func(t *testing.T) {
		opening := makeSizedIntro("stripeintro", 4799)
		if len(opening) < 4799 {
			t.Fatalf("opening length = %d, want >= 4799", len(opening))
		}
		paymentsBody := " " + words("paymentsledger", 350)
		iosBody := " " + words("iosswiftui", 350)

		empKey, err := posting.GreenhouseKey("stripe", "payments-101")
		if err != nil {
			t.Fatal(err)
		}
		boardKeyDice, err := posting.DiceKey("dice", "ios-202")
		if err != nil {
			t.Fatal(err)
		}

		l := openLedger(t)
		ndPut(t, l, empKey, "Stripe", "Senior Software Engineer", "San Francisco, CA", opening+paymentsBody, t0, posting.Digested)
		ndPut(t, l, boardKeyDice, "Apex Staffing Partners", "Senior Software Engineer", "San Francisco, CA", opening+iosBody, t1, posting.Digested)

		rep := annotate(t, l, t1, NearDupOptions{})
		if rep.Duplicates != 0 || rep.AgencyFolds != 0 {
			t.Fatalf("distinct roles with shared 4799-byte opening folded: %+v", rep)
		}
		wantStatus(t, l, boardKeyDice, posting.Digested)
		rerunWritesNothing(t, l, NearDupOptions{})
	})

	t.Run("opening-only shingles under openingCutoffWords produce zero agencyIndex matches", func(t *testing.T) {
		// 160-word shared opening + 640-word distinct body = 800 words -> openingCutoffWords(800) = 200 >= 160.
		sharedOpening := words("companyintro", 160)
		empDesc := sharedOpening + words("paymentsrole", 640)
		boardDesc := sharedOpening + words("iosrole", 640)

		empKey, err := posting.GreenhouseKey("stripe", "payments-101")
		if err != nil {
			t.Fatal(err)
		}
		boardKeyDice, err := posting.DiceKey("dice", "ios-202")
		if err != nil {
			t.Fatal(err)
		}

		mk := func(k posting.Key, co, desc string) *dupRec {
			const title = "Senior Software Engineer"
			return &dupRec{
				rec:     ledger.Record{Key: k, Posting: posting.Posting{Company: co, Title: title, Location: "San Francisco, CA", Description: desc}},
				company: looseCompany(co),
				role:    roleTitle(title),
				tier:    tierOf(k),
			}
		}
		recs := []*dupRec{
			mk(empKey, "Stripe", empDesc),
			mk(boardKeyDice, "Apex Staffing Partners", boardDesc),
		}
		recs[1].subj = subjDigestedBoard

		ix := newAgencyIndex(recs)
		if !ix.ensureRole(recs[1].role, recs, nil) {
			t.Fatal("ensureRole stopped without a stop func")
		}
		got, ok := agencyMatches(recs[1], 1, recs, ix, NearDupFullTextMaxBytes, nil, nil, nil)
		if !ok {
			t.Fatal("agencyMatches stopped without a stop func")
		}
		if len(got) != 0 {
			t.Fatalf("agencyMatches matched on opening-only shingles: %v, want empty", got)
		}
	})
}

// Scenario B: a country-qualified agency posting must never match or fold onto
// an unnamed-location employer posting (and vice versa), even when descriptions
// are identical (window Jaccard == 1.00).
func TestNearDupAgencyUnnamedLocationNeverMatchesOrFolds(t *testing.T) {
	jd := words("paymentsduty", 160)

	for _, tc := range []struct {
		name     string
		empLoc   string
		boardLoc string
	}{
		{"London UK vs empty employer location", "", "London, UK"},
		{"London UK vs bare Remote employer location", "Remote", "London, UK"},
		{"empty board location vs London UK employer", "London, UK", ""},
		{"bare Remote board location vs London UK employer", "London, UK", "Remote"},
		{"both unnamed empty locations", "", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			empKey, err := posting.GreenhouseKey("stripe", "unnamed-301")
			if err != nil {
				t.Fatal(err)
			}
			boardKeyDice, err := posting.DiceKey("dice", "london-402")
			if err != nil {
				t.Fatal(err)
			}

			l := openLedger(t)
			ndPut(t, l, empKey, "Stripe", "Senior Software Engineer", tc.empLoc, jd, t0, posting.Digested)
			ndPut(t, l, boardKeyDice, "Apex Staffing Partners", "Senior Software Engineer", tc.boardLoc, jd, t1, posting.Digested)

			rep := annotate(t, l, t1, NearDupOptions{})
			if rep.Duplicates != 0 || rep.AgencyFolds != 0 || rep.Compared != 0 {
				t.Fatalf("unnamed location matched or folded: %+v", rep)
			}
			wantStatus(t, l, boardKeyDice, posting.Digested)
			rerunWritesNothing(t, l, NearDupOptions{})
		})
	}

	t.Run("ensureRole omits unnamed partition and agencyMatches returns early", func(t *testing.T) {
		mk := func(k posting.Key, co, loc string) *dupRec {
			const title = "Senior Software Engineer"
			return &dupRec{
				rec:     ledger.Record{Key: k, Posting: posting.Posting{Company: co, Title: title, Location: loc, Description: jd}},
				company: looseCompany(co),
				role:    roleTitle(title),
				tier:    tierOf(k),
			}
		}
		empUnnamed := mk(boardKey(t, "gh", "unnamed-301"), "Stripe", "")
		empUK := mk(boardKey(t, "gh", "uk-302"), "Stripe", "London, UK")
		boardUK := mk(boardKey(t, "dc", "london-402"), "Apex Staffing Partners", "London, UK")
		boardUnnamed := mk(boardKey(t, "dc", "unnamed-403"), "Apex Staffing Partners", "")
		boardUK.subj = subjDigestedBoard
		boardUnnamed.subj = subjDigestedBoard

		recs := []*dupRec{empUnnamed, empUK, boardUK, boardUnnamed}
		ix := newAgencyIndex(recs)
		if !ix.ensureRole(boardUK.role, recs, nil) {
			t.Fatal("ensureRole stopped without a stop func")
		}
		if ix.parts[agencyPartKey{role: boardUK.role, country: ""}] != nil {
			t.Fatal("ensureRole created an unnamed country partition")
		}
		gotUK, ok := agencyMatches(boardUK, 2, recs, ix, NearDupFullTextMaxBytes, nil, nil, nil)
		if !ok || len(gotUK) != 1 || gotUK[0].j != 1 {
			t.Fatalf("agencyMatches(boardUK) = %v (ok=%v), want only [1]", gotUK, ok)
		}
		gotUnnamed, ok := agencyMatches(boardUnnamed, 3, recs, ix, NearDupFullTextMaxBytes, nil, nil, nil)
		if !ok || len(gotUnnamed) != 0 {
			t.Fatalf("agencyMatches(boardUnnamed) = %v (ok=%v), want empty", gotUnnamed, ok)
		}
	})
}

// A true agency repost sharing a 5 KiB employer intro and matching body still
// retrieves the employer record (even alongside > nearDupAgencyMaxCandidates
// sibling roles sharing the same 5 KiB intro) and folds with
// dup.method="board-text-fit".
func TestNearDupAgencyLongIntroTrueRepostFolds(t *testing.T) {
	intro := makeSizedIntro("employerlongintro", 5120)
	if len(intro) <= textsim.DefaultMaxBytes {
		t.Fatalf("intro length = %d, want > %d", len(intro), textsim.DefaultMaxBytes)
	}
	targetBody := " " + words("targetpaymentsbody", 300)

	t.Run("exact copy behind 5 KiB intro folds with board-text-fit", func(t *testing.T) {
		l := openLedger(t)
		own := ndPut(t, l, boardKey(t, "gh", "target"), "Stripe", "Senior Software Engineer", "San Francisco, CA", intro+targetBody, t0, posting.Digested)
		copyK := ndPut(t, l, boardKey(t, "dc", "repost"), "Apex Staffing Partners", "Senior Software Engineer", "San Francisco, CA", intro+targetBody, t1, posting.Digested)

		rep := annotate(t, l, t1, NearDupOptions{})
		if rep.Duplicates != 1 || rep.AgencyFolds != 1 {
			t.Fatalf("report %+v, want Duplicates=1 AgencyFolds=1", rep)
		}
		wantDuplicate(t, l, copyK, own)
		r := rec(t, l, copyK)
		if r.Annotations[AnnDupMethod] != DupMethodBoardTextFit {
			t.Fatalf("dup.method = %q, want %q", r.Annotations[AnnDupMethod], DupMethodBoardTextFit)
		}
		rerunWritesNothing(t, l, NearDupOptions{})
	})

	t.Run("wrapped copy behind 5 KiB intro folds with board-text-fit", func(t *testing.T) {
		l := openLedger(t)
		own := ndPut(t, l, boardKey(t, "gh", "target"), "Stripe", "Senior Software Engineer", "San Francisco, CA", intro+targetBody, t0, posting.Digested)
		wrapper := words("staffingwrapper", 220) + " "
		copyK := ndPut(t, l, boardKey(t, "dc", "repost-wrap"), "Apex Staffing Partners", "Senior Software Engineer", "San Francisco, CA", wrapper+intro+targetBody, t1, posting.Digested)

		rep := annotate(t, l, t1, NearDupOptions{})
		if rep.Duplicates != 1 || rep.AgencyFolds != 1 {
			t.Fatalf("report %+v, want Duplicates=1 AgencyFolds=1", rep)
		}
		wantDuplicate(t, l, copyK, own)
		r := rec(t, l, copyK)
		if r.Annotations[AnnDupMethod] != DupMethodBoardTextFit {
			t.Fatalf("dup.method = %q, want %q", r.Annotations[AnnDupMethod], DupMethodBoardTextFit)
		}
		rerunWritesNothing(t, l, NearDupOptions{})
	})

	t.Run("sibling roles sharing company intro do not crowd out true repost", func(t *testing.T) {
		// 180-word shared intro + 620-word role body = 800 words (cutoff = 200),
		// so distinct same-employer roles stay separate and do not collide on
		// opening shingles in agencyIndex.
		sharedIntro := words("stripesharedintro", 180)
		targetRoleBody := words("targetpaymentsrole", 620)
		l := openLedger(t)
		for i := range nearDupAgencyMaxCandidates + 8 {
			siblingBody := words(fmt.Sprintf("siblingrole%dw", i), 620)
			ndPut(t, l, boardKey(t, "gh", fmt.Sprintf("sib-%d", i)), "Stripe", "Senior Software Engineer", "San Francisco, CA", sharedIntro+siblingBody, t0.Add(time.Duration(i)*time.Second), posting.Digested)
		}
		own := ndPut(t, l, boardKey(t, "gh", "target"), "Stripe", "Senior Software Engineer", "San Francisco, CA", sharedIntro+targetRoleBody, t0.Add(time.Hour), posting.Digested)
		copyK := ndPut(t, l, boardKey(t, "dc", "repost"), "Apex Staffing Partners", "Senior Software Engineer", "San Francisco, CA", sharedIntro+targetRoleBody, t1, posting.Digested)

		rep := annotate(t, l, t1, NearDupOptions{})
		if rep.Duplicates != 1 || rep.AgencyFolds != 1 {
			t.Fatalf("report %+v, want Duplicates=1 AgencyFolds=1", rep)
		}
		wantDuplicate(t, l, copyK, own)
		r := rec(t, l, copyK)
		if r.Annotations[AnnDupMethod] != DupMethodBoardTextFit {
			t.Fatalf("dup.method = %q, want %q", r.Annotations[AnnDupMethod], DupMethodBoardTextFit)
		}
	})

	t.Run("5 KiB shared intro target ranks within nearDupAgencyMaxCandidates", func(t *testing.T) {
		mk := func(k posting.Key, co, desc string) *dupRec {
			const title = "Senior Software Engineer"
			return &dupRec{
				rec:     ledger.Record{Key: k, Posting: posting.Posting{Company: co, Title: title, Location: "San Francisco, CA", Description: desc}},
				company: looseCompany(co),
				role:    roleTitle(title),
				tier:    tierOf(k),
			}
		}
		var recs []*dupRec
		for i := range nearDupAgencyMaxCandidates + 8 {
			siblingBody := " " + words(fmt.Sprintf("sibling5k%dw", i), 300)
			recs = append(recs, mk(boardKey(t, "gh", fmt.Sprintf("sib-%d", i)), "Stripe", intro+siblingBody))
		}
		recs = append(recs, mk(boardKey(t, "gh", "target"), "Stripe", intro+targetBody))
		targetJ := len(recs) - 1
		recs = append(recs, mk(boardKey(t, "dc", "repost"), "Apex Staffing Partners", intro+targetBody))
		bi := len(recs) - 1
		recs[bi].subj = subjDigestedBoard

		ix := newAgencyIndex(recs)
		if !ix.ensureRole(recs[bi].role, recs, nil) {
			t.Fatal("ensureRole stopped without a stop func")
		}
		got, ok := agencyMatches(recs[bi], bi, recs, ix, NearDupFullTextMaxBytes, nil, nil, nil)
		if !ok || len(got) == 0 || got[0].j != targetJ {
			t.Fatalf("agencyMatches = %v (ok=%v), want target %d ranked first", got, ok, targetJ)
		}
	})
}

// Short employer postings under openingCutoffWords+NearDupShingleWords words
// fall back to full-text indexing so legitimate short agency reposts keep recall.
func TestNearDupAgencyShortEmployerRetainsFullTextRecall(t *testing.T) {
	shortJD := words("shortrole", 60)
	l := openLedger(t)
	own := ndPut(t, l, boardKey(t, "gh", "short"), "Acme", "Senior Software Engineer", "Austin, TX", shortJD, t0, posting.Digested)
	copyK := ndPut(t, l, boardKey(t, "dc", "short"), "Apex Staffing Partners", "Senior Software Engineer", "Austin, TX", shortJD, t1, posting.Digested)

	rep := annotate(t, l, t1, NearDupOptions{})
	if rep.Duplicates != 1 || rep.AgencyFolds != 1 {
		t.Fatalf("short employer repost did not fold: %+v", rep)
	}
	wantDuplicate(t, l, copyK, own)
	if got := rec(t, l, copyK).Annotations[AnnDupMethod]; got != DupMethodBoardTextFit {
		t.Fatalf("dup.method = %q, want %q", got, DupMethodBoardTextFit)
	}
	rerunWritesNothing(t, l, NearDupOptions{})
}

// Cross-employer wide-shingle suppression remains active on body-anchored
// partitions when two distinct employers share identical body text.
func TestNearDupAgencyCrossEmployerWideShingleSuppressionOnBody(t *testing.T) {
	sharedBody := words("sharedbodyduty", 260)
	emp1Desc := words("emponeintro", 150) + sharedBody
	emp2Desc := words("emptwointro", 150) + sharedBody
	boardDesc := words("emponeintro", 150) + sharedBody

	l := openLedger(t)
	ndPut(t, l, boardKey(t, "gh", "e1"), "Beta Systems", "Senior Software Engineer", "Austin, TX", emp1Desc, t0, posting.Digested)
	ndPut(t, l, boardKey(t, "gh", "e2"), "Gamma Corp", "Senior Software Engineer", "Austin, TX", emp2Desc, t0.Add(time.Second), posting.Digested)
	copyK := ndPut(t, l, boardKey(t, "dc", "1"), "Apex Staffing Partners", "Senior Software Engineer", "Austin, TX", boardDesc, t1, posting.Digested)

	rep := annotate(t, l, t1, NearDupOptions{})
	if rep.Duplicates != 0 || rep.AgencyFolds != 0 {
		t.Fatalf("cross-employer shared body folded unexpectedly: %+v", rep)
	}
	wantStatus(t, l, copyK, posting.Digested)
}

// streamBodyBottomKShingles must remain zero-allocation when given a stack buffer.
func TestStreamBodyBottomKShinglesZeroAllocs(t *testing.T) {
	desc := makeSizedIntro("intro", 5120) + " " + words("bodyduty", 300)
	var fpBuf [nearDupAgencyFingerprints]uint64
	got := streamBodyBottomKShingles(desc, NearDupFullTextMaxBytes, nearDupAgencyFingerprints, fpBuf[:0])
	if len(got) != nearDupAgencyFingerprints {
		t.Fatalf("got %d fingerprints, want %d", len(got), nearDupAgencyFingerprints)
	}
	allocs := testing.AllocsPerRun(100, func() {
		_ = streamBodyBottomKShingles(desc, NearDupFullTextMaxBytes, nearDupAgencyFingerprints, fpBuf[:0])
	})
	if allocs != 0 {
		t.Fatalf("streamBodyBottomKShingles allocated %.1f times per run, want 0", allocs)
	}
}

// BenchmarkAgencyIndexEnsureRole measures ensureRole across a large multi-role
// ledger of long employer descriptions to verify it stays well within
// NearDupDeadline (2 seconds).
func BenchmarkAgencyIndexEnsureRole(b *testing.B) {
	roles := []string{
		"Software Engineer", "Senior Software Engineer", "Staff Software Engineer",
		"Backend Engineer", "Frontend Engineer", "Data Engineer",
		"ML Engineer", "Site Reliability Engineer", "Security Engineer", "Product Manager",
	}
	locs := []string{"San Francisco, CA", "Austin, TX", "New York, NY", "Seattle, WA", "London, UK"}
	intro := makeSizedIntro("sharedcompanyintro", 4800)

	const numEmployers = 5000
	recs := make([]*dupRec, 0, numEmployers+len(roles))
	for i := range numEmployers {
		role := roles[i%len(roles)]
		loc := locs[i%len(locs)]
		desc := intro + " " + words(fmt.Sprintf("rolebody%dw", i), 220)
		k, err := posting.GreenhouseKey(fmt.Sprintf("co%d", i%500), fmt.Sprint(i))
		if err != nil {
			b.Fatal(err)
		}
		recs = append(recs, &dupRec{
			rec:     ledger.Record{Key: k, Posting: posting.Posting{Company: fmt.Sprintf("Co%d", i%500), Title: role, Location: loc, Description: desc}},
			company: looseCompany(fmt.Sprintf("Co%d", i%500)),
			role:    roleTitle(role),
			tier:    tierEmployer,
		})
	}
	for i, role := range roles {
		k, err := posting.DiceKey("dice", fmt.Sprintf("board-%d", i))
		if err != nil {
			b.Fatal(err)
		}
		r := &dupRec{
			rec:     ledger.Record{Key: k, Posting: posting.Posting{Company: "Apex Staffing", Title: role, Location: "Austin, TX", Description: intro}},
			company: looseCompany("Apex Staffing"),
			role:    roleTitle(role),
			tier:    tierJobBoard,
			subj:    subjDigestedBoard,
		}
		recs = append(recs, r)
	}

	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		ix := newAgencyIndex(recs)
		for _, role := range roles {
			if !ix.ensureRole(roleTitle(role), recs, nil) {
				b.Fatal("ensureRole stopped unexpectedly")
			}
		}
	}
}
