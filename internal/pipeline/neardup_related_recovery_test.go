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

// Exact-squashed keys isolate full-name spacing variants ("Open AI" vs
// "OpenAI") from crowded 4-rune prefix buckets ("open" shared by OpenAI,
// Opendoor, and OpenText) without setting relSkipped.
func TestNearDupExactSquashedKeyUnderCrowdedPrefix(t *testing.T) {
	jd := words("openairole", 120)
	l := openLedger(t)
	own := ndPut(t, l, boardKey(t, "gh", "1"), "OpenAI", "Senior Software Engineer", "San Francisco, CA", jd, t0, posting.Digested)
	ndPut(t, l, boardKey(t, "gh", "2"), "Opendoor", "Senior Software Engineer", "San Francisco, CA", words("opendoorrole", 120), t0.Add(time.Minute), posting.Digested)
	ndPut(t, l, boardKey(t, "gh", "3"), "OpenText", "Senior Software Engineer", "San Francisco, CA", words("opentextrole", 120), t0.Add(2*time.Minute), posting.Digested)
	copyK := ndPut(t, l, boardKey(t, "dc", "1"), "Open AI", "Senior Software Engineer", "San Francisco, CA", jd, t1, posting.Digested)

	rep := annotate(t, l, t1, NearDupOptions{})
	if rep.Duplicates != 1 || rep.CompanyWidened != 1 || rep.AgencyFolds != 0 || rep.RelatedSkipped != 0 {
		t.Fatalf("report %+v", rep)
	}
	wantWidened(t, l, copyK, own, "company")
	rerunWritesNothing(t, l, NearDupOptions{})
}

// Exact-squashed keys work even when agencyIndex cannot be used: unknownCountry
// locations and valid Himalayas cut titles both fold onto OpenAI without
// setting relSkipped.
func TestNearDupExactSquashedKeyUnknownCountryAndCutTitle(t *testing.T) {
	t.Run("unknownCountry location", func(t *testing.T) {
		const loc = "Remote - Europe"
		if !parsePlace(posting.Posting{Location: loc}).side.unknownCountry {
			t.Fatalf("test setup: expected %q to have unknownCountry=true", loc)
		}
		jd := words("zurichopenai", 120)
		l := openLedger(t)
		own := ndPut(t, l, boardKey(t, "gh", "1"), "OpenAI", "Senior Software Engineer", loc, jd, t0, posting.Digested)
		ndPut(t, l, boardKey(t, "gh", "2"), "Opendoor", "Senior Software Engineer", loc, words("zurichopendoor", 120), t0.Add(time.Minute), posting.Digested)
		ndPut(t, l, boardKey(t, "gh", "3"), "OpenText", "Senior Software Engineer", loc, words("zurichopentext", 120), t0.Add(2*time.Minute), posting.Digested)
		copyK := ndPut(t, l, boardKey(t, "dc", "1"), "Open AI", "Senior Software Engineer", loc, jd, t1, posting.Digested)

		rep := annotate(t, l, t1, NearDupOptions{})
		if rep.Duplicates != 1 || rep.CompanyWidened != 1 || rep.AgencyFolds != 0 || rep.RelatedSkipped != 0 {
			t.Fatalf("report %+v", rep)
		}
		wantWidened(t, l, copyK, own, "company")
		rerunWritesNothing(t, l, NearDupOptions{})
	})

	t.Run("valid Himalayas cut title", func(t *testing.T) {
		jd := words("cutopenai", 120)
		full := "Distributed Systems Software Engineer, Inference and Runtime Platform - San Francisco"
		cut := cutTitle(t, full, 80)
		l := openLedger(t)
		own := ndPut(t, l, boardKey(t, "gh", "1"), "OpenAI", full, "San Francisco, CA", jd, t0, posting.Digested)
		ndPut(t, l, boardKey(t, "gh", "2"), "Opendoor", full, "San Francisco, CA", words("cutopendoor", 120), t0.Add(time.Minute), posting.Digested)
		ndPut(t, l, boardKey(t, "gh", "3"), "OpenText", full, "San Francisco, CA", words("cutopentext", 120), t0.Add(2*time.Minute), posting.Digested)
		copyK := ndPut(t, l, boardKey(t, "hm", "1"), "Open AI", cut, "San Francisco, CA", jd, t1, posting.Digested)

		rep := annotate(t, l, t1, NearDupOptions{})
		if rep.Duplicates != 1 || rep.CompanyWidened != 1 || rep.TitleWidened != 1 || rep.AgencyFolds != 0 || rep.RelatedSkipped != 0 {
			t.Fatalf("report %+v", rep)
		}
		wantWidened(t, l, copyK, own, "company,title")
		rerunWritesNothing(t, l, NearDupOptions{})
	})
}

// Subsidiary brand copies under a crowded brand word ("amazon" shared by
// Amazon, Amazon Robotics, and Amazon Kuiper) overflow relIndex and recover
// through agencyIndex's bounded rare-shingle lookup as DupMethodBoardFit with
// widenCompany.
func TestNearDupSubsidiaryRecoveryViaAgencyIndex(t *testing.T) {
	t.Run("direct subsidiary copy", func(t *testing.T) {
		jd := words("amazoncore", 150)
		l := openLedger(t)
		own := ndPut(t, l, boardKey(t, "gh", "1"), "Amazon", "Software Engineer", "Seattle, WA", jd, t0, posting.Digested)
		ndPut(t, l, boardKey(t, "gh", "2"), "Amazon Robotics", "Software Engineer", "Seattle, WA", words("amazonrobotics", 150), t0.Add(time.Minute), posting.Digested)
		ndPut(t, l, boardKey(t, "gh", "3"), "Amazon Kuiper", "Software Engineer", "Seattle, WA", words("amazonkuiper", 150), t0.Add(2*time.Minute), posting.Digested)
		copyK := ndPut(t, l, boardKey(t, "dc", "1"), "Amazon Web Services", "Software Engineer", "Seattle, WA", jd, t1, posting.Digested)

		rep := annotate(t, l, t1, NearDupOptions{})
		if rep.Duplicates != 1 || rep.CompanyWidened != 1 || rep.AgencyFolds != 0 || rep.RelatedSkipped != 1 {
			t.Fatalf("report %+v", rep)
		}
		wantWidened(t, l, copyK, own, "company")
		rerunWritesNothing(t, l, NearDupOptions{})
	})

	t.Run("wrapped past 4 KiB recovers on NearDupFullTextMaxBytes retry", func(t *testing.T) {
		jd := words("awswrappedcore", 220)
		wrapper := words("boardwrapperintro", 350)
		if len(wrapper) <= textsim.DefaultMaxBytes {
			t.Fatalf("wrapper len %d must exceed DefaultMaxBytes %d", len(wrapper), textsim.DefaultMaxBytes)
		}
		l := openLedger(t)
		own := ndPut(t, l, boardKey(t, "gh", "1"), "Amazon", "Software Engineer", "Seattle, WA", jd, t0, posting.Digested)
		ndPut(t, l, boardKey(t, "gh", "2"), "Amazon Robotics", "Software Engineer", "Seattle, WA", words("amazonrobotics", 150), t0.Add(time.Minute), posting.Digested)
		ndPut(t, l, boardKey(t, "gh", "3"), "Amazon Kuiper", "Software Engineer", "Seattle, WA", words("amazonkuiper", 150), t0.Add(2*time.Minute), posting.Digested)
		copyK := ndPut(t, l, boardKey(t, "dc", "1"), "Amazon Web Services", "Software Engineer", "Seattle, WA", wrapper+jd, t1, posting.Digested)

		rep := annotate(t, l, t1, NearDupOptions{})
		if rep.Duplicates != 1 || rep.CompanyWidened != 1 || rep.TextWidened != 1 || rep.AgencyFolds != 0 || rep.RelatedSkipped != 1 {
			t.Fatalf("report %+v", rep)
		}
		wantWidened(t, l, copyK, own, "company,text")
		rerunWritesNothing(t, l, NearDupOptions{})
	})

	t.Run("protected or waiting recovered copy writes no candidate or sibling annotations", func(t *testing.T) {
		jd := words("amazonprotected", 150)
		l := openLedger(t)
		ndPut(t, l, boardKey(t, "gh", "1"), "Amazon", "Software Engineer", "Seattle, WA", jd, t0, posting.Live)
		ndPut(t, l, boardKey(t, "gh", "2"), "Amazon Robotics", "Software Engineer", "Seattle, WA", words("amazonrobotics", 150), t0.Add(time.Minute), posting.Digested)
		ndPut(t, l, boardKey(t, "gh", "3"), "Amazon Kuiper", "Software Engineer", "Seattle, WA", words("amazonkuiper", 150), t0.Add(2*time.Minute), posting.Digested)
		copyK := ndPut(t, l, boardKey(t, "dc", "1"), "Amazon Web Services", "Software Engineer", "Seattle, WA", jd, t1, posting.Digested)

		rep := annotate(t, l, t1, NearDupOptions{})
		if rep.Duplicates != 0 || rep.DigestedBoardWaiting != 1 || rep.Candidates != 0 || rep.Siblings != 0 {
			t.Fatalf("report %+v", rep)
		}
		wantStatus(t, l, copyK, posting.Digested)
		wantNoDupAnnotations(t, l, copyK)
	})

	t.Run("unrelated company does not fold through related recovery", func(t *testing.T) {
		// The copy's crowded "amazon" lookup is cut (RelatedSkipped), so
		// related recovery runs. The only employer sharing its text, "Globex
		// Corp", is unrelated to Amazon and has no agency evidence: recovery's
		// related-company filter is all that keeps it from folding.
		jd := words("amazonunrelated", 150)
		l := openLedger(t)
		ndPut(t, l, boardKey(t, "gh", "1"), "Amazon", "Software Engineer", "Seattle, WA", words("amazoncore", 150), t0, posting.Digested)
		ndPut(t, l, boardKey(t, "gh", "2"), "Amazon Robotics", "Software Engineer", "Seattle, WA", words("amazonrobotics", 150), t0.Add(time.Minute), posting.Digested)
		ndPut(t, l, boardKey(t, "gh", "3"), "Amazon Kuiper", "Software Engineer", "Seattle, WA", words("amazonkuiper", 150), t0.Add(2*time.Minute), posting.Digested)
		ndPut(t, l, boardKey(t, "gh", "4"), "Globex Corp", "Software Engineer", "Seattle, WA", jd, t0.Add(3*time.Minute), posting.Digested)
		copyK := ndPut(t, l, boardKey(t, "dc", "1"), "Amazon Web Services", "Software Engineer", "Seattle, WA", jd, t1, posting.Digested)

		rep := annotate(t, l, t1, NearDupOptions{})
		if rep.RelatedSkipped != 1 || rep.Duplicates != 0 || rep.CompanyWidened != 0 || rep.AgencyFolds != 0 {
			t.Fatalf("report %+v, want the related lookup skipped and no fold", rep)
		}
		wantStatus(t, l, copyK, posting.Digested)
	})
}

// relatedAgencyMatches filters out unrelated companies, skipped candidates, and
// conflicting locations before applying nearDupAgencyMaxCandidates, and honors
// the stop callback.
func TestRelatedAgencyMatchesFiltersBeforeCapAndHonorsStop(t *testing.T) {
	mk := func(k posting.Key, co, loc, desc string) *dupRec {
		const title = "Software Engineer"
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
		d := words(fmt.Sprintf("unrel%dw", i), 380)
		recs = append(recs, mk(boardKey(t, "gh", fmt.Sprintf("u%d", i)), fmt.Sprintf("UnrelatedCo%d", i), "Seattle, WA", d))
		board.WriteString(d)
	}
	conflictDesc := words("conflictrel", 380)
	recs = append(recs, mk(boardKey(t, "gh", "conflict"), "Amazon Labs", "Austin, TX", conflictDesc))
	board.WriteString(conflictDesc)

	skippedDesc := words("skippedrel", 380)
	recs = append(recs, mk(boardKey(t, "gh", "skipped"), "Amazon Robotics", "Seattle, WA", skippedDesc))
	skippedJ := len(recs) - 1
	board.WriteString(skippedDesc)

	targetDesc := words("targetrel", 380)
	recs = append(recs, mk(boardKey(t, "gh", "target"), "Amazon", "Seattle, WA", targetDesc))
	targetJ := len(recs) - 1
	board.WriteString(targetDesc)

	recs = append(recs, mk(boardKey(t, "dc", "1"), "Amazon Web Services", "Seattle, WA", board.String()))
	bi := len(recs) - 1
	recs[bi].subj = subjDigestedBoard
	a := recs[bi]

	ix := newAgencyIndex(recs)
	if !ix.ensureRole(a.role, recs, nil) {
		t.Fatal("ensureRole stopped unexpectedly")
	}

	got, ok := relatedAgencyMatches(a, bi, recs, ix, NearDupFullTextMaxBytes, map[int]bool{skippedJ: true}, nil)
	if !ok {
		t.Fatal("relatedAgencyMatches stopped unexpectedly")
	}
	var js []int
	for _, m := range got {
		js = append(js, m.j)
	}
	if !slices.Equal(js, []int{targetJ}) {
		t.Fatalf("relatedAgencyMatches = %v, want [%d]", js, targetJ)
	}

	// stop callback aborts cleanly.
	if got, ok := relatedAgencyMatches(a, bi, recs, ix, NearDupFullTextMaxBytes, nil, func() bool { return true }); ok || got != nil {
		t.Fatalf("relatedAgencyMatches with expired stop = %v, ok %v; want nil, false", got, ok)
	}
}
