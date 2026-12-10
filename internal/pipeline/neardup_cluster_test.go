package pipeline

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/bharathvbcr/Vani/internal/ledger"
	"github.com/bharathvbcr/Vani/internal/posting"
	"github.com/bharathvbcr/Vani/internal/sources"
)

func ndPutURL(t *testing.T, l ledger.Ledger, k posting.Key, company, title, loc, desc, rawURL, applyURL string, at time.Time, st posting.Status) posting.Key {
	t.Helper()
	p := posting.Posting{
		Key: k, ATS: k.ATS(), Company: company, Title: title,
		Location: loc, Description: desc, URL: rawURL, ApplyURL: applyURL,
	}
	if err := l.Append(ctx, ledger.Event{V: ledger.SchemaVersion, At: at, Key: k, Status: posting.Live, Posting: &p}); err != nil {
		t.Fatal(err)
	}
	if st != posting.Live {
		if err := l.Append(ctx, ledger.Event{V: ledger.SchemaVersion, At: at, Key: k, Status: st, Reason: "test"}); err != nil {
			t.Fatal(err)
		}
	}
	return k
}

// Same-run 3-posting chain (Board A, Board B, Employer): Board A shares a
// canonical URL with Employer (different title/wrapped text) and Board B
// matches Board A by text/related-company/place. Both boards must flatten
// directly onto Employer as the single flat root survivor.
func TestCrossBoardClusterFlattensSameRunThreePostingChain(t *testing.T) {
	jd := words("duty", 120)
	wrapped := words("wrapper", 70) + jd
	l := openLedger(t)

	emp := ndPutURL(t, l, boardKey(t, "gh", "1"), "Acme", "Platform Software Engineer", "Austin, TX",
		words("employer", 120),
		"https://acme.wd5.myworkdayjobs.com/careers/job/Austin/Engineer_JR1", "",
		t0.Add(2*time.Hour), posting.Digested)
	boardA := ndPutURL(t, l, boardKey(t, "hm", "1"), "Acme", "Software Engineer", "Austin, TX",
		jd,
		"https://himalayas.app/companies/acme/jobs/1",
		"http://acme.wd5.myworkdayjobs.com/en-US/careers/details/Engineer_JR1/apply/applyManually?utm_source=hm",
		t0, posting.Digested)
	boardB := ndPutURL(t, l, boardKey(t, "dc", "1"), "Acme Systems", "Software Engineer", "United States",
		wrapped,
		"https://www.dice.com/job-detail/abc", "",
		t0.Add(time.Hour), posting.Digested)

	rep := annotate(t, l, t1, NearDupOptions{})
	if rep.Duplicates != 2 || rep.DigestedBoardDuplicates != 2 {
		t.Fatalf("report %+v", rep)
	}
	wantDuplicate(t, l, boardA, emp)
	wantDuplicate(t, l, boardB, emp)
	wantStatus(t, l, emp, posting.Digested)
	wantNoDupAnnotations(t, l, emp)

	ra := rec(t, l, boardA)
	if ra.Annotations[AnnDupMethod] != DupMethodURL || ra.Annotations[DuplicateFromKey] != string(posting.Digested) {
		t.Fatalf("boardA annotations %v", ra.Annotations)
	}
	rb := rec(t, l, boardB)
	if rb.Annotations[AnnDupMethod] != DupMethodBoardFit ||
		!strings.Contains(rb.Annotations[AnnDupWidened], "company") ||
		!strings.Contains(rb.Annotations[AnnDupWidened], "text") ||
		rb.Annotations[AnnDupContainment] != "1.00" ||
		rb.Annotations[DuplicateFromKey] != string(posting.Digested) {
		t.Fatalf("boardB annotations %v", rb.Annotations)
	}
	rerunWritesNothing(t, l, NearDupOptions{})
}

// Cross-run 3-posting chain (docs/FOLLOWUPS.md chain revival gap):
// Run 1: Board A and Board B are open -> Board B folds onto Board A.
// Run 2: Employer arrives -> Board A folds onto Employer, and Board B is
// retargeted directly onto Employer (preserving its audit and revival
// annotations).
// Run 3: Middle board (Board A) closes -> Board B stays cleanly deduplicated
// against Employer.
// Run 4: Employer closes while Board B is still listed -> Board B revives as
// Digested without being stranded behind the closed middle board.
func TestCrossBoardChainFlattensAcrossRunsAndRevivesCleanly(t *testing.T) {
	jd := words("duty", 120)
	wrapped := words("wrapper", 70) + jd
	l := openLedger(t)

	hmBoard := sources.Board{ATS: posting.Himalayas, Token: "ml", Company: ""}
	dcBoard := sources.Board{ATS: posting.Dice, Token: "dice", Company: ""}

	pA := posting.Posting{
		Key: boardKey(t, "hm", "1"), ATS: posting.Himalayas, Company: "Acme",
		Title: "Engineer", Location: "Austin, TX", Description: jd,
		URL: "https://himalayas.app/companies/acme/jobs/eng",
	}
	pB := posting.Posting{
		Key: boardKey(t, "dc", "1"), ATS: posting.Dice, Company: "Acme Systems",
		Title: "Engineer", Location: "United States", Description: wrapped,
		URL: "https://www.dice.com/job-detail/eng",
	}
	pE := posting.Posting{
		Key: boardKey(t, "gh", "1"), ATS: posting.Greenhouse, Company: "Acme",
		Title: "Engineer", Location: "Austin, TX", Description: jd,
		URL: "https://boards.greenhouse.io/acme/jobs/4012345",
	}

	// Run 1: only the two job boards exist and are digested.
	reconcileOne(t, l, hmBoard, t0, pA)
	reconcileOne(t, l, dcBoard, t0.Add(time.Minute), pB)
	digest(t, l, pA.Key, t0)
	digest(t, l, pB.Key, t0.Add(time.Minute))

	rep1 := annotate(t, l, t0.Add(2*time.Minute), NearDupOptions{})
	if rep1.Duplicates != 1 {
		t.Fatalf("run 1 report %+v", rep1)
	}
	wantDuplicate(t, l, pB.Key, pA.Key)
	origB := rec(t, l, pB.Key)
	if origB.Annotations[AnnDupMethod] != DupMethodBoardFit ||
		origB.Annotations[AnnDupWidened] != "company,text" ||
		origB.Annotations[AnnDupContainment] != "1.00" ||
		origB.Annotations[DuplicateFromKey] != string(posting.Digested) {
		t.Fatalf("run 1 boardB annotations %v", origB.Annotations)
	}

	// Run 2: Employer arrives and is digested.
	reconcileOne(t, l, board, t1, pE)
	digest(t, l, pE.Key, t1)
	rep2 := annotate(t, l, t1, NearDupOptions{})
	if rep2.Duplicates != 1 {
		t.Fatalf("run 2 report %+v", rep2)
	}
	wantDuplicate(t, l, pA.Key, pE.Key)
	// Board B must now point directly to flat root survivor Employer, preserving
	// all prior audit and revival annotations.
	wantDuplicate(t, l, pB.Key, pE.Key)
	flatB := rec(t, l, pB.Key)
	for _, k := range []string{AnnDupMethod, AnnDupWidened, AnnDupContainment, AnnDupScore, DuplicateFromKey} {
		if flatB.Annotations[k] != origB.Annotations[k] {
			t.Fatalf("flattened boardB lost %s: got %q want %q", k, flatB.Annotations[k], origB.Annotations[k])
		}
	}
	rerunWritesNothing(t, l, NearDupOptions{})

	// Run 3: Middle board (Board A) is no longer listed; Employer and Board B
	// remain listed. Board B stays a Duplicate of Employer.
	for i := 1; i <= MissesToDead; i++ {
		day := reviveDay(i)
		reconcileOne(t, l, hmBoard, day)
		reconcileOne(t, l, board, day, pE)
		reconcileOne(t, l, dcBoard, day, pB)
	}
	wantDuplicate(t, l, pB.Key, pE.Key)

	// Run 4: Employer closes while Board B is still listed -> Board B revives
	// directly as Digested (never stranded on closed middle board A).
	for i := 1; i <= MissesToDead; i++ {
		day := reviveDay(MissesToDead + i)
		reconcileOne(t, l, board, day)
		reconcileOne(t, l, dcBoard, day, pB)
	}
	wantStatus(t, l, pE.Key, posting.Dead)
	rB := wantStatus(t, l, pB.Key, posting.Digested)
	wantNoDupAnnotations(t, l, pB.Key)
	if _, ok := rB.Annotations[DuplicateFromKey]; ok {
		t.Fatalf("revived boardB still carries %s: %v", DuplicateFromKey, rB.Annotations)
	}
}

// Canonical URL clustering resolves cross-board copies before stage-7 shingling
// (zero descriptions shingled) and respects ambiguous URLs (>1 employer),
// Protected, WorkedOn, and DigestedBoardWaiting guards.
func TestCrossBoardURLClusterSkipsShinglingAndHonorsGuards(t *testing.T) {
	jd := words("duty", 100)
	t.Run("folds without shingling", func(t *testing.T) {
		l := openLedger(t)
		emp := ndPutURL(t, l, boardKey(t, "gh", "1"), "Acme", "Senior Engineer", "Austin, TX", jd,
			"https://boards.greenhouse.io/acme/jobs/4012345", "", t0, posting.Digested)
		cp := ndPutURL(t, l, boardKey(t, "dc", "1"), "Acme", "Completely Different Title", "United States", jd,
			"https://www.dice.com/job-detail/1", "http://job-boards.greenhouse.io/acme/jobs/4012345?utm_source=dice",
			t1, posting.Digested)
		rep := annotate(t, l, t1, NearDupOptions{})
		if rep.Duplicates != 1 || rep.Shingled != 0 {
			t.Fatalf("expected URL fold with 0 shingled, got %+v", rep)
		}
		wantDuplicate(t, l, cp, emp)
		if got := rec(t, l, cp).Annotations[AnnDupMethod]; got != DupMethodURL {
			t.Fatalf("method %q, want %q", got, DupMethodURL)
		}
		rerunWritesNothing(t, l, NearDupOptions{})
	})

	t.Run("ambiguous URL claimed by two employers does not fold", func(t *testing.T) {
		const shared = "https://boards.greenhouse.io/acme/jobs/4012345"
		l := openLedger(t)
		ndPutURL(t, l, boardKey(t, "gh", "1"), "Acme", "Role One", "Austin, TX", words("alpha", 100), shared, "", t0, posting.Digested)
		ndPutURL(t, l, boardKey(t, "gh", "2"), "Acme", "Role Two", "Austin, TX", words("beta", 100), shared, "", t0.Add(time.Minute), posting.Digested)
		cp := ndPutURL(t, l, boardKey(t, "dc", "1"), "Acme", "Role Three", "Austin, TX", words("gamma", 100), "", shared, t1, posting.Digested)
		rep := annotate(t, l, t1, NearDupOptions{})
		if rep.Duplicates != 0 {
			t.Fatalf("ambiguous URL folded: %+v", rep)
		}
		wantStatus(t, l, cp, posting.Digested)
	})

	t.Run("protected and worked-on copies are not demoted", func(t *testing.T) {
		const url = "https://jobs.lever.co/acme/uuid-42"
		l := openLedger(t)
		ndPutURL(t, l, boardKey(t, "gh", "1"), "Acme", "Role", "Austin, TX", jd, url, "", t0, posting.Digested)
		cp1 := ndPutURL(t, l, boardKey(t, "dc", "1"), "Acme", "Other", "Austin, TX", jd, "", url+"/apply", t1, posting.Digested)
		cp2 := ndPutURL(t, l, boardKey(t, "hm", "1"), "Acme", "Another", "Austin, TX", jd, "", url+"/apply", t1.Add(time.Minute), posting.Digested)
		rep := annotate(t, l, t1, NearDupOptions{
			Protected: func(k posting.Key) bool { return k == cp1 },
			WorkedOn:  func(cp, _ posting.Key) bool { return cp == cp2 },
		})
		if rep.Duplicates != 0 || rep.DigestedBoardKept != 2 {
			t.Fatalf("report %+v", rep)
		}
		wantStatus(t, l, cp1, posting.Digested)
		wantStatus(t, l, cp2, posting.Digested)
	})

	t.Run("digested board copy waits for undigested URL survivor", func(t *testing.T) {
		const url = "https://jobs.ashbyhq.com/acme/uuid-99"
		l := openLedger(t)
		ndPutURL(t, l, boardKey(t, "gh", "1"), "Acme", "Role", "Austin, TX", jd, url, "", t0, posting.Live)
		cp := ndPutURL(t, l, boardKey(t, "dc", "1"), "Acme", "Other", "Austin, TX", jd, "", url+"/application", t1, posting.Digested)
		rep := annotate(t, l, t1, NearDupOptions{})
		if rep.Duplicates != 0 || rep.DigestedBoardWaiting != 1 {
			t.Fatalf("report %+v", rep)
		}
		wantStatus(t, l, cp, posting.Digested)
	})
}

// Adversarial tests: zero false cluster merges across different employers
// (including transitive company drift), conflicting cities/states/countries
// (including transitive place drift through a country-only bridge), generic
// company names, or short boilerplate excerpts in either direction.
func TestCrossBoardClusterAdversarialNoFalseMerges(t *testing.T) {
	jd := words("duty", 120)

	t.Run("transitive place conflict blocked through country bridge", func(t *testing.T) {
		l := openLedger(t)
		emp := ndPut(t, l, boardKey(t, "gh", "1"), "Acme", "Engineer", "Austin, TX", jd, t0, posting.Digested)
		bridge := ndPut(t, l, boardKey(t, "hm", "1"), "Acme", "Engineer", "United States", jd, t0.Add(time.Minute), posting.Digested)
		otherCity := ndPut(t, l, boardKey(t, "dc", "1"), "Acme", "Engineer", "Seattle, WA", jd, t1, posting.Digested)
		rep := annotate(t, l, t1, NearDupOptions{})
		if rep.Duplicates != 1 {
			t.Fatalf("expected only bridge to fold, got %+v", rep)
		}
		wantDuplicate(t, l, bridge, emp)
		wantStatus(t, l, otherCity, posting.Digested)
	})

	t.Run("transitive company drift blocked across unrelated employers", func(t *testing.T) {
		l := openLedger(t)
		emp := ndPut(t, l, boardKey(t, "gh", "1"), "Acme", "Engineer", "Austin, TX", jd, t0, posting.Digested)
		bridge := ndPut(t, l, boardKey(t, "hm", "1"), "Acme Labs", "Engineer", "Austin, TX", jd, t0.Add(time.Minute), posting.Digested)
		otherCo := ndPut(t, l, boardKey(t, "dc", "1"), "Labs Inc", "Engineer", "Austin, TX", jd, t1, posting.Digested)
		rep := annotate(t, l, t1, NearDupOptions{})
		if rep.Duplicates != 1 {
			t.Fatalf("expected only bridge to fold, got %+v", rep)
		}
		wantDuplicate(t, l, bridge, emp)
		wantStatus(t, l, otherCo, posting.Digested)
	})

	t.Run("conflicting states and countries never merge on job boards", func(t *testing.T) {
		for _, tc := range []struct{ name, locA, locB string }{
			{"conflicting cities", "Austin, TX", "Seattle, WA"},
			{"conflicting states same city name", "Springfield, IL", "Springfield, MO"},
			{"conflicting countries", "United States", "Germany"},
			{"conflicting remote countries", "Remote - US", "Remote - Canada"},
		} {
			t.Run(tc.name, func(t *testing.T) {
				l := openLedger(t)
				a := ndPut(t, l, boardKey(t, "hm", "1"), "Acme", "Engineer", tc.locA, jd, t0, posting.Live)
				b := ndPut(t, l, boardKey(t, "dc", "1"), "Acme", "Engineer", tc.locB, jd, t1, posting.Live)
				rep := annotate(t, l, t1, NearDupOptions{})
				if rep.Duplicates != 0 {
					t.Fatalf("conflicting places merged: %+v", rep)
				}
				wantLive(t, l, a, b)
			})
		}
	})

	t.Run("short boilerplate excerpts never merge in either direction on job boards", func(t *testing.T) {
		boiler := words("boiler", 40)
		excerpt := words("duty", 130)
		full := words("duty", 900)
		for _, tc := range []struct{ name, descA, descB string }{
			{"40-word boilerplate in longer B", boiler, boiler + words("other", 300)},
			{"40-word boilerplate in longer A", boiler + words("other", 300), boiler},
			{"130-word excerpt in 900-word B", excerpt, full},
			{"130-word excerpt in 900-word A", full, excerpt},
		} {
			t.Run(tc.name, func(t *testing.T) {
				l := openLedger(t)
				a := ndPut(t, l, boardKey(t, "hm", "1"), "Acme", "Engineer", "Austin, TX", tc.descA, t0, posting.Live)
				b := ndPut(t, l, boardKey(t, "dc", "1"), "Acme", "Engineer", "Austin, TX", tc.descB, t1, posting.Live)
				rep := annotate(t, l, t1, NearDupOptions{})
				if rep.Duplicates != 0 {
					t.Fatalf("short excerpt merged: %+v", rep)
				}
				wantLive(t, l, a, b)
			})
		}
	})

	t.Run("cluster size is bounded by NearDupClusterMaxSize", func(t *testing.T) {
		l := openLedger(t)
		emp := ndPut(t, l, boardKey(t, "gh", "1"), "Acme", "Engineer", "Austin, TX", jd, t0, posting.Digested)
		totalBoards := NearDupClusterMaxSize + 5
		for i := range totalBoards {
			ndPut(t, l, boardKey(t, "dc", fmt.Sprint(i)), "Acme", "Engineer", "Austin, TX", jd, t0.Add(time.Duration(i+1)*time.Minute), posting.Digested)
		}
		rep := annotate(t, l, t1, NearDupOptions{})
		foldedToEmp := 0
		for _, r := range l.All() {
			if r.Status == posting.Duplicate && r.Annotations[DuplicateOfKey] == string(emp) {
				foldedToEmp++
			}
		}
		// At most NearDupClusterMaxSize-1 members may attach to emp (emp itself
		// is the 1st member of the cluster).
		if foldedToEmp > NearDupClusterMaxSize-1 {
			t.Fatalf("folded %d onto emp, exceeds cluster cap %d (report %+v)", foldedToEmp, NearDupClusterMaxSize-1, rep)
		}
	})
}

// Board-to-board cut title folds a Himalayas 80-char cut title onto a Dice
// full title for an unwatched employer.
func TestCrossBoardCutTitleFoldsAcrossJobBoards(t *testing.T) {
	jd := words("duty", 100)
	full := "Widget System Software Engineer, Rendering and Pipeline Tuning - Campus Graduate 2027"
	cut := cutTitle(t, full, 80)
	l := openLedger(t)
	first := ndPut(t, l, boardKey(t, "dc", "1"), "Acme", full, "Santa Clara, CA", jd, t0, posting.Digested)
	second := ndPut(t, l, boardKey(t, "hm", "1"), "Acme", cut, "Santa Clara, CA", jd, t1, posting.Digested)
	rep := annotate(t, l, t1, NearDupOptions{})
	if rep.Duplicates != 1 || rep.TitleWidened != 1 {
		t.Fatalf("report %+v", rep)
	}
	wantWidened(t, l, second, first, "title")
	rerunWritesNothing(t, l, NearDupOptions{})
}
