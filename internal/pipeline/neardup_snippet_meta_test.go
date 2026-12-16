package pipeline

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/bharathvbcr/Vani/internal/ledger"
	"github.com/bharathvbcr/Vani/internal/posting"
	"github.com/bharathvbcr/Vani/internal/sources/srcutil"
)

func putPosting(t *testing.T, l ledger.Ledger, p posting.Posting, at time.Time, st posting.Status) posting.Key {
	t.Helper()
	p.ATS = p.Key.ATS()
	p.SeenAt = at
	if err := l.Append(context.Background(), ledger.Event{
		V:       ledger.SchemaVersion,
		At:      at,
		Key:     p.Key,
		Status:  st,
		Posting: &p,
	}); err != nil {
		t.Fatal(err)
	}
	return p.Key
}

func TestNearDupZipRecruiterMetaFoldEmployerAndPeerBoard(t *testing.T) {
	fullJD := words("platform", 220)
	leadOnly := strings.TrimRight(func() string {
		lead, _ := srcutil.Lead(
			srcutil.PayLine("USD", ptrF64(150000), ptrF64(180000), "year"),
			srcutil.RoleLine("full-time"),
		)
		return lead
	}(), "\n")

	t.Run("folds onto single employer ATS survivor", func(t *testing.T) {
		l := openLedger(t)
		emp := putPosting(t, l, posting.Posting{
			Key:         boardKey(t, "gh", "1"),
			Company:     "Acme Inc.",
			Title:       "Senior Backend Engineer",
			Location:    "Austin, TX",
			PostedAt:    t0,
			Description: srcutil.PayLine("USD", ptrF64(155000), ptrF64(190000), "year") + "\n\n" + fullJD,
		}, t0, posting.Digested)
		zr := putPosting(t, l, posting.Posting{
			Key:         posting.Key("zr:ziprecruiter:1"),
			Company:     "Acme",
			Title:       "Sr. Backend Engineer",
			Location:    "Austin, Texas, USA",
			PostedAt:    t0.Add(3 * 24 * time.Hour),
			Description: leadOnly,
		}, t1, posting.Live)

		rep := annotate(t, l, t1, NearDupOptions{})
		if rep.Duplicates != 1 || rep.MetaFolds != 1 || rep.SnippetFolds != 0 {
			t.Fatalf("report = %+v, want Duplicates=1 MetaFolds=1", rep)
		}
		wantDuplicate(t, l, zr, emp)
		r := rec(t, l, zr)
		if r.Annotations[AnnDupMethod] != DupMethodBoardMeta {
			t.Fatalf("method = %q, want %q", r.Annotations[AnnDupMethod], DupMethodBoardMeta)
		}
		if r.Annotations[AnnDupScore] != "" || r.Annotations[AnnDupContainment] != "" {
			t.Fatalf("unexpected score/containment annotations on meta fold: %v", r.Annotations)
		}
	})

	t.Run("folds onto single higher-ranked peer board survivor", func(t *testing.T) {
		l := openLedger(t)
		dice := putPosting(t, l, posting.Posting{
			Key:         boardKey(t, "dc", "1"),
			Company:     "Acme",
			Title:       "Senior Backend Engineer",
			Location:    "Austin, TX",
			Description: fullJD,
		}, t0, posting.Live)
		zr := putPosting(t, l, posting.Posting{
			Key:         posting.Key("zr:ziprecruiter:2"),
			Company:     "Acme",
			Title:       "Senior Backend Engineer",
			Location:    "Austin, TX",
			Description: leadOnly,
		}, t1, posting.Live)

		rep := annotate(t, l, t1, NearDupOptions{})
		if rep.Duplicates != 1 || rep.MetaFolds != 1 {
			t.Fatalf("report = %+v, want Duplicates=1 MetaFolds=1", rep)
		}
		wantDuplicate(t, l, zr, dice)
		if got := rec(t, l, zr).Annotations[AnnDupMethod]; got != DupMethodBoardMeta {
			t.Fatalf("method = %q, want %q", got, DupMethodBoardMeta)
		}
	})

	t.Run("does not fold onto another ZipRecruiter posting", func(t *testing.T) {
		l := openLedger(t)
		putPosting(t, l, posting.Posting{
			Key:         posting.Key("zr:ziprecruiter:10"),
			Company:     "Acme",
			Title:       "Senior Backend Engineer",
			Location:    "Austin, TX",
			Description: leadOnly,
		}, t0, posting.Live)
		zr2 := putPosting(t, l, posting.Posting{
			Key:         posting.Key("zr:ziprecruiter:11"),
			Company:     "Acme",
			Title:       "Senior Backend Engineer",
			Location:    "Austin, TX",
			Description: leadOnly,
		}, t1, posting.Live)

		rep := annotate(t, l, t1, NearDupOptions{})
		if rep.Duplicates != 0 || rep.MetaFolds != 0 {
			t.Fatalf("report = %+v, want 0 duplicates", rep)
		}
		wantStatus(t, l, zr2, posting.Live)
	})
}

func TestNearDupAdzunaSnippetContainment(t *testing.T) {
	opening := words("opening", 65) // ~500 chars, well under NearDupContainMinWords (100)
	fullJD := opening + " " + words("body", 260)

	t.Run("folds onto single employer ATS survivor", func(t *testing.T) {
		l := openLedger(t)
		emp := putPosting(t, l, posting.Posting{
			Key:         boardKey(t, "gh", "1"),
			Company:     "Acme",
			Title:       "Data Infrastructure Engineer",
			Location:    "Seattle, WA",
			Description: fullJD,
		}, t0, posting.Digested)
		ad := putPosting(t, l, posting.Posting{
			Key:         posting.Key("ad:us:1"),
			Company:     "Acme",
			Title:       "Data Infrastructure Engineer",
			Location:    "Seattle, Washington, USA",
			Description: opening,
		}, t1, posting.Live)

		rep := annotate(t, l, t1, NearDupOptions{})
		if rep.Duplicates != 1 || rep.SnippetFolds != 1 || rep.TextWidened != 1 {
			t.Fatalf("report = %+v, want Duplicates=1 SnippetFolds=1 TextWidened=1", rep)
		}
		wantDuplicate(t, l, ad, emp)
		r := rec(t, l, ad)
		if r.Annotations[AnnDupMethod] != DupMethodBoardSnippet {
			t.Fatalf("method = %q, want %q", r.Annotations[AnnDupMethod], DupMethodBoardSnippet)
		}
		if r.Annotations[AnnDupContainment] != "1.00" {
			t.Fatalf("containment = %q, want 1.00", r.Annotations[AnnDupContainment])
		}
		if !strings.Contains(r.Annotations[AnnDupWidened], "text") {
			t.Fatalf("widened = %q, want text", r.Annotations[AnnDupWidened])
		}
	})

	t.Run("folds at 30-word floor onto peer board survivor", func(t *testing.T) {
		shortOpen := words("shortopen", NearDupMinWords)
		peerJD := shortOpen + " " + words("rest", 220)
		l := openLedger(t)
		peer := putPosting(t, l, posting.Posting{
			Key:         boardKey(t, "dc", "1"),
			Company:     "Acme",
			Title:       "Data Infrastructure Engineer",
			Location:    "Seattle, WA",
			Description: peerJD,
		}, t0, posting.Live)
		ad := putPosting(t, l, posting.Posting{
			Key:         posting.Key("ad:us:2"),
			Company:     "Acme",
			Title:       "Data Infrastructure Engineer",
			Location:    "Seattle, WA",
			Description: shortOpen,
		}, t1, posting.Live)

		rep := annotate(t, l, t1, NearDupOptions{})
		if rep.Duplicates != 1 || rep.SnippetFolds != 1 {
			t.Fatalf("report = %+v, want Duplicates=1 SnippetFolds=1", rep)
		}
		wantDuplicate(t, l, ad, peer)
		r := rec(t, l, ad)
		if r.Annotations[AnnDupMethod] != DupMethodBoardSnippet || r.Annotations[AnnDupContainment] != "1.00" {
			t.Fatalf("annotations = %v", r.Annotations)
		}
	})

	t.Run("unregistered full-text board keeps 100-word and 0.40-ratio guards", func(t *testing.T) {
		l := openLedger(t)
		putPosting(t, l, posting.Posting{
			Key:         boardKey(t, "gh", "1"),
			Company:     "Acme",
			Title:       "Data Infrastructure Engineer",
			Location:    "Seattle, WA",
			Description: fullJD,
		}, t0, posting.Digested)
		dice := putPosting(t, l, posting.Posting{
			Key:         boardKey(t, "dc", "1"),
			Company:     "Acme",
			Title:       "Data Infrastructure Engineer",
			Location:    "Seattle, WA",
			Description: opening,
		}, t1, posting.Live)

		rep := annotate(t, l, t1, NearDupOptions{})
		if rep.Duplicates != 0 || rep.SnippetFolds != 0 {
			t.Fatalf("report = %+v, want 0 duplicates for full-text board", rep)
		}
		wantStatus(t, l, dice, posting.Live)
	})
}

func TestNearDupUniquenessGuardBlocksAmbiguousFolds(t *testing.T) {
	opening := words("sharedintro", 60)
	jd1 := opening + " " + words("teamalpha", 220)
	jd2 := opening + " " + words("teambeta", 220)

	t.Run("two distinct employer survivors block ZipRecruiter and Adzuna and emit candidate", func(t *testing.T) {
		l := openLedger(t)
		emp1 := putPosting(t, l, posting.Posting{
			Key:         boardKey(t, "gh", "1"),
			Company:     "Acme",
			Title:       "Software Engineer",
			Location:    "Austin, TX",
			Description: jd1,
		}, t0, posting.Digested)
		putPosting(t, l, posting.Posting{
			Key:         boardKey(t, "gh", "2"),
			Company:     "Acme",
			Title:       "Software Engineer",
			Location:    "Austin, TX",
			Description: jd2,
		}, t0.Add(time.Minute), posting.Digested)
		zr := putPosting(t, l, posting.Posting{
			Key:         posting.Key("zr:ziprecruiter:1"),
			Company:     "Acme",
			Title:       "Software Engineer",
			Location:    "Austin, TX",
			Description: srcutil.RoleLine("full-time"),
		}, t1, posting.Live)
		ad := putPosting(t, l, posting.Posting{
			Key:         posting.Key("ad:us:1"),
			Company:     "Acme",
			Title:       "Software Engineer",
			Location:    "Austin, TX",
			Description: opening,
		}, t1.Add(time.Minute), posting.Live)

		rep := annotate(t, l, t1.Add(2*time.Minute), NearDupOptions{})
		if rep.Duplicates != 0 || rep.MetaFolds != 0 || rep.SnippetFolds != 0 {
			t.Fatalf("report = %+v, want 0 duplicates under ambiguity", rep)
		}
		rZR := wantStatus(t, l, zr, posting.Live)
		if rZR.Annotations[AnnDupCandidateOf] != string(emp1) {
			t.Fatalf("zr candidate_of = %q, want %q", rZR.Annotations[AnnDupCandidateOf], emp1)
		}
		rAD := wantStatus(t, l, ad, posting.Live)
		if rAD.Annotations[AnnDupCandidateOf] != string(emp1) {
			t.Fatalf("ad candidate_of = %q, want %q", rAD.Annotations[AnnDupCandidateOf], emp1)
		}
		if rAD.Annotations[AnnDupContainment] != "1.00" {
			t.Fatalf("ad containment = %q, want 1.00", rAD.Annotations[AnnDupContainment])
		}
	})

	t.Run("already-demoted peer board copy does not count as a second open survivor", func(t *testing.T) {
		l := openLedger(t)
		emp := putPosting(t, l, posting.Posting{
			Key:         boardKey(t, "gh", "1"),
			Company:     "Acme",
			Title:       "Software Engineer",
			Location:    "Austin, TX",
			Description: jd1,
		}, t0, posting.Digested)
		dice := putPosting(t, l, posting.Posting{
			Key:         boardKey(t, "dc", "1"),
			Company:     "Acme",
			Title:       "Software Engineer",
			Location:    "Austin, TX",
			Description: jd1,
		}, t0.Add(time.Minute), posting.Live)
		zr := putPosting(t, l, posting.Posting{
			Key:         posting.Key("zr:ziprecruiter:1"),
			Company:     "Acme",
			Title:       "Software Engineer",
			Location:    "Austin, TX",
			Description: srcutil.RoleLine("full-time"),
		}, t1, posting.Live)
		ad := putPosting(t, l, posting.Posting{
			Key:         posting.Key("ad:us:1"),
			Company:     "Acme",
			Title:       "Software Engineer",
			Location:    "Austin, TX",
			Description: opening,
		}, t1.Add(time.Minute), posting.Live)

		rep := annotate(t, l, t1.Add(2*time.Minute), NearDupOptions{})
		if rep.Duplicates != 3 || rep.MetaFolds != 1 || rep.SnippetFolds != 1 {
			t.Fatalf("report = %+v, want Duplicates=3 MetaFolds=1 SnippetFolds=1", rep)
		}
		wantDuplicate(t, l, dice, emp)
		wantDuplicate(t, l, zr, emp)
		wantDuplicate(t, l, ad, emp)
	})
}

func TestNearDupSnippetAndMetaAdversarialGuards(t *testing.T) {
	opening := words("adopen", 60)
	fullJD := opening + " " + words("adbody", 220)

	t.Run("empty description on Adzuna or unregistered board never folds", func(t *testing.T) {
		l := openLedger(t)
		putPosting(t, l, posting.Posting{
			Key:         boardKey(t, "gh", "1"),
			Company:     "Acme",
			Title:       "Systems Engineer",
			Location:    "Austin, TX",
			Description: fullJD,
		}, t0, posting.Digested)
		ad := putPosting(t, l, posting.Posting{
			Key:         posting.Key("ad:us:empty"),
			Company:     "Acme",
			Title:       "Systems Engineer",
			Location:    "Austin, TX",
			Description: "",
		}, t1, posting.Live)
		dc := putPosting(t, l, posting.Posting{
			Key:         boardKey(t, "dc", "empty"),
			Company:     "Acme",
			Title:       "Systems Engineer",
			Location:    "Austin, TX",
			Description: "",
		}, t1.Add(time.Minute), posting.Live)

		rep := annotate(t, l, t1.Add(2*time.Minute), NearDupOptions{})
		if rep.Duplicates != 0 {
			t.Fatalf("report = %+v, want 0 duplicates", rep)
		}
		wantStatus(t, l, ad, posting.Live)
		wantStatus(t, l, dc, posting.Live)
	})

	t.Run("low-entropy repeated words on Adzuna do not fold", func(t *testing.T) {
		repWords := strings.Repeat("apply ", 60)
		repPhrase := strings.Repeat("alpha beta gamma delta epsilon ", 15)
		for _, tc := range []struct {
			name, snippet string
		}{
			{"single repeated word", repWords},
			{"repeated 5-word phrase", repPhrase},
		} {
			t.Run(tc.name, func(t *testing.T) {
				l := openLedger(t)
				putPosting(t, l, posting.Posting{
					Key:         boardKey(t, "gh", "1"),
					Company:     "Acme",
					Title:       "Systems Engineer",
					Location:    "Austin, TX",
					Description: tc.snippet + " " + words("other", 200),
				}, t0, posting.Digested)
				ad := putPosting(t, l, posting.Posting{
					Key:         posting.Key("ad:us:lowent"),
					Company:     "Acme",
					Title:       "Systems Engineer",
					Location:    "Austin, TX",
					Description: tc.snippet,
				}, t1, posting.Live)

				rep := annotate(t, l, t1, NearDupOptions{})
				if rep.Duplicates != 0 || rep.SnippetFolds != 0 {
					t.Fatalf("report = %+v, want 0 duplicates", rep)
				}
				wantStatus(t, l, ad, posting.Live)
			})
		}
	})

	t.Run("conflicting work modes block both ZipRecruiter and Adzuna", func(t *testing.T) {
		l := openLedger(t)
		putPosting(t, l, posting.Posting{
			Key:         boardKey(t, "gh", "1"),
			Company:     "Acme",
			Title:       "Systems Engineer (Onsite)",
			Location:    "Austin, TX",
			Description: fullJD,
		}, t0, posting.Digested)
		zr := putPosting(t, l, posting.Posting{
			Key:         posting.Key("zr:ziprecruiter:mode"),
			Company:     "Acme",
			Title:       "Systems Engineer (Remote)",
			Location:    "Austin, TX",
			Description: srcutil.RoleLine("full-time"),
		}, t1, posting.Live)
		ad := putPosting(t, l, posting.Posting{
			Key:         posting.Key("ad:us:mode"),
			Company:     "Acme",
			Title:       "Systems Engineer (Remote)",
			Location:    "Austin, TX",
			Description: opening,
		}, t1.Add(time.Minute), posting.Live)

		rep := annotate(t, l, t1.Add(2*time.Minute), NearDupOptions{})
		if rep.Duplicates != 0 || rep.MetaFolds != 0 || rep.SnippetFolds != 0 {
			t.Fatalf("report = %+v, want 0 duplicates for conflicting work modes", rep)
		}
		wantStatus(t, l, zr, posting.Live)
		wantStatus(t, l, ad, posting.Live)
	})

	t.Run("bare Remote or empty locations block ZipRecruiter metadata folds", func(t *testing.T) {
		for _, tc := range []struct {
			name             string
			empLoc, zrLoc    string
			empRem, zrRemote bool
		}{
			{"zr bare Remote vs employer city", "Austin, TX", "Remote", false, true},
			{"zr city vs employer bare Remote", "Remote", "Austin, TX", true, false},
			{"both bare Remote", "Remote", "Remote", true, true},
			{"zr empty vs employer city", "Austin, TX", "", false, false},
			{"both empty", "", "", false, false},
		} {
			t.Run(tc.name, func(t *testing.T) {
				l := openLedger(t)
				putPosting(t, l, posting.Posting{
					Key:         boardKey(t, "gh", "1"),
					Company:     "Acme",
					Title:       "Systems Engineer",
					Location:    tc.empLoc,
					Remote:      tc.empRem,
					Description: fullJD,
				}, t0, posting.Digested)
				zr := putPosting(t, l, posting.Posting{
					Key:         posting.Key("zr:ziprecruiter:loc"),
					Company:     "Acme",
					Title:       "Systems Engineer",
					Location:    tc.zrLoc,
					Remote:      tc.zrRemote,
					Description: srcutil.RoleLine("full-time"),
				}, t1, posting.Live)

				rep := annotate(t, l, t1, NearDupOptions{})
				if rep.Duplicates != 0 || rep.MetaFolds != 0 {
					t.Fatalf("report = %+v, want 0 duplicates", rep)
				}
				wantStatus(t, l, zr, posting.Live)
			})
		}
	})

	t.Run("conflicting PostedAt window blocks both ZipRecruiter and Adzuna", func(t *testing.T) {
		l := openLedger(t)
		putPosting(t, l, posting.Posting{
			Key:         boardKey(t, "gh", "1"),
			Company:     "Acme",
			Title:       "Systems Engineer",
			Location:    "Austin, TX",
			PostedAt:    t0,
			Description: fullJD,
		}, t0, posting.Digested)
		far := t0.Add(NearDupMetaMaxPostedGap + 24*time.Hour)
		zr := putPosting(t, l, posting.Posting{
			Key:         posting.Key("zr:ziprecruiter:old"),
			Company:     "Acme",
			Title:       "Systems Engineer",
			Location:    "Austin, TX",
			PostedAt:    far,
			Description: srcutil.RoleLine("full-time"),
		}, t1, posting.Live)
		ad := putPosting(t, l, posting.Posting{
			Key:         posting.Key("ad:us:old"),
			Company:     "Acme",
			Title:       "Systems Engineer",
			Location:    "Austin, TX",
			PostedAt:    far,
			Description: opening,
		}, t1.Add(time.Minute), posting.Live)

		rep := annotate(t, l, t1.Add(2*time.Minute), NearDupOptions{})
		if rep.Duplicates != 0 || rep.MetaFolds != 0 || rep.SnippetFolds != 0 {
			t.Fatalf("report = %+v, want 0 duplicates for conflicting PostedAt", rep)
		}
		wantStatus(t, l, zr, posting.Live)
		wantStatus(t, l, ad, posting.Live)
	})

	t.Run("conflicting structured pay ranges block both ZipRecruiter and Adzuna", func(t *testing.T) {
		l := openLedger(t)
		empPay := srcutil.PayLine("USD", ptrF64(110000), ptrF64(130000), "year")
		highPay := srcutil.PayLine("USD", ptrF64(210000), ptrF64(250000), "year")
		putPosting(t, l, posting.Posting{
			Key:         boardKey(t, "gh", "1"),
			Company:     "Acme",
			Title:       "Systems Engineer",
			Location:    "Austin, TX",
			Description: empPay + "\n\n" + fullJD,
		}, t0, posting.Digested)
		zr := putPosting(t, l, posting.Posting{
			Key:         posting.Key("zr:ziprecruiter:pay"),
			Company:     "Acme",
			Title:       "Systems Engineer",
			Location:    "Austin, TX",
			Description: highPay + "\n" + srcutil.RoleLine("full-time"),
		}, t1, posting.Live)
		ad := putPosting(t, l, posting.Posting{
			Key:         posting.Key("ad:us:pay"),
			Company:     "Acme",
			Title:       "Systems Engineer",
			Location:    "Austin, TX",
			Description: highPay + "\n\n" + opening,
		}, t1.Add(time.Minute), posting.Live)

		rep := annotate(t, l, t1.Add(2*time.Minute), NearDupOptions{})
		if rep.Duplicates != 0 || rep.MetaFolds != 0 || rep.SnippetFolds != 0 {
			t.Fatalf("report = %+v, want 0 duplicates for conflicting pay ranges", rep)
		}
		wantStatus(t, l, zr, posting.Live)
		wantStatus(t, l, ad, posting.Live)
	})

	t.Run("Protected, WorkedOn, and Digested waiting semantics preserved", func(t *testing.T) {
		lProt := openLedger(t)
		empProt := putPosting(t, lProt, posting.Posting{
			Key:         boardKey(t, "gh", "1"),
			Company:     "Acme",
			Title:       "Systems Engineer",
			Location:    "Austin, TX",
			Description: fullJD,
		}, t0, posting.Digested)
		zrProt := putPosting(t, lProt, posting.Posting{
			Key:         posting.Key("zr:ziprecruiter:prot"),
			Company:     "Acme",
			Title:       "Systems Engineer",
			Location:    "Austin, TX",
			Description: srcutil.RoleLine("full-time"),
		}, t1, posting.Digested)
		repProt := annotate(t, lProt, t1, NearDupOptions{
			Protected: func(k posting.Key) bool { return k == zrProt },
		})
		if repProt.Duplicates != 0 || repProt.DigestedBoardKept != 1 {
			t.Fatalf("protected zr report = %+v, want Duplicates=0 DigestedBoardKept=1", repProt)
		}
		if got := wantStatus(t, lProt, zrProt, posting.Digested).Annotations[AnnDupCandidateOf]; got != string(empProt) {
			t.Fatalf("protected zr candidate_of = %q, want %q", got, empProt)
		}

		lWork := openLedger(t)
		empWork := putPosting(t, lWork, posting.Posting{
			Key:         boardKey(t, "gh", "1"),
			Company:     "Acme",
			Title:       "Systems Engineer",
			Location:    "Austin, TX",
			Description: fullJD,
		}, t0, posting.Digested)
		adWorked := putPosting(t, lWork, posting.Posting{
			Key:         posting.Key("ad:us:worked"),
			Company:     "Acme",
			Title:       "Systems Engineer",
			Location:    "Austin, TX",
			Description: opening,
		}, t1, posting.Digested)
		repWork := annotate(t, lWork, t1, NearDupOptions{
			WorkedOn: func(copy, _ posting.Key) bool { return copy == adWorked },
		})
		if repWork.Duplicates != 0 || repWork.DigestedBoardKept != 1 {
			t.Fatalf("worked-on ad report = %+v, want Duplicates=0 DigestedBoardKept=1", repWork)
		}
		if got := wantStatus(t, lWork, adWorked, posting.Digested).Annotations[AnnDupCandidateOf]; got != string(empWork) {
			t.Fatalf("worked-on ad candidate_of = %q, want %q", got, empWork)
		}

		// Digested board posting waits when its unique survivor is still Live.
		l2 := openLedger(t)
		empLive := putPosting(t, l2, posting.Posting{
			Key:         boardKey(t, "gh", "2"),
			Company:     "Beta",
			Title:       "Systems Engineer",
			Location:    "Austin, TX",
			Description: fullJD,
		}, t0, posting.Live)
		zrDig := putPosting(t, l2, posting.Posting{
			Key:         posting.Key("zr:ziprecruiter:wait"),
			Company:     "Beta",
			Title:       "Systems Engineer",
			Location:    "Austin, TX",
			Description: srcutil.RoleLine("full-time"),
		}, t1, posting.Digested)
		rep2 := annotate(t, l2, t1, NearDupOptions{})
		if rep2.Duplicates != 0 || rep2.DigestedBoardWaiting != 1 {
			t.Fatalf("report = %+v, want Duplicates=0 DigestedBoardWaiting=1", rep2)
		}
		if got := wantStatus(t, l2, zrDig, posting.Digested).Annotations[AnnDupCandidateOf]; got != string(empLive) {
			t.Fatalf("waiting zr candidate_of = %q, want %q", got, empLive)
		}
	})
}

func ptrF64(v float64) *float64 { return &v }
