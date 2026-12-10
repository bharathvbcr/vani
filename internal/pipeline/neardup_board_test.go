package pipeline

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/bharathvbcr/Vani/internal/ledger"
	"github.com/bharathvbcr/Vani/internal/posting"
)

// Job boards that list many employers (posting.SourceOf) and digested
// postings in the near-duplicate stage: the rank (tier, first seen, key), the
// digested survivors and subjects, and the place rule for a job board's copy
// of an employer's posting.

// boardKey is a key of the kind named: "gh" an employer's Greenhouse board,
// "dc" Dice, "hm" Himalayas, "ro" Remote OK.
func boardKey(t *testing.T, kind, id string) posting.Key {
	t.Helper()
	var k posting.Key
	var err error
	switch kind {
	case "gh":
		k, err = posting.GreenhouseKey("acme", id)
	case "dc":
		k, err = posting.DiceKey("dice", "guid-"+id)
	case "hm":
		k, err = posting.HimalayasKey("ml", "acme", "job-"+id)
	case "ro":
		k, err = posting.RemoteOKKey("remoteok", id)
	default:
		t.Fatalf("kind %q", kind)
	}
	if err != nil {
		t.Fatal(err)
	}
	return k
}

// ndPut writes a posting under key k first seen at `at`, then moves it to st
// when st is not Live.
func ndPut(t *testing.T, l ledger.Ledger, k posting.Key, company, title, loc, desc string, at time.Time, st posting.Status) posting.Key {
	t.Helper()
	p := posting.Posting{Key: k, ATS: k.ATS(), Company: company, Title: title, Location: loc, Description: desc}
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

func wantStatus(t *testing.T, l ledger.Ledger, k posting.Key, st posting.Status) ledger.Record {
	t.Helper()
	r := rec(t, l, k)
	if r.Status != st {
		t.Fatalf("%s: %s, want %s (%v)", k, r.Status, st, r.Annotations)
	}
	return r
}

func wantNoDupAnnotations(t *testing.T, l ledger.Ledger, k posting.Key) {
	t.Helper()
	for a, v := range rec(t, l, k).Annotations {
		if strings.HasPrefix(a, dupAnnPrefix) || a == DuplicateOfKey {
			t.Fatalf("%s carries %s=%q", k, a, v)
		}
	}
}

// A new posting is compared with the digested ones: a re-post of a role the
// digest already showed folds onto it, and the digested posting is untouched.
func TestNearDupNewArrivalFoldsOntoADigestedPosting(t *testing.T) {
	jd := words("duty", 100)
	l := openLedger(t)
	shown := ndPut(t, l, boardKey(t, "gh", "1"), "Acme", "Engineer", "Remote", jd, t0, posting.Digested)
	repost := ndPut(t, l, boardKey(t, "gh", "2"), "Acme", "Engineer", "Remote", jd, t1, posting.Live)
	rep := annotate(t, l, t1, NearDupOptions{})
	if rep.Duplicates != 1 || rep.Records != 2 || rep.Subjects != 1 {
		t.Fatalf("report %+v", rep)
	}
	wantDuplicate(t, l, repost, shown)
	wantStatus(t, l, shown, posting.Digested)
	wantNoDupAnnotations(t, l, shown)
}

// The employer's posting outranks a job board's copy whatever the arrival
// order: the copy seen first is the one demoted, and the employer's posting
// carries nothing.
func TestNearDupEmployerOutranksAnEarlierJobBoardCopy(t *testing.T) {
	jd := words("duty", 100)
	for _, kind := range []string{"dc", "hm", "ro"} {
		t.Run(kind, func(t *testing.T) {
			l := openLedger(t)
			copyK := ndPut(t, l, boardKey(t, kind, "1"), "Acme", "Engineer", "Remote", jd, t0, posting.Live)
			own := ndPut(t, l, boardKey(t, "gh", "1"), "Acme", "Engineer", "Remote", jd, t1, posting.Live)
			rep := annotate(t, l, t1, NearDupOptions{})
			if rep.Duplicates != 1 {
				t.Fatalf("report %+v", rep)
			}
			wantDuplicate(t, l, copyK, own)
			wantLive(t, l, own)
			wantNoDupAnnotations(t, l, own)
		})
	}
}

// Less than a duplicate is annotated on the job board's copy only, never on
// the employer's posting, whichever arrived first.
func TestNearDupJobBoardNeverAnnotatesAnEmployerPosting(t *testing.T) {
	jd := words("duty", 100)
	for _, tc := range []struct {
		name, ownLoc, copyLoc, copyDesc, wantAnn string
	}{
		{"candidate", "Remote", "Remote", shares(80, 100), AnnDupCandidateOf},
		{"sibling", "Paris, France", "Berlin, Germany", jd, AnnDupSiblingOf},
	} {
		t.Run(tc.name, func(t *testing.T) {
			l := openLedger(t)
			copyK := ndPut(t, l, boardKey(t, "dc", "1"), "Acme", "Engineer", tc.copyLoc, tc.copyDesc, t0, posting.Live)
			own := ndPut(t, l, boardKey(t, "gh", "1"), "Acme", "Engineer", tc.ownLoc, jd, t1, posting.Live)
			rep := annotate(t, l, t1, NearDupOptions{})
			if rep.Duplicates != 0 {
				t.Fatalf("report %+v", rep)
			}
			wantLive(t, l, own, copyK)
			wantNoDupAnnotations(t, l, own)
			if got := rec(t, l, copyK).Annotations[tc.wantAnn]; got != string(own) {
				t.Fatalf("copy %s = %q, want %s", tc.wantAnn, got, own)
			}
		})
	}
}

// Two postings of one tier behave as two employer postings always have: the
// later first seen is the duplicate.
func TestNearDupTwoJobBoardCopiesFoldLaterOntoEarlier(t *testing.T) {
	jd := words("duty", 100)
	l := openLedger(t)
	early := ndPut(t, l, boardKey(t, "hm", "1"), "Acme", "Engineer", "Remote", jd, t0, posting.Live)
	late := ndPut(t, l, boardKey(t, "dc", "1"), "Acme", "Engineer", "Remote", jd, t1, posting.Live)
	annotate(t, l, t1, NearDupOptions{})
	wantDuplicate(t, l, late, early)
	wantLive(t, l, early)
}

// Copies on several job boards of one employer posting all fold onto the
// employer's, never onto one another (a demoted posting is no survivor), and
// a board copy -> board copy -> employer chain ends at the employer.
func TestNearDupManyCopiesFoldOntoTheEmployerNotOntoEachOther(t *testing.T) {
	jd := words("duty", 100)
	l := openLedger(t)
	c1 := ndPut(t, l, boardKey(t, "dc", "1"), "Acme", "Engineer", "Remote", jd, t0, posting.Live)
	c2 := ndPut(t, l, boardKey(t, "hm", "1"), "Acme", "Engineer", "Remote", jd, t0.Add(time.Minute), posting.Live)
	c3 := ndPut(t, l, boardKey(t, "ro", "1"), "Acme", "Engineer", "Remote", jd, t1.Add(time.Hour), posting.Live)
	own := ndPut(t, l, boardKey(t, "gh", "1"), "Acme", "Engineer", "Remote", jd, t1, posting.Live)
	rep := annotate(t, l, t1, NearDupOptions{})
	if rep.Duplicates != 3 {
		t.Fatalf("report %+v", rep)
	}
	for _, k := range []posting.Key{c1, c2, c3} {
		wantDuplicate(t, l, k, own)
	}
	wantLive(t, l, own)
	after := l.All()
	if again := annotate(t, l, t1.Add(time.Hour), NearDupOptions{}); again.Written != 0 || !reflect.DeepEqual(l.All(), after) {
		t.Fatalf("rerun %+v", again)
	}
}

// A job-board posting that repeats several employer postings folds onto the
// highest-ranked of them (the earliest first seen, then the key), the same in
// every run.
func TestNearDupJobBoardCopyOfSeveralEmployerPostingsPicksTheFirstRanked(t *testing.T) {
	jd := words("duty", 100)
	for run := range 3 {
		l := openLedger(t)
		ndPut(t, l, boardKey(t, "gh", "9"), "Acme", "Engineer", "Remote", jd, t0.Add(2*time.Minute), posting.Digested)
		first := ndPut(t, l, boardKey(t, "gh", "5"), "Acme", "Engineer", "Remote", jd, t0, posting.Digested)
		ndPut(t, l, boardKey(t, "gh", "7"), "Acme", "Engineer", "Remote", jd, t0, posting.Live)
		copyK := ndPut(t, l, boardKey(t, "dc", "1"), "Acme", "Engineer", "Remote", jd, t1, posting.Live)
		annotate(t, l, t1, NearDupOptions{})
		if got := rec(t, l, copyK).Annotations[DuplicateOfKey]; got != string(first) {
			t.Fatalf("run %d: duplicate of %q, want %s", run, got, first)
		}
	}
}

// A dead or dropped employer posting stands in for nothing: no fold onto it.
func TestNearDupClosedEmployerTwinIsNoSurvivor(t *testing.T) {
	jd := words("duty", 100)
	for _, st := range []posting.Status{posting.Dead, posting.Dropped, posting.Duplicate} {
		t.Run(string(st), func(t *testing.T) {
			l := openLedger(t)
			ndPut(t, l, boardKey(t, "gh", "1"), "Acme", "Engineer", "Remote", jd, t0, st)
			copyK := ndPut(t, l, boardKey(t, "dc", "1"), "Acme", "Engineer", "Remote", jd, t1, posting.Live)
			rep := annotate(t, l, t1, NearDupOptions{})
			if rep.Duplicates != 0 || rep.Records != 1 || rep.Written != 0 {
				t.Fatalf("report %+v", rep)
			}
			wantLive(t, l, copyK)
		})
	}
}

// A target whose description is too short to compare folds nothing.
func TestNearDupShortTargetDescriptionFoldsNothing(t *testing.T) {
	for _, desc := range []string{"", words("duty", NearDupMinWords-1)} {
		l := openLedger(t)
		ndPut(t, l, boardKey(t, "gh", "1"), "Acme", "Engineer", "Remote", desc, t0, posting.Digested)
		copyK := ndPut(t, l, boardKey(t, "dc", "1"), "Acme", "Engineer", "Remote", words("duty", 100), t1, posting.Live)
		rep := annotate(t, l, t1, NearDupOptions{})
		if rep.Duplicates != 0 || rep.Skipped != 1 || rep.Written != 0 {
			t.Fatalf("%d words: report %+v", len(strings.Fields(desc)), rep)
		}
		wantLive(t, l, copyK)
	}
}

func TestNearDupEmptyOrOnlyDigestedLedgerWritesNothing(t *testing.T) {
	l := openLedger(t)
	if rep := annotate(t, l, t1, NearDupOptions{}); rep.Records != 0 || rep.Subjects != 0 || rep.Written != 0 || rep.Partial {
		t.Fatalf("empty: %+v", rep)
	}
	jd := words("duty", 100)
	ndPut(t, l, boardKey(t, "gh", "1"), "Acme", "Engineer", "Remote", jd, t0, posting.Digested)
	ndPut(t, l, boardKey(t, "gh", "2"), "Acme", "Engineer", "Remote", jd, t1, posting.Digested)
	before := l.All()
	rep := annotate(t, l, t1, NearDupOptions{})
	if rep.Records != 2 || rep.Subjects != 0 || rep.Examined != 0 || rep.Written != 0 || rep.Partial || !reflect.DeepEqual(l.All(), before) {
		t.Fatalf("only digested: %+v", rep)
	}
}

// A spent deadline still decides the newest posting when every posting it is
// compared with is a digested employer posting (a survivor in every run, so
// its status is known without comparing), and it reaches the outcome a full
// run reaches.
func TestNearDupSpentDeadlineDecidesTheNewestAgainstDigestedSurvivors(t *testing.T) {
	jd := words("duty", 100)
	setup := func() (ledger.Ledger, posting.Key, posting.Key) {
		l := openLedger(t)
		ndPut(t, l, boardKey(t, "gh", "0"), "Acme", "Engineer", "Remote", jd, t0, posting.Digested)
		shown := ndPut(t, l, boardKey(t, "gh", "1"), "Acme", "Engineer", "Remote", jd, t0, posting.Digested)
		return l, shown, ndPut(t, l, boardKey(t, "gh", "2"), "Acme", "Engineer", "Remote", jd, t1, posting.Live)
	}
	l, _, newest := setup()
	rep, err := AnnotateNearDuplicates(ctx, l, t1, NearDupOptions{Deadline: -time.Second})
	if err != nil || rep.Examined != 1 || rep.Duplicates != 1 {
		t.Fatalf("spent deadline: %+v %v", rep, err)
	}
	cut := rec(t, l, newest)
	full, _, newestFull := setup()
	annotate(t, full, t1, NearDupOptions{})
	if want := rec(t, full, newestFull); cut.Status != want.Status || cut.Annotations[DuplicateOfKey] != want.Annotations[DuplicateOfKey] {
		t.Fatalf("spent deadline %+v, full run %+v", cut, want)
	}
}

// A key repeated in a damaged ledger's listing, with copies on a job board:
// bounded, no panic, each key written at most once.
func TestNearDupRepeatedJobBoardKeyIsWrittenOnce(t *testing.T) {
	jd := words("duty", 100)
	mk := func(k posting.Key, at time.Time) ledger.Record {
		return ledger.Record{Key: k, Status: posting.Live, FirstSeen: at,
			Posting: posting.Posting{Key: k, ATS: k.ATS(), Company: "Acme", Title: "Engineer", Location: "Remote", Description: jd}}
	}
	own := mk(boardKey(t, "gh", "1"), t1)
	cp := mk(boardKey(t, "dc", "1"), t0)
	l := &eventLedger{recs: []ledger.Record{cp, own, cp, cp}}
	if _, err := AnnotateNearDuplicates(ctx, l, t1, NearDupOptions{}); err != nil {
		t.Fatal(err)
	}
	seen := map[posting.Key]int{}
	for _, e := range l.evs {
		seen[e.Key]++
		if e.Key == own.Key {
			t.Fatalf("the employer posting was written: %+v", e)
		}
	}
	if seen[cp.Key] != 1 {
		t.Fatalf("key written %d times, want once: %v", seen[cp.Key], l.evs)
	}
	for _, e := range l.evs {
		if e.Key == cp.Key && (e.Status != posting.Duplicate || e.Annotations[DuplicateOfKey] != string(own.Key)) {
			t.Fatalf("the copy's event %+v, want Duplicate of %s", e, own.Key)
		}
	}
}

// A key listed twice by a damaged ledger, with nothing else to match, is not
// a candidate for itself: no event at all, never a posting named as its own
// survivor.
func TestNearDupRepeatedKeyIsNotItsOwnSurvivor(t *testing.T) {
	jd := words("duty", 100)
	for _, st := range []posting.Status{posting.Digested, posting.Live} {
		t.Run(string(st), func(t *testing.T) {
			k := boardKey(t, "dc", "1")
			r := ledger.Record{Key: k, Status: st, FirstSeen: t0,
				Posting: posting.Posting{Key: k, ATS: k.ATS(), Company: "Acme", Title: "Engineer", Location: "Remote", Description: jd}}
			l := &eventLedger{recs: []ledger.Record{r, r}}
			if _, err := AnnotateNearDuplicates(ctx, l, t1, NearDupOptions{}); err != nil {
				t.Fatal(err)
			}
			if len(l.evs) != 0 {
				t.Fatalf("events for a key listed twice: %+v", l.evs)
			}
		})
	}
}

// Oversized company, title and location are bounded and do not panic.
func TestNearDupOversizedFieldsAreBounded(t *testing.T) {
	jd := words("duty", 100)
	big := strings.Repeat("Acme ", 20000)
	loc := strings.Repeat("Austin, TX; ", 20000)
	l := openLedger(t)
	own := ndPut(t, l, boardKey(t, "gh", "1"), big, big, loc, jd, t0, posting.Digested)
	copyK := ndPut(t, l, boardKey(t, "dc", "1"), big, big, loc, jd, t1, posting.Live)
	rep := annotate(t, l, t1, NearDupOptions{})
	if rep.Partial {
		t.Fatalf("report %+v", rep)
	}
	wantDuplicate(t, l, copyK, own)
}

func TestNearDupCancelledContextIsAnErrorWithDigestedRecords(t *testing.T) {
	jd := words("duty", 100)
	l := openLedger(t)
	ndPut(t, l, boardKey(t, "gh", "1"), "Acme", "Engineer", "Remote", jd, t0, posting.Digested)
	ndPut(t, l, boardKey(t, "dc", "1"), "Acme", "Engineer", "Remote", jd, t1, posting.Digested)
	cctx, cancel := context.WithCancel(ctx)
	cancel()
	before := l.All()
	if _, err := AnnotateNearDuplicates(cctx, l, t1, NearDupOptions{}); !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v", err)
	}
	if !reflect.DeepEqual(l.All(), before) {
		t.Fatal("a cancelled run wrote")
	}
}

func TestNearDupTierOfScrapeKeys(t *testing.T) {
	cases := map[posting.Key]int8{
		"gh:acme:1":                      tierEmployer,
		"pg:acme:abc":                    tierEmployer,
		"dc:dice:1":                      tierJobBoard,
		"hm:himalayas:acme:eng":          tierJobBoard,
		"ro:remoteok:1":                  tierJobBoard,
		"pg:www-linkedin-com-scrape:abc": tierScrape,
		"pg:www-indeed-com-scrape:abc":   tierScrape,
		"pg:www-glassdoor-co-uk-scrape:1": tierScrape,
		"pg:careers-acme-com-scrape:abc": tierScrape,
	}
	for k, want := range cases {
		if got := tierOf(k); got != want {
			t.Errorf("tierOf(%q) = %d, want %d", k, got, want)
		}
	}
}

func TestNearDupScrapesRankBelowEmployerAndWatchedJobBoards(t *testing.T) {
	jd := words("duty", 100)
	scrapeKeys := []struct {
		name string
		key  posting.Key
	}{
		{"linkedin_aggregator", "pg:www-linkedin-com-scrape:1"},
		{"indeed_aggregator", "pg:www-indeed-com-scrape:1"},
		{"glassdoor_aggregator", "pg:www-glassdoor-co-in-scrape:1"},
		{"employer_page_scrape", "pg:careers-acme-com-scrape:1"},
	}
	for _, sc := range scrapeKeys {
		t.Run(sc.name+"_vs_employer", func(t *testing.T) {
			l := openLedger(t)
			scrapeK := ndPut(t, l, sc.key, "Acme", "Engineer", "Remote", jd, t0, posting.Live)
			own := ndPut(t, l, boardKey(t, "gh", "1"), "Acme", "Engineer", "Remote", jd, t1, posting.Live)
			rep := annotate(t, l, t1, NearDupOptions{})
			if rep.Duplicates != 1 {
				t.Fatalf("report %+v", rep)
			}
			wantDuplicate(t, l, scrapeK, own)
			wantLive(t, l, own)
			wantNoDupAnnotations(t, l, own)
		})
		t.Run(sc.name+"_vs_watched_job_board", func(t *testing.T) {
			l := openLedger(t)
			scrapeK := ndPut(t, l, sc.key, "Acme", "Engineer", "Remote", jd, t0, posting.Live)
			boardK := ndPut(t, l, boardKey(t, "dc", "1"), "Acme", "Engineer", "Remote", jd, t1, posting.Live)
			rep := annotate(t, l, t1, NearDupOptions{})
			if rep.Duplicates != 1 {
				t.Fatalf("report %+v", rep)
			}
			wantDuplicate(t, l, scrapeK, boardK)
			wantLive(t, l, boardK)
			wantNoDupAnnotations(t, l, boardK)
		})
	}
}

func TestNearDupDigestedScrapeFoldsOntoEmployerWithWidening(t *testing.T) {
	jd := words("duty", 100)
	for _, tc := range []struct {
		name      string
		scrapeKey posting.Key
		scrapeCo  string
		scrapeLoc string
	}{
		{"aggregator_widened_place", "pg:www-linkedin-com-scrape:1", "Acme", "United States"},
		{"non_aggregator_widened_place", "pg:careers-acme-com-scrape:1", "Acme", ""},
		{"aggregator_related_company", "pg:www-glassdoor-com-scrape:1", "Acme Technologies", "United States"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			l := openLedger(t)
			scrapeK := ndPut(t, l, tc.scrapeKey, tc.scrapeCo, "Engineer", tc.scrapeLoc, jd, t0, posting.Digested)
			own := ndPut(t, l, boardKey(t, "gh", "1"), "Acme", "Engineer", "Austin, TX", jd, t1, posting.Digested)
			rep := annotate(t, l, t1, NearDupOptions{})
			if rep.Duplicates != 1 {
				t.Fatalf("report %+v", rep)
			}
			wantDuplicate(t, l, scrapeK, own)
			if got := rec(t, l, scrapeK).Annotations[DuplicateFromKey]; got != string(posting.Digested) {
				t.Fatalf("duplicate_from = %q, want %q", got, posting.Digested)
			}
			wantStatus(t, l, own, posting.Digested)
			wantNoDupAnnotations(t, l, own)
		})
	}
}

func TestNearDupDigestedScrapeRespectsProtectedAndWorkedOn(t *testing.T) {
	jd := words("duty", 100)
	t.Run("protected_mark", func(t *testing.T) {
		l := openLedger(t)
		scrapeK := ndPut(t, l, "pg:www-linkedin-com-scrape:1", "Acme", "Engineer", "Remote", jd, t0, posting.Digested)
		own := ndPut(t, l, boardKey(t, "gh", "1"), "Acme", "Engineer", "Remote", jd, t1, posting.Digested)
		rep := annotate(t, l, t1, NearDupOptions{
			Protected: func(k posting.Key) bool { return k == scrapeK },
		})
		if rep.Duplicates != 0 || rep.DigestedBoardKept != 1 {
			t.Fatalf("report %+v", rep)
		}
		wantStatus(t, l, scrapeK, posting.Digested)
		wantStatus(t, l, own, posting.Digested)
	})
	t.Run("worked_on", func(t *testing.T) {
		l := openLedger(t)
		scrapeK := ndPut(t, l, "pg:careers-acme-com-scrape:1", "Acme", "Engineer", "Remote", jd, t0, posting.Digested)
		own := ndPut(t, l, boardKey(t, "gh", "1"), "Acme", "Engineer", "Remote", jd, t1, posting.Digested)
		rep := annotate(t, l, t1, NearDupOptions{
			WorkedOn: func(copy, survivor posting.Key) bool { return copy == scrapeK && survivor == own },
		})
		if rep.Duplicates != 0 || rep.DigestedBoardKept != 1 {
			t.Fatalf("report %+v", rep)
		}
		wantStatus(t, l, scrapeK, posting.Digested)
		wantStatus(t, l, own, posting.Digested)
	})
}

