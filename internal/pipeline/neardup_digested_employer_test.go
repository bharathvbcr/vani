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

// Two digested employer postings of the same company, role title, location,
// and description — whether on the same board (gh:acme:9a / gh:acme:9b) or on
// dual-token mirror boards (ab:shield / ab:shieldai) — fold the lower-ranked
// copy under strict DupMethodShingle rules with duplicate_from=digested, and a
// rerun writes zero events.
func TestNearDupDigestedEmployerDuplicatesFoldStrictly(t *testing.T) {
	jd := words("duty", 100)
	ghA, err := posting.GreenhouseKey("acme", "9a")
	if err != nil {
		t.Fatal(err)
	}
	ghB, err := posting.GreenhouseKey("acme", "9b")
	if err != nil {
		t.Fatal(err)
	}
	abA, err := posting.AshbyKey("shield", "1")
	if err != nil {
		t.Fatal(err)
	}
	abB, err := posting.AshbyKey("shieldai", "1")
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name              string
		first, second     posting.Key
		co                string
		firstAt, secondAt time.Time
	}{
		{"same board repost", ghA, ghB, "Acme", t0, t1},
		{"same board repost tied timestamp uses key order", ghA, ghB, "Acme", t0, t0},
		{"dual-token mirror boards", abA, abB, "Shield AI", t0, t1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			l := openLedger(t)
			ndPut(t, l, tc.first, tc.co, "Software Engineer", "Austin, TX", jd, tc.firstAt, posting.Digested)
			ndPut(t, l, tc.second, tc.co, "Software Engineer", "Austin, TX", jd, tc.secondAt, posting.Digested)
			rep := annotate(t, l, t1, NearDupOptions{})
			if rep.Duplicates != 1 || rep.DigestedEmployerSubjects != 2 || rep.DigestedEmployerDuplicates != 1 || rep.DigestedBoardDuplicates != 0 || rep.Written != 1 {
				t.Fatalf("report %+v", rep)
			}
			wantDuplicate(t, l, tc.second, tc.first)
			r := rec(t, l, tc.second)
			if r.Annotations[AnnDupMethod] != DupMethodShingle || r.Annotations[DuplicateFromKey] != string(posting.Digested) || r.Annotations[AnnDupWidened] != "" {
				t.Fatalf("annotations %v", r.Annotations)
			}
			wantStatus(t, l, tc.first, posting.Digested)
			wantNoDupAnnotations(t, l, tc.first)
			after := l.All()
			if again := annotate(t, l, t1.Add(time.Hour), NearDupOptions{}); again.Written != 0 || !reflect.DeepEqual(l.All(), after) {
				t.Fatalf("rerun %+v", again)
			}
		})
	}
}

// Digested employer pairs keep related-company, country-only, state-only, and
// different-seniority pairs open, while folding same-company/role/place
// full-text wrapper containment with AnnDupContainment and widenText.
func TestNearDupDigestedEmployerUsesStrictRulesOnly(t *testing.T) {
	jd := words("duty", 100)
	for _, tc := range []struct {
		name              string
		co2, title2, loc2 string
		desc2             string
		wantFold          bool
	}{
		{"related company", "Acme Systems", "Engineer", "Denver, CO", jd, false},
		{"country-only place", "Acme", "Engineer", "United States", jd, false},
		{"state-only place", "Acme", "Engineer", "Colorado, USA", jd, false},
		{"contained text with wrapper", "Acme", "Engineer", "Denver, CO", words("wrapper", 60) + jd, true},
		{"different seniority role", "Acme", "Senior Engineer", "Denver, CO", jd, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			l := openLedger(t)
			k1 := ndPut(t, l, boardKey(t, "gh", "1"), "Acme", "Engineer", "Denver, CO", jd, t0, posting.Digested)
			k2 := ndPut(t, l, boardKey(t, "gh", "2"), tc.co2, tc.title2, tc.loc2, tc.desc2, t1, posting.Digested)
			before := l.All()
			rep := annotate(t, l, t1, NearDupOptions{})
			if !tc.wantFold {
				if rep.Duplicates != 0 || rep.DigestedEmployerDuplicates != 0 || rep.Written != 0 || !reflect.DeepEqual(l.All(), before) {
					t.Fatalf("report %+v", rep)
				}
				wantStatus(t, l, k1, posting.Digested)
				wantStatus(t, l, k2, posting.Digested)
				return
			}
			if rep.Duplicates != 1 || rep.DigestedEmployerDuplicates != 1 || rep.TextWidened != 1 || rep.Written != 1 {
				t.Fatalf("report %+v", rep)
			}
			wantDuplicate(t, l, k2, k1)
			r := rec(t, l, k2)
			if r.Annotations[AnnDupWidened] != "text" || r.Annotations[AnnDupContainment] == "" || r.Annotations[DuplicateFromKey] != string(posting.Digested) {
				t.Fatalf("annotations %v", r.Annotations)
			}
			wantStatus(t, l, k1, posting.Digested)
			after := l.All()
			if again := annotate(t, l, t1.Add(time.Hour), NearDupOptions{}); again.Written != 0 || !reflect.DeepEqual(l.All(), after) {
				t.Fatalf("rerun %+v", again)
			}
		})
	}
}

// Same-employer reposts (gh:acme:200 onto gh:acme:100) fold across all six
// live and digested title-abbreviation, hiring-banner containment, and
// reversed-location scenarios, and a rerun writes zero events.
func TestNearDupEmployerRepostsFoldAcrossLiveAndDigested(t *testing.T) {
	jd := words("duty", 120)
	banner := words("hiringbanner", 100)
	k100, err := posting.GreenhouseKey("acme", "100")
	if err != nil {
		t.Fatal(err)
	}
	k200, err := posting.GreenhouseKey("acme", "200")
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name               string
		title1, loc1, jd1  string
		title2, loc2, jd2  string
		wantContainment    bool
	}{
		{"abbreviated title", "Senior Software Engineer", "New York, NY", jd, "Sr. Software Engineer", "New York, NY", jd, false},
		{"prepended 100-word hiring banner", "Senior Software Engineer", "New York, NY", jd, "Senior Software Engineer", "New York, NY", banner + jd, true},
		{"reformatted US location", "Senior Software Engineer", "New York, NY", jd, "Senior Software Engineer", "United States - NY New York", jd, false},
	} {
		for _, status := range []posting.Status{posting.Live, posting.Digested} {
			t.Run(tc.name+"/"+string(status), func(t *testing.T) {
				l := openLedger(t)
				ndPut(t, l, k100, "Acme", tc.title1, tc.loc1, tc.jd1, t0, status)
				ndPut(t, l, k200, "Acme", tc.title2, tc.loc2, tc.jd2, t1, status)
				rep := annotate(t, l, t1, NearDupOptions{})
				if rep.Duplicates != 1 || rep.Written != 1 {
					t.Fatalf("report %+v", rep)
				}
				wantDuplicate(t, l, k200, k100)
				r := rec(t, l, k200)
				if tc.wantContainment {
					if r.Annotations[AnnDupWidened] != "text" || r.Annotations[AnnDupContainment] == "" {
						t.Fatalf("want text containment annotations, got %v", r.Annotations)
					}
				} else {
					if r.Annotations[AnnDupMethod] != DupMethodShingle || r.Annotations[AnnDupWidened] != "" {
						t.Fatalf("want strict shingle annotations, got %v", r.Annotations)
					}
				}
				if status == posting.Digested && r.Annotations[DuplicateFromKey] != string(posting.Digested) {
					t.Fatalf("missing duplicate_from=digested: %v", r.Annotations)
				}
				wantStatus(t, l, k100, status)
				after := l.All()
				if again := annotate(t, l, t1.Add(time.Hour), NearDupOptions{}); again.Written != 0 || !reflect.DeepEqual(l.All(), after) {
					t.Fatalf("rerun wrote %d events: %+v", again.Written, again)
				}
			})
		}
	}
}

// Digested employer postings are fold-only: non-duplicate matches (candidates
// and siblings) write zero events, never append dup.candidate_of or
// dup.sibling_of, never clear pre-existing annotations on non-folded records,
// and never call the optional Similarity function.
func TestNearDupDigestedEmployerIsFoldOnlyAndSkipsSimilarity(t *testing.T) {
	jd := words("duty", 100)
	calls := 0
	sim := func(context.Context, string, string) (float64, bool, error) { calls++; return 0.9, true, nil }

	l := openLedger(t)
	ndPut(t, l, boardKey(t, "gh", "1"), "Acme", "Engineer", "Austin, TX", jd, t0, posting.Digested)
	candK := ndPut(t, l, boardKey(t, "gh", "2"), "Acme", "Engineer", "Austin, TX", shares(80, 100), t1, posting.Digested)
	sibK := ndPut(t, l, boardKey(t, "gh", "3"), "Acme", "Engineer", "Seattle, WA", jd, t1, posting.Digested)
	staleK := ndPut(t, l, boardKey(t, "gh", "4"), "Acme", "Engineer", "Boston, MA", shares(80, 100), t1, posting.Digested)
	if err := l.Append(ctx, ledger.Event{V: ledger.SchemaVersion, At: t1, Key: staleK, Status: posting.Digested,
		Annotations: map[string]string{AnnDupCandidateOf: "gh:acme:1", AnnDupScore: "0.80"}, Reason: "prior"}); err != nil {
		t.Fatal(err)
	}

	before := l.All()
	rep := annotate(t, l, t1, NearDupOptions{Similarity: sim})
	if rep.Written != 0 || rep.Duplicates != 0 || rep.Candidates != 0 || rep.Siblings != 0 || calls != 0 || !reflect.DeepEqual(l.All(), before) {
		t.Fatalf("report %+v, sim calls %d", rep, calls)
	}
	wantNoDupAnnotations(t, l, candK)
	wantNoDupAnnotations(t, l, sibK)
	if got := rec(t, l, staleK).Annotations[AnnDupCandidateOf]; got != "gh:acme:1" {
		t.Fatalf("pre-existing annotation was touched: %v", rec(t, l, staleK).Annotations)
	}
}

// Protected and WorkedOn both protect digested employer postings from
// demotion, counting them in DigestedEmployerKept and writing zero events.
// WorkedOn is asked only for would-be duplicates.
func TestNearDupDigestedEmployerProtectedAndWorkedOn(t *testing.T) {
	jd := words("duty", 100)
	all := func(posting.Key) bool { return true }
	allWorked := func(posting.Key, posting.Key) bool { return true }
	for _, tc := range []struct {
		name              string
		opt               NearDupOptions
		wantDup, wantKept bool
	}{
		{"marked (Protected)", NearDupOptions{Protected: all}, false, true},
		{"worked on (WorkedOn)", NearDupOptions{WorkedOn: allWorked}, false, true},
		{"untouched", NearDupOptions{WorkedOn: func(posting.Key, posting.Key) bool { return false }}, true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			l := openLedger(t)
			first := ndPut(t, l, boardKey(t, "gh", "1"), "Acme", "Engineer", "Remote", jd, t0, posting.Digested)
			second := ndPut(t, l, boardKey(t, "gh", "2"), "Acme", "Engineer", "Remote", jd, t1, posting.Digested)
			before := l.All()
			rep := annotate(t, l, t1, tc.opt)
			if tc.wantDup {
				if rep.DigestedEmployerDuplicates != 1 || rep.DigestedEmployerKept != 0 {
					t.Fatalf("report %+v", rep)
				}
				wantDuplicate(t, l, second, first)
			} else {
				if rep.DigestedEmployerDuplicates != 0 || rep.DigestedEmployerKept != 1 || rep.Written != 0 || !reflect.DeepEqual(l.All(), before) {
					t.Fatalf("report %+v", rep)
				}
				wantStatus(t, l, second, posting.Digested)
				wantNoDupAnnotations(t, l, second)
			}
		})
	}
}

// A digested employer posting whose only strict match is not yet digested
// waits (DigestedEmployerWaiting), stays Digested, writes zero events, does
// not consult WorkedOn, and folds once the survivor is digested.
func TestNearDupDigestedEmployerWaitsForUndigestedSurvivor(t *testing.T) {
	jd := words("duty", 100)
	l := openLedger(t)
	first := ndPut(t, l, boardKey(t, "gh", "1"), "Acme", "Engineer", "Remote", jd, t0, posting.Live)
	second := ndPut(t, l, boardKey(t, "gh", "2"), "Acme", "Engineer", "Remote", jd, t1, posting.Digested)
	calls := 0
	opt := NearDupOptions{WorkedOn: func(posting.Key, posting.Key) bool { calls++; return false }}
	before := l.All()
	rep := annotate(t, l, t1, opt)
	if rep.Duplicates != 0 || rep.DigestedEmployerWaiting != 1 || rep.DigestedEmployerKept != 0 || rep.Written != 0 || calls != 0 || !reflect.DeepEqual(l.All(), before) {
		t.Fatalf("report %+v, WorkedOn calls %d", rep, calls)
	}
	wantStatus(t, l, second, posting.Digested)
	wantNoDupAnnotations(t, l, second)

	digest(t, l, first, t1.Add(time.Hour))
	rep = annotate(t, l, t1.Add(2*time.Hour), opt)
	if rep.DigestedEmployerDuplicates != 1 || rep.DigestedEmployerWaiting != 0 || calls != 1 {
		t.Fatalf("after survivor digested: %+v, WorkedOn calls %d", rep, calls)
	}
	wantDuplicate(t, l, second, first)
}

// When a deadline cuts comparing short, decideOrder settles subjOpen and
// subjDigestedBoard subjects before subjDigestedEmployer subjects; a later
// full run folds the digested employer duplicate.
func TestNearDupDeadlineDecidesOpenAndBoardBeforeDigestedEmployer(t *testing.T) {
	jd := words("duty", 100)
	l := openLedger(t)
	// Pair 1 (open + board): Globex
	globexOwn := ndPut(t, l, boardKey(t, "gh", "1"), "Globex", "Engineer", "Remote", jd, t0, posting.Digested)
	globexOpen := ndPut(t, l, boardKey(t, "gh", "2"), "Globex", "Engineer", "Remote", jd, t1, posting.Live)
	globexBoard := ndPut(t, l, boardKey(t, "dc", "1"), "Globex", "Engineer", "Remote", jd, t1, posting.Digested)
	// Pair 2 (digested employer): Initech
	initechFirst := ndPut(t, l, boardKey(t, "gh", "10"), "Initech", "Designer", "Remote", words("task", 100), t0, posting.Digested)
	initechSecond := ndPut(t, l, boardKey(t, "gh", "11"), "Initech", "Designer", "Remote", words("task", 100), t1, posting.Digested)

	const deadline = 200 * time.Millisecond
	// Hold past the deadline while deciding the digested job-board subject, so
	// both subjOpen and subjDigestedBoard finish and subjDigestedEmployer is
	// cut off by the deadline.
	protected := func(k posting.Key) bool {
		if k == globexBoard {
			time.Sleep(deadline + 100*time.Millisecond)
		}
		return false
	}
	rep, err := AnnotateNearDuplicates(ctx, l, t1, NearDupOptions{Deadline: deadline, Protected: protected})
	if err != nil || !rep.Partial || rep.Duplicates != 2 || rep.DigestedBoardDuplicates != 1 || rep.DigestedEmployerDuplicates != 0 {
		t.Fatalf("cut run: %+v %v", rep, err)
	}
	wantDuplicate(t, l, globexOpen, globexOwn)
	wantDuplicate(t, l, globexBoard, globexOwn)
	wantStatus(t, l, initechSecond, posting.Digested)

	rep = annotate(t, l, t1, NearDupOptions{})
	if rep.Partial || rep.DigestedEmployerDuplicates != 1 {
		t.Fatalf("full run: %+v", rep)
	}
	wantDuplicate(t, l, initechSecond, initechFirst)
}

// If a folded digested employer posting's survivor later dies or is dropped
// while the board still lists the folded copy with unchanged text,
// reviveDuplicate restores the copy directly as posting.Digested.
func TestDigestedEmployerDuplicateRevivesAsDigested(t *testing.T) {
	jd := words("duty", 100)
	empBoard := sources.Board{ATS: posting.Greenhouse, Token: "acme", Company: "Acme"}
	for _, tc := range []struct {
		name string
		kill func(t *testing.T, l ledger.Ledger, surv, copyP posting.Posting)
	}{
		{"survivor dies", func(t *testing.T, l ledger.Ledger, surv, copyP posting.Posting) {
			for i := 1; i <= MissesToDead; i++ {
				reconcileOne(t, l, empBoard, reviveDay(i), copyP)
			}
			wantStatus(t, l, surv.Key, posting.Dead)
		}},
		{"survivor is dropped", func(t *testing.T, l ledger.Ledger, surv, copyP posting.Posting) {
			if err := l.Append(ctx, ledger.Event{V: ledger.SchemaVersion, At: reviveDay(1), Key: surv.Key, Status: posting.Dropped, Reason: "exclusion"}); err != nil {
				t.Fatal(err)
			}
			s := reconcileOne(t, l, empBoard, reviveDay(2), copyP)
			if s.Revived != 1 {
				t.Fatalf("reconcile %+v", s)
			}
			wantStatus(t, l, surv.Key, posting.Dropped)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			l := openLedger(t)
			k1 := boardKey(t, "gh", "9a")
			k2 := boardKey(t, "gh", "9b")
			p1 := posting.Posting{Key: k1, ATS: posting.Greenhouse, Company: "Acme", Title: "Engineer", Location: "Austin, TX",
				URL: "https://acme.example/jobs/9a", Description: jd}
			p2 := posting.Posting{Key: k2, ATS: posting.Greenhouse, Company: "Acme", Title: "Engineer", Location: "Austin, TX",
				URL: "https://acme.example/jobs/9b", Description: jd}
			reconcileOne(t, l, empBoard, t0, p1)
			digest(t, l, k1, t0)
			reconcileOne(t, l, empBoard, t1, p2)
			if err := l.Append(ctx, ledger.Event{V: ledger.SchemaVersion, At: t1, Key: k2, Status: posting.Digested,
				Annotations: map[string]string{ledger.AnnTriagePrefix + "role": "match"}, Reason: "digested"}); err != nil {
				t.Fatal(err)
			}

			if rep := annotate(t, l, t1, NearDupOptions{}); rep.DigestedEmployerDuplicates != 1 {
				t.Fatalf("report %+v", rep)
			}
			wantDuplicate(t, l, k2, k1)
			if r := rec(t, l, k2); r.Annotations[DuplicateFromKey] != string(posting.Digested) {
				t.Fatalf("missing duplicate_from: %v", r.Annotations)
			}

			tc.kill(t, l, p1, p2)

			r := wantStatus(t, l, k2, posting.Digested)
			if r.Annotations[ledger.AnnTriagePrefix+"role"] != "match" {
				t.Fatalf("lost triage reading: %v", r.Annotations)
			}
			if _, ok := r.Annotations[DuplicateFromKey]; ok {
				t.Fatalf("%s survived the revive: %v", DuplicateFromKey, r.Annotations)
			}
			wantNoDupAnnotations(t, l, k2)
		})
	}
}
