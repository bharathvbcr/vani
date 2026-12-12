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
	if rep.Duplicates != 1 || rep.Records != 2 || rep.Subjects != 2 || rep.DigestedEmployerSubjects != 1 {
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
	// Distinct digested employer postings are fold-only subjects and write
	// nothing; duplicate ones fold once and a rerun writes nothing.
	ndPut(t, l, boardKey(t, "gh", "1"), "Acme", "Engineer", "Remote", words("duty", 100), t0, posting.Digested)
	ndPut(t, l, boardKey(t, "gh", "2"), "Acme", "Engineer", "Remote", shares(80, 100), t1, posting.Digested)
	before := l.All()
	rep := annotate(t, l, t1, NearDupOptions{})
	if rep.Records != 2 || rep.Subjects != 2 || rep.DigestedEmployerSubjects != 2 || rep.Examined != 2 || rep.Written != 0 || rep.Partial || !reflect.DeepEqual(l.All(), before) {
		t.Fatalf("only non-duplicate digested: %+v", rep)
	}
}

// A spent deadline still decides the newest posting when every posting it is
// compared with is a leaf digested employer posting (no strict candidates of
// its own, so its status is known without comparing), and it reaches the
// outcome a full run reaches. When a candidate digested employer posting has a
// strict candidate of its own, a spent deadline conservatively leaves the
// newest undecided rather than disagreeing with a full run.
func TestNearDupSpentDeadlineDecidesTheNewestAgainstDigestedSurvivors(t *testing.T) {
	jd := words("duty", 100)
	t.Run("leaf digested survivor", func(t *testing.T) {
		setup := func() (ledger.Ledger, posting.Key) {
			l := openLedger(t)
			ndPut(t, l, boardKey(t, "gh", "0"), "Acme", "Engineer", "Remote", jd, t0, posting.Digested)
			return l, ndPut(t, l, boardKey(t, "gh", "2"), "Acme", "Engineer", "Remote", jd, t1, posting.Live)
		}
		l, newest := setup()
		rep, err := AnnotateNearDuplicates(ctx, l, t1, NearDupOptions{Deadline: -time.Second})
		if err != nil || rep.Examined != 2 || rep.Duplicates != 1 {
			t.Fatalf("spent deadline: %+v %v", rep, err)
		}
		cut := rec(t, l, newest)
		full, newestFull := setup()
		annotate(t, full, t1, NearDupOptions{})
		if want := rec(t, full, newestFull); cut.Status != want.Status || cut.Annotations[DuplicateOfKey] != want.Annotations[DuplicateOfKey] {
			t.Fatalf("spent deadline %+v, full run %+v", cut, want)
		}
	})
	t.Run("non-leaf digested candidate left undecided", func(t *testing.T) {
		l := openLedger(t)
		ndPut(t, l, boardKey(t, "gh", "0"), "Acme", "Engineer", "Remote", jd, t0, posting.Digested)
		ndPut(t, l, boardKey(t, "gh", "1"), "Acme", "Engineer", "Remote", jd, t0, posting.Digested)
		newest := ndPut(t, l, boardKey(t, "gh", "2"), "Acme", "Engineer", "Remote", jd, t1, posting.Live)
		rep, err := AnnotateNearDuplicates(ctx, l, t1, NearDupOptions{Deadline: -time.Second})
		if err != nil || !rep.Partial || rep.Written != 0 {
			t.Fatalf("spent deadline: %+v %v", rep, err)
		}
		wantLive(t, l, newest)
	})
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

// Browser scrapes from aggregator hosts (LinkedIn, Glassdoor country sites)
// rank in tierJobBoard: they fold onto later employer ATS postings even after
// being digested, and use widened onto place matching. Non-aggregator careers
// page scrapes stay in tierEmployer.
func TestNearDupAggregatorScrapesRankInJobBoardTier(t *testing.T) {
	jd := words("duty", 100)
	scrapeKey := func(t *testing.T, token, id string) posting.Key {
		t.Helper()
		k, err := posting.PageKey(token, "https://example.test/job/"+id)
		if err != nil {
			t.Fatal(err)
		}
		return k
	}
	for _, tc := range []struct {
		name  string
		token string
	}{
		{"linkedin", "www-linkedin-com-scrape"},
		{"glassdoor_uk", "www-glassdoor-co-uk-scrape"},
	} {
		t.Run(tc.name+"/live_folds_with_widened_onto", func(t *testing.T) {
			k := scrapeKey(t, tc.token, "1")
			if got := tierOf(k); got != tierJobBoard {
				t.Fatalf("tierOf(%s) = %d, want tierJobBoard (%d)", k, got, tierJobBoard)
			}
			l := openLedger(t)
			// Scraped aggregator copy arrived earlier with a broader place ("United States").
			ndPut(t, l, k, "Acme", "Staff Engineer", "United States", jd, t0, posting.Live)
			// Canonical employer ATS arrives later with a specific US city ("Austin, TX").
			own := ndPut(t, l, boardKey(t, "gh", "1"), "Acme", "Staff Engineer", "Austin, TX", jd, t1, posting.Live)
			rep := annotate(t, l, t1, NearDupOptions{})
			if rep.Duplicates != 1 || rep.PlaceWidened != 1 {
				t.Fatalf("report %+v, want Duplicates=1 PlaceWidened=1", rep)
			}
			wantDuplicate(t, l, k, own)
			wantLive(t, l, own)
			wantNoDupAnnotations(t, l, own)
		})
		t.Run(tc.name+"/digested_folds_onto_digested_employer", func(t *testing.T) {
			k := scrapeKey(t, tc.token, "2")
			l := openLedger(t)
			ndPut(t, l, k, "Acme", "Staff Engineer", "United States", jd, t0, posting.Digested)
			own := ndPut(t, l, boardKey(t, "gh", "2"), "Acme", "Staff Engineer", "Austin, TX", jd, t1, posting.Digested)
			rep := annotate(t, l, t1, NearDupOptions{})
			if rep.Duplicates != 1 || rep.DigestedBoardDuplicates != 1 || rep.PlaceWidened != 1 {
				t.Fatalf("report %+v, want Duplicates=1 DigestedBoardDuplicates=1 PlaceWidened=1", rep)
			}
			wantDuplicate(t, l, k, own)
			if got := rec(t, l, k).Annotations[DuplicateFromKey]; got != string(posting.Digested) {
				t.Fatalf("duplicate_from = %q, want Digested", got)
			}
			wantStatus(t, l, own, posting.Digested)
			wantNoDupAnnotations(t, l, own)
		})
	}
	t.Run("careers_scrape_stays_employer_tier", func(t *testing.T) {
		k := scrapeKey(t, "careers-acme-com-scrape", "1")
		if got := tierOf(k); got != tierEmployer {
			t.Fatalf("tierOf(%s) = %d, want tierEmployer (%d)", k, got, tierEmployer)
		}
		l := openLedger(t)
		ndPut(t, l, k, "Acme", "Staff Engineer", "Remote", jd, t0, posting.Digested)
		own := ndPut(t, l, boardKey(t, "gh", "1"), "Acme", "Staff Engineer", "Remote", jd, t1, posting.Live)
		rep := annotate(t, l, t1, NearDupOptions{})
		if rep.Duplicates != 1 {
			t.Fatalf("report %+v, want 1 duplicate", rep)
		}
		// Earlier digested employer-tier careers scrape stays survivor.
		wantStatus(t, l, k, posting.Digested)
		wantDuplicate(t, l, own, k)
	})
}
