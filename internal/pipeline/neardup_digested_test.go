package pipeline

import (
	"context"
	"reflect"
	"testing"
	"time"

	"github.com/bharathvbcr/Vani/internal/ledger"
	"github.com/bharathvbcr/Vani/internal/posting"
	"github.com/bharathvbcr/Vani/internal/sources"
)

// Digested job-board postings are subjects: a copy of an employer's posting
// that was digested before its twin arrived, or after it, is folded onto the
// employer's digested posting so the stock already shown is cleaned, and
// remembers it was digested.
func TestNearDupDigestedJobBoardCopyIsFolded(t *testing.T) {
	jd := words("duty", 100)
	for _, tc := range []struct {
		name                string
		ownStatus           posting.Status
		ownFirst, copyFirst time.Time
	}{
		{"copy digested before the employer posting arrived", posting.Digested, t1, t0},
		{"both digested, employer first", posting.Digested, t0, t1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			l := openLedger(t)
			copyK := ndPut(t, l, boardKey(t, "dc", "1"), "Acme", "Engineer", "United States", jd, tc.copyFirst, posting.Digested)
			own := ndPut(t, l, boardKey(t, "gh", "1"), "Acme", "Engineer", "Denver, CO", jd, tc.ownFirst, tc.ownStatus)
			rep := annotate(t, l, t1, NearDupOptions{})
			if rep.Duplicates != 1 || rep.DigestedBoardDuplicates != 1 || rep.DigestedBoardSubjects != 1 || rep.PlaceWidened != 1 {
				t.Fatalf("report %+v", rep)
			}
			wantDuplicate(t, l, copyK, own)
			if r := rec(t, l, copyK); r.Annotations[DuplicateFromKey] != string(posting.Digested) || r.Annotations[AnnDupMethod] != DupMethodShingleBoard {
				t.Fatalf("annotations %v", r.Annotations)
			}
			wantStatus(t, l, own, tc.ownStatus)
			wantNoDupAnnotations(t, l, own)
			after := l.All()
			if again := annotate(t, l, t1.Add(time.Hour), NearDupOptions{}); again.Written != 0 || !reflect.DeepEqual(l.All(), after) {
				t.Fatalf("rerun %+v", again)
			}
		})
	}
}

// WorkedOn protects a digested job-board posting only; Protected (the marks)
// protects every subject. A protected would-be duplicate is a candidate.
func TestNearDupWorkedOnProtectsOnlyDigestedJobBoardPostings(t *testing.T) {
	jd := words("duty", 100)
	all := func(posting.Key) bool { return true }
	allWorked := func(posting.Key, posting.Key) bool { return true }
	for _, tc := range []struct {
		name              string
		copyStatus        posting.Status
		opt               NearDupOptions
		wantDup, wantKept bool
	}{
		{"digested, worked on", posting.Digested, NearDupOptions{WorkedOn: allWorked}, false, true},
		{"digested, marked", posting.Digested, NearDupOptions{Protected: all}, false, true},
		{"digested, untouched", posting.Digested, NearDupOptions{WorkedOn: func(posting.Key, posting.Key) bool { return false }}, true, false},
		{"open, worked on: WorkedOn does not apply", posting.Live, NearDupOptions{WorkedOn: allWorked}, true, false},
		{"open, marked", posting.Live, NearDupOptions{Protected: all}, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			l := openLedger(t)
			own := ndPut(t, l, boardKey(t, "gh", "1"), "Acme", "Engineer", "Remote", jd, t0, posting.Digested)
			copyK := ndPut(t, l, boardKey(t, "dc", "1"), "Acme", "Engineer", "Remote", jd, t1, tc.copyStatus)
			rep := annotate(t, l, t1, tc.opt)
			if tc.wantDup {
				wantDuplicate(t, l, copyK, own)
			} else {
				r := wantStatus(t, l, copyK, tc.copyStatus)
				if r.Annotations[AnnDupCandidateOf] != string(own) || r.Annotations[AnnDupScore] != "1.00" {
					t.Fatalf("a protected would-be duplicate is a candidate: %v", r.Annotations)
				}
			}
			if kept := rep.DigestedBoardKept == 1; kept != tc.wantKept {
				t.Fatalf("report %+v", rep)
			}
			wantNoDupAnnotations(t, l, own)
		})
	}
}

// CarryOver is called only for digested job-board duplicates blocked by
// WorkedOn (and not Protected, and not waiting on an undigested survivor).
// Returning true folds the copy and counts it under DigestedBoardCarriedOver;
// returning false keeps it open under DigestedBoardKept.
func TestNearDupCarryOverFoldsWorkedOnDigestedBoardCopy(t *testing.T) {
	jd := words("duty", 100)
	all := func(posting.Key) bool { return true }
	allWorked := func(posting.Key, posting.Key) bool { return true }

	t.Run("carryover succeeds", func(t *testing.T) {
		l := openLedger(t)
		own := ndPut(t, l, boardKey(t, "gh", "1"), "Acme", "Engineer", "Remote", jd, t0, posting.Digested)
		copyK := ndPut(t, l, boardKey(t, "dc", "1"), "Acme", "Engineer", "Remote", jd, t1, posting.Digested)
		var got [2]posting.Key
		var gotMatch CarryOverMatch
		calls := 0
		rep := annotate(t, l, t1, NearDupOptions{
			WorkedOn: allWorked,
			CarryOver: func(c, s posting.Key, m CarryOverMatch) bool {
				calls++
				got = [2]posting.Key{c, s}
				gotMatch = m
				return true
			},
		})
		if calls != 1 || got != [2]posting.Key{copyK, own} {
			t.Fatalf("CarryOver calls=%d got=%v, want 1 (%s, %s)", calls, got, copyK, own)
		}
		if gotMatch.Score < NearDupDuplicate || gotMatch.Widened || gotMatch.PlaceWidened || gotMatch.CompanyWidened || gotMatch.TextWidened || gotMatch.TitleWidened || gotMatch.AgencyWidened || gotMatch.Excerpt {
			t.Fatalf("unexpected match evidence for exact copy: %+v", gotMatch)
		}
		wantDuplicate(t, l, copyK, own)
		if rep.DigestedBoardDuplicates != 1 || rep.DigestedBoardCarriedOver != 1 || rep.DigestedBoardKept != 0 {
			t.Fatalf("report %+v", rep)
		}
	})

	t.Run("carryover fails closed", func(t *testing.T) {
		l := openLedger(t)
		own := ndPut(t, l, boardKey(t, "gh", "1"), "Acme", "Engineer", "Remote", jd, t0, posting.Digested)
		copyK := ndPut(t, l, boardKey(t, "dc", "1"), "Acme", "Engineer", "Remote", jd, t1, posting.Digested)
		calls := 0
		rep := annotate(t, l, t1, NearDupOptions{
			WorkedOn:  allWorked,
			CarryOver: func(posting.Key, posting.Key, CarryOverMatch) bool { calls++; return false },
		})
		if calls != 1 {
			t.Fatalf("CarryOver calls=%d, want 1", calls)
		}
		wantStatus(t, l, copyK, posting.Digested)
		if rep.DigestedBoardDuplicates != 0 || rep.DigestedBoardCarriedOver != 0 || rep.DigestedBoardKept != 1 {
			t.Fatalf("report %+v", rep)
		}
		wantNoDupAnnotations(t, l, own)
	})

	t.Run("protected skips carryover", func(t *testing.T) {
		l := openLedger(t)
		ndPut(t, l, boardKey(t, "gh", "1"), "Acme", "Engineer", "Remote", jd, t0, posting.Digested)
		copyK := ndPut(t, l, boardKey(t, "dc", "1"), "Acme", "Engineer", "Remote", jd, t1, posting.Digested)
		calls := 0
		rep := annotate(t, l, t1, NearDupOptions{
			Protected: all,
			WorkedOn:  allWorked,
			CarryOver: func(posting.Key, posting.Key, CarryOverMatch) bool { calls++; return true },
		})
		if calls != 0 {
			t.Fatalf("CarryOver called %d times for a Protected copy", calls)
		}
		wantStatus(t, l, copyK, posting.Digested)
		if rep.DigestedBoardKept != 1 || rep.DigestedBoardCarriedOver != 0 {
			t.Fatalf("report %+v", rep)
		}
	})

	t.Run("waiting on undigested survivor skips carryover", func(t *testing.T) {
		l := openLedger(t)
		ndPut(t, l, boardKey(t, "gh", "1"), "Acme", "Engineer", "Remote", jd, t0, posting.Live)
		copyK := ndPut(t, l, boardKey(t, "dc", "1"), "Acme", "Engineer", "Remote", jd, t1, posting.Digested)
		calls := 0
		rep := annotate(t, l, t1, NearDupOptions{
			WorkedOn:  allWorked,
			CarryOver: func(posting.Key, posting.Key, CarryOverMatch) bool { calls++; return true },
		})
		if calls != 0 {
			t.Fatalf("CarryOver called %d times while waiting", calls)
		}
		wantStatus(t, l, copyK, posting.Digested)
		if rep.DigestedBoardWaiting != 1 || rep.DigestedBoardCarriedOver != 0 {
			t.Fatalf("report %+v", rep)
		}
	})

	t.Run("digested employer copy skips carryover and increments DigestedEmployerKept", func(t *testing.T) {
		l := openLedger(t)
		own := ndPut(t, l, boardKey(t, "gh", "1"), "Acme", "Engineer", "Remote", jd, t0, posting.Digested)
		empCopy := ndPut(t, l, boardKey(t, "gh", "2"), "Acme", "Engineer", "Remote", jd, t1, posting.Digested)
		calls := 0
		opt := NearDupOptions{
			WorkedOn:  allWorked,
			CarryOver: func(posting.Key, posting.Key, CarryOverMatch) bool { calls++; return true },
		}
		rep := annotate(t, l, t1, opt)
		if calls != 0 {
			t.Fatalf("CarryOver called %d times for digestedEmployer subject", calls)
		}
		wantStatus(t, l, own, posting.Digested)
		wantStatus(t, l, empCopy, posting.Digested)
		if rep.DigestedEmployerKept != 1 || rep.DigestedEmployerDuplicates != 0 || rep.DigestedBoardCarriedOver != 0 || rep.Duplicates != 0 {
			t.Fatalf("report %+v, want DigestedEmployerKept=1 and no duplicates or carryover", rep)
		}
		rerunWritesNothing(t, l, opt)
	})

	t.Run("scraped pg copy with aggregator SourceHost invokes carryover and folds", func(t *testing.T) {
		l := openLedger(t)
		own := ndPut(t, l, boardKey(t, "gh", "1"), "Acme", "Engineer", "Remote", jd, t0, posting.Digested)
		copyK := posting.Key("pg:my-search:1")
		cp := posting.Posting{
			Key:         copyK,
			ATS:         posting.Page,
			SourceHost:  "dice.com",
			Company:     "Acme",
			Title:       "Engineer",
			Location:    "Remote",
			Description: jd,
		}
		if err := l.Append(ctx, ledger.Event{V: ledger.SchemaVersion, At: t1, Key: copyK, Status: posting.Live, Posting: &cp}); err != nil {
			t.Fatal(err)
		}
		if err := l.Append(ctx, ledger.Event{V: ledger.SchemaVersion, At: t1, Key: copyK, Status: posting.Digested, Reason: "test"}); err != nil {
			t.Fatal(err)
		}
		calls := 0
		rep := annotate(t, l, t1, NearDupOptions{
			WorkedOn:  allWorked,
			CarryOver: func(c, s posting.Key, m CarryOverMatch) bool { calls++; return c == copyK && s == own && m.Score >= NearDupDuplicate },
		})
		if calls != 1 {
			t.Fatalf("CarryOver calls=%d, want 1", calls)
		}
		wantDuplicate(t, l, copyK, own)
		if rep.DigestedBoardDuplicates != 1 || rep.DigestedBoardCarriedOver != 1 || rep.DigestedBoardKept != 0 {
			t.Fatalf("report %+v", rep)
		}
	})

	t.Run("scraped pg copy with non-aggregator SourceHost never invokes carryover", func(t *testing.T) {
		l := openLedger(t)
		own := ndPut(t, l, boardKey(t, "gh", "1"), "Acme", "Engineer", "Remote", jd, t0, posting.Digested)
		copyK := posting.Key("pg:my-dice-com-scrape:1")
		cp := posting.Posting{
			Key:         copyK,
			ATS:         posting.Page,
			SourceHost:  "my-dice.com",
			Company:     "Acme",
			Title:       "Engineer",
			Location:    "Remote",
			Description: jd,
		}
		if err := l.Append(ctx, ledger.Event{V: ledger.SchemaVersion, At: t1, Key: copyK, Status: posting.Live, Posting: &cp}); err != nil {
			t.Fatal(err)
		}
		if err := l.Append(ctx, ledger.Event{V: ledger.SchemaVersion, At: t1, Key: copyK, Status: posting.Digested, Reason: "test"}); err != nil {
			t.Fatal(err)
		}
		calls := 0
		rep := annotate(t, l, t1, NearDupOptions{
			WorkedOn:  allWorked,
			CarryOver: func(posting.Key, posting.Key, CarryOverMatch) bool { calls++; return true },
		})
		if calls != 0 {
			t.Fatalf("CarryOver called %d times for employer-host pg copy", calls)
		}
		wantStatus(t, l, own, posting.Digested)
		wantStatus(t, l, copyK, posting.Digested)
		if rep.DigestedEmployerKept != 1 || rep.DigestedBoardCarriedOver != 0 || rep.Duplicates != 0 {
			t.Fatalf("report %+v", rep)
		}
	})

	t.Run("carryover receives widened match evidence", func(t *testing.T) {
		l := openLedger(t)
		own := ndPut(t, l, boardKey(t, "gh", "1"), "Acme", "Engineer", "Austin, TX", jd, t0, posting.Digested)
		copyK := ndPut(t, l, boardKey(t, "dc", "1"), "Acme Systems", "Engineer", "TX", jd, t1, posting.Digested)
		var gotMatch CarryOverMatch
		calls := 0
		rep := annotate(t, l, t1, NearDupOptions{
			WorkedOn: allWorked,
			CarryOver: func(c, s posting.Key, m CarryOverMatch) bool {
				calls++
				gotMatch = m
				return c == copyK && s == own
			},
		})
		if calls != 1 {
			t.Fatalf("CarryOver calls=%d, want 1", calls)
		}
		if !gotMatch.Widened || !gotMatch.PlaceWidened || !gotMatch.CompanyWidened || gotMatch.TitleWidened || gotMatch.AgencyWidened || gotMatch.Excerpt || gotMatch.Score < NearDupDuplicate {
			t.Fatalf("unexpected match evidence: %+v", gotMatch)
		}
		wantDuplicate(t, l, copyK, own)
		if rep.DigestedBoardCarriedOver != 1 {
			t.Fatalf("report %+v", rep)
		}
	})
}

// A digested job-board posting takes a similarity reading when remaining budget
// allows (never changing Status to Duplicate); when the digested budget is
// exhausted it keeps a reading it already has while its candidate is the same,
// and forgets it when the candidate changes.
func TestNearDupDigestedJobBoardPostingTwoTierSimilarityBudget(t *testing.T) {
	calls := 0
	sim := func(context.Context, string, string) (float64, bool, error) { calls++; return 0.9, true, nil }
	t.Run("reads when budget remains", func(t *testing.T) {
		l := openLedger(t)
		ndPut(t, l, boardKey(t, "gh", "1"), "Acme", "Engineer", "Remote", words("duty", 100), t0, posting.Digested)
		copyK := ndPut(t, l, boardKey(t, "dc", "1"), "Acme", "Engineer", "Remote", shares(80, 100), t1, posting.Digested)
		calls = 0
		rep := annotate(t, l, t1, NearDupOptions{Similarity: sim})
		r := rec(t, l, copyK)
		if calls != 1 || rep.Candidates != 1 || rep.DigestedSimilarityRead != 1 || r.Status != posting.Digested || r.Annotations[AnnDupCosine] != "0.900" {
			t.Fatalf("%d calls, status %s, ann %v, report %+v", calls, r.Status, r.Annotations, rep)
		}
	})
	t.Run("an open posting still takes one", func(t *testing.T) {
		l := openLedger(t)
		ndPut(t, l, boardKey(t, "gh", "1"), "Acme", "Engineer", "Remote", words("duty", 100), t0, posting.Digested)
		copyK := ndPut(t, l, boardKey(t, "dc", "1"), "Acme", "Engineer", "Remote", shares(80, 100), t1, posting.Live)
		calls = 0
		annotate(t, l, t1, NearDupOptions{Similarity: sim})
		if calls != 1 || rec(t, l, copyK).Annotations[AnnDupCosine] != "0.900" {
			t.Fatalf("%d calls, %v", calls, rec(t, l, copyK).Annotations)
		}
	})
	for _, tc := range []struct {
		name, candidate string
		wantCos         string
	}{
		{"kept for the same candidate when budget spent", "gh:acme:1", "0.912"},
		{"forgotten for another when budget spent", "gh:acme:2", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			l := openLedger(t)
			ndPut(t, l, boardKey(t, "gh", "1"), "Acme", "Engineer", "Remote", words("duty", 100), t0, posting.Digested)
			copyK := ndPut(t, l, boardKey(t, "dc", "1"), "Acme", "Engineer", "Remote", shares(80, 100), t1, posting.Digested)
			if err := l.Append(ctx, ledger.Event{V: ledger.SchemaVersion, At: t1, Key: copyK, Status: posting.Digested,
				Annotations: map[string]string{AnnDupCandidateOf: tc.candidate, AnnDupCosine: "0.912"}, Reason: "test"}); err != nil {
				t.Fatal(err)
			}
			// Exhaust primary similarity budget with a slow open candidate first so
			// digestedSimBudget is 0.
			ndPut(t, l, boardKey(t, "gh", "open1"), "OtherCo", "Analyst", "Remote", words("duty", 100), t0, posting.Digested)
			ndPut(t, l, boardKey(t, "gh", "open2"), "OtherCo", "Analyst", "Remote", shares(80, 100), t1, posting.Live)
			const deadline = 120 * time.Millisecond
			budget := time.Duration(float64(deadline) * NearDupSimilarityShare)
			calls = 0
			annotate(t, l, t1, NearDupOptions{
				Deadline: deadline,
				Similarity: func(context.Context, string, string) (float64, bool, error) {
					calls++
					time.Sleep(budget + 10*time.Millisecond)
					return 0.85, true, nil
				},
			})
			if got := rec(t, l, copyK).Annotations; calls != 1 || got[AnnDupCosine] != tc.wantCos || got[AnnDupCandidateOf] != "gh:acme:1" {
				t.Fatalf("%d calls, %v", calls, got)
			}
		})
	}
}

// The open postings are decided first: a spent deadline decides the newest
// open posting and leaves the digested job-board postings as they were
// (Partial), and the full run then folds them.
func TestNearDupOpenPostingsAreDecidedBeforeDigestedOnes(t *testing.T) {
	jd := words("duty", 100)
	l := openLedger(t)
	own := ndPut(t, l, boardKey(t, "gh", "1"), "Acme", "Engineer", "Remote", jd, t0, posting.Digested)
	shown := ndPut(t, l, boardKey(t, "dc", "1"), "Acme", "Engineer", "Remote", jd, t0.Add(time.Minute), posting.Digested)
	fresh := ndPut(t, l, boardKey(t, "gh", "2"), "Acme", "Engineer", "Remote", jd, t1, posting.Live)
	rep, err := AnnotateNearDuplicates(ctx, l, t1, NearDupOptions{Deadline: -time.Second})
	if err != nil || !rep.Partial || rep.Examined != 2 || rep.Subjects != 3 || rep.DigestedBoardDuplicates != 0 {
		t.Fatalf("spent deadline: %+v %v", rep, err)
	}
	wantDuplicate(t, l, fresh, own)
	wantStatus(t, l, shown, posting.Digested)
	rep = annotate(t, l, t1, NearDupOptions{})
	if rep.Partial || rep.DigestedBoardDuplicates != 1 {
		t.Fatalf("full run %+v", rep)
	}
	wantDuplicate(t, l, shown, own)
}

var diceBoard = sources.Board{ATS: posting.Dice, Token: "dice", Company: ""}

func listedCopy(t *testing.T, desc string) posting.Posting {
	t.Helper()
	k := boardKey(t, "dc", "1")
	return posting.Posting{Key: k, ATS: posting.Dice, Company: "Acme", Title: "Engineer", Location: "United States",
		URL: "https://dice.example/job-detail/copy", Description: desc}
}

func listedOwn(t *testing.T, desc string) posting.Posting {
	t.Helper()
	k := boardKey(t, "gh", "1")
	return posting.Posting{Key: k, ATS: posting.Greenhouse, Company: "Acme", Title: "Engineer", Location: "Denver, CO",
		URL: "https://acme.example/careers/own", Description: desc}
}

// A digested job-board copy folded by this stage, whose survivor then dies
// while the board still lists the copy, comes back digested (already shown:
// not triaged or digested again) with its readings, when its text is the
// same; with changed text it comes back Live, as before.
func TestReviveRestoresTheStatusTheNearDupStageRemembered(t *testing.T) {
	jd := words("duty", 100)
	for _, tc := range []struct {
		name     string
		relisted string
		want     posting.Status
		keepRead bool
	}{
		{"same text", jd, posting.Digested, true},
		{"an edit kept across (near-identical text)", words("duty", 99) + "reworded", posting.Digested, true},
		{"changed text", words("task", 100), posting.Live, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			l := openLedger(t)
			cp := listedCopy(t, jd)
			reconcileOne(t, l, diceBoard, t0, cp)
			if err := l.Append(ctx, ledger.Event{V: ledger.SchemaVersion, At: t0, Key: cp.Key, Status: posting.Digested,
				Annotations: map[string]string{ledger.AnnTriagePrefix + "role": "match"}, Reason: "digested"}); err != nil {
				t.Fatal(err)
			}
			own := listedOwn(t, jd)
			reconcileOne(t, l, board, t1, own)
			digest(t, l, own.Key, t1)
			wantStatus(t, l, cp.Key, posting.Digested)
			if rep := annotate(t, l, t1, NearDupOptions{}); rep.DigestedBoardDuplicates != 1 {
				t.Fatalf("report %+v", rep)
			}
			wantDuplicate(t, l, cp.Key, own.Key)
			relisted := cp
			relisted.Description = tc.relisted
			for i := 1; i <= MissesToDead; i++ {
				reconcileOne(t, l, board, reviveDay(i)) // the survivor is no longer listed
				reconcileOne(t, l, diceBoard, reviveDay(i), relisted)
			}
			wantStatus(t, l, own.Key, posting.Dead)
			r := wantStatus(t, l, cp.Key, tc.want)
			if _, ok := r.Annotations[DuplicateFromKey]; ok {
				t.Fatalf("%s survived the revive: %v", DuplicateFromKey, r.Annotations)
			}
			if got := r.Annotations[ledger.AnnTriagePrefix+"role"] == "match"; got != tc.keepRead {
				t.Fatalf("triage reading kept=%v, want %v: %v", got, tc.keepRead, r.Annotations)
			}
			wantNoDupAnnotations(t, l, cp.Key)
		})
	}
}

// What reviveEvent does with the remembered status, branch by branch.
func TestReviveEventRememberedStatus(t *testing.T) {
	p := listedCopy(t, words("duty", 100))
	hash := p.DescriptionHash()
	near, other := words("duty", 99)+"reworded", words("task", 100)
	rec := func(from string, set bool) ledger.Record {
		ann := map[string]string{DuplicateOfKey: "gh:acme:1", DescHashKey: hash, ledger.AnnTriagePrefix + "role": "match"}
		if set {
			ann[DuplicateFromKey] = from
		}
		return ledger.Record{Key: p.Key, Status: posting.Duplicate, Posting: p, Annotations: ann}
	}
	for _, tc := range []struct {
		name       string
		from       string
		set        bool
		listed     string // the listed text: "" is the same text
		twin       posting.Key
		wantStatus posting.Status
		wantClear  bool   // the event clears duplicate_from to ""
		wantFrom   string // when non-empty, the event explicitly sets duplicate_from to this value
	}{
		{"no memory", "", false, "", "", posting.Live, false, ""},
		{"no memory, kept edit", "", false, near, "", posting.Live, false, ""},
		{"digested, same text", "digested", true, "", "", posting.Digested, true, ""},
		{"scored, same text", "scored", true, "", "", posting.Scored, true, ""},
		{"live, same text", "live", true, "", "", posting.Live, true, ""},
		{"digested, changed text", "digested", true, other, "", posting.Live, true, ""},
		{"digested, kept edit", "digested", true, near, "", posting.Digested, true, ""},
		{"garbage", "not-a-status", true, "", "", posting.Live, true, ""},
		{"empty", "", true, "", "", posting.Live, true, ""},
		{"closed status", "dead", true, "", "", posting.Live, true, ""},
		{"duplicate", "duplicate", true, "", "", posting.Live, true, ""},
		{"retargeted, same text: still remembered", "digested", true, "", "gh:acme:2", posting.Duplicate, false, ""},
		{"retargeted, kept edit: still remembered", "digested", true, near, "gh:acme:2", posting.Duplicate, false, ""},
		{"retargeted, garbage: cleared", "not-a-status", true, "", "gh:acme:2", posting.Duplicate, true, ""},
		{"retargeted, live memory, same text: still remembered", "live", true, "", "gh:acme:2", posting.Duplicate, false, ""},
		{"retargeted, changed text: downgraded to live", "digested", true, other, "gh:acme:2", posting.Duplicate, false, "live"},
		{"retargeted, live memory, changed text: stays live", "live", true, other, "gh:acme:2", posting.Duplicate, false, "live"},
		{"retargeted, changed text, garbage memory: cleared", "not-a-status", true, other, "gh:acme:2", posting.Duplicate, true, ""},
		{"retargeted, changed text, closed memory: cleared", "dead", true, other, "gh:acme:2", posting.Duplicate, true, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			listed := p
			if tc.listed != "" {
				listed.Description = tc.listed
			}
			e := reviveEvent(rec(tc.from, tc.set), listed, listed.DescriptionHash(), t1, tc.twin, "")
			if e.Status != tc.wantStatus {
				t.Fatalf("status %s, want %s", e.Status, tc.wantStatus)
			}
			v, has := e.Annotations[DuplicateFromKey]
			if cleared := has && v == ""; cleared != tc.wantClear {
				t.Fatalf("duplicate_from in the event: %q (present %v), want cleared=%v", v, has, tc.wantClear)
			}
			if tc.wantFrom != "" {
				if !has || v != tc.wantFrom {
					t.Fatalf("duplicate_from in the event: %q (present %v), want %q", v, has, tc.wantFrom)
				}
			} else if !tc.wantClear && has && v != tc.from {
				// Kept means kept as it was: the event omits it or writes the
				// remembered value again, never another status.
				t.Fatalf("duplicate_from in the event: %q, want it omitted or %q", v, tc.from)
			}
		})
	}
}

// digest records k as digested at at, as the digest stage does.
func digest(t *testing.T, l ledger.Ledger, k posting.Key, at time.Time) {
	t.Helper()
	if err := l.Append(ctx, ledger.Event{V: ledger.SchemaVersion, At: at, Key: k, Status: posting.Digested, Reason: "digested"}); err != nil {
		t.Fatal(err)
	}
}

// A digested job-board posting whose only Duplicate-grade match is not yet
// digested waits: not demoted (triage or an exclusion could still drop that
// survivor, which would hide a posting the owner has seen), annotated as its
// candidate, counted, and stable across reruns. Once the survivor is digested
// the next run folds it. An open subject against the same survivor is
// demoted as before.
func TestNearDupDigestedJobBoardCopyWaitsForAnUndigestedSurvivor(t *testing.T) {
	jd := words("duty", 100)
	l := openLedger(t)
	copyK := ndPut(t, l, boardKey(t, "dc", "1"), "Acme", "Engineer", "Remote", jd, t0, posting.Digested)
	own := ndPut(t, l, boardKey(t, "gh", "1"), "Acme", "Engineer", "Remote", jd, t1, posting.Live)
	calls := 0
	opt := NearDupOptions{WorkedOn: func(posting.Key, posting.Key) bool { calls++; return false }}
	rep := annotate(t, l, t1, opt)
	if rep.Duplicates != 0 || rep.DigestedBoardWaiting != 1 || rep.DigestedBoardKept != 0 || rep.Candidates != 1 || calls != 0 {
		t.Fatalf("report %+v, WorkedOn calls %d", rep, calls)
	}
	r := wantStatus(t, l, copyK, posting.Digested)
	if r.Annotations[AnnDupCandidateOf] != string(own) || r.Annotations[AnnDupScore] != "1.00" {
		t.Fatalf("a waiting posting is its survivor's candidate: %v", r.Annotations)
	}
	after := l.All()
	for i := range 2 {
		if again := annotate(t, l, t1.Add(time.Duration(i+1)*time.Hour), opt); again.Written != 0 || again.DigestedBoardWaiting != 1 || !reflect.DeepEqual(l.All(), after) {
			t.Fatalf("rerun %d while the survivor is undigested: %+v", i, again)
		}
	}
	for _, st := range []posting.Status{posting.Triaged, posting.Scored} {
		if err := l.Append(ctx, ledger.Event{V: ledger.SchemaVersion, At: t1, Key: own, Status: st, Reason: "test"}); err != nil {
			t.Fatal(err)
		}
		if again := annotate(t, l, t1.Add(3*time.Hour), opt); again.Duplicates != 0 || again.DigestedBoardWaiting != 1 {
			t.Fatalf("survivor %s: %+v", st, again)
		}
	}
	digest(t, l, own, t1.Add(4*time.Hour))
	rep = annotate(t, l, t1.Add(5*time.Hour), opt)
	if rep.DigestedBoardDuplicates != 1 || rep.DigestedBoardWaiting != 0 || calls != 1 {
		t.Fatalf("survivor digested: %+v, WorkedOn calls %d", rep, calls)
	}
	wantDuplicate(t, l, copyK, own)
	if r := rec(t, l, copyK); r.Annotations[AnnDupCandidateOf] != "" || r.Annotations[DuplicateFromKey] != string(posting.Digested) {
		t.Fatalf("annotations %v", r.Annotations)
	}
}

// With two employer postings it repeats, one shown and one not, a digested
// job-board posting folds onto the shown one, whichever ranks first.
func TestNearDupDigestedJobBoardCopyFoldsOntoTheShownSurvivor(t *testing.T) {
	jd := words("duty", 100)
	l := openLedger(t)
	unshown := ndPut(t, l, boardKey(t, "gh", "1"), "Acme", "Engineer", "Remote", jd, t0, posting.Live)
	shown := ndPut(t, l, boardKey(t, "gh", "2"), "Acme", "Engineer", "Remote", jd, t0.Add(time.Minute), posting.Digested)
	copyK := ndPut(t, l, boardKey(t, "dc", "1"), "Acme", "Engineer", "Remote", jd, t1, posting.Digested)
	rep := annotate(t, l, t1, NearDupOptions{})
	if rep.DigestedBoardDuplicates != 1 || rep.DigestedBoardWaiting != 0 {
		t.Fatalf("report %+v", rep)
	}
	wantDuplicate(t, l, copyK, shown)
	// The shown employer posting itself is never a subject; the earlier open
	// one is not judged against it (it ranks first).
	wantStatus(t, l, unshown, posting.Live)
	wantStatus(t, l, shown, posting.Digested)
}

// The owner's work and marks are asked about a would-be duplicate only: a
// digested job-board posting with no match, a candidate, a sibling, or one
// waiting for an undigested survivor is not looked up, nor an open posting
// with no Duplicate-grade match. WorkedOn gets the copy and the survivor it
// would fold onto, for a strict fold and for a widened one (a related name
// at a place written another way).
func TestNearDupAsksWorkedOnOnlyForWouldBeDuplicates(t *testing.T) {
	jd := words("duty", 100)
	l := openLedger(t)
	own := ndPut(t, l, boardKey(t, "gh", "1"), "Acme", "Engineer", "Seattle, WA", jd, t0, posting.Digested)
	dup := ndPut(t, l, boardKey(t, "dc", "1"), "Acme", "Engineer", "Seattle, WA", jd, t1, posting.Digested)
	ndPut(t, l, boardKey(t, "dc", "2"), "Acme", "Engineer", "Seattle, WA", shares(80, 100), t1, posting.Digested) // a candidate
	ndPut(t, l, boardKey(t, "dc", "3"), "Globex", "Designer", "Remote", words("task", 100), t1, posting.Digested) // nothing
	ndPut(t, l, boardKey(t, "dc", "4"), "Acme", "Engineer", "Austin, TX", jd, t1, posting.Digested)               // a sibling
	ndPut(t, l, boardKey(t, "gh", "9"), "Initech", "Analyst", "Remote", words("item", 100), t1, posting.Live)     // open, no match
	other := ndPut(t, l, boardKey(t, "gh", "2"), "Globex", "Analyst", "Denver, CO", words("item", 100), t0, posting.Digested)
	widened := ndPut(t, l, boardKey(t, "dc", "5"), "Globex Systems", "Analyst", "Denver, Colorado, USA", words("item", 100), t1, posting.Digested)
	worked, marked := map[[2]posting.Key]int{}, map[posting.Key]int{}
	rep := annotate(t, l, t1, NearDupOptions{
		WorkedOn:  func(c, s posting.Key) bool { worked[[2]posting.Key{c, s}]++; return false },
		Protected: func(k posting.Key) bool { marked[k]++; return false },
	})
	if rep.DigestedBoardDuplicates != 2 || rep.CompanyWidened != 1 || rep.Candidates != 1 || rep.Siblings != 1 {
		t.Fatalf("report %+v", rep)
	}
	wantWorked := map[[2]posting.Key]int{{dup, own}: 1, {widened, other}: 1}
	if !reflect.DeepEqual(worked, wantWorked) || !reflect.DeepEqual(marked, map[posting.Key]int{dup: 1, widened: 1}) {
		t.Fatalf("WorkedOn asked %v, Protected asked %v; want %v", worked, marked, wantWorked)
	}
	wantDuplicate(t, l, dup, own)
	wantDuplicate(t, l, widened, other)
}

// decideOrder: the open subjects newest first seen first, then the digested
// job-board subjects newest first, then the digested employer subjects newest
// first; a tie on first seen goes to the larger key, and a repeated key with
// the same first seen to the later index. A posting that is not a subject is
// left out.
func TestDecideOrder(t *testing.T) {
	r := func(k string, at time.Time, s subjKind) *dupRec {
		return &dupRec{rec: ledger.Record{Key: posting.Key(k), FirstSeen: at}, subj: s}
	}
	recs := []*dupRec{
		r("gh:acme:1", t0, notSubject),                             // 0
		r("gh:acme:2", t0, subjOpen),                               // 1
		r("gh:acme:3", t1, subjOpen),                               // 2
		r("dc:dice:1", t0, subjDigestedBoard),                      // 3
		r("gh:acme:4", t1, subjOpen),                               // 4: ties 2 on first seen, larger key
		r("dc:dice:2", t1, subjDigestedBoard),                      // 5
		r("dc:dice:2", t1, subjDigestedBoard),                      // 6: a repeated key
		r("gh:acme:5", t0.Add(time.Minute), subjDigestedEmployer),  // 7
		r("dc:dice:0", t0.Add(-time.Minute), subjDigestedBoard),    // 8
		r("gh:acme:6", t1, subjDigestedEmployer),                   // 9
		r("gh:acme:0", t0.Add(-time.Minute), subjDigestedEmployer), // 10
	}
	if got, want := decideOrder(recs), []int{4, 2, 1, 6, 5, 3, 8, 9, 7, 10}; !reflect.DeepEqual(got, want) {
		t.Fatalf("order %v, want %v", got, want)
	}
	if got := decideOrder(nil); len(got) != 0 {
		t.Fatalf("empty: %v", got)
	}
	if got := decideOrder([]*dupRec{r("gh:acme:1", t0, notSubject)}); len(got) != 0 {
		t.Fatalf("no subjects: %v", got)
	}
}

// A deadline that runs out during the run (not one spent before it) after
// the open subjects are decided leaves the digested job-board ones
// undecided: Partial, the open ones written, the digested ones untouched. A
// later full run completes them.
func TestNearDupRealDeadlineCutsBeforeTheDigestedSubjects(t *testing.T) {
	jd := words("duty", 100)
	l := openLedger(t)
	own := ndPut(t, l, boardKey(t, "gh", "1"), "Acme", "Engineer", "Remote", jd, t0, posting.Digested)
	shown := ndPut(t, l, boardKey(t, "dc", "1"), "Acme", "Engineer", "Remote", jd, t0.Add(time.Minute), posting.Digested)
	older := ndPut(t, l, boardKey(t, "gh", "2"), "Acme", "Engineer", "Remote", jd, t1, posting.Live)
	newest := ndPut(t, l, boardKey(t, "gh", "3"), "Acme", "Engineer", "Remote", jd, t1.Add(time.Minute), posting.Live)
	const deadline = 200 * time.Millisecond
	// The marks are read for each open would-be duplicate after it is decided.
	// The last open one (the older) holds the phase past the deadline, so the
	// digested subject, decided after it, finds the deadline spent.
	protected := func(k posting.Key) bool {
		if k == older {
			time.Sleep(deadline + 100*time.Millisecond)
		}
		return false
	}
	rep, err := AnnotateNearDuplicates(ctx, l, t1, NearDupOptions{Deadline: deadline, Protected: protected})
	if err != nil || !rep.Partial || rep.Examined != 3 || rep.Duplicates != 2 || rep.DigestedBoardDuplicates != 0 || rep.Written != 2 {
		t.Fatalf("cut run: %+v %v", rep, err)
	}
	wantDuplicate(t, l, newest, own)
	wantDuplicate(t, l, older, own)
	wantStatus(t, l, shown, posting.Digested)
	wantNoDupAnnotations(t, l, shown)
	rep = annotate(t, l, t1, NearDupOptions{})
	if rep.Partial || rep.DigestedBoardDuplicates != 1 {
		t.Fatalf("full run %+v", rep)
	}
	wantDuplicate(t, l, shown, own)
}

// The end-to-end case: a Dice copy the owner was shown is folded onto the
// employer's digested posting; triage then drops the employer posting; the
// Dice copy, listed again, comes back Digested (not Live: no second triage)
// with its readings, and the next run leaves it so.
func TestDigestedCopyComesBackWhenItsSurvivorIsDropped(t *testing.T) {
	jd := words("duty", 100)
	l := openLedger(t)
	cp := listedCopy(t, jd)
	reconcileOne(t, l, diceBoard, t0, cp)
	if err := l.Append(ctx, ledger.Event{V: ledger.SchemaVersion, At: t0, Key: cp.Key, Status: posting.Digested,
		Annotations: map[string]string{ledger.AnnTriagePrefix + "role": "match"}, Reason: "digested"}); err != nil {
		t.Fatal(err)
	}
	own := listedOwn(t, jd)
	reconcileOne(t, l, board, t1, own)
	digest(t, l, own.Key, t1)
	if rep := annotate(t, l, t1, NearDupOptions{}); rep.DigestedBoardDuplicates != 1 {
		t.Fatalf("report %+v", rep)
	}
	wantDuplicate(t, l, cp.Key, own.Key)
	if err := l.Append(ctx, ledger.Event{V: ledger.SchemaVersion, At: reviveDay(1), Key: own.Key, Status: posting.Dropped, Reason: "exclusion"}); err != nil {
		t.Fatal(err)
	}
	s := reconcileOne(t, l, diceBoard, reviveDay(2), cp)
	if s.Revived != 1 {
		t.Fatalf("%+v", s)
	}
	r := wantStatus(t, l, cp.Key, posting.Digested)
	if r.Annotations[ledger.AnnTriagePrefix+"role"] != "match" {
		t.Fatalf("lost its triage reading: %v", r.Annotations)
	}
	if _, ok := r.Annotations[DuplicateFromKey]; ok {
		t.Fatalf("%s survived the revive: %v", DuplicateFromKey, r.Annotations)
	}
	wantNoDupAnnotations(t, l, cp.Key)
	wantStatus(t, l, own.Key, posting.Dropped)
	if s := reconcileOne(t, l, diceBoard, reviveDay(3), cp); s.Revived != 0 {
		t.Fatalf("rerun %+v", s)
	}
	if rep := annotate(t, l, reviveDay(3), NearDupOptions{}); rep.Duplicates != 0 {
		t.Fatalf("a dropped posting is no survivor: %+v", rep)
	}
	wantStatus(t, l, cp.Key, posting.Digested)
}

// A record restored to the status it remembers is open again and stands for
// the role: as a record revived Live does, it makes the open twins it
// outranks its duplicates (markTwins).
func TestRevivedDigestedRecordDemotesTheTwinsItOutranks(t *testing.T) {
	l := openLedger(t)
	lv := lvJob(t, "a1", "Staff Engineer", "Remote", "")
	gh := ghJob(t, "1", "Staff Engineer", "Remote", "")
	seedDuplicate(t, l, lv, t0, map[string]string{DuplicateFromKey: string(posting.Digested)}) // first seen before gh
	reconcileOne(t, l, board, reviveDay(1), gh)
	wantLive(t, l, gh.Key)
	s := reconcileOne(t, l, lvBoard, reviveDay(2), lv)
	if s.Revived != 1 || s.Duplicate != 1 {
		t.Fatalf("%+v", s)
	}
	wantStatus(t, l, lv.Key, posting.Digested)
	wantDuplicate(t, l, gh.Key, lv.Key)
	if s := reconcileOne(t, l, lvBoard, reviveDay(3), lv); s.Revived != 0 || s.Duplicate != 0 {
		t.Fatalf("rerun %+v", s)
	}
}

// End-to-end retarget memory: a digested copy whose survivor dies and that
// retargets to a digested exact-identity twin retains its revival memory.
// With an unkept text edit, duplicate_from is downgraded to live so dropping
// the replacement twin revives the copy as Live for triage; with unchanged or
// kept text, duplicate_from stays digested and restores to Digested.
func TestRetargetedDigestedCopyMemoryAcrossReplacementDrop(t *testing.T) {
	jd := words("duty", 100)
	near := words("duty", 99) + "reworded"
	other := words("task", 100)
	for _, tc := range []struct {
		name           string
		retargetedDesc string
		wantFrom       string
		wantFinal      posting.Status
		wantKeepTriage bool
	}{
		{"unkept text edit downgrades memory to live", other, string(posting.Live), posting.Live, false},
		{"unchanged text keeps digested memory", jd, string(posting.Digested), posting.Digested, true},
		{"kept text edit keeps digested memory", near, string(posting.Digested), posting.Digested, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			l := openLedger(t)
			gh1 := ghJob(t, "1", "Staff Engineer", "Remote", "")
			gh2 := ghJob(t, "2", "Staff Engineer", "Remote", "")
			lv := lvJob(t, "a1", "Staff Engineer", "Remote", "")
			gh1.Description, gh2.Description, lv.Description = jd, jd, jd

			// gh1 and gh2 are listed first (so gh2 outranks lv at t0); lv is
			// seeded as a previously digested duplicate of gh1.
			reconcileOne(t, l, board, t0, gh1, gh2)
			if err := l.Append(ctx, ledger.Event{V: ledger.SchemaVersion, At: reviveDay(1), Key: lv.Key, Status: posting.Duplicate, Posting: &lv,
				Annotations: map[string]string{
					DescHashKey:                     lv.DescriptionHash(),
					DuplicateOfKey:                  string(gh1.Key),
					DuplicateFromKey:                string(posting.Digested),
					ledger.AnnTriagePrefix + "role": "match",
				}, Reason: "folded digested copy"}); err != nil {
				t.Fatal(err)
			}

			// gh1 dies while gh2 remains Live (undigested).
			for i := 2; i <= MissesToDead+1; i++ {
				reconcileOne(t, l, board, reviveDay(i), gh2)
			}
			wantStatus(t, l, gh1.Key, posting.Dead)
			wantStatus(t, l, gh2.Key, posting.Live)
			// A shown copy retargets only onto a Digested twin (PR #157's
			// guard), so gh2 is digested before lv is listed again.
			if err := l.Append(ctx, ledger.Event{V: ledger.SchemaVersion, At: reviveDay(MissesToDead + 1), Key: gh2.Key, Status: posting.Digested, Reason: "digested"}); err != nil {
				t.Fatal(err)
			}

			// lv is listed with tc.retargetedDesc and retargets to gh2.
			retargeted := lv
			retargeted.Description = tc.retargetedDesc
			s := reconcileOne(t, l, lvBoard, reviveDay(MissesToDead+2), retargeted)
			if s.Revived != 1 {
				t.Fatalf("retarget summary %+v", s)
			}
			wantDuplicate(t, l, lv.Key, gh2.Key)
			mid := rec(t, l, lv.Key)
			if mid.Annotations[DuplicateFromKey] != tc.wantFrom {
				t.Fatalf("duplicate_from after retarget = %q, want %q (ann=%v)", mid.Annotations[DuplicateFromKey], tc.wantFrom, mid.Annotations)
			}
			if hasTriage := mid.Annotations[ledger.AnnTriagePrefix+"role"] == "match"; hasTriage != tc.wantKeepTriage {
				t.Fatalf("triage kept=%v, want %v (ann=%v)", hasTriage, tc.wantKeepTriage, mid.Annotations)
			}

			// Replacement twin gh2 is later dropped by triage/exclusions.
			if err := l.Append(ctx, ledger.Event{V: ledger.SchemaVersion, At: reviveDay(MissesToDead + 3), Key: gh2.Key, Status: posting.Dropped, Reason: "triage drop"}); err != nil {
				t.Fatal(err)
			}

			// lv is listed again and revives to wantFinal with duplicate_from cleared.
			s = reconcileOne(t, l, lvBoard, reviveDay(MissesToDead+4), retargeted)
			if s.Revived != 1 {
				t.Fatalf("revive after drop summary %+v", s)
			}
			final := wantStatus(t, l, lv.Key, tc.wantFinal)
			if _, ok := final.Annotations[DuplicateFromKey]; ok {
				t.Fatalf("%s survived final revive: %v", DuplicateFromKey, final.Annotations)
			}
			if _, ok := final.Annotations[DuplicateOfKey]; ok {
				t.Fatalf("%s survived final revive: %v", DuplicateOfKey, final.Annotations)
			}
		})
	}
}
