package pipeline

import (
	"context"
	"testing"
	"time"

	"github.com/bharathvbcr/Vani/internal/ledger"
	"github.com/bharathvbcr/Vani/internal/posting"
	"github.com/bharathvbcr/Vani/internal/textsim"
)

func putPostingWithHost(t *testing.T, l ledger.Ledger, k posting.Key, sourceHost, company, title, loc, desc string, at time.Time, status posting.Status) {
	t.Helper()
	ctx := context.Background()
	p := posting.Posting{
		Key:         k,
		ATS:         k.ATS(),
		Company:     company,
		Title:       title,
		Location:    loc,
		Description: desc,
		SourceHost:  sourceHost,
	}
	if err := l.Append(ctx, ledger.Event{V: ledger.SchemaVersion, At: at, Key: k, Status: posting.Live, Posting: &p, Reason: "test"}); err != nil {
		t.Fatal(err)
	}
	if status != posting.Live {
		if err := l.Append(ctx, ledger.Event{V: ledger.SchemaVersion, At: at, Key: k, Status: status, Reason: "test"}); err != nil {
			t.Fatal(err)
		}
	}
}

func makeDupRec(k posting.Key, sourceHost, company, title, loc string) *dupRec {
	p := posting.Posting{
		Key:        k,
		ATS:        k.ATS(),
		Company:    company,
		Title:      title,
		Location:   loc,
		SourceHost: sourceHost,
	}
	tier := tierOfPosting(k, sourceHost)
	pl := parsePlace(p)
	return &dupRec{
		rec:      ledger.Record{Key: k, Status: posting.Live, Posting: p},
		company:  looseCompany(company),
		title:    textsim.TokenSet(looseTitleWords(title)),
		role:     roleTitle(title),
		normRole: normRoleTitle(title),
		loc:      pl.loose,
		pl:       pl,
		tier:     tier,
		boardID:  posting.BoardID(k, sourceHost),
		subj:     subjectOf(posting.Live, tier),
	}
}

// TestNearDupCrossBoardScrapedDuplicatesFold verifies that distinct browser-scraped
// job boards (e.g. LinkedIn and Indeed) are treated as cross-board in near-duplicate
// widening and candidate ranking, folding duplicates with compatible locations and
// wrapper text differences onto the earlier survivor.
func TestNearDupCrossBoardScrapedDuplicatesFold(t *testing.T) {
	l := openLedger(t)
	body := words("design and operate distributed storage engines with strong consistency", 130)
	linkedinKey := posting.Key("pg:www-linkedin-com-scrape:101")
	indeedKey := posting.Key("pg:www-indeed-com-scrape:202")

	// LinkedIn arrives earlier with specific city; Indeed arrives later with
	// country-level location and board wrapper text around the same JD.
	putPostingWithHost(t, l, linkedinKey, "www.linkedin.com", "Acme", "Senior Software Engineer", "Austin, TX",
		body, t0, posting.Live)
	putPostingWithHost(t, l, indeedKey, "www.indeed.com", "Acme", "Senior Software Engineer", "United States",
		words("apply easily on indeed today with your resume", 15)+" "+body+" "+words("report this job on indeed", 10),
		t1, posting.Live)

	rep := annotate(t, l, t1, NearDupOptions{})
	if rep.Duplicates != 1 {
		t.Fatalf("report = %+v, want Duplicates=1 for LinkedIn vs Indeed scrape", rep)
	}
	wantDuplicate(t, l, indeedKey, linkedinKey)
	wantStatus(t, l, linkedinKey, posting.Live)
}

// TestCandidatePriorityAllScrapedBoardsCrossBoard verifies that all nine scraped
// job boards recognize each other as cross-board in candidatePriority, while
// same-board API-vs-scrape pairs keep same-board strictness.
func TestCandidatePriorityAllScrapedBoardsCrossBoard(t *testing.T) {
	scraped := []struct {
		key  posting.Key
		host string
	}{
		{"pg:www-linkedin-com-scrape:1", "www.linkedin.com"},
		{"pg:www-glassdoor-com-scrape:1", "www.glassdoor.com"},
		{"pg:www-naukri-com-scrape:1", "www.naukri.com"},
		{"pg:www-indeed-com-scrape:1", "www.indeed.com"},
		{"pg:www-monster-com-scrape:1", "www.monster.com"},
		{"pg:www-ziprecruiter-com-scrape:1", "www.ziprecruiter.com"},
		{"pg:www-wellfound-com-scrape:1", "www.wellfound.com"},
		{"pg:www-dice-com-scrape:1", "www.dice.com"},
		{"pg:www-simplyhired-com-scrape:1", "www.simplyhired.com"},
	}

	// Every pair of distinct scraped boards must be cross-board and accept
	// compatible non-equal places under requireFit=true.
	for i := range scraped {
		for j := range scraped {
			a := makeDupRec(scraped[i].key, scraped[i].host, "Acme", "Staff Engineer", "United States")
			b := makeDupRec(scraped[j].key, scraped[j].host, "Acme", "Staff Engineer", "Austin, TX")
			pri, exact, ok := candidatePriority(a, b, true)
			if i != j {
				if !ok || !exact || pri != candPriExactRole+candPriCompatPlace {
					t.Errorf("pair (%s, %s): got (%d, %v, %v), want (%d, true, true)",
						scraped[i].key, scraped[j].key, pri, exact, ok, candPriExactRole+candPriCompatPlace)
				}
			} else {
				if ok {
					t.Errorf("same board (%s): got ok=true, want false under requireFit", scraped[i].key)
				}
			}
		}
	}

	// Same-board API vs scrape pairs (Dice and ZipRecruiter) must stay same-board.
	sameBoardPairs := [][2]*dupRec{
		{
			makeDupRec("dc:dice:101", "", "Acme", "Staff Engineer", "United States"),
			makeDupRec("pg:www-dice-com-scrape:202", "www.dice.com", "Acme", "Staff Engineer", "Austin, TX"),
		},
		{
			makeDupRec("zr:ziprecruiter:0123456789abcdef", "", "Acme", "Staff Engineer", "United States"),
			makeDupRec("pg:www-ziprecruiter-com-scrape:202", "www.ziprecruiter.com", "Acme", "Staff Engineer", "Austin, TX"),
		},
	}
	for _, pair := range sameBoardPairs {
		if isCrossBoard(pair[0], pair[1]) {
			t.Errorf("isCrossBoard(%s, %s) = true, want false", pair[0].rec.Key, pair[1].rec.Key)
		}
		if _, _, ok := candidatePriority(pair[0], pair[1], true); ok {
			t.Errorf("candidatePriority(%s, %s, requireFit=true) = ok, want false", pair[0].rec.Key, pair[1].rec.Key)
		}
	}
}

// TestNearDupSameBoardAPIAndScrapeStayStrict verifies end to end that Dice API
// vs Dice scrape and ZipRecruiter API vs ZipRecruiter scrape keep same-board
// strictness (no cross-board place widening).
func TestNearDupSameBoardAPIAndScrapeStayStrict(t *testing.T) {
	cases := []struct {
		name      string
		apiKey    posting.Key
		scrapeKey posting.Key
		host      string
	}{
		{"Dice", "dc:dice:101", "pg:www-dice-com-scrape:202", "www.dice.com"},
		{"ZipRecruiter", "zr:ziprecruiter:0123456789abcdef", "pg:www-ziprecruiter-com-scrape:202", "www.ziprecruiter.com"},
	}
	jd := words("build distributed cloud infrastructure and telemetry systems", 130)

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			l := openLedger(t)
			putPostingWithHost(t, l, tc.apiKey, "", "Acme", "Senior Software Engineer", "Austin, TX", jd, t0, posting.Live)
			putPostingWithHost(t, l, tc.scrapeKey, tc.host, "Acme", "Senior Software Engineer", "United States", jd, t1, posting.Live)

			rep := annotate(t, l, t1, NearDupOptions{})
			if rep.Duplicates != 0 {
				t.Fatalf("%s API vs scrape folded unexpectedly: report = %+v", tc.name, rep)
			}
			wantStatus(t, l, tc.apiKey, posting.Live)
			wantStatus(t, l, tc.scrapeKey, posting.Live)
		})
	}
}

// TestNearDupLookalikeEmployerHostVsDice verifies that a scraped employer page
// on a lookalike domain (my-dice.com) is classified as an employer board rather
// than Dice, so a Dice API copy folds onto it while two scrapes of my-dice.com
// stay same-board.
func TestNearDupLookalikeEmployerHostVsDice(t *testing.T) {
	l := openLedger(t)
	jd := words("develop low latency networking kernels and packet pipelines", 130)
	empKey := posting.Key("pg:my-dice-com-scrape:1")
	diceKey := posting.Key("dc:dice:101")

	// Dice arrives first, lookalike employer page arrives second with compatible
	// location: because my-dice.com is tierEmployer, Dice folds onto it.
	putPostingWithHost(t, l, diceKey, "", "MyDice", "Systems Engineer", "United States", jd, t0, posting.Live)
	putPostingWithHost(t, l, empKey, "my-dice.com", "MyDice", "Systems Engineer", "Austin, TX", jd, t1, posting.Live)

	rep := annotate(t, l, t1, NearDupOptions{})
	if rep.Duplicates != 1 {
		t.Fatalf("report = %+v, want Duplicates=1 (Dice onto my-dice.com employer page)", rep)
	}
	wantDuplicate(t, l, diceKey, empKey)
	wantStatus(t, l, empKey, posting.Live)
}

// TestCrossCandidatesCanonicalBoardID verifies that crossCandidates compares
// canonical posting.BoardID rather than Key.ATS(): distinct scraped job boards
// match when sharing a requisition ID, while same-site employer scrapes and
// same-board API-vs-scrape pairs do not.
func TestCrossCandidatesCanonicalBoardID(t *testing.T) {
	makeIndexedPosting := func(k posting.Key, sourceHost, rawURL string) posting.Posting {
		return posting.Posting{
			Key:        k,
			ATS:        k.ATS(),
			Company:    "Acme",
			Title:      "Staff Engineer",
			Location:   "Austin, TX",
			URL:        rawURL,
			SourceHost: sourceHost,
		}
	}
	fk, err := posting.FallbackKey("Acme", "Staff Engineer", "Austin, TX")
	if err != nil {
		t.Fatal(err)
	}
	newIdx := func(ps ...posting.Posting) *ledgerIndex {
		idx := &ledgerIndex{
			info: map[posting.Key]recInfo{},
			ats:  map[posting.Key][]posting.Key{},
		}
		for _, p := range ps {
			idx.info[p.Key] = recInfo{
				status:     posting.Live,
				tuple:      fk,
				reqs:       requisitionIDs(p.Key, p),
				sourceHost: p.SourceHost,
			}
			idx.ats[fk] = insertSorted(idx.ats[fk], p.Key)
		}
		return idx
	}

	t.Run("distinct scraped job boards match", func(t *testing.T) {
		li := makeIndexedPosting("pg:www-linkedin-com-scrape:1", "www.linkedin.com", "https://www.linkedin.com/jobs/view/1?req_id=REQ-9001")
		ind := makeIndexedPosting("pg:www-indeed-com-scrape:2", "www.indeed.com", "https://www.indeed.com/viewjob?req_id=REQ-9001")
		got := crossCandidates(ind, newIdx(li))
		if len(got) != 1 || got[0] != li.Key {
			t.Fatalf("crossCandidates(Indeed vs LinkedIn) = %v, want [%s]", got, li.Key)
		}
	})

	t.Run("same scraped employer site does not match", func(t *testing.T) {
		emp1 := makeIndexedPosting("pg:acme-com-scrape:1", "acme.com", "https://acme.com/careers/1?req_id=REQ-9001")
		emp2 := makeIndexedPosting("pg:acme-com-scrape:2", "acme.com", "https://acme.com/careers/2?req_id=REQ-9001")
		if got := crossCandidates(emp2, newIdx(emp1)); len(got) != 0 {
			t.Fatalf("crossCandidates(same employer site) = %v, want empty", got)
		}
	})

	t.Run("same-board API and scrape do not match", func(t *testing.T) {
		diceAPI := makeIndexedPosting("dc:dice:101", "", "https://www.dice.com/job-detail/101?req_id=REQ-9001")
		diceScrape := makeIndexedPosting("pg:www-dice-com-scrape:202", "www.dice.com", "https://www.dice.com/job-detail/202?req_id=REQ-9001")
		if got := crossCandidates(diceScrape, newIdx(diceAPI)); len(got) != 0 {
			t.Fatalf("crossCandidates(Dice scrape vs Dice API) = %v, want empty", got)
		}
		zrAPI := makeIndexedPosting("zr:ziprecruiter:0123456789abcdef", "", "https://www.ziprecruiter.com/c/a/1?req_id=REQ-9001")
		zrScrape := makeIndexedPosting("pg:www-ziprecruiter-com-scrape:202", "www.ziprecruiter.com", "https://www.ziprecruiter.com/c/a/2?req_id=REQ-9001")
		if got := crossCandidates(zrScrape, newIdx(zrAPI)); len(got) != 0 {
			t.Fatalf("crossCandidates(ZipRecruiter scrape vs ZipRecruiter API) = %v, want empty", got)
		}
	})

	t.Run("lookalike employer host matches Dice API but not same lookalike host", func(t *testing.T) {
		diceAPI := makeIndexedPosting("dc:dice:101", "", "https://www.dice.com/job-detail/101?req_id=REQ-9001")
		lookalike1 := makeIndexedPosting("pg:my-dice-com-scrape:1", "my-dice.com", "https://my-dice.com/jobs/1?req_id=REQ-9001")
		lookalike2 := makeIndexedPosting("pg:my-dice-com-scrape:2", "my-dice.com", "https://my-dice.com/jobs/2?req_id=REQ-9001")
		got := crossCandidates(lookalike1, newIdx(diceAPI))
		if len(got) != 1 || got[0] != diceAPI.Key {
			t.Fatalf("crossCandidates(my-dice.com vs Dice API) = %v, want [%s]", got, diceAPI.Key)
		}
		if got := crossCandidates(lookalike2, newIdx(lookalike1)); len(got) != 0 {
			t.Fatalf("crossCandidates(my-dice.com vs my-dice.com) = %v, want empty", got)
		}
	})
}

// TestCutTitleBoardIDKeyed verifies that titleCutRunes is keyed by canonical
// board ID so Himalayas cut titles match across distinct boards without
// colliding on posting.ATS.
func TestCutTitleBoardIDKeyed(t *testing.T) {
	full := "Widget System Software Engineer, Rendering and Pipeline Tuning - Campus Graduate 2027"
	cut := cutTitle(t, full, 80)

	hm := makeDupRec("hm:himalayas:acme:1", "", "Acme", cut, "Remote")
	li := makeDupRec("pg:www-linkedin-com-scrape:1", "www.linkedin.com", "Acme", full, "Remote")
	markCutTitles([]*dupRec{hm, li}, nil)
	if !cutTitleOf(hm, li) {
		t.Fatalf("cutTitleOf(Himalayas, LinkedIn) = false, want true")
	}
	if cutTitleOf(li, hm) {
		t.Fatalf("cutTitleOf(LinkedIn, Himalayas) = true, want false")
	}

	// Verify titleMatchesBoundedWithScratch and referenceTitleMatches agree when
	// scoring cut titles across distinct scraped boards vs same-board pairs.
	hm.cutTitle = textsim.TokenSet(looseTitleWords(cutTitleLookupBoard(hm.board(), cut)))
	recs := []*dupRec{li, hm}
	index, roleIndex, normRoleIndex := buildDupIndex(recs)
	want, wantCapped := referenceTitleMatches(recs[1], 1, recs, index, roleIndex, normRoleIndex)
	var scratch titleMatchScratch
	got, gotCapped, ok := titleMatchesBoundedWithScratch(recs[1], 1, recs, index, roleIndex, normRoleIndex, nil, &scratch)
	if !ok {
		t.Fatal("titleMatchesBoundedWithScratch aborted unexpectedly")
	}
	assertDupMatchesBitIdentical(t, "cut-title Himalayas vs LinkedIn", got, want, gotCapped, wantCapped)
	if len(got) != 1 || got[0].j != 0 {
		t.Fatalf("got matches %+v, want single match onto LinkedIn (j=0)", got)
	}
}
