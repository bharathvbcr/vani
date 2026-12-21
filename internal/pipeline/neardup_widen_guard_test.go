package pipeline

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/bharathvbcr/Vani/internal/ledger"
	"github.com/bharathvbcr/Vani/internal/posting"
	"github.com/bharathvbcr/Vani/internal/textsim"
)

// Inputs a review of the job-board widenings found the stage mishandled: a
// short or boilerplate text inside another job's, an area named in another
// state, a title that is naturally as long as a cut, a capped cut-title
// lookup, names that relate to everything, and a survivor chosen on weaker
// evidence.

// Containment is guarded per direction. The employer's window inside the
// board's text needs NearDupContainMinWords words and NearDupContainMinShingles
// distinct shingles and no size ratio (the board copy is the posting plus a
// wrapper); the board's window inside the employer's text also needs a board
// text of NearDupContainMinRatio of the employer's (a short excerpt is the
// reused opening of a posting).
func TestNearDupContainmentGuardsByDirection(t *testing.T) {
	boiler := words("boiler", 40)
	repWord := strings.Repeat("apply ", NearDupContainMinWords+20)
	repPhrase := strings.Repeat("alpha beta gamma delta epsilon zeta ", 25)
	for _, tc := range []struct {
		name, own, copyText string
		wantFold            bool
	}{
		{"employer boilerplate inside a board text about another job", boiler, boiler + words("other", 300), false},
		{"board excerpt inside an employer text about another job", words("other", 300) + boiler, boiler, false},
		{"wrapper-prefixed copy, ratio 0.7", words("duty", 300), words("wrapper", 130) + words("duty", 300), true},
		{"130-word board excerpt of a 900-word employer text", words("duty", 900), words("duty", 130), false},
		{"300-word employer text inside a 1,000-word board copy", words("duty", 300), words("wrapper", 700) + words("duty", 300), true},
		{"repeated single word in employer text inside board text", repWord, words("other", 200) + repWord, false},
		{"repeated single word in board text inside employer text", words("other", 150) + repWord, repWord, false},
		{"repeated short phrase in employer text inside board text", repPhrase, words("other", 200) + repPhrase, false},
		{"repeated short phrase in board text inside employer text", words("other", 150) + repPhrase, repPhrase, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			l := openLedger(t)
			own := ndPut(t, l, boardKey(t, "gh", "1"), "Acme", "Engineer", "Austin, TX", tc.own, t0, posting.Digested)
			copyK := ndPut(t, l, boardKey(t, "dc", "1"), "Acme", "Engineer", "Austin, TX", tc.copyText, t1, posting.Digested)
			rep := annotate(t, l, t1, NearDupOptions{})
			if !tc.wantFold {
				if rep.Duplicates != 0 || rep.TextWidened != 0 {
					t.Fatalf("report %+v", rep)
				}
				r := wantStatus(t, l, copyK, posting.Digested)
				if r.Annotations[AnnDupContainment] != "" {
					t.Fatalf("annotations %v", r.Annotations)
				}
				return
			}
			wantDuplicate(t, l, copyK, own)
			r := rec(t, l, copyK)
			if r.Annotations[AnnDupWidened] != "text" || r.Annotations[AnnDupContainment] != "1.00" {
				t.Fatalf("annotations %v", r.Annotations)
			}
		})
	}
}

// A Himalayas title as long as a cut is read as one only when it is the
// employer's title cut there, and only when no employer posting of the
// company, open or closed, has its role title.
func TestNearDupCutTitleIsTheCut(t *testing.T) {
	jd := words("duty", 100)
	engI := "Widget Platform Team, Rendering and Pipeline Tuning Groups - Software Engineer I"
	lead := "Gizmo Compiler Toolchain, Kernel Fusion and Graph Lowering Teams - Staff Leader"
	if n, m := utf8.RuneCountInString(engI), utf8.RuneCountInString(lead); n != 80 || m != 79 {
		t.Fatalf("titles of %d and %d runes", n, m)
	}
	for _, tc := range []struct {
		name     string
		employer []struct {
			title string
			loc   string
			st    posting.Status
		}
		board string
	}{
		{"Engineer I against Engineer II, Engineer I posted elsewhere", []struct {
			title string
			loc   string
			st    posting.Status
		}{{engI + "I", "Santa Clara, CA", posting.Digested}, {engI, "Denver, CO", posting.Digested}}, engI},
		{"Engineer I against Engineer II, Engineer I closed", []struct {
			title string
			loc   string
			st    posting.Status
		}{{engI + "I", "Santa Clara, CA", posting.Digested}, {engI, "Santa Clara, CA", posting.Dead}}, engI},
		{"a 79-rune title that is a prefix but not the cut", []struct {
			title string
			loc   string
			st    posting.Status
		}{{lead + ", Group A", "Santa Clara, CA", posting.Digested}}, lead},
	} {
		t.Run(tc.name, func(t *testing.T) {
			l := openLedger(t)
			for i, e := range tc.employer {
				ndPut(t, l, boardKey(t, "gh", fmt.Sprint(i+1)), "Acme", e.title, e.loc, jd, t0.Add(time.Duration(i)*time.Minute), e.st)
			}
			copyK := ndPut(t, l, boardKey(t, "hm", "1"), "Acme", tc.board, "Santa Clara, CA", jd, t1, posting.Digested)
			rep := annotate(t, l, t1, NearDupOptions{})
			if rep.Duplicates != 0 || rep.TitleWidened != 0 {
				t.Fatalf("report %+v", rep)
			}
			wantStatus(t, l, copyK, posting.Digested)
		})
	}
}

// A cut-title fold needs every employer posting the cut title could be in
// view: with more title matches than NearDupMaxCandidates it is not made,
// even when the one it passes against is among those scored.
func TestNearDupCutTitleNotFoldedWhenCapped(t *testing.T) {
	jd := words("duty", 100)
	full := "Widget System Software Engineer, Rendering and Pipeline Tuning - Campus Graduate 2027"
	cut := cutTitle(t, full, 80)
	l := openLedger(t)
	own := ndPut(t, l, boardKey(t, "gh", "0"), "Acme", full, "Santa Clara, CA", jd, t0, posting.Digested)
	for i := range NearDupMaxCandidates + 1 {
		ndPut(t, l, boardKey(t, "gh", fmt.Sprint(i+1)), "Acme", fmt.Sprintf("%s extra%d", full, i), "Santa Clara, CA",
			words(fmt.Sprintf("other%dw", i), 100), t0.Add(time.Duration(i+1)*time.Second), posting.Digested)
	}
	copyK := ndPut(t, l, boardKey(t, "hm", "1"), "Acme", cut, "Santa Clara, CA", jd, t1, posting.Digested)
	rep := annotate(t, l, t1, NearDupOptions{})
	if rep.CandidatesCapped != 1 || rep.Duplicates != 0 || rep.TitleWidened != 0 {
		t.Fatalf("report %+v", rep)
	}
	wantStatus(t, l, copyK, posting.Digested)
	// Without the decoys it folds: the cap, not the pair, kept it apart.
	l2 := openLedger(t)
	own2 := ndPut(t, l2, own, "Acme", full, "Santa Clara, CA", jd, t0, posting.Digested)
	copy2 := ndPut(t, l2, copyK, "Acme", cut, "Santa Clara, CA", jd, t1, posting.Digested)
	annotate(t, l2, t1, NearDupOptions{})
	wantDuplicate(t, l2, copy2, own2)
}

// A cut title folds only when no same-role pass could have been missed: a
// related-company lookup that was capped or skipped may have left out an
// employer posting with the copy's own role, so the copy stays as it is.
func TestNearDupCutTitleNotFoldedWhenRelatedLookupCut(t *testing.T) {
	jd := words("duty", 100)
	full := "Widget System Software Engineer, Rendering and Pipeline Tuning - Campus Graduate 2027"
	cut := cutTitle(t, full, 80)
	for _, tc := range []struct {
		name  string
		names func(i int) string // the related employers' names
		n     int
		want  func(NearDupReport) bool
	}{
		{"related capped", func(int) string { return "Acme Labs" }, NearDupMaxCandidates + 1,
			func(r NearDupReport) bool { return r.RelatedCapped == 1 }},
		{"related skipped", func(i int) string { return fmt.Sprintf("Acme Unit%d", i) }, NearDupRelatedMaxNames + 1,
			func(r NearDupReport) bool { return r.RelatedSkipped == 1 }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			l := openLedger(t)
			ndPut(t, l, boardKey(t, "gh", "0"), "Acme", full, "Santa Clara, CA", jd, t0, posting.Digested)
			for i := range tc.n {
				ndPut(t, l, boardKey(t, "gh", fmt.Sprint(i+100)), tc.names(i), cut, "Santa Clara, CA",
					words(fmt.Sprintf("other%dw", i), 100), t0.Add(time.Duration(i+1)*time.Second), posting.Digested)
			}
			copyK := ndPut(t, l, boardKey(t, "hm", "1"), "Acme", cut, "Santa Clara, CA", jd, t1, posting.Digested)
			rep := annotate(t, l, t1, NearDupOptions{})
			if !tc.want(rep) || rep.Duplicates != 0 || rep.TitleWidened != 0 {
				t.Fatalf("report %+v", rep)
			}
			wantStatus(t, l, copyK, posting.Digested)
		})
	}
}

// The reviewer's fan-out: many employers and many newer job-board postings
// whose names share only a generic first word. Every agency name was related
// to every employer, so each compared NearDupMaxCandidates texts, the stage
// ran out of time on them every run, and the older strict copies behind them
// were never reached. The guard leaves the generic word out, so the run ends
// in time and the strict copies fold as before. The stall is asserted on the
// pairs scored, which the host's speed cannot change; the deadline only bounds
// a run that regresses.
func TestNearDupGenericNamesDoNotStallTheStage(t *testing.T) {
	var recs []ledger.Record
	put := func(k posting.Key, co, desc string, at time.Time) {
		recs = append(recs, ledger.Record{Key: k, Status: posting.Digested, FirstSeen: at,
			Posting: posting.Posting{Key: k, ATS: k.ATS(), Company: co, Title: "Engineer", Location: "Austin, TX", Description: desc}})
	}
	text := func(p string, i int) string { return words(fmt.Sprintf("%s%dw", p, i), 100) }
	for i := range 200 {
		put(boardKey(t, "gh", fmt.Sprint(i)), fmt.Sprintf("The Emp%d", i), text("e", i), t0.Add(time.Duration(i)*time.Second))
	}
	var strict []posting.Key
	for i := range 10 {
		k := boardKey(t, "dc", fmt.Sprintf("old%d", i))
		strict = append(strict, k)
		put(k, fmt.Sprintf("The Emp%d", i), text("e", i), t1.Add(time.Duration(i)*time.Second))
	}
	for i := range 3000 {
		put(boardKey(t, "dc", fmt.Sprintf("new%d", i)), fmt.Sprintf("The Agency%d", i), text("a", i), t1.Add(time.Hour+time.Duration(i)*time.Second))
	}
	l := &eventLedger{recs: recs}
	rep, err := AnnotateNearDuplicates(context.Background(), l, t1.Add(2*time.Hour), NearDupOptions{Deadline: 30 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	folded := map[posting.Key]bool{}
	for _, e := range l.evs {
		if e.Status == posting.Duplicate {
			folded[e.Key] = true
		}
	}
	for _, k := range strict {
		if !folded[k] {
			t.Errorf("strict copy %s not folded", k)
		}
	}
	if rep.Partial || rep.Duplicates != len(strict) {
		t.Fatalf("report %+v", rep)
	}
	// The fan-out is counted, not timed: without the guard every agency
	// scores NearDupMaxCandidates employer texts (150,510 pairs here), with it
	// only the strict copies score one each, and every agency's related
	// lookup is cut. A wall-clock bound alone could not tell the two apart on
	// a saturated host, where the guarded run (about 0.05 s idle) has taken
	// 1-1.6 s and run out of a 500 ms deadline.
	if rep.Compared != len(strict) || rep.RelatedSkipped < 3000 {
		t.Fatalf("compared %d pairs (want %d), related lookups cut %d (want >= 3000): report %+v",
			rep.Compared, len(strict), rep.RelatedSkipped, rep)
	}
}

// A kept or waiting copy that matched only by containment is a candidate
// whose annotation carries the containment beside the window overlap, so the
// likeness shown for it is not the window's alone.
func TestNearDupNotedContainmentCandidate(t *testing.T) {
	jd := words("duty", 100)
	all := func(posting.Key, posting.Key) bool { return true }
	l := openLedger(t)
	own := ndPut(t, l, boardKey(t, "gh", "1"), "Acme", "Engineer", "Austin, TX", jd, t0, posting.Digested)
	copyK := ndPut(t, l, boardKey(t, "dc", "1"), "Acme", "Engineer", "Austin, TX", words("wrapper", 60)+jd, t1, posting.Digested)
	rep := annotate(t, l, t1, NearDupOptions{WorkedOn: all})
	if rep.DigestedBoardKept != 1 || rep.Duplicates != 0 {
		t.Fatalf("report %+v", rep)
	}
	r := wantStatus(t, l, copyK, posting.Digested)
	if r.Annotations[AnnDupCandidateOf] != string(own) || r.Annotations[AnnDupScore] != "0.62" || r.Annotations[AnnDupContainment] != "1.00" {
		t.Fatalf("annotations %v", r.Annotations)
	}
	rerunWritesNothing(t, l, NearDupOptions{WorkedOn: all})
}

// A digested copy with a strict twin not yet digested waits for it, even when
// a widened match (here a related company name) is digested: the widened
// survivor is the weaker evidence.
func TestNearDupStrictTwinWinsOverWidenedSurvivor(t *testing.T) {
	jd := words("duty", 100)
	l := openLedger(t)
	strict := ndPut(t, l, boardKey(t, "gh", "1"), "Acme", "Engineer", "Austin, TX", jd, t0, posting.Live)
	ndPut(t, l, boardKey(t, "gh", "2"), "Acme Systems", "Engineer", "Austin, TX", jd, t0.Add(time.Minute), posting.Digested)
	copyK := ndPut(t, l, boardKey(t, "dc", "1"), "Acme", "Engineer", "Austin, TX", jd, t1, posting.Digested)
	rep := annotate(t, l, t1, NearDupOptions{})
	if rep.DigestedBoardWaiting != 1 || rep.Duplicates != 0 {
		t.Fatalf("report %+v", rep)
	}
	r := wantStatus(t, l, copyK, posting.Digested)
	if r.Annotations[AnnDupCandidateOf] != string(strict) {
		t.Fatalf("annotations %v", r.Annotations)
	}
}

// boardFitMethod is the dup.method a fold with these widened gates carries.
func boardFitMethod(widened string) string {
	for _, g := range []string{"company", "text", "title"} {
		if strings.Contains(widened, g) {
			return DupMethodBoardFit
		}
	}
	return DupMethodShingleBoard
}

// The one-role check counts a same-role pass from any employer, a related
// name's included: "Engineer I" at a related employer name passes on its own
// role, so the same company's "Engineer II" is not read as its cut title
// (markCutTitles looks only at the copy's own company name).
func TestNearDupCutTitleYieldsToARelatedSameRolePass(t *testing.T) {
	jd := words("duty", 100)
	engI := "Widget Platform Team, Rendering and Pipeline Tuning Groups - Software Engineer I"
	l := openLedger(t)
	ndPut(t, l, boardKey(t, "gh", "1"), "Acme Robotics", engI+"I", "Santa Clara, CA", jd, t0, posting.Digested)
	related := ndPut(t, l, boardKey(t, "gh", "2"), "Acme", engI, "Santa Clara, CA", jd, t0.Add(time.Minute), posting.Digested)
	copyK := ndPut(t, l, boardKey(t, "hm", "1"), "Acme Robotics", engI, "Santa Clara, CA", jd, t1, posting.Digested)
	rep := annotate(t, l, t1, NearDupOptions{})
	if rep.Duplicates != 1 || rep.TitleWidened != 0 || rep.CompanyWidened != 1 {
		t.Fatalf("report %+v", rep)
	}
	wantDuplicate(t, l, copyK, related)
}

// A fold writes the widening annotations it has and clears those the record
// carries from before (a candidate's dup.containment, an earlier fold's
// dup.widened before a revive): the ledger keeps an annotation an event
// omits, and the job view reads dup.containment.
func TestNearDupFoldClearsStaleWidenAnnotations(t *testing.T) {
	jd := words("duty", 100)
	for k, v := range map[string]string{AnnDupContainment: "0.97", AnnDupWidened: "company,text"} {
		t.Run(k, func(t *testing.T) {
			l := openLedger(t)
			own := ndPut(t, l, boardKey(t, "gh", "1"), "Acme", "Engineer", "Austin, TX", jd, t0, posting.Digested)
			copyK := ndPut(t, l, boardKey(t, "dc", "1"), "Acme", "Engineer", "Austin, TX", jd, t1, posting.Digested)
			if err := l.Append(ctx, ledger.Event{V: ledger.SchemaVersion, At: t1, Key: copyK, Status: posting.Digested,
				Annotations: map[string]string{k: v}, Reason: "test"}); err != nil {
				t.Fatal(err)
			}
			annotate(t, l, t1.Add(time.Hour), NearDupOptions{})
			wantDuplicate(t, l, copyK, own)
			r := rec(t, l, copyK)
			if got, ok := r.Annotations[k]; ok && got != "" {
				t.Fatalf("%s = %q after a strict fold: %v", k, got, r.Annotations)
			}
			if r.Annotations[AnnDupMethod] != DupMethodShingle {
				t.Fatalf("annotations %v", r.Annotations)
			}
		})
	}
}

// A cut title under a related company folds only when every employer posting
// it passes against names one role: two different longer roles under a related
// company (or split across same and related companies) stay unfolded with no
// related-company candidate or sibling annotation.
func TestNearDupRelatedCutTitleMultiRoleAmbiguity(t *testing.T) {
	jd := words("duty", 100)
	full := "Widget System Software Engineer, Rendering and Pipeline Tuning - Campus Graduate 2027"
	other := "Widget System Software Engineer, Rendering and Pipeline Tuning - Campus Graduate 2026"
	cut := cutTitle(t, full, 80)
	for _, tc := range []struct {
		name     string
		co1, co2 string
	}{
		{"two longer roles under one related company", "Acme", "Acme"},
		{"one same-company role and one different related-company role", "Acme Systems", "Acme"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			l := openLedger(t)
			ndPut(t, l, boardKey(t, "gh", "1"), tc.co1, full, "Santa Clara, CA", jd, t0, posting.Digested)
			ndPut(t, l, boardKey(t, "gh", "2"), tc.co2, other, "Santa Clara, CA", jd, t0.Add(time.Minute), posting.Digested)
			copyK := ndPut(t, l, boardKey(t, "hm", "1"), "Acme Systems", cut, "Santa Clara, CA", jd, t1, posting.Digested)
			rep := annotate(t, l, t1, NearDupOptions{})
			if rep.Duplicates != 0 || rep.TitleWidened != 0 {
				t.Fatalf("report %+v", rep)
			}
			wantStatus(t, l, copyK, posting.Digested)
			if tc.co1 == "Acme" {
				wantNoDupAnnotations(t, l, copyK)
			}
		})
	}
}

// When a related employer lists both an exact 80-character title and a longer
// title, relatedMatches reads both without double-counting the company and the
// exact-role pass sets rolePass to block the cut-title fold regardless of rank.
func TestNearDupRelatedExactRoleBlocksRelatedCutTitle(t *testing.T) {
	jd := words("duty", 100)
	engI := "Widget Platform Team, Rendering and Pipeline Tuning Groups - Software Engineer I"
	for _, tc := range []struct {
		name      string
		longFirst bool
	}{
		{"longer title ranked first", true},
		{"exact title ranked first", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			l := openLedger(t)
			var exact posting.Key
			if tc.longFirst {
				ndPut(t, l, boardKey(t, "gh", "1"), "Acme", engI+"I", "Santa Clara, CA", jd, t0, posting.Digested)
				exact = ndPut(t, l, boardKey(t, "gh", "2"), "Acme", engI, "Santa Clara, CA", jd, t0.Add(time.Minute), posting.Digested)
			} else {
				exact = ndPut(t, l, boardKey(t, "gh", "1"), "Acme", engI, "Santa Clara, CA", jd, t0, posting.Digested)
				ndPut(t, l, boardKey(t, "gh", "2"), "Acme", engI+"I", "Santa Clara, CA", jd, t0.Add(time.Minute), posting.Digested)
			}
			copyK := ndPut(t, l, boardKey(t, "hm", "1"), "Acme Systems", engI, "Santa Clara, CA", jd, t1, posting.Digested)
			rep := annotate(t, l, t1, NearDupOptions{})
			wantWidened(t, l, copyK, exact, "company")
			if rep.Duplicates != 1 || rep.CompanyWidened != 1 || rep.TitleWidened != 0 {
				t.Fatalf("report %+v", rep)
			}
		})
	}
}

// Generic-name guards apply to related cut-title lookups too: a wide cut-title
// key or more than NearDupRelatedMaxNames distinct related employer names
// across exact-role and cut-title lookups skips the related match and blocks
// cut-title folding.
func TestNearDupRelatedCutTitleGenericNameGuard(t *testing.T) {
	jd := words("duty", 100)
	full := "Widget System Software Engineer, Rendering and Pipeline Tuning - Campus Graduate 2027"
	cut := cutTitle(t, full, 80)

	t.Run("wide cut-title key", func(t *testing.T) {
		l := openLedger(t)
		for i := range NearDupRelatedMaxNames + 1 {
			ndPut(t, l, boardKey(t, "gh", fmt.Sprint(i)), fmt.Sprintf("The Emp%d", i), full, "Santa Clara, CA", jd, t0.Add(time.Duration(i)*time.Second), posting.Digested)
		}
		copyK := ndPut(t, l, boardKey(t, "hm", "1"), "The Agency", cut, "Santa Clara, CA", jd, t1, posting.Digested)
		rep := annotate(t, l, t1, NearDupOptions{})
		if rep.RelatedSkipped != 1 || rep.Duplicates != 0 || rep.TitleWidened != 0 {
			t.Fatalf("report %+v", rep)
		}
		wantStatus(t, l, copyK, posting.Digested)
		wantNoDupAnnotations(t, l, copyK)
	})

	t.Run("NearDupRelatedMaxNames shared across exact and cut lookups", func(t *testing.T) {
		l := openLedger(t)
		ndPut(t, l, boardKey(t, "gh", "1"), "Acme", cut, "Santa Clara, CA", words("other1w", 100), t0, posting.Digested)
		ndPut(t, l, boardKey(t, "gh", "2"), "Beta", cut, "Santa Clara, CA", words("other2w", 100), t0.Add(time.Minute), posting.Digested)
		ndPut(t, l, boardKey(t, "gh", "3"), "Gamma", full, "Santa Clara, CA", jd, t0.Add(2*time.Minute), posting.Digested)
		copyK := ndPut(t, l, boardKey(t, "hm", "1"), "Acme Beta Gamma", cut, "Santa Clara, CA", jd, t1, posting.Digested)
		rep := annotate(t, l, t1, NearDupOptions{})
		if rep.RelatedSkipped != 1 || rep.Duplicates != 0 || rep.TitleWidened != 0 {
			t.Fatalf("report %+v", rep)
		}
		wantStatus(t, l, copyK, posting.Digested)
		wantNoDupAnnotations(t, l, copyK)
	})
}

// Agency location and body-share guards apply unconditionally even when the
// opening 4 KiB Jaccard reaches NearDupDuplicate (e.g. >= 0.95).
func TestNearDupAgencyGuardsApplyAtHighWindowScore(t *testing.T) {
	t.Run("divergent body past 4 KiB opening does not fold", func(t *testing.T) {
		sharedOpen := words("sharedopen", 350)
		if len(sharedOpen) <= textsim.DefaultMaxBytes {
			t.Fatalf("sharedOpen len %d must exceed DefaultMaxBytes %d", len(sharedOpen), textsim.DefaultMaxBytes)
		}
		empDesc := sharedOpen + words("empbody", 400)
		boardDesc := "intro note " + sharedOpen + words("boardbody", 400)
		score := textsim.Jaccard(
			textsim.Shingles(textsim.Words(empDesc, textsim.DefaultMaxBytes), NearDupShingleWords),
			textsim.Shingles(textsim.Words(boardDesc, textsim.DefaultMaxBytes), NearDupShingleWords),
		)
		if score < 0.95 {
			t.Fatalf("opening 4 KiB Jaccard = %.3f, want >= 0.95", score)
		}

		l := openLedger(t)
		ndPut(t, l, boardKey(t, "gh", "1"), "Acme", "Senior Software Engineer", "Austin, TX", empDesc, t0, posting.Digested)
		copyK := ndPut(t, l, boardKey(t, "dc", "1"), "Apex Staffing Partners", "Senior Software Engineer", "Austin, TX", boardDesc, t1, posting.Digested)
		rep := annotate(t, l, t1, NearDupOptions{})
		if rep.Duplicates != 0 || rep.AgencyFolds != 0 {
			t.Fatalf("divergent body past 4 KiB folded: %+v", rep)
		}
		wantStatus(t, l, copyK, posting.Digested)
		wantNoDupAnnotations(t, l, copyK)
	})

	t.Run("short body with empty bodyShingles does not fold", func(t *testing.T) {
		shortJD := words("shortduty", 60)
		l := openLedger(t)
		ndPut(t, l, boardKey(t, "gh", "1"), "Acme", "Senior Software Engineer", "Austin, TX", shortJD, t0, posting.Digested)
		copyK := ndPut(t, l, boardKey(t, "dc", "1"), "Apex Staffing Partners", "Senior Software Engineer", "Austin, TX", shortJD, t1, posting.Digested)
		rep := annotate(t, l, t1, NearDupOptions{})
		if rep.Duplicates != 0 || rep.AgencyFolds != 0 {
			t.Fatalf("short body with empty bodyShingles folded: %+v", rep)
		}
		wantStatus(t, l, copyK, posting.Digested)
		wantNoDupAnnotations(t, l, copyK)
	})

	t.Run("unnamed location does not fold even at 1.00 opening score", func(t *testing.T) {
		jd := words("duty", 150)
		for _, tc := range []struct {
			name, empLoc, boardLoc string
		}{
			{"unnamed board location", "Austin, TX", "Remote"},
			{"unnamed employer location", "Remote", "Austin, TX"},
			{"both unnamed locations", "Remote", "Remote"},
		} {
			t.Run(tc.name, func(t *testing.T) {
				l := openLedger(t)
				ndPut(t, l, boardKey(t, "gh", "1"), "Acme", "Senior Software Engineer", tc.empLoc, jd, t0, posting.Digested)
				copyK := ndPut(t, l, boardKey(t, "dc", "1"), "Apex Staffing Partners", "Senior Software Engineer", tc.boardLoc, jd, t1, posting.Digested)
				rep := annotate(t, l, t1, NearDupOptions{})
				if rep.Duplicates != 0 || rep.AgencyFolds != 0 {
					t.Fatalf("unnamed location (%s / %s) folded: %+v", tc.empLoc, tc.boardLoc, rep)
				}
				wantStatus(t, l, copyK, posting.Digested)
				wantNoDupAnnotations(t, l, copyK)
			})
		}
	})

	t.Run("650-word shared preamble with 160-word employer tail and 400-word board tail stays open", func(t *testing.T) {
		preamble := words("acmepreamble", 650)
		if len(preamble) <= textsim.DefaultMaxBytes {
			t.Fatalf("preamble len %d must exceed DefaultMaxBytes %d", len(preamble), textsim.DefaultMaxBytes)
		}
		empDesc := preamble + words("paymentstail", 160)
		boardDesc := preamble + words("searchtail", 400)

		l := openLedger(t)
		emp := ndPut(t, l, boardKey(t, "gh", "100"), "Acme", "Software Engineer", "Austin, TX", empDesc, t0, posting.Digested)
		board := ndPut(t, l, boardKey(t, "dc", "999"), "Insight Global", "Software Engineer", "Austin, TX", boardDesc, t1, posting.Digested)

		rep := annotate(t, l, t1, NearDupOptions{})
		if rep.Duplicates != 0 || rep.AgencyFolds != 0 || rep.Partial {
			t.Fatalf("650-word preamble + 160-word tail vs 400-word tail folded: %+v", rep)
		}
		wantStatus(t, l, emp, posting.Digested)
		wantStatus(t, l, board, posting.Digested)
		wantNoDupAnnotations(t, l, board)
		rerunWritesNothing(t, l, NearDupOptions{})
	})

	t.Run("650-word extreme preamble with 50-word employer tail and 400-word board tail stays open", func(t *testing.T) {
		preamble := words("acmepreamble", 650)
		if len(preamble) <= textsim.DefaultMaxBytes {
			t.Fatalf("preamble len %d must exceed DefaultMaxBytes %d", len(preamble), textsim.DefaultMaxBytes)
		}
		empDesc := preamble + words("paymentstail", 50)
		boardDesc := preamble + words("searchtail", 400)

		l := openLedger(t)
		emp := ndPut(t, l, boardKey(t, "gh", "101"), "Acme", "Software Engineer", "Austin, TX", empDesc, t0, posting.Digested)
		board := ndPut(t, l, boardKey(t, "dc", "1000"), "Insight Global", "Software Engineer", "Austin, TX", boardDesc, t1, posting.Digested)

		rep := annotate(t, l, t1, NearDupOptions{})
		if rep.Duplicates != 0 || rep.AgencyFolds != 0 || rep.Partial {
			t.Fatalf("extreme >90%% preamble with 50-word tail folded: %+v", rep)
		}
		wantStatus(t, l, emp, posting.Digested)
		wantStatus(t, l, board, posting.Digested)
		wantNoDupAnnotations(t, l, board)
		rerunWritesNothing(t, l, NearDupOptions{})
	})

	t.Run("wrapped agency true duplicate with 650-word preamble still folds", func(t *testing.T) {
		preamble := words("acmepreamble", 650)
		empDesc := preamble + words("paymentstail", 160)
		boardDesc := words("recruiterintro", 120) + empDesc + words("recruiterfooter", 80)

		l := openLedger(t)
		emp := ndPut(t, l, boardKey(t, "gh", "102"), "Acme", "Software Engineer", "Austin, TX", empDesc, t0, posting.Digested)
		board := ndPut(t, l, boardKey(t, "dc", "1001"), "Insight Global", "Software Engineer", "Austin, TX", boardDesc, t1, posting.Digested)

		rep := annotate(t, l, t1, NearDupOptions{})
		if rep.Duplicates != 1 || rep.AgencyFolds != 1 || rep.TextWidened != 1 || rep.Partial {
			t.Fatalf("wrapped agency true duplicate >4 KiB report %+v, want Duplicates=1 AgencyFolds=1 TextWidened=1", rep)
		}
		wantDuplicate(t, l, board, emp)
		rerunWritesNothing(t, l, NearDupOptions{})
	})

	t.Run("agencyBodyShareOK enforces tail and reverse guards only past DefaultMaxBytes", func(t *testing.T) {
		shortJD := words("shortduty", 150)
		if len(shortJD) > textsim.DefaultMaxBytes {
			t.Fatalf("shortJD len %d > DefaultMaxBytes", len(shortJD))
		}
		empShort := &dupRec{desc: shortJD}
		boardShort := &dupRec{desc: shortJD}
		if !agencyBodyShareOK(boardShort, empShort) {
			t.Fatal("identical short pair rejected by agencyBodyShareOK")
		}
		if empShort.fullDone || empShort.agencyTailDone || boardShort.bodyDone {
			t.Fatalf("short pair incurred extra long-text shingling: emp.fullDone=%v emp.agencyTailDone=%v board.bodyDone=%v",
				empShort.fullDone, empShort.agencyTailDone, boardShort.bodyDone)
		}

		// Long employer (>4 KiB) with 650-word shared preamble + 50-word Payments
		// tail vs board with 650-word shared preamble + 400-word Search tail:
		// fails reverse body-share guard.
		preamble := words("acmepreamble", 650)
		empExtreme := &dupRec{desc: preamble + words("paymentstail", 50)}
		boardDivergent := &dupRec{desc: preamble + words("searchtail", 400)}
		if agencyBodyShareOK(boardDivergent, empExtreme) {
			t.Fatal("extreme preamble with divergent board tail passed agencyBodyShareOK")
		}

		// Long employer (>4 KiB) with 650-word shared preamble + 250-word Payments
		// tail vs board with same preamble + 250-word Search tail: fails tail guard.
		empTailMismatch := &dupRec{desc: preamble + words("paymentstail", 250)}
		boardTailMismatch := &dupRec{desc: preamble + words("searchtail", 250)}
		if agencyBodyShareOK(boardTailMismatch, empTailMismatch) {
			t.Fatal("long employer with mismatched trailing half passed agencyBodyShareOK")
		}
	})
}
